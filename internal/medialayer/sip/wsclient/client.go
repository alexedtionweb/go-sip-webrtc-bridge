// Package wsclient implements SIP over WebSocket client (ports.SIPClient).
package wsclient

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// WSConfig holds SIP-over-WebSocket client configuration.
type WSConfig struct {
	Username        string // Extension to register as
	Password        string
	AuthorizationID string // Defaults to Username
	Domain          string // SIP domain
	Transport       string // "ws" or "wss"
	OutboundProxy   string // Host:port for WebSocket (e.g. "host:5066")
	// InsecureSkipVerify allows TLS with invalid certs (e.g. dev).
	InsecureSkipVerify bool
	// RegisterTimeout is how long to wait for REGISTER to complete.
	RegisterTimeout time.Duration
	// InviteTimeout is how long to wait for INVITE 200 OK.
	InviteTimeout time.Duration
}

func (c *WSConfig) setDefaults() {
	if c.Transport == "" {
		c.Transport = "ws"
	}
	if c.AuthorizationID == "" {
		c.AuthorizationID = c.Username
	}
	if c.RegisterTimeout == 0 {
		c.RegisterTimeout = 15 * time.Second
	}
	if c.InviteTimeout == 0 {
		c.InviteTimeout = 30 * time.Second
	}
}

// WSClient implements ports.SIPClient using SIP over WebSocket.
type WSClient struct {
	info       sipInfo
	conn       *websocket.Conn
	cfg        WSConfig
	mu         sync.Mutex
	cseq       int
	callID     string
	fromTag    string
	fakeDomain string
	fakeEmail  string
	listeners  map[string]func(string)
	okHandler  func(body string) // one-shot, called on 200 OK
	closed     bool
}

// NewWSClient creates a SIP-over-WebSocket client and registers with the server.
func NewWSClient(ctx context.Context, cfg WSConfig) (*WSClient, error) {
	cfg.setDefaults()
	info := sipInfo{
		Username:        cfg.Username,
		Password:        cfg.Password,
		AuthorizationID: cfg.AuthorizationID,
		Domain:          cfg.Domain,
		OutboundProxy:   cfg.OutboundProxy,
		Transport:       cfg.Transport,
	}
	wsURL := url.URL{
		Scheme: strings.ToLower(cfg.Transport),
		Host:   cfg.OutboundProxy,
		Path:   "/",
	}
	dialer := websocket.Dialer{
		Subprotocols:    []string{"sip"},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify},
	}
	conn, _, err := dialer.DialContext(ctx, wsURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("websocket dial: %w", err)
	}
	client := &WSClient{
		info:       info,
		conn:       conn,
		cfg:        cfg,
		cseq:       int(uuid.New().ID()%10000) + 1,
		callID:     uuid.New().String(),
		fromTag:    uuid.New().String(),
		fakeDomain: uuid.New().String() + ".invalid",
		fakeEmail:  uuid.New().String() + "@invalid",
		listeners:  make(map[string]func(string)),
	}
	go client.readLoop()
	if err := client.register(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("register: %w", err)
	}
	return client, nil
}

func (c *WSClient) readLoop() {
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		msg := string(data)
		c.mu.Lock()
		listeners := make([]func(string), 0, len(c.listeners))
		for _, fn := range c.listeners {
			listeners = append(listeners, fn)
		}
		c.mu.Unlock()
		for _, fn := range listeners {
			fn(msg)
		}
	}
}

func (c *WSClient) addListener(fn func(string)) string {
	key := uuid.New().String()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listeners[key] = fn
	return key
}

func (c *WSClient) removeListener(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.listeners, key)
}

func (c *WSClient) send(msg *sipMessage) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("client closed")
	}
	return c.conn.WriteMessage(websocket.TextMessage, []byte(msg.serialize()))
}

func (c *WSClient) buildRegister() *sipMessage {
	m := &sipMessage{
		method:  "REGISTER",
		address: c.info.Domain,
		headers: map[string]string{
			"Contact":   fmt.Sprintf("<sip:%s;transport=ws>;expires=200", c.fakeEmail),
			"Via":       fmt.Sprintf("SIP/2.0/WS %s;branch=%s", c.fakeDomain, viaBranch()),
			"From":      fmt.Sprintf("<sip:%s@%s>;tag=%s", c.info.Username, c.info.Domain, c.fromTag),
			"To":        fmt.Sprintf("<sip:%s@%s>", c.info.Username, c.info.Domain),
			"Supported": "path,ice",
		},
	}
	m.addCseq(&c.cseq).addCallID(c.callID).addUserAgent()
	return m
}

func (c *WSClient) register(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.RegisterTimeout)
	defer cancel()
	done := make(chan struct{})
	var regErr error
	key := c.addListener(func(message string) {
		if strings.HasPrefix(message, "SIP/2.0 200 OK") {
			close(done)
			return
		}
		if strings.HasPrefix(message, "SIP/2.0 401") {
			parsed := parseSIPMessage(message)
			nonce := extractNonce(parsed.headers["WWW-Authenticate"])
			if nonce == "" {
				regErr = fmt.Errorf("no nonce in WWW-Authenticate")
				close(done)
				return
			}
			regMsg := c.buildRegister()
			regMsg.headers["Authorization"] = digestAuthorization(c.info, "REGISTER", nonce)
			regMsg.addCseq(&c.cseq).newViaBranch()
			if err := c.send(regMsg); err != nil {
				regErr = err
			}
		}
	})
	defer c.removeListener(key)

	if err := c.send(c.buildRegister()); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return regErr
	}
}

func extractNonce(authenticateHeader string) string {
	re := regexp.MustCompile(`nonce="([^"]+)"`)
	matches := re.FindStringSubmatch(authenticateHeader)
	if len(matches) < 2 {
		return ""
	}
	return matches[1]
}

// Invite sends an INVITE with the SDP offer and returns the SDP answer from 200 OK.
func (c *WSClient) Invite(ctx context.Context, extension string, offer []byte) ([]byte, string, error) {
	// For WSClient, we don't need complex dialog tracking for Bye as it's not stateful in the same way
	// just return the callID as the composite ID

	ctx, cancel := context.WithTimeout(ctx, c.cfg.InviteTimeout)
	defer cancel()
	answerCh := make(chan []byte, 1)
	errCh := make(chan error, 1)
	key := c.addListener(func(message string) {
		if strings.HasPrefix(message, "SIP/2.0 200 OK") {
			parsed := parseSIPMessage(message)
			c.mu.Lock()
			fn := c.okHandler
			c.okHandler = nil
			c.mu.Unlock()
			if fn != nil {
				fn(parsed.body)
			}
			select {
			case answerCh <- []byte(parsed.body):
			default:
			}
			return
		}
		if strings.HasPrefix(message, "SIP/2.0 407") {
			parsed := parseSIPMessage(message)
			nonce := extractNonce(parsed.headers["Proxy-Authenticate"])
			if nonce == "" {
				errCh <- fmt.Errorf("no nonce in Proxy-Authenticate")
				return
			}
			invMsg := c.buildInvite(extension, string(offer))
			invMsg.headers["Proxy-Authorization"] = digestProxyAuthorization(c.info, "INVITE", extension, nonce)
			invMsg.addCseq(&c.cseq).newViaBranch()
			if err := c.send(invMsg); err != nil {
				errCh <- err
			}
		}
	})
	defer c.removeListener(key)

	invMsg := c.buildInvite(extension, string(offer))
	if err := c.send(invMsg); err != nil {
		return nil, c.callID, err
	}
	select {
	case <-ctx.Done():
		return nil, c.callID, ctx.Err()
	case err := <-errCh:
		return nil, c.callID, err
	case answer := <-answerCh:
		return answer, c.callID, nil
	}
}

func (c *WSClient) buildInvite(extension, offer string) *sipMessage {
	m := &sipMessage{
		method:  "INVITE",
		address: c.info.Domain,
		body:    offer,
		headers: map[string]string{
			"Contact":      fmt.Sprintf("<sip:%s;transport=ws>;expires=200", c.fakeEmail),
			"To":           fmt.Sprintf("<sip:%s@%s>", extension, c.info.Domain),
			"Via":          fmt.Sprintf("SIP/2.0/WS %s;branch=%s", c.fakeDomain, viaBranch()),
			"From":         fmt.Sprintf("<sip:%s@%s>;tag=%s", c.info.Username, c.info.Domain, c.fromTag),
			"Supported":    "replaces, outbound,ice",
			"Content-Type": "application/sdp",
		},
	}
	m.addCseq(&c.cseq).addCallID(c.callID).addUserAgent()
	return m
}

// Close closes the WebSocket connection.
func (c *WSClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	return c.conn.Close()
}

// OnOK registers a one-shot handler for 200 OK body (SDP answer).
func (c *WSClient) OnOK(handler func(body string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.okHandler = handler
}

// Bye sends a BYE request (stub for WSClient - not typically used).
// WSClient is stateless and doesn't track call state, so BYE is not supported.
func (c *WSClient) Bye(ctx context.Context, callID string) error {
	// WSClient doesn't track calls, so BYE is not implemented
	return nil
}
