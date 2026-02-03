package codec

import (
	"fmt"

	"github.com/hraban/opus"
)

// ulawTable is a pre-computed µ-law decompression table to avoid allocations.
// Each µ-law byte maps to a 16-bit PCM sample.
var ulawTable = [256]int16{
	-32124, -31100, -30076, -29052, -28028, -27004, -25980, -24956,
	-23932, -22908, -21884, -20860, -19836, -18812, -17788, -16764,
	-15996, -15484, -14972, -14460, -13948, -13436, -12924, -12412,
	-11900, -11388, -10876, -10364, -9852, -9340, -8828, -8316,
	-7932, -7676, -7420, -7164, -6908, -6652, -6396, -6140,
	-5884, -5628, -5372, -5116, -4860, -4604, -4348, -4092,
	-3900, -3772, -3644, -3516, -3388, -3260, -3132, -3004,
	-2876, -2748, -2620, -2492, -2364, -2236, -2108, -1980,
	-1884, -1820, -1756, -1692, -1628, -1564, -1500, -1436,
	-1372, -1308, -1244, -1180, -1116, -1052, -988, -924,
	-876, -844, -812, -780, -748, -716, -684, -652,
	-620, -588, -556, -524, -492, -460, -428, -396,
	-372, -356, -340, -324, -308, -292, -276, -260,
	-244, -228, -212, -196, -180, -164, -148, -132,
	-120, -112, -104, -96, -88, -80, -72, -64,
	-56, -48, -40, -32, -24, -16, -8, 0,
	32124, 31100, 30076, 29052, 28028, 27004, 25980, 24956,
	23932, 22908, 21884, 20860, 19836, 18812, 17788, 16764,
	15996, 15484, 14972, 14460, 13948, 13436, 12924, 12412,
	11900, 11388, 10876, 10364, 9852, 9340, 8828, 8316,
	7932, 7676, 7420, 7164, 6908, 6652, 6396, 6140,
	5884, 5628, 5372, 5116, 4860, 4604, 4348, 4092,
	3900, 3772, 3644, 3516, 3388, 3260, 3132, 3004,
	2876, 2748, 2620, 2492, 2364, 2236, 2108, 1980,
	1884, 1820, 1756, 1692, 1628, 1564, 1500, 1436,
	1372, 1308, 1244, 1180, 1116, 1052, 988, 924,
	876, 844, 812, 780, 748, 716, 684, 652,
	620, 588, 556, 524, 492, 460, 428, 396,
	372, 356, 340, 324, 308, 292, 276, 260,
	244, 228, 212, 196, 180, 164, 148, 132,
	120, 112, 104, 96, 88, 80, 72, 64,
	56, 48, 40, 32, 24, 16, 8, 0,
}

// alawTable is pre-computed A-law decompression table (if needed).
var alawTable = [256]int16{
	-5504, -5248, -6016, -5760, -4480, -4224, -4992, -4736,
	-7552, -7296, -8064, -7808, -6528, -6272, -7040, -6784,
	-2752, -2624, -3008, -2880, -2240, -2112, -2496, -2368,
	-3776, -3648, -4032, -3904, -3264, -3136, -3520, -3392,
	-22016, -20992, -24064, -23040, -17920, -16896, -19968, -18944,
	-30208, -29184, -32256, -31232, -26112, -25088, -28160, -27136,
	-11008, -10496, -12032, -11520, -8960, -8448, -9984, -9472,
	-15104, -14592, -16128, -15616, -13056, -12544, -14080, -13568,
	-344, -328, -376, -360, -280, -264, -312, -296,
	-472, -456, -504, -488, -408, -392, -440, -424,
	-88, -72, -120, -104, -24, -8, -56, -40,
	-216, -200, -248, -232, -152, -136, -184, -168,
	-1376, -1312, -1504, -1440, -1120, -1056, -1248, -1184,
	-1888, -1824, -2016, -1952, -1632, -1568, -1760, -1696,
	-688, -656, -752, -720, -560, -528, -624, -592,
	-944, -912, -1008, -976, -816, -784, -880, -848,
	5504, 5248, 6016, 5760, 4480, 4224, 4992, 4736,
	7552, 7296, 8064, 7808, 6528, 6272, 7040, 6784,
	2752, 2624, 3008, 2880, 2240, 2112, 2496, 2368,
	3776, 3648, 4032, 3904, 3264, 3136, 3520, 3392,
	22016, 20992, 24064, 23040, 17920, 16896, 19968, 18944,
	30208, 29184, 32256, 31232, 26112, 25088, 28160, 27136,
	11008, 10496, 12032, 11520, 8960, 8448, 9984, 9472,
	15104, 14592, 16128, 15616, 13056, 12544, 14080, 13568,
	344, 328, 376, 360, 280, 264, 312, 296,
	472, 456, 504, 488, 408, 392, 440, 424,
	88, 72, 120, 104, 24, 8, 56, 40,
	216, 200, 248, 232, 152, 136, 184, 168,
	1376, 1312, 1504, 1440, 1120, 1056, 1248, 1184,
	1888, 1824, 2016, 1952, 1632, 1568, 1760, 1696,
	688, 656, 752, 720, 560, 528, 624, 592,
	944, 912, 1008, 976, 816, 784, 880, 848,
}

// ulawEncodeTable maps PCM samples to µ-law bytes.
// For samples not in table, use linear search or approximation.
func encodeUlaw(sample int16) byte {
	// Handle sign
	sign := byte(0x80)
	if sample < 0 {
		sample = -sample
		sign = 0
	}
	if sample > 32635 {
		sample = 32635
	}

	// Find exponent and mantissa
	sample += 0x84
	exponent := 7
	for mask := int16(0x4000); (sample&mask) == 0 && exponent > 0; exponent-- {
		mask >>= 1
	}

	mantissa := byte((sample >> (exponent + 3)) & 0x0F)
	ulawByte := ^(sign | (byte(exponent) << 4) | mantissa)
	return ulawByte
}

// ZeroAllocPCMUToOpusTranscoder transcodes PCMU to Opus with ZERO allocations.
// Caller must provide output buffer.
type ZeroAllocPCMUToOpusTranscoder struct {
	encoder *opus.Encoder
	pool    *BufferPool
}

// NewZeroAllocPCMUToOpusTranscoder creates a zero-allocation transcoder.
func NewZeroAllocPCMUToOpusTranscoder() (*ZeroAllocPCMUToOpusTranscoder, error) {
	encoder, err := opus.NewEncoder(48000, 1, opus.AppVoIP)
	if err != nil {
		return nil, fmt.Errorf("opus.NewEncoder: %w", err)
	}

	// Optimize for low latency
	encoder.SetComplexity(5)
	encoder.SetBitrate(32000)
	encoder.SetMaxBandwidth(opus.Wideband)
	encoder.SetPacketLossPerc(10)
	encoder.SetInBandFEC(true)
	encoder.SetDTX(true)

	return &ZeroAllocPCMUToOpusTranscoder{
		encoder: encoder,
		pool:    NewBufferPool(),
	}, nil
}

// TranscodeFrameInto transcodes PCMU to Opus writing into provided buffer.
// Returns number of bytes written to output.
// output must have capacity >= 4000 bytes.
func (t *ZeroAllocPCMUToOpusTranscoder) TranscodeFrameInto(pcmuPayload []byte, output []byte) (int, error) {
	if len(pcmuPayload) != 160 {
		return 0, fmt.Errorf("expected 160 bytes PCMU, got %d", len(pcmuPayload))
	}
	if cap(output) < 4000 {
		return 0, fmt.Errorf("output buffer too small: need 4000, got %d", cap(output))
	}

	// Get buffers from pool
	pcm8k := t.pool.GetPCM8k()
	pcm48k := t.pool.GetPCM48k()
	defer func() {
		t.pool.PutPCM8k(pcm8k)
		t.pool.PutPCM48k(pcm48k)
	}()

	// Step 1: PCMU → PCM (8kHz) using lookup table
	for i, ulaw := range pcmuPayload {
		(*pcm8k)[i] = ulawTable[ulaw]
	}

	// Step 2: Resample 8kHz → 48kHz (fixed 6x)
	for i := 0; i < 960; i++ {
		(*pcm48k)[i] = (*pcm8k)[i/6]
	}

	// Step 3: Opus encode directly into output buffer
	n, err := t.encoder.Encode(*pcm48k, output[:cap(output)])
	if err != nil {
		return 0, fmt.Errorf("opus encode: %w", err)
	}

	return n, nil
}

// ZeroAllocOpusToPCMUTranscoder transcodes Opus to PCMU with ZERO allocations.
type ZeroAllocOpusToPCMUTranscoder struct {
	decoder *opus.Decoder
	pool    *BufferPool
}

// NewZeroAllocOpusToPCMUTranscoder creates a zero-allocation transcoder.
func NewZeroAllocOpusToPCMUTranscoder() (*ZeroAllocOpusToPCMUTranscoder, error) {
	decoder, err := opus.NewDecoder(48000, 1)
	if err != nil {
		return nil, fmt.Errorf("opus.NewDecoder: %w", err)
	}

	return &ZeroAllocOpusToPCMUTranscoder{
		decoder: decoder,
		pool:    NewBufferPool(),
	}, nil
}

// TranscodeFrameInto transcodes Opus to PCMU writing into provided buffer.
// Returns number of bytes written (always 160 for PCMU).
// output must have capacity >= 160 bytes.
func (t *ZeroAllocOpusToPCMUTranscoder) TranscodeFrameInto(opusPayload []byte, output []byte) (int, error) {
	if cap(output) < 160 {
		return 0, fmt.Errorf("output buffer too small: need 160, got %d", cap(output))
	}

	// Get buffers from pool
	pcm48k := t.pool.GetPCM48k()
	pcm8k := t.pool.GetPCM8k()
	defer func() {
		t.pool.PutPCM48k(pcm48k)
		t.pool.PutPCM8k(pcm8k)
	}()

	// Step 1: Opus decode
	n, err := t.decoder.Decode(opusPayload, *pcm48k)
	if err != nil {
		return 0, fmt.Errorf("opus decode: %w", err)
	}
	if n != 960 {
		return 0, fmt.Errorf("expected 960 samples, got %d", n)
	}

	// Step 2: Resample 48kHz → 8kHz (decimation by 6)
	for i := 0; i < 160; i++ {
		(*pcm8k)[i] = (*pcm48k)[i*6]
	}

	// Step 3: PCM → PCMU using custom encoder
	outputSlice := output[:160]
	for i := 0; i < 160; i++ {
		outputSlice[i] = encodeUlaw((*pcm8k)[i])
	}

	return 160, nil
}
