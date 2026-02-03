# Plan: Multi-Tenant Session Refactor

This plan outlines the steps to transition `sip-to-webrtc-web` from a single shared session architecture to a multi-tenant model capable of handling concurrent independent calls.

The refactor respects the current codebase patterns:

- **`types.go`** for struct definitions.
- **`call_manager.go`** for lifecycle management.
- **`*_handlers.go`** for business logic.

## Phase 1: State Encapsulation (Safe Refactor)

**Goal:** Define the Multi-Tenant Data Structure without changing runtime behavior yet.

1.  **Modify `cmd/sip-to-webrtc-web/types.go`**:
    - Extend `callState` (or create a new `CallSession` struct embedding it) to include the fields currently living as globals in `main.go/globals.go`.
    - **Fields to add:**
      - `RTPListener *bridge.RTPListener` (Replaces global `rtpListener`)
      - `RemoteRTPAddr *net.UDPAddr` (Replaces global `remoteRTPAddr`)
      - `TrackWriter domain.RTPWriter` (Replaces global `trackWriter`)
      - `WebRTCSession *medialayerwebrtc.Session` (Already exists, but needs to be the primary reference)
      - `OutboundUDP *net.UDPConn` (For the browser -> softphone path)

2.  **Verify**: Code compiles. The struct is ready to be populated.

## Phase 2: The Session Factory (Logic Extraction)

**Goal:** Extract initialization logic from `main.go` into a reproducible pattern.

1.  **Create `cmd/sip-to-webrtc-web/session_factory.go`**:
    - Implement `NewCallSession(config) (*CallSession, error)`.
    - **Logic to move:**
      - `medialayerwebrtc.NewSession` creation.
      - `bridge.NewRTPListener("0.0.0.0:0")`.
      - `ws.AddAudioTrack` (Opus track creation).
      - `net.ListenUDP` (The outbound sender socket).
      - Wiring `ws.OnTrack` to forward packets to the session's specific `RemoteRTPAddr` or `OutboundUDP`.

2.  **Verify**: The factory encapsulates the complex wiring seen in `main.go`.

## Phase 3: Call Manager Lifecycle Update

**Goal:** Ensure `CallManager` can clean up these heavy sessions.

1.  **Update `cmd/sip-to-webrtc-web/call_manager.go`**:
    - Update `TerminateCall` (or the cleanup function storage) to invoke `.Close()` on the `RTPListener`, `WebRTCSession`, and `OutboundUDP` stored in the `CallSession`.
    - Currently, this code is commented out or partial. It must be robust.

## Phase 4: SIP Logic Injection (The Switch)

**Goal:** Make Inbound Calls use the Factory.

1.  **Update `HandleInvite` in `sip_server_handlers.go`**:
    - **Current:** Checks `inboundPending`, uses global `remoteRTPAddr`.
    - **New:**
      - Upon INVITE, call `NewCallSession()`.
      - Store this session in `CallManager` mapped to the `CallID` (or a temporary `pendingID`).
      - Pass the `sessionID` to the Frontend via `IncomingCallMessage`.
      - Use `session.RTPListener.Port()` when generating the SDP Answer (replacing the fixated port logic).

2.  **Critical Pattern Change**: The `SIPCallbacks` struct currently holds a reference to a single `rtpListener`. This field should be removed or ignored in favor of the per-session listener.

## Phase 5: API & Frontend Awareness

**Goal:** Browser connects to the _correct_ session.

1.  **Update `api_handlers.go`**:
    - Update `/api/offer` to read `callId` or `sessionId` from the JSON body.
    - Look up the `CallSession` from `CallManager`.
    - Call `session.WebRTCSession.SetRemoteDescription` etc. on that specific instance.

2.  **Update `templates/index.html`**:
    - Store the `id` received in the `incoming-call` WebSocket event.
    - Include this `id` when POSTing to `/api/offer`.

## Phase 6: Cleanup (Deprecation)

**Goal:** Remove the scaffold.

1.  **Update `main.go`**:
    - Remove the "default" session creation code (lines 50-150 approx).
    - Remove global variables `ws`, `remoteRTPAddr`, `trackWriter`, `rtpListener`.
    - Ensure `main` only starts the HTTP server, SIP server, and WaitGroups.

---

**Verification Plan**:

- **Step 1**: After Phase 2, we can temporarily call `NewCallSession` in `main.go` and assign it to a global variable to prove the factory works (Refactor without behavior change).
- **Step 2**: After Phase 5, run two browser tabs. Call Tab A. Then Call Tab B. Verify distinct audio paths (different ports in server logs).
