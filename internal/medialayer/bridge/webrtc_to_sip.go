// Package bridge provides use cases for bridging WebRTC to SIP (outbound calls).
package bridge

import (
	"context"
	"fmt"

	"alexander/sip-stack/internal/medialayer/domain"
	"alexander/sip-stack/internal/medialayer/ports"
	"alexander/sip-stack/internal/medialayer/sdp"
	"alexander/sip-stack/internal/medialayer/webrtc"
)

// WebRTCToSIPConfig configures the WebRTC-to-SIP bridge (outbound call).
type WebRTCToSIPConfig struct {
	// WebRTCConfig is passed to the WebRTC peer connection.
	WebRTCConfig webrtc.Config
	// SDPRewriter optionally rewrites the offer for SIP gateway (e.g. FreeSWITCH).
	SDPRewriter ports.SDPRewriter
}

// WebRTCToSIP bridges WebRTC (offer/answer) to SIP INVITE: create WebRTC offer, send INVITE with offer, set remote description from 200 OK.
type WebRTCToSIP struct {
	cfg WebRTCToSIPConfig
}

// NewWebRTCToSIP creates a WebRTC-to-SIP bridge.
func NewWebRTCToSIP(cfg WebRTCToSIPConfig) *WebRTCToSIP {
	return &WebRTCToSIP{cfg: cfg}
}

// Call places an outbound call: creates WebRTC offer, sends INVITE with (optionally rewritten) offer, returns session with remote description set from 200 OK.
// The caller should add tracks, set OnTrack, and close the session when done.
func (b *WebRTCToSIP) Call(ctx context.Context, sipClient ports.SIPClient, extension string, webrtcSession ports.WebRTCSession) (*domain.SessionDescription, error) {
	offer, err := webrtcSession.CreateOffer(ctx)
	if err != nil {
		return nil, fmt.Errorf("create offer: %w", err)
	}
	offerSDP := string(offer.SDP)
	if b.cfg.SDPRewriter != nil {
		offerSDP, err = b.cfg.SDPRewriter.RewriteOffer(ctx, offerSDP)
		if err != nil {
			return nil, fmt.Errorf("rewrite offer: %w", err)
		}
	}
	answerBytes, _, err := sipClient.Invite(ctx, extension, []byte(offerSDP))
	if err != nil {
		return nil, fmt.Errorf("invite: %w", err)
	}
	answerSDP := string(answerBytes)
	// Some gateways expect a=mid:0 in the answer.
	answerSDP = sdp.EnsureMidInAnswer(answerSDP)
	answer := &domain.SessionDescription{Type: "answer", SDP: []byte(answerSDP)}
	if err := webrtcSession.SetRemoteDescription(ctx, answer); err != nil {
		return nil, fmt.Errorf("set remote description: %w", err)
	}
	return answer, nil
}
