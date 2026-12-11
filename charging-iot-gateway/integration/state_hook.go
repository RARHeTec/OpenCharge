package integration

import (
	"context"
	"log/slog"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/heartbeat"
	"github.com/RARHeTec/OpenCharge/charging-common/state"
	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/telemetry"
	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/protocol"
	ykcserver "github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/server"
)

// StateHook updates live connector state from device events. It composes with
// SettlementBridge so both concerns run on the same event stream.
type StateHook struct {
	store     state.Store
	telemetry *telemetry.Buffer
	heartbeat heartbeat.Store
}

// NewStateHook accepts optional telemetry buffer and heartbeat store so the
// existing constructor call sites keep working while both concerns are added.
func NewStateHook(store state.Store, opts ...any) *StateHook {
	h := &StateHook{store: store}
	for _, opt := range opts {
		switch v := opt.(type) {
		case *telemetry.Buffer:
			h.telemetry = v
		case heartbeat.Store:
			h.heartbeat = v
		}
	}
	return h
}

func (h *StateHook) OnEvent(e ykcserver.Event) {
	if h == nil || h.store == nil {
		return
	}
	ctx := context.Background()
	now := time.Now()

	switch e.Type {
	case "BootNotification":
		if b, ok := e.Payload.(protocol.LoginBody); ok {
			for gun := 1; gun <= int(b.GunCount); gun++ {
				// Login carries no plug position. Seeding "idle" unconditionally
				// would reset a parked gun every time the device reconnects, so
				// only seed guns that have never reported.
				if _, found, err := h.store.Get(ctx, e.DeviceID, gun); err != nil || found {
					continue
				}
				_ = h.store.Update(ctx, state.ConnectorState{
					DeviceID: e.DeviceID, GunNo: gun, Status: "idle", LastSeen: now,
				})
			}
		}

	case "Heartbeat":
		if b, ok := e.Payload.(protocol.HeartbeatBody); ok {
			gun := int(b.GunNo)
			if h.heartbeat != nil {
				_ = h.heartbeat.Record(ctx, e.DeviceID, gun, b.Status == 1, now)
			}
			// A heartbeat only proves "alive" plus a normal/fault flag: it has no
			// plug position, meter values or transaction id. Writing a fresh
			// struct here used to reset occupied/charging back to idle and wipe
			// EnergyWh/AmountUnits on every beat, which made the C-end H5 fall
			// back to 未插枪. Read the latched state and only correct what the
			// beat can actually prove.
			prev, found, err := h.store.Get(ctx, e.DeviceID, gun)
			if err != nil {
				slog.Warn("heartbeat state read failed", "traceId", e.TraceID,
					"deviceId", e.DeviceID, "gunNo", gun, "err", err)
			}
			switch {
			case !found:
				prev = state.ConnectorState{DeviceID: e.DeviceID, GunNo: gun, Status: "idle"}
				if b.Status == 1 {
					prev.Status = "faulted"
				}
			case b.Status == 1:
				prev.Status = "faulted"
			case prev.Status == "faulted" || prev.Status == "offline" || prev.Status == "":
				// A healthy beat proves the gun is reachable again. Without plug
				// position the only truthful state is idle.
				prev.Status = "idle"
				prev.FaultCode = 0
			}
			prev.LastSeen = now
			_ = h.store.Update(ctx, prev)
		}

	case "MeterValues":
		if b, ok := e.Payload.(protocol.RealtimeBody); ok {
			if h.telemetry != nil {
				h.telemetry.Push(telemetry.Sample{
					Timestamp: now, DeviceID: e.DeviceID, ConnectorID: int(b.GunNo),
					VoltageMV: int64(b.Voltage), CurrentMA: int64(b.Current),
					EnergyWh: int64(b.EnergyUnits),
				})
			}
			status := connectorStatus(b.State, b.Plugged)
			_ = h.store.Update(ctx, state.ConnectorState{
				DeviceID: e.DeviceID, GunNo: int(b.GunNo), Status: status,
				TransactionID: b.TransactionID, EnergyWh: int64(b.EnergyUnits),
				AmountUnits: int64(b.AmountUnits), LastSeen: now,
				FaultCode: int(b.Fault),
			})
		}

	case "StopTransaction":
		// Mark the gun idle once the bill is accepted, but carry forward the
		// last meter values so the admin view still shows the completed session.
		prev, ok, _ := h.store.Get(ctx, e.DeviceID, int(e.GunNo))
		if !ok {
			prev = state.ConnectorState{DeviceID: e.DeviceID, GunNo: int(e.GunNo)}
		}
		prev.Status = "idle"
		prev.TransactionID = e.TransactionID
		prev.LastSeen = now
		_ = h.store.Update(ctx, prev)
	}

	slog.Debug("connector state updated", "traceId", e.TraceID, "type", e.Type)
}

// connectorStatus maps a 0x13 realtime report to the admin-facing status.
// Charging/fault/offline take priority; a healthy idle gun with the connector
// inserted is "occupied" (占位) so operators can see a car is parked even
// though no transaction is running. The client's 插枪/归位 flags drive this.
func connectorStatus(reported byte, plugged byte) string {
	switch reported {
	case 0:
		return "offline"
	case 1:
		return "faulted"
	case 3:
		return "charging"
	case 2:
		if plugged == 1 {
			return "occupied"
		}
		return "idle"
	default:
		return "offline"
	}
}
