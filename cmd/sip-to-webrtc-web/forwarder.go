package main

import (
	"alexander/sip-stack/internal/medialayer/codec"
	"alexander/sip-stack/internal/medialayer/domain"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
)

// codecForwarder forwards RTP packets with codec conversion
// Browser → Opus/SRTP → [decode Opus] → PCM → [encode PCMU] → RTP → SIP
// Zero-allocation design: pre-allocated buffers + manual RTP header building
type codecForwarder struct {
	conn          *net.UDPConn                         // For sending RTP to Linphone
	linphoneAddr  *net.UDPAddr                         // Linphone's RTP address
	transcoder    *codec.ZeroAllocOpusToPCMUTranscoder // Opus → PCMU transcoder (0 allocs/op)
	pcmuBuf       [160]byte                            // Pre-allocated PCMU output buffer (0 allocs)
	rtpOutBuf     [200]byte                            // Pre-allocated RTP packet buffer (12 byte header + 160 PCMU)
	seqNum        uint16                               // RTP sequence number for PCMU packets
	lastBrowserTS uint32                               // Last Opus timestamp from browser
	ssrc          uint32                               // SSRC for outbound RTP
	mu            sync.Mutex
}

func (f *codecForwarder) WriteRTP(ctx context.Context, data []byte) (int, error) {
	if f.conn == nil || f.linphoneAddr == nil {
		return 0, fmt.Errorf("codecForwarder not configured")
	}
	if f.transcoder == nil {
		return 0, fmt.Errorf("opus to pcmu transcoder not initialized")
	}

	// Manual RTP header parsing (zero-alloc) - RTP header is 12 bytes minimum
	if len(data) < 12 {
		return 0, fmt.Errorf("rtp packet too short: %d bytes", len(data))
	}

	// Parse RTP header fields manually (avoid allocation from pkt.Unmarshal)
	payloadType := data[1] & 0x7F
	_ = uint16(data[2])<<8 | uint16(data[3]) // seqNum (not used)
	timestamp := uint32(data[4])<<24 | uint32(data[5])<<16 | uint32(data[6])<<8 | uint32(data[7])
	_ = uint32(data[8])<<24 | uint32(data[9])<<16 | uint32(data[10])<<8 | uint32(data[11]) // ssrc (not used)
	marker := (data[1] & 0x80) != 0
	payload := data[12:] // Assumes no CSRC or extensions (typical for WebRTC)

	// Handle DTMF tones (RFC 2833, payload type 101)
	if payloadType == codec.PayloadTypeTelephoneEvent {
		logBridge("dtmf", "detected DTMF packet from WebRTC (PT=101)")
		dtmf, err := codec.ParseDTMFPayload(payload)
		if err != nil {
			logBridge("dtmf", "failed to parse DTMF payload: %v", err)
			return len(data), nil
		}
		tone := codec.DTMFEventChar(dtmf.Event)
		logBridge("dtmf", "✓ DTMF from WebRTC: tone='%c' event=%d duration=%d", tone, dtmf.Event, dtmf.Duration)

		// Build DTMF RTP packet manually (zero-alloc)
		f.mu.Lock()
		currentSeq := f.seqNum
		f.seqNum++
		f.mu.Unlock()

		dtmfTS := timestamp / 6 // Convert from 48kHz to 8kHz
		dtmfBuf := f.rtpOutBuf[:12+len(payload)]

		// RTP header (12 bytes)
		dtmfBuf[0] = 0x80                            // V=2, P=0, X=0, CC=0
		dtmfBuf[1] = codec.PayloadTypeTelephoneEvent // M=1 (marker), PT=101
		dtmfBuf[2] = byte(currentSeq >> 8)
		dtmfBuf[3] = byte(currentSeq)
		dtmfBuf[4] = byte(dtmfTS >> 24)
		dtmfBuf[5] = byte(dtmfTS >> 16)
		dtmfBuf[6] = byte(dtmfTS >> 8)
		dtmfBuf[7] = byte(dtmfTS)
		dtmfBuf[8] = byte(f.ssrc >> 24)
		dtmfBuf[9] = byte(f.ssrc >> 16)
		dtmfBuf[10] = byte(f.ssrc >> 8)
		dtmfBuf[11] = byte(f.ssrc)
		copy(dtmfBuf[12:], payload) // DTMF payload

		_, err = f.conn.WriteToUDP(dtmfBuf, f.linphoneAddr)
		if err != nil {
			logBridge("dtmf", "failed to write DTMF to SIP: %v", err)
			return 0, err
		}

		return len(data), nil
	}

	// Transcode Opus payload to PCMU (0 allocs/op with pre-allocated buffer)
	n, err := f.transcoder.TranscodeFrameInto(payload, f.pcmuBuf[:])
	if err != nil {
		logBridge("codec", "opus to pcmu transcode failed: %v", err)
		return 0, err
	}
	pcmuPayload := f.pcmuBuf[:n]

	// Build PCMU RTP packet manually (zero-alloc)
	f.mu.Lock()
	currentSeq := f.seqNum
	f.seqNum++
	f.mu.Unlock()

	pcmuTS := timestamp / 6 // 48kHz → 8kHz
	packetLen := 12 + n     // RTP header + PCMU payload

	// Build RTP header directly in pre-allocated buffer
	f.rtpOutBuf[0] = 0x80 // V=2, P=0, X=0, CC=0
	f.rtpOutBuf[1] = 0    // PT=0 (PCMU), M=0 unless marker set
	if marker {
		f.rtpOutBuf[1] |= 0x80
	}
	f.rtpOutBuf[2] = byte(currentSeq >> 8)
	f.rtpOutBuf[3] = byte(currentSeq)
	f.rtpOutBuf[4] = byte(pcmuTS >> 24)
	f.rtpOutBuf[5] = byte(pcmuTS >> 16)
	f.rtpOutBuf[6] = byte(pcmuTS >> 8)
	f.rtpOutBuf[7] = byte(pcmuTS)
	f.rtpOutBuf[8] = byte(f.ssrc >> 24)
	f.rtpOutBuf[9] = byte(f.ssrc >> 16)
	f.rtpOutBuf[10] = byte(f.ssrc >> 8)
	f.rtpOutBuf[11] = byte(f.ssrc)
	copy(f.rtpOutBuf[12:], pcmuPayload)

	return f.conn.WriteToUDP(f.rtpOutBuf[:packetLen], f.linphoneAddr)
}

func (f *codecForwarder) GetSSRC() uint32 {
	return f.ssrc
}

// opusPassthroughForwarder forwards Opus RTP packets without transcoding (zero CPU)
// Browser → Opus/SRTP → [unwrap SRTP] → Opus RTP → SIP
type opusPassthroughForwarder struct {
	conn       *net.UDPConn
	remoteAddr *net.UDPAddr
	rtpOutBuf  [1500]byte // Pre-allocated buffer
	seqNum     uint16
	ssrc       uint32
	mu         sync.Mutex
	pktCount   uint64
}

func (f *opusPassthroughForwarder) WriteRTP(ctx context.Context, data []byte) (int, error) {
	if f.conn == nil || f.remoteAddr == nil {
		return 0, fmt.Errorf("opus passthrough forwarder not configured")
	}

	// Manual RTP header parsing (zero-alloc)
	if len(data) < 12 {
		return 0, fmt.Errorf("rtp packet too short: %d bytes", len(data))
	}

	payloadType := data[1] & 0x7F
	timestamp := uint32(data[4])<<24 | uint32(data[5])<<16 | uint32(data[6])<<8 | uint32(data[7])
	marker := (data[1] & 0x80) != 0
	payload := data[12:]

	f.mu.Lock()
	f.pktCount++
	shouldLog := f.pktCount == 1 || f.pktCount%500 == 0
	f.mu.Unlock()

	if shouldLog {
		// logBridge("codec", "Opus PASSTHROUGH Browser->SIP: PT=%d size=%d TS=%d (no transcoding)", payloadType, len(payload), timestamp)
	}

	// Handle DTMF (PT 101) - forward as-is
	if payloadType == codec.PayloadTypeTelephoneEvent {
		f.mu.Lock()
		currentSeq := f.seqNum
		f.seqNum++
		f.mu.Unlock()

		dtmfBuf := f.rtpOutBuf[:12+len(payload)]
		dtmfBuf[0] = 0x80
		dtmfBuf[1] = 0x80 | codec.PayloadTypeTelephoneEvent
		dtmfBuf[2] = byte(currentSeq >> 8)
		dtmfBuf[3] = byte(currentSeq)
		dtmfBuf[4] = byte(timestamp >> 24)
		dtmfBuf[5] = byte(timestamp >> 16)
		dtmfBuf[6] = byte(timestamp >> 8)
		dtmfBuf[7] = byte(timestamp)
		dtmfBuf[8] = byte(f.ssrc >> 24)
		dtmfBuf[9] = byte(f.ssrc >> 16)
		dtmfBuf[10] = byte(f.ssrc >> 8)
		dtmfBuf[11] = byte(f.ssrc)
		copy(dtmfBuf[12:], payload)

		return f.conn.WriteToUDP(dtmfBuf, f.remoteAddr)
	}

	// Opus passthrough (PT 111 from WebRTC → PT 111 to SIP)
	if payloadType != 111 {
		// Skip non-Opus, non-DTMF packets
		logBridge("codec", "⚠️ opusPassthroughForwarder: DISCARDING packet with PT=%d (expected PT=111 Opus)", payloadType)
		return len(data), nil
	}

	// Rebuild RTP packet with our sequence number and SSRC (zero-alloc)
	f.mu.Lock()
	currentSeq := f.seqNum
	f.seqNum++
	f.mu.Unlock()

	packetLen := 12 + len(payload)
	opusBuf := f.rtpOutBuf[:packetLen]

	opusBuf[0] = 0x80 // V=2
	opusBuf[1] = 111  // PT=111 (Opus)
	if marker {
		opusBuf[1] |= 0x80
	}
	opusBuf[2] = byte(currentSeq >> 8)
	opusBuf[3] = byte(currentSeq)
	opusBuf[4] = byte(timestamp >> 24)
	opusBuf[5] = byte(timestamp >> 16)
	opusBuf[6] = byte(timestamp >> 8)
	opusBuf[7] = byte(timestamp)
	opusBuf[8] = byte(f.ssrc >> 24)
	opusBuf[9] = byte(f.ssrc >> 16)
	opusBuf[10] = byte(f.ssrc >> 8)
	opusBuf[11] = byte(f.ssrc)
	copy(opusBuf[12:], payload)

	if shouldLog {
		// logBridge("codec", "Opus PASSTHROUGH: sending to SIP SSRC=%d SEQ=%d TS=%d size=%d", f.ssrc, currentSeq, timestamp, len(payload))
	}
	return f.conn.WriteToUDP(opusBuf, f.remoteAddr)
}

func (f *opusPassthroughForwarder) GetSSRC() uint32 {
	return f.ssrc
}

// sipOpusPassthroughForwarder forwards Opus RTP from SIP to WebRTC without transcoding
// SIP → Opus RTP → [rewrap for WebRTC] → Browser
type sipOpusPassthroughForwarder struct {
	trackWriter domain.RTPWriter
	rtpOutBuf   [1500]byte
	trackSSRC   uint32
	seqNum      uint16
	firstPacket bool // Track if this is the first packet (for marker bit)
	mu          sync.Mutex
	pktCount    uint64
}

func (f *sipOpusPassthroughForwarder) WriteRTP(ctx context.Context, data []byte) (int, error) {
	if f.trackWriter == nil {
		return 0, fmt.Errorf("sip opus passthrough forwarder not configured")
	}

	// Manual RTP header parsing
	if len(data) < 12 {
		return 0, fmt.Errorf("rtp packet too short: %d bytes", len(data))
	}

	payloadType := data[1] & 0x7F
	timestamp := uint32(data[4])<<24 | uint32(data[5])<<16 | uint32(data[6])<<8 | uint32(data[7])
	marker := (data[1] & 0x80) != 0
	payload := data[12:]

	f.mu.Lock()
	f.pktCount++
	shouldLog := f.pktCount == 1 || f.pktCount%500 == 0
	f.mu.Unlock()

	if shouldLog {
		// logBridge("codec", "Opus PASSTHROUGH SIP->Browser: PT=%d size=%d TS=%d (no transcoding)", payloadType, len(payload), timestamp)
	}

	// Handle DTMF
	if payloadType == codec.PayloadTypeTelephoneEvent {
		dtmf, err := codec.ParseDTMFPayload(payload)
		if err == nil {
			tone := codec.DTMFEventChar(dtmf.Event)
			logBridge("dtmf", "✓ DTMF from SIP: tone='%c' event=%d duration=%d", tone, dtmf.Event, dtmf.Duration)

			if wsClientHub.HasConn() {
				dtmfMsg := struct {
					Tone      string `json:"tone"`
					Event     uint8  `json:"event"`
					Duration  uint16 `json:"duration"`
					Timestamp uint32 `json:"timestamp"`
				}{
					Tone:      string([]byte{tone}),
					Event:     dtmf.Event,
					Duration:  dtmf.Duration,
					Timestamp: timestamp,
				}
				data, _ := json.Marshal(dtmfMsg)
				_ = wsClientHub.Send(WSMessage{Type: "dtmf", Data: data})
			}
		}

		f.mu.Lock()
		currentSeq := f.seqNum
		f.seqNum++
		f.mu.Unlock()

		dtmfBuf := f.rtpOutBuf[:12+len(payload)]
		dtmfBuf[0] = 0x80
		dtmfBuf[1] = 0x80 | codec.PayloadTypeTelephoneEvent
		dtmfBuf[2] = byte(currentSeq >> 8)
		dtmfBuf[3] = byte(currentSeq)
		dtmfBuf[4] = byte(timestamp >> 24)
		dtmfBuf[5] = byte(timestamp >> 16)
		dtmfBuf[6] = byte(timestamp >> 8)
		dtmfBuf[7] = byte(timestamp)
		dtmfBuf[8] = byte(f.trackSSRC >> 24)
		dtmfBuf[9] = byte(f.trackSSRC >> 16)
		dtmfBuf[10] = byte(f.trackSSRC >> 8)
		dtmfBuf[11] = byte(f.trackSSRC)
		copy(dtmfBuf[12:], payload)

		return f.trackWriter.WriteRTP(ctx, dtmfBuf)
	}

	// Opus passthrough (PT 111)
	if payloadType != 111 {
		logBridge("codec", "⚠️ sipOpusPassthroughForwarder: DISCARDING packet with PT=%d (expected PT=111 Opus) - SIP not sending Opus!", payloadType)
		return len(data), nil // Skip non-Opus
	}

	// Rebuild with our SSRC and sequence
	f.mu.Lock()
	currentSeq := f.seqNum
	f.seqNum++
	isFirstPacket := !f.firstPacket
	if isFirstPacket {
		f.firstPacket = true
	}
	f.mu.Unlock()

	packetLen := 12 + len(payload)
	opusBuf := f.rtpOutBuf[:packetLen]

	opusBuf[0] = 0x80
	opusBuf[1] = 111
	// Set marker bit on first packet OR if original packet had marker
	if marker || isFirstPacket {
		opusBuf[1] |= 0x80
		if isFirstPacket {
			logBridge("codec", "📍 Setting MARKER BIT on first Opus packet to WebRTC")
		}
	}
	opusBuf[2] = byte(currentSeq >> 8)
	opusBuf[3] = byte(currentSeq)
	opusBuf[4] = byte(timestamp >> 24)
	opusBuf[5] = byte(timestamp >> 16)
	opusBuf[6] = byte(timestamp >> 8)
	opusBuf[7] = byte(timestamp)
	opusBuf[8] = byte(f.trackSSRC >> 24)
	opusBuf[9] = byte(f.trackSSRC >> 16)
	opusBuf[10] = byte(f.trackSSRC >> 8)
	opusBuf[11] = byte(f.trackSSRC)
	copy(opusBuf[12:], payload)

	logBridge("codec", "Opus PASSTHROUGH: sending to WebRTC SSRC=%d SEQ=%d TS=%d size=%d", f.trackSSRC, currentSeq, timestamp, len(payload))
	return f.trackWriter.WriteRTP(ctx, opusBuf)
}

func (f *sipOpusPassthroughForwarder) GetSSRC() uint32 {
	return f.trackSSRC
}

func (f *sipOpusPassthroughForwarder) Write(data []byte) (int, error) {
	return f.WriteRTP(context.Background(), data)
}

// sipCodecForwarder converts SIP RTP (PCMU) to browser RTP (Opus)
// Zero-allocation design with manual RTP header parsing/building
type sipCodecForwarder struct {
	trackWriter domain.RTPWriter                     // For writing to WebRTC track
	transcoder  *codec.ZeroAllocPCMUToOpusTranscoder // PCMU → Opus transcoder (0 allocs/op)
	opusBuf     [4000]byte                           // Pre-allocated Opus output buffer (0 allocs)
	rtpOutBuf   [4100]byte                           // Pre-allocated RTP output buffer (12 + 4000)
	trackSSRC   uint32                               // SSRC for the WebRTC track
	seqNum      uint16                               // RTP sequence number for Opus packets
	tsCounter   uint32                               // Timestamp counter (increments by 960 per 20ms frame)
	mu          sync.Mutex
}

func (f *sipCodecForwarder) WriteRTP(ctx context.Context, data []byte) (int, error) {
	if f.trackWriter == nil {
		return 0, fmt.Errorf("sipCodecForwarder not configured")
	}
	if f.transcoder == nil {
		return 0, fmt.Errorf("pcmu to opus transcoder not initialized")
	}

	// Manual RTP header parsing (zero-alloc)
	if len(data) < 12 {
		return 0, fmt.Errorf("rtp packet too short: %d bytes", len(data))
	}

	// Parse RTP header manually
	payloadType := data[1] & 0x7F
	_ = uint16(data[2])<<8 | uint16(data[3]) // seqNum (not used)
	timestamp := uint32(data[4])<<24 | uint32(data[5])<<16 | uint32(data[6])<<8 | uint32(data[7])
	_ = uint32(data[8])<<24 | uint32(data[9])<<16 | uint32(data[10])<<8 | uint32(data[11]) // ssrc (not used)
	marker := (data[1] & 0x80) != 0
	payload := data[12:]

	// Handle DTMF tones (RFC 2833, payload type 101)
	if payloadType == codec.PayloadTypeTelephoneEvent {
		logBridge("dtmf", "detected DTMF packet from SIP (PT=101)")
		dtmf, err := codec.ParseDTMFPayload(payload)
		if err != nil {
			logBridge("dtmf", "failed to parse DTMF payload: %v", err)
			return len(data), nil
		}
		tone := codec.DTMFEventChar(dtmf.Event)
		logBridge("dtmf", "✓ DTMF from SIP: tone='%c' event=%d duration=%d", tone, dtmf.Event, dtmf.Duration)

		// Send DTMF event to browser via WebSocket
		if wsClientHub.HasConn() {
			dtmfMsg := struct {
				Tone      string `json:"tone"`
				Event     uint8  `json:"event"`
				Duration  uint16 `json:"duration"`
				Timestamp uint32 `json:"timestamp"`
			}{
				Tone:      string([]byte{tone}),
				Event:     dtmf.Event,
				Duration:  dtmf.Duration,
				Timestamp: timestamp,
			}
			data, _ := json.Marshal(dtmfMsg)
			_ = wsClientHub.Send(WSMessage{
				Type: "dtmf",
				Data: data,
			})
		}

		// Build DTMF RTP packet manually (zero-alloc)
		f.mu.Lock()
		currentSeq := f.seqNum
		f.seqNum++
		f.mu.Unlock()

		dtmfBuf := f.rtpOutBuf[:12+len(payload)]
		dtmfBuf[0] = 0x80                                   // V=2
		dtmfBuf[1] = 0x80 | codec.PayloadTypeTelephoneEvent // M=1, PT=101
		dtmfBuf[2] = byte(currentSeq >> 8)
		dtmfBuf[3] = byte(currentSeq)
		dtmfBuf[4] = byte(timestamp >> 24)
		dtmfBuf[5] = byte(timestamp >> 16)
		dtmfBuf[6] = byte(timestamp >> 8)
		dtmfBuf[7] = byte(timestamp)
		dtmfBuf[8] = byte(f.trackSSRC >> 24)
		dtmfBuf[9] = byte(f.trackSSRC >> 16)
		dtmfBuf[10] = byte(f.trackSSRC >> 8)
		dtmfBuf[11] = byte(f.trackSSRC)
		copy(dtmfBuf[12:], payload)

		if _, err := f.trackWriter.WriteRTP(ctx, dtmfBuf); err != nil {
			logBridge("dtmf", "failed to write DTMF to WebRTC: %v", err)
			return 0, err
		}

		return len(data), nil
	}

	// Skip non-DTMF, non-audio packets (comfort noise PT 13, etc.)
	if payloadType != 0 {
		logBridge("codec", "skipping non-PCMU packet (PT=%d)", payloadType)
		return len(data), nil // Success but don't forward
	}

	// Transcode PCMU payload to Opus (0 allocs/op with pre-allocated buffer)
	n, err := f.transcoder.TranscodeFrameInto(payload, f.opusBuf[:])
	if err != nil {
		logBridge("codec", "pcmu to opus transcode failed: %v", err)
		return 0, err
	}
	opusPayload := f.opusBuf[:n]

	// Build Opus RTP packet manually (zero-alloc)
	f.mu.Lock()
	currentSeq := f.seqNum
	currentTS := f.tsCounter
	f.seqNum++
	f.tsCounter += 960 // Opus frame = 20ms @ 48kHz = 960 samples
	f.mu.Unlock()

	packetLen := 12 + n
	opusBuf := f.rtpOutBuf[:packetLen]

	// RTP header
	opusBuf[0] = 0x80 // V=2
	opusBuf[1] = 111  // PT=111 (Opus), M=0
	if marker {
		opusBuf[1] |= 0x80
	}
	opusBuf[2] = byte(currentSeq >> 8)
	opusBuf[3] = byte(currentSeq)
	opusBuf[4] = byte(currentTS >> 24)
	opusBuf[5] = byte(currentTS >> 16)
	opusBuf[6] = byte(currentTS >> 8)
	opusBuf[7] = byte(currentTS)
	opusBuf[8] = byte(f.trackSSRC >> 24)
	opusBuf[9] = byte(f.trackSSRC >> 16)
	opusBuf[10] = byte(f.trackSSRC >> 8)
	opusBuf[11] = byte(f.trackSSRC)
	copy(opusBuf[12:], opusPayload)

	return f.trackWriter.WriteRTP(ctx, opusBuf)
}

func (f *sipCodecForwarder) GetSSRC() uint32 {
	return f.trackSSRC
}

func (f *sipCodecForwarder) Write(data []byte) (int, error) {
	logBridge("rtp", "sipCodecForwarder.Write() called (deprecated, use WriteRTP)")
	ctx := context.Background()
	return f.WriteRTP(ctx, data)
}

// logRTPWriter logs the first N RTP packets for debugging.
type logRTPWriter struct {
	Writer domain.RTPWriter
	N      int
	n      int
	mu     sync.Mutex
}

func (w *logRTPWriter) WriteRTP(ctx context.Context, packet []byte) (int, error) {
	w.mu.Lock()
	if w.n < w.N {
		w.n++
		logBridge("rtp", "softphone RTP packet #%d (%d bytes) -> WebRTC track", w.n, len(packet))
	}
	w.mu.Unlock()
	return w.Writer.WriteRTP(ctx, packet)
}

func (w *logRTPWriter) GetSSRC() uint32 {
	return w.Writer.GetSSRC()
}
