// Package wsclient implements SIP over WebSocket client (internal auth helpers).
package wsclient

import (
	"crypto/md5" //nolint: gosec
	"fmt"

	"github.com/google/uuid"
)

type sipInfo struct {
	Username        string
	Password        string
	AuthorizationID string
	Domain          string
	OutboundProxy   string
	Transport       string
}

func digestResponse(username, password, realm, method, uri, nonce string) string {
	ha1 := md5.Sum([]byte(fmt.Sprintf("%s:%s:%s", username, realm, password)))
	ha2 := md5.Sum([]byte(fmt.Sprintf("%s:%s", method, uri)))
	cnonce := "0e6758e1adfccffbd0ad9ffdde3ef655"
	response := md5.Sum([]byte(fmt.Sprintf("%x:%s:00000001:%s:auth:%x", ha1, nonce, cnonce, ha2)))
	return fmt.Sprintf("%x", response)
}

func digestAuthorization(info sipInfo, method, nonce string) string {
	uri := "sip:" + info.Domain
	resp := digestResponse(info.Username, info.Password, info.Domain, method, uri, nonce)
	return fmt.Sprintf(
		`Digest username="%s",realm="%s",nonce="%s",uri="%s",response="%s",algorithm=MD5,cnonce="0e6758e1adfccffbd0ad9ffdde3ef655",qop=auth,nc=00000001`,
		info.Username, info.Domain, nonce, uri, resp,
	)
}

func digestProxyAuthorization(info sipInfo, method, targetUser, nonce string) string {
	uri := fmt.Sprintf("sip:%s@%s", targetUser, info.Domain)
	resp := digestResponse(info.AuthorizationID, info.Password, info.Domain, method, uri, nonce)
	return fmt.Sprintf(
		`Digest username="%s",realm="%s",nonce="%s",uri="%s",response="%s",algorithm=MD5,cnonce="0e6758e1adfccffbd0ad9ffdde3ef655",qop=auth,nc=00000001`,
		info.AuthorizationID, info.Domain, nonce, uri, resp,
	)
}

func viaBranch() string {
	return "z9hG4bK" + uuid.New().String()
}
