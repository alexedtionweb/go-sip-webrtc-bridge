package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"time"

	"alexander/sip-stack/internal/medialayer/bridge"
	"alexander/sip-stack/internal/medialayer/ports"
	localsdp "alexander/sip-stack/internal/medialayer/sdp"
	sipserver "alexander/sip-stack/internal/medialayer/sip"

	"github.com/google/uuid"
)

type SIPCallbacks struct {
	rtpListener   *bridge.RTPListener
	sipRegistrar  *sipRegistrar
	addr          string
	remoteRTPAddr **net.UDPAddr // Pointer to pointer or just update the global/shared variable?
	// In main.go, remoteRTPAddr is updated protected by remoteRTPMu.
	// We can't access local variables of main easily.
	// We should probably rely on asetter or global if not passed.
}

// Ensure we have access to remoteRTPAddr and remoteRTPMu which were local variables in main.
// I will move them to globals.go as they are shared with ws.OnTrack which is also in main.

func (s *SIPCallbacks) HandleInvite(ctx context.Context, req ports.InviteRequest) ([]byte, error) {
	logBridge("sip", "INVITE from=%s to=%s callID=%s body_len=%d", req.From, req.To, req.CallID, len(req.Body))

	// Start metrics tracking for this call
	callMetrics := metricsCollector.StartCall(req.CallID)

	inboundMu.Lock()
	if inboundPending != nil {
		inboundMu.Unlock()
		metricsCollector.EndCall(req.CallID) // Cleanup metrics
		return nil, sipserver.NewStatusError(486, "Busy Here")
	}
	pending := &pendingCall{
		ID:       uuid.NewString(),
		From:     req.From,
		To:       req.To,
		decision: make(chan string, 1),
	}
	inboundPending = pending
	inboundMu.Unlock()

	defer func() {
		inboundMu.Lock()
		if inboundPending == pending {
			inboundPending = nil
		}
		inboundMu.Unlock()
	}()

	if !wsClientHub.HasConn() {
		metricsCollector.EndCall(req.CallID) // Cleanup metrics
		return nil, sipserver.NewStatusError(480, "Temporarily Unavailable")
	}

	data, _ := json.Marshal(IncomingCallMessage{
		ID:   pending.ID,
		From: pending.From,
		To:   pending.To,
	})
	_ = wsClientHub.Send(WSMessage{Type: "incoming-call", Data: data})

	// Send 180 Ringing to let the caller know we are alerting the user
	if req.Ringing != nil {
		req.Ringing()
	}

	select {
	case decision := <-pending.decision:
		if decision != "accept" {
			metricsCollector.EndCall(req.CallID) // Cleanup metrics
			return nil, sipserver.NewStatusError(486, "Busy Here")
		}
	case <-time.After(30 * time.Second):
		metricsCollector.EndCall(req.CallID) // Cleanup metrics
		return nil, sipserver.NewStatusError(408, "Request Timeout")
	}

	remote, err := localsdp.ParseRemoteRTPAddress(req.Body)
	if err != nil {
		logBridge("sip", "parse INVITE SDP failed: %v", err)
	} else if remote.IP != "" && remote.Port > 0 {
		ip := net.ParseIP(remote.IP)
		if ip != nil {
			remoteRTPAddr.Store(&net.UDPAddr{IP: ip, Port: remote.Port})
			logBridge("sip", "softphone RTP address=%s:%d (browser mic will be sent here)", remote.IP, remote.Port)
		} else {
			logBridge("sip", "invalid softphone IP in SDP: %q", remote.IP)
		}
	} else {
		logBridge("sip", "no RTP address in INVITE SDP (ip=%q port=%d)", remote.IP, remote.Port)
	}

	// Detect codec support in SIP offer
	sipCodecSupport, err := localsdp.DetectCodecSupport(req.Body)
	if err != nil {
		logBridge("sip", "codec detection failed: %v (fallback to PCMU)", err)
		sipCodecSupport = localsdp.CodecSupport{PCMU: true}
	}

	// WebRTC always supports Opus
	preferOpus := sipCodecSupport.Opus
	if preferOpus {
		logBridge("codec", "✓ Codec negotiation: SIP supports Opus → PASSTHROUGH mode (no transcoding)")
	} else {
		logBridge("codec", "✗ Codec negotiation: SIP only PCMU → TRANSCODING mode (PCMU↔Opus)")
	}

	answer, err := localsdp.GenerateRTPAnswerWithCodec(req.Body, localsdp.RTPAnswerParams{
		UnicastAddress: s.addr,
		RTPPort:        s.rtpListener.Port(),
	}, preferOpus)
	if err != nil {
		logBridge("sip", "generate SDP answer failed: %v", err)
		metricsCollector.EndCall(req.CallID) // Cleanup metrics
		return nil, err
	}

	// Register cleanup function for this call
	callManager.AddCleanupRef(req.CallID, func() {
		// Cleanup for inbound calls is minimal since we use shared resources
		logBridge("sip", "cleanup inbound call CallID=%s", req.CallID)
	})

	logBridge("sip", "200 OK with SDP (our RTP port=%d) callID=%s", s.rtpListener.Port(), req.CallID)
	logBridge("metrics", "call started: CallID=%s", req.CallID)

	_ = callMetrics

	return answer, nil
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

	state, exists := callManager.GetState(req.CallID)
	if exists && state != nil {
		state.mu.Lock()
		// Clear outbound session if this was an outbound call
		outboundMu.Lock()
		if outboundSession != nil && state.WebRTCSession != nil && outboundSession == state.WebRTCSession {
			if outboundCancel != nil {
				outboundCancel()
				outboundCancel = nil
			}
			outboundTrackWriter = nil
			if outboundSenderConn != nil {
				_ = outboundSenderConn.Close()
				outboundSenderConn = nil
			}
			outboundCallID = ""
			// Do NOT close shared session
			outboundSession = nil

			// Notify browser of hangup
			_ = wsClientHub.Send(WSMessage{Type: "hangup"})
		}
		outboundMu.Unlock()
		state.mu.Unlock()
	}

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
	} else if !exists {
		logBridge("sip", "no active call found for CallID=%s", req.CallID)
	}
}
