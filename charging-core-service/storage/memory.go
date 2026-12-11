package storage

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
)

// MemoryOrderStore is an in-process OrderStore for tests and local closed loop.
type MemoryOrderStore struct {
	mu   sync.Mutex
	orders map[string]Order // by transaction id
	segs  map[string][]OrderSegment
}

func NewMemoryOrderStore() *MemoryOrderStore {
	return &MemoryOrderStore{orders: make(map[string]Order), segs: make(map[string][]OrderSegment)}
}

func (s *MemoryOrderStore) Create(_ context.Context, o Order) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.orders[o.TransactionID]; exists {
		return false, nil
	}
	s.orders[o.TransactionID] = o
	return true, nil
}

func (s *MemoryOrderStore) GetByTransaction(_ context.Context, txnID string) (Order, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[txnID]
	return o, ok, nil
}

func (s *MemoryOrderStore) Save(_ context.Context, o Order) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orders[o.TransactionID] = o
	return nil
}

func (s *MemoryOrderStore) SaveSegments(_ context.Context, orderID string, segs []OrderSegment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.segs[orderID] = append([]OrderSegment(nil), segs...)
	return nil
}

func (s *MemoryOrderStore) GetSegments(_ context.Context, orderID string) ([]OrderSegment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]OrderSegment(nil), s.segs[orderID]...), nil
}

func (s *MemoryOrderStore) List(_ context.Context, tenantID string, limit int) ([]Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Order, 0, len(s.orders))
	for _, o := range s.orders {
		if tenantID == "" || o.TenantID == tenantID {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

type MemoryTariffStore struct {
	mu   sync.Mutex
	data map[string]TariffVersion
}

func NewMemoryTariffStore() *MemoryTariffStore {
	return &MemoryTariffStore{data: make(map[string]TariffVersion)}
}

func (s *MemoryTariffStore) Get(_ context.Context, id string) (TariffVersion, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[id]
	return v, ok, nil
}
// Latest returns the version that was effective at `at` (unix milliseconds).
// Picking the newest version regardless of time would misprice a delayed
// offline bill with a tariff that did not exist while the car was charging.
func (s *MemoryTariffStore) Latest(_ context.Context, tenantID, stationID string, at int64) (TariffVersion, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	atTime := time.UnixMilli(at)
	var best TariffVersion
	found := false
	for _, v := range s.data {
		if v.TenantID != tenantID || v.StationID != stationID {
			continue
		}
		if !v.Effective.After(atTime) {
			if !found || v.Effective.After(best.Effective) {
				best, found = v, true
			}
		}
	}
	if found {
		return best, true, nil
	}
	// No version was effective yet at that time (e.g. station went live later):
	// fall back to the earliest one rather than failing the bill.
	for _, v := range s.data {
		if v.TenantID != tenantID || v.StationID != stationID {
			continue
		}
		if !found || v.Effective.Before(best.Effective) {
			best, found = v, true
		}
	}
	return best, found, nil
}
func (s *MemoryTariffStore) List(_ context.Context, tenantID, stationID string) ([]TariffVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TariffVersion, 0, len(s.data))
	for _, v := range s.data {
		if v.TenantID == tenantID && (stationID == "" || v.StationID == stationID) {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Effective.After(out[j].Effective) })
	return out, nil
}

func (s *MemoryTariffStore) Save(_ context.Context, v TariffVersion) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[v.ID] = v
	return nil
}

type MemoryWalletStore struct {
	mu      sync.Mutex
	wallets map[string]Wallet
	applied map[string]bool // transaction id -> debited
	// credits is kept apart from applied: a debit and a credit must never
	// cancel each other's idempotency by sharing a transaction id.
	credits map[string]bool
}

func NewMemoryWalletStore() *MemoryWalletStore {
	return &MemoryWalletStore{
		wallets: make(map[string]Wallet),
		applied: make(map[string]bool),
		credits: make(map[string]bool),
	}
}

func (s *MemoryWalletStore) Get(_ context.Context, userID, tenantID string) (Wallet, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.wallets[userID+":"+tenantID]
	return w, ok, nil
}

func (s *MemoryWalletStore) Debit(_ context.Context, userID, tenantID, txnID string, amount money.Money) (Wallet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := userID + ":" + tenantID
	w, ok := s.wallets[key]
	if !ok {
		return w, ErrWalletNotFound
	}
	if !s.applied[txnID] {
		w.Principal = w.Principal.Sub(amount)
		s.applied[txnID] = true
		s.wallets[key] = w
	}
	return w, nil
}

func (s *MemoryWalletStore) Credit(_ context.Context, userID, tenantID, txnID string, amount money.Money) (Wallet, error) {
	if amount < 0 {
		return Wallet{}, ErrInvalidAmount
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := userID + ":" + tenantID
	w, ok := s.wallets[key]
	if !ok {
		w = Wallet{UserID: userID, TenantID: tenantID}
	}
	if !s.credits[txnID] {
		w.Principal = w.Principal.Add(amount)
		s.credits[txnID] = true
		s.wallets[key] = w
	}
	return w, nil
}

func (s *MemoryWalletStore) Save(_ context.Context, w Wallet) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wallets[w.UserID+":"+w.TenantID] = w
	return nil
}

type MemoryAuditStore struct {
	mu         sync.Mutex
	audits     []AuditRecord
	exceptions []ExceptionOrder
}

func NewMemoryAuditStore() *MemoryAuditStore { return &MemoryAuditStore{} }

func (s *MemoryAuditStore) Write(_ context.Context, a AuditRecord) error {
	s.mu.Lock(); defer s.mu.Unlock()
	s.audits = append(s.audits, a)
	return nil
}
func (s *MemoryAuditStore) WriteException(_ context.Context, e ExceptionOrder) error {
	s.mu.Lock(); defer s.mu.Unlock()
	s.exceptions = append(s.exceptions, e)
	return nil
}
func (s *MemoryAuditStore) ListExceptions(_ context.Context, tenantID string, limit int) ([]ExceptionOrder, error) {
	s.mu.Lock(); defer s.mu.Unlock()
	out := append([]ExceptionOrder(nil), s.exceptions...)
	if limit > 0 && len(out) > limit { out = out[:limit] }
	return out, nil
}
func (s *MemoryAuditStore) ResolveException(_ context.Context, id, operator string) error {
	s.mu.Lock(); defer s.mu.Unlock()
	for i := range s.exceptions {
		if s.exceptions[i].ID == id {
			s.exceptions[i].Resolved = true
			return nil
		}
	}
	return ErrNotFound
}
func (s *MemoryAuditStore) ResolveExceptionByTransaction(_ context.Context, txnID, _ string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for i := range s.exceptions {
		if s.exceptions[i].TransactionID == txnID && !s.exceptions[i].Resolved {
			s.exceptions[i].Resolved = true
			n++
		}
	}
	return n, nil
}

func (s *MemoryAuditStore) Audits() []AuditRecord {
	s.mu.Lock(); defer s.mu.Unlock()
	return append([]AuditRecord(nil), s.audits...)
}

// Exceptions returns all recorded exception orders (test/inspection helper).
func (s *MemoryAuditStore) Exceptions() []ExceptionOrder {
	s.mu.Lock(); defer s.mu.Unlock()
	return append([]ExceptionOrder(nil), s.exceptions...)
}

// MemoryRegistryStore is the in-process registry for tests and local runs.
type MemoryRegistryStore struct {
	mu       sync.RWMutex
	stations map[string]Station // tenantID + "/" + stationID
	devices  map[string]Device
}

func NewMemoryRegistryStore() *MemoryRegistryStore {
	return &MemoryRegistryStore{
		stations: make(map[string]Station),
		devices:  make(map[string]Device),
	}
}

func stationKey(tenantID, stationID string) string { return tenantID + "/" + stationID }

func (s *MemoryRegistryStore) SaveStation(_ context.Context, st Station) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stations[stationKey(st.TenantID, st.ID)] = st
	return nil
}

func (s *MemoryRegistryStore) GetStation(_ context.Context, tenantID, stationID string) (Station, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st, ok := s.stations[stationKey(tenantID, stationID)]
	return st, ok, nil
}

func (s *MemoryRegistryStore) ListStations(_ context.Context, tenantID string) ([]Station, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Station, 0, len(s.stations))
	for _, st := range s.stations {
		if tenantID == "" || st.TenantID == tenantID {
			out = append(out, st)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (s *MemoryRegistryStore) SaveDevice(_ context.Context, d Device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.devices[d.DeviceID] = d
	return nil
}

func (s *MemoryRegistryStore) GetDevice(_ context.Context, deviceID string) (Device, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.devices[deviceID]
	return d, ok, nil
}

func (s *MemoryRegistryStore) ListDevices(_ context.Context, tenantID, stationID string) ([]Device, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Device, 0, len(s.devices))
	for _, d := range s.devices {
		if tenantID != "" && d.TenantID != tenantID {
			continue
		}
		if stationID != "" && d.StationID != stationID {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DeviceID < out[j].DeviceID })
	return out, nil
}
