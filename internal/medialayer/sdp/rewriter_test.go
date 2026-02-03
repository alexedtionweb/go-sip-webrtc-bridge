package sdp

import (
	"context"
	"strings"
	"testing"
)

func TestNoopRewriter(t *testing.T) {
	ctx := context.Background()
	r := NoopRewriter()
	in := "v=0\r\no=- 0 0 IN IP4 0.0.0.0\r\ns=-\r\nt=0 0\r\nm=audio 9 RTP/AVP 0\r\n"
	out, err := r.RewriteOffer(ctx, in)
	if err != nil {
		t.Fatalf("RewriteOffer: %v", err)
	}
	if out != in {
		t.Errorf("NoopRewriter should not change SDP: got %q", out)
	}
	ans, err := r.RewriteAnswer(ctx, in)
	if err != nil {
		t.Fatalf("RewriteAnswer: %v", err)
	}
	if ans != in {
		t.Errorf("RewriteAnswer noop: got %q", ans)
	}
}

func TestDefaultRewriter_Offer(t *testing.T) {
	ctx := context.Background()
	r := DefaultRewriter()
	in := "v=0\r\no=- 0 0 IN IP4 0.0.0.0\r\ns=-\r\nt=0 0\r\nm=audio 9 RTP/AVP 0\r\n"
	out, err := r.RewriteOffer(ctx, in)
	if err != nil {
		t.Fatalf("RewriteOffer: %v", err)
	}
	if !strings.Contains(out, "typ srflx") {
		t.Errorf("expected srflx candidate in output: %s", out)
	}
}
