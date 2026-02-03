package main

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"alexander/sip-stack/internal/medialayer/sip/wsclient"
)

func resolveInboundDecision(action string) {
	inboundMu.Lock()
	p := inboundPending
	inboundMu.Unlock()
	if p == nil {
		return
	}
	select {
	case p.decision <- action:
	default:
	}
}

func buildWSConfig(host, port, user, password, transport string, insecure bool) (wsclient.WSConfig, error) {
	logBridge("sip", "buildWSConfig: transport=%q (raw from request)", transport)
	host = strings.TrimSpace(host)
	user = strings.TrimSpace(user)
	if host == "" {
		return wsclient.WSConfig{}, fmt.Errorf("host required")
	}
	if user == "" {
		return wsclient.WSConfig{}, fmt.Errorf("user/extension required")
	}
	if password == "" {
		return wsclient.WSConfig{}, fmt.Errorf("password required")
	}
	if port == "" {
		port = "5060"
	}
	port = strings.TrimSpace(port)
	if after, ok := strings.CutPrefix(port, ":"); ok {
		port = after
	}
	if port == "" {
		port = "5060"
	}
	if _, err := strconv.Atoi(port); err != nil {
		return wsclient.WSConfig{}, fmt.Errorf("invalid port: %w", err)
	}
	transport = strings.ToLower(strings.TrimSpace(transport))
	if transport == "" {
		transport = "sip"
	}
	if transport != "sip" && transport != "ws" && transport != "wss" {
		return wsclient.WSConfig{}, fmt.Errorf("transport must be sip, ws, or wss")
	}
	logBridge("sip", "buildWSConfig: returning transport=%q", transport)
	return wsclient.WSConfig{
		Username:           user,
		Password:           password,
		Domain:             host,
		Transport:          transport,
		OutboundProxy:      net.JoinHostPort(host, port),
		InsecureSkipVerify: insecure,
	}, nil
}

// parsePortFromListen parses port from "host:port" or ":port"; returns defaultPort if parsing fails.
func parsePortFromListen(listen string, defaultPort int) int {
	_, portStr, err := net.SplitHostPort(listen)
	if err != nil {
		return defaultPort
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p <= 0 {
		return defaultPort
	}
	return p
}
