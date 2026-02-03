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
	"time"

	"alexander/sip-stack/internal/medialayer/bridge"
	sipserver "alexander/sip-stack/internal/medialayer/sip"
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

	// Session factory handles WebRTC/RTP creation per call now.
	// Logic moved to session_factory.go and sip_server_handlers.go.

	// Removed global singletons: ws, rtpListener, sendConn, trackWriter.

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
	sCfg := SessionConfig{
		StunServers:    []string{*stun},
		UnicastAddress: addr,
		LocalhostMode:  *localhost,
	}

	sipCallbacks := &SIPCallbacks{
		sipRegistrar:  sipRegistrar,
		sessionConfig: sCfg,
		sipServer:     srv, // Pass server to allow sending BYE for inbound calls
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
		tmpl:          tmpl,
		sipRegistrar:  sipRegistrar,
		sipPort:       sipPort,
		addr:          addr,
		sessionConfig: sCfg,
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

	logBridge("startup", "SIP listen=%s unicast=%s RTP=dynamic", *sipListen, addr)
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
