// Package refund implements WeChat wallet-top-up refunds with the four gates
// from the design (docs/wechat-partial-refund-design.md): cent-denominated
// amounts, a row-locked payment, cumulative-limit check, and idempotent
// record-before-call. Decision Q1A: WeChat is a wallet top-up channel, so a
// refund always targets a specific payment, never a charging order directly.
package refund

import (
	"context"
	"errors"
	"time"
)

// Payment is one WeChat top-up. All money is in cents (Q2): once created, the
// cent is the authoritative amount and is never re-derived from money.Money.
type Payment struct {
	ID              string
	TenantID        string
	UserID          string
	OutTradeNo      string
	WxTransactionID string
	MerchantID      string
	Source          string // wallet_topup | prepay(reserved)
	AmountCents     int64
	RefundedCents   int64
	Status          string // paid | partial_refunded | refunded
	CreatedAt       time.Time
	PaidAt          *time.Time
}

// Refund is one refund attempt, keyed by the server-generated out_refund_no.
type Refund struct {
	ID           string
	TenantID     string
	PaymentID    string
	OrderID      string // optional charging order that triggered the refund
	OutRefundNo  string
	WxRefundID   string
	AmountCents  int64
	Status       string // pending | success | failed
	Reason       string
	Operator     string
	TraceID      string
	CreatedAt    time.Time
	NotifiedAt   *time.Time
}

var (
	ErrPaymentNotFound = errors.New("refund: payment not found")
	ErrAmountInvalid   = errors.New("refund: amount must be positive")
	ErrExceedsRefundable = errors.New("refund: amount exceeds refundable balance")
	ErrPaymentRefunded = errors.New("refund: payment fully refunded")
	ErrTenantMismatch  = errors.New("refund: tenant mismatch")
	ErrDuplicate       = errors.New("refund: duplicate out_refund_no")
	ErrGateway         = errors.New("refund: payment gateway error")
)

// Store persists payments and refunds. ReserveRefund must be atomic: inside
// one transaction it locks the payment row, checks the cumulative limit,
// increments refunded_cents, inserts the pending refund and the idempotency
// key. The memory implementation uses a mutex for the same guarantees.
type Store interface {
	SavePayment(ctx context.Context, p Payment) error
	GetPayment(ctx context.Context, tenantID, id string) (Payment, bool, error)
	GetPaymentByTradeNo(ctx context.Context, tenantID, outTradeNo string) (Payment, bool, error)
	ListPayments(ctx context.Context, tenantID string) ([]Payment, error)

	// ReserveRefund returns (refund, false, nil) when out_refund_no already
	// exists (idempotent replay) and (refund, true, nil) on first creation.
	ReserveRefund(ctx context.Context, p Payment, r Refund) (Refund, bool, error)
	GetRefund(ctx context.Context, tenantID, outRefundNo string) (Refund, bool, error)
	ListRefunds(ctx context.Context, tenantID, paymentID string) ([]Refund, error)
	// MarkRefunded moves a pending refund to success/failed exactly once.
	MarkRefunded(ctx context.Context, tenantID, outRefundNo, status, wxRefundID string, at time.Time) (bool, error)
}

// Gateway is the WeChat refund surface. The real implementation calls WeChat
// Pay v3 with the tenant's own merchant credentials (Q4); tests inject a fake.
type Gateway interface {
	Refund(ctx context.Context, tenantID, outTradeNo, outRefundNo string, refundCents, totalCents int64, reason string) (wxRefundID string, err error)
}
