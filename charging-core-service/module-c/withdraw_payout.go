package customer

import (
	"context"
	"errors"
	"log"
	"time"

)

// Refunder is the narrow slice of the refund module the payout needs. Keeping
// it as a port (instead of importing refund) preserves the one-way dependency:
// the gateway wires refund.Service in through an adapter.
type Refunder interface {
	Refund(ctx context.Context, req RefundRequest) (RefundResult, error)
}

// RefundRequest mirrors refund.Request without leaking its type into module-c.
// PaymentID is the original top-up payment; OrderID carries the withdrawal id
// so a refund receipt can be traced back to the customer's request.
type RefundRequest struct {
	TenantID    string
	PaymentID   string
	OrderID     string
	AmountCents int64
	Reason      string
	Operator    string
	TraceID     string
}

// RefundResult is intentionally small. OutRefundNo is non-empty whenever the
// refund was reserved, even if the subsequent WeChat call failed — that is how
// Payout tells "already committed, let compensation query it" apart from a
// refusal that left no row behind.
type RefundResult struct {
	OutRefundNo string
	Status      string
}

// RefundSlice is one refund row tied to a withdrawal.
type RefundSlice struct {
	OutRefundNo string
	Status      string // pending | success | failed
	AmountCents int64
}

// RefundStream is the read/query surface used by settlement and compensation.
// The gateway adapter implements it over refund.Store + the WeChat client.
type RefundStream interface {
	// ListRefundsByOrder returns every refund row whose OrderID is the
	// withdrawal id, regardless of which top-up payment it drew from.
	ListRefundsByOrder(ctx context.Context, tenantID, orderID string) ([]RefundSlice, error)
	// SyncRefund queries WeChat for one out_refund_no, persists a terminal
	// result and returns the new status (pending stays pending).
	SyncRefund(ctx context.Context, tenantID, outRefundNo string) (status string, err error)
}

var (
	// ErrPayoutNoRefund means not a single slice could be reserved. The order
	// stays approved (not refunding) so an operator can retry the payout.
	ErrPayoutNoRefund = errors.New("customer: no refundable top-up for this withdrawal")
	// ErrNoRefundStream means a refund callback arrived but no stream was wired.
	ErrNoRefundStream = errors.New("customer: refund stream is not configured")
)

// WithdrawUnsafeError carries a human-readable reason an approver must see:
// the balance moved between submission and review (typically a charge started
// after the withdrawal was filed — the exact loss scenario in the design).
type WithdrawUnsafeError struct {
	Reason string
}

func (e *WithdrawUnsafeError) Error() string {
	return "提现安全校验未通过：" + e.Reason
}

// FifoPayout turns an approved withdrawal into original-path WeChat refunds,
// oldest top-up first. It never moves the wallet itself: the wallet is debited
// only when the refund actually settles (see SettleFromRefund).
type FifoPayout struct {
	topups   TopUpSource
	refunder Refunder
}

func NewFifoPayout(t TopUpSource, r Refunder) *FifoPayout {
	return &FifoPayout{topups: t, refunder: r}
}

var _ WithdrawPayout = (*FifoPayout)(nil)

// Payout splits the net amount over refundable top-ups in FIFO order. Each
// slice goes through the refund service's four gates (row lock, cumulative
// cap, idempotency, record-before-call), so a retry can never over-refund.
//
// A gateway failure after reservation is treated as issued: the pending refund
// row stays on file and compensation will query WeChat by out_refund_no. Only
// when no slice could be reserved at all does Payout return an error, leaving
// the order in `approved` for a manual retry.
func (p *FifoPayout) Payout(ctx context.Context, o WithdrawOrder) (string, error) {
	if o.NetAmount.Units() <= 0 {
		return "", ErrInvalidAmount
	}
	tops, err := p.topups.ListTopUps(ctx, o.TenantID, o.OpenID)
	if err != nil {
		return "", err
	}
	remaining := o.NetAmount.ToCents()
	issued := 0
	for _, t := range tops {
		if remaining <= 0 {
			break
		}
		slice := t.RefundableCents()
		if slice <= 0 {
			continue
		}
		if slice > remaining {
			slice = remaining
		}
		res, rerr := p.refunder.Refund(ctx, RefundRequest{
			TenantID: o.TenantID, PaymentID: t.PaymentID, OrderID: o.ID,
			AmountCents: slice, Reason: "钱包余额提现", Operator: "system", TraceID: o.ID,
		})
		if rerr != nil && res.OutRefundNo == "" {
			log.Printf("WARN withdraw fifo refund refused id=%s payment=%s err=%v", o.ID, t.PaymentID, rerr)
			break
		}
		// Reserved (with or without a successful WeChat call): committed.
		issued++
		remaining -= slice
	}
	if issued == 0 {
		return "", ErrPayoutNoRefund
	}
	if remaining > 0 {
		log.Printf("WARN withdraw fifo short id=%s shortCents=%d", o.ID, remaining)
	}
	return WithdrawRefunding, nil
}

// WithStream attaches the refund read/query surface used by callbacks and the
// compensator. Without it an approved withdrawal still freezes money but can
// never settle — the same safe-by-default stance as a missing payout.
func (s *WithdrawService) WithStream(stream RefundStream) *WithdrawService {
	s.stream = stream
	return s
}

// SettleFromRefund re-evaluates all refund slices of a withdrawal after a
// callback or a compensation probe:
//
//   - every slice success → succeeded, and the wallet is debited exactly once
//     (idempotency key = withdrawal id, so a duplicate callback is a no-op);
//   - any slice failed   → failed, freezing releases and no debit happens;
//   - otherwise          → stays refunding, nothing to do yet.
func (s *WithdrawService) SettleFromRefund(ctx context.Context, tenantID, withdrawID string) (WithdrawOrder, error) {
	if s.stream == nil {
		return WithdrawOrder{}, ErrNoRefundStream
	}
	o, found, err := s.store.GetWithdraw(ctx, tenantID, withdrawID)
	if err != nil {
		return WithdrawOrder{}, err
	}
	if !found {
		return WithdrawOrder{}, ErrWithdrawNotFound
	}
	if o.Status != WithdrawRefunding && o.Status != WithdrawApproved {
		return o, nil // terminal or still pending review
	}
	slices, err := s.stream.ListRefundsByOrder(ctx, tenantID, withdrawID)
	if err != nil {
		return WithdrawOrder{}, err
	}
	if len(slices) == 0 {
		return o, nil // payout not issued yet
	}
	allSuccess, anyFailed := true, false
	for _, sl := range slices {
		switch sl.Status {
		case "success":
		case "failed":
			anyFailed = true
			allSuccess = false
		default:
			allSuccess = false
		}
	}
	target := ""
	switch {
	case allSuccess:
		target = WithdrawSucceeded
	case anyFailed:
		target = WithdrawFailed
	}
	if target == "" {
		return o, nil
	}
	now := s.now()
	patch := WithdrawPatch{FinishedAt: &now}
	updated, moved, err := s.store.AdvanceWithdraw(ctx, tenantID, withdrawID, o.Status, target, patch)
	if err != nil {
		return WithdrawOrder{}, err
	}
	if !moved {
		return o, nil // concurrent callback already settled it
	}
	if target == WithdrawSucceeded && s.wallets != nil {
		// Debit the full requested amount: the net goes back to WeChat and the
		// fee (when enabled) stays with the platform. txnID is the withdrawal
		// id, so a replayed callback cannot debit twice.
		if _, derr := s.wallets.Debit(ctx, o.OpenID, o.TenantID, o.ID, o.Amount); derr != nil {
			return updated, derr
		}
		// The wallet shrank; any hold that was still outstanding would now be
		// larger than the balance. Release them so the pile never sees a ceiling
		// above what the customer actually has.
		if s.holds != nil {
			if hs, err := s.holds.ListHoldsByUser(ctx, o.TenantID, o.OpenID); err == nil {
				for _, h := range hs {
					_ = s.holds.ReleaseHold(ctx, h.TenantID, h.OpenID, h.DeviceID, h.GunNo)
				}
			}
		}
	}
	s.audit(ctx, o.TenantID, o.OpenID, o.CardNo, EventWithdrawReviewed, "refund-callback", "",
		"status="+target+" amount="+o.Amount.String())
	return updated, nil
}

// StartRefundCompensator periodically probes withdrawals stuck in refunding.
// It never re-issues a refund: it only asks WeChat what happened to the
// out_refund_no already on file, then lets SettleFromRefund move the order.
func (s *WithdrawService) StartRefundCompensator(ctx context.Context, interval, staleAfter time.Duration) {
	if s.stream == nil || s.payout == nil {
		return
	}
	ticker := time.NewTicker(interval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.compensateOnce(ctx, staleAfter)
			}
		}
	}()
}

func (s *WithdrawService) compensateOnce(ctx context.Context, staleAfter time.Duration) {
	rows, err := s.store.ListWithdraws(ctx, "", WithdrawFilter{Status: WithdrawRefunding, Limit: 500})
	if err != nil {
		log.Printf("WARN withdraw compensator list failed err=%v", err)
		return
	}
	cutoff := s.now().Add(-staleAfter)
	for _, o := range rows {
		if o.UpdatedAt.After(cutoff) {
			continue
		}
		slices, err := s.stream.ListRefundsByOrder(ctx, o.TenantID, o.ID)
		if err != nil {
			log.Printf("WARN withdraw compensator slices id=%s err=%v", o.ID, err)
			continue
		}
		for _, sl := range slices {
			if sl.Status != "pending" {
				continue
			}
			if _, err := s.stream.SyncRefund(ctx, o.TenantID, sl.OutRefundNo); err != nil {
				log.Printf("WARN withdraw compensator query id=%s refund=%s err=%v", o.ID, sl.OutRefundNo, err)
			}
		}
		if _, err := s.SettleFromRefund(ctx, o.TenantID, o.ID); err != nil {
			log.Printf("WARN withdraw compensator settle id=%s err=%v", o.ID, err)
		}
	}
}
