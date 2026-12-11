package server

import (
	"bytes"
	"context"
	"encoding/hex"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/protocol"
)

// TestNextTradeNoMatchesSpecV16 pins the 0x34 trade id to the §3.3 layout
// (pile 7B + gun 1B + yyMMddHHmmss 6B + sequence 2B = 16 B / 32 digits). The
// defect this guards: RemoteStart used to send the ASCII placeholder
// "0000000000000001", which the pile echoed verbatim, so the settlement layer
// saw one id for every session and dropped all but the first as "duplicate".
//
// The §8.6 sample frame carries an extra "20" century prefix and a 2-digit
// sequence, which contradicts §3.3 (and would read as month 18). §3.3 is the
// normative text, and the pile only round-trips whatever we send, so the rule
// wins over the sample.
func TestNextTradeNoMatchesSpecV16(t *testing.T) {
	t.Cleanup(func() { _ = protocol.SetBCDOrder("") })
	_ = protocol.SetBCDOrder("high")

	at := time.Date(2018, 6, 19, 14, 44, 46, 0, time.Local)
	packed, digits := nextTradeNo("55031412782305", 1, 4680, at)

	if want := "5503141278230501" + "180619144446" + "4680"; digits != want {
		t.Fatalf("trade digits = %s, want %s", digits, want)
	}
	if len(digits) != 32 {
		t.Fatalf("trade digits width = %d, want 32", len(digits))
	}
	if len(packed) != 16 {
		t.Fatalf("trade bytes = %d, want 16", len(packed))
	}
	if got := hex.EncodeToString(packed); got != digits {
		t.Fatalf("high-first BCD = %s, want %s", got, digits)
	}
	if got := protocol.DecodeBCD(packed); got != digits {
		t.Fatalf("decode round-trip = %s", got)
	}
	// The id must never be the old ASCII placeholder: those bytes are not BCD.
	if bytes.Equal(packed, []byte("0000000000000001")) {
		t.Fatal("trade id is still the ASCII placeholder")
	}
}

// TestRemoteStartPutsBCDIdOnTheWire checks the frame the pile actually
// receives. A unit test on the helper alone would not catch a regression where
// RemoteStart overwrites the first 16 bytes again.
func TestRemoteStartPutsBCDIdOnTheWire(t *testing.T) {
	_ = protocol.SetBCDOrder("high")
	t.Cleanup(func() { _ = protocol.SetBCDOrder("") })

	srv := New("127.0.0.1:0", &collector{})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())

	c := dial(t, srv.Addr())
	defer c.conn.Close()

	loginBody := make([]byte, 30)
	copy(loginBody[:7], deviceBCD("55031412782301"))
	loginBody[8] = 1
	loginBody[9] = 0x0F
	c.send(t, protocol.TypeLogin, loginBody)
	if ack := c.recv(t); ack.Type != protocol.TypeLoginAck {
		t.Fatalf("login ack type = %x", ack.Type)
	}

	if err := srv.RemoteStart("55031412782301", 1, []byte("OCT10000"), []byte("OCT10000"), 15010); err != nil {
		t.Fatal(err)
	}
	f := c.recv(t)
	if f.Type != protocol.TypeRemoteStart {
		t.Fatalf("downlink type = 0x%02X, want 0x34", f.Type)
	}
	if len(f.Body) < 16 {
		t.Fatalf("0x34 body = %d bytes", len(f.Body))
	}
	tradeNo := protocol.DecodeBCD(f.Body[:16])
	if len(tradeNo) != 32 {
		t.Fatalf("trade id = %q (%d digits), want 32", tradeNo, len(tradeNo))
	}
	if want := "55031412782301" + "01"; tradeNo[:16] != want {
		t.Fatalf("trade id = %q, want prefix %q", tradeNo, want)
	}
	if bytes.Equal(f.Body[:16], []byte("0000000000000001")) {
		t.Fatal("0x34 still carries the ASCII placeholder")
	}
	// The rest of the body must stay unchanged: pile id, gun, cards, balance.
	if got := hex.EncodeToString(f.Body[16:24]); got != "5503141278230101" {
		t.Fatalf("pile id+gun = %s", got)
	}
}

// TestNextTradeNoVariesPerSession proves two starts on the same gun inside the
// same second still produce distinct ids, which is what keeps settlement from
// collapsing them.
func TestNextTradeNoVariesPerSession(t *testing.T) {
	_ = protocol.SetBCDOrder("high")
	t.Cleanup(func() { _ = protocol.SetBCDOrder("") })

	at := time.Date(2026, 12, 12, 2, 11, 0, 0, time.Local)
	_, a := nextTradeNo("55031412782301", 1, 1, at)
	_, b := nextTradeNo("55031412782301", 1, 2, at)
	if a == b {
		t.Fatalf("two sessions share trade id %s", a)
	}

	// The sequence field is 2 BCD bytes, so it must stay four digits wide even
	// when the running counter wraps past 9999.
	_, wrapped := nextTradeNo("55031412782301", 1, 10001, at)
	if len(wrapped) != 32 {
		t.Fatalf("wrapped seq produced %d digits: %s", len(wrapped), wrapped)
	}
	if !bytes.HasSuffix([]byte(wrapped), []byte("0001")) {
		t.Fatalf("10001 %% 10000 should land on 0001, got %s", wrapped)
	}
}
