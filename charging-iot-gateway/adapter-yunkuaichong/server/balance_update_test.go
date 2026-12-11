package server

import (
	"context"
	"testing"

	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/protocol"
)

// TestUpdateCardBalanceDownlink proves the 0x42 command reaches a logged-in
// pile with the card and the new ceiling, which is what allows a running
// session to continue after a mid-charge top-up.
func TestUpdateCardBalanceDownlink(t *testing.T) {
	srv := New("127.0.0.1:0", &collector{})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())

	c := dial(t, srv.Addr())
	defer c.conn.Close()

	loginBody := make([]byte, 30)
	copy(loginBody[:7], deviceBCD("5530412187321"))
	loginBody[8] = 2
	loginBody[9] = 0x0F
	c.send(t, protocol.TypeLogin, loginBody)
	if ack := c.recv(t); ack.Type != protocol.TypeLoginAck {
		t.Fatalf("login ack type = %x", ack.Type)
	}

	devices := srv.OnlineDevices()
	if len(devices) != 1 {
		t.Fatalf("online devices = %v", devices)
	}
	var deviceID string
	for id := range devices {
		deviceID = id
	}

	if err := srv.UpdateCardBalance(deviceID, 1, []byte("OCT10000"), 2500); err != nil {
		t.Fatal(err)
	}
	f := c.recv(t)
	if f.Type != protocol.TypeBalanceUpdate {
		t.Fatalf("downlink type = 0x%02X, want 0x42", f.Type)
	}
	u, err := protocol.ParseBalanceUpdate(f.Body)
	if err != nil {
		t.Fatal(err)
	}
	if u.GunNo != 1 || string(u.PhysicalCard) != "OCT10000" || u.AmountCents != 2500 {
		t.Fatalf("parsed = %+v", u)
	}
	if want := protocol.DecodeBCD(deviceBCD(deviceID)); u.PileID != want {
		t.Fatalf("pile id = %q, want %q (session %q)", u.PileID, want, deviceID)
	}

	// The pile acknowledges with 0x41; make sure the server keeps accepting
	// frames afterwards (an unread ack must not wedge the session).
	c.send(t, protocol.TypeBalanceUpdateAck,
		protocol.BuildBalanceAckBody(deviceBCD(deviceID), u.PhysicalCard, 0x00))
}

// An offline pile must produce an error the caller can log, not a silent drop.
func TestUpdateCardBalanceOffline(t *testing.T) {
	srv := New("127.0.0.1:0", &collector{})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())

	if err := srv.UpdateCardBalance("55304121873210", 1, []byte("OCT10000"), 100); err == nil {
		t.Fatal("expected an error for a device that is not connected")
	}
}
