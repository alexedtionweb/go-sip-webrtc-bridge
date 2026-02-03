// Package bridge provides use cases for bridging SIP and WebRTC media.
package bridge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"alexander/sip-stack/internal/medialayer/domain"
)

// RTPListener listens on a UDP port and writes received RTP packets to an RTPWriter.
type RTPListener struct {
	conn *net.UDPConn
	port int
	mu   sync.Mutex
}

// NewRTPListener creates a UDP listener on an available port (0 = any).
func NewRTPListener(addr string) (*RTPListener, error) {
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("resolve udp: %w", err)
	}
	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return nil, fmt.Errorf("listen udp: %w", err)
	}
	port := 0
	if a, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		port = a.Port
	}
	return &RTPListener{conn: conn, port: port}, nil
}

// Port returns the local UDP port (0 if unknown).
func (r *RTPListener) Port() int {
	return r.port
}

// Serve starts forwarding RTP packets to the writer until context is cancelled.
// Logs when RTP UDP media is received: first packet, then a count every logInterval packets.
func (r *RTPListener) Serve(ctx context.Context, writer domain.RTPWriter) error {
	buf := make([]byte, 1500)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		deadline := time.Now().Add(500 * time.Millisecond)
		if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
		if err := r.conn.SetReadDeadline(deadline); err != nil {
			return err
		}
		n, _, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var netErr net.Error
			if ok := errors.As(err, &netErr); ok && netErr.Timeout() {
				continue
			}
			return err
		}
		// Debug RTP logs disabled (use debug log level in main.go to see codec/rtp logs)
		if _, err := writer.WriteRTP(ctx, buf[:n]); err != nil {
			return err
		}
	}
}

// Close closes the UDP listener.
func (r *RTPListener) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn == nil {
		return nil
	}
	err := r.conn.Close()
	r.conn = nil
	return err
}
