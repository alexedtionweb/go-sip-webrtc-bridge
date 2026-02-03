package wsclient

import (
	"fmt"
	"regexp"
	"strings"
)

type sipMessage struct {
	method  string
	address string
	headers map[string]string
	body    string
}

func (m *sipMessage) addCseq(cseq *int) *sipMessage {
	m.headers["CSeq"] = fmt.Sprintf("%d %s", *cseq, m.method)
	*cseq++
	return m
}

func (m *sipMessage) addCallID(callID string) *sipMessage {
	m.headers["Call-ID"] = callID
	return m
}

func (m *sipMessage) addUserAgent() *sipMessage {
	m.headers["User-Agent"] = "sip-stack WebRTC SIP Client"
	return m
}

func (m *sipMessage) newViaBranch() {
	if v, ok := m.headers["Via"]; ok {
		m.headers["Via"] = regexp.MustCompile(";branch=z9hG4bK.+?$").ReplaceAllString(v, ";branch="+viaBranch())
	}
}

func (m *sipMessage) serialize() string {
	lines := []string{fmt.Sprintf("%s sip:%s SIP/2.0", m.method, m.address)}
	for k, v := range m.headers {
		lines = append(lines, fmt.Sprintf("%s: %s", k, v))
	}
	lines = append(lines, fmt.Sprintf("Content-Length: %d", len(m.body)))
	lines = append(lines, "Max-Forwards: 70")
	lines = append(lines, "", m.body)
	return strings.Join(lines, "\r\n")
}

func parseSIPMessage(raw string) sipMessage {
	parts := strings.SplitN(raw, "\r\n\r\n", 2)
	body := ""
	if len(parts) > 1 {
		body = parts[1]
	}
	lines := strings.Split(parts[0], "\r\n")
	m := sipMessage{headers: make(map[string]string)}
	if len(lines) > 0 {
		m.method = lines[0]
	}
	for _, line := range lines[1:] {
		idx := strings.Index(line, ": ")
		if idx > 0 {
			m.headers[strings.TrimSpace(line[:idx])] = strings.TrimSpace(line[idx+2:])
		}
	}
	m.body = body
	return m
}
