package main

import (
	"context"
	"strings"

	payment "github.com/RARHeTec/OpenCharge/charging-core-service/module-payment-clearing"
	"github.com/RARHeTec/OpenCharge/charging-core-service/module-payment-clearing/refund"
	customer "github.com/RARHeTec/OpenCharge/charging-core-service/module-c"
)

// withdrawRefunder adapts refund.Service to the customer.Refunder port. The
// withdrawal id travels as the refund's OrderID so receipts can be traced back
// to the customer request even when a payout spans several top-ups.
type withdrawRefunder struct {
	svc *refund.Service
}

func (a withdrawRefunder) Refund(ctx context.Context, req customer.RefundRequest) (customer.RefundResult, error) {
	res, err := a.svc.Refund(ctx, refund.Request{
		PaymentID:   req.PaymentID,
		TenantID:    req.TenantID,
		AmountCents: req.AmountCents,
		Reason:      req.Reason,
		Operator:    req.Operator,
		OrderID:     req.OrderID,
		TraceID:     req.TraceID,
	})
	return customer.RefundResult{OutRefundNo: res.OutRefundNo, Status: res.Status}, err
}

// withdrawRefundStream adapts refund.Store + the WeChat channel to the
// customer.RefundStream port. Settlement reads refund rows by withdrawal id;
// compensation queries WeChat and persists the terminal state.
type withdrawRefundStream struct {
	store   refund.Store
	channel *payment.Channel
	svc     *refund.Service
}

func (a withdrawRefundStream) ListRefundsByOrder(ctx context.Context, tenantID, orderID string) ([]customer.RefundSlice, error) {
	// Store has no by-order index; list payments for the tenant, then filter
	// each payment's refund rows by OrderID. Volumes here are small (one
	// withdrawal = a handful of slices).
	pays, err := a.store.ListPayments(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]customer.RefundSlice, 0)
	for _, p := range pays {
		rows, err := a.store.ListRefunds(ctx, tenantID, p.ID)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.OrderID == orderID {
				out = append(out, customer.RefundSlice{
					OutRefundNo: r.OutRefundNo, Status: r.Status, AmountCents: r.AmountCents,
				})
			}
		}
	}
	return out, nil
}

func (a withdrawRefundStream) SyncRefund(ctx context.Context, tenantID, outRefundNo string) (string, error) {
	if a.channel == nil {
		return "pending", nil // no merchant wired (dev): stay pending
	}
	cl, ok := a.channel.ClientFor(tenantID)
	if !ok {
		return "pending", nil
	}
	res, err := cl.QueryRefund(ctx, outRefundNo)
	if err != nil {
		return "pending", err
	}
	status := mapRefundStatus(res.Status)
	if (status == "success" || status == "failed") && a.svc != nil {
		// Compensation uses the exact same idempotent transition as a real
		// WeChat callback — no separate "mark settled" code path to drift.
		_, err = a.svc.OnNotify(ctx, tenantID, outRefundNo, status, res.RefundID)
	}
	return status, err
}

// mapRefundStatus mirrors payment.wechatRefundStatus. Kept local because that
// helper is unexported, but the two must stay in sync with WeChat's v3 states.
func mapRefundStatus(s string) string {
	switch strings.ToUpper(s) {
	case "SUCCESS":
		return "success"
	case "CLOSED", "ABNORMAL":
		return "failed"
	default: // PROCESSING
		return "pending"
	}
}
