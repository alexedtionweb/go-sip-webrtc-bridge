package main

import (
	"context"
	"embed"
	"flag"
	"net"
	"sync"

	"alexander/sip-stack/internal/medialayer/domain"
	"alexander/sip-stack/internal/medialayer/metrics"
	"alexander/sip-stack/internal/medialayer/ports"
	medialayerwebrtc "alexander/sip-stack/internal/medialayer/webrtc"
)

//go:embed templates
var embedTemplates embed.FS

var (
	unicastAddr = flag.String("unicast-address", "", "IP for SDP and Contact (default: auto-detect)")
	localhost   = flag.Bool("localhost", false, "Use 127.0.0.1 for SDP (softphone on same machine)")
	sipListen   = flag.String("sip-listen", "0.0.0.0:5061", "SIP server listen address")
	httpAddr    = flag.String("http-addr", ":8443", "HTTP(S) listen address")
	certFile    = flag.String("cert", "", "TLS cert file (optional; if empty, HTTP only)")
	keyFile     = flag.String("key", "", "TLS key file (optional)")
	stun        = flag.String("stun", "stun:stun.l.google.com:19302", "STUN server URL")

	sipWSHost     = flag.String("sip-ws-host", "", "SIP WS host (e.g. sip.example.com)")
	sipWSPort     = flag.String("sip-ws-port", "5066", "SIP WS port")
	sipWSUser     = flag.String("sip-ws-user", "", "SIP WS username/extension")
	sipWSPassword = flag.String("sip-ws-password", "", "SIP WS password")
	sipWSTrans    = flag.String("sip-ws-transport", "ws", "SIP WS transport: ws or wss")
	sipWSInsecure = flag.Bool("sip-ws-insecure", false, "Skip TLS verify for wss")

	logLevelFlag = flag.String("log-level", "info", "Log level: debug, info, warn, error")
)

var (
	wsClientHub = &wsHub{}

	inboundMu      sync.Mutex
	inboundPending *pendingCall

	sipClientMu     sync.Mutex
	sipClient       ports.SIPClient
	sipClientCancel context.CancelFunc

	// Metrics collection
	metricsCollector = metrics.NewMetricsCollector()

	// Outbound call state: when set, browser mic is sent to SIP leg instead of softphone RTP
	outboundMu          sync.Mutex
	outboundTrackWriter domain.RTPWriter
	outboundSession     *medialayerwebrtc.Session
	outboundCallID      string
	outboundSenderConn  *net.UDPConn
	outboundCancel      context.CancelFunc

	// RTP packet buffer pool for zero-alloc RTP handling
	rtpPacketPool = sync.Pool{
		New: func() interface{} {
			buf := make([]byte, 1500) // MTU size
			return &buf
		},
	}

	// Remote RTP address (softphone) for inbound calls
	// atomic for lock-free access in hot loop
	// remoteRTPAddr atomic.Pointer[net.UDPAddr] -- MOVED to Session State
)
