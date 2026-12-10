package payment

import (
	"context"

	"github.com/RARHeTec/OpenCharge/charging-core-service/module-admin"
	"github.com/RARHeTec/OpenCharge/charging-core-service/module-payment-clearing/refund"
)

// AdminAdapter bridges the refund service to module-admin's neutral ports,
// keeping the dependency direction one-way (admin never imports payment).
type AdminAdapter struct {
	Store   refund.Store
	Service *refund.Service
}

var _ admin.RefundStore = (*AdminAdapter)(nil)
var _ admin.Refunder = (*AdminAdapter)(nil)
var _ admin.OrderRefunder = (*AdminAdapter)(nil)

func (a *AdminAdapter) ListPayments(ctx context.Context, tenantID string) ([]admin.RefundPayment, error) {
	rows, err := a.Store.ListPayments(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]admin.RefundPayment, 0, len(rows))
	for _, p := range rows {
		out = append(out, admin.RefundPayment{ID: p.ID, TenantID: p.TenantID, UserID: p.UserID,
			OutTradeNo: p.OutTradeNo, MerchantID: p.MerchantID, Source: p.Source,
			AmountCents: p.AmountCents, RefundedCents: p.RefundedCents, Status: p.Status})
	}
	return out, nil
}

func (a *AdminAdapter) ListRefunds(ctx context.Context, tenantID, paymentID string) ([]admin.RefundRecord, error) {
	rows, err := a.Store.ListRefunds(ctx, tenantID, paymentID)
	if err != nil {
		return nil, err
	}
	out := make([]admin.RefundRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, admin.RefundRecord{ID: r.ID, PaymentID: r.PaymentID,
			OutRefundNo: r.OutRefundNo, AmountCents: r.AmountCents, Status: r.Status,
			Reason: r.Reason, Operator: r.Operator, TraceID: r.TraceID})
	}
	return out, nil
}

func (a *AdminAdapter) Refund(ctx context.Context, req admin.RefundRequest) (admin.RefundResult, error) {
	res, err := a.Service.Refund(ctx, refund.Request{
		PaymentID: req.PaymentID, TenantID: req.TenantID, AmountCents: req.AmountCents,
		Reason: req.Reason, Operator: req.Operator, OrderID: req.OrderID, TraceID: req.TraceID,
	})
	if err != nil {
		return admin.RefundResult{}, err
	}
	return toAdminResult(res), nil
}

// RefundForOrder finds the user's successful top-up payment and refunds it.
// Q1A: a refund always targets a real WeChat payment; a user with no payment
// (pure wallet credit) gets a clear error rather than a fake refund.
func (a *AdminAdapter) RefundForOrder(ctx context.Context, tenantID, orderID, userID string,
	cents int64, reason, operator string) (admin.RefundResult, error) {
	payments, err := a.Store.ListPayments(ctx, tenantID)
	if err != nil {
		return admin.RefundResult{}, err
	}
	var target *refund.Payment
	for _, p := range payments {
		if p.UserID != userID || p.Status == "refunded" {
			continue
		}
		if p.AmountCents-p.RefundedCents >= cents {
			copy := p
			target = &copy
			break
		}
	}
	if target == nil {
		return admin.RefundResult{}, refund.ErrPaymentNotFound
	}
	res, err := a.Service.Refund(ctx, refund.Request{
		PaymentID: target.ID, TenantID: tenantID, AmountCents: cents,
		Reason: reason, Operator: operator, OrderID: orderID,
	})
	if err != nil {
		return admin.RefundResult{}, err
	}
	return toAdminResult(res), nil
}

func toAdminResult(r refund.Result) admin.RefundResult {
	return admin.RefundResult{OutRefundNo: r.OutRefundNo, PaymentID: r.PaymentID,
		AmountCents: r.AmountCents, RefundedCents: r.RefundedCents,
		Status: r.Status, Replayed: r.Replayed}
}
