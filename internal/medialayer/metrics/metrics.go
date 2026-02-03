// Package metrics provides performance monitoring for the SIP-WebRTC bridge.
package metrics

import (
	"sync"
	"sync/atomic"
	"time"
)

// CallMetrics tracks performance data for a single call.
type CallMetrics struct {
	CallID        string
	StartTime     time.Time
	EndTime       time.Time
	PacketsSent   atomic.Uint64
	PacketsRecv   atomic.Uint64
	BytesSent     atomic.Uint64
	BytesRecv     atomic.Uint64
	TranscodeCnt  atomic.Uint64 // Number of frames transcoded
	TranscodeTime atomic.Int64  // Total transcoding time in nanoseconds
}

// Duration returns the call duration.
func (cm *CallMetrics) Duration() time.Duration {
	if cm.EndTime.IsZero() {
		return time.Since(cm.StartTime)
	}
	return cm.EndTime.Sub(cm.StartTime)
}

// AvgTranscodeLatency returns average transcoding latency per frame.
func (cm *CallMetrics) AvgTranscodeLatency() time.Duration {
	cnt := cm.TranscodeCnt.Load()
	if cnt == 0 {
		return 0
	}
	totalNs := cm.TranscodeTime.Load()
	return time.Duration(totalNs / int64(cnt))
}

// RecordTranscode records a transcoding operation with its latency.
func (cm *CallMetrics) RecordTranscode(duration time.Duration) {
	cm.TranscodeCnt.Add(1)
	cm.TranscodeTime.Add(int64(duration))
}

// MetricsCollector manages metrics for all active calls.
type MetricsCollector struct {
	mu         sync.RWMutex
	calls      map[string]*CallMetrics
	totalCalls atomic.Uint64
}

// NewMetricsCollector creates a new metrics collector.
func NewMetricsCollector() *MetricsCollector {
	return &MetricsCollector{
		calls: make(map[string]*CallMetrics),
	}
}

// StartCall creates metrics tracking for a new call.
func (mc *MetricsCollector) StartCall(callID string) *CallMetrics {
	cm := &CallMetrics{
		CallID:    callID,
		StartTime: time.Now(),
	}
	mc.mu.Lock()
	mc.calls[callID] = cm
	mc.mu.Unlock()
	mc.totalCalls.Add(1)
	return cm
}

// EndCall marks a call as ended and removes it from active tracking.
func (mc *MetricsCollector) EndCall(callID string) *CallMetrics {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	cm, ok := mc.calls[callID]
	if ok {
		cm.EndTime = time.Now()
		delete(mc.calls, callID)
	}
	return cm
}

// GetCall returns metrics for an active call.
func (mc *MetricsCollector) GetCall(callID string) *CallMetrics {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	return mc.calls[callID]
}

// ActiveCalls returns the number of currently active calls.
func (mc *MetricsCollector) ActiveCalls() int {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	return len(mc.calls)
}

// TotalCalls returns the total number of calls since startup.
func (mc *MetricsCollector) TotalCalls() uint64 {
	return mc.totalCalls.Load()
}

// GetAllActiveCalls returns a snapshot of all active call metrics.
func (mc *MetricsCollector) GetAllActiveCalls() []*CallMetrics {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	result := make([]*CallMetrics, 0, len(mc.calls))
	for _, cm := range mc.calls {
		result = append(result, cm)
	}
	return result
}

// Summary provides a text summary of current metrics.
type Summary struct {
	ActiveCalls       int
	TotalCalls        uint64
	TotalPacketsSent  uint64
	TotalPacketsRecv  uint64
	TotalBytesSent    uint64
	TotalBytesRecv    uint64
	AvgTranscodeLatMs float64
}

// GetSummary returns current performance summary.
func (mc *MetricsCollector) GetSummary() Summary {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	
	s := Summary{
		ActiveCalls: len(mc.calls),
		TotalCalls:  mc.totalCalls.Load(),
	}
	
	var totalTranscodeCnt uint64
	var totalTranscodeNs int64
	
	for _, cm := range mc.calls {
		s.TotalPacketsSent += cm.PacketsSent.Load()
		s.TotalPacketsRecv += cm.PacketsRecv.Load()
		s.TotalBytesSent += cm.BytesSent.Load()
		s.TotalBytesRecv += cm.BytesRecv.Load()
		totalTranscodeCnt += cm.TranscodeCnt.Load()
		totalTranscodeNs += cm.TranscodeTime.Load()
	}
	
	if totalTranscodeCnt > 0 {
		avgNs := totalTranscodeNs / int64(totalTranscodeCnt)
		s.AvgTranscodeLatMs = float64(avgNs) / 1_000_000.0
	}
	
	return s
}
