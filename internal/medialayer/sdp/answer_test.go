package sdp

import (
	"strings"
	"testing"
)

func TestGenerateRTPAnswer(t *testing.T) {
	offer := []byte("v=0\r\no=- 1 1 IN IP4 0.0.0.0\r\ns=-\r\nt=0 0\r\nm=audio 9 RTP/AVP 0\r\n")
	params := RTPAnswerParams{
		UnicastAddress: "192.168.1.1",
		RTPPort:        16000,
	}
	out, err := GenerateRTPAnswer(offer, params)
	if err != nil {
		t.Fatalf("GenerateRTPAnswer: %v", err)
	}
	if !strings.Contains(string(out), "192.168.1.1") {
		t.Errorf("expected unicast address in answer: %s", out)
	}
	if !strings.Contains(string(out), "16000") {
		t.Errorf("expected RTP port in answer: %s", out)
	}
	if !strings.Contains(string(out), "PCMU/8000") {
		t.Errorf("expected PCMU codec in answer: %s", out)
	}
}

func TestEnsureMidInAnswer(t *testing.T) {
	tests := []struct {
		name   string
		in     string
		hasMid bool
	}{
		{"empty", "", false},
		{"already has mid", "a=mid:0\r\n", true},
		{"append mid", "v=0\r\nm=audio 9 RTP/AVP 0\r\n", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := EnsureMidInAnswer(tt.in)
			if tt.hasMid && !strings.Contains(got, "a=mid:0") {
				t.Errorf("EnsureMidInAnswer: expected a=mid:0 in output, got %q", got)
			}
			if tt.in != "" && tt.name == "already has mid" && got != tt.in {
				t.Errorf("EnsureMidInAnswer: should not change when mid present: got %q", got)
			}
		})
	}
}
