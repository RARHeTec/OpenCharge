package customer

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/lock"
	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-common/state"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

type fakeStarter struct {
	calls int
	last  struct {
		device string
		gun    byte
		card   string
	}
	err error
}

func (f *fakeStarter) RemoteStart(deviceID string, gun byte, logicalCard, _ []byte, _ uint32) error {
	f.calls++
	f.last.device, f.last.gun, f.last.card = deviceID, gun, string(logicalCard)
	return f.err
}

type fixture struct {
	api     *API
	store   *MemoryStore
	states  state.Store
	wallets storage.WalletStore
	starter *fakeStarter
	mux     *http.ServeMux
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	store := NewMemoryStore()
	states := state.NewMemoryStore()
	wallets := storage.NewMemoryWalletStore()
	registry := storage.NewMemoryRegistryStore()
	starter := &fakeStarter{}
	_ = registry.SaveStation(ctx, storage.Station{ID: "S1", TenantID: "T1", Name: "演示场站"})
	_ = registry.SaveDevice(ctx, storage.Device{DeviceID: "55031412782305", TenantID: "T1",
		StationID: "S1", GunCount: 2})
	api := NewAPI(store, states, registry, wallets, starter, lock.NewMemoryLocker(),
		DevWeChatProvider{}, Config{Secret: "test-secret"})
	mux := http.NewServeMux()
	api.Register(mux)
	return &fixture{api: api, store: store, states: states, wallets: wallets, starter: starter, mux: mux}
}

func (f *fixture) do(t *testing.T, method, path, token, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s bad json: %s (%d)", method, path, rec.Body.String(), rec.Code)
	}
	return rec.Code, out
}

func auth(t *testing.T, f *fixture, code string) string {
	t.Helper()
	status, out := f.do(t, http.MethodPost, "/api/c/auth/wechat", "",
		`{"code":"`+code+`","tenantId":"T1"}`)
	if status != http.StatusOK {
		t.Fatalf("auth status %d: %v", status, out)
	}
	return out["token"].(string)
}

func TestAuthCreatesCardOnce(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "alice")
	if token == "" {
		t.Fatal("empty token")
	}
	first, ok, _ := f.store.FindByOpenID(context.Background(), "T1", "openid-dev-alice")
	if !ok || !strings.HasPrefix(first.CardNo, "OCT1") || len(first.CardNo) != 2+2+12 {
		t.Fatalf("card = %+v", first)
	}
	_ = auth(t, f, "alice")
	users := []Customer{}
	f.store.mu.Lock()
	for _, c := range f.store.users {
		users = append(users, c)
	}
	f.store.mu.Unlock()
	if len(users) != 1 {
		t.Fatalf("re-auth created %d customers", len(users))
	}
}

func TestSessionTamperRejected(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "bob")
	broken := token[:len(token)-2] + "xx"
	status, out := f.do(t, http.MethodGet, "/api/c/user/settings", broken, "")
	if status != http.StatusUnauthorized || out["ok"] != false {
		t.Fatalf("tampered token accepted: %d %v", status, out)
	}
}

func TestConnectorStages(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "carol")
	cases := []struct {
		status string
		want   string
		plug   bool
	}{
		{"idle", "unplug", false},
		{"occupied", "plugged", true},
		{"charging", "charging", false},
		{"faulted", "faulted", false},
		{"offline", "offline", false},
	}
	for _, c := range cases {
		err := f.states.Update(context.Background(), state.ConnectorState{
			DeviceID: "55031412782305", GunNo: 1, Status: c.status, LastSeen: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		status, out := f.do(t, http.MethodGet,
			"/api/c/connector?deviceId=55031412782305&gunNo=1", token, "")
		if status != http.StatusOK || out["stage"] != c.want || out["plugged"] != c.plug {
			t.Fatalf("%s -> %d %v", c.status, status, out)
		}
	}
}

func TestRechargeNotifyIsIdempotent(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "dave")
	status, out := f.do(t, http.MethodPost, "/api/c/recharge", token, `{"amount":"20"}`)
	if status != http.StatusOK {
		t.Fatalf("recharge %d %v", status, out)
	}
	orderID, payToken := out["orderId"].(string), out["payToken"].(string)
	callback := `{"orderId":"` + orderID + `","payToken":"` + payToken + `"}`
	for i := 0; i < 2; i++ {
		status, out = f.do(t, http.MethodPost, "/api/c/recharge/notify", token, callback)
		if status != http.StatusOK || out["balance"] != "20.00" {
			t.Fatalf("notify #%d -> %d %v", i+1, status, out)
		}
	}
	_, out = f.do(t, http.MethodGet, "/api/c/user/settings", token, "")
	if out["balance"] != "20.0000" {
		t.Fatalf("balance double credited: %v", out)
	}
	status, out = f.do(t, http.MethodPost, "/api/c/recharge/notify", token,
		`{"orderId":"`+orderID+`","payToken":"bad"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("bad pay token accepted: %d %v", status, out)
	}
}

func TestRechargeAmountBounds(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "erin")
	for _, amount := range []string{"9.99", "500.01", "abc", "0"} {
		status, _ := f.do(t, http.MethodPost, "/api/c/recharge", token, `{"amount":"`+amount+`"}`)
		if status != http.StatusBadRequest {
			t.Errorf("amount %s accepted with %d", amount, status)
		}
	}
	for _, amount := range []string{"10", "500"} {
		status, out := f.do(t, http.MethodPost, "/api/c/recharge", token, `{"amount":"`+amount+`"}`)
		if status != http.StatusOK {
			t.Errorf("amount %s rejected: %d %v", amount, status, out)
		}
	}
}

func TestStartChecksAndLock(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "frank")
	start := `{"deviceId":"55031412782305","gunNo":1}`
	_ = f.states.Update(context.Background(), state.ConnectorState{
		DeviceID: "55031412782305", GunNo: 1, Status: "occupied", LastSeen: time.Now()})
	status, out := f.do(t, http.MethodPost, "/api/c/charge/start", token, start)
	if status != http.StatusBadRequest || out["code"] != "insufficient" {
		t.Fatalf("empty wallet accepted: %d %v", status, out)
	}

	_ = f.wallets.Save(context.Background(), storage.Wallet{UserID: "openid-dev-frank",
		TenantID: "T1", Principal: money.MustParseYuan("20")})
	_ = f.states.Update(context.Background(), state.ConnectorState{
		DeviceID: "55031412782305", GunNo: 1, Status: "idle", LastSeen: time.Now()})
	status, out = f.do(t, http.MethodPost, "/api/c/charge/start", token, start)
	if status != http.StatusBadRequest || out["code"] != "unplug" {
		t.Fatalf("unplug accepted: %d %v", status, out)
	}

	_ = f.states.Update(context.Background(), state.ConnectorState{
		DeviceID: "55031412782305", GunNo: 1, Status: "occupied", LastSeen: time.Now()})
	status, out = f.do(t, http.MethodPost, "/api/c/charge/start", token, start)
	if status != http.StatusOK || out["status"] != "starting" {
		t.Fatalf("start failed: %d %v", status, out)
	}
	if f.starter.calls != 1 || f.starter.last.device != "55031412782305" || f.starter.last.gun != 1 {
		t.Fatalf("starter = %+v", f.starter)
	}
	if !strings.HasPrefix(f.starter.last.card, "OCT1") {
		t.Fatalf("logical card = %s", f.starter.last.card)
	}
}

func TestSettingsToggle(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "grace")
	status, out := f.do(t, http.MethodPut, "/api/c/user/settings", token, `{"cardStartEnabled":true}`)
	if status != http.StatusOK || out["cardStartEnabled"] != true {
		t.Fatalf("toggle on: %d %v", status, out)
	}
	status, out = f.do(t, http.MethodGet, "/api/c/user/settings", token, "")
	if status != http.StatusOK || out["cardStartEnabled"] != true {
		t.Fatalf("toggle persisted: %d %v", status, out)
	}
	// The H5 page needs the server-side threshold to decide between
	// "start with balance" and "top up first". Defaults to ¥1 = 100 cents.
	if out["minStartCents"] != float64(100) {
		t.Fatalf("minStartCents = %v", out["minStartCents"])
	}
}

func TestCardNumberPadding(t *testing.T) {
	if got := cardNumber("T1", 7); got != "OCT1000000000007" {
		t.Fatalf("card = %s", got)
	}
	if !bytes.Equal([]byte(cardNumber("T1", 7))[:2], []byte("OC")) {
		t.Fatal("card prefix")
	}
}

// A gun with no state record at all must read as offline. Reporting "idle"
// used to tell users to plug into a device that was not even reachable.
func TestConnectorWithoutStateIsOffline(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "iris")
	status, out := f.do(t, http.MethodGet,
		"/api/c/connector?deviceId=55031412782305&gunNo=2", token, "")
	if status != http.StatusOK {
		t.Fatalf("connector status %d: %v", status, out)
	}
	if out["status"] != "offline" || out["stage"] != "offline" ||
		out["plugged"] != false || out["canStart"] != false {
		t.Fatalf("no state -> %v, want offline/unplug-able", out)
	}
}

func TestStartLockConflict(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "helen")
	_ = f.states.Update(context.Background(), state.ConnectorState{
		DeviceID: "55031412782305", GunNo: 1, Status: "occupied", LastSeen: time.Now()})
	_ = f.wallets.Save(context.Background(), storage.Wallet{UserID: "openid-dev-helen",
		TenantID: "T1", Principal: money.MustParseYuan("20")})
	// Occupy the same connector from another actor with a different token.
	acquired, err := f.api.locker.Acquire(context.Background(), "55031412782305", 1, "other", 30*time.Second)
	if err != nil || !acquired {
		t.Fatalf("pre-lock: %v %t", err, acquired)
	}
	status, out := f.do(t, http.MethodPost, "/api/c/charge/start", token,
		`{"deviceId":"55031412782305","gunNo":1}`)
	if status != http.StatusConflict || out["code"] != "busy" {
		t.Fatalf("lock conflict not reported: %d %v", status, out)
	}
	if f.starter.calls != 0 {
		t.Fatal("downlink sent while lock held by another actor")
	}
}
