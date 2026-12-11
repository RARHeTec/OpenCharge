package customer

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/lock"
	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-common/state"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// pushStarter is a fake downlink surface that also implements BalancePusher, so
// the test can assert both 0x34 and 0x42.
type pushStarter struct {
	fakeStarter
	pushes []pushCall
	err    error
}

type pushCall struct {
	device string
	gun    byte
	card   string
	cents  uint32
}

func (p *pushStarter) UpdateBalance(deviceID string, gun byte, physicalCard []byte, cents uint32) error {
	p.pushes = append(p.pushes, pushCall{deviceID, gun, string(physicalCard), cents})
	return p.err
}

func newPushFixture(t *testing.T) (*fixture, *pushStarter) {
	t.Helper()
	ctx := context.Background()
	store := NewMemoryStore()
	states := state.NewMemoryStore()
	wallets := storage.NewMemoryWalletStore()
	registry := storage.NewMemoryRegistryStore()
	starter := &pushStarter{}
	_ = registry.SaveStation(ctx, storage.Station{ID: "S1", TenantID: "T1", Name: "演示场站"})
	_ = registry.SaveDevice(ctx, storage.Device{DeviceID: "55304121873210", TenantID: "T1",
		StationID: "S1", GunCount: 2})
	api := NewAPI(store, states, registry, wallets, starter, lock.NewMemoryLocker(),
		DevWeChatProvider{}, Config{Secret: "test-secret"})
	mux := http.NewServeMux()
	api.Register(mux)
	return &fixture{api: api, store: store, states: states, wallets: wallets,
		starter: &starter.fakeStarter, mux: mux}, starter
}

// TestTopUpMidChargePushesNewBalance is the core of "充值后继续充电": after a
// session starts, a paid top-up must reach the pile with the *new* wallet
// balance, otherwise the gun still stops at the ceiling it was started with.
func TestTopUpMidChargePushesNewBalance(t *testing.T) {
	f, pusher := newPushFixture(t)
	ctx := context.Background()
	token := auth(t, f, "nova")

	_ = f.wallets.Save(ctx, storage.Wallet{UserID: "openid-dev-nova", TenantID: "T1",
		Principal: money.MustParseYuan("20")})
	_ = f.states.Update(ctx, state.ConnectorState{DeviceID: "55304121873210",
		GunNo: 1, Status: "occupied", LastSeen: time.Now()})

	if status, out := f.do(t, http.MethodPost, "/api/c/charge/start", token,
		`{"deviceId":"55304121873210","gunNo":1}`); status != http.StatusOK {
		t.Fatalf("start -> %d %v", status, out)
	}
	if len(pusher.pushes) != 0 {
		t.Fatalf("start must not push a balance update, got %+v", pusher.pushes)
	}

	// The pile reports charging, then the user pays 10 more yuan.
	_ = f.states.Update(ctx, state.ConnectorState{DeviceID: "55304121873210",
		GunNo: 1, Status: "charging", LastSeen: time.Now()})

	status, out := f.do(t, http.MethodPost, "/api/c/recharge", token, `{"amount":"10"}`)
	if status != http.StatusOK {
		t.Fatalf("recharge -> %d %v", status, out)
	}
	orderID, _ := out["orderId"].(string)
	payToken, _ := out["payToken"].(string)
	if orderID == "" {
		t.Fatalf("no order id in %v", out)
	}
	if status, out := f.do(t, http.MethodPost, "/api/c/recharge/notify", token,
		`{"orderId":"`+orderID+`","payToken":"`+payToken+`"}`); status != http.StatusOK {
		t.Fatalf("notify -> %d %v", status, out)
	}

	if len(pusher.pushes) != 1 {
		t.Fatalf("pushes = %+v, want exactly 1", pusher.pushes)
	}
	got := pusher.pushes[0]
	if got.device != "55304121873210" || got.gun != 1 {
		t.Fatalf("pushed to %s gun %d", got.device, got.gun)
	}
	if got.cents != 3000 { // 20 + 10 yuan, in fen
		t.Fatalf("pushed cents = %d, want 3000", got.cents)
	}
	if got.card != "OCT10000" { // first 8 bytes of the card number
		t.Fatalf("pushed card = %q", got.card)
	}

	// Paying twice must not push twice: the credit is idempotent.
	_, _ = f.do(t, http.MethodPost, "/api/c/recharge/notify", token,
		`{"orderId":"`+orderID+`","payToken":"`+payToken+`"}`)
	if len(pusher.pushes) != 1 {
		t.Fatalf("replayed callback pushed again: %+v", pusher.pushes)
	}
}

// A gun that went idle between start and top-up means the session is over: the
// record must be dropped instead of pushing to a connector someone else may be
// using.
func TestTopUpAfterSessionEndDoesNotPush(t *testing.T) {
	f, pusher := newPushFixture(t)
	ctx := context.Background()
	token := auth(t, f, "milo")

	_ = f.wallets.Save(ctx, storage.Wallet{UserID: "openid-dev-milo", TenantID: "T1",
		Principal: money.MustParseYuan("20")})
	_ = f.states.Update(ctx, state.ConnectorState{DeviceID: "55304121873210",
		GunNo: 1, Status: "occupied", LastSeen: time.Now()})
	if status, out := f.do(t, http.MethodPost, "/api/c/charge/start", token,
		`{"deviceId":"55304121873210","gunNo":1}`); status != http.StatusOK {
		t.Fatalf("start -> %d %v", status, out)
	}

	// Unplugged without a stop command.
	_ = f.states.Update(ctx, state.ConnectorState{DeviceID: "55304121873210",
		GunNo: 1, Status: "idle", LastSeen: time.Now()})

	_, out := f.do(t, http.MethodPost, "/api/c/recharge", token, `{"amount":"10"}`)
	orderID, _ := out["orderId"].(string)
	payToken, _ := out["payToken"].(string)
	if status, out := f.do(t, http.MethodPost, "/api/c/recharge/notify", token,
		`{"orderId":"`+orderID+`","payToken":"`+payToken+`"}`); status != http.StatusOK {
		t.Fatalf("notify -> %d %v", status, out)
	}
	if len(pusher.pushes) != 0 {
		t.Fatalf("pushed to an idle connector: %+v", pusher.pushes)
	}
}
