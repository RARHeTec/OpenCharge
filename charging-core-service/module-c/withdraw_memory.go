package customer

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
)

// holdKey mirrors the PostgreSQL composite primary key.
func holdKey(tenantID, openID, deviceID string, gunNo int) string {
	return fmt.Sprintf("%s|%s|%s|%d", tenantID, openID, deviceID, gunNo)
}

func (s *MemoryStore) UpsertHold(_ context.Context, h WalletHold) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := holdKey(h.TenantID, h.OpenID, h.DeviceID, h.GunNo)
	if prev, ok := s.holds[key]; ok {
		// The session that first created the hold owns its start time.
		if !prev.CreatedAt.IsZero() {
			h.CreatedAt = prev.CreatedAt
		}
		if h.SessionID == "" {
			h.SessionID = prev.SessionID
		}
	}
	s.holds[key] = h
	return nil
}

func (s *MemoryStore) ListHoldsByUser(_ context.Context, tenantID, openID string) ([]WalletHold, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []WalletHold{}
	for _, h := range s.holds {
		if h.TenantID == tenantID && h.OpenID == openID {
			out = append(out, h)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (s *MemoryStore) ListHolds(_ context.Context, tenantID string, limit int) ([]WalletHold, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []WalletHold{}
	for _, h := range s.holds {
		if tenantID == "" || h.TenantID == tenantID {
			out = append(out, h)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemoryStore) ReleaseHold(_ context.Context, tenantID, openID, deviceID string, gunNo int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.holds, holdKey(tenantID, openID, deviceID, gunNo))
	return nil
}

func (s *MemoryStore) SumHolds(_ context.Context, tenantID, openID string) (money.Money, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := money.Zero()
	for _, h := range s.holds {
		if h.TenantID == tenantID && h.OpenID == openID {
			total = total.Add(h.Amount)
		}
	}
	return total, nil
}

// SaveWithdraw enforces the same single-active-order rule as the partial unique
// index in PostgreSQL.
func (s *MemoryStore) SaveWithdraw(_ context.Context, o WithdrawOrder) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.withdraws[o.ID]; exists {
		return ErrWithdrawPending
	}
	if WithdrawActive(o.Status) {
		for _, cur := range s.withdraws {
			if cur.TenantID == o.TenantID && cur.OpenID == o.OpenID && WithdrawActive(cur.Status) {
				return ErrWithdrawPending
			}
		}
	}
	s.withdraws[o.ID] = o
	return nil
}

func (s *MemoryStore) GetWithdraw(_ context.Context, tenantID, id string) (WithdrawOrder, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.withdraws[id]
	if ok && o.TenantID != tenantID {
		return WithdrawOrder{}, false, nil
	}
	return o, ok, nil
}

func (s *MemoryStore) ListWithdrawsByUser(_ context.Context, tenantID, openID string, limit, offset int) ([]WithdrawOrder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []WithdrawOrder{}
	for _, o := range s.withdraws {
		if o.TenantID == tenantID && o.OpenID == openID {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if offset > 0 {
		if offset >= len(out) {
			return []WithdrawOrder{}, nil
		}
		out = out[offset:]
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemoryStore) ListWithdraws(_ context.Context, tenantID string, f WithdrawFilter) ([]WithdrawOrder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kw := strings.ToLower(strings.TrimSpace(f.Keyword))
	out := []WithdrawOrder{}
	for _, o := range s.withdraws {
		if o.TenantID != tenantID {
			continue
		}
		if f.Status != "" && o.Status != f.Status {
			continue
		}
		if f.OpenID != "" && o.OpenID != f.OpenID {
			continue
		}
		if kw != "" {
			hit := strings.Contains(strings.ToLower(o.OpenID), kw) ||
				strings.Contains(strings.ToLower(o.CardNo), kw) ||
				strings.Contains(strings.ToLower(o.ID), kw)
			if !hit {
				continue
			}
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if f.Offset > 0 {
		if f.Offset >= len(out) {
			return []WithdrawOrder{}, nil
		}
		out = out[f.Offset:]
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemoryStore) AdvanceWithdraw(_ context.Context, tenantID, id, from, to string, p WithdrawPatch) (WithdrawOrder, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.withdraws[id]
	if !ok || o.TenantID != tenantID || o.Status != from {
		return WithdrawOrder{}, false, nil
	}
	o.Status = to
	if p.ReviewOperator != nil {
		o.ReviewOperator = *p.ReviewOperator
	}
	if p.ReviewNote != nil {
		o.ReviewNote = *p.ReviewNote
	}
	if p.ReviewedAt != nil {
		o.ReviewedAt = p.ReviewedAt
	}
	if p.FinishedAt != nil {
		o.FinishedAt = p.FinishedAt
	}
	o.UpdatedAt = time.Now()
	s.withdraws[id] = o
	return o, true, nil
}

func (s *MemoryStore) SumFrozen(_ context.Context, tenantID, openID string) (money.Money, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := money.Zero()
	for _, o := range s.withdraws {
		if o.TenantID == tenantID && o.OpenID == openID && WithdrawActive(o.Status) {
			total = total.Add(o.Amount)
		}
	}
	return total, nil
}

func (s *MemoryStore) SumSince(_ context.Context, tenantID, openID string, since time.Time) (money.Money, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := money.Zero()
	count := 0
	for _, o := range s.withdraws {
		if o.TenantID != tenantID || o.OpenID != openID || o.CreatedAt.Before(since) {
			continue
		}
		switch o.Status {
		case WithdrawRejected, WithdrawCanceled, WithdrawFailed:
			continue
		}
		total = total.Add(o.Amount)
		count++
	}
	return total, count, nil
}

func (s *MemoryStore) WithdrawSettings(_ context.Context, tenantID string) (WithdrawSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.settings[tenantID]; ok {
		return v, nil
	}
	return DefaultWithdrawSettings(), nil
}

func (s *MemoryStore) SaveWithdrawSettings(_ context.Context, tenantID string, v WithdrawSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings[tenantID] = v
	return nil
}
