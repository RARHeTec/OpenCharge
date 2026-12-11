package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeUserStore struct {
	rows         []User
	lastPatch    UserPatch
	lastID       string
	updateErr    error
	lastRecharge UserRecharge
	rechargeErr  error
}

func (f *fakeUserStore) RechargeUser(_ context.Context, tenantID, userID string, r UserRecharge) (RechargeResult, error) {
	f.lastRecharge, f.lastID = r, userID
	if f.rechargeErr != nil {
		return RechargeResult{}, f.rechargeErr
	}
	for i, u := range f.rows {
		if u.TenantID != tenantID || u.ID != userID {
			continue
		}
		// Mirror the real adapter: the balance grows by the credited amount.
		var cents int64
		if r.AmountYuan == "50" {
			cents = 5000
		}
		f.rows[i].BalanceCents += cents
		return RechargeResult{User: f.rows[i], RechargeID: "RCMtest",
			AmountCents: cents, BalanceCents: f.rows[i].BalanceCents, Channel: "manual"}, nil
	}
	return RechargeResult{}, ErrUserNotFound
}

func (f *fakeUserStore) ListUsers(_ context.Context, tenantID string, q UserQuery) ([]User, error) {
	out := make([]User, 0, len(f.rows))
	for _, u := range f.rows {
		if u.TenantID != tenantID {
			continue
		}
		if q.Status != "" && u.Status != q.Status {
			continue
		}
		out = append(out, u)
	}
	return out, nil
}

func (f *fakeUserStore) GetUser(_ context.Context, tenantID, userID string) (User, bool, error) {
	for _, u := range f.rows {
		if u.TenantID == tenantID && u.ID == userID {
			return u, true, nil
		}
	}
	return User{}, false, nil
}

func (f *fakeUserStore) UpdateUser(_ context.Context, tenantID, userID string, p UserPatch) (User, bool, error) {
	f.lastPatch, f.lastID = p, userID
	if f.updateErr != nil {
		return User{}, false, f.updateErr
	}
	for i, u := range f.rows {
		if u.TenantID != tenantID || u.ID != userID {
			continue
		}
		if p.Nickname != nil {
			f.rows[i].Nickname = *p.Nickname
		}
		if p.Status != nil {
			f.rows[i].Status = *p.Status
		}
		return f.rows[i], true, nil
	}
	return User{}, false, nil
}

func newUserFixture(t *testing.T, store UserStore) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	NewAPI(nil, nil).WithUsers(store).Register(mux)
	return mux
}

func call(t *testing.T, mux *http.ServeMux, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func sampleUsers() []User {
	now := time.Now()
	return []User{
		{ID: "openid-a", TenantID: "T1", OpenID: "openid-a", CardNo: "OCT1000000000001",
			Nickname: "用户A", Status: "enabled", BalanceCents: 2000, CreatedAt: now},
		{ID: "openid-b", TenantID: "T1", OpenID: "openid-b", CardNo: "OCT1000000000002",
			Nickname: "用户B", Status: "disabled", StatusReason: "风控冻结", CreatedAt: now},
		{ID: "openid-x", TenantID: "T2", OpenID: "openid-x", Status: "enabled", CreatedAt: now},
	}
}

func TestUserListIsTenantScopedAndFilterable(t *testing.T) {
	mux := newUserFixture(t, &fakeUserStore{rows: sampleUsers()})

	status, out := call(t, mux, http.MethodGet, "/api/admin/users?tenantId=T1", "")
	if status != http.StatusOK {
		t.Fatalf("list -> %d %v", status, out)
	}
	rows, _ := out["data"].([]any)
	if len(rows) != 2 {
		t.Fatalf("tenant T1 leaked %d rows: %v", len(rows), out)
	}

	status, out = call(t, mux, http.MethodGet, "/api/admin/users?tenantId=T1&status=disabled", "")
	rows, _ = out["data"].([]any)
	if status != http.StatusOK || len(rows) != 1 {
		t.Fatalf("status filter -> %d %v", status, out)
	}
	if rows[0].(map[string]any)["id"] != "openid-b" {
		t.Fatalf("wrong row: %v", rows[0])
	}
}

func TestUserDetailNotFound(t *testing.T) {
	mux := newUserFixture(t, &fakeUserStore{rows: sampleUsers()})
	status, out := call(t, mux, http.MethodGet, "/api/admin/users/openid-missing?tenantId=T1", "")
	if status != http.StatusNotFound {
		t.Fatalf("missing user -> %d %v", status, out)
	}
	// Another tenant's id must look missing, not forbidden-but-existing.
	status, _ = call(t, mux, http.MethodGet, "/api/admin/users/openid-x?tenantId=T1", "")
	if status != http.StatusNotFound {
		t.Fatalf("cross-tenant read -> %d", status)
	}
}

func TestUserPatchValidation(t *testing.T) {
	store := &fakeUserStore{rows: sampleUsers()}
	mux := newUserFixture(t, store)

	cases := []struct{ name, body string }{
		{"unknown status", `{"status":"frozen","operator":"ops"}`},
		{"missing operator", `{"remark":"x"}`},
		{"nickname too long", `{"nickname":"` + strings.Repeat("长", 40) + `","operator":"ops"}`},
		{"bad json", `{`},
	}
	for _, c := range cases {
		status, out := call(t, mux, http.MethodPatch, "/api/admin/users/openid-a?tenantId=T1", c.body)
		if status != http.StatusBadRequest {
			t.Errorf("%s -> %d %v, want 400", c.name, status, out)
		}
	}
}

func TestUserDisablePersistsOperator(t *testing.T) {
	store := &fakeUserStore{rows: sampleUsers()}
	mux := newUserFixture(t, store)

	status, out := call(t, mux, http.MethodPatch, "/api/admin/users/openid-a?tenantId=T1",
		`{"status":"disabled","statusReason":" 欠费停机 ","operator":" ops "}`)
	if status != http.StatusOK {
		t.Fatalf("disable -> %d %v", status, out)
	}
	if out["status"] != "disabled" {
		t.Fatalf("response not disabled: %v", out)
	}
	if store.lastID != "openid-a" || store.lastPatch.Operator != "ops" {
		t.Fatalf("store saw id=%s patch=%+v", store.lastID, store.lastPatch)
	}
	if store.lastPatch.StatusReason == nil || *store.lastPatch.StatusReason != "欠费停机" {
		t.Fatalf("reason not trimmed/passed: %+v", store.lastPatch.StatusReason)
	}

	// A remark-only edit must not carry a status, so it can never re-enable.
	status, _ = call(t, mux, http.MethodPatch, "/api/admin/users/openid-b?tenantId=T1",
		`{"remark":"已联系","operator":"ops"}`)
	if status != http.StatusOK {
		t.Fatalf("remark edit -> %d", status)
	}
	if store.lastPatch.Status != nil {
		t.Fatalf("remark edit leaked status: %+v", store.lastPatch.Status)
	}
}

func TestUserRoutesWithoutStoreReturnEmpty(t *testing.T) {
	mux := http.NewServeMux()
	NewAPI(nil, nil).Register(mux)
	status, out := call(t, mux, http.MethodGet, "/api/admin/users?tenantId=T1", "")
	if status != http.StatusOK {
		t.Fatalf("no store list -> %d %v", status, out)
	}
	if rows, _ := out["data"].([]any); len(rows) != 0 {
		t.Fatalf("expected empty list, got %v", rows)
	}
}

func TestUserRechargeValidation(t *testing.T) {
	store := &fakeUserStore{rows: sampleUsers()}
	mux := newUserFixture(t, store)

	cases := []struct{ name, body string }{
		{"missing amount", `{"reason":"补差","operator":"ops"}`},
		{"zero amount", `{"amount":"0","reason":"补差","operator":"ops"}`},
		{"negative amount", `{"amount":"-5","reason":"补差","operator":"ops"}`},
		{"not a number", `{"amount":"abc","reason":"补差","operator":"ops"}`},
		// 4 decimals are legal for a tariff, not for cash.
		{"sub-cent amount", `{"amount":"12.345","reason":"补差","operator":"ops"}`},
		{"over the ceiling", `{"amount":"10000.01","reason":"补差","operator":"ops"}`},
		{"missing reason", `{"amount":"50","operator":"ops"}`},
		{"missing operator", `{"amount":"50","reason":"补差"}`},
	}
	for _, c := range cases {
		status, out := call(t, mux, http.MethodPost, "/api/admin/users/openid-a/recharge?tenantId=T1", c.body)
		if status != http.StatusBadRequest {
			t.Errorf("%s -> %d %v, want 400", c.name, status, out)
		}
	}
	if store.lastRecharge.AmountYuan != "" {
		t.Fatalf("a rejected request reached the store: %+v", store.lastRecharge)
	}
}

func TestUserRechargeCreditsAndReportsBalance(t *testing.T) {
	store := &fakeUserStore{rows: sampleUsers()}
	mux := newUserFixture(t, store)

	status, out := call(t, mux, http.MethodPost, "/api/admin/users/openid-a/recharge?tenantId=T1",
		`{"amount":"50","reason":" 投诉补偿 ","operator":" ops ","requestId":"req-1"}`)
	if status != http.StatusOK {
		t.Fatalf("recharge -> %d %v", status, out)
	}
	if out["amountCents"] != float64(5000) || out["balanceCents"] != float64(7000) {
		t.Fatalf("money fields wrong: %v", out)
	}
	if store.lastID != "openid-a" {
		t.Fatalf("store saw id %q", store.lastID)
	}
	// Trimmed at the boundary, so the audit row stores a clean reason/operator.
	if store.lastRecharge.Reason != "投诉补偿" || store.lastRecharge.Operator != "ops" {
		t.Fatalf("store saw %+v", store.lastRecharge)
	}
	if store.lastRecharge.RequestID != "req-1" {
		t.Fatalf("request id lost: %+v", store.lastRecharge)
	}
}

func TestUserRechargeUnknownUserAndMethod(t *testing.T) {
	store := &fakeUserStore{rows: sampleUsers()}
	mux := newUserFixture(t, store)

	status, out := call(t, mux, http.MethodPost, "/api/admin/users/openid-missing/recharge?tenantId=T1",
		`{"amount":"50","reason":"补差","operator":"ops"}`)
	if status != http.StatusNotFound {
		t.Fatalf("missing user -> %d %v", status, out)
	}
	// Another tenant's customer must look missing, not merely forbidden.
	status, _ = call(t, mux, http.MethodPost, "/api/admin/users/openid-x/recharge?tenantId=T1",
		`{"amount":"50","reason":"补差","operator":"ops"}`)
	if status != http.StatusNotFound {
		t.Fatalf("cross-tenant recharge -> %d", status)
	}
	status, _ = call(t, mux, http.MethodGet, "/api/admin/users/openid-a/recharge?tenantId=T1", "")
	if status != http.StatusMethodNotAllowed {
		t.Fatalf("GET recharge -> %d, want 405", status)
	}
}

func TestUserRechargeWithoutStoreIs404(t *testing.T) {
	mux := http.NewServeMux()
	NewAPI(nil, nil).Register(mux)
	status, _ := call(t, mux, http.MethodPost, "/api/admin/users/openid-a/recharge?tenantId=T1",
		`{"amount":"50","reason":"补差","operator":"ops"}`)
	if status != http.StatusNotFound {
		t.Fatalf("no store -> %d, want 404", status)
	}
}
