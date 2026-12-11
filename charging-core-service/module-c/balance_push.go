package customer

import (
	"context"
	"fmt"
	"log"
	"time"
)

// chargeStaleAfter bounds how long a tracked session is trusted. A pile that
// stopped charging without telling us (power loss, unplug) would otherwise keep
// receiving balance pushes forever.
const chargeStaleAfter = 12 * time.Hour

// activeCharge is one running session started from the C-end page. It exists
// solely so a mid-charge top-up knows which pile to update.
type activeCharge struct {
	TenantID  string
	OpenID    string
	DeviceID  string
	GunNo     int
	CardNo    string
	StartedAt time.Time
}

func chargeKey(tenantID, openID, deviceID string, gun int) string {
	return fmt.Sprintf("%s|%s|%s|%d", tenantID, openID, deviceID, gun)
}

// trackCharge records a session right after the start command was accepted by
// the gateway. It is keyed per connector, so re-starting the same (device, gun)
// replaces the previous entry instead of piling up.
func (a *API) trackCharge(c activeCharge) {
	if a.charges == nil {
		return
	}
	if c.StartedAt.IsZero() {
		c.StartedAt = time.Now()
	}
	a.chargeMu.Lock()
	a.charges[chargeKey(c.TenantID, c.OpenID, c.DeviceID, c.GunNo)] = c
	a.chargeMu.Unlock()
}

// forgetCharge drops one tracked session (the connector went idle or the
// record aged out).
func (a *API) forgetCharge(key string) {
	a.chargeMu.Lock()
	delete(a.charges, key)
	a.chargeMu.Unlock()
}

// chargesOf returns a snapshot of the sessions belonging to one user.
func (a *API) chargesOf(tenantID, openID string) map[string]activeCharge {
	a.chargeMu.Lock()
	defer a.chargeMu.Unlock()
	out := make(map[string]activeCharge, len(a.charges))
	for k, c := range a.charges {
		if c.TenantID == tenantID && c.OpenID == openID {
			out[k] = c
		}
	}
	return out
}

// pushBalance tells every pile this user is currently charging on that the
// account balance is now cents. It is called after a top-up lands, so a session
// that would have stopped at the old ceiling can keep charging.
//
// The call is best-effort by design: a failed push must never roll back a
// credit that the user already paid for. The next top-up or a fresh start
// recovers the state.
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
	cents := w.Principal.ToCents()
	if cents <= 0 {
		return
	}
	pushed := 0
	for key, c := range a.chargesOf(tenantID, openID) {
		if time.Since(c.StartedAt) > chargeStaleAfter {
			a.forgetCharge(key)
			continue
		}
		// The state store is the tie-breaker: a gun that is already idle means
		// the session ended without an explicit stop, so stop tracking it.
		if a.states != nil {
			st, found, err := a.states.Get(ctx, c.DeviceID, c.GunNo)
			if err == nil && found {
				switch st.Status {
				case "idle", "faulted":
					a.forgetCharge(key)
					continue
				}
			}
		}
		card := make([]byte, 8)
		copy(card, c.CardNo)
		if err := a.pusher.UpdateBalance(c.DeviceID, byte(c.GunNo), card, uint32(cents)); err != nil {
			log.Printf("WARN c-end balance push failed device=%s gun=%d card=%s cents=%d err=%v",
				c.DeviceID, c.GunNo, c.CardNo, cents, err)
			continue
		}
		pushed++
		log.Printf("INFO c-end balance pushed device=%s gun=%d card=%s cents=%d",
			c.DeviceID, c.GunNo, c.CardNo, cents)
	}
	if pushed == 0 {
		log.Printf("INFO c-end balance push idle tenant=%s user=%s cents=%d (no running session)",
			tenantID, openID, cents)
	}
}
