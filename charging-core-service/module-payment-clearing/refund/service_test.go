package refund

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeGateway struct {
	calls int32
	err   error
}

func (g *fakeGateway) Refund(_ context.Context, _, _, _ string, _, _ int64, _ string) (string, error) {
	atomic.AddInt32(&g.calls, 1)
	if g.err != nil {
		return "", g.err
	}
	return "wx-refund-1", nil
}

func paidPayment(tenantID, id string, cents int64) Payment {
	return Payment{ID: id, TenantID: tenantID, OutTradeNo: "trade-" + id,
		MerchantID: "1900000001", Source: "wallet_topup", AmountCents: cents, Status: "paid"}
}

func TestCumulativeLimitAndStatus(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	gw := &fakeGateway{}
	svc := NewService(st, gw)
	_ = st.SavePayment(ctx, paidPayment("T1", "pay-1", 10000)) // 100.00 CNY

	// 60 + 40 = 100: exactly refundable.
	r1, err := svc.Refund(ctx, Request{PaymentID: "pay-1", TenantID: "T1", AmountCents: 6000, Reason: "resolve"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Refund(ctx, Request{PaymentID: "pay-1", TenantID: "T1", AmountCents: 4000, Reason: "resolve"}); err != nil {
		t.Fatal(err)
	}
	p, _, _ := st.GetPayment(ctx, "T1", "pay-1")
	if p.RefundedCents != 10000 || p.Status != "refunded" {
		t.Fatalf("payment after full refund = %+v", p)
	}
	// One cent over must be rejected without a gateway call.
	_, err = svc.Refund(ctx, Request{PaymentID: "pay-1", TenantID: "T1", AmountCents: 1})
	if !errors.Is(err, ErrPaymentRefunded) {
		t.Fatalf("over-refund error = %v", err)
	}
	if got := atomic.LoadInt32(&gw.calls); got != 2 {
		t.Fatalf("gateway calls = %d, want 2", got)
	}
	if r1.Status != "pending" {
		t.Fatalf("new refund status = %s, want pending", r1.Status)
	}
}

func TestPartialRefundOverLimit(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	_ = st.SavePayment(ctx, paidPayment("T1", "pay-2", 10000))
	svc := NewService(st, &fakeGateway{})
	if _, err := svc.Refund(ctx, Request{PaymentID: "pay-2", TenantID: "T1", AmountCents: 10001}); !errors.Is(err, ErrExceedsRefundable) {
		t.Fatalf("want cumulative-limit error, got %v", err)
	}
}

func TestConcurrentRefundOnlyOneWins(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	_ = st.SavePayment(ctx, paidPayment("T1", "pay-3", 10000))
	svc := NewService(st, &fakeGateway{})

	const n = 8
	var wg sync.WaitGroup
	var okCount, failCount int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := svc.Refund(ctx, Request{PaymentID: "pay-3", TenantID: "T1", AmountCents: 6000})
			if err != nil {
				atomic.AddInt32(&failCount, 1)
			} else {
				atomic.AddInt32(&okCount, 1)
			}
		}()
	}
	wg.Wait()
	if okCount != 1 {
		t.Fatalf("successful refunds = %d, want 1 (failures=%d)", okCount, failCount)
	}
	p, _, _ := st.GetPayment(ctx, "T1", "pay-3")
	if p.RefundedCents != 6000 {
		t.Fatalf("refunded = %d, want 6000", p.RefundedCents)
	}
}

func TestNotifyIdempotentAndMonotonic(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	svc := NewService(st, &fakeGateway{})
	_ = st.SavePayment(ctx, paidPayment("T1", "pay-4", 10000))
	r, _ := svc.Refund(ctx, Request{PaymentID: "pay-4", TenantID: "T1", AmountCents: 3000})

	// Duplicate success callbacks: first wins, later ones ignored.
	if _, err := svc.OnNotify(ctx, "T1", r.OutRefundNo, "success", "wx-1"); err != nil {
		t.Fatal(err)
	}
	got, _, _ := st.GetRefund(ctx, "T1", r.OutRefundNo)
	if got.Status != "success" || got.NotifiedAt == nil {
		t.Fatalf("refund after notify = %+v", got)
	}
	_, _ = svc.OnNotify(ctx, "T1", r.OutRefundNo, "failed", "wx-2")
	got, _, _ = st.GetRefund(ctx, "T1", r.OutRefundNo)
	if got.Status != "success" {
		t.Fatalf("status regressed to %s", got.Status)
	}
}

func TestTenantIsolation(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	_ = st.SavePayment(ctx, paidPayment("T1", "pay-5", 10000))
	svc := NewService(st, &fakeGateway{})
	if _, err := svc.Refund(ctx, Request{PaymentID: "pay-5", TenantID: "T2", AmountCents: 1000}); !errors.Is(err, ErrPaymentNotFound) {
		t.Fatalf("cross-tenant refund = %v, want not-found", err)
	}
}

func TestGatewayFailureLeavesPendingAndRefundable(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	_ = st.SavePayment(ctx, paidPayment("T1", "pay-6", 10000))
	svc := NewService(st, &fakeGateway{err: errors.New("wx down")})
	_, err := svc.Refund(ctx, Request{PaymentID: "pay-6", TenantID: "T1", AmountCents: 1000})
	if !errors.Is(err, ErrGateway) {
		t.Fatalf("want gateway error, got %v", err)
	}
	// The reservation still counted against the payment (record-before-call);
	// a compensator queries WeChat by out_refund_no rather than issuing a new one.
	p, _, _ := st.GetPayment(ctx, "T1", "pay-6")
	if p.RefundedCents != 1000 {
		t.Fatalf("reserved cents = %d, want 1000", p.RefundedCents)
	}
	_ = time.Now()
}
