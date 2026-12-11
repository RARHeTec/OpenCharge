package customer

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/lock"
	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-common/state"
	admin "github.com/RARHeTec/OpenCharge/charging-core-service/module-admin"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// newWithdrawFixture wires the C-end API with the withdrawal domain so the
// routes are actually mounted (Register only mounts them when the service is
// attached).
func newWithdrawFixture(t *testing.T) (*fixture, *WithdrawService) {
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
	svc := NewWithdrawService(store, store, store, wallets).WithCustomers(store)
	api := NewAPI(store, states, registry, wallets, starter, lock.NewMemoryLocker(),
		DevWeChatProvider{}, Config{Secret: "test-secret"}).WithWithdrawals(svc)
	mux := http.NewServeMux()
	api.Register(mux)
	return &fixture{api: api, store: store, states: states, wallets: wallets,
		starter: starter, mux: mux}, svc
}

func fundWallet(t *testing.T, f *fixture, openID, yuan string) {
	t.Helper()
	if err := f.wallets.Save(context.Background(), storage.Wallet{
		UserID: openID, TenantID: "T1", Principal: money.MustParseYuan(yuan)}); err != nil {
		t.Fatalf("fund wallet: %v", err)
	}
}

// The whole point of the hold: money already handed to a pile is not the
// customer's to withdraw, even though the wallet still shows it.
func TestWithdrawQuoteSubtractsHold(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "100")
	if err := f.store.UpsertHold(ctx, WalletHold{TenantID: "T1", OpenID: openID,
		DeviceID: "55031412782305", GunNo: 1, CardNo: "OCT1000000000001",
		Amount: money.MustParseYuan("30"), CreatedAt: time.Now()}); err != nil {
		t.Fatalf("hold: %v", err)
	}
	q, err := svc.Quote(ctx, "T1", openID)
	if err != nil {
		t.Fatalf("quote: %v", err)
	}
	if q.OnHold != money.MustParseYuan("30") {
		t.Fatalf("onHold = %s, want 30.0000", q.OnHold.String())
	}
	if q.Available != money.MustParseYuan("70") {
		t.Fatalf("available = %s, want 70.0000", q.Available.String())
	}
	if q.BlockedReason == "" {
		t.Fatal("charging must block withdrawal")
	}
	_, err = svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("10")})
	if err != ErrWithdrawCharging {
		t.Fatalf("create during charge = %v, want ErrWithdrawCharging", err)
	}
}

// Freezing is derived from the order status, so cancelling must make the money
// available again without touching the wallet.
func TestWithdrawCancelReleasesFreeze(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "50")

	order, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("20")})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if order.Status != WithdrawPendingReview {
		t.Fatalf("status = %s, want pending_review", order.Status)
	}
	// Second request while one is active must be refused.
	if _, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("5")}); err != ErrWithdrawPending {
		t.Fatalf("second create = %v, want ErrWithdrawPending", err)
	}
	q, _ := svc.Quote(ctx, "T1", openID)
	if q.Available != money.MustParseYuan("30") {
		t.Fatalf("available while frozen = %s, want 30.0000", q.Available.String())
	}

	if _, err := svc.Cancel(ctx, "T1", openID, order.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	q, _ = svc.Quote(ctx, "T1", openID)
	if q.Available != money.MustParseYuan("50") {
		t.Fatalf("available after cancel = %s, want 50.0000", q.Available.String())
	}
	// Cancel twice is a conflict, not a silent success.
	if _, err := svc.Cancel(ctx, "T1", openID, order.ID); err != ErrWithdrawState {
		t.Fatalf("second cancel = %v, want ErrWithdrawState", err)
	}
}

// Turning the review switch off makes requests auto-approve, but they still
// stay frozen until the refund channel settles them.
func TestWithdrawAutoApproveWhenReviewDisabled(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "50")
	st := DefaultWithdrawSettings()
	st.ReviewEnabled = false
	if err := f.store.SaveWithdrawSettings(ctx, "T1", st); err != nil {
		t.Fatalf("settings: %v", err)
	}
	order, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("20")})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if order.Status != WithdrawApproved {
		t.Fatalf("status = %s, want approved", order.Status)
	}
	q, _ := svc.Quote(ctx, "T1", openID)
	if q.Available != money.MustParseYuan("30") {
		t.Fatalf("approved order must stay frozen, available = %s", q.Available.String())
	}
}

// An amount that is not an exact cent would be silently rounded by WeChat.
func TestWithdrawRejectsFractionalCent(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "50")
	_, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("10.0001")})
	if err != ErrInvalidAmount {
		t.Fatalf("fractional cent = %v, want ErrInvalidAmount", err)
	}
}

func TestWithdrawDailyLimitAndCount(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "100")
	st := DefaultWithdrawSettings()
	st.ReviewEnabled = false
	st.DailyLimit = money.MustParseYuan("15")
	st.DailyMaxCount = 1
	_ = f.store.SaveWithdrawSettings(ctx, "T1", st)

	if _, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("20")}); err != ErrWithdrawDailyLimit {
		t.Fatalf("over daily limit = %v, want ErrWithdrawDailyLimit", err)
	}
	if _, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("10")}); err != nil {
		t.Fatalf("first create: %v", err)
	}
	// Same day, second order: the count gate fires before the amount is judged.
	if _, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("1")}); err != ErrWithdrawPending && err != ErrWithdrawDailyCount {
		t.Fatalf("second same-day create = %v, want daily-count/pending refusal", err)
	}
}

// Approving twice must not pay twice: the second CAS finds the row moved.
func TestWithdrawApproveIsSingleShot(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "50")
	order, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("20")})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	approved, err := svc.Approve(ctx, "T1", order.ID, "ops-1", "ok")
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approved.Status != WithdrawApproved {
		t.Fatalf("status = %s, want approved", approved.Status)
	}
	if _, err := svc.Approve(ctx, "T1", order.ID, "ops-2", "again"); err != ErrWithdrawState {
		t.Fatalf("second approve = %v, want ErrWithdrawState", err)
	}
}

// A rejection needs a reason the customer can read.
func TestWithdrawRejectNeedsReason(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "50")
	order, _ := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("20")})
	if _, err := svc.Reject(ctx, "T1", order.ID, "ops", "  "); err != ErrWithdrawNoteNeeded {
		t.Fatalf("empty note = %v, want ErrWithdrawNoteNeeded", err)
	}
	rejected, err := svc.Reject(ctx, "T1", order.ID, "ops", "余额来源不明")
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if rejected.Status != WithdrawRejected || rejected.ReviewNote != "余额来源不明" {
		t.Fatalf("rejected = %+v", rejected)
	}
	q, _ := svc.Quote(ctx, "T1", openID)
	if q.Available != money.MustParseYuan("50") {
		t.Fatalf("available after reject = %s, want 50.0000", q.Available.String())
	}
}

// fakeTopUps stands in for the WeChat payment store.
type fakeTopUps struct{ list []TopUp }

func (f fakeTopUps) ListTopUps(context.Context, string, string) ([]TopUp, error) {
	return f.list, nil
}

// WeChat can only refund what it actually charged: a manually credited balance
// must not look withdrawable.
func TestWithdrawCappedByRefundableTopUps(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "100")
	svc.WithTopUps(fakeTopUps{list: []TopUp{
		{PaymentID: "RC1", AmountCents: 3000, RefundedCents: 1000},
	}})
	q, err := svc.Quote(ctx, "T1", openID)
	if err != nil {
		t.Fatalf("quote: %v", err)
	}
	if !q.RefundCapped || q.Refundable != money.MustParseYuan("20") {
		t.Fatalf("refundable = %s capped=%v, want 20.0000/true", q.Refundable.String(), q.RefundCapped)
	}
	if q.Available != money.MustParseYuan("20") {
		t.Fatalf("available = %s, want 20.0000", q.Available.String())
	}
	if _, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("30")}); err != ErrWithdrawExceeds {
		t.Fatalf("above refundable = %v, want ErrWithdrawExceeds", err)
	}
}

// A balance with no WeChat payment behind it (manual credit) is not refundable
// at all, and the reason must say so instead of "no balance".
func TestWithdrawBlockedWhenNothingRefundable(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "100")
	svc.WithTopUps(fakeTopUps{})
	q, _ := svc.Quote(ctx, "T1", openID)
	if q.CanWithdraw() {
		t.Fatal("manual balance must not be withdrawable")
	}
	if q.BlockedReason == "" || q.Available.Units() != 0 {
		t.Fatalf("blocked=%q available=%s", q.BlockedReason, q.Available.String())
	}
}

// The sweeper is what makes the hold self-healing: an idle gun releases the
// ceiling, a 12h-old hold expires even if the pile never reports again.
func TestHoldSweeperReleasesEndedAndStaleSessions(t *testing.T) {
	f, _ := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	live := WalletHold{TenantID: "T1", OpenID: openID, DeviceID: "55031412782305",
		GunNo: 1, CardNo: "OCT1000000000001", Amount: money.MustParseYuan("10"),
		CreatedAt: time.Now()}
	ended := WalletHold{TenantID: "T1", OpenID: openID, DeviceID: "55031412782305",
		GunNo: 2, CardNo: "OCT1000000000001", Amount: money.MustParseYuan("10"),
		CreatedAt: time.Now()}
	stale := WalletHold{TenantID: "T1", OpenID: openID, DeviceID: "55031412782306",
		GunNo: 1, CardNo: "OCT1000000000001", Amount: money.MustParseYuan("10"),
		CreatedAt: time.Now().Add(-13 * time.Hour)}
	for _, h := range []WalletHold{live, ended, stale} {
		if err := f.store.UpsertHold(ctx, h); err != nil {
			t.Fatalf("hold: %v", err)
		}
	}
	_ = f.states.Update(ctx, state.ConnectorState{DeviceID: "55031412782305",
		GunNo: 1, Status: "charging", LastSeen: time.Now()})
	_ = f.states.Update(ctx, state.ConnectorState{DeviceID: "55031412782305",
		GunNo: 2, Status: "idle", LastSeen: time.Now()})

	f.api.sweepHolds(ctx)

	holds, err := f.store.ListHoldsByUser(ctx, "T1", openID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(holds) != 1 || holds[0].GunNo != 1 || holds[0].DeviceID != "55031412782305" {
		t.Fatalf("holds after sweep = %+v, want only the charging gun 1", holds)
	}
}

// Starting a session must record the ceiling, otherwise the balance handed to
// the pile would still look withdrawable.
func TestStartRecordsHold(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token := auth(t, f, "alice")
	fundWallet(t, f, "openid-dev-alice", "20")
	_ = f.states.Update(ctx, state.ConnectorState{DeviceID: "55031412782305",
		GunNo: 1, Status: "occupied", LastSeen: time.Now()})
	if status, out := f.do(t, http.MethodPost, "/api/c/charge/start", token,
		`{"deviceId":"55031412782305","gunNo":1}`); status != http.StatusOK {
		t.Fatalf("start -> %d %v", status, out)
	}
	holds, err := f.store.ListHoldsByUser(ctx, "T1", "openid-dev-alice")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(holds) != 1 {
		t.Fatalf("holds = %+v, want 1", holds)
	}
	if holds[0].Amount != money.MustParseYuan("20") {
		t.Fatalf("hold amount = %s, want 20.0000", holds[0].Amount.String())
	}
	if holds[0].SessionID == "" {
		t.Fatal("hold must carry the start attempt id for the audit trail")
	}
}

// End-to-end over HTTP: the H5 page only ever sees these routes.
func TestWithdrawHTTPFlow(t *testing.T) {
	f, _ := newWithdrawFixture(t)
	token := auth(t, f, "bob")
	fundWallet(t, f, "openid-dev-bob", "50")

	status, out := f.do(t, http.MethodGet, "/api/c/withdraw/config", token, "")
	if status != http.StatusOK {
		t.Fatalf("config -> %d %v", status, out)
	}
	if out["availableYuan"] != "50.00" {
		t.Fatalf("availableYuan = %v, want 50.00", out["availableYuan"])
	}

	status, out = f.do(t, http.MethodPost, "/api/c/withdraw", token, `{"amount":"20"}`)
	if status != http.StatusOK || out["needReview"] != true {
		t.Fatalf("create -> %d %v", status, out)
	}
	order := out["order"].(map[string]any)
	id, _ := order["id"].(string)
	if id == "" || order["status"] != WithdrawPendingReview {
		t.Fatalf("order = %v", order)
	}

	// A second request while the first is pending is a 409 the page can explain.
	status, out = f.do(t, http.MethodPost, "/api/c/withdraw", token, `{"amount":"10"}`)
	if status != http.StatusConflict || out["code"] != "withdraw_pending" {
		t.Fatalf("second create -> %d %v", status, out)
	}

	status, out = f.do(t, http.MethodGet, "/api/c/withdraw/list", token, "")
	if status != http.StatusOK {
		t.Fatalf("list -> %d %v", status, out)
	}
	if rows := out["data"].([]any); len(rows) != 1 {
		t.Fatalf("list rows = %d, want 1", len(rows))
	}

	status, out = f.do(t, http.MethodPost, "/api/c/withdraw/"+id+"/cancel", token, "")
	if status != http.StatusOK || out["statusText"] != "已撤销" {
		t.Fatalf("cancel -> %d %v", status, out)
	}

	status, out = f.do(t, http.MethodGet, "/api/c/withdraw/config", token, "")
	if out["availableYuan"] != "50.00" {
		t.Fatalf("available after cancel = %v, want 50.00", out["availableYuan"])
	}

	// Over the available balance: explicit 400 with a machine code.
	status, out = f.do(t, http.MethodPost, "/api/c/withdraw", token, `{"amount":"999"}`)
	if status != http.StatusBadRequest || out["code"] != "withdraw_exceeds" {
		t.Fatalf("over balance -> %d %v", status, out)
	}
}

// The admin adapter is the only bridge between module-admin and this domain;
// conflicts must reach the console as 409, not 500.
func TestAdminWithdrawStoreMapsConflicts(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "50")
	order, _ := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("20")})
	store := &AdminWithdrawStore{Svc: svc}

	rows, err := store.ListWithdraws(ctx, "T1", admin.WithdrawQuery{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("list = %v, %v", rows, err)
	}
	if rows[0].AmountYuan != "20.00" || rows[0].StatusText != "待审核" {
		t.Fatalf("view = %+v", rows[0])
	}
	if _, err := store.ApproveWithdraw(ctx, "T1", order.ID, "ops", "ok"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	_, err = store.ApproveWithdraw(ctx, "T1", order.ID, "ops", "ok")
	werr, ok := err.(*admin.WithdrawError)
	if !ok || werr.Status != http.StatusConflict {
		t.Fatalf("second approve = %v, want a 409 WithdrawError", err)
	}
	_, err = store.ApproveWithdraw(ctx, "T1", "WD-missing", "ops", "ok")
	if werr, ok := err.(*admin.WithdrawError); !ok || werr.Status != http.StatusNotFound {
		t.Fatalf("missing order = %v, want a 404 WithdrawError", err)
	}
}
