package main

import (
	"context"
	"flag"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"alexander/sip-stack/internal/medialayer/bridge"
	"alexander/sip-stack/internal/medialayer/domain"
	sipserver "alexander/sip-stack/internal/medialayer/sip"
	medialayerwebrtc "alexander/sip-stack/internal/medialayer/webrtc"

	"github.com/pion/webrtc/v4"
)

func main() {
	flag.Parse()
	setupLogger()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	logBridge("startup", "starting bridge")

	// Create SIP registrar for tracking registered clients
	sipRegistrar := newSIPRegistrar()

	addr := *unicastAddr
	if *localhost {
		addr = "127.0.0.1"
		logBridge("config", "localhost mode: unicast=%s", addr)
	} else if addr == "" {
		addr = bridge.ResolveUnicastAddress("")
		logBridge("config", "auto-detected unicast=%s", addr)
	} else {
		logBridge("config", "unicast=%s (from flag)", addr)
	}

	// One shared WebRTC session with one local audio track (SIP RTP -> this track -> browser).
	webrtcCfg := medialayerwebrtc.Config{ICEServers: []string{*stun}}
	if addr == "127.0.0.1" {
		webrtcCfg.NAT1To1IP = "127.0.0.1"
		logBridge("webrtc", "creating peer connection (STUN=%s, ICE 127.0.0.1 UDP+TCP)", *stun)
	} else {
		logBridge("webrtc", "creating peer connection (STUN=%s)", *stun)
	}
	ws, err := medialayerwebrtc.NewSession(webrtcCfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "webrtc NewSession: %v\n", err)
		os.Exit(1)
	}
	defer ws.Close()
	pc := ws.PeerConnection()
	pc.OnICEConnectionStateChange(func(s webrtc.ICEConnectionState) {
		logBridge("webrtc", "ICE state=%s", s.String())
	})
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		logBridge("webrtc", "connection state=%s", s.String())
	})

	// Create initial audio track with Opus (more efficient for outbound calls)
	// For inbound calls from softphone, transcoding will be used
	trackWriter, err := ws.AddAudioTrack(ctx, "audio/opus")
	if err != nil {
		logBridge("fatal", "AddAudioTrack: %v", err)
	}
	logBridge("webrtc", "added local audio track (Opus) for SIP RTP")
	rtpLogWriter := &logRTPWriter{Writer: trackWriter, N: 5}

	rtpListener, err := bridge.NewRTPListener("0.0.0.0:0")
	if err != nil {
		logBridge("fatal", "NewRTPListener: %v", err)
	}
	defer rtpListener.Close()
	logBridge("rtp", "listening for softphone RTP on port %d", rtpListener.Port())

	// Store softphone RTP address so we can send browser mic there (bidirectional).
	// NOTE: remoteRTPAddr is global in globals.go
	sendConn, err := net.ListenUDP("udp", nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "UDP send socket: %v\n", err)
		os.Exit(1)
	}
	defer sendConn.Close()

	var browserRTPCount atomic.Uint64
	ws.OnTrack(func(ctx context.Context, kind domain.MediaKind, reader domain.RTPReader) {
		logBridge("rtp", "browser sent %s track, forwarding to softphone or SIP", kind)
		for {
			pkt, err := reader.ReadRTP(ctx)
			if err != nil {
				logBridge("rtp", "browser track read stopped: %v", err)
				return
			}
			if len(pkt) == 0 {
				continue
			}
			outboundMu.Lock()
			obWriter := outboundTrackWriter
			outboundMu.Unlock()
			if obWriter != nil {
				if _, err := obWriter.WriteRTP(ctx, pkt); err != nil {
					logBridge("rtp", "send to SIP failed: %v", err)
				}
				n := browserRTPCount.Add(1)
				if n == 1 || n%500 == 0 {
					logBridge("rtp", "sent %d RTP packets to SIP (browser mic)", n)
				}
				continue
			}
			dst := remoteRTPAddr.Load()
			if dst != nil {
				if _, err := sendConn.WriteToUDP(pkt, dst); err != nil {
					logBridge("rtp", "send to softphone failed: %v", err)
				}
				n := browserRTPCount.Add(1)

				if n == 1 || n%500 == 0 {
					logBridge("rtp", "sent %d RTP packets to softphone (browser mic)", n)
				}
			}
		}
	})

	rtpCtx, rtpCancel := context.WithCancel(context.Background())
	defer rtpCancel()
	go func() {
		_ = rtpListener.Serve(rtpCtx, rtpLogWriter)
	}()

	sipPort := parsePortFromListen(*sipListen, 5061)

	if *sipWSHost != "" && *sipWSUser != "" && *sipWSPassword != "" {
		cfg, err := buildWSConfig(*sipWSHost, *sipWSPort, *sipWSUser, *sipWSPassword, *sipWSTrans, *sipWSInsecure)
		if err != nil {
			logBridge("sip", "outbound config invalid: %v", err)
		} else if client, cancel, err := startOutboundWSClient(cfg, sipRegistrar, addr, sipPort); err != nil {
			logBridge("sip", "outbound init failed: %v", err)
		} else {
			replaceOutboundClient(client, cancel)
			logBridge("sip", "outbound SIP-WS ready (%s://%s)", cfg.Transport, cfg.OutboundProxy)
		}
	}

	srv, err := sipserver.NewServer(sipserver.ServerConfig{
		ContactHost: addr,
		ContactPort: sipPort,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "sip NewServer: %v\n", err)
		os.Exit(1)
	}

	// SIP Callback Handlers
	sipCallbacks := &SIPCallbacks{
		rtpListener:  rtpListener,
		sipRegistrar: sipRegistrar,
		addr:         addr,
	}

	srv.OnInvite(sipCallbacks.HandleInvite)
	srv.OnRegisterMethod(sipCallbacks.HandleRegister)
	srv.OnBye(sipCallbacks.HandleBye)

	var sipWg sync.WaitGroup
	sipWg.Add(1)
	go func() {
		defer sipWg.Done()
		logBridge("sip", "listening on %s", *sipListen)
		_ = srv.ListenAndServe(ctx, "udp", *sipListen)
		logBridge("sip", "server stopped")
	}()

	logBridge("http", "parsing templates")
	tmpl, err := template.ParseFS(embedTemplates, "templates/*.html")
	if err != nil {
		fmt.Fprintf(os.Stderr, "parse templates: %v\n", err)
		os.Exit(1)
	}

	// API Handlers
	apiHandlers := &APIHandlers{
		ws:           ws,
		tmpl:         tmpl,
		sipRegistrar: sipRegistrar,
		sipPort:      sipPort,
		addr:         addr,
		trackWriter:  trackWriter,
	}

	// When -localhost, bind HTTP to 127.0.0.1 only
	httpListenAddr := *httpAddr
	if addr == "127.0.0.1" {
		httpPort := parsePortFromListen(*httpAddr, 8443)
		httpListenAddr = net.JoinHostPort("127.0.0.1", strconv.Itoa(httpPort))
		logBridge("startup", "localhost: HTTP bound to 127.0.0.1 only (use http://127.0.0.1:%d for audio)", httpPort)
	}
	localhostPort := parsePortFromListen(httpListenAddr, 8443)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/offer", apiHandlers.apiOffer)
	mux.HandleFunc("/api/config", apiHandlers.apiConfig)
	mux.HandleFunc("/api/call", apiHandlers.apiCall)
	mux.HandleFunc("/api/hangup", apiHandlers.apiHangup)
	mux.HandleFunc("/api/metrics", apiHandlers.apiMetrics)
	mux.HandleFunc("/ws", wsHandler)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		logBridge("http", "page load from %s", r.RemoteAddr)
		scheme := "https"
		if *certFile == "" {
			scheme = "http"
		}
		data := map[string]interface{}{
			"SIPAddress":      addr,
			"SIPPort":         sipPort,
			"HTTPHost":        r.Host,
			"Scheme":          scheme,
			"LocalhostHint":   addr == "127.0.0.1",
			"LocalhostPort":   localhostPort,
			"OutboundEnabled": sipClient != nil,
		}
		if err := tmpl.ExecuteTemplate(w, "index.html", data); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})

	srvHTTP := &http.Server{
		Addr:              httpListenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	logBridge("startup", "SIP listen=%s unicast=%s RTP_port=%d", *sipListen, addr, rtpListener.Port())
	logBridge("startup", "Web UI http://127.0.0.1:%d (or https:// if -cert/-key set)", localhostPort)
	logBridge("startup", "Dial in softphone: sip:%s:%d", addr, sipPort)
	if addr == "127.0.0.1" {
		logBridge("startup", "localhost: dial 127.0.0.1 or 127.0.0.1:%d", sipPort)
	}

	if *certFile != "" && *keyFile != "" {
		logBridge("http", "listening HTTPS on %s", httpListenAddr)
		go func() {
			if err := srvHTTP.ListenAndServeTLS(*certFile, *keyFile); err != nil && err != http.ErrServerClosed {
				logBridge("error", "HTTPS serve: %v", err)
			}
		}()
	} else {
		logBridge("http", "listening HTTP on %s", httpListenAddr)
		go func() {
			if err := srvHTTP.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				logBridge("error", "HTTP serve: %v", err)
			}
		}()
	}

	<-ctx.Done()
	logBridge("shutdown", "shutting down")
	sipClientMu.Lock()
	if sipClientCancel != nil {
		sipClientCancel()
		sipClientCancel = nil
	}
	if sipClient != nil {
		_ = sipClient.Close()
		sipClient = nil
	}
	sipClientMu.Unlock()
	_ = srvHTTP.Shutdown(context.Background())
	sipWg.Wait()
	logBridge("shutdown", "done")
}
