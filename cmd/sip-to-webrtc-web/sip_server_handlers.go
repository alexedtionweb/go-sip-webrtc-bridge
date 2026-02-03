package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"strings"
	"time"

	"alexander/sip-stack/internal/medialayer/codec"
	"alexander/sip-stack/internal/medialayer/ports"
	localsdp "alexander/sip-stack/internal/medialayer/sdp"
	sipserver "alexander/sip-stack/internal/medialayer/sip"

	"github.com/google/uuid"
)

type SIPCallbacks struct {
	sipRegistrar  *sipRegistrar
	sessionConfig SessionConfig
	sipServer     *sipserver.Server
}

// InboundSIPClient adapts internal server to SendBye via ports.SIPClient interface
type InboundSIPClient struct {
	server *sipserver.Server
}

func (c *InboundSIPClient) Invite(ctx context.Context, extension string, offer []byte) ([]byte, string, error) {
	return nil, "", fmt.Errorf("invite not supported on inbound client")
}
func (c *InboundSIPClient) OnOK(handler func(body string)) {}
func (c *InboundSIPClient) Close() error                   { return nil }
func (c *InboundSIPClient) Bye(ctx context.Context, callID string) error {
	// Extract Call State from Context
	var dest, fromTag, toTag string
	if v, ok := ctx.Value("remoteURI").(string); ok {
		dest = v
	}
	if v, ok := ctx.Value("fromTag").(string); ok {
		fromTag = v
	}
	if v, ok := ctx.Value("toTag").(string); ok {
		toTag = v
	}

	return c.server.SendBye(ctx, callID, dest, fromTag, toTag)
}

func (s *SIPCallbacks) HandleInvite(ctx context.Context, req ports.InviteRequest) ([]byte, string, error) {
	logBridge("sip", "INVITE from=%s to=%s callID=%s body_len=%d", req.From, req.To, req.CallID, len(req.Body))

	// Start metrics tracking for this call
	callMetrics := metricsCollector.StartCall(req.CallID)

	inboundMu.Lock()
	if inboundPending != nil {
		inboundMu.Unlock()
		metricsCollector.EndCall(req.CallID) // Cleanup metrics
		return nil, "", sipserver.NewStatusError(486, "Busy Here")
	}
	pending := &pendingCall{
		ID:       uuid.NewString(), // This ID is used for frontend signaling
		From:     req.From,
		To:       req.To,
		decision: make(chan string, 1),
	}
	inboundPending = pending
	inboundMu.Unlock()

	// Prepare to clean up if something fails or is rejected explicitly
	// We use a flag to know if we should terminate the session on exit (if not accepted)
	accepted := false
	defer func() {
		inboundMu.Lock()
		if inboundPending == pending {
			inboundPending = nil
		}
		inboundMu.Unlock()
		if !accepted {
			callManager.TerminateCall(req.CallID)
		}
	}()

	if !wsClientHub.HasConn() {
		metricsCollector.EndCall(req.CallID)
		return nil, "", sipserver.NewStatusError(480, "Temporarily Unavailable")
	}

	// Create a new session for this call
	session, err := NewCallSession(ctx, s.sessionConfig)
	if err != nil {
		logBridge("sip", "failed to create session: %v", err)
		metricsCollector.EndCall(req.CallID)
		return nil, "", sipserver.NewStatusError(500, "Internal Server Error")
	}
	session.SIPCallID = req.CallID
	StartRTPForwarding(session)

	// Set SIP Client for Inbound BYE capability
	session.SIPClient = &InboundSIPClient{server: s.sipServer}

	// Generate local tag for 200 OK and BYE
	localTag := uuid.New().String()[:8]

	// Store Dialog Info for BYE
	// RemoteURI: Contact header from Caller (where to send BYE)
	// FromTag: Full From Header for BYE (Us) -> req.To + tag
	// ToTag: Full To Header for BYE (Them) -> req.From (Assuming req.From includes their tag)

	session.RemoteURI = req.Contact
	session.FromTag = fmt.Sprintf("%s;tag=%s", req.To, localTag)
	session.ToTag = req.From
	// Note: req.From usually contains their tag. If check needed:
	if !strings.Contains(session.ToTag, ";tag=") {
		logBridge("sip", "warning: INVITE From header missing tag: %s", session.ToTag)
	}

	// Register the session state
	callManager.AddState(req.CallID, session)

	// Notify Frontend with correct CallID (legacy ID for accept/reject, SIP CallID for media)
	data, _ := json.Marshal(IncomingCallMessage{
		ID:     pending.ID,
		CallID: req.CallID, // Add SIP CallID for Media
		From:   pending.From,
		To:     pending.To,
	})
	_ = wsClientHub.Send(WSMessage{Type: "incoming-call", Data: data})

	// Send 180 Ringing
	if req.Ringing != nil {
		req.Ringing()
	}

	// Wait for user decision
	select {
	case decision := <-pending.decision:
		if decision != "accept" {
			metricsCollector.EndCall(req.CallID)
			return nil, "", sipserver.NewStatusError(486, "Busy Here")
		}
	case <-time.After(30 * time.Second):
		metricsCollector.EndCall(req.CallID)
		return nil, "", sipserver.NewStatusError(408, "Request Timeout")
	}

	accepted = true // Prevent defer from terminating call

	remote, err := localsdp.ParseRemoteRTPAddress(req.Body)
	if err != nil {
		logBridge("sip", "parse INVITE SDP failed: %v", err)
	} else if remote.IP != "" && remote.Port > 0 {
		ip := net.ParseIP(remote.IP)
		if ip != nil {
			// Update the session's remote RTP address
			session.mu.Lock()
			session.RemoteRTPAddr = &net.UDPAddr{IP: ip, Port: remote.Port}
			session.mu.Unlock()
			logBridge("sip", "softphone RTP address=%s:%d (browser mic will be sent here)", remote.IP, remote.Port)
		} else {
			logBridge("sip", "invalid softphone IP in SDP: %q", remote.IP)
		}
	} else {
		logBridge("sip", "no RTP address in INVITE SDP (ip=%q port=%d)", remote.IP, remote.Port)
	}

	// Detect codec support
	sipCodecSupport, err := localsdp.DetectCodecSupport(req.Body)
	if err != nil {
		logBridge("sip", "codec detection failed: %v (fallback to PCMU)", err)
		sipCodecSupport = localsdp.CodecSupport{PCMU: true}
	}

	preferOpus := sipCodecSupport.Opus
	if preferOpus {
		logBridge("codec", "✓ Codec negotiation: SIP supports Opus → PASSTHROUGH mode")
		session.MediaPath = MediaPathOpusPassthrough
	} else {
		logBridge("codec", "✗ Codec negotiation: SIP only PCMU → TRANSCODING mode (PCMU↔Opus)")
		session.MediaPath = MediaPathPCMUTranscode
	}

	// Generate RTP Answer using the SESSION'S RTP LISTENER PORT
	answer, err := localsdp.GenerateRTPAnswerWithCodec(req.Body, localsdp.RTPAnswerParams{
		UnicastAddress: s.sessionConfig.UnicastAddress,
		RTPPort:        session.RTPListener.Port(),
	}, preferOpus)
	if err != nil {
		logBridge("sip", "generate SDP answer failed: %v", err)
		metricsCollector.EndCall(req.CallID)
		// Terminate call manually since accepted=true
		callManager.TerminateCall(req.CallID)
		return nil, "", err
	}

	// Register cleanup function
	callManager.AddCleanupRef(req.CallID, func() {
		logBridge("sip", "cleanup inbound call CallID=%s", req.CallID)
	})

	logBridge("sip", "200 OK with SDP (our RTP port=%d) callID=%s", session.RTPListener.Port(), req.CallID)
	logBridge("metrics", "call started: CallID=%s", req.CallID)

	// Start receiving RTP from SIP/Softphone and forwarding to WebRTC
	go func() {
		seqNum := uint16(rand.Uint32() % 0xffff)
		trackSSRC := session.TrackWriter.GetSSRC()

		if session.MediaPath == MediaPathOpusPassthrough {
			logBridge("codec", "Starting RTP Listener (Opus Passthrough) for CallID=%s SSRC=%d", req.CallID, trackSSRC)
			// Context for the listener loop - using Background relying on Close() to terminate
			err := session.RTPListener.Serve(context.Background(), &sipOpusPassthroughForwarder{
				trackWriter: session.TrackWriter,
				trackSSRC:   trackSSRC,
				seqNum:      seqNum,
				firstPacket: false,
			})
			if err != nil {
				logBridge("sip", "RTP Listener stopped for CallID=%s: %v", req.CallID, err)
			}
		} else {
			// Transcoding Path for Inbound (PCMU -> Opus)
			logBridge("codec", "Starting RTP Listener (PCMU Transcoding) for CallID=%s SSRC=%d", req.CallID, trackSSRC)

			pcmuToOpusTranscoder, err := codec.NewZeroAllocPCMUToOpusTranscoder()
			if err != nil {
				logBridge("error", "Failed to create PCMU transcoder: %v", err)
				return
			}

			err = session.RTPListener.Serve(context.Background(), &sipCodecForwarder{
				trackWriter: session.TrackWriter,
				transcoder:  pcmuToOpusTranscoder,
				trackSSRC:   trackSSRC,
				seqNum:      seqNum,
				tsCounter:   0,
			})
			if err != nil {
				logBridge("sip", "RTP Listener (Transcoding) stopped for CallID=%s: %v", req.CallID, err)
			}
		}
	}()

	_ = callMetrics

	return answer, localTag, nil
}

func (s *SIPCallbacks) HandleRegister(ctx context.Context, req ports.RegisterRequest) error {
	logBridge("sip", "REGISTER from=%s contact=%s expires=%d", req.From, req.Contact, req.Expires)

	// Extract username and AOR from From header (sip:user@domain or <sip:user@domain>)
	from := strings.TrimPrefix(req.From, "From: ")
	from = strings.TrimPrefix(from, "<")
	from = strings.TrimSuffix(from, ">")
	from = strings.TrimPrefix(from, "sip:")

	// Get username (before @) and full AOR
	parts := strings.Split(from, "@")
	if len(parts) < 1 {
		return fmt.Errorf("invalid From header")
	}
	username := parts[0]
	// Extract AOR from To header (the identity being registered)
	to := strings.TrimPrefix(req.To, "To: ")
	to = strings.TrimPrefix(to, "<")
	to = strings.TrimSuffix(to, ">")
	to = strings.TrimPrefix(to, "sip:")
	// Remove any parameters from AOR (;tag=xxx)
	if idx := strings.Index(to, ";"); idx > 0 {
		to = to[:idx]
	}
	aor := to // Use To header as the AOR

	// Clean up contact - remove "Contact: " prefix if present
	contact := req.Contact
	contact = strings.TrimPrefix(contact, "Contact: ")
	contact = strings.TrimSpace(contact)

	// Register this contact with AOR
	s.sipRegistrar.Register(username, aor, contact, req.Expires)

	return nil
}

func (s *SIPCallbacks) HandleBye(ctx context.Context, req ports.ByeRequest) {
	logBridge("sip", "BYE from=%s to=%s callID=%s", req.From, req.To, req.CallID)

	// Check state existence implicitly by calling TerminateCall
	// state, exists := callManager.GetState(req.CallID)

	// End metrics tracking
	cm := metricsCollector.EndCall(req.CallID)

	// Terminate the call (runs cleanup and closes session)
	callManager.TerminateCall(req.CallID)

	// Always notify browser if we have a callID, even if metrics were already cleaned up
	// This ensures the UI updates even if there's a race condition or partial state
	_ = wsClientHub.Send(WSMessage{Type: "call-ended", Data: json.RawMessage(fmt.Sprintf(`{"callId":"%s"}`, req.CallID))})

	if cm != nil {
		logBridge("sip", "executing cleanup for CallID=%s", req.CallID)
		logBridge("metrics", "call ended: CallID=%s duration=%v packets_sent=%d packets_recv=%d avg_transcode_lat=%.2fms",
			req.CallID, cm.Duration(), cm.PacketsSent.Load(), cm.PacketsRecv.Load(),
			float64(cm.AvgTranscodeLatency().Microseconds())/1000.0)
	} else {
		logBridge("sip", "no active call found for CallID=%s (or metrics missing)", req.CallID)
	}
}
