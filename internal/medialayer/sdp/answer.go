// Package sdp provides SDP answer generation for SIP (RTP/AVP) side.
package sdp

import (
	"fmt"
	"strings"

	"github.com/pion/sdp/v3"
)

// RTPAnswerParams configures the generated SDP answer for RTP/AVP (SIP side).
type RTPAnswerParams struct {
	UnicastAddress string // Our IP for connection/candidates
	RTPPort        int    // Port to receive RTP
	SessionID      uint64 // From offer origin; use 0 to derive from offer
}

// GenerateRTPAnswer generates an SDP answer (RTP/AVP) for SIP 200 OK, e.g. when bridging SIP to WebRTC.
func GenerateRTPAnswer(offer []byte, params RTPAnswerParams) ([]byte, error) {
	parsed := &sdp.SessionDescription{}
	if err := parsed.Unmarshal(offer); err != nil {
		return nil, fmt.Errorf("sdp unmarshal offer: %w", err)
	}
	sessionID := params.SessionID
	if sessionID == 0 {
		sessionID = parsed.Origin.SessionID
	}
	answer := sdp.SessionDescription{
		Version: 0,
		Origin: sdp.Origin{
			Username:       "-",
			SessionID:      sessionID,
			SessionVersion: sessionID + 2,
			NetworkType:    "IN",
			AddressType:    "IP4",
			UnicastAddress: params.UnicastAddress,
		},
		SessionName: "sip-stack",
		ConnectionInformation: &sdp.ConnectionInformation{
			NetworkType: "IN",
			AddressType: "IP4",
			Address:     &sdp.Address{Address: params.UnicastAddress},
		},
		TimeDescriptions: []sdp.TimeDescription{
			{Timing: sdp.Timing{StartTime: 0, StopTime: 0}},
		},
		MediaDescriptions: []*sdp.MediaDescription{
			{
				MediaName: sdp.MediaName{
					Media:   "audio",
					Port:    sdp.RangedPort{Value: params.RTPPort},
					Protos:  []string{"RTP", "AVP"},
					Formats: []string{"0", "101"}, // PCMU and telephone-event
				},
				Attributes: []sdp.Attribute{
					{Key: "rtpmap", Value: "0 PCMU/8000"},
					{Key: "rtpmap", Value: "101 telephone-event/8000"}, // RFC 2833 DTMF
					{Key: "fmtp", Value: "101 0-15"},                   // DTMF events 0-15
					{Key: "ptime", Value: "20"},
					{Key: "maxptime", Value: "150"},
					{Key: "sendrecv"}, // we receive from softphone and send browser mic
				},
			},
		},
	}
	out, err := answer.Marshal()
	if err != nil {
		return nil, fmt.Errorf("sdp marshal answer: %w", err)
	}
	return out, nil
}

// RemoteRTPAddress is the IP and port where the remote party will receive RTP (from the SDP offer).
type RemoteRTPAddress struct {
	IP   string
	Port int
}

// ParseRemoteRTPAddress parses the first audio media connection address and port from an SDP offer.
// Returns zero port if not found.
func ParseRemoteRTPAddress(offer []byte) (RemoteRTPAddress, error) {
	parsed := &sdp.SessionDescription{}
	if err := parsed.Unmarshal(offer); err != nil {
		return RemoteRTPAddress{}, fmt.Errorf("sdp unmarshal: %w", err)
	}
	ip := ""
	if parsed.ConnectionInformation != nil && parsed.ConnectionInformation.Address != nil {
		ip = parsed.ConnectionInformation.Address.Address
	}
	port := 0
	for _, m := range parsed.MediaDescriptions {
		if m.MediaName.Media != "audio" {
			continue
		}
		if m.ConnectionInformation != nil && m.ConnectionInformation.Address != nil && ip == "" {
			ip = m.ConnectionInformation.Address.Address
		}
		port = m.MediaName.Port.Value
		break
	}
	return RemoteRTPAddress{IP: ip, Port: port}, nil
}

// EnsureMidInAnswer appends a=mid:0 to the first media section if missing (some gateways expect it).
func EnsureMidInAnswer(sdpStr string) string {
	if len(sdpStr) == 0 {
		return sdpStr
	}
	// Simple check: if "a=mid:" already present, return as-is.
	if strings.Contains(sdpStr, "a=mid:") {
		return sdpStr
	}
	// Append a=mid:0 after first m= line (media section). For simplicity, append at end of SDP before final newline.
	return strings.TrimSuffix(sdpStr, "\r\n") + "\r\na=mid:0\r\n"
}

// CodecSupport represents which codecs are supported in an SDP
type CodecSupport struct {
	Opus bool
	PCMU bool
}

// DetectCodecSupport analyzes an SDP offer to determine which codecs are supported
func DetectCodecSupport(offer []byte) (CodecSupport, error) {
	parsed := &sdp.SessionDescription{}
	if err := parsed.Unmarshal(offer); err != nil {
		return CodecSupport{}, fmt.Errorf("sdp unmarshal: %w", err)
	}

	support := CodecSupport{}
	for _, m := range parsed.MediaDescriptions {
		if m.MediaName.Media != "audio" {
			continue
		}

		// Check rtpmap attributes for codec names
		for _, attr := range m.Attributes {
			if attr.Key == "rtpmap" {
				value := strings.ToLower(attr.Value)
				if strings.Contains(value, "opus") {
					support.Opus = true
				}
				if strings.Contains(value, "pcmu") {
					support.PCMU = true
				}
			}
		}

		// Also check format IDs (0 = PCMU by default)
		for _, format := range m.MediaName.Formats {
			if format == "0" {
				support.PCMU = true
			}
		}
	}

	return support, nil
}

// GenerateRTPAnswerWithCodec generates an SDP answer with specific codec preference
func GenerateRTPAnswerWithCodec(offer []byte, params RTPAnswerParams, preferOpus bool) ([]byte, error) {
	parsed := &sdp.SessionDescription{}
	if err := parsed.Unmarshal(offer); err != nil {
		return nil, fmt.Errorf("sdp unmarshal offer: %w", err)
	}
	sessionID := params.SessionID
	if sessionID == 0 {
		sessionID = parsed.Origin.SessionID
	}

	// Build codec list based on preference and offer support
	var formats []string
	var attributes []sdp.Attribute

	if preferOpus {
		// Prefer Opus (PT 111) if both sides support it
		formats = []string{"111", "0", "101"} // Opus, PCMU, telephone-event
		attributes = []sdp.Attribute{
			{Key: "rtpmap", Value: "111 opus/48000/2"},
			{Key: "fmtp", Value: "111 minptime=10;useinbandfec=1"},
			{Key: "rtpmap", Value: "0 PCMU/8000"},
			{Key: "rtpmap", Value: "101 telephone-event/8000"},
			{Key: "fmtp", Value: "101 0-15"},
			{Key: "ptime", Value: "20"},
			{Key: "maxptime", Value: "150"},
			{Key: "sendrecv"},
		}
	} else {
		// Fallback to PCMU only
		formats = []string{"0", "101"} // PCMU, telephone-event
		attributes = []sdp.Attribute{
			{Key: "rtpmap", Value: "0 PCMU/8000"},
			{Key: "rtpmap", Value: "101 telephone-event/8000"},
			{Key: "fmtp", Value: "101 0-15"},
			{Key: "ptime", Value: "20"},
			{Key: "maxptime", Value: "150"},
			{Key: "sendrecv"},
		}
	}

	answer := sdp.SessionDescription{
		Version: 0,
		Origin: sdp.Origin{
			Username:       "-",
			SessionID:      sessionID,
			SessionVersion: sessionID + 2,
			NetworkType:    "IN",
			AddressType:    "IP4",
			UnicastAddress: params.UnicastAddress,
		},
		SessionName: "sip-stack",
		ConnectionInformation: &sdp.ConnectionInformation{
			NetworkType: "IN",
			AddressType: "IP4",
			Address:     &sdp.Address{Address: params.UnicastAddress},
		},
		TimeDescriptions: []sdp.TimeDescription{
			{Timing: sdp.Timing{StartTime: 0, StopTime: 0}},
		},
		MediaDescriptions: []*sdp.MediaDescription{
			{
				MediaName: sdp.MediaName{
					Media:   "audio",
					Port:    sdp.RangedPort{Value: params.RTPPort},
					Protos:  []string{"RTP", "AVP"},
					Formats: formats,
				},
				Attributes: attributes,
			},
		},
	}
	out, err := answer.Marshal()
	if err != nil {
		return nil, fmt.Errorf("sdp marshal answer: %w", err)
	}
	return out, nil
}
