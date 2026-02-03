// Package sip provides SIP server and client adapters for the media layer.
package sip

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"

	"alexander/sip-stack/internal/medialayer/ports"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

// ContentTypeSDP is the Content-Type header for SDP.
var ContentTypeSDP = sip.ContentTypeHeader("application/sdp")

// ServerConfig configures the SIP server (e.g. Contact header in 200 OK).
type ServerConfig struct {
	// ContactHost sets the Contact header host in 200 OK (e.g. public IP).
	ContactHost string
	// ContactPort sets the Contact header port in 200 OK (e.g. SIP listen port).
	ContactPort int
}

// Server implements ports.SIPServer using sipgo (UDP/TCP).
type Server struct {
	ua    *sipgo.UserAgent
	srv   *sipgo.Server
	cfg   ServerConfig
	mu    sync.Mutex
	invFn func(context.Context, ports.InviteRequest) ([]byte, error)
	regFn func(context.Context, ports.RegisterRequest) error
	byeFn func(context.Context, ports.ByeRequest)
}

// NewServer creates a new SIP server. Call OnInvite then ListenAndServe.
func NewServer(cfg ServerConfig) (*Server, error) {
	ua, err := sipgo.NewUA()
	if err != nil {
		return nil, fmt.Errorf("sipgo new UA: %w", err)
	}
	srv, err := sipgo.NewServer(ua)
	if err != nil {
		return nil, fmt.Errorf("sipgo new server: %w", err)
	}
	ss := &Server{ua: ua, srv: srv, cfg: cfg}
	srv.OnInvite(ss.handleInvite)
	srv.OnBye(ss.handleBye)
	srv.OnAck(ss.handleAck)
	srv.OnRegister(ss.handleRegister)
	return ss, nil
}

// OnInvite sets the handler for INVITE. The handler returns the SDP answer body for 200 OK.
func (s *Server) OnInvite(handler func(ctx context.Context, req ports.InviteRequest) (answer []byte, err error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invFn = handler
}

// OnRegisterMethod sets the handler for REGISTER messages.
func (s *Server) OnRegisterMethod(handler func(ctx context.Context, req ports.RegisterRequest) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.regFn = handler
}

// OnBye sets the handler for BYE requests (call hangup).
func (s *Server) OnBye(handler func(ctx context.Context, req ports.ByeRequest)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byeFn = handler
}

func (s *Server) logRequest(method, from, to string) {
	log.Printf("[sip] received %s from=%s to=%s", method, from, to)
}

// SIPStatusError lets handlers control SIP response codes (e.g. 486 Busy).
type SIPStatusError struct {
	Code   int
	Reason string
}

func (e *SIPStatusError) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	return fmt.Sprintf("sip status %d", e.Code)
}

// NewStatusError creates a SIPStatusError for custom responses.
func NewStatusError(code int, reason string) error {
	return &SIPStatusError{Code: code, Reason: reason}
}

func (s *Server) handleInvite(req *sip.Request, tx sip.ServerTransaction) {
	s.logRequest("INVITE", req.From().String(), req.To().String())
	s.mu.Lock()
	invFn := s.invFn
	s.mu.Unlock()
	if invFn == nil {
		_ = tx.Respond(sip.NewResponseFromRequest(req, 500, "Server Internal Error", nil))
		return
	}
	ctx := context.Background()
	invReq := ports.InviteRequest{
		From:    req.From().String(),
		To:      req.To().String(),
		Body:    req.Body(),
		Contact: req.Contact().String(),
		CallID:  req.CallID().Value(),
		Ringing: func() {
			s.logRequest("sending 180 Ringing for", req.From().String(), req.To().String())
			_ = tx.Respond(sip.NewResponseFromRequest(req, 180, "Ringing", nil))
		},
	}
	answer, err := invFn(ctx, invReq)
	if err != nil {
		var se *SIPStatusError
		if errors.As(err, &se) && se.Code > 0 {
			reason := se.Reason
			if reason == "" {
				reason = "Call Failed"
			}
			_ = tx.Respond(sip.NewResponseFromRequest(req, se.Code, reason, nil))
			return
		}
		_ = tx.Respond(sip.NewResponseFromRequest(req, 500, "Server Internal Error", nil))
		return
	}
	res := sip.NewResponseFromRequest(req, 200, "OK", answer)
	res.AppendHeader(&ContentTypeSDP)
	if s.cfg.ContactHost != "" {
		port := s.cfg.ContactPort
		if port == 0 {
			port = 5060
		}
		res.AppendHeader(&sip.ContactHeader{Address: sip.Uri{Host: s.cfg.ContactHost, Port: port}})
	}
	if err := tx.Respond(res); err != nil {
		return
	}
	_ = err
}

func (s *Server) handleBye(req *sip.Request, tx sip.ServerTransaction) {
	s.logRequest("BYE", req.From().String(), req.To().String())

	s.mu.Lock()
	byeFn := s.byeFn
	s.mu.Unlock()

	if byeFn != nil {
		ctx := context.Background()
		contact := ""
		if req.Contact() != nil {
			contact = req.Contact().String()
		}
		callID := ""
		if cid := req.CallID(); cid != nil {
			callID = cid.Value()
		}
		byeReq := ports.ByeRequest{
			From:    req.From().String(),
			To:      req.To().String(),
			CallID:  callID,
			Contact: contact,
		}
		byeFn(ctx, byeReq)
	}

	_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
}

func (s *Server) handleAck(req *sip.Request, tx sip.ServerTransaction) {
	s.logRequest("ACK", req.From().String(), req.To().String())
	_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
}

// handleRegister responds to REGISTER with 200 OK (no-op). Softphones that send REGISTER before dialing get a success instead of 405.
func (s *Server) handleRegister(req *sip.Request, tx sip.ServerTransaction) {
	s.logRequest("REGISTER", req.From().String(), req.To().String())

	s.mu.Lock()
	regFn := s.regFn
	s.mu.Unlock()

	if regFn != nil {
		ctx := context.Background()
		contact := ""
		if req.Contact() != nil {
			contact = req.Contact().String()
		}
		expires := 3600 // default
		if exp := req.GetHeader("Expires"); exp != nil {
			// Try to parse expires as integer
			fmt.Sscanf(exp.Value(), "%d", &expires)
		}
		regReq := ports.RegisterRequest{
			From:    req.From().String(),
			To:      req.To().String(),
			Contact: contact,
			Expires: expires,
		}
		if err := regFn(ctx, regReq); err != nil {
			_ = tx.Respond(sip.NewResponseFromRequest(req, 500, "Internal Server Error", nil))
			return
		}
	}

	_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
}

// ListenAndServe starts the SIP server on the given network and address.
func (s *Server) ListenAndServe(ctx context.Context, network, address string) error {
	return s.srv.ListenAndServe(ctx, network, address)
}

// Ensure Server implements ports.SIPServer.
var _ ports.SIPServer = (*Server)(nil)
