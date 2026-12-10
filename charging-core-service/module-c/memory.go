package customer

import (
	"context"
	"sync"
	"time"
)

// MemoryStore is the single-node implementation used in dev and unit tests.
type MemoryStore struct {
	mu     sync.Mutex
	users  map[string]Customer
	orders map[string]RechargeOrder
	seq    map[string]int64
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{users: map[string]Customer{}, orders: map[string]RechargeOrder{}, seq: map[string]int64{}}
}

func (s *MemoryStore) FindByOpenID(_ context.Context, tenantID, openID string) (Customer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.users[customerID(tenantID, openID)]
	return c, ok, nil
}

func (s *MemoryStore) Save(_ context.Context, c Customer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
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
