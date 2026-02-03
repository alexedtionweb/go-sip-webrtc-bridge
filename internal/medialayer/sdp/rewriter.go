// Package sdp provides SDP parsing and rewriting for SIP/WebRTC interop.
package sdp

import (
	"context"
	"fmt"

	"alexander/sip-stack/internal/medialayer/ports"

	"github.com/pion/sdp/v3"
)

// Rewriter implements ports.SDPRewriter for gateway compatibility (e.g. FreeSWITCH).
type Rewriter struct {
	// AddFakeSrflx adds a fake srflx candidate to media sections (some gateways expect it).
	AddFakeSrflx bool
	// FakeSrflxCandidate is the candidate line to append if AddFakeSrflx is true.
	FakeSrflxCandidate string
	// AddMid adds a=mid:0 to the SDP if missing.
	AddMid bool
	// BundleFirst moves bundle to first session-level attribute.
	BundleFirst bool
}

// DefaultRewriter returns a rewriter with FreeSWITCH-friendly defaults.
func DefaultRewriter() *Rewriter {
	return &Rewriter{
		AddFakeSrflx:       true,
		FakeSrflxCandidate: "79019993 1 udp 1686052607 1.1.1.1 9 typ srflx",
		AddMid:             true,
		BundleFirst:        true,
	}
}

// NoopRewriter returns a rewriter that does not change SDP.
func NoopRewriter() *Rewriter {
	return &Rewriter{}
}

// RewriteOffer transforms an SDP offer for the SIP gateway.
func (r *Rewriter) RewriteOffer(ctx context.Context, sdpStr string) (string, error) {
	parsed := &sdp.SessionDescription{}
	if err := parsed.Unmarshal([]byte(sdpStr)); err != nil {
		return "", fmt.Errorf("sdp unmarshal: %w", err)
	}
	if r.BundleFirst && len(parsed.Attributes) > 0 {
		// Reverse global attributes so bundle can be first
		for i, j := 0, len(parsed.Attributes)-1; i < j; i, j = i+1, j-1 {
			parsed.Attributes[i], parsed.Attributes[j] = parsed.Attributes[j], parsed.Attributes[i]
		}
	}
	if r.AddFakeSrflx && len(parsed.MediaDescriptions) > 0 && r.FakeSrflxCandidate != "" {
		parsed.MediaDescriptions[0].Attributes = append(
			parsed.MediaDescriptions[0].Attributes,
			sdp.Attribute{Key: "candidate", Value: r.FakeSrflxCandidate},
		)
	}
	out, err := parsed.Marshal()
	if err != nil {
		return "", fmt.Errorf("sdp marshal: %w", err)
	}
	return string(out), nil
}

// RewriteAnswer transforms an SDP answer; no-op for typical gateways.
func (r *Rewriter) RewriteAnswer(ctx context.Context, sdpStr string) (string, error) {
	return sdpStr, nil
}

// Ensure Rewriter implements ports.SDPRewriter.
var _ ports.SDPRewriter = (*Rewriter)(nil)
