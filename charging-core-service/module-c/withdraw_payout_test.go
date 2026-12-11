package customer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
)

// --- test doubles -----------------------------------------------------------

type fakeRefunder struct {
	calls []RefundRequest
	// refundNoByPayment lets a test simulate "reserved even though gateway
	// failed" by returning a non-empty number with an error.
	errFor map[string]error
}

func (f *fakeRefunder) Refund(_ context.Context, req RefundRequest) (RefundResult, error) {
	f.calls = append(f.calls, req)
	if err := f.errFor[req.PaymentID]; err != nil {
		// Reservation happened before the gateway call, so OutRefundNo is set.
		return RefundResult{OutRefundNo: "RF-" + req.PaymentID, Status: "pending"}, err
	}
	return RefundResult{OutRefundNo: "RF-" + req.PaymentID, Status: "pending"}, nil
}

type staticTopUps struct{ tops []TopUp }

func (s staticTopUps) ListTopUps(_ context.Context, _, _ string) ([]TopUp, error) {
	return s.tops, nil
}

type fakeStream struct {
	slices map[string][]RefundSlice // withdrawID -> slices
}

func (f *fakeStream) ListRefundsByOrder(_ context.Context, _, orderID string) ([]RefundSlice, error) {
	return f.slices[orderID], nil
}
func (f *fakeStream) SyncRefund(_ context.Context, _, _ string) (string, error) {
	return "pending", nil
}

// --- approval re-check ------------------------------------------------------

// The exact production incident: a 1-yuan withdrawal is filed, then the user
// starts charging. Approving must refuse or the wallet refund would pull back
// money already delivered to the pile as a spending ceiling.
func TestApproveBlockedByChargeStartedAfterSubmit(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "100")

	order, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("10")})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if order.Status != WithdrawPendingReview {
		t.Fatalf("status = %s, want pending_review", order.Status)
	}
	// No hold at submit time. Now the user starts charging on a gun.
	if err := f.store.UpsertHold(ctx, WalletHold{TenantID: "T1", OpenID: openID,
		DeviceID: "D1", GunNo: 1, CardNo: "OCT1000000000001",
		Amount: money.MustParseYuan("100"), CreatedAt: time.Now()}); err != nil {
		t.Fatalf("hold: %v", err)
	}
	_, err = svc.Approve(ctx, "T1", order.ID, "ops", "ok")
	var unsafe *WithdrawUnsafeError
	if !errors.As(err, &unsafe) {
		t.Fatalf("approve = %v, want WithdrawUnsafeError", err)
	}
	got, _, _ := f.store.GetWithdraw(ctx, "T1", order.ID)
	if got.Status != WithdrawPendingReview {
		t.Fatalf("order moved to %s, must stay pending_review", got.Status)
	}
}

// Approval still works when nothing changed — the gate must not be a blanket
// refusal that wedges every withdrawal.
func TestApproveSucceedsWhenSafe(t *testing.T) {
	f, svc := newWithdrawFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "100")
	order, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("10")})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := svc.Approve(ctx, "T1", order.ID, "ops", "ok")
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if got.Status != WithdrawApproved {
		t.Fatalf("status = %s, want approved", got.Status)
	}
}

// --- FIFO payout ------------------------------------------------------------

func TestFifoPayoutSplitsOldestFirst(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	tops := staticTopUps{tops: []TopUp{
		{PaymentID: "P-old", AmountCents: 2000, PaidAt: now.Add(-time.Hour)},
		{PaymentID: "P-new", AmountCents: 2000, PaidAt: now},
	}}
	ref := &fakeRefunder{errFor: map[string]error{}}
	payout := NewFifoPayout(tops, ref)
	o := WithdrawOrder{ID: "WD1", TenantID: "T1", OpenID: "u1",
		Amount: money.MustParseYuan("25"), NetAmount: money.MustParseYuan("25")}
	status, err := payout.Payout(ctx, o)
	if err != nil {
		t.Fatalf("payout: %v", err)
	}
	if status != WithdrawRefunding {
		t.Fatalf("status = %s, want refunding", status)
	}
	if len(ref.calls) != 2 {
		t.Fatalf("refund calls = %d, want 2", len(ref.calls))
	}
	if ref.calls[0].PaymentID != "P-old" || ref.calls[0].AmountCents != 2000 {
		t.Fatalf("first slice = %+v, want P-old 2000", ref.calls[0])
	}
	if ref.calls[1].PaymentID != "P-new" || ref.calls[1].AmountCents != 500 {
		t.Fatalf("second slice = %+v, want P-new 500", ref.calls[1])
	}
	for _, c := range ref.calls {
		if c.OrderID != "WD1" {
			t.Fatalf("order id = %s, want WD1", c.OrderID)
		}
	}
}

func TestFifoPayoutNoRefundableTopUp(t *testing.T) {
	ctx := context.Background()
	ref := &fakeRefunder{errFor: map[string]error{}}
	payout := NewFifoPayout(staticTopUps{}, ref)
	o := WithdrawOrder{ID: "WD1", TenantID: "T1", OpenID: "u1",
		Amount: money.MustParseYuan("10"), NetAmount: money.MustParseYuan("10")}
	if _, err := payout.Payout(ctx, o); !errors.Is(err, ErrPayoutNoRefund) {
		t.Fatalf("payout = %v, want ErrPayoutNoRefund", err)
	}
}

// --- settlement -------------------------------------------------------------

func newSettleFixture(t *testing.T) (*fixture, *WithdrawService, *fakeStream) {
	f, svc := newWithdrawFixture(t)
	stream := &fakeStream{slices: map[string][]RefundSlice{}}
	svc.WithStream(stream)
	return f, svc, stream
}

func TestSettleFromRefundSuccessDebitsWalletOnce(t *testing.T) {
	f, svc, stream := newSettleFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "100")
	order, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("30")})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Simulate the approve -> refunding transitions the payout performs.
	if _, moved, err := f.store.AdvanceWithdraw(ctx, "T1", order.ID,
		WithdrawPendingReview, WithdrawApproved, WithdrawPatch{}); err != nil || !moved {
		t.Fatalf("approve transition: %v %v", moved, err)
	}
	if _, moved, err := f.store.AdvanceWithdraw(ctx, "T1", order.ID,
		WithdrawApproved, WithdrawRefunding, WithdrawPatch{}); err != nil || !moved {
		t.Fatalf("refunding transition: %v %v", moved, err)
	}
	stream.slices[order.ID] = []RefundSlice{{OutRefundNo: "RF1", Status: "success", AmountCents: 3000}}

	got, err := svc.SettleFromRefund(ctx, "T1", order.ID)
	if err != nil {
		t.Fatalf("settle: %v", err)
	}
	if got.Status != WithdrawSucceeded {
		t.Fatalf("status = %s, want succeeded", got.Status)
	}
	w, _, _ := f.wallets.Get(ctx, openID, "T1")
	if w.Principal != money.MustParseYuan("70") {
		t.Fatalf("principal = %s, want 70.0000", w.Principal.String())
	}
	// Duplicate callback must not debit again.
	if _, err := svc.SettleFromRefund(ctx, "T1", order.ID); err != nil {
		t.Fatalf("settle replay: %v", err)
	}
	w, _, _ = f.wallets.Get(ctx, openID, "T1")
	if w.Principal != money.MustParseYuan("70") {
		t.Fatalf("principal after replay = %s, want 70.0000", w.Principal.String())
	}
}

func TestSettleFromRefundFailureKeepsWallet(t *testing.T) {
	f, svc, stream := newSettleFixture(t)
	ctx := context.Background()
	openID := "openid-dev-alice"
	fundWallet(t, f, openID, "100")
	order, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: "T1", OpenID: openID,
		Amount: money.MustParseYuan("30")})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	_, moved, err := f.store.AdvanceWithdraw(ctx, "T1", order.ID,
		WithdrawPendingReview, WithdrawApproved, WithdrawPatch{})
	if err != nil || !moved {
		t.Fatalf("approve transition: %v %v", moved, err)
	}
	_, moved, err = f.store.AdvanceWithdraw(ctx, "T1", order.ID,
		WithdrawApproved, WithdrawRefunding, WithdrawPatch{})
	if err != nil || !moved {
		t.Fatalf("refunding transition: %v %v", moved, err)
	}
	stream.slices[order.ID] = []RefundSlice{{OutRefundNo: "RF1", Status: "failed", AmountCents: 3000}}

	got, err := svc.SettleFromRefund(ctx, "T1", order.ID)
	if err != nil {
		t.Fatalf("settle: %v", err)
	}
	if got.Status != WithdrawFailed {
		t.Fatalf("status = %s, want failed", got.Status)
	}
	w, _, _ := f.wallets.Get(ctx, openID, "T1")
	if w.Principal != money.MustParseYuan("100") {
		t.Fatalf("principal = %s, want 100.0000 (no debit on failure)", w.Principal.String())
	}
	// Failed settlement releases the freeze: the money is withdrawable again.
	q, err := svc.Quote(ctx, "T1", openID)
	if err != nil {
		t.Fatalf("quote: %v", err)
	}
	if !q.Frozen.IsZero() {
		t.Fatalf("frozen = %s, want zero after failure", q.Frozen.String())
	}
}
