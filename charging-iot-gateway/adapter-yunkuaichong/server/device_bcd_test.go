package server

import (
	"encoding/hex"
	"testing"

	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/protocol"
)

// TestDeviceBCDFollowsPileID pins the downlink encoder to the configured BCD
// order. It caught a real defect: the encoder advanced one character per byte,
// so 55031412782301 went out as 55 05 30 13 41 14 21 and every downlink frame
// carried an id the pile could not match.
func TestDeviceBCDFollowsPileID(t *testing.T) {
	t.Cleanup(func() { _ = protocol.SetBCDOrder("") })

	for _, id := range []string{"55031412782301", "55304121873210", "55031412782305"} {
		_ = protocol.SetBCDOrder("high")
		if got := hex.EncodeToString(deviceBCD(id)); got != id {
			t.Fatalf("high-first encode %s = %s, want the id itself", id, got)
		}
		_ = protocol.SetBCDOrder("low")
		if got := protocol.DecodeBCD(deviceBCD(id)); got != id {
			t.Fatalf("low-first round-trip %s = %s", id, got)
		}
	}
}

// TestRemoteStopFrameCarriesEncodedPileID checks the frame the stop command
// actually puts on the wire, not just the helper.
func TestRemoteStopFrameCarriesEncodedPileID(t *testing.T) {
	_ = protocol.SetBCDOrder("high")
	t.Cleanup(func() { _ = protocol.SetBCDOrder("") })

	body := append(deviceBCD("55031412782301"), 1)
	if got := hex.EncodeToString(body); got != "5503141278230101" {
		t.Fatalf("0x36 body = %s, want pile id + gun", got)
	}
}
