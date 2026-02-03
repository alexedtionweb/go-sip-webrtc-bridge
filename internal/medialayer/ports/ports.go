// Package ports defines interfaces for the media layer (dependency inversion).
package ports

import (
	"context"

	"alexander/sip-stack/internal/medialayer/domain"
)

// SDPRewriter transforms SDP for SIP gateway compatibility (e.g., FreeSWITCH).
type SDPRewriter interface {
	RewriteOffer(ctx context.Context, sdp string) (string, error)
	RewriteAnswer(ctx context.Context, sdp string) (string, error)
}

// WebRTCSession represents a WebRTC peer connection: create offer/answer, set remote, handle tracks.
type WebRTCSession interface {
	// CreateOffer creates a new offer. Caller sets it as local description.
	CreateOffer(ctx context.Context) (*domain.SessionDescription, error)
	// CreateAnswer creates an answer from a remote offer. Caller sets remote then local.
	CreateAnswer(ctx context.Context, offer *domain.SessionDescription) (*domain.SessionDescription, error)
	// SetLocalDescription sets the local SDP (offer or answer).
	SetLocalDescription(ctx context.Context, desc *domain.SessionDescription) error
	// SetRemoteDescription sets the remote SDP (answer or offer).
	SetRemoteDescription(ctx context.Context, desc *domain.SessionDescription) error
	// OnTrack registers a handler for incoming media tracks.
	OnTrack(handler domain.TrackHandler)
	// AddAudioTrack adds a local audio track and returns a writer for RTP.
	AddAudioTrack(ctx context.Context, codec string) (domain.RTPWriter, error)
	// Close closes the peer connection and releases resources.
	Close() error
}

// SIPServer handles incoming SIP requests (INVITE, BYE, ACK). Used for SIP-to-WebRTC.
type SIPServer interface {
	// OnInvite is called for each INVITE. Handler returns SDP answer body, local tag for To header, and optional error.
	OnInvite(handler func(ctx context.Context, req InviteRequest) (answer []byte, tag string, err error))
	// OnBye is called when a BYE request is received. Handler should cleanup resources.
	OnBye(handler func(ctx context.Context, req ByeRequest))
	// ListenAndServe starts listening on the given network and address. Blocks until context is cancelled.
	ListenAndServe(ctx context.Context, network, address string) error
}

// InviteRequest contains the parsed INVITE request for the server handler.
type InviteRequest struct {
	From    string
	To      string
	Body    []byte // SDP offer
	Contact string
	CallID  string // SIP Call-ID header
	Ringing func() // Callback to send 180 Ringing
}

// ByeRequest contains the parsed BYE request for the server handler.
type ByeRequest struct {
	From    string
	To      string
	CallID  string
	Contact string
}

// RegisterRequest contains the parsed REGISTER request for the server handler.
type RegisterRequest struct {
	From    string
	To      string
	Contact string
	Expires int // Registration expiration in seconds
}

// SIPClient sends SIP requests (e.g., INVITE over WebSocket). Used for WebRTC-to-SIP.
type SIPClient interface {
	// Invite sends an INVITE with the given SDP offer to the target extension. OnOK is called with SDP answer.
	// Returns the answer SDP and the SIP Call-ID used for the dialog.
	Invite(ctx context.Context, extension string, offer []byte) (answer []byte, callID string, err error)
	// OnOK registers a one-shot handler for 200 OK body (SDP answer). Used by Invite.
	OnOK(handler func(body string))
	// Bye sends a BYE request to terminate the call (for outbound calls).
	// If context is provided with specific dialog details, use them.
	Bye(ctx context.Context, callID string) error
	// Close closes the client and releases resources.
	Close() error
}
