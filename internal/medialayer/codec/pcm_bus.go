// Package codec provides audio codec conversion and PCM bridging.
package codec

import (
	"fmt"
	"sync"
	"time"
)

// PCMFrame represents raw audio PCM samples (16-bit signed, mono or stereo)
type PCMFrame struct {
	Samples   []int16   // PCM samples (16-bit signed)
	SampleLen int       // Number of samples
	SampleRate int      // Sample rate (8000, 16000, 48000, etc)
	Timestamp time.Time // When this frame was captured/decoded
}

// PCMBus is an internal audio bus that bridges between different codecs.
// For now, this is a simplified version that passes through audio
// In production, would use actual Opus encoding/decoding
type PCMBus struct {
	mu sync.Mutex
	done chan struct{}
}

// NewPCMBus creates a new PCM bridging bus.
// sampleRate: target sample rate for internal PCM (e.g., 16000)
func NewPCMBus(sampleRate int) (*PCMBus, error) {
	return &PCMBus{
		done: make(chan struct{}),
	}, nil
}

// Close closes the PCM bus and stops all processing.
func (b *PCMBus) Close() error {
	close(b.done)
	return nil
}

// DecodeOpusFrame decodes an Opus frame (from WebRTC) into PCM.
// NOTE: This is a stub implementation that passes through the data as-is.
// In production, would use github.com/hraban/opus or similar.
func (b *PCMBus) DecodeOpusFrame(opusData []byte) (*PCMFrame, error) {
	// For now, treat input as raw PCM data
	// Real implementation would decode Opus to 16-bit samples
	if len(opusData) == 0 {
		return nil, fmt.Errorf("empty opus data")
	}

	// Convert bytes to PCM samples (assuming already in 16-bit format from WebRTC)
	pcm := make([]int16, len(opusData)/2)
	for i := 0; i < len(opusData)/2; i++ {
		// Little-endian 16-bit
		pcm[i] = int16(opusData[i*2]) | int16(opusData[i*2+1])<<8
	}

	return &PCMFrame{
		Samples:    pcm,
		SampleLen:  len(pcm),
		SampleRate: 48000,
		Timestamp:  time.Now(),
	}, nil
}

// EncodePCMToOpus encodes PCM samples into Opus (for sending to browser).
// NOTE: This is a stub that passes through data as-is.
func (b *PCMBus) EncodePCMToOpus(pcm *PCMFrame) ([]byte, error) {
	if pcm == nil || len(pcm.Samples) == 0 {
		return nil, fmt.Errorf("empty pcm data")
	}

	// Convert PCM to bytes
	opusData := make([]byte, len(pcm.Samples)*2)
	for i, sample := range pcm.Samples {
		opusData[i*2] = byte(sample)
		opusData[i*2+1] = byte(sample >> 8)
	}

	return opusData, nil
}

// DecodePCMUFrame decodes a PCMU frame (from SIP) into PCM.
// PCMU (G.711 µ-law) uses 8-bit samples, output is 16-bit PCM
func DecodePCMUFrame(pcmuData []byte) (*PCMFrame, error) {
	pcm := make([]int16, len(pcmuData))
	for i, b := range pcmuData {
		pcm[i] = muLawDecode(b)
	}
	return &PCMFrame{
		Samples:    pcm,
		SampleLen:  len(pcm),
		SampleRate: 8000, // PCMU is always 8kHz
		Timestamp:  time.Now(),
	}, nil
}

// EncodePCMToPCMU encodes PCM samples into PCMU (for sending to SIP).
// Input: 16-bit PCM samples
// Output: 8-bit PCMU samples
func EncodePCMToPCMU(pcm *PCMFrame) []byte {
	pcmuData := make([]byte, len(pcm.Samples))
	for i, sample := range pcm.Samples {
		pcmuData[i] = muLawEncode(sample)
	}
	return pcmuData
}

// muLawDecode decodes an 8-bit µ-law sample to 16-bit PCM
// Standard µ-law to linear conversion (ITU-T G.711)
func muLawDecode(b byte) int16 {
	b = ^b
	e := (b >> 4) & 0x0F
	m := b & 0x0F
	v := (int16(m) << (e + 3)) + (0x80 << e)
	if (b & 0x80) != 0 {
		return v
	}
	return -v
}

// muLawEncode encodes a 16-bit PCM sample to 8-bit µ-law
// Linear to µ-law conversion (ITU-T G.711)
func muLawEncode(v int16) byte {
	bias := int16(0x84)
	mask := byte(0x80)
	if v < 0 {
		v = -v
		mask = 0x00
	}
	v += bias
	e := byte(0)
	for v > 0xFF {
		e++
		v >>= 1
	}
	return ((e << 4) | ((byte(v) ^ 0xFF) & 0x0F)) | mask
}

// SIPRTPPayloadType represents RTP payload types for SIP
const (
	PayloadTypePCMU         = 0   // G.711 µ-law
	PayloadTypeG722         = 9   // G.722
	PayloadTypeOpus         = 111 // Opus (not in standard but used)
	PayloadTypeTelephoneEvent = 101 // DTMF
)

// SampleRateForPayloadType returns the sample rate for an RTP payload type
func SampleRateForPayloadType(pt uint8) int {
	switch pt {
	case PayloadTypePCMU:
		return 8000 // G.711 µ-law
	case PayloadTypeG722:
		return 8000 // G.722 (internally 16kHz but signaled as 8kHz)
	case PayloadTypeOpus:
		return 48000
	default:
		return 8000 // default
	}
}
// DTMFPayload represents an RFC 2833 DTMF (telephone event) packet
type DTMFPayload struct {
	Event     uint8  // Event (0-15 = 0-9*#, 16-18 = A-D, 19 = flash)
	Duration  uint16 // Duration in timestamp units
	End       bool   // End of DTMF event
	Reserved  uint8  // Reserved bits
	Volume    uint8  // Power level (0-63)
	Timestamp uint32 // RTP timestamp
}

// DTMFEventChar maps DTMF event numbers to characters
func DTMFEventChar(event uint8) byte {
	switch event {
	case 0:
		return '0'
	case 1:
		return '1'
	case 2:
		return '2'
	case 3:
		return '3'
	case 4:
		return '4'
	case 5:
		return '5'
	case 6:
		return '6'
	case 7:
		return '7'
	case 8:
		return '8'
	case 9:
		return '9'
	case 10:
		return '*'
	case 11:
		return '#'
	case 12:
		return 'A'
	case 13:
		return 'B'
	case 14:
		return 'C'
	case 15:
		return 'D'
	default:
		return '?'
	}
}

// ParseDTMFPayload extracts DTMF event from RFC 2833 RTP payload
// Payload format: [1 byte event][1 byte R(1)|E(1)|R(1)|Volume(5)][2 bytes duration]
func ParseDTMFPayload(payload []byte) (*DTMFPayload, error) {
	if len(payload) < 4 {
		return nil, fmt.Errorf("DTMF payload too short: %d bytes", len(payload))
	}

	event := payload[0]
	flags := payload[1]
	duration := uint16(payload[2])<<8 | uint16(payload[3])

	return &DTMFPayload{
		Event:    event & 0x1F,
		Duration: duration,
		End:      (flags & 0x80) != 0, // E bit
		Volume:   flags & 0x3F,
	}, nil
}

// EncodeDTMFPayload encodes a DTMF event into RFC 2833 RTP payload
func EncodeDTMFPayload(event uint8, duration uint16, volume uint8, endOfEvent bool) []byte {
	payload := make([]byte, 4)
	payload[0] = event & 0x1F

	flags := uint8(0)
	if endOfEvent {
		flags |= 0x80 // E bit
	}
	flags |= volume & 0x3F

	payload[1] = flags
	payload[2] = uint8(duration >> 8)
	payload[3] = uint8(duration & 0xFF)

	return payload
}