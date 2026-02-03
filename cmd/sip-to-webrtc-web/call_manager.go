package main

import (
	"maps"
	"sync"
)

// CallManager handles active call tracking and state
type CallManager struct {
	callsMu     sync.RWMutex
	activeCalls map[string]func() // CallID -> cleanup function

	stateMu      sync.RWMutex
	callStateMap map[string]*callState // CallID -> call state
}

var callManager = &CallManager{
	activeCalls:  make(map[string]func()),
	callStateMap: make(map[string]*callState),
}

// AddCleanupRef adds a cleanup function for a call ID (thread-safe)
func (cm *CallManager) AddCleanupRef(id string, cleanup func()) {
	cm.callsMu.Lock()
	defer cm.callsMu.Unlock()
	cm.activeCalls[id] = cleanup
}

// RunCleanup executes the cleanup function for a call ID and removes it (thread-safe)
func (cm *CallManager) RunCleanup(id string) {
	cm.callsMu.Lock()
	cleanup, ok := cm.activeCalls[id]
	if ok {
		delete(cm.activeCalls, id)
	}
	cm.callsMu.Unlock()

	if ok && cleanup != nil {
		cleanup()
	}
}

// AddState adds a call state object (thread-safe)
func (cm *CallManager) AddState(id string, state *callState) {
	cm.stateMu.Lock()
	defer cm.stateMu.Unlock()
	cm.callStateMap[id] = state
}

// GetState retrieves a call state object (thread-safe)
func (cm *CallManager) GetState(id string) (*callState, bool) {
	cm.stateMu.RLock()
	defer cm.stateMu.RUnlock()
	state, ok := cm.callStateMap[id]
	return state, ok
}

// RemoveState removes a call state object (thread-safe)
func (cm *CallManager) RemoveState(id string) {
	cm.stateMu.Lock()
	defer cm.stateMu.Unlock()
	delete(cm.callStateMap, id)
}

// TerminateCall cleans up both active call ref and state (thread-safe)
func (cm *CallManager) TerminateCall(id string) {
	// 1. Run cleanup if exists (activeCalls)
	cm.RunCleanup(id)

	// 2. Close WebRTC session if exists in state (callStateMap)
	cm.stateMu.Lock()
	state, exists := cm.callStateMap[id]
	if exists {
		delete(cm.callStateMap, id)
	}
	cm.stateMu.Unlock()

	if exists && state != nil {
		// Close isolated session resources
		if state.WebRTCSession != nil {
			state.WebRTCSession.Close()
		}
		if state.RTPListener != nil {
			state.RTPListener.Close()
		}
		if state.OutboundUDP != nil {
			state.OutboundUDP.Close()
		}

		if state.SIPClient != nil && state.SIPClientCancel != nil {
			state.SIPClientCancel()
		}
	}
}

// Count returns the number of active calls (thread-safe)
func (cm *CallManager) Count() int {
	cm.callsMu.RLock()
	defer cm.callsMu.RUnlock()
	return len(cm.activeCalls)
}

// GetFirstState returns the first available call state (thread-safe)
func (cm *CallManager) GetFirstState() (*callState, string, bool) {
	cm.stateMu.RLock()
	defer cm.stateMu.RUnlock()
	for id, state := range cm.callStateMap {
		return state, id, true
	}
	return nil, "", false
}

// GetAllStates returns a copy of all current call states
func (cm *CallManager) GetAllStates() map[string]*callState {
	cm.stateMu.RLock()
	defer cm.stateMu.RUnlock()

	// Return a shallow copy of the map to avoid concurrency issues during iteration
	result := make(map[string]*callState, len(cm.callStateMap))
	maps.Copy(result, cm.callStateMap)
	return result
}
