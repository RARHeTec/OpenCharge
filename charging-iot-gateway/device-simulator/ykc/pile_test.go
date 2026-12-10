package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/protocol"
)

type recordingConn struct {
	net.Conn
	Peer    net.Conn
	written bytes.Buffer
}

func (c *recordingConn) Write(p []byte) (int, error) { return c.written.Write(p) }

func newTestPile(t *testing.T, mode protocol.Mode) (*Pile, *recordingConn) {
	t.Helper()
	order := "high"
	if mode == protocol.ModeCompat {
		order = "low"
	}
	if err := protocol.SetBCDOrder(order); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = protocol.SetBCDOrder("") })
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})
	c := &recordingConn{Conn: client, Peer: server}
	p := NewPile(c, protocol.ConfigFromMode(string(mode)), "55031412782305", 1, 60000)
	p.tradeNo = p.newTradeNo()
	return p, c
}

func downlink(t *testing.T, p *Pile, c *recordingConn, typ byte, body []byte, wantAck byte) protocol.Frame {
	t.Helper()
	c.written.Reset()
	f := protocol.Frame{Seq: 77, Type: typ, Body: body}
	if err := p.handleDownlink(f); err != nil {
		t.Fatalf("handle 0x%02X: %v", typ, err)
	}
	if wantAck == 0 {
		if c.written.Len() != 0 {
			t.Fatalf("0x%02X unexpectedly wrote %d bytes", typ, c.written.Len())
		}
		return protocol.Frame{}
	}
	wire := c.written.Bytes()
	got, err := protocol.Decode(wire)
	if err != nil {
		t.Fatalf("decode ack for 0x%02X: %v (%X)", typ, err, wire)
	}
	if got.Type != wantAck || got.Seq != 77 {
		t.Fatalf("0x%02X ack = type 0x%02X seq %d, want 0x%02X/77", typ, got.Type, got.Seq, wantAck)
	}
	return got
}

func TestStandardDownlinkAcks(t *testing.T) {
	p, c := newTestPile(t, protocol.ModeStandard)
	pile := protocol.DeviceBCD("55031412782305")
	card := []byte{1, 2, 3, 4, 5, 6, 7, 8}

	t.Run("work params", func(t *testing.T) {
		body := append(append([]byte(nil), pile...), 0x01, 0x64)
		got := downlink(t, p, c, protocol.TypeWorkParamsSet, body, protocol.TypeWorkParamsAck)
		if len(got.Body) != 8 || got.Body[7] != 0x01 {
			t.Fatalf("0x51 body = %X", got.Body)
		}
	})

	t.Run("balance update", func(t *testing.T) {
		body := append(append([]byte(nil), pile...), 0x01)
		body = append(body, card...)
		var bal [4]byte
		binary.LittleEndian.PutUint32(bal[:], 5000)
		body = append(body, bal[:]...)
		got := downlink(t, p, c, protocol.TypeBalanceUpdate, body, protocol.TypeBalanceUpdateAck)
		if len(got.Body) != 16 || got.Body[15] != 0x00 {
			t.Fatalf("0x41 body = %X", got.Body)
		}
	})

	t.Run("offline card sync", func(t *testing.T) {
		body := append(append([]byte(nil), pile...), 0x01)
		body = append(body, make([]byte, 16)...)
		got := downlink(t, p, c, protocol.TypeOfflineCardSync, body, protocol.TypeOfflineCardSyncAck)
		if len(got.Body) != 9 {
			t.Fatalf("0x43 body = %X", got.Body)
		}
	})

	t.Run("offline card clear and query", func(t *testing.T) {
		body := append(append([]byte(nil), pile...), 0x01)
		body = append(body, card...)
		syncBody := append(append([]byte(nil), pile...), 0x01)
		syncBody = append(syncBody, card...)
		syncBody = append(syncBody, card...)
		downlink(t, p, c, protocol.TypeOfflineCardSync, syncBody, protocol.TypeOfflineCardSyncAck)

		got := downlink(t, p, c, protocol.TypeOfflineCardQuery, body, protocol.TypeOfflineCardQueryAck)
		if len(got.Body) != 16 || got.Body[15] != 0x01 {
			t.Fatalf("0x47 before clear = %X", got.Body)
		}
		got = downlink(t, p, c, protocol.TypeOfflineCardClear, body, protocol.TypeOfflineCardClearAck)
		if len(got.Body) != 17 {
			t.Fatalf("0x45 body = %X", got.Body)
		}
		got = downlink(t, p, c, protocol.TypeOfflineCardQuery, body, protocol.TypeOfflineCardQueryAck)
		if len(got.Body) != 16 || got.Body[15] != 0x00 {
			t.Fatalf("0x47 after clear = %X", got.Body)
		}
	})

	t.Run("telemetry poll returns 60-byte body", func(t *testing.T) {
		body := append(append([]byte(nil), pile...), 0x01)
		got := downlink(t, p, c, protocol.TypeReadRealtime, body, protocol.TypeRealtime)
		if len(got.Body) != 60 {
			t.Fatalf("0x13 body length = %d, want 60", len(got.Body))
		}
	})

	t.Run("remote start and stop", func(t *testing.T) {
		body := append([]byte(nil), p.tradeNo...)
		body = append(body, pile...)
		body = append(body, 0x01)
		body = append(body, make([]byte, 16)...)
		var bal [4]byte
		binary.LittleEndian.PutUint32(bal[:], 8888)
		body = append(body, bal[:]...)
		got := downlink(t, p, c, protocol.TypeRemoteStart, body, protocol.TypeRemoteStartAck)
		if len(got.Body) != 25 || got.Body[24] != 0x01 {
			t.Fatalf("0x33 body = %X", got.Body)
		}
		got = downlink(t, p, c, protocol.TypeRemoteStop, append(append([]byte(nil), pile...), 0x01), protocol.TypeRemoteStopAck)
		if len(got.Body) != 25 || got.Body[24] != 0x01 {
			t.Fatalf("0x35 body = %X", got.Body)
		}
	})

	t.Run("tariff set", func(t *testing.T) {
		model := protocol.TariffModel{ModelCode: 1}
		body, err := protocol.BuildTariffSetBody(pile, model)
		if err != nil {
			t.Fatal(err)
		}
		got := downlink(t, p, c, protocol.TypeTariffSet, body, protocol.TypeTariffSetAck)
		if len(got.Body) != 8 || got.Body[7] != 0x01 {
			t.Fatalf("0x57 body = %X", got.Body)
		}
	})

	t.Run("transaction ack logs only", func(t *testing.T) {
		body := append(append([]byte(nil), p.tradeNo...), 0x00)
		downlink(t, p, c, protocol.TypeTransactionAck, body, 0)
	})

	t.Run("reboot flag", func(t *testing.T) {
		downlink(t, p, c, protocol.TypeReboot, []byte{}, 0)
		if !p.Rebooting {
			t.Fatal("reboot flag not set")
		}
	})
}

func TestServeHandlesDownlinkOverWire(t *testing.T) {
	p, c := newTestPile(t, protocol.ModeStandard)
	// net.Pipe's server end is the peer of p.Conn; feed a real framed 0x52 and
	// let Serve decode, dispatch and write the 0x51 ack.
	go func() {
		body := append(append([]byte(nil), protocol.DeviceBCD("55031412782305")...), 0x01, 0x32)
		_, _ = c.Peer.Write(protocol.Encode(42, false, protocol.TypeWorkParamsSet, body))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.Serve(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	for c.written.Len() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	got, err := protocol.Decode(c.written.Bytes())
	if err != nil {
		t.Fatalf("ack decode: %v (%X)", err, c.written.Bytes())
	}
	if got.Type != protocol.TypeWorkParamsAck || got.Seq != 42 || got.Body[7] != 0x01 {
		t.Fatalf("Serve ack = type 0x%02X seq %d body %X", got.Type, got.Seq, got.Body)
	}
}

func TestCompatLockAck(t *testing.T) {
	p, c := newTestPile(t, protocol.ModeCompat)
	got := downlink(t, p, c, protocol.TypeStartConfirm, []byte{0, 0, 0, 0, 0, 0, 0, 1, 1}, 0x31)
	if len(got.Body) != 7 {
		t.Fatalf("compat 0x31 body = %X", got.Body)
	}
}
