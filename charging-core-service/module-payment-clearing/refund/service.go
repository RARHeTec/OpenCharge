package refund

import (
	"context"
	"fmt"
	"time"
)

// Service orchestrates the four refund gates.
type Service struct {
	store Store
	gw    Gateway
	now   func() time.Time
	idGen func() string
}

func NewService(store Store, gw Gateway) *Service {
	return &Service{store: store, gw: gw, now: time.Now, idGen: newID}
}

// Request is a refund instruction. AmountCents is authoritative; callers
// convert with money.Money.ToCents() exactly once at this boundary.
type Request struct {
	PaymentID   string
	TenantID    string
	AmountCents int64
	Reason      string
	Operator    string
	OrderID     string
	TraceID     string
}

// Result describes the financial effect of the request.
type Result struct {
	OutRefundNo   string `json:"outRefundNo"`
	PaymentID     string `json:"paymentId"`
	AmountCents   int64  `json:"amountCents"`
	RefundedCents int64  `json:"refundedCents"`
	Status        string `json:"status"`
	Replayed      bool   `json:"replayed"`
}

// Refund runs gates 1-4:
//  1. amounts are already int64 cents; no float enters anywhere.
//  2. Store.ReserveRefund locks the payment row in one transaction.
//  3. ReserveRefund enforces refunded + amount <= total.
//  4. reserve (record) happens BEFORE the gateway call; a replay returns the
//     existing refund without calling WeChat again.
func (s *Service) Refund(ctx context.Context, req Request) (Result, error) {
	if req.AmountCents <= 0 {
		return Result{}, ErrAmountInvalid
	}
	p, ok, err := s.store.GetPayment(ctx, req.TenantID, req.PaymentID)
	if err != nil {
		return Result{}, err
	}
	if !ok {
		return Result{}, ErrPaymentNotFound
	}
	if p.TenantID != req.TenantID {
		return Result{}, ErrTenantMismatch
	}
	// Gate 3 (cheap pre-check; authoritative check is inside ReserveRefund).
	refundable := p.AmountCents - p.RefundedCents
	if req.AmountCents > refundable {
		if refundable == 0 {
			return Result{}, ErrPaymentRefunded
		}
		return Result{}, ErrExceedsRefundable
	}

	outRefundNo := "RF" + s.idGen()
	r := Refund{
		ID: "refund-" + s.idGen(), TenantID: req.TenantID, PaymentID: p.ID,
		OrderID: req.OrderID, OutRefundNo: outRefundNo, AmountCents: req.AmountCents,
		Status: "pending", Reason: req.Reason, Operator: req.Operator,
		TraceID: req.TraceID, CreatedAt: s.now(),
	}
	// Gate 2 + gate 3 + gate 4 (idempotency key + record-before-call).
	_, created, err := s.store.ReserveRefund(ctx, p, r)
	if err != nil {
		return Result{}, err
	}
	if !created {
		existing, _, _ := s.store.GetRefund(ctx, req.TenantID, outRefundNo)
		return Result{OutRefundNo: outRefundNo, PaymentID: p.ID,
			AmountCents: existing.AmountCents, Status: existing.Status, Replayed: true}, nil
	}

	// Gate 4: the network call runs AFTER the transaction commits, so no long
	// lock is held while waiting for WeChat.
	wxID, err := s.gw.Refund(ctx, req.TenantID, p.OutTradeNo, outRefundNo, req.AmountCents, p.AmountCents, req.Reason)
	if err != nil {
		// Failure leaves the refund pending; a compensator queries by out_refund_no.
		return Result{OutRefundNo: outRefundNo, PaymentID: p.ID,
			AmountCents: req.AmountCents, Status: "pending"}, fmt.Errorf("%w: %v", ErrGateway, err)
	}
	_ = wxID // stored on callback; the immediate response is authoritative status
	return Result{OutRefundNo: outRefundNo, PaymentID: p.ID,
		AmountCents: req.AmountCents, Status: "pending"}, nil
}

// OnNotify applies a WeChat refund callback idempotently. Status is monotonic:
// success is terminal, failed may be retried to pending by a compensator.
func (s *Service) OnNotify(ctx context.Context, tenantID, outRefundNo, status, wxRefundID string) (Result, error) {
	r, ok, err := s.store.GetRefund(ctx, tenantID, outRefundNo)
	if err != nil {
		return Result{}, err
	}
	if !ok {
		return Result{}, fmt.Errorf("refund: unknown out_refund_no %s", outRefundNo)
	}
	if status != "success" && status != "failed" {
		return Result{}, fmt.Errorf("refund: invalid callback status %q", status)
	}
	p, _, _ := s.store.GetPayment(ctx, tenantID, r.PaymentID)
	changed, err := s.store.MarkRefunded(ctx, tenantID, outRefundNo, status, wxRefundID, s.now())
	if err != nil {
		return Result{}, err
	}
	_ = changed // duplicate/terminal callbacks are ignored by the store
	return Result{OutRefundNo: outRefundNo, PaymentID: r.PaymentID,
		AmountCents: r.AmountCents, RefundedCents: p.RefundedCents, Status: status}, nil
}
