package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"alexander/sip-stack/internal/medialayer/ports"

	"alexander/sip-stack/internal/medialayer/sip/wsclient"

	"github.com/emiago/diago"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/google/uuid"
)

// SIP Registration tracking
type sipRegistration struct {
	aor       string    // Address of Record (logical identity like alex@localhost:5061)
	contact   string    // SIP Contact URI where the user can be reached
	expiresAt time.Time // When the registration expires
}

type sipRegistrar struct {
	mu       sync.RWMutex
	registry map[string]*sipRegistration // username -> registration
}

func newSIPRegistrar() *sipRegistrar {
	return &sipRegistrar{
		registry: make(map[string]*sipRegistration),
	}
}

func (r *sipRegistrar) Register(username, aor, contact string, expires int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if expires <= 0 {
		// Unregister
		delete(r.registry, username)
		logBridge("sip", "unregistered user %q", username)
		return
	}

	r.registry[username] = &sipRegistration{
		aor:       aor,
		contact:   contact,
		expiresAt: time.Now().Add(time.Duration(expires) * time.Second),
	}
	logBridge("sip", "registered user %q (AOR=%q) at %q (expires in %ds)", username, aor, contact, expires)
}

func (r *sipRegistrar) Lookup(username string) (aor string, contact string, ok bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	reg, exists := r.registry[username]
	if !exists {
		return "", "", false
	}

	// Check if expired
	if time.Now().After(reg.expiresAt) {
		return "", "", false
	}

	return reg.aor, reg.contact, true
}

// GetContact returns just the contact URI for a registered user
func (r *sipRegistrar) GetContact(username string) (string, bool) {
	_, contact, ok := r.Lookup(username)
	return contact, ok
}

// proxySIPClient implements ports.SIPClient by using diago to route calls to registered users
type proxySIPClient struct {
	ctx       context.Context
	registrar *sipRegistrar
	dg        *diago.Diago // Diago B2BUA for proper SIP call handling
	ua        *sipgo.UserAgent
	host      string
	port      int
	localPort int // Local SIP listening port
	username  string
	domain    string
}

func (c *proxySIPClient) OnOK(handler func(body string)) {
	// Not implemented for proxy client
}

func (c *proxySIPClient) Invite(ctx context.Context, extension string, offer []byte) ([]byte, string, error) {
	// Look up the registered contact for this extension
	aor, contact, ok := c.registrar.Lookup(extension)
	if !ok {
		logBridge("sip", "extension %q not registered", extension)
		return nil, "", fmt.Errorf("extension %q not registered or registration expired", extension)
	}

	logBridge("sip", "routing call to extension %q (AOR=%q) at contact %q", extension, aor, contact)

	// Parse contact to extract destination URI
	// Contact format: <sip:user@host:port;params> or sip:user@host:port;params
	cleanContact := strings.TrimPrefix(contact, "<")
	cleanContact = strings.TrimSuffix(cleanContact, ">")
	// Keep sip: prefix for ParseUri

	var destinationUri sip.Uri
	err := sip.ParseUri(cleanContact, &destinationUri)
	if err != nil {
		logBridge("sip", "failed to parse contact URI %q: %v", cleanContact, err)
		return nil, "", fmt.Errorf("invalid contact uri: %w", err)
	}

	logBridge("sip", "diago Invite to URI: %s", destinationUri.String())

	// Use sipgo UA to send INVITE
	client, err := sipgo.NewClient(c.ua, sipgo.WithClientHostname("127.0.0.1"))
	if err != nil {
		return nil, "", fmt.Errorf("create sipgo client: %w", err)
	}

	// Create request with specific R-URI and destination
	// sip.NewRequest takes sip.Method and sip.Uri
	req := sip.NewRequest(sip.INVITE, destinationUri)

	// Add required headers manually
	fromTag := uuid.New().String()[:8]
	req.AppendHeader(sip.NewHeader("From", fmt.Sprintf("<sip:%s@%s>;tag=%s", c.username, c.domain, fromTag)))
	req.AppendHeader(sip.NewHeader("To", fmt.Sprintf("<sip:%s@%s>", extension, c.domain)))
	// Use local port for Contact header to ensure responses can reach us
	// Note: 127.0.0.1 is used because we are likely running locally.
	// In production this should be the public IP.
	contactPort := c.localPort
	if contactPort == 0 {
		contactPort = 5060
	}
	req.AppendHeader(sip.NewHeader("Contact", fmt.Sprintf("<sip:%s@127.0.0.1:%d>", c.username, contactPort)))
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.SetBody(offer)

	tx, err := client.TransactionRequest(ctx, req)
	if err != nil {
		logBridge("sip", "sipgo INVITE transaction failed: %v", err)
		return nil, "", err
	}

	defer tx.Terminate()

	callID := ""
	if h := req.GetHeader("Call-ID"); h != nil {
		callID = h.Value()
	}

	logBridge("sip", "sent INVITE via sipgo to %s (Call-ID: %s)", destinationUri.String(), callID)

	// Full transaction loop
	var finalRes *sip.Response
	for res := range tx.Responses() {
		logBridge("sip", "received response: %d %s", res.StatusCode, res.Reason)
		if res.StatusCode >= 200 {
			finalRes = res
			break
		}
	}

	if finalRes == nil {
		return nil, callID, fmt.Errorf("no final response received")
	}

	if finalRes.StatusCode != 200 {
		return nil, callID, fmt.Errorf("SIP error: %d %s", finalRes.StatusCode, finalRes.Reason)
	}

	// Send ACK
	// Proper ACK for 2xx must use the Contact URI from the response as the Request-URI
	ackRecipient := req.Recipient // Default to original R-URI
	if contactH := finalRes.GetHeader("Contact"); contactH != nil {
		contactUriStr := contactH.Value()
		// Contact header can be complex (e.g. <sip:...>;param), parse it
		// Simple approach: unwrap standard brackets
		if idx := strings.Index(contactUriStr, "<"); idx >= 0 {
			contactUriStr = contactUriStr[idx+1:]
		}
		if idx := strings.Index(contactUriStr, ">"); idx >= 0 {
			contactUriStr = contactUriStr[:idx]
		}
		// Parse URI
		var uri sip.Uri
		if err := sip.ParseUri(contactUriStr, &uri); err == nil {
			ackRecipient = uri
			logBridge("sip", "using Contact URI for ACK: %s", uri.String())
		}
	}

	ackReq := sip.NewRequest(sip.ACK, ackRecipient)
	ackReq.AppendHeader(req.GetHeader("From"))
	ackReq.AppendHeader(finalRes.GetHeader("To")) // Use To from response (contains tag)
	ackReq.AppendHeader(req.GetHeader("Call-ID"))

	// CSeq for ACK should match INVITE CSeq
	if cseqH := req.GetHeader("CSeq"); cseqH != nil {
		parts := strings.Fields(cseqH.Value())
		if len(parts) > 0 {
			ackReq.AppendHeader(sip.NewHeader("CSeq", parts[0]+" ACK"))
		}
	}

	// Do NOT copy Via header for 2xx ACK (it's a new transaction)
	// sipgo client.WriteRequest will generate a new Via with a new branch
	ackReq.AppendHeader(req.GetHeader("Max-Forwards"))

	// Send the ACK request
	if err := client.WriteRequest(ackReq); err != nil {
		logBridge("sip", "failed to send ACK: %v", err)
	} else {
		logBridge("sip", "ACK sent for Call-ID %s", callID)
	}

	// Parse Contact header for correct BYE recipient
	var byeTarget string
	if contactH := finalRes.GetHeader("Contact"); contactH != nil {
		byeTarget = contactH.Value()
		// Clean up potentially wrapped Contact URI: <sip:user@host;param> -> sip:user@host;param
		// But sipgo might return it cleaned. Let's check.
		// If it has brackets, keep them for now, but usually for Request-URI we need raw SIP URI.
	}

	// Helper to extract tag
	getToTag := func(msg *sip.Response) string {
		if toH := msg.GetHeader("To"); toH != nil {
			// format: <sip:...>;tag=xyz
			val := toH.Value()
			if idx := strings.Index(val, "tag="); idx >= 0 {
				return val[idx+4:]
			}
		}
		return ""
	}

	// We return Answer, CallID, and optionally Dialog info if we change interface
	// For now, we are patching "CallID" return to actually be a composite key or just modify the callState later
	// But Wait! The interface is ([]byte, string, error).
	// We really need to store the To-Tag and Contact for the BYE.
	// Since we can't change the interface easily across the whole project right now without checking everything,
	// let's cheat and return "CallID|ToTag|Contact" string if possible, OR fix the interface.
	// The cleanest way is to upgrade the interface Return to include Dialog details,
	// but let's stick to the interface matching 'callID string'.
	// We can encode the dialog info into the returned ID string: "callid|totag|contact|fromtag"
	// and parse it in the api_handlers.

	toTag := getToTag(finalRes)
	compositeID := fmt.Sprintf("%s|%s|%s|%s", callID, toTag, byeTarget, fromTag)

	return finalRes.Body(), compositeID, nil
}

func (c *proxySIPClient) Close() error {
	return nil
}

func (c *proxySIPClient) Bye(ctx context.Context, callID string) error {
	// Send BYE using sipgo
	client, err := sipgo.NewClient(c.ua, sipgo.WithClientHostname("127.0.0.1"))
	if err != nil {
		return err
	}

	// Reconstruct the destination and headers based on available info

	// Default values (fallback)
	destUri := sip.Uri{
		User: c.username,
		Host: c.host,
		Port: c.port,
	}
	toTag := ""
	extension := c.username // Fallback
	fromTag := "1"          // Fallback

	// Try to get explicit dialog info from context
	if val, ok := ctx.Value("remoteURI").(string); ok && val != "" {
		// Clean the URI string for parsing
		uriStr := strings.Trim(val, "<> ")
		// Remove any display name "Name" <sip:...>
		if idx := strings.Index(uriStr, "<"); idx >= 0 {
			uriStr = uriStr[idx+1:]
		}
		if idx := strings.Index(uriStr, ">"); idx >= 0 {
			uriStr = uriStr[:idx]
		}

		if !strings.HasPrefix(uriStr, "sip:") {
			uriStr = "sip:" + uriStr
		}
		var parsed sip.Uri
		if err := sip.ParseUri(uriStr, &parsed); err == nil {
			destUri = parsed
			logBridge("sip", "using Contact URI for BYE: %s", parsed.String())
		} else {
			logBridge("sip", "failed to parse remoteURI %q: %v", uriStr, err)
		}
	}

	if val, ok := ctx.Value("toTag").(string); ok {
		toTag = val
	}
	if val, ok := ctx.Value("extension").(string); ok && val != "" {
		extension = val
	}
	if val, ok := ctx.Value("fromTag").(string); ok && val != "" {
		fromTag = val
	}

	// Create BYE request
	req := sip.NewRequest(sip.BYE, destUri)
	req.AppendHeader(sip.NewHeader("Call-ID", callID))

	// From header: Must match the original INVITE's From header (our side)
	req.AppendHeader(sip.NewHeader("From", fmt.Sprintf("<sip:%s@%s>;tag=%s", c.username, c.domain, fromTag)))

	// To header: Remote party (The extension we called)
	// IMPORTANT: Must be To: <sip:EXTENSION@DOMAIN>;tag=...
	toHV := fmt.Sprintf("<sip:%s@%s>", extension, c.domain)

	// If toTag is available, append it.
	if toTag != "" {
		toHV += ";tag=" + toTag
	}
	req.AppendHeader(sip.NewHeader("To", toHV))

	// CSeq: Needs to be higher than INVITE.
	req.AppendHeader(sip.NewHeader("CSeq", "2 BYE"))

	tx, err := client.TransactionRequest(ctx, req)
	if err != nil {
		return err
	}
	defer tx.Terminate()

	return nil
}

func startOutboundWSClient(cfg wsclient.WSConfig, registrar *sipRegistrar, bridgeAddr string, bridgePort int) (ports.SIPClient, context.CancelFunc, error) {
	// For standard SIP (UDP), use proxy client that routes to registered contacts
	logBridge("sip", "startOutboundWSClient called with transport=%q host=%q port=%q", cfg.Transport, cfg.Domain, cfg.OutboundProxy)
	if cfg.Transport == "sip" {
		logBridge("sip", "creating proxySIPClient with diago for registered extensions")
		clientCtx, cancel := context.WithCancel(context.Background())

		// Create diago UserAgent for proper SIP signaling
		ua, err := sipgo.NewUA(
			sipgo.WithUserAgent("SIP-WebRTC-Bridge"),
		)
		if err != nil {
			cancel()
			logBridge("sip", "failed to create sipgo UA: %v", err)
			return nil, nil, err
		}

		// Create diago B2BUA
		dg := diago.NewDiago(ua)

		// Parse proxy port
		p := 5060
		if port := strings.Split(cfg.OutboundProxy, ":"); len(port) > 1 {
			p, _ = strconv.Atoi(port[1])
		}

		client := &proxySIPClient{
			ctx:       clientCtx,
			registrar: registrar,
			dg:        dg,
			ua:        ua,
			username:  cfg.Username,
			domain:    cfg.Domain,
			host:      cfg.Domain,
			port:      p,
			localPort: bridgePort,
		}
		return client, cancel, nil
	}

	logBridge("sip", "creating wsclient for WebSocket SIP")
	clientCtx, cancel := context.WithCancel(context.Background())
	client, err := wsclient.NewWSClient(clientCtx, cfg)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return client, cancel, nil
}

func replaceOutboundClient(client ports.SIPClient, cancel context.CancelFunc) {
	sipClientMu.Lock()
	if sipClientCancel != nil {
		sipClientCancel()
		sipClientCancel = nil
	}
	if sipClient != nil {
		_ = sipClient.Close()
	}
	sipClient = client
	sipClientCancel = cancel
	sipClientMu.Unlock()
}
