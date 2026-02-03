package main

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"

	"alexander/sip-stack/internal/medialayer/bridge"
	"alexander/sip-stack/internal/medialayer/domain"
	medialayerwebrtc "alexander/sip-stack/internal/medialayer/webrtc"

	"github.com/pion/webrtc/v4"
)

type SessionConfig struct {
	StunServers    []string
	UnicastAddress string // host IP or auto-detected
	LocalhostMode  bool   // if true, use 127.0.0.1 for NAT1To1IP
}

// NewCallSession creates a new isolated session including WebRTC stack,
// RTP listener, and outbound UDP socket.
func NewCallSession(ctx context.Context, config SessionConfig) (*callState, error) {
	// Configure WebRTC
	webrtcCfg := medialayerwebrtc.Config{ICEServers: config.StunServers}
	if config.LocalhostMode {
		webrtcCfg.NAT1To1IP = "127.0.0.1"
		logBridge("webrtc", "creating session (STUN=%v, ICE 127.0.0.1)", config.StunServers)
	} else {
		logBridge("webrtc", "creating session (STUN=%v)", config.StunServers)
	}

	ws, err := medialayerwebrtc.NewSession(webrtcCfg)
	if err != nil {
		return nil, fmt.Errorf("webrtc session: %w", err)
	}

	// Create local audio track (SIP -> Browser)
	trackWriter, err := ws.AddAudioTrack(ctx, "audio/opus")
	if err != nil {
		ws.Close()
		return nil, fmt.Errorf("add audio track: %w", err)
	}

	// Create RTP listener for inbound SIP audio
	// Using port 0 means random available port
	rtpListener, err := bridge.NewRTPListener("0.0.0.0:0")
	if err != nil {
		ws.Close()
		return nil, fmt.Errorf("rtp listener: %w", err)
	}

	// Create UDP socket for sending audio to SIP/Softphone
	sendConn, err := net.ListenUDP("udp", nil)
	if err != nil {
		ws.Close()
		rtpListener.Close()
		return nil, fmt.Errorf("udp send socket: %w", err)
	}

	state := &callState{
		WebRTCSession: ws,
		RTPListener:   rtpListener,
		OutboundUDP:   sendConn,
		TrackWriter:   trackWriter,
		MediaPath:     MediaPathOpusPassthrough, // Default, updated on negotiation
	}

	// Wire up RTP forwarding (Browser -> SIP)
	var browserRTPCount atomic.Uint64
	ws.OnTrack(func(ctx context.Context, kind domain.MediaKind, reader domain.RTPReader) {
		logBridge("rtp", "browser sent %s track", kind)
		for {
			pkt, err := reader.ReadRTP(ctx)
			if err != nil {
				logBridge("rtp", "browser track read stopped: %v", err)
				return
			}
			if len(pkt) == 0 {
				continue
			}

			// Determine destination (Outbound Call vs Inbound Softphone)
			state.mu.Lock()
			obWriter := state.outboundRTPWriter
			remote := state.RemoteRTPAddr
			state.mu.Unlock()

			if obWriter != nil {
				if _, err := obWriter.WriteRTP(ctx, pkt); err != nil {
					// Log occasionally?
				}
				continue
			}

			if remote != nil {
				// Forward to softphone
				if _, err := state.OutboundUDP.WriteToUDP(pkt, remote); err != nil {
					// Log error
				}
				n := browserRTPCount.Add(1)
				if n == 1 || n%1000 == 0 {
					logBridge("rtp", "sent %d RTP packets to %s (browser mic)", n, remote)
				}
			}
		}
	})

	// Log ICE/Connection states
	pc := ws.PeerConnection()
	pc.OnICEConnectionStateChange(func(s webrtc.ICEConnectionState) {
		logBridge("webrtc", "session ICE state=%s", s.String())
	})
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		logBridge("webrtc", "session connection state=%s", s.String())
	})

	return state, nil
}

// StartRTPForwarding starts the default RTP forwarding loop (SIP -> Browser)
// using simple passthrough (or log wrapper).
func StartRTPForwarding(state *callState) {
	go func() {
		// Simple writer wrapper directly to trackWriter
		writer := &logRTPWriter{Writer: state.TrackWriter, N: 5}
		if err := state.RTPListener.Serve(context.Background(), writer); err != nil {
			logBridge("rtp", "listener serve stopped: %v", err)
		}
	}()
}
