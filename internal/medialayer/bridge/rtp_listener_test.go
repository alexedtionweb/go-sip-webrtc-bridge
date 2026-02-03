package bridge

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"alexander/sip-stack/internal/medialayer/domain"
)

type mockRTPWriter struct {
	mu      sync.Mutex
	packets [][]byte
	ssrc    uint32
}

func (m *mockRTPWriter) WriteRTP(ctx context.Context, packet []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.packets = append(m.packets, append([]byte(nil), packet...))
	return len(packet), nil
}

func (m *mockRTPWriter) GetSSRC() uint32 {
	return m.ssrc
}

func (m *mockRTPWriter) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.packets)
}

func TestNewRTPListener(t *testing.T) {
	l, err := NewRTPListener("127.0.0.1:0")
	if err != nil {
		t.Fatalf("NewRTPListener: %v", err)
	}
	defer l.Close()
	if l.Port() == 0 {
		t.Error("expected non-zero port")
	}
}

func TestRTPListener_Serve(t *testing.T) {
	l, err := NewRTPListener("127.0.0.1:0")
	if err != nil {
		t.Fatalf("NewRTPListener: %v", err)
	}
	defer l.Close()
	writer := &mockRTPWriter{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = l.Serve(ctx, writer)
	}()
	// Send one RTP-like packet to the listener
	addr, err := net.ResolveUDPAddr("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ResolveUDPAddr: %v", err)
	}
	conn, err := net.DialUDP("udp", addr, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: l.Port()})
	if err != nil {
		t.Fatalf("DialUDP: %v", err)
	}
	defer conn.Close()
	_, err = conn.Write([]byte("fake-rtp-packet"))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if writer.count() != 1 {
		t.Errorf("expected 1 packet written, got %d", writer.count())
	}
	cancel()
}

var _ domain.RTPWriter = (*mockRTPWriter)(nil)
