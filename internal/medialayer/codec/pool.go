// Package codec provides optimized audio transcoding with buffer pooling.
package codec

import (
	"sync"
)

// BufferPool manages reusable audio buffers to reduce GC pressure.
type BufferPool struct {
	pcm8k   sync.Pool // PCM buffers for 8kHz (160 samples)
	pcm48k  sync.Pool // PCM buffers for 48kHz (960 samples)
	pcmu    sync.Pool // PCMU buffers (160 bytes)
	opus    sync.Pool // Opus buffers (variable size, use max)
	rtpData sync.Pool // RTP packet data buffers
}

// NewBufferPool creates a new buffer pool.
func NewBufferPool() *BufferPool {
	return &BufferPool{
		pcm8k: sync.Pool{
			New: func() interface{} {
				buf := make([]int16, 160) // 20ms @ 8kHz
				return &buf
			},
		},
		pcm48k: sync.Pool{
			New: func() interface{} {
				buf := make([]int16, 960) // 20ms @ 48kHz
				return &buf
			},
		},
		pcmu: sync.Pool{
			New: func() interface{} {
				buf := make([]byte, 160)
				return &buf
			},
		},
		opus: sync.Pool{
			New: func() interface{} {
				buf := make([]byte, 4096) // Max Opus frame size
				return &buf
			},
		},
		rtpData: sync.Pool{
			New: func() interface{} {
				buf := make([]byte, 1500) // MTU size
				return &buf
			},
		},
	}
}

// GetPCM8k gets a 160-sample PCM buffer (8kHz, 20ms).
func (bp *BufferPool) GetPCM8k() *[]int16 {
	return bp.pcm8k.Get().(*[]int16)
}

// PutPCM8k returns a PCM buffer to the pool.
func (bp *BufferPool) PutPCM8k(buf *[]int16) {
	if buf != nil && len(*buf) == 160 {
		bp.pcm8k.Put(buf)
	}
}

// GetPCM48k gets a 960-sample PCM buffer (48kHz, 20ms).
func (bp *BufferPool) GetPCM48k() *[]int16 {
	return bp.pcm48k.Get().(*[]int16)
}

// PutPCM48k returns a PCM buffer to the pool.
func (bp *BufferPool) PutPCM48k(buf *[]int16) {
	if buf != nil && len(*buf) == 960 {
		bp.pcm48k.Put(buf)
	}
}

// GetPCMU gets a 160-byte PCMU buffer.
func (bp *BufferPool) GetPCMU() *[]byte {
	return bp.pcmu.Get().(*[]byte)
}

// PutPCMU returns a PCMU buffer to the pool.
func (bp *BufferPool) PutPCMU(buf *[]byte) {
	if buf != nil && len(*buf) == 160 {
		bp.pcmu.Put(buf)
	}
}

// GetOpus gets an Opus buffer (max 4KB).
func (bp *BufferPool) GetOpus() *[]byte {
	return bp.opus.Get().(*[]byte)
}

// PutOpus returns an Opus buffer to the pool.
func (bp *BufferPool) PutOpus(buf *[]byte) {
	if buf != nil && cap(*buf) >= 4096 {
		// Reset to full capacity for reuse
		*buf = (*buf)[:4096]
		bp.opus.Put(buf)
	}
}

// GetRTPData gets a buffer for RTP packet data.
func (bp *BufferPool) GetRTPData() *[]byte {
	return bp.rtpData.Get().(*[]byte)
}

// PutRTPData returns an RTP data buffer to the pool.
func (bp *BufferPool) PutRTPData(buf *[]byte) {
	if buf != nil && cap(*buf) >= 1500 {
		*buf = (*buf)[:1500]
		bp.rtpData.Put(buf)
	}
}

// Global default buffer pool for convenience
var defaultPool = NewBufferPool()

// GetPCM8k gets a PCM 8kHz buffer from the default pool.
func GetPCM8k() *[]int16 {
	return defaultPool.GetPCM8k()
}

// PutPCM8k returns a PCM 8kHz buffer to the default pool.
func PutPCM8k(buf *[]int16) {
	defaultPool.PutPCM8k(buf)
}

// GetPCM48k gets a PCM 48kHz buffer from the default pool.
func GetPCM48k() *[]int16 {
	return defaultPool.GetPCM48k()
}

// PutPCM48k returns a PCM 48kHz buffer to the default pool.
func PutPCM48k(buf *[]int16) {
	defaultPool.PutPCM48k(buf)
}

// GetPCMU gets a PCMU buffer from the default pool.
func GetPCMU() *[]byte {
	return defaultPool.GetPCMU()
}

// PutPCMU returns a PCMU buffer to the default pool.
func PutPCMU(buf *[]byte) {
	defaultPool.PutPCMU(buf)
}

// GetOpus gets an Opus buffer from the default pool.
func GetOpus() *[]byte {
	return defaultPool.GetOpus()
}

// PutOpus returns an Opus buffer to the default pool.
func PutOpus(buf *[]byte) {
	defaultPool.PutOpus(buf)
}

// GetRTPData gets an RTP data buffer from the default pool.
func GetRTPData() *[]byte {
	return defaultPool.GetRTPData()
}

// PutRTPData returns an RTP data buffer to the default pool.
func PutRTPData(buf *[]byte) {
	defaultPool.PutRTPData(buf)
}
