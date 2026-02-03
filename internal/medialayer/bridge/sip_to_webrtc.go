// Package bridge provides use cases for bridging SIP and WebRTC media.
package bridge

import (
	"context"
	"fmt"
	"net"
	"sync"

	"alexander/sip-stack/internal/medialayer/ports"
	"alexander/sip-stack/internal/medialayer/sdp"
	"alexander/sip-stack/internal/medialayer/sip"
	"alexander/sip-stack/internal/medialayer/webrtc"
)

// SIPToWebRTCConfig configures the SIP-to-WebRTC bridge.
type SIPToWebRTCConfig struct {
	// UnicastAddress is the public IP for SDP (e.g. for SIP side RTP).
	UnicastAddress string
	// SIPListen is the address for SIP server (e.g. "0.0.0.0:5060").
	SIPListen string
	// SIPPort is the port for Contact header (default 5060).
	SIPPort int
	// WebRTCConfig is passed to the WebRTC peer connection.
	WebRTCConfig webrtc.Config
}

// SIPToWebRTC bridges incoming SIP INVITEs to WebRTC: SIP sends SDP offer, we return RTP-based SDP answer and bridge RTP to a WebRTC track.
type SIPToWebRTC struct {
	cfg    SIPToWebRTCConfig
	server ports.SIPServer
	mu     sync.Mutex
	// per-call: RTP listener and its cancel
	rtpListeners map[string]context.CancelFunc
}

// NewSIPToWebRTC creates a SIP-to-WebRTC bridge. Call Run to start the SIP server.
func NewSIPToWebRTC(cfg SIPToWebRTCConfig) (*SIPToWebRTC, error) {
	port := cfg.SIPPort
	if port == 0 {
		port = 5060
	}
	srv, err := sip.NewServer(sip.ServerConfig{
		ContactHost: cfg.UnicastAddress,
		ContactPort: port,
	})
	if err != nil {
		return nil, fmt.Errorf("sip server: %w", err)
	}
	b := &SIPToWebRTC{cfg: cfg, server: srv, rtpListeners: make(map[string]context.CancelFunc)}
	srv.OnInvite(b.handleInvite)
	return b, nil
}

func (b *SIPToWebRTC) handleInvite(ctx context.Context, req ports.InviteRequest) ([]byte, string, error) {
	// Create WebRTC peer connection with local audio track for receiving RTP from SIP.
	ws, err := webrtc.NewSession(b.cfg.WebRTCConfig)
	if err != nil {
		return nil, "", fmt.Errorf("webrtc session: %w", err)
	}
	writer, err := ws.AddAudioTrack(ctx, "audio/PCMU")
	if err != nil {
		_ = ws.Close()
		return nil, "", fmt.Errorf("add audio track: %w", err)
	}
	rtpListener, err := NewRTPListener("0.0.0.0:0")
	if err != nil {
		_ = ws.Close()
		return nil, "", fmt.Errorf("rtp listener: %w", err)
	}
	answer, err := sdp.GenerateRTPAnswer(req.Body, sdp.RTPAnswerParams{
		UnicastAddress: b.cfg.UnicastAddress,
		RTPPort:        rtpListener.Port(),
	})
	if err != nil {
		_ = rtpListener.Close()
		_ = ws.Close()
		return nil, "", fmt.Errorf("generate sdp answer: %w", err)
	}
	callCtx, cancel := context.WithCancel(context.Background())
	b.mu.Lock()
	b.rtpListeners[req.From] = cancel
	b.mu.Unlock()
	go func() {
		defer cancel()
		_ = rtpListener.Serve(callCtx, writer)
	}()
	go func() {
		<-callCtx.Done()
		_ = rtpListener.Close()
		_ = ws.Close()
		b.mu.Lock()
		delete(b.rtpListeners, req.From)
		b.mu.Unlock()
	}()
	return answer, "", nil
}

// Run starts the SIP server. Blocks until context is cancelled.
func (b *SIPToWebRTC) Run(ctx context.Context) error {
	return b.server.ListenAndServe(ctx, "udp", b.cfg.SIPListen)
}

// ResolveUnicastAddress tries to get a non-loopback IPv4 address for UnicastAddress.
// If none is found (e.g. localhost-only), returns 127.0.0.1 so SDP is valid for same-machine testing.
func ResolveUnicastAddress(prefer string) string {
	if prefer != "" && prefer != "0.0.0.0" {
		return prefer
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return "127.0.0.1"
	}
	for _, a := range addrs {
		if ipnet, ok := a.(*net.IPNet); ok && !ipnet.IP.IsLoopback() && ipnet.IP.To4() != nil {
			return ipnet.IP.String()
		}
	}
	// No LAN interface: use loopback so localhost testing works (SDP must not be 0.0.0.0).
	return "127.0.0.1"
}
