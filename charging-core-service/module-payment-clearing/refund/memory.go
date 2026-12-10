package refund

import (
	"context"
	"sync"
	"time"
)

// MemoryStore is the single-node implementation used in dev and tests. The
// mutex provides the same serialisation that a SELECT FOR UPDATE gives in PG.
type MemoryStore struct {
	mu       sync.Mutex
	payments map[string]Payment
	refunds  map[string]Refund // key: tenantID + ":" + outRefundNo
	applied  map[string]bool   // out_refund_no idempotency key
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{payments: map[string]Payment{}, refunds: map[string]Refund{}, applied: map[string]bool{}}
}

func (s *MemoryStore) SavePayment(_ context.Context, p Payment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.payments[p.ID] = p
	return nil
}

func (s *MemoryStore) GetPayment(_ context.Context, tenantID, id string) (Payment, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.payments[id]
	if ok && p.TenantID != tenantID {
		return Payment{}, false, nil
	}
	return p, ok, nil
}

func (s *MemoryStore) GetPaymentByTradeNo(_ context.Context, tenantID, outTradeNo string) (Payment, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.payments {
		if p.TenantID == tenantID && p.OutTradeNo == outTradeNo {
			return p, true, nil
		}
	}
	return Payment{}, false, nil
}

func (s *MemoryStore) ListPayments(_ context.Context, tenantID string) ([]Payment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Payment{}
	for _, p := range s.payments {
		if p.TenantID == tenantID {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *MemoryStore) ReserveRefund(_ context.Context, p Payment, r Refund) (Refund, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.applied[r.OutRefundNo] {
		existing := s.refunds[r.TenantID+":"+r.OutRefundNo]
		return existing, false, nil
	}
	cur, ok := s.payments[p.ID]
	if !ok {
		return Refund{}, false, ErrPaymentNotFound
	}
	refundable := cur.AmountCents - cur.RefundedCents
	if r.AmountCents <= 0 || r.AmountCents > refundable {
		return Refund{}, false, ErrExceedsRefundable
	}
	cur.RefundedCents += r.AmountCents
	if cur.RefundedCents == cur.AmountCents {
		cur.Status = "refunded"
	} else {
		cur.Status = "partial_refunded"
	}
	s.payments[p.ID] = cur
	s.applied[r.OutRefundNo] = true
	s.refunds[r.TenantID+":"+r.OutRefundNo] = r
	return r, true, nil
}

func (s *MemoryStore) GetRefund(_ context.Context, tenantID, outRefundNo string) (Refund, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.refunds[tenantID+":"+outRefundNo]
	return r, ok, nil
}

func (s *MemoryStore) ListRefunds(_ context.Context, tenantID, paymentID string) ([]Refund, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Refund{}
	for _, r := range s.refunds {
		if r.TenantID == tenantID && r.PaymentID == paymentID {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *MemoryStore) MarkRefunded(_ context.Context, tenantID, outRefundNo, status, wxRefundID string, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := tenantID + ":" + outRefundNo
	r, ok := s.refunds[key]
	if !ok {
		return false, ErrDuplicate
	}
	if r.Status == "success" {
		return false, nil // terminal: never regress
	}
	r.Status = status
	r.WxRefundID = wxRefundID
	r.NotifiedAt = &at
	s.refunds[key] = r
	return true, nil
}
