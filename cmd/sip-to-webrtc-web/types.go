package main

import (
	"context"
	"encoding/json"
	"net"
	"sync"

	"alexander/sip-stack/internal/medialayer/bridge"
	"alexander/sip-stack/internal/medialayer/domain"
	"alexander/sip-stack/internal/medialayer/ports"
	medialayerwebrtc "alexander/sip-stack/internal/medialayer/webrtc"

	"github.com/gorilla/websocket"
)

// Signaling message types
// (extend as needed for offer, answer, ice, call, incoming-call, etc.)
type WSMessage struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

type CallRequest struct {
	Destination string `json:"destination"`
}

type OfferMessage struct {
	SDP string `json:"sdp"`
}

type AnswerMessage struct {
	SDP string `json:"sdp"`
}

type ICECandidate struct {
	Candidate string `json:"candidate"`
}

type IncomingCallMessage struct {
	ID     string `json:"id"`
	CallID string `json:"callId"`
	From   string `json:"from"`
	To     string `json:"to"`
}

type CallDecisionMessage struct {
	ID     string `json:"id"`
	Action string `json:"action"` // "accept" | "reject"
}

// DTMFEvent represents a DTMF tone event
type DTMFEvent struct {
	Tone      byte
	Duration  uint16
	Timestamp uint32
}

// MediaPath represents the media processing path
type MediaPath int

const (
	MediaPathOpusPassthrough MediaPath = iota // No transcoding - Opus RTP passthrough
	MediaPathPCMUTranscode                    // PCMU ↔ Opus transcoding
)

// callState tracks bidirectional call information for hangup coordination
type callState struct {
	SIPCallID       string
	WebRTCSession   *medialayerwebrtc.Session
	SIPClient       ports.SIPClient
	SIPClientCancel context.CancelFunc
	DTMFChan        chan DTMFEvent // Channel for DTMF events
	MediaPath       MediaPath      // Codec path: passthrough vs transcoding

	// Media resources
	RTPListener       *bridge.RTPListener
	RemoteRTPAddr     *net.UDPAddr
	TrackWriter       domain.RTPWriter
	OutboundUDP       *net.UDPConn
	outboundRTPWriter domain.RTPWriter // For outbound calls (Browser -> SIP)

	// SIP Dialog info for BYE
	RemoteURI string // The recipient URI for BYE (usually from Contact header)
	FromTag   string // The From tag used in INVITE
	ToTag     string // The To tag received in 200 OK
	Extension string // The original extension dialed (for To header construction)
	mu        sync.Mutex
}

type pendingCall struct {
	ID       string
	From     string
	To       string
	decision chan string
}

type wsHub struct {
	mu   sync.Mutex
	conn *websocket.Conn
}

func (h *wsHub) Set(conn *websocket.Conn) {
	h.mu.Lock()
	old := h.conn
	h.conn = conn
	h.mu.Unlock()
	if old != nil && old != conn {
		_ = old.Close()
	}
}

func (h *wsHub) Clear(conn *websocket.Conn) {
	h.mu.Lock()
	if h.conn == conn {
		h.conn = nil
	}
	h.mu.Unlock()
}

func (h *wsHub) HasConn() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conn != nil
}

func (h *wsHub) Send(msg WSMessage) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conn == nil {
		// return fmt.Errorf("no websocket client")
		// Silently ignore if no client connected, or return nil
		return nil
	}
	return h.conn.WriteJSON(msg)
}
