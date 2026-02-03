// Package webrtc provides WebRTC session implementation using Pion.
package webrtc

import (
	"context"
	"fmt"
	"net"
	"sync"
	"unsafe"

	"alexander/sip-stack/internal/medialayer/domain"
	"alexander/sip-stack/internal/medialayer/ports"

	"github.com/pion/ice/v4"
	"github.com/pion/logging"
	"github.com/pion/webrtc/v4"
)

// Config holds WebRTC peer connection configuration.
type Config struct {
	ICEServers []string // e.g. []string{"stun:stun.l.google.com:19302"}
	// NAT1To1IP, when set (e.g. "127.0.0.1" for localhost), replaces host ICE candidates with this IP so browser and bridge can connect on the same machine.
	NAT1To1IP string
}

// Session implements ports.WebRTCSession using Pion WebRTC.
type Session struct {
	pc     *webrtc.PeerConnection
	config Config
	mu     sync.Mutex
	// udpMux, when set, is the ICE UDPMux bound to 127.0.0.1 (localhost mode); closed in Close().
	udpMux ice.UDPMux
	// tcpListener, when set, is the ICE TCP listener for localhost mode; closed in Close().
	tcpListener net.Listener
}

// NewSession creates a new WebRTC session with the given config.
func NewSession(config Config) (*Session, error) {
	pcConfig := webrtc.Configuration{}
	// In localhost mode, skip STUN so we only use host candidates (127.0.0.1); srflx candidates from STUN fail on loopback.
	if config.NAT1To1IP == "" && len(config.ICEServers) > 0 {
		pcConfig.ICEServers = make([]webrtc.ICEServer, 0, len(config.ICEServers))
		for _, u := range config.ICEServers {
			pcConfig.ICEServers = append(pcConfig.ICEServers, webrtc.ICEServer{URLs: []string{u}})
		}
	}
	var api *webrtc.API
	var udpMux ice.UDPMux
	var tcpListener net.Listener
	if config.NAT1To1IP != "" {
		se := webrtc.SettingEngine{}
		if err := se.SetICEAddressRewriteRules(webrtc.ICEAddressRewriteRule{
			External:        []string{config.NAT1To1IP},
			AsCandidateType: webrtc.ICECandidateTypeHost,
			Mode:            webrtc.ICEAddressRewriteReplace,
		}); err != nil {
			return nil, fmt.Errorf("webrtc ICE address rewrite: %w", err)
		}
		// Gather both UDP and TCP host candidates on 127.0.0.1 so browser can connect (TCP often works when UDP is blocked on Windows).
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeTCP4})
		// Bind ICE UDP to 127.0.0.1.
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			return nil, fmt.Errorf("webrtc ICE UDP listen: %w", err)
		}
		logger := logging.NewDefaultLoggerFactory().NewLogger("ice")
		udpMux = webrtc.NewICEUDPMux(logger, conn)
		se.SetICEUDPMux(udpMux)
		// Bind ICE TCP to 127.0.0.1 as fallback (Windows firewall often allows TCP loopback when UDP fails).
		tcpListener, err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			_ = udpMux.Close()
			return nil, fmt.Errorf("webrtc ICE TCP listen: %w", err)
		}
		tcpMux := webrtc.NewICETCPMux(logger, tcpListener, 8192)
		se.SetICETCPMux(tcpMux)
		api = webrtc.NewAPI(webrtc.WithSettingEngine(se))
	}
	var pc *webrtc.PeerConnection
	var err error
	if api != nil {
		pc, err = api.NewPeerConnection(pcConfig)
	} else {
		pc, err = webrtc.NewPeerConnection(pcConfig)
	}
	if err != nil {
		if udpMux != nil {
			_ = udpMux.Close()
		}
		if tcpListener != nil {
			_ = tcpListener.Close()
		}
		return nil, fmt.Errorf("webrtc new peer connection: %w", err)
	}
	return &Session{pc: pc, config: config, udpMux: udpMux, tcpListener: tcpListener}, nil
}

// CreateOffer creates a new SDP offer.
func (s *Session) CreateOffer(ctx context.Context) (*domain.SessionDescription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pc == nil {
		return nil, fmt.Errorf("peer connection closed")
	}
	offer, err := s.pc.CreateOffer(nil)
	if err != nil {
		return nil, fmt.Errorf("create offer: %w", err)
	}
	if err := s.pc.SetLocalDescription(offer); err != nil {
		return nil, fmt.Errorf("set local description: %w", err)
	}
	return &domain.SessionDescription{Type: "offer", SDP: []byte(offer.SDP)}, nil
}

// CreateAnswer creates an SDP answer from the remote offer.
func (s *Session) CreateAnswer(ctx context.Context, offer *domain.SessionDescription) (*domain.SessionDescription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pc == nil {
		return nil, fmt.Errorf("peer connection closed")
	}
	remote := webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  string(offer.SDP),
	}
	if err := s.pc.SetRemoteDescription(remote); err != nil {
		return nil, fmt.Errorf("set remote description: %w", err)
	}
	answer, err := s.pc.CreateAnswer(nil)
	if err != nil {
		return nil, fmt.Errorf("create answer: %w", err)
	}
	if err := s.pc.SetLocalDescription(answer); err != nil {
		return nil, fmt.Errorf("set local description: %w", err)
	}
	return &domain.SessionDescription{Type: "answer", SDP: []byte(answer.SDP)}, nil
}

// SetLocalDescription sets the local SDP (offer or answer).
func (s *Session) SetLocalDescription(ctx context.Context, desc *domain.SessionDescription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pc == nil {
		return fmt.Errorf("peer connection closed")
	}
	sdpType := webrtc.SDPTypeOffer
	if desc.Type == "answer" {
		sdpType = webrtc.SDPTypeAnswer
	}
	return s.pc.SetLocalDescription(webrtc.SessionDescription{Type: sdpType, SDP: string(desc.SDP)})
}

// SetRemoteDescription sets the remote SDP (answer or offer).
func (s *Session) SetRemoteDescription(ctx context.Context, desc *domain.SessionDescription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pc == nil {
		return fmt.Errorf("peer connection closed")
	}
	sdpType := webrtc.SDPTypeAnswer
	if desc.Type == "offer" {
		sdpType = webrtc.SDPTypeOffer
	}
	return s.pc.SetRemoteDescription(webrtc.SessionDescription{Type: sdpType, SDP: string(desc.SDP)})
}

// OnTrack registers a handler for incoming media tracks.
func (s *Session) OnTrack(handler domain.TrackHandler) {
	s.pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		kind := domain.MediaKindAudio
		if track.Kind() == webrtc.RTPCodecTypeVideo {
			kind = domain.MediaKindVideo
		}
		reader := &trackReader{track: track}
		handler(context.Background(), kind, reader)
	})
}

// AddAudioTrack adds a local audio track and returns an RTP writer.
func (s *Session) AddAudioTrack(ctx context.Context, codec string) (domain.RTPWriter, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pc == nil {
		return nil, fmt.Errorf("peer connection closed")
	}
	mime := webrtc.MimeTypePCMU
	if codec != "" {
		mime = codec
	}
	track, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: mime},
		"audio",
		"pion",
	)
	if err != nil {
		return nil, fmt.Errorf("new track: %w", err)
	}
	if _, err = s.pc.AddTrack(track); err != nil {
		return nil, fmt.Errorf("add track: %w", err)
	}
	return &trackWriter{track: track}, nil
}

// Close closes the peer connection and the ICE UDPMux/TCP listener if set (localhost mode).
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var err error
	if s.pc != nil {
		err = s.pc.Close()
		s.pc = nil
	}
	if s.udpMux != nil {
		if closeErr := s.udpMux.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
		s.udpMux = nil
	}
	if s.tcpListener != nil {
		if closeErr := s.tcpListener.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
		s.tcpListener = nil
	}
	return err
}

// PeerConnection returns the underlying Pion PeerConnection for advanced use (e.g. ICE state, GatheringCompletePromise).
func (s *Session) PeerConnection() *webrtc.PeerConnection {
	return s.pc
}

// LocalDescription returns the current local SDP (offer or answer), e.g. after ICE gathering.
func (s *Session) LocalDescription() (*domain.SessionDescription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pc == nil {
		return nil, fmt.Errorf("peer connection closed")
	}
	desc := s.pc.LocalDescription()
	if desc == nil {
		return nil, fmt.Errorf("no local description set")
	}
	typ := "offer"
	if desc.Type == webrtc.SDPTypeAnswer {
		typ = "answer"
	}
	return &domain.SessionDescription{Type: typ, SDP: []byte(desc.SDP)}, nil
}

type trackReader struct {
	track *webrtc.TrackRemote
}

func (r *trackReader) ReadRTP(ctx context.Context) ([]byte, error) {
	packet, _, err := r.track.ReadRTP()
	if err != nil {
		return nil, err
	}
	buf, err := packet.Marshal()
	if err != nil {
		return nil, err
	}
	return buf, nil
}

type trackWriter struct {
	track *webrtc.TrackLocalStaticRTP
}

func (w *trackWriter) WriteRTP(ctx context.Context, packet []byte) (int, error) {
	// TrackLocalStaticRTP expects raw RTP; we need to unmarshal if we stored marshalled bytes.
	// The sip-to-webrtc example writes raw UDP payload to the track, so packet is already RTP.
	return w.track.Write(packet)
}

func (w *trackWriter) GetSSRC() uint32 {
	// TrackLocalStaticRTP generates a random SSRC on creation; we can't retrieve it via public API
	// Instead, we'll use a stable hash of the track pointer as SSRC
	// This ensures same track always returns same SSRC within a session
	return uint32(uintptr(unsafe.Pointer(w.track)))
}

// Ensure Session implements ports.WebRTCSession.
var _ ports.WebRTCSession = (*Session)(nil)
