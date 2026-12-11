package integration

import (
	"context"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/state"
	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/protocol"
	ykcserver "github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/server"
)

func TestConnectorStatusOccupied(t *testing.T) {
	tests := []struct {
		reported, plugged byte
		want              string
	}{
		{2, 1, "occupied"}, // idle + plugged in (the reported real-pile case)
		{2, 0, "idle"},     // idle + unplugged
		{3, 1, "charging"}, // charging wins over plugged
		{3, 0, "charging"},
		{1, 1, "faulted"},  // fault wins over plugged
		{0, 1, "offline"},  // offline wins over plugged
		{9, 1, "offline"},  // unknown reported state degrades safely
	}
	for _, tt := range tests {
		if got := connectorStatus(tt.reported, tt.plugged); got != tt.want {
			t.Errorf("connectorStatus(%d,%d) = %s, want %s",
				tt.reported, tt.plugged, got, tt.want)
		}
	}
}

func heartbeatEvent(deviceID string, gun byte, status byte) ykcserver.Event {
	return ykcserver.Event{
		Type: "Heartbeat", DeviceID: deviceID, GunNo: gun,
		Payload: protocol.HeartbeatBody{DeviceID: deviceID, GunNo: gun, Status: status},
	}
}

func realtime(deviceID string, gun byte, st, plugged byte, energy, amount uint32, txID string) ykcserver.Event {
	return ykcserver.Event{
		Type: "MeterValues", DeviceID: deviceID, GunNo: gun,
		Payload: protocol.RealtimeBody{
			DeviceID: deviceID, GunNo: gun, State: st, Plugged: plugged,
			EnergyUnits: energy, AmountUnits: amount, TransactionID: txID,
		},
	}
}

// The heartbeat body has no plug position, so it must never overwrite a state
// latched by 0x13. Before the fix every beat rewrote "idle" and wiped the meter
// fields, which is why the C-end H5 kept showing 未插枪 during a live session.
func TestHeartbeatKeepsLatchedState(t *testing.T) {
	const deviceID = "55031412782303"
	ctx := context.Background()
	store := state.NewMemoryStore()
	hook := NewStateHook(store)

	hook.OnEvent(realtime(deviceID, 1, 3, 1, 12345, 6789, "42"))
	before, ok, err := store.Get(ctx, deviceID, 1)
	if err != nil || !ok {
		t.Fatalf("state after 0x13: ok=%v err=%v", ok, err)
	}
	if before.Status != "charging" {
		t.Fatalf("status = %s, want charging", before.Status)
	}

	hook.OnEvent(heartbeatEvent(deviceID, 1, 0))
	after, ok, err := store.Get(ctx, deviceID, 1)
	if err != nil || !ok {
		t.Fatalf("state after heartbeat: ok=%v err=%v", ok, err)
	}
	if after.Status != "charging" {
		t.Errorf("heartbeat reset status to %s, want charging", after.Status)
	}
	if after.EnergyWh != 12345 || after.AmountUnits != 6789 || after.TransactionID != "42" {
		t.Errorf("heartbeat wiped meter fields: %+v", after)
	}
	if after.LastSeen.Before(before.LastSeen) {
		t.Errorf("lastSeen went backwards: %v -> %v", before.LastSeen, after.LastSeen)
	}
}

// A parked gun (occupied) must survive heartbeats too, and the plug flag must
// stay true for the C-end.
func TestHeartbeatKeepsOccupied(t *testing.T) {
	const deviceID = "55031412782304"
	ctx := context.Background()
	store := state.NewMemoryStore()
	hook := NewStateHook(store)

	hook.OnEvent(realtime(deviceID, 1, 2, 1, 0, 0, ""))
	hook.OnEvent(heartbeatEvent(deviceID, 1, 0))
	hook.OnEvent(heartbeatEvent(deviceID, 1, 0))

	got, _, _ := store.Get(ctx, deviceID, 1)
	if got.Status != "occupied" {
		t.Errorf("status = %s, want occupied after repeated heartbeats", got.Status)
	}
}

// A fault reported by the heartbeat must win, and clearing it must fall back to
// idle (the only state the beat can prove without plug position).
func TestHeartbeatFaultAndRecovery(t *testing.T) {
	const deviceID = "55031412782305"
	ctx := context.Background()
	store := state.NewMemoryStore()
	hook := NewStateHook(store)

	hook.OnEvent(heartbeatEvent(deviceID, 1, 0))
	got, ok, _ := store.Get(ctx, deviceID, 1)
	if !ok || got.Status != "idle" {
		t.Fatalf("first heartbeat seeded %+v, want idle", got)
	}

	hook.OnEvent(heartbeatEvent(deviceID, 1, 1))
	got, _, _ = store.Get(ctx, deviceID, 1)
	if got.Status != "faulted" {
		t.Errorf("status = %s, want faulted", got.Status)
	}

	// Recovery from a stale offline record must also land on idle.
	_ = store.Update(ctx, state.ConnectorState{DeviceID: deviceID, GunNo: 1,
		Status: "offline", FaultCode: 7, LastSeen: time.Now()})
	hook.OnEvent(heartbeatEvent(deviceID, 1, 0))
	got, _, _ = store.Get(ctx, deviceID, 1)
	if got.Status != "idle" || got.FaultCode != 0 {
		t.Errorf("offline recovery = %+v, want idle with cleared fault code", got)
	}
}

// Re-login after a network drop must not flip a parked gun back to idle.
func TestBootNotificationKeepsKnownState(t *testing.T) {
	const deviceID = "55031412782306"
	ctx := context.Background()
	store := state.NewMemoryStore()
	hook := NewStateHook(store)

	hook.OnEvent(realtime(deviceID, 1, 2, 1, 0, 0, ""))
	hook.OnEvent(ykcserver.Event{
		Type: "BootNotification", DeviceID: deviceID,
		Payload: protocol.LoginBody{DeviceID: deviceID, GunCount: 2},
	})

	got, _, _ := store.Get(ctx, deviceID, 1)
	if got.Status != "occupied" {
		t.Errorf("gun 1 = %s, want occupied preserved across login", got.Status)
	}
	seed, ok, _ := store.Get(ctx, deviceID, 2)
	if !ok || seed.Status != "idle" {
		t.Errorf("gun 2 = %+v ok=%v, want seeded idle", seed, ok)
	}
}
