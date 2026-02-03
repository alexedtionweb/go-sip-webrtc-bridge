# sip-to-webrtc-web

SIP-to-WebRTC bridge with an HTTPS (or HTTP) test page. One shared WebRTC session: the browser sends an offer via `/api/offer`, receives the answer, and SIP INVITEs get an RTP-based answer with RTP bridged into that session.

## Run

```bash
# HTTP (e.g. http://localhost:8443)
go run ./

# Windows localhost (bridge, browser, softphone on same machine): use -localhost so SDP and ICE use 127.0.0.1
go run ./ -localhost
# Open the Web UI at http://127.0.0.1:8443 (use 127.0.0.1, not "localhost", so ICE uses IPv4 and connects).

# HTTPS (recommended for non-localhost)
go run ./ -cert cert.pem -key key.pem -http-addr :8443
```

Generate a self-signed cert for testing:

```bash
openssl req -x509 -newkey rsa:4096 -keyout key.pem -out cert.pem -days 365 -nodes -subj "/CN=localhost"
```

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `-unicast-address` | auto | IP for SDP and Contact (used in SIP 200 OK) |
| `-localhost` | false | Use 127.0.0.1 for SDP (softphone on same machine) |
| `-sip-listen` | `0.0.0.0:5060` | SIP server listen address |
| `-http-addr` | `:8443` | HTTP(S) listen address |
| `-cert` | (none) | TLS cert file (enables HTTPS with `-key`) |
| `-key` | (none) | TLS key file |
| `-stun` | `stun:stun.l.google.com:19302` | STUN server URL |
| `-sip-ws-host` | (none) | SIP WebSocket host for **outbound** calls (e.g. your SIP gateway) |
| `-sip-ws-port` | `5066` | SIP WebSocket port |
| `-sip-ws-username` | `1000` | SIP extension to register as |
| `-sip-ws-password` | (none) | SIP password (required with `-sip-ws-host`) |
| `-sip-ws-transport` | `ws` | `ws` or `wss` |
| `-sip-ws-insecure` | false | Skip TLS verify for `wss` |

When `-sip-ws-host` and `-sip-ws-password` are set, the Web UI shows a **Place a call (SIP)** section: enter a destination (extension or number) and click **Call**. The server places a SIP call and bridges media to your browser so you hear the remote party and they hear you. Click **Hang up** to end the call. Requires a SIP-over-WebSocket gateway (e.g. FreeSWITCH with mod_verto, or similar).

## Test flow

1. Start the server (see above). **For a softphone on the same machine**, use `-localhost`.
2. Open the Web UI in a browser (`http://localhost:8443` or `https://...`).
3. Wait for “Offer ready”, then click **Connect to bridge**.
4. In your softphone (MicroSIP, Linphone, etc.), dial **`127.0.0.1`** (or `127.0.0.1:5060` if your client needs the port).
5. You should hear the softphone in the browser, and the softphone should hear you (your mic is sent to the softphone). If the softphone does not hear you, it may not support the browser’s codec (e.g. Opus); try a client that supports Opus, or use G.711 in the browser if available.

**Debug:** In the bridge terminal you should see `[bridge] SIP INVITE from ...` when the softphone calls, and `[bridge] RTP from softphone packet #1` when RTP is received. If you see INVITE but no RTP, check firewall or that you used `-localhost` and dial `127.0.0.1`. If the softphone never hears you, **rebuild** the bridge so the SDP answer uses `a=sendrecv` (older builds used `recvonly` and the softphone won’t play incoming RTP). See `docs/MICROSIP_LOGS.md` for reading MicroSIP/PJSIP logs.

The page uses HTMX and Go’s `html/template`; the WebRTC flow (offer → POST `/api/offer` → set remote description) is in inline JavaScript, matching the [sip-to-webrtc jsfiddle](https://github.com/pion/example-webrtc-applications/tree/main/sip-to-webrtc/jsfiddle) behavior.

---

## Deploy to a server

### Build

From the repo root:

```bash
go build -o sip-to-webrtc-web ./cmd/sip-to-webrtc-web
```

Copy the binary and `cmd/sip-to-webrtc-web/templates/` (or rely on embedded `//go:embed`) to the server.

### Run with TLS (recommended)

Use real certs (e.g. Let's Encrypt). Example with public IP `YOUR_SERVER_IP`:

```bash
./sip-to-webrtc-web -unicast-address YOUR_SERVER_IP -cert /path/to/fullchain.pem -key /path/to/privkey.pem -http-addr :8443 -sip-listen 0.0.0.0:5060
```

### systemd (Linux)

Create `/etc/systemd/system/sip-to-webrtc-web.service`:

```ini
[Unit]
Description=SIP-to-WebRTC bridge
After=network.target

[Service]
Type=simple
User=sipwebrtc
WorkingDirectory=/opt/sip-to-webrtc-web
ExecStart=/opt/sip-to-webrtc-web/sip-to-webrtc-web -unicast-address YOUR_SERVER_IP -cert /opt/sip-to-webrtc-web/cert.pem -key /opt/sip-to-webrtc-web/key.pem -http-addr :8443
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

Then: `systemctl daemon-reload && systemctl enable --now sip-to-webrtc-web`.

### Reverse proxy (nginx / Caddy)

Run the app on a local port (e.g. `:8443`) and put nginx or Caddy in front for TLS and optional rate limiting:

- **nginx**: proxy `https://your-domain/` to `http://127.0.0.1:8443`, terminate TLS at nginx.
- **Caddy**: `your-domain { reverse_proxy localhost:8443 }` (auto TLS).

Open firewall only for 443 (and 80 for ACME). Do **not** expose 5060/8443 to the internet unless you intend to accept SIP/HTTP from anywhere; prefer restricting SIP (5060/UDP) to trusted networks or VPN.

---

## Security considerations

| Concern | Mitigation |
|--------|------------|
| **No authentication** | `/` and `/api/offer` are unauthenticated. Anyone who can reach the HTTP(S) endpoint can load the page and create a WebRTC session. For production: add auth (e.g. login, API key, or put the app behind an IdP/proxy that enforces auth). |
| **SIP exposed** | `-sip-listen 0.0.0.0:5060` accepts INVITEs from any host. Restrict with firewall to trusted IPs/VPN, or bind to a private IP only. |
| **TLS** | Always use `-cert` and `-key` (or reverse proxy TLS) when serving over the internet. Avoid HTTP-only for the Web UI in production. |
| **Rate limiting** | There is no built-in rate limit on `/api/offer` or SIP. Use a reverse proxy (e.g. nginx limit_req, Caddy rate_limit) or implement limits in-app to reduce abuse. |
| **Request size** | No explicit limit on POST body for `/api/offer`. Consider capping request size (e.g. 64KB) to avoid DoS. |
| **STUN** | Default STUN is `stun.l.google.com`. For privacy-sensitive deployments, use your own STUN (and TURN if needed). |
| **Single shared session** | One WebRTC session is shared; concurrent callers can conflict. For multi-tenant production, you'd need per-call or per-user sessions and access control. |

In short: use TLS, restrict SIP by network, add auth and rate limiting for production, and limit request size where applicable.
