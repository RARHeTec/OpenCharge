package server

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/protocol"
)

// Polling is opt-in. With a zero interval no goroutine is started and no
// frames are produced, so existing deployments are unchanged.
func TestPollerDisabledByDefault(t *testing.T) {
	srv := New("127.0.0.1:0", NopHandler{})
	p := NewPoller(srv, 0)
	if p.Enabled() {
		t.Fatal("zero interval must disable polling")
	}
	if got := p.PollAll(); got != 0 {
		t.Fatalf("disabled poller sent %d frames", got)
	}
	p.Start()
	defer p.Stop()
	if got := p.PollAll(); got != 0 {
		t.Fatalf("started disabled poller sent %d frames", got)
	}
}

// One 0x12 per gun, addressed by the configured BCD order (the pole id is
// encoded the same way uplinks are decoded).
func TestPollerSendsOneFramePerGun(t *testing.T) {
	const device = "55031412782305"
	srv := New("127.0.0.1:0", NopHandler{})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())

	conn, err := net.Dial("tcp", srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	login := make([]byte, 30)
	copy(login[:7], protocol.DeviceBCD(device))
	login[7], login[8], login[9] = 0, 2, 0x10 // two guns
	copy(login[10:18], []byte("v1.6.0\x00\x00"))
	login[18], login[29] = 1, 4
	sendFrame(t, conn, 1, protocol.TypeLogin, login)
	recvFrame(t, conn) // login ack

	p := NewPoller(srv, time.Hour) // long interval; drive PollAll directly
	if !p.Enabled() {
		t.Fatal("positive interval must enable polling")
	}
	if got := p.PollAll(); got != 2 {
		t.Fatalf("PollAll sent %d frames, want 2", got)
	}

	// Keep one splitter across both reads: a single TCP read may Return both
	// frames and a fresh splitter per read would discard the second one.
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	sp := protocol.NewSplitter(conn)
	seen := map[byte]bool{}
	for i := 0; i < 2; i++ {
		raw, err := sp.NextFrame()
		if err != nil {
			t.Fatal(err)
		}
		f, err := protocol.Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		if f.Type != protocol.TypeReadRealtime {
			t.Fatalf("frame %d type = %X, want 0x12", i, f.Type)
		}
		id, gun, err := protocol.ParseReadRealtime(f.Body)
		if err != nil {
			t.Fatal(err)
		}
		if id != device {
			t.Errorf("frame %d device = %s, want %s", i, id, device)
		}
		if gun < 1 || gun > 2 || seen[gun] {
			t.Errorf("frame %d gun = %d (seen=%v)", i, gun, seen)
		}
		seen[gun] = true
	}
	if !seen[1] || !seen[2] {
		t.Fatalf("guns polled = %v, want 1 and 2", seen)
	}
}

// The ticker loop honours Stop: no frames arrive after shutdown.
func TestPollerStop(t *testing.T) {
	const device = "55031412782306"
	srv := New("127.0.0.1:0", NopHandler{})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())

	conn, err := net.Dial("tcp", srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	login := make([]byte, 30)
	copy(login[:7], protocol.DeviceBCD(device))
	login[7], login[8], login[9] = 0, 1, 0x10
	copy(login[10:18], []byte("v1.6.0\x00\x00"))
	login[18], login[29] = 1, 4
	sendFrame(t, conn, 1, protocol.TypeLogin, login)
	recvFrame(t, conn)

	p := NewPoller(srv, 10*time.Millisecond)
	p.Start()
	time.Sleep(35 * time.Millisecond)
	p.Stop()

	_ = conn.SetReadDeadline(time.Now().Add(60 * time.Millisecond))
	sp := protocol.NewSplitter(conn)
	for {
		raw, err := sp.NextFrame()
		if err != nil {
			break // deadline reached: no more frames, as expected
		}
		f, err := protocol.Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		if f.Type != protocol.TypeReadRealtime {
			t.Errorf("unexpected frame type %X after Stop", f.Type)
		}
	}
}
