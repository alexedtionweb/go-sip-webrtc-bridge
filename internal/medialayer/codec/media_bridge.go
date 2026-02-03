package codec

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"strings"
	"sync"
)

// RTPPacket is a minimal RTP packet parser for extracting payload
// This is a simplified version - full RTP parsing would handle all fields
type RTPPacket struct {
	PayloadType uint8
	Sequence    uint16
	Timestamp   uint32
	SSRC        uint32
	Payload     []byte
}

// ParseRTPPacket parses a raw RTP packet
func ParseRTPPacket(data []byte) (*RTPPacket, error) {
	if len(data) < 12 {
		return nil, fmt.Errorf("rtp packet too short: %d bytes", len(data))
	}

	// RTP header format (RFC 3550):
	// V(2), P(1), X(1), CC(4), M(1), PT(7), Sequence(16), Timestamp(32), SSRC(32)
	v := (data[0] >> 6) & 0x03
	if v != 2 {
		return nil, fmt.Errorf("unsupported RTP version: %d", v)
	}

	csrcCount := data[0] & 0x0F
	payloadType := data[1] & 0x7F
	sequence := binary.BigEndian.Uint16(data[2:4])
	timestamp := binary.BigEndian.Uint32(data[4:8])
	ssrc := binary.BigEndian.Uint32(data[8:12])

	headerLen := 12 + int(csrcCount)*4
	if len(data) < headerLen {
		return nil, fmt.Errorf("rtp packet truncated: expected %d bytes, got %d", headerLen, len(data))
	}

	return &RTPPacket{
		PayloadType: payloadType,
		Sequence:    sequence,
		Timestamp:   timestamp,
		SSRC:        ssrc,
		Payload:     data[headerLen:],
	}, nil
}

// BuildRTPPacket constructs a raw RTP packet from components
func BuildRTPPacket(payloadType uint8, sequence uint16, timestamp uint32, ssrc uint32, payload []byte) []byte {
	pkt := make([]byte, 12+len(payload))
	pkt[0] = 0x80 | (payloadType & 0x7F) // V=2, PT
	binary.BigEndian.PutUint16(pkt[2:4], sequence)
	binary.BigEndian.PutUint32(pkt[4:8], timestamp)
	binary.BigEndian.PutUint32(pkt[8:12], ssrc)
	copy(pkt[12:], payload)
	return pkt
}

// MediaBridge bridges audio between browser (Opus/SRTP) and SIP (PCMU/RTP)
type MediaBridge struct {
	pcmBus *PCMBus

	// RTP state for each direction
	browserSSRC    uint32
	sipSSRC        uint32
	browserSeq     uint16
	sipSeq         uint16
	browserTS      uint32
	sipTS          uint32

	// Codec mappings (from SDP negotiation)
	sipCodecs     map[uint8]RTPCodec // PT → codec from SIP peer
	browserCodecs map[uint8]RTPCodec // PT → codec from browser
	sipPT         uint8              // Negotiated PT for SIP side
	browserPT     uint8              // Negotiated PT for browser side

	// Converters
	opusToPCMU chan []byte // Opus frames from browser → PCMU for SIP
	pcmuToOpus chan []byte // PCMU frames from SIP → Opus for browser

	mu   sync.Mutex
	done <-chan struct{}
}

// NewMediaBridge creates a new media bridge with codec conversion
func NewMediaBridge(sampleRate int, done <-chan struct{}) (*MediaBridge, error) {
	pcmBus, err := NewPCMBus(sampleRate)
	if err != nil {
		return nil, err
	}

	return &MediaBridge{
		pcmBus:        pcmBus,
		browserSSRC:   0x12345678,
		sipSSRC:       0x87654321,
		sipCodecs:     make(map[uint8]RTPCodec),
		browserCodecs: make(map[uint8]RTPCodec),
		sipPT:         0, // Default PCMU
		browserPT:     111, // Default Opus
		opusToPCMU:    make(chan []byte, 10),
		pcmuToOpus:    make(chan []byte, 10),
		done:          done,
	}, nil
}

// SetSIPCodecs sets the codec map from SIP peer's SDP
func (mb *MediaBridge) SetSIPCodecs(codecs map[uint8]RTPCodec, selectedPT uint8) {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	mb.sipCodecs = codecs
	mb.sipPT = selectedPT
}

// SetBrowserCodecs sets the codec map from browser's SDP
func (mb *MediaBridge) SetBrowserCodecs(codecs map[uint8]RTPCodec, selectedPT uint8) {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	mb.browserCodecs = codecs
	mb.browserPT = selectedPT
}

// Close closes the media bridge
func (mb *MediaBridge) Close() error {
	return mb.pcmBus.Close()
}

// ProcessBrowserRTP processes RTP from browser (Opus) and converts to PCMU for SIP
// This is called when browser sends audio via WebRTC
func (mb *MediaBridge) ProcessBrowserRTP(ctx context.Context, rtpData []byte) ([]byte, error) {
	pkt, err := ParseRTPPacket(rtpData)
	if err != nil {
		return nil, fmt.Errorf("parse browser rtp: %w", err)
	}

	// Get codec from SDP-derived map
	mb.mu.Lock()
	codec, ok := mb.browserCodecs[pkt.PayloadType]
	mb.mu.Unlock()

	if !ok {
		// Unknown PT - assume Opus (fallback)
		log.Printf("[codec] unknown browser payload type %d (not in SDP), assuming Opus", pkt.PayloadType)
		codec = RTPCodec{PayloadType: pkt.PayloadType, Name: "opus", ClockRate: 48000, Channels: 2}
	}

	// Decode based on actual codec name from SDP
	codecName := strings.ToLower(codec.Name)
	if codecName != "opus" {
		return nil, fmt.Errorf("browser codec %q not supported (only Opus)", codec.Name)
	}

	// Decode Opus → PCM
	pcm, err := mb.pcmBus.DecodeOpusFrame(pkt.Payload)
	if err != nil {
		return nil, fmt.Errorf("decode opus: %w", err)
	}

	// Encode PCM → PCMU
	pcmuPayload := EncodePCMToPCMU(pcm)

	// Build RTP packet for SIP (use negotiated SIP PT)
	mb.mu.Lock()
	seq := mb.sipSeq
	ts := mb.sipTS
	sipPT := mb.sipPT
	mb.sipSeq++
	mb.sipTS += uint32(len(pcmuPayload)) // Approximate, actual depends on sample rate
	mb.mu.Unlock()

	rtpPkt := BuildRTPPacket(sipPT, seq, ts, mb.sipSSRC, pcmuPayload)
	return rtpPkt, nil
}

// ProcessSIPRTP processes RTP from SIP (PCMU) and converts to Opus for browser
// This is called when SIP peer sends audio
func (mb *MediaBridge) ProcessSIPRTP(ctx context.Context, rtpData []byte) ([]byte, error) {
	pkt, err := ParseRTPPacket(rtpData)
	if err != nil {
		return nil, fmt.Errorf("parse sip rtp: %w", err)
	}

	// Get codec from SDP-derived map (Asterisk way)
	mb.mu.Lock()
	codec, ok := mb.sipCodecs[pkt.PayloadType]
	negotiatedPT := mb.sipPT
	mb.mu.Unlock()

	// CRITICAL: Only process the negotiated payload type (ignore comfort noise, DTMF, etc.)
	if pkt.PayloadType != negotiatedPT {
		// Silently skip non-audio packets (comfort noise PT 13, DTMF PT 101, etc.)
		return nil, nil // Return nil error to skip this packet without failing
	}

	if !ok {
		// Shouldn't happen if we're checking negotiatedPT, but fallback
		log.Printf("[codec] unknown SIP payload type %d (not in SDP), attempting PCMU decode", pkt.PayloadType)
		codec = RTPCodec{PayloadType: pkt.PayloadType, Name: "pcmu", ClockRate: 8000, Channels: 1}
	}

	// Decode based on actual codec name from SDP
	var pcm *PCMFrame
	codecName := strings.ToLower(codec.Name)
	
	switch codecName {
	case "pcmu":
		pcm, err = DecodePCMUFrame(pkt.Payload)
		if err != nil {
			return nil, fmt.Errorf("decode pcmu (PT %d): %w", pkt.PayloadType, err)
		}
	case "pcma":
		// TODO: implement PCMA decoder if needed
		return nil, fmt.Errorf("PCMA not yet supported")
	default:
		log.Printf("[codec] unsupported SIP codec %q (PT %d), skipping", codec.Name, pkt.PayloadType)
		return nil, nil // Skip unsupported codecs
	}

	// Encode PCM → Opus
	opusPayload, err := mb.pcmBus.EncodePCMToOpus(pcm)
	if err != nil {
		return nil, fmt.Errorf("encode opus: %w", err)
	}

	// Build RTP packet for browser (use negotiated browser PT)
	mb.mu.Lock()
	seq := mb.browserSeq
	ts := mb.browserTS
	browserPT := mb.browserPT
	mb.browserSeq++
	mb.browserTS += uint32(pkt.Timestamp) // Use SIP timestamp
	mb.mu.Unlock()

	rtpPkt := BuildRTPPacket(browserPT, seq, ts, mb.browserSSRC, opusPayload)
	return rtpPkt, nil
}
