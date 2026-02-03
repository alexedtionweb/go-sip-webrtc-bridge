package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"math/rand"
	"net"
	"net/http"
	"strings"
	"time"

	"alexander/sip-stack/internal/medialayer/codec"
	"alexander/sip-stack/internal/medialayer/domain"

	"github.com/gorilla/websocket"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

type APIHandlers struct {
	tmpl          *template.Template
	sipRegistrar  *sipRegistrar
	sipPort       int
	addr          string
	sessionConfig SessionConfig
}

func (h *APIHandlers) apiOffer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		logBridge("http", "api/offer rejected method=%s", r.Method)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	logBridge("http", "api/offer request from %s", r.RemoteAddr)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
	if err != nil {
		logBridge("http", "api/offer read body: %v", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req struct {
		SDP    string `json:"sdp"`
		CallID string `json:"callId"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.SDP == "" {
		logBridge("http", "api/offer invalid json or missing sdp")
		http.Error(w, "invalid json or missing sdp", http.StatusBadRequest)
		return
	}

	state, exists := callManager.GetState(req.CallID)
	if !exists || state == nil {
		logBridge("http", "api/offer rejected: no session for callId %s", req.CallID)
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	wsSession := state.WebRTCSession

	offerBytes, err := base64.StdEncoding.DecodeString(req.SDP)
	if err != nil {
		logBridge("http", "api/offer invalid base64: %v", err)
		http.Error(w, "invalid base64 sdp", http.StatusBadRequest)
		return
	}
	var offerJSON struct {
		Type string `json:"type"`
		SDP  string `json:"sdp"`
	}
	if err := json.Unmarshal(offerBytes, &offerJSON); err != nil {
		logBridge("http", "api/offer invalid sdp json: %v", err)
		http.Error(w, "invalid sdp json", http.StatusBadRequest)
		return
	}
	logBridge("http", "api/offer setting remote description and creating answer for callId=%s", req.CallID)

	// Check if WebRTC peer connection is still open; if closed, reject (browser should reconnect)
	if wsSession.PeerConnection().ConnectionState() == webrtc.PeerConnectionStateClosed {
		logBridge("http", "api/offer rejected: peer connection closed")
		http.Error(w, "peer connection closed, please reload page", http.StatusServiceUnavailable)
		return
	}

	offer := &domain.SessionDescription{Type: offerJSON.Type, SDP: []byte(offerJSON.SDP)}
	answer, err := wsSession.CreateAnswer(r.Context(), offer)
	if err != nil {
		logBridge("http", "api/offer create answer failed: %v", err)
		http.Error(w, fmt.Sprintf("create answer: %v", err), http.StatusInternalServerError)
		return
	}
	logBridge("http", "api/offer waiting for ICE gathering")
	<-webrtc.GatheringCompletePromise(wsSession.PeerConnection())
	answer, err = wsSession.LocalDescription()
	if err != nil {
		logBridge("http", "api/offer local description: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	answerJSON, _ := json.Marshal(map[string]string{"type": answer.Type, "sdp": string(answer.SDP)})
	answerB64 := base64.StdEncoding.EncodeToString(answerJSON)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"sdp": answerB64})
	logBridge("http", "api/offer success, answer sent to browser")
}

func (h *APIHandlers) apiConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		sipClientMu.Lock()
		enabled := sipClient != nil
		sipClientMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"outboundEnabled": enabled})
		return
	case http.MethodPost:
		logBridge("http", "api/config from %s", r.RemoteAddr)
		reader := http.MaxBytesReader(w, r.Body, 8*1024)
		var req struct {
			Host      string `json:"host"`
			Port      string `json:"port"`
			User      string `json:"user"`
			Password  string `json:"password"`
			Transport string `json:"transport"`
			Insecure  bool   `json:"insecure"`
		}
		if err := json.NewDecoder(reader).Decode(&req); err != nil {
			logBridge("http", "api/config invalid json: %v", err)
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		cfg, err := buildWSConfig(req.Host, req.Port, req.User, req.Password, req.Transport, req.Insecure)
		if err != nil {
			logBridge("http", "api/config invalid request: %v", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Start connection in background; return success immediately so browser can proceed.
		go func() {
			client, cancel, err := startOutboundWSClient(cfg, h.sipRegistrar, h.addr, h.sipPort)
			if err != nil {
				logBridge("sip", "outbound connection failed: %v", err)
				return
			}
			replaceOutboundClient(client, cancel)
			logBridge("sip", "outbound SIP-WS connected (%s://%s)", cfg.Transport, cfg.OutboundProxy)
		}()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		return
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
}

func (h *APIHandlers) clearOutbound() {
	outboundMu.Lock()
	callIDToClean := outboundCallID
	outboundCallID = ""

	if outboundCancel != nil {
		outboundCancel()
		outboundCancel = nil
	}
	outboundTrackWriter = nil
	if outboundSenderConn != nil {
		_ = outboundSenderConn.Close()
		outboundSenderConn = nil
	}
	if outboundSession != nil {
		// Do NOT close shared session
		// _ = outboundSession.Close()
		outboundSession = nil
	}
	outboundMu.Unlock()

	// Send SIP BYE for bidirectional hangup
	if callIDToClean != "" {
		logBridge("sip", "sending BYE for CallID=%s (WebRTC disconnected)", callIDToClean)

		state, exists := callManager.GetState(callIDToClean)
		if exists && state != nil && state.SIPClient != nil {
			ctx := context.Background()
			if state.ToTag != "" {
				ctx = context.WithValue(ctx, "toTag", state.ToTag)
			}
			if state.RemoteURI != "" {
				ctx = context.WithValue(ctx, "remoteURI", state.RemoteURI)
			}
			if state.Extension != "" {
				ctx = context.WithValue(ctx, "extension", state.Extension)
			}
			if state.FromTag != "" {
				ctx = context.WithValue(ctx, "fromTag", state.FromTag)
			}
			state.SIPClient.Bye(ctx, callIDToClean)
		}

		// Clean up call state and active tracking
		callManager.TerminateCall(callIDToClean)
	}
}

func (h *APIHandlers) apiCall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sipClientMu.Lock()
	client := sipClient
	sipClientMu.Unlock()
	if client == nil {
		logBridge("http", "api/call rejected: outbound not configured")
		http.Error(w, "outbound calls not configured (configure via /api/config)", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req struct {
		Destination string `json:"destination"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Destination == "" {
		logBridge("http", "api/call invalid json or missing destination")
		http.Error(w, "invalid json or missing destination", http.StatusBadRequest)
		return
	}
	destination := req.Destination
	logBridge("http", "api/call destination=%s from %s", destination, r.RemoteAddr)

	// Create Session
	session, err := NewCallSession(r.Context(), h.sessionConfig)
	if err != nil {
		logBridge("http", "api/call NewCallSession: %v", err)
		http.Error(w, fmt.Sprintf("new session: %v", err), http.StatusInternalServerError)
		return
	}
	rtpListener := session.RTPListener
	ourRtpPort := rtpListener.Port()
	logBridge("http", "api/call created session on 127.0.0.1:%d", ourRtpPort)

	// outboundMu lock removed for multi-tenancy
	/*
		outboundMu.Lock()
		if outboundSession != nil {
			outboundMu.Unlock()
			session.WebRTCSession.Close()
			rtpListener.Close()
			session.OutboundUDP.Close()
			logBridge("http", "api/call rejected: call already active")
			http.Error(w, "call already active", http.StatusConflict)
			return
		}
	*/

	// Create minimal SDP offer to send in INVITE
	// Tell Linphone to send RTP to our listening port (ourRtpPort)
	// Include both Opus (PT 111) and PCMU (PT 0) + telephone-event (PT 101) for DTMF
	// This allows SIP to choose Opus if supported, falling back to PCMU
	// STRICT CRLF for SIP compatibility
	sessId := time.Now().Unix()
	offerSDP := fmt.Sprintf("v=0\r\n"+
		"o=browser %d %d IN IP4 127.0.0.1\r\n"+
		"s=WebRTC\r\n"+
		"c=IN IP4 127.0.0.1\r\n"+
		"t=0 0\r\n"+
		"m=audio %d RTP/AVP 111 0 101\r\n"+
		"a=rtpmap:111 opus/48000/2\r\n"+
		"a=fmtp:111 minptime=10;useinbandfec=1\r\n"+
		"a=rtpmap:0 PCMU/8000\r\n"+
		"a=rtpmap:101 telephone-event/8000\r\n"+
		"a=fmtp:101 0-15\r\n"+
		"a=sendrecv\r\n", sessId, sessId, ourRtpPort)

	logBridge("http", "api/call sending offer with RTP port %d to Linphone (Opus + PCMU)", ourRtpPort)
	answerBytes, compositeID, err := client.Invite(r.Context(), destination, []byte(offerSDP))
	if err != nil {
		rtpListener.Close()
		// outboundMu.Unlock()
		logBridge("http", "api/call Invite: %v", err)
		http.Error(w, fmt.Sprintf("invite: %v", err), http.StatusInternalServerError)
		return
	}

	// Parse composite ID: "callid|totag|contact|fromtag"
	// Old wsclient might return just "callid"
	var callID, toTag, remoteContact, fromTag string
	parts := strings.Split(compositeID, "|")
	if len(parts) >= 4 {
		callID = parts[0]
		toTag = parts[1]
		remoteContact = parts[2]
		fromTag = parts[3]
	} else if len(parts) >= 3 {
		callID = parts[0]
		toTag = parts[1]
		remoteContact = parts[2]
	} else {
		callID = compositeID
	}

	linphoneSDP := string(answerBytes)
	logBridge("http", "api/call received answer from Linphone:\n%s", linphoneSDP)

	// Parse SDP to get codec map (PT → codec)
	sd := &sdp.SessionDescription{}
	if err := sd.Unmarshal([]byte(linphoneSDP)); err != nil {
		rtpListener.Close()
		// outboundMu.Unlock()
		logBridge("http", "api/call failed to parse SDP: %v", err)
		http.Error(w, fmt.Sprintf("parse sdp: %v", err), http.StatusInternalServerError)
		return
	}

	// Extract codecs from SDP (this is how Asterisk does it)
	sipCodecs := codec.ParseRTPCodecs(sd)
	logBridge("http", "api/call parsed %d codecs from Linphone SDP", len(sipCodecs))
	for pt, c := range sipCodecs {
		logBridge("sip", "  PT %d → %s/%d/%d", pt, c.Name, c.ClockRate, c.Channels)
	}

	// Detect which codec path to use (Opus passthrough vs PCMU transcoding)
	opusCodec, hasOpus := codec.FindCodecByName(sipCodecs, "opus")
	pcmuCodec, hasPCMU := codec.FindCodecByName(sipCodecs, "pcmu")

	logBridge("codec", "SDP Answer Analysis: hasOpus=%v hasPCMU=%v", hasOpus, hasPCMU)
	if hasOpus {
		logBridge("codec", "  → Opus found: PT=%d %s/%d/%d", opusCodec.PayloadType, opusCodec.Name, opusCodec.ClockRate, opusCodec.Channels)
	}
	if hasPCMU {
		logBridge("codec", "  → PCMU found: PT=%d %s/%d/%d", pcmuCodec.PayloadType, pcmuCodec.Name, pcmuCodec.ClockRate, pcmuCodec.Channels)
	}

	var mediaPath MediaPath
	var negotiatedCodec codec.RTPCodec

	if hasOpus {
		// PASSTHROUGH: SIP supports Opus → no transcoding needed!
		mediaPath = MediaPathOpusPassthrough
		negotiatedCodec = opusCodec
		logBridge("codec", "✓ Codec negotiation: SIP supports Opus (PT %d) → PASSTHROUGH mode (no transcoding)", opusCodec.PayloadType)
	} else if hasPCMU {
		// TRANSCODING: SIP only supports PCMU → need to transcode
		mediaPath = MediaPathPCMUTranscode
		negotiatedCodec = pcmuCodec
		logBridge("codec", "✗ Codec negotiation: SIP only PCMU (PT %d) → TRANSCODING mode (Opus↔PCMU)", pcmuCodec.PayloadType)
	} else {
		rtpListener.Close()
		// outboundMu.Unlock()
		logBridge("http", "api/call Linphone doesn't support Opus or PCMU")
		http.Error(w, "no Opus or PCMU codec in answer", http.StatusInternalServerError)
		return
	}

	logBridge("http", "api/call negotiated %s (PT %d) with Linphone", negotiatedCodec.Name, negotiatedCodec.PayloadType)

	// Extract RTP port for media forwarding
	var linphoneRtpPort int
	for _, md := range sd.MediaDescriptions {
		if md.MediaName.Media == "audio" {
			linphoneRtpPort = int(md.MediaName.Port.Value)
			break
		}
	}

	if linphoneRtpPort == 0 {
		rtpListener.Close()
		outboundMu.Unlock()
		logBridge("http", "api/call failed: no RTP port in Linphone answer")
		http.Error(w, "no RTP port in answer", http.StatusInternalServerError)
		return
	}

	// Get Linphone's address from the contact we registered
	linphoneHost := "127.0.0.1" // Default fallback
	if contact, ok := h.sipRegistrar.GetContact(destination); ok {
		// Extract host from contact: sip:user@host:port;...
		if idx := strings.LastIndex(contact, "@"); idx >= 0 {
			hostPort := contact[idx+1:]
			if idx2 := strings.Index(hostPort, ":"); idx2 >= 0 {
				linphoneHost = hostPort[:idx2]
			} else if idx3 := strings.Index(hostPort, ";"); idx3 >= 0 {
				linphoneHost = hostPort[:idx3]
			} else {
				linphoneHost = hostPort
			}
		}
	}

	logBridge("http", "api/call setting up RTP bridge: sending to Linphone %s:%d", linphoneHost, linphoneRtpPort)

	// Create UDP address for Linphone
	linphoneAddr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("%s:%d", linphoneHost, linphoneRtpPort))
	if err != nil {
		rtpListener.Close()
		// outboundMu.Unlock()
		logBridge("http", "api/call resolve linphone: %v", err)
		http.Error(w, fmt.Sprintf("resolve linphone: %v", err), http.StatusInternalServerError)
		return
	}

	// Use session outbound UDP
	senderConn := session.OutboundUDP

	logBridge("http", "api/call sending RTP from %s to Linphone %s", senderConn.LocalAddr(), linphoneAddr)

	// Save senderConn for cleanup
	outboundSenderConn = senderConn
	// Save callID for cleanup
	outboundCallID = callID

	if mediaPath == MediaPathOpusPassthrough {
		// PASSTHROUGH MODE: No transcoding, just forward Opus RTP packets
		logBridge("http", "api/call using OPUS PASSTHROUGH (zero CPU transcoding)")

		// Set outbound track writer to forward browser Opus → SIP Opus (no conversion)
		ssrc := uint32(rand.Uint32() % 0xffffffff)
		seqNum := uint16(rand.Uint32() % 0xffff)
		logBridge("codec", "opusPassthroughForwarder: SSRC=%d seqNum=%d", ssrc, seqNum)
		outboundTrackWriter = &opusPassthroughForwarder{
			conn:       senderConn,
			remoteAddr: linphoneAddr,
			ssrc:       ssrc,
			seqNum:     seqNum,
		}

		// Use dedicated session
		outboundSession = session.WebRTCSession

		// Store call state for bidirectional hangup tracking
		callManager.AddState(callID, &callState{
			SIPCallID:         callID,
			WebRTCSession:     session.WebRTCSession,
			RTPListener:       session.RTPListener,
			TrackWriter:       session.TrackWriter,
			OutboundUDP:       session.OutboundUDP,
			outboundRTPWriter: outboundTrackWriter,
			SIPClient:         client,
			SIPClientCancel:   sipClientCancel,
			MediaPath:         MediaPathOpusPassthrough,
			// Store Dialog Info
			ToTag:     toTag,
			RemoteURI: remoteContact,
			FromTag:   fromTag,
		})

		// Reuse existing trackWriter (already created as Opus in main())
		// No need to add a new track - just forward SIP RTP to existing track
		logBridge("codec", "Reusing existing Opus track for passthrough (trackSSRC=%d)", session.TrackWriter.GetSSRC())

		callCtx, _ := context.WithCancel(context.Background())
		go func() {
			seqNum := uint16(rand.Uint32() % 0xffff)
			trackSSRC := session.TrackWriter.GetSSRC()
			logBridge("codec", "sipOpusPassthroughForwarder: trackSSRC=%d seqNum=%d", trackSSRC, seqNum)
			rtpListener.Serve(callCtx, &sipOpusPassthroughForwarder{
				trackWriter: session.TrackWriter, // Use the existing trackWriter!
				trackSSRC:   trackSSRC,
				seqNum:      seqNum,
				firstPacket: false, // Initialize to false so first packet sets marker bit
			})
			rtpListener.Close()
		}()

		// outboundCancel = cancel
		// outboundMu.Unlock()

		logBridge("http", "api/call success (OPUS PASSTHROUGH): destination=%s browser↔Linphone@%s:%d", destination, linphoneHost, linphoneRtpPort)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "callId": callID})
		return
	}

	// TRANSCODING MODE: PCMU ↔ Opus conversion
	logBridge("http", "api/call using PCMU TRANSCODING mode")

	// Create media bridge for codec conversion (Opus ↔ PCMU)
	mediaBridge, err := codec.NewMediaBridge(48000, r.Context().Done())
	if err != nil {
		rtpListener.Close()
		senderConn.Close()
		// outboundMu.Unlock()
		logBridge("http", "api/call NewMediaBridge: %v", err)
		http.Error(w, fmt.Sprintf("media bridge: %v", err), http.StatusInternalServerError)
		return
	}

	// Configure MediaBridge with negotiated codecs (Asterisk style)
	mediaBridge.SetSIPCodecs(sipCodecs, negotiatedCodec.PayloadType)

	// Browser side: assume Opus PT 111 (this should also be parsed from browser SDP ideally)
	browserCodecs := map[uint8]codec.RTPCodec{
		111: {PayloadType: 111, Name: "opus", ClockRate: 48000, Channels: 2},
	}
	mediaBridge.SetBrowserCodecs(browserCodecs, 111)

	logBridge("http", "api/call media bridge configured: SIP uses PT %d (PCMU), Browser uses PT 111 (Opus)", negotiatedCodec.PayloadType)

	// Create Opus → PCMU transcoder for browser → Linphone direction (0 allocs/op)
	opusToPcmuTranscoder, err := codec.NewZeroAllocOpusToPCMUTranscoder()
	if err != nil {
		rtpListener.Close()
		senderConn.Close()
		mediaBridge.Close()
		// outboundMu.Unlock()
		logBridge("http", "api/call NewZeroAllocOpusToPCMUTranscoder: %v", err)
		http.Error(w, fmt.Sprintf("create opus transcoder: %v", err), http.StatusInternalServerError)
		return
	}

	// Create PCMU → Opus transcoder for Linphone → browser direction (0 allocs/op)
	pcmuToOpusTranscoder, err := codec.NewZeroAllocPCMUToOpusTranscoder()
	if err != nil {
		rtpListener.Close()
		senderConn.Close()
		mediaBridge.Close()
		// outboundMu.Unlock()
		logBridge("http", "api/call NewZeroAllocPCMUToOpusTranscoder: %v", err)
		http.Error(w, fmt.Sprintf("create pcmu transcoder: %v", err), http.StatusInternalServerError)
		return
	}

	// Set outbound track writer to send browser audio to Linphone (with codec conversion)
	ssrc := uint32(rand.Uint32() % 0xffffffff)
	seqNum := uint16(rand.Uint32() % 0xffff)
	logBridge("codec", "codecForwarder (transcoding): SSRC=%d seqNum=%d", ssrc, seqNum)
	transcodingForwarder := &codecForwarder{
		conn:         session.OutboundUDP,
		linphoneAddr: linphoneAddr,
		transcoder:   opusToPcmuTranscoder,
		ssrc:         ssrc,
		seqNum:       seqNum, // Initialize sequence number
	}

	// Store call state for bidirectional hangup tracking
	callManager.AddState(callID, &callState{
		SIPCallID:         callID,
		WebRTCSession:     session.WebRTCSession,
		RTPListener:       session.RTPListener,
		TrackWriter:       session.TrackWriter,
		OutboundUDP:       session.OutboundUDP,
		outboundRTPWriter: transcodingForwarder,
		SIPClient:         client,
		SIPClientCancel:   sipClientCancel,
		MediaPath:         MediaPathPCMUTranscode,
		// Store Dialog Info
		ToTag:     toTag,
		RemoteURI: remoteContact,
		Extension: destination,
		FromTag:   fromTag,
	})

	// Register active call
	callManager.AddCleanupRef(callID, func() {
		logBridge("sip", "cleanup outbound call CallID=%s (pcmu transcoding)", callID)
	})

	// Reuse existing Opus trackWriter (transcode PCMU → Opus)
	logBridge("codec", "Reusing existing Opus track for transcoding mode (trackSSRC=%d)", session.TrackWriter.GetSSRC())

	callCtx, _ := context.WithCancel(context.Background())
	go func() {
		seqNum := uint16(rand.Uint32() % 0xffff)
		trackSSRC := session.TrackWriter.GetSSRC()
		logBridge("codec", "sipCodecForwarder (transcoding): trackSSRC=%d seqNum=%d", trackSSRC, seqNum)
		rtpListener.Serve(callCtx, &sipCodecForwarder{
			trackWriter: session.TrackWriter,
			transcoder:  pcmuToOpusTranscoder,
			trackSSRC:   trackSSRC,
			seqNum:      seqNum,
			tsCounter:   0,
		})
		rtpListener.Close()
		mediaBridge.Close()
	}()

	// Log that listener started
	logBridge("http", "api/call started RTP listener goroutine on port %d", ourRtpPort)

	// outboundCancel = cancel
	// outboundMu.Unlock()

	logBridge("http", "api/call success, destination=%s (media bridge: Opus↔PCMU with browser↔Linphone@%s:%d)", destination, linphoneHost, linphoneRtpPort)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "callId": callID})
}

func (h *APIHandlers) apiHangup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if err == nil {
		var req struct {
			CallID string `json:"callId"`
		}
		if json.Unmarshal(body, &req) == nil && req.CallID != "" {
			logBridge("http", "api/hangup callId=%s from %s", req.CallID, r.RemoteAddr)

			// Send SIP BYE if state exists
			state, exists := callManager.GetState(req.CallID)
			if exists && state != nil && state.SIPClient != nil {
				logBridge("sip", "sending BYE for CallID=%s", req.CallID)
				ctx := context.Background()
				if state.ToTag != "" {
					ctx = context.WithValue(ctx, "toTag", state.ToTag)
				}
				if state.RemoteURI != "" {
					ctx = context.WithValue(ctx, "remoteURI", state.RemoteURI)
				}
				if state.Extension != "" {
					ctx = context.WithValue(ctx, "extension", state.Extension)
				}
				if state.FromTag != "" {
					ctx = context.WithValue(ctx, "fromTag", state.FromTag)
				}
				state.SIPClient.Bye(ctx, req.CallID)
			}

			// Clean up all resources
			callManager.TerminateCall(req.CallID)

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
			return
		}
	}

	// Legacy fallback (only if no body/callId provided, though we prefer CallID)
	// h.clearOutbound() // Disabled
	logBridge("http", "api/hangup received without valid callId from %s (ignored)", r.RemoteAddr)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

func (h *APIHandlers) apiMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	summary := metricsCollector.GetSummary()
	activeCalls := metricsCollector.GetAllActiveCalls()

	type callInfo struct {
		CallID            string  `json:"callId"`
		Duration          string  `json:"duration"`
		PacketsSent       uint64  `json:"packetsSent"`
		PacketsRecv       uint64  `json:"packetsRecv"`
		BytesSent         uint64  `json:"bytesSent"`
		BytesRecv         uint64  `json:"bytesRecv"`
		TranscodeCnt      uint64  `json:"transcodeCnt"`
		AvgTranscodeLatMs float64 `json:"avgTranscodeLatMs"`
	}

	calls := make([]callInfo, 0, len(activeCalls))
	for _, cm := range activeCalls {
		calls = append(calls, callInfo{
			CallID:            cm.CallID,
			Duration:          cm.Duration().String(),
			PacketsSent:       cm.PacketsSent.Load(),
			PacketsRecv:       cm.PacketsRecv.Load(),
			BytesSent:         cm.BytesSent.Load(),
			BytesRecv:         cm.BytesRecv.Load(),
			TranscodeCnt:      cm.TranscodeCnt.Load(),
			AvgTranscodeLatMs: float64(cm.AvgTranscodeLatency().Microseconds()) / 1000.0,
		})
	}

	response := map[string]interface{}{
		"activeCalls":       summary.ActiveCalls,
		"totalCalls":        summary.TotalCalls,
		"totalPacketsSent":  summary.TotalPacketsSent,
		"totalPacketsRecv":  summary.TotalPacketsRecv,
		"totalBytesSent":    summary.TotalBytesSent,
		"totalBytesRecv":    summary.TotalBytesRecv,
		"avgTranscodeLatMs": summary.AvgTranscodeLatMs,
		"calls":             calls,
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func wsHandler(w http.ResponseWriter, r *http.Request) {
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool { return true },
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		logBridge("ws", "upgrade failed: %v", err)
		return
	}
	defer conn.Close()

	wsClientHub.Set(conn)
	defer wsClientHub.Clear(conn)

	logBridge("ws", "WebSocket client connected: %s (ready for DTMF, hangup, call messages)", r.RemoteAddr)

	for {
		var msg WSMessage
		err := conn.ReadJSON(&msg)
		if err != nil {
			logBridge("ws", "read error: %v", err)
			break
		}
		logBridge("ws", "received message type: %s, data: %s", msg.Type, string(msg.Data))

		switch msg.Type {
		case "accept":
			var req CallDecisionMessage
			_ = json.Unmarshal(msg.Data, &req)
			inboundMu.Lock()
			p := inboundPending
			inboundMu.Unlock()
			if p != nil && p.ID == req.ID {
				resolveInboundDecision("accept")
			}
		case "reject":
			var req CallDecisionMessage
			_ = json.Unmarshal(msg.Data, &req)
			inboundMu.Lock()
			p := inboundPending
			inboundMu.Unlock()
			if p != nil && p.ID == req.ID {
				resolveInboundDecision("reject")
			}
		case "hangup":
			// Browser initiated hangup - clear outbound call and send BYE to SIP
			logBridge("ws", "hangup request from browser")
			outboundMu.Lock()

			// Find the callID for this outbound session
			var callIDToClean string
			states := callManager.GetAllStates()
			for id, state := range states {
				if state != nil && state.WebRTCSession == outboundSession {
					callIDToClean = id
					break
				}
			}

			if outboundCancel != nil {
				outboundCancel()
				outboundCancel = nil
			}
			outboundTrackWriter = nil
			if outboundSession != nil {
				// Do NOT close shared session
				// _ = outboundSession.Close()
				outboundSession = nil
			}
			outboundMu.Unlock()

			// Send SIP BYE for bidirectional hangup
			if callIDToClean != "" {
				logBridge("sip", "sending BYE for CallID=%s (browser hangup)", callIDToClean)

				state, exists := callManager.GetState(callIDToClean)
				if exists && state != nil && state.SIPClient != nil {
					// We can pass the state via context context to the Bye method since we can't easily change the signature
					// Or we can rely on state that the client might have stored...
					// But wait, the client implementation is stateless proxySIPClient. It doesn't know about `callState`.
					// We need to pass the dialog info to `Bye`.
					// We will pass it via context value.

					ctx := context.WithValue(context.Background(), "toTag", state.ToTag)
					ctx = context.WithValue(ctx, "remoteURI", state.RemoteURI)
					ctx = context.WithValue(ctx, "extension", state.Extension)

					state.SIPClient.Bye(ctx, callIDToClean)
				}
				// Clean up call state and active tracking
				callManager.TerminateCall(callIDToClean)

				// End metrics tracking
				cm := metricsCollector.EndCall(callIDToClean)
				if cm != nil {
					logBridge("metrics", "call ended: CallID=%s duration=%v", callIDToClean, cm.Duration())
				}
			}
		case "dtmf":
			// Parse DTMF tone from browser
			var req struct {
				Tone string `json:"tone"`
			}
			if err := json.Unmarshal(msg.Data, &req); err != nil {
				logBridge("dtmf", "failed to parse DTMF message: %v, data: %s", err, string(msg.Data))
				break
			}
			logBridge("dtmf", "DTMF received from browser: tone='%s'", req.Tone)
			// Map tone to DTMF event code (RFC 2833)
			var event uint8
			switch req.Tone {
			case "0":
				event = 0
			case "1":
				event = 1
			case "2":
				event = 2
			case "3":
				event = 3
			case "4":
				event = 4
			case "5":
				event = 5
			case "6":
				event = 6
			case "7":
				event = 7
			case "8":
				event = 8
			case "9":
				event = 9
			case "*":
				event = 10
			case "#":
				event = 11
			default:
				event = 0xFF
			}
			if event == 0xFF {
				logBridge("dtmf", "unknown DTMF tone: %s", req.Tone)
			} else {
				logBridge("dtmf", "mapped tone '%s' to event code %d", req.Tone, event)
				// Send DTMF RTP to SIP via outboundTrackWriter (RFC 2833)
				outboundMu.Lock()
				writer := outboundTrackWriter
				outboundMu.Unlock()

				// If no outbound call, check for ANY active inbound call
				if writer == nil {
					if state, _, found := callManager.GetFirstState(); found {
						writer = state.TrackWriter
					}
				}

				if writer != nil {
					logBridge("dtmf", "writer found, sending DTMF RTP packets...")
					// Send 3 DTMF packets (beginning, middle, end) as per RFC 2833
					for i := 0; i < 3; i++ {
						// RFC 2833 DTMF payload: [event, E+vol, duration_hi, duration_lo]
						payload := []byte{
							event,
							0x0A,               // volume=10, E=0 (not end)
							0x00,               // duration hi
							byte(80 * (i + 1)), // duration lo: 80, 160, 240 (10ms, 20ms, 30ms)
						}
						// Set end bit on last packet
						if i == 2 {
							payload[1] = 0x8A // E=1, volume=10
						}

						// Create RTP packet with PT=101 (telephone-event)
						dtmfPkt := &rtp.Packet{
							Header: rtp.Header{
								Version:        2,
								PayloadType:    codec.PayloadTypeTelephoneEvent,         // 101
								Marker:         i == 0,                                  // Marker on first packet
								Timestamp:      uint32(time.Now().UnixNano() / 1000000), // Simple timestamp
								SSRC:           writer.GetSSRC(),
								SequenceNumber: uint16(time.Now().UnixNano()&0xFFFF) + uint16(i),
							},
							Payload: payload,
						}

						dtmfBytes, err := dtmfPkt.Marshal()
						if err != nil {
							logBridge("dtmf", "failed to marshal DTMF RTP: %v", err)
							continue
						}

						if _, err := writer.WriteRTP(context.Background(), dtmfBytes); err != nil {
							logBridge("dtmf", "failed to write DTMF to SIP: %v", err)
						} else if i == 0 {
							logBridge("dtmf", "sent DTMF tone '%s' (event=%d) to SIP", req.Tone, event)
						}

						// Small delay between packets (RFC 2833 recommends 20ms)
						if i < 2 {
							time.Sleep(20 * time.Millisecond)
						}
					}
				} else {
					logBridge("dtmf", "no active call (outbound or inbound), ignoring DTMF tone '%s'", req.Tone)
				}
			}
		default:
			logBridge("ws", "unknown message type: %s, data: %s", msg.Type, string(msg.Data))
		}
	}

	resolveInboundDecision("reject")
	logBridge("ws", "WebSocket client disconnected: %s", r.RemoteAddr)
}
