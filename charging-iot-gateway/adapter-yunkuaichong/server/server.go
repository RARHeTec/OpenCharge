// Package server implements a YunKuaiChong V1.6 TCP server. The pile connects
// to us as a client; one goroutine handles one long-lived connection.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/protocol"
)

type Server struct {
	addr    string
	handler Handler
	store   *memStore
	ln      net.Listener
	mu      sync.Mutex
	conns   map[net.Conn]struct{}
	// sessionsByDevice lets downlinks target one pile instead of broadcasting
	// a price to every connected device.
	sessionsByDevice map[string]*session
	// TariffModelFor supplies the current 0x58 model for a device id.
	// Nil means no model configured (legacy behaviour).
	TariffModelFor func(deviceID string) (protocol.TariffModel, bool)
	closed         bool
	// tradeSeq is the 2-byte rolling sequence of the v1.6 trade id. It only has
	// to disambiguate two sessions started in the same second on the same gun.
	tradeSeq atomic.Uint32
}

func New(addr string, handler Handler) *Server {
	if handler == nil {
		handler = NopHandler{}
	}
	return &Server{addr: addr, handler: handler, store: &memStore{},
		conns: make(map[net.Conn]struct{}), sessionsByDevice: make(map[string]*session)}
}

// Start binds the TCP port and begins accepting connections.
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("ykc: listen %s: %w", s.addr, err)
	}
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()
	slog.Info("ykc server listening", "addr", ln.Addr().String())

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				s.mu.Lock()
				closed := s.closed
				s.mu.Unlock()
				if closed || errors.Is(err, net.ErrClosed) {
					return
				}
				slog.Warn("accept failed", "err", err)
				continue
			}
			s.mu.Lock()
			s.conns[conn] = struct{}{}
			s.mu.Unlock()
			sess := &session{srv: s, conn: conn}
			go func() {
				defer func() {
					s.mu.Lock()
					delete(s.conns, conn)
					if sess.deviceID != "" && s.sessionsByDevice[sess.deviceID] == sess {
						delete(s.sessionsByDevice, sess.deviceID)
					}
					s.mu.Unlock()
				}()
				sess.serve()
			}()
		}
	}()
	return nil
}

// SetHandler installs the event handler after construction, allowing a
// downlink component to hold the server before the full handler is assembled.
func (s *Server) SetHandler(h Handler) {
	if h == nil {
		return
	}
	s.mu.Lock()
	s.handler = h
	s.mu.Unlock()
}

// Addr returns the actual bound address (useful when port 0 is requested).
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Stats returns the current in-memory aggregate.
func (s *Server) Stats() Stats { return s.store.snapshot() }

// Shutdown stops accepting, sends a reconnect-friendly close to active piles,
// then closes remaining sessions within the deadline. It never waits for a
// multi-hour charging order to finish.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	ln := s.ln
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	// Step 1: stop accepting (listener closed above).
	// Step 2: protocol-layer reconnect command would be sent here (future).
	// Step 3: close remaining sessions with a deadline.
	for _, c := range conns {
		_ = c.SetDeadline(time.Now().Add(100 * time.Millisecond))
	}
	done := make(chan struct{})
	go func() {
		for _, c := range conns {
			_ = c.Close()
		}
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RemoteStart sends 0x34 to the pile with a freshly minted BCD transaction id.
// The caller must hold the connector-level lock before invoking this.
func (s *Server) RemoteStart(deviceID string, gun byte, logicalCard, physicalCard []byte, balanceCents uint32) error {
	txn, tradeNo := nextTradeNo(deviceID, int(gun), s.tradeSeq.Add(1), time.Now())
	slog.Info("remote start", "deviceId", deviceID, "gunNo", gun,
		"tradeNo", tradeNo, "balanceCents", balanceCents)
	body := make([]byte, 0, 16+7+1+8+8+4)
	body = append(body, txn...)
	body = append(body, deviceBCD(deviceID)...)
	body = append(body, gun)
	card8 := make([]byte, 8)
	copy(card8, logicalCard)
	body = append(body, card8...)
	phys8 := make([]byte, 8)
	copy(phys8, physicalCard)
	body = append(body, phys8...)
	var bal [4]byte
	bal[0] = byte(balanceCents)
	bal[1] = byte(balanceCents >> 8)
	bal[2] = byte(balanceCents >> 16)
	bal[3] = byte(balanceCents >> 24)
	body = append(body, bal[:]...)
	return s.broadcast(deviceID, protocol.TypeRemoteStart, body)
}

// UpdateCardBalance sends 0x42 to raise the account balance of a card that is
// already in use, which is what lets a running session continue after a
// mid-charge top-up. The pile answers 0x41 with a result code; a rejected card
// number surfaces in the raw frame log rather than as an error here.
func (s *Server) UpdateCardBalance(deviceID string, gun byte, physicalCard []byte, balanceCents uint32) error {
	body := protocol.BuildBalanceUpdateBody(deviceBCD(deviceID), gun, physicalCard, balanceCents)
	return s.broadcast(deviceID, protocol.TypeBalanceUpdate, body)
}

// RemoteStop sends 0x36 to the pile.
func (s *Server) RemoteStop(deviceID string, gun byte) error {
	body := append(deviceBCD(deviceID), gun)
	return s.broadcast(deviceID, protocol.TypeRemoteStop, body)
}

func (s *Server) broadcast(deviceID string, typ byte, body []byte) error {
	s.mu.Lock()
	sess := s.sessionsByDevice[deviceID]
	s.mu.Unlock()
	if sess == nil {
		return fmt.Errorf("ykc: device %s is not connected", deviceID)
	}
	sess.send(typ, body)
	return nil
}

// registerSession indexes a logged-in pile so downlinks can address it.
func (s *Server) registerSession(deviceID string, sess *session) {
	s.mu.Lock()
	s.sessionsByDevice[deviceID] = sess
	s.mu.Unlock()
}

// SendTariffModel sends 0x58 to one specific pile. Only call this while the
// connector is idle: the spec requires tariff updates during idle periods.
func (s *Server) SendTariffModel(deviceID string, body []byte) error {
	return s.broadcast(deviceID, protocol.TypeTariffSet, body)
}

// OnlineDevices returns the logged-in piles and their gun count. A pile that
// reported no guns is still polled on gun 1 so a malformed login cannot make
// it invisible to the poller.
func (s *Server) OnlineDevices() map[string]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]byte, len(s.sessionsByDevice))
	for id, sess := range s.sessionsByDevice {
		guns := sess.gunCount
		if guns == 0 {
			guns = 1
		}
		out[id] = guns
	}
	return out
}

// PollRealtime sends 0x12 (read realtime) to one connector. The pile answers
// with 0x13, handled by the normal MeterValues path. Encoding uses the global
// BCD order so downlink pile ids match the order used to decode uplinks.
func (s *Server) PollRealtime(deviceID string, gun byte) error {
	body := append(protocol.DeviceBCD(deviceID), gun)
	return s.broadcast(deviceID, protocol.TypeReadRealtime, body)
}

// deviceBCD encodes a pile id into the 7-byte BCD form used by every downlink
// frame. It delegates to the protocol encoder so downlink ids follow the same
// nibble order as uplink decoding.
//
// The previous local copy walked the id one character per byte; that shifted
// every digit pair by one nibble, so 55031412782301 went out as 55 05 30 13 41
// 14 21 — an id no pile recognises. Frames still "worked" only because the
// piles in use do not validate the id field on 0x34/0x36.
func deviceBCD(id string) []byte { return protocol.DeviceBCD(id) }

// nextTradeNo mints the 16-byte BCD transaction id the spec defines in §3.3:
// pile id (7B) + gun (1B) + start time (6B, yyMMddHHmmss) + sequence (2B).
//
// RemoteStart used to send a hardcoded ASCII placeholder
// ("0000000000000001"), and the pile faithfully echoed those ASCII bytes back
// in 0x33/0x13/0x3B. Every session therefore carried the same id, so the
// settlement layer — which dedupes on transaction id — dropped every session
// after the first as "duplicate" and their money never reached an order. The
// pile is not at fault: it follows whatever id the platform hands over.
// seq is reduced to 4 decimal digits so the packed id stays exactly 32 digits.
func nextTradeNo(deviceID string, gun int, seq uint32, at time.Time) ([]byte, string) {
	return protocol.GenerateTradeNo(deviceID, gun, uint16(seq%10000), at)
}
