package customer

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/state"
)

// A device QR carries no gun number: the page must learn every gun of the
// device from one call, with the same stage vocabulary as /api/c/connector.
func TestDeviceListsAllGuns(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "iris")
	ctx := context.Background()
	_ = f.states.Update(ctx, state.ConnectorState{
		DeviceID: "55031412782305", GunNo: 1, Status: "occupied",
		EnergyWh: 5000, AmountUnits: 3000, TransactionID: "42", LastSeen: time.Now(),
	})
	_ = f.states.Update(ctx, state.ConnectorState{
		DeviceID: "55031412782305", GunNo: 2, Status: "idle", LastSeen: time.Now(),
	})

	status, out := f.do(t, http.MethodGet, "/api/c/device?deviceId=55031412782305", token, "")
	if status != http.StatusOK {
		t.Fatalf("device status %d: %v", status, out)
	}
	if out["deviceId"] != "55031412782305" || out["stationName"] != "演示场站" {
		t.Fatalf("device header = %v", out)
	}
	guns, _ := out["guns"].([]any)
	if len(guns) != 2 {
		t.Fatalf("guns = %v, want 2", out["guns"])
	}
	gun1, _ := guns[0].(map[string]any)
	if gun1["stage"] != "plugged" || gun1["canStart"] != true || gun1["plugged"] != true {
		t.Fatalf("gun1 = %v, want plugged/canStart", gun1)
	}
	if gun1["energyWh"] != float64(5000) || gun1["transactionId"] != "42" {
		t.Fatalf("gun1 metering = %v", gun1)
	}
	gun2, _ := guns[1].(map[string]any)
	if gun2["stage"] != "unplug" || gun2["canStart"] != false {
		t.Fatalf("gun2 = %v, want unplug", gun2)
	}
}

// Guns with no state record at all are offline, never "idle".
func TestDeviceGunWithoutStateIsOffline(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "iris")
	status, out := f.do(t, http.MethodGet, "/api/c/device?deviceId=55031412782305", token, "")
	if status != http.StatusOK {
		t.Fatalf("device status %d: %v", status, out)
	}
	guns, _ := out["guns"].([]any)
	if len(guns) != 2 {
		t.Fatalf("guns = %v", out["guns"])
	}
	for i, raw := range guns {
		g, _ := raw.(map[string]any)
		if g["stage"] != "offline" || g["online"] != false || g["canStart"] != false {
			t.Fatalf("gun %d = %v, want offline", i+1, g)
		}
	}
}

// An unknown device must not leak anything, even with a valid session.
func TestDeviceUnknownRejected(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "iris")
	status, out := f.do(t, http.MethodGet, "/api/c/device?deviceId=55031499999999", token, "")
	if status != http.StatusNotFound || out["ok"] != false {
		t.Fatalf("unknown device accepted: %d %v", status, out)
	}
}
