package customer

import (
	"context"
	"log"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
)

// chargeStaleAfter bounds how long a hold is trusted. A pile that stopped
// charging without telling us (power loss, unplug) would otherwise keep a
// withdraw-blocking hold forever.
const chargeStaleAfter = 12 * time.Hour

// WalletHold is the amount the platform has already handed to a pile for one
// card on one connector. It is the single reason a funded wallet is not fully
// withdrawable: the pile can still spend up to this ceiling, so the money is
// committed even though the wallet still shows it.
//
// Holds live in PostgreSQL (not process memory) so a gateway restart cannot
// silently release the ceiling and let the user withdraw money the pile is
// still allowed to spend.
type WalletHold struct {
	TenantID  string
	OpenID    string
	DeviceID  string
	GunNo     int
	CardNo    string
	Amount    money.Money // the balance last delivered to this connector
	SessionID string      // trace id of the start command (audit trail)
	CreatedAt time.Time   // session start; the 12h staleness cap uses this
	UpdatedAt time.Time   // last time the delivered amount changed
}

// HoldStore persists the downlink commitment per connector.
type HoldStore interface {
	// UpsertHold writes the hold for (tenant, openid, device, gun), replacing
	// any previous amount: a top-up raises the ceiling in place.
	UpsertHold(ctx context.Context, h WalletHold) error
	ListHoldsByUser(ctx context.Context, tenantID, openID string) ([]WalletHold, error)
	// ListHolds returns holds across tenants when tenantID is empty (sweeper).
	ListHolds(ctx context.Context, tenantID string, limit int) ([]WalletHold, error)
	ReleaseHold(ctx context.Context, tenantID, openID, deviceID string, gunNo int) error
	SumHolds(ctx context.Context, tenantID, openID string) (money.Money, error)
}

// recordHold remembers what was handed to the pile at start time. Failures are
// logged, never fatal: a missing hold only makes the withdrawable amount look
// larger than it should, and the sweeper/next start repairs it.
func (a *API) recordHold(ctx context.Context, h WalletHold) {
	if a.holds == nil {
		return
	}
	now := time.Now()
	if h.CreatedAt.IsZero() {
		h.CreatedAt = now
	}
	h.UpdatedAt = now
	if err := a.holds.UpsertHold(ctx, h); err != nil {
		log.Printf("WARN c-end hold write failed tenant=%s user=%s device=%s gun=%d err=%v",
			h.TenantID, h.OpenID, h.DeviceID, h.GunNo, err)
	}
}

// activeHold returns the one hold still committed to a live session. A hold
// whose connector already ended, or that aged out, is released on the way — so
// a settled charge frees the balance immediately instead of waiting up to the
// sweeper interval.
//
// This is the authoritative "is this customer's money already on a pile?"
// answer used by the start path. Unknown connector state is NOT treated as
// ended (see connectorEnded), so a lost heartbeat can never unlock the money.
func (a *API) activeHold(ctx context.Context, tenantID, openID string) (WalletHold, bool, error) {
	if a.holds == nil {
		return WalletHold{}, false, nil
	}
	holds, err := a.holds.ListHoldsByUser(ctx, tenantID, openID)
	if err != nil {
		return WalletHold{}, false, err
	}
	for _, h := range holds {
		if time.Since(h.CreatedAt) > chargeStaleAfter || a.connectorEnded(ctx, h) {
			a.releaseHold(ctx, h)
			continue
		}
		return h, true, nil
	}
	return WalletHold{}, false, nil
}

// userLockKey maps a customer to a slot in the connector-lock namespace. The
// "user:" prefix keeps it disjoint from real device keys, so a user-wide lock
// never collides with a gun lock. gunNo 0 is not a real connector.
func userLockKey(tenantID, openID string) string {
	return "user:" + tenantID + ":" + openID
}

// holdsOf returns the user's committed ceilings, oldest session first.
func (a *API) holdsOf(ctx context.Context, tenantID, openID string) []WalletHold {
	if a.holds == nil {
		return nil
	}
	holds, err := a.holds.ListHoldsByUser(ctx, tenantID, openID)
	if err != nil {
		log.Printf("WARN c-end hold list failed tenant=%s user=%s err=%v", tenantID, openID, err)
		return nil
	}
	return holds
}

func (a *API) releaseHold(ctx context.Context, h WalletHold) {
	if a.holds == nil {
		return
	}
	if err := a.holds.ReleaseHold(ctx, h.TenantID, h.OpenID, h.DeviceID, h.GunNo); err != nil {
		log.Printf("WARN c-end hold release failed tenant=%s user=%s device=%s gun=%d err=%v",
			h.TenantID, h.OpenID, h.DeviceID, h.GunNo, err)
	}
}

// connectorEnded reports whether the gun has already finished the session that
// created the hold. Unknown state is deliberately NOT treated as ended: a
// missing heartbeat may mean the pile is charging offline, and releasing the
// hold there would let the user withdraw money the pile can still spend.
func (a *API) connectorEnded(ctx context.Context, h WalletHold) bool {
	if a.states == nil {
		return false
	}
	st, found, err := a.states.Get(ctx, h.DeviceID, h.GunNo)
	if err != nil || !found {
		return false
	}
	return st.Status == "idle" || st.Status == "faulted"
}

// pushBalance tells every pile this user is currently charging on that the
// account balance is now the wallet principal. It is called after a top-up
// lands, so a session that would have stopped at the old ceiling can keep
// charging.
//
// The call is best-effort by design: a failed push must never roll back a
// credit that the user already paid for. The hold is raised only after the
// frame was accepted, so the withdrawable amount always reflects what the pile
// actually received.
func (a *API) pushBalance(ctx context.Context, tenantID, openID string) {
	if a.pusher == nil {
		return
	}
	w, found, err := a.wallets.Get(ctx, openID, tenantID)
	if err != nil || !found {
		log.Printf("WARN c-end balance push skipped tenant=%s user=%s err=%v found=%v",
			tenantID, openID, err, found)
		return
	}
	if w.Principal.ToCents() <= 0 {
		return
	}
	pushed := 0
	for _, h := range a.holdsOf(ctx, tenantID, openID) {
		if time.Since(h.CreatedAt) > chargeStaleAfter {
			a.releaseHold(ctx, h)
			continue
		}
		if a.connectorEnded(ctx, h) {
			a.releaseHold(ctx, h)
			continue
		}
		card := make([]byte, 8)
		copy(card, h.CardNo)
		if err := a.pusher.UpdateBalance(h.DeviceID, byte(h.GunNo), card, uint32(w.Principal.ToCents())); err != nil {
			log.Printf("WARN c-end balance push failed device=%s gun=%d card=%s cents=%d err=%v",
				h.DeviceID, h.GunNo, h.CardNo, w.Principal.ToCents(), err)
			continue
		}
		pushed++
		h.Amount = w.Principal
		a.recordHold(ctx, h)
		log.Printf("INFO c-end balance pushed device=%s gun=%d card=%s cents=%d",
			h.DeviceID, h.GunNo, h.CardNo, w.Principal.ToCents())
	}
	if pushed == 0 {
		log.Printf("INFO c-end balance push idle tenant=%s user=%s cents=%d (no running session)",
			tenantID, openID, w.Principal.ToCents())
	}
}

// StartHoldSweeper releases holds whose session is over. It runs inside the API
// process (no gateway change needed) and is safe to run on several replicas:
// releasing an already released hold is a no-op.
func (a *API) StartHoldSweeper(ctx context.Context, interval time.Duration) {
	if a.holds == nil || interval <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.sweepHolds(ctx)
			}
		}
	}()
}

// sweepHolds drops holds for connectors that are idle/faulted or older than the
// staleness cap. Everything else stays: a hold is a promise to the pile.
func (a *API) sweepHolds(ctx context.Context) {
	holds, err := a.holds.ListHolds(ctx, "", 0)
	if err != nil {
		log.Printf("WARN c-end hold sweep list failed err=%v", err)
		return
	}
	released := 0
	for _, h := range holds {
		if time.Since(h.CreatedAt) > chargeStaleAfter {
			a.releaseHold(ctx, h)
			released++
			continue
		}
		if a.connectorEnded(ctx, h) {
			a.releaseHold(ctx, h)
			released++
		}
	}
	if released > 0 {
		log.Printf("INFO c-end holds released count=%d of=%d", released, len(holds))
	}
}
