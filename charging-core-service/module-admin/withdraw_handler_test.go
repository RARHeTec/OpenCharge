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

// fakeWithdraws is a hand-written port implementation: the admin layer must be
// testable without pulling in the customer module's storage.
type fakeWithdraws struct {
	rows      []WithdrawView
	policy    WithdrawPolicy
	approveOK bool
	lastNote  string
}

func (f *fakeWithdraws) ListWithdraws(context.Context, string, WithdrawQuery) ([]WithdrawView, error) {
	return f.rows, nil
}

func (f *fakeWithdraws) GetWithdraw(_ context.Context, _, id string) (WithdrawView, bool, error) {
	for _, r := range f.rows {
		if r.ID == id {
			return r, true, nil
		}
	}
	return WithdrawView{}, false, nil
}

func (f *fakeWithdraws) ApproveWithdraw(_ context.Context, _, id, _, note string) (WithdrawView, error) {
	if !f.approveOK {
		return WithdrawView{}, &WithdrawError{Status: http.StatusConflict, Message: "already approved"}
	}
	f.approveOK = false
	f.lastNote = note
	v := f.rows[0]
	v.Status, v.StatusText = "approved", "已通过，待退款"
	return v, nil
}

func (f *fakeWithdraws) RejectWithdraw(_ context.Context, _, _, _, note string) (WithdrawView, error) {
	if strings.TrimSpace(note) == "" {
		return WithdrawView{}, &WithdrawError{Status: http.StatusBadRequest, Message: "reason required"}
	}
	v := f.rows[0]
	v.Status, v.StatusText = "rejected", "已拒绝"
	return v, nil
}

func (f *fakeWithdraws) WithdrawQuote(context.Context, string, string) (WithdrawQuoteView, error) {
	return WithdrawQuoteView{PrincipalYuan: "50.00", AvailableYuan: "30.00", OnHoldYuan: "20.00"}, nil
}

func (f *fakeWithdraws) WithdrawTopUps(context.Context, string, string) ([]WithdrawTopUpView, error) {
	return []WithdrawTopUpView{{PaymentID: "RC1", AmountCents: 5000, RefundableCents: 5000}}, nil
}

func (f *fakeWithdraws) WithdrawPolicy(context.Context, string) (WithdrawPolicy, error) {
	return f.policy, nil
}

func (f *fakeWithdraws) SaveWithdrawPolicy(_ context.Context, _ string, p WithdrawPolicyPatch) (WithdrawPolicy, error) {
	if p.ReviewEnabled != nil {
		f.policy.ReviewEnabled = *p.ReviewEnabled
	}
	if p.DailyLimitYuan != nil {
		f.policy.DailyLimitYuan = *p.DailyLimitYuan
	}
	return f.policy, nil
}

func newWithdrawMux(t *testing.T, store WithdrawStore) *http.ServeMux {
	t.Helper()
	api := NewAPI(nil, nil).WithWithdraws(store)
	mux := http.NewServeMux()
	api.Register(mux)
	return mux
}

func doWithdraw(t *testing.T, mux *http.ServeMux, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestAdminWithdrawListAndDetail(t *testing.T) {
	store := &fakeWithdraws{rows: []WithdrawView{{
		ID: "WD1", OpenID: "o1", CardNo: "OCT1", Nickname: "张三",
		AmountYuan: "20.00", FeeYuan: "0.00", NetAmountYuan: "20.00",
		Status: "pending_review", StatusText: "待审核", CreatedAt: time.Now(),
	}}}
	mux := newWithdrawMux(t, store)

	status, out := doWithdraw(t, mux, http.MethodGet, "/api/admin/withdraws?tenantId=T1", "")
	if status != http.StatusOK {
		t.Fatalf("list -> %d %v", status, out)
	}
	if rows := out["data"].([]any); len(rows) != 1 {
		t.Fatalf("rows = %v", out["data"])
	}

	status, out = doWithdraw(t, mux, http.MethodGet, "/api/admin/withdraws/WD1?tenantId=T1", "")
	if status != http.StatusOK {
		t.Fatalf("detail -> %d %v", status, out)
	}
	if out["quote"] == nil || out["topUps"] == nil {
		t.Fatalf("detail must carry the quote and refundable top-ups: %v", out)
	}
}

// Approving twice must surface as 409 so the console can say "already handled"
// instead of pretending the second click worked.
func TestAdminWithdrawApproveConflict(t *testing.T) {
	store := &fakeWithdraws{approveOK: true, rows: []WithdrawView{{ID: "WD1"}}}
	mux := newWithdrawMux(t, store)

	status, out := doWithdraw(t, mux, http.MethodPost, "/api/admin/withdraws/WD1/approve",
		`{"operator":"ops","note":"ok"}`)
	if status != http.StatusOK || out["ok"] != true {
		t.Fatalf("approve -> %d %v", status, out)
	}
	status, out = doWithdraw(t, mux, http.MethodPost, "/api/admin/withdraws/WD1/approve",
		`{"operator":"ops"}`)
	if status != http.StatusConflict {
		t.Fatalf("second approve -> %d %v, want 409", status, out)
	}
	// Operator is mandatory: an unattributed approval is useless in an audit.
	status, _ = doWithdraw(t, mux, http.MethodPost, "/api/admin/withdraws/WD1/approve", `{}`)
	if status != http.StatusBadRequest {
		t.Fatalf("missing operator -> %d, want 400", status)
	}
}

func TestAdminWithdrawRejectRequiresNote(t *testing.T) {
	store := &fakeWithdraws{rows: []WithdrawView{{ID: "WD1"}}}
	mux := newWithdrawMux(t, store)
	status, _ := doWithdraw(t, mux, http.MethodPost, "/api/admin/withdraws/WD1/reject",
		`{"operator":"ops"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("empty note -> %d, want 400", status)
	}
	status, out := doWithdraw(t, mux, http.MethodPost, "/api/admin/withdraws/WD1/reject",
		`{"operator":"ops","note":"余额来源不明"}`)
	if status != http.StatusOK || out["statusText"] != "已拒绝" {
		t.Fatalf("reject -> %d %v", status, out)
	}
}

// The policy is patched, not replaced: flipping the review switch must not
// reset the daily limit.
func TestAdminWithdrawSettingsPatch(t *testing.T) {
	store := &fakeWithdraws{policy: WithdrawPolicy{Enabled: true, ReviewEnabled: true,
		DailyLimitYuan: "500.00", DailyMaxCount: 3, MinYuan: "1.00"}}
	mux := newWithdrawMux(t, store)

	status, out := doWithdraw(t, mux, http.MethodGet, "/api/admin/settings/withdraw?tenantId=T1", "")
	if status != http.StatusOK {
		t.Fatalf("get -> %d %v", status, out)
	}
	status, out = doWithdraw(t, mux, http.MethodPut, "/api/admin/settings/withdraw?tenantId=T1",
		`{"reviewEnabled":false}`)
	if status != http.StatusOK {
		t.Fatalf("put -> %d %v", status, out)
	}
	settings := out["settings"].(map[string]any)
	if settings["reviewEnabled"] != false || settings["dailyLimitYuan"] != "500.00" {
		t.Fatalf("patch lost fields: %v", settings)
	}
}
