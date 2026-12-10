package server

import (
	"log/slog"
	"sync"
	"time"
)

// Poller periodically asks connected piles for realtime data with 0x12.
// It is opt-in: an interval <= 0 keeps it inert (no goroutine, no frames).
// The pile answers with 0x13, which the normal session path already parses
// into MeterValues, so polling reuses the existing state/settlement pipeline.
type Poller struct {
	srv      *Server
	interval time.Duration
	stop     chan struct{}
	once     sync.Once
}

// NewPoller builds a poller. A non-positive interval disables it entirely.
func NewPoller(srv *Server, interval time.Duration) *Poller {
	return &Poller{srv: srv, interval: interval, stop: make(chan struct{})}
}

// Enabled reports whether this poller will send anything.
func (p *Poller) Enabled() bool { return p != nil && p.interval > 0 }

// Start launches the polling loop. Calling it on a disabled poller is a no-op.
func (p *Poller) Start() {
	if !p.Enabled() {
		slog.Info("0x12 realtime polling disabled")
		return
	}
	go func() {
		ticker := time.NewTicker(p.interval)
		defer ticker.Stop()
		slog.Info("0x12 realtime polling started", "interval", p.interval.String())
		for {
			select {
			case <-p.stop:
				slog.Info("0x12 realtime polling stopped")
				return
			case <-ticker.C:
				if sent := p.PollAll(); sent > 0 {
					slog.Debug("0x12 poll cycle", "frames", sent)
				}
			}
		}
	}()
}

// Stop ends the polling loop. Safe to call repeatedly or on a disabled poller.
func (p *Poller) Stop() {
	if p == nil {
		return
	}
	p.once.Do(func() { close(p.stop) })
}

// PollAll sends one 0x12 per gun of every logged-in pile and returns the
// number of frames actually written. Transient per-device failures are
// skipped so one stale session cannot stall the whole cycle.
func (p *Poller) PollAll() int {
	if p == nil || p.srv == nil {
		return 0
	}
	targets := p.srv.OnlineDevices()
	sent := 0
	for deviceID, guns := range targets {
		for gun := byte(1); gun <= guns; gun++ {
			if err := p.srv.PollRealtime(deviceID, gun); err != nil {
				slog.Debug("0x12 poll skipped", "device", deviceID, "gun", gun, "err", err)
				continue
			}
			sent++
		}
	}
	return sent
}
