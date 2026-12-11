package customer

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-common/state"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

func ptr[T any](v T) *T { return &v }

// disable flips an existing customer to disabled the way the admin console
// does, so the tests exercise the same store path as production.
func disable(t *testing.T, f *fixture, openID string) Customer {
	t.Helper()
	c, ok, err := f.store.Update(context.Background(), "T1", openID, UserPatch{
		Status:       ptr(CustomerDisabled),
		StatusReason: ptr("风控冻结"),
		Operator:     "ops",
	})
	if err != nil || !ok {
		t.Fatalf("disable %s: ok=%t err=%v", openID, ok, err)
	}
	return c
}

func TestDisabledAccountCannotAuthorize(t *testing.T) {
	f := newFixture(t)
	_ = auth(t, f, "yuri") // first login creates the profile
	disable(t, f, "openid-dev-yuri")

	status, out := f.do(t, http.MethodPost, "/api/c/auth/wechat", "",
		`{"code":"yuri","tenantId":"T1"}`)
	if status != http.StatusForbidden || out["code"] != "user_disabled" {
		t.Fatalf("disabled login -> %d %v, want 403 user_disabled", status, out)
	}
	if out["error"] == "" {
		t.Fatal("disabled login returned no operator-facing message")
	}
}

func TestDisabledAccountCannotStartOrRecharge(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token := auth(t, f, "zoe")
	// Fund the wallet and plug the gun: everything except the account state is
	// ready, so a successful call would prove the status check is missing.
	_ = f.wallets.Save(ctx, storage.Wallet{UserID: "openid-dev-zoe", TenantID: "T1",
		Principal: money.MustParseYuan("20")})
	_ = f.states.Update(ctx, state.ConnectorState{DeviceID: "55031412782305",
		GunNo: 1, Status: "occupied", LastSeen: time.Now()})

	disable(t, f, "openid-dev-zoe")

	status, out := f.do(t, http.MethodPost, "/api/c/charge/start", token,
		`{"deviceId":"55031412782305","gunNo":1}`)
	if status != http.StatusForbidden || out["code"] != "user_disabled" {
		t.Fatalf("disabled start -> %d %v", status, out)
	}
	if f.starter.calls != 0 {
		t.Fatal("0x34 downlink sent for a disabled account")
	}

	status, out = f.do(t, http.MethodPost, "/api/c/recharge", token, `{"amount":"20"}`)
	if status != http.StatusForbidden || out["code"] != "user_disabled" {
		t.Fatalf("disabled recharge -> %d %v", status, out)
	}

	status, out = f.do(t, http.MethodPut, "/api/c/user/settings", token,
		`{"cardStartEnabled":true}`)
	if status != http.StatusForbidden || out["code"] != "user_disabled" {
		t.Fatalf("disabled settings write -> %d %v", status, out)
	}

	// Reading the profile stays allowed: the page can still explain the state.
	status, out = f.do(t, http.MethodGet, "/api/c/user/settings", token, "")
	if status != http.StatusOK {
		t.Fatalf("disabled read -> %d %v", status, out)
	}
}

func TestReenabledAccountResumes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	_ = auth(t, f, "xena")
	disable(t, f, "openid-dev-xena")

	c, ok, err := f.store.Update(ctx, "T1", "openid-dev-xena", UserPatch{
		Status: ptr(CustomerEnabled), Operator: "ops"})
	if err != nil || !ok {
		t.Fatalf("reenable: ok=%t err=%v", ok, err)
	}
	if c.Status != CustomerEnabled || c.StatusReason != "" {
		t.Fatalf("reenabled row keeps stale state: %+v", c)
	}
	if _, out := f.do(t, http.MethodPost, "/api/c/auth/wechat", "",
		`{"code":"xena","tenantId":"T1"}`); out["ok"] != true {
		t.Fatalf("reenabled login rejected: %v", out)
	}
}

func TestCustomerListFilters(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	_ = auth(t, f, "amy")
	_ = auth(t, f, "ben")
	disable(t, f, "openid-dev-ben")

	all, err := f.store.List(ctx, "T1", ListFilter{})
	if err != nil || len(all) != 2 {
		t.Fatalf("list all = %d (%v), want 2", len(all), err)
	}
	off, err := f.store.List(ctx, "T1", ListFilter{Status: CustomerDisabled})
	if err != nil || len(off) != 1 || off[0].OpenID != "openid-dev-ben" {
		t.Fatalf("disabled filter = %+v (%v)", off, err)
	}
	byName, err := f.store.List(ctx, "T1", ListFilter{Keyword: "ben"})
	if err != nil || len(byName) != 1 {
		t.Fatalf("keyword filter = %+v (%v)", byName, err)
	}
	if _, err := f.store.List(ctx, "T1", ListFilter{Status: "bogus"}); err != ErrInvalidStatus {
		t.Fatalf("unknown status accepted: %v", err)
	}
}

func TestUpdateRejectsUnknownStatus(t *testing.T) {
	f := newFixture(t)
	_ = auth(t, f, "carl")
	_, ok, err := f.store.Update(context.Background(), "T1", "openid-dev-carl",
		UserPatch{Status: ptr("frozen"), Operator: "ops"})
	if err != ErrInvalidStatus || ok {
		t.Fatalf("unknown status accepted: ok=%t err=%v", ok, err)
	}
}
