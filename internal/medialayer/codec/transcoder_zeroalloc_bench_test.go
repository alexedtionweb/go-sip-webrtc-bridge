package codec_test

import (
	"testing"

	"alexander/sip-stack/internal/medialayer/codec"
)

// BenchmarkZeroAllocPCMUToOpus measures zero-allocation PCMU→Opus transcoding (0 allocs/op).
func BenchmarkZeroAllocPCMUToOpus(b *testing.B) {
	transcoder, err := codec.NewZeroAllocPCMUToOpusTranscoder()
	if err != nil {
		b.Fatalf("NewZeroAllocPCMUToOpusTranscoder: %v", err)
	}

	pcmuFrame := make([]byte, 160)
	for i := range pcmuFrame {
		pcmuFrame[i] = byte(i % 256)
	}

	// Pre-allocate output buffer (reused across iterations)
	outputBuf := make([]byte, 4000)

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_, err := transcoder.TranscodeFrameInto(pcmuFrame, outputBuf)
		if err != nil {
			b.Fatalf("TranscodeFrameInto: %v", err)
		}
	}
}

// BenchmarkZeroAllocOpusToPCMU measures zero-allocation Opus→PCMU transcoding (0 allocs/op).
func BenchmarkZeroAllocOpusToPCMU(b *testing.B) {
	// Create an Opus frame first
	encoder, err := codec.NewZeroAllocPCMUToOpusTranscoder()
	if err != nil {
		b.Fatalf("NewZeroAllocPCMUToOpusTranscoder: %v", err)
	}

	pcmuFrame := make([]byte, 160)
	for i := range pcmuFrame {
		pcmuFrame[i] = byte(i % 256)
	}

	opusBuf := make([]byte, 4000)
	n, err := encoder.TranscodeFrameInto(pcmuFrame, opusBuf)
	if err != nil {
		b.Fatalf("Create opus frame: %v", err)
	}
	opusFrame := opusBuf[:n]

	// Now benchmark decoding
	transcoder, err := codec.NewZeroAllocOpusToPCMUTranscoder()
	if err != nil {
		b.Fatalf("NewZeroAllocOpusToPCMUTranscoder: %v", err)
	}

	// Pre-allocate output buffer (reused across iterations)
	outputBuf := make([]byte, 160)

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_, err := transcoder.TranscodeFrameInto(opusFrame, outputBuf)
		if err != nil {
			b.Fatalf("TranscodeFrameInto: %v", err)
		}
	}
}

// BenchmarkZeroAllocBidirectional measures bidirectional transcoding with pre-allocated buffers.
func BenchmarkZeroAllocBidirectional(b *testing.B) {
	pcmuToOpus, err := codec.NewZeroAllocPCMUToOpusTranscoder()
	if err != nil {
		b.Fatalf("failed to create transcoder: %v", err)
	}

	opusToPcmu, err := codec.NewZeroAllocOpusToPCMUTranscoder()
	if err != nil {
		b.Fatalf("failed to create transcoder: %v", err)
	}

	pcmuFrame := make([]byte, 160)
	for i := range pcmuFrame {
		pcmuFrame[i] = byte(i % 256)
	}

	opusBuf := make([]byte, 4000)
	pcmuBuf := make([]byte, 160)

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		// PCMU → Opus
		n, err := pcmuToOpus.TranscodeFrameInto(pcmuFrame, opusBuf)
		if err != nil {
			b.Fatalf("PCMU to Opus: %v", err)
		}

		// Opus → PCMU
		_, err = opusToPcmu.TranscodeFrameInto(opusBuf[:n], pcmuBuf)
		if err != nil {
			b.Fatalf("Opus to PCMU: %v", err)
		}
	}
}

// BenchmarkParallelZeroAllocPCMUToOpus tests parallel zero-alloc performance.
func BenchmarkParallelZeroAllocPCMUToOpus(b *testing.B) {
	pcmuFrame := make([]byte, 160)
	for i := range pcmuFrame {
		pcmuFrame[i] = byte(i % 256)
	}

	b.ResetTimer()
	b.ReportAllocs()

	b.RunParallel(func(pb *testing.PB) {
		transcoder, err := codec.NewZeroAllocPCMUToOpusTranscoder()
		if err != nil {
			b.Fatalf("NewZeroAllocPCMUToOpusTranscoder: %v", err)
		}

		outputBuf := make([]byte, 4000)

		for pb.Next() {
			_, err := transcoder.TranscodeFrameInto(pcmuFrame, outputBuf)
			if err != nil {
				b.Fatalf("TranscodeFrameInto: %v", err)
			}
		}
	})
}

// BenchmarkParallelZeroAllocOpusToPCMU tests parallel zero-alloc performance.
func BenchmarkParallelZeroAllocOpusToPCMU(b *testing.B) {
	// Create an Opus frame
	encoder, err := codec.NewZeroAllocPCMUToOpusTranscoder()
	if err != nil {
		b.Fatalf("NewZeroAllocPCMUToOpusTranscoder: %v", err)
	}

	pcmuFrame := make([]byte, 160)
	for i := range pcmuFrame {
		pcmuFrame[i] = byte(i % 256)
	}

	opusBuf := make([]byte, 4000)
	n, err := encoder.TranscodeFrameInto(pcmuFrame, opusBuf)
	if err != nil {
		b.Fatalf("Create opus frame: %v", err)
	}
	opusFrame := opusBuf[:n]

	b.ResetTimer()
	b.ReportAllocs()

	b.RunParallel(func(pb *testing.PB) {
		transcoder, err := codec.NewZeroAllocOpusToPCMUTranscoder()
		if err != nil {
			b.Fatalf("NewZeroAllocOpusToPCMUTranscoder: %v", err)
		}

		outputBuf := make([]byte, 160)

		for pb.Next() {
			_, err := transcoder.TranscodeFrameInto(opusFrame, outputBuf)
			if err != nil {
				b.Fatalf("TranscodeFrameInto: %v", err)
			}
		}
	})
}
