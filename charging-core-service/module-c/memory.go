package customer

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

// MemoryStore is the single-node implementation used in dev and unit tests.
type MemoryStore struct {
	mu        sync.Mutex
	users     map[string]Customer
	orders    map[string]RechargeOrder
	seq       map[string]int64
	events    []CustomerEvent
	holds     map[string]WalletHold     // tenant|openid|device|gun
	withdraws map[string]WithdrawOrder  // withdrawal id
	settings  map[string]WithdrawSettings
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{users: map[string]Customer{}, orders: map[string]RechargeOrder{},
		seq: map[string]int64{}, holds: map[string]WalletHold{},
		withdraws: map[string]WithdrawOrder{}, settings: map[string]WithdrawSettings{}}
}

// WriteEvent appends an audit row in memory (dev mode: nothing to persist).
func (s *MemoryStore) WriteEvent(_ context.Context, e CustomerEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
	return nil
}

// Events returns the audit trail recorded so far (tests and local debugging).
func (s *MemoryStore) Events() []CustomerEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CustomerEvent, len(s.events))
	copy(out, s.events)
	return out
}

// MemoryStore deliberately does NOT implement WalletEnsurer: the authoritative
// wallet in dev/test is storage.MemoryWalletStore, so API.afterAuthorize falls
// back to reading and creating there (see afterAuthorize).
func (s *MemoryStore) FindByOpenID(_ context.Context, tenantID, openID string) (Customer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.users[customerID(tenantID, openID)]
	return c, ok, nil
}

func (s *MemoryStore) Save(_ context.Context, c Customer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	status, err := NormalizeStatus(c.Status)
	if err != nil {
		return err
	}
	c.Status = status
	for _, existing := range s.users {
		if existing.CardNo == c.CardNo && existing.ID != c.ID {
			return ErrDuplicateCard
		}
	}
	s.users[c.ID] = c
	return nil
}

func (s *MemoryStore) NextCardSeq(_ context.Context, tenantID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq[tenantID]++
	return s.seq[tenantID], nil
}

func (s *MemoryStore) SetCardStart(_ context.Context, tenantID, userID string, enabled bool) (Customer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.users[customerID(tenantID, userID)]
	if !ok {
		return Customer{}, false, nil
	}
	c.CardStartEnabled = enabled
	s.users[c.ID] = c
	return c, true, nil
}

// List returns a tenant's customers sorted by newest first. Keyword matches
// openid, card number or nickname, mirroring the PostgreSQL ILIKE query.
func (s *MemoryStore) List(_ context.Context, tenantID string, f ListFilter) ([]Customer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	kw := strings.ToLower(strings.TrimSpace(f.Keyword))
	if f.Status != "" {
		// Reject an unknown filter instead of silently returning everything.
		if _, err := NormalizeStatus(f.Status); err != nil {
			return nil, err
		}
	}
	out := make([]Customer, 0, len(s.users))
	for _, c := range s.users {
		if c.TenantID != tenantID {
			continue
		}
		status, err := NormalizeStatus(c.Status)
		if err != nil {
			continue
		}
		c.Status = status
		if f.Status != "" && status != f.Status {
			continue
		}
		if kw != "" {
			hit := strings.Contains(strings.ToLower(c.OpenID), kw) ||
				strings.Contains(strings.ToLower(c.CardNo), kw) ||
				strings.Contains(strings.ToLower(c.Nickname), kw)
			if !hit {
				continue
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if f.Offset > 0 {
		if f.Offset >= len(out) {
			return []Customer{}, nil
		}
		out = out[f.Offset:]
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemoryStore) Get(_ context.Context, tenantID, userID string) (Customer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.users[customerID(tenantID, userID)]
	if !ok {
		return Customer{}, false, nil
	}
	if status, err := NormalizeStatus(c.Status); err == nil {
		c.Status = status
	}
	return c, true, nil
}

func (s *MemoryStore) Update(_ context.Context, tenantID, userID string, p UserPatch) (Customer, bool, error) {
	if p.Status != nil {
		if _, err := NormalizeStatus(*p.Status); err != nil {
			return Customer{}, false, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.users[customerID(tenantID, userID)]
	if !ok {
		return Customer{}, false, nil
	}
	applyUserPatch(&c, p)
	c.UpdatedAt = time.Now()
	c.UpdatedBy = p.Operator
	s.users[c.ID] = c
	return c, true, nil
}

// applyUserPatch is shared by the memory and PostgreSQL stores so both apply
// exactly the same field semantics.
func applyUserPatch(c *Customer, p UserPatch) {
	if p.Nickname != nil {
		c.Nickname = *p.Nickname
	}
	if p.Remark != nil {
		c.Remark = *p.Remark
	}
	if p.StatusReason != nil {
		c.StatusReason = *p.StatusReason
	}
	if p.CardStartEnabled != nil {
		c.CardStartEnabled = *p.CardStartEnabled
	}
	if p.Status != nil {
		status, _ := NormalizeStatus(*p.Status) // validated by the caller
		c.Status = status
		// Re-enabling clears the stale reason so the row never claims a
		// disabled account is active again with a leftover explanation.
		if status == CustomerEnabled {
			c.StatusReason = ""
		}
	}
}

func (s *MemoryStore) SaveOrder(_ context.Context, o RechargeOrder) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orders[o.ID] = o
	return nil
}
func (s *MemoryStore) GetOrder(_ context.Context, tenantID, id string) (RechargeOrder, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if ok && o.TenantID != tenantID {
		return RechargeOrder{}, false, nil
	}
	return o, ok, nil
}

func (s *MemoryStore) MarkPaid(_ context.Context, tenantID, id string, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if !ok || o.TenantID != tenantID {
		return false, ErrOrderNotFound
	}
	if o.Status == "paid" {
		return false, nil
	}
	o.Status = "paid"
	o.PaidAt = &at
	s.orders[id] = o
	return true, nil
}
