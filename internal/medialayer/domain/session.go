// Package domain defines core types and concepts for the media layer.
package domain

import "context"

// SessionDescription represents an SDP offer or answer (opaque bytes).
type SessionDescription struct {
	Type string // "offer" or "answer"
	SDP  []byte
}

// MediaKind indicates audio or video.
type MediaKind string

const (
	MediaKindAudio MediaKind = "audio"
	MediaKindVideo MediaKind = "video"
)

// CallState represents the lifecycle of a SIP/WebRTC call.
type CallState string

const (
	CallStateIdle       CallState = "idle"
	CallStateInviting   CallState = "inviting"
	CallStateRinging    CallState = "ringing"
	CallStateConnecting CallState = "connecting"
	CallStateActive     CallState = "active"
	CallStateEnded      CallState = "ended"
)

// RTPWriter writes RTP packets (e.g., to a WebRTC track or UDP).
type RTPWriter interface {
	WriteRTP(ctx context.Context, packet []byte) (int, error)
	GetSSRC() uint32 // Get the SSRC of the RTP sender
}

// RTPReader reads RTP packets (e.g., from a WebRTC track or UDP).
type RTPReader interface {
	ReadRTP(ctx context.Context) ([]byte, error)
}

// TrackHandler is called when a remote track is received (e.g., WebRTC OnTrack).
type TrackHandler func(ctx context.Context, kind MediaKind, reader RTPReader)
