package main

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"alexander/sip-stack/internal/medialayer/codec"
	"alexander/sip-stack/internal/medialayer/metrics"
)

// simulateCall simulates a single call's media processing.
func simulateCall(ctx context.Context, callID string, collector *metrics.MetricsCollector, duration time.Duration) error {
	cm := collector.StartCall(callID)
	defer collector.EndCall(callID)

	// Create transcoders
	pcmuToOpus, err := codec.NewZeroAllocPCMUToOpusTranscoder()
	if err != nil {
		return fmt.Errorf("NewZeroAllocPCMUToOpusTranscoder: %w", err)
	}

	opusToPcmu, err := codec.NewZeroAllocOpusToPCMUTranscoder()
	if err != nil {
		return fmt.Errorf("NewZeroAllocOpusToPCMUTranscoder: %w", err)
	}

	// Create dummy frames
	pcmuFrame := make([]byte, 160) // 20ms at 8kHz
	for i := range pcmuFrame {
		pcmuFrame[i] = byte(rand.Intn(256))
	}

	// Simulate 20ms packet intervals
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	endTime := time.Now().Add(duration)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if time.Now().After(endTime) {
				return nil
			}

			// Simulate bidirectional media processing

			// Direction 1: PCMU → Opus (SIP → Browser)
			start := time.Now()
			opusBuf := make([]byte, 4000)
			n, err := pcmuToOpus.TranscodeFrameInto(pcmuFrame, opusBuf)
			if err != nil {
				return fmt.Errorf("PCMU→Opus: %w", err)
			}
			opusFrame := opusBuf[:n]
			cm.RecordTranscode(time.Since(start))
			cm.PacketsSent.Add(1)
			cm.BytesSent.Add(uint64(len(opusFrame)))

			// Direction 2: Opus → PCMU (Browser → SIP)
			start = time.Now()
			pcmuBuf := make([]byte, 160)
			nOut, err := opusToPcmu.TranscodeFrameInto(opusFrame, pcmuBuf)
			if err != nil {
				return fmt.Errorf("Opus→PCMU: %w", err)
			}
			pcmuOut := pcmuBuf[:nOut]
			cm.RecordTranscode(time.Since(start))
			cm.PacketsRecv.Add(1)
			cm.BytesRecv.Add(uint64(len(pcmuOut)))
		}
	}
}

// BenchmarkConcurrentCalls simulates multiple concurrent calls.
func BenchmarkConcurrentCalls(b *testing.B) {
	concurrency := []int{1, 5, 10, 20, 50}
	callDuration := 5 * time.Second

	for _, numCalls := range concurrency {
		b.Run(fmt.Sprintf("Calls_%d", numCalls), func(b *testing.B) {
			collector := metrics.NewMetricsCollector()

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ctx, cancel := context.WithTimeout(context.Background(), callDuration+1*time.Second)

				var wg sync.WaitGroup
				var errCount atomic.Int32

				for j := 0; j < numCalls; j++ {
					wg.Add(1)
					go func(id int) {
						defer wg.Done()
						callID := fmt.Sprintf("call-%d-%d", i, id)
						if err := simulateCall(ctx, callID, collector, callDuration); err != nil {
							errCount.Add(1)
						}
					}(j)
				}

				wg.Wait()
				cancel()

				if errCount.Load() > 0 {
					b.Fatalf("Errors in %d calls", errCount.Load())
				}
			}

			b.StopTimer()
			summary := collector.GetSummary()
			b.ReportMetric(float64(summary.TotalPacketsSent)/float64(b.N), "packets/op")
			b.ReportMetric(summary.AvgTranscodeLatMs, "ms/transcode")
		})
	}
}

// TestConcurrentCallsCapacity tests maximum concurrent call capacity.
func TestConcurrentCallsCapacity(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping capacity test in short mode")
	}

	callDuration := 10 * time.Second
	maxCalls := 100
	collector := metrics.NewMetricsCollector()

	ctx, cancel := context.WithTimeout(context.Background(), callDuration+2*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	var successCount atomic.Int32
	var errorCount atomic.Int32

	t.Logf("Starting capacity test: %d concurrent calls for %v", maxCalls, callDuration)
	startTime := time.Now()

	for i := 0; i < maxCalls; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			callID := fmt.Sprintf("capacity-test-call-%d", id)
			if err := simulateCall(ctx, callID, collector, callDuration); err != nil {
				errorCount.Add(1)
				t.Logf("Call %s failed: %v", callID, err)
			} else {
				successCount.Add(1)
			}
		}(i)

		// Stagger call starts slightly to simulate real-world conditions
		time.Sleep(10 * time.Millisecond)
	}

	wg.Wait()
	totalTime := time.Since(startTime)

	summary := collector.GetSummary()
	t.Logf("\n=== Capacity Test Results ===")
	t.Logf("Total calls attempted: %d", maxCalls)
	t.Logf("Successful calls: %d", successCount.Load())
	t.Logf("Failed calls: %d", errorCount.Load())
	t.Logf("Test duration: %v", totalTime)
	t.Logf("Total packets sent: %d", summary.TotalPacketsSent)
	t.Logf("Total packets recv: %d", summary.TotalPacketsRecv)
	t.Logf("Total bytes sent: %d", summary.TotalBytesSent)
	t.Logf("Total bytes recv: %d", summary.TotalBytesRecv)
	t.Logf("Avg transcode latency: %.2f ms", summary.AvgTranscodeLatMs)

	if errorCount.Load() > 0 {
		t.Errorf("Capacity test had %d failures out of %d calls", errorCount.Load(), maxCalls)
	}
}

// BenchmarkCallSetupTeardown measures call lifecycle overhead.
func BenchmarkCallSetupTeardown(b *testing.B) {
	collector := metrics.NewMetricsCollector()

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		callID := fmt.Sprintf("setup-test-%d", i)
		cm := collector.StartCall(callID)

		// Create transcoders (verify no errors)
		_, err := codec.NewZeroAllocPCMUToOpusTranscoder()
		if err != nil {
			b.Fatalf("NewZeroAllocPCMUToOpusTranscoder: %v", err)
		}

		_, err = codec.NewZeroAllocOpusToPCMUTranscoder()
		if err != nil {
			b.Fatalf("NewZeroAllocOpusToPCMUTranscoder: %v", err)
		}

		// Cleanup
		collector.EndCall(callID)

		// Verify metrics
		if cm.CallID != callID {
			b.Fatalf("Expected callID %s, got %s", callID, cm.CallID)
		}
	}
}
