package codec

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pion/sdp/v3"
)

// RTPCodec represents a codec mapping from SDP
type RTPCodec struct {
	PayloadType uint8
	Name        string
	ClockRate   int
	Channels    int
}

// ParseRTPCodecs extracts codec mappings from SDP (a=rtpmap lines)
// This is how Asterisk does it - never assume PT, always derive from SDP
// Also handles static payload types (0-95) per RFC 3551
func ParseRTPCodecs(sd *sdp.SessionDescription) map[uint8]RTPCodec {
	codecs := make(map[uint8]RTPCodec)

	// Static payload types per RFC 3551 (don't need a=rtpmap)
	staticCodecs := map[uint8]RTPCodec{
		0:  {PayloadType: 0, Name: "pcmu", ClockRate: 8000, Channels: 1},
		3:  {PayloadType: 3, Name: "gsm", ClockRate: 8000, Channels: 1},
		4:  {PayloadType: 4, Name: "g723", ClockRate: 8000, Channels: 1},
		5:  {PayloadType: 5, Name: "dvi4", ClockRate: 8000, Channels: 1},
		6:  {PayloadType: 6, Name: "dvi4", ClockRate: 16000, Channels: 1},
		7:  {PayloadType: 7, Name: "lpc", ClockRate: 8000, Channels: 1},
		8:  {PayloadType: 8, Name: "pcma", ClockRate: 8000, Channels: 1},
		9:  {PayloadType: 9, Name: "g722", ClockRate: 8000, Channels: 1},
		10: {PayloadType: 10, Name: "l16", ClockRate: 44100, Channels: 2},
		11: {PayloadType: 11, Name: "l16", ClockRate: 44100, Channels: 1},
		12: {PayloadType: 12, Name: "qcelp", ClockRate: 8000, Channels: 1},
		13: {PayloadType: 13, Name: "cn", ClockRate: 8000, Channels: 1},
		14: {PayloadType: 14, Name: "mpa", ClockRate: 90000, Channels: 1},
		15: {PayloadType: 15, Name: "g728", ClockRate: 8000, Channels: 1},
		16: {PayloadType: 16, Name: "dvi4", ClockRate: 11025, Channels: 1},
		17: {PayloadType: 17, Name: "dvi4", ClockRate: 22050, Channels: 1},
		18: {PayloadType: 18, Name: "g729", ClockRate: 8000, Channels: 1},
	}

	for _, md := range sd.MediaDescriptions {
		if md.MediaName.Media != "audio" {
			continue
		}

		// First, add static codecs that are listed in m= line
		// m=audio 54177 RTP/AVP 0 8 3 101
		for _, format := range md.MediaName.Formats {
			pt, err := strconv.Atoi(format)
			if err != nil {
				continue
			}
			// If it's a static PT and not yet in our map, add it
			if staticCodec, ok := staticCodecs[uint8(pt)]; ok {
				codecs[uint8(pt)] = staticCodec
			}
		}

		// Then parse a=rtpmap lines (these override static mappings if present)
		for _, attr := range md.Attributes {
			if attr.Key != "rtpmap" {
				continue
			}

			// Parse: "rtpmap:106 opus/48000/2"
			parts := strings.Split(attr.Value, " ")
			if len(parts) != 2 {
				continue
			}

			pt, err := strconv.Atoi(parts[0])
			if err != nil {
				continue
			}

			// Parse: "opus/48000/2" or "PCMU/8000"
			codecParts := strings.Split(parts[1], "/")
			if len(codecParts) < 2 {
				continue
			}

			channels := 1
			if len(codecParts) == 3 {
				if ch, err := strconv.Atoi(codecParts[2]); err == nil {
					channels = ch
				}
			}

			clockRate, err := strconv.Atoi(codecParts[1])
			if err != nil {
				continue
			}

			codecs[uint8(pt)] = RTPCodec{
				PayloadType: uint8(pt),
				Name:        strings.ToLower(codecParts[0]),
				ClockRate:   clockRate,
				Channels:    channels,
			}
		}
	}

	return codecs
}

// FindCodecByName searches for a codec by name in the codec map
func FindCodecByName(codecs map[uint8]RTPCodec, name string) (RTPCodec, bool) {
	name = strings.ToLower(name)
	for _, codec := range codecs {
		if strings.ToLower(codec.Name) == name {
			return codec, true
		}
	}
	return RTPCodec{}, false
}

// NegotiateCodec selects the best codec between offer and answer
// Returns the payload type to use and the codec info
func NegotiateCodec(offerCodecs, answerCodecs map[uint8]RTPCodec, preferredNames []string) (uint8, RTPCodec, error) {
	// Try preferred codecs first
	for _, name := range preferredNames {
		name = strings.ToLower(name)
		for pt, codec := range answerCodecs {
			if strings.ToLower(codec.Name) == name {
				// Check if offer also supports this codec
				if _, ok := offerCodecs[pt]; ok {
					return pt, codec, nil
				}
				// Check if offer has same codec with different PT
				if _, ok := FindCodecByName(offerCodecs, name); ok {
					// Use answer's PT (we received it)
					return pt, codec, nil
				}
			}
		}
	}

	// Fallback: use first common codec
	for pt, codec := range answerCodecs {
		if _, ok := offerCodecs[pt]; ok {
			return pt, codec, nil
		}
	}

	return 0, RTPCodec{}, fmt.Errorf("no common codec found")
}
