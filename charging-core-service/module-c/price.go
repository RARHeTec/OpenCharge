package customer

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// PriceSegmentView is one time window as the C-end page renders it. Prices are
// strings so no precision is lost on the way to JavaScript, which would
// otherwise parse 0.9199 as a float and reintroduce rounding drift.
type PriceSegmentView struct {
	Seq         int    `json:"seq"`
	Period      string `json:"period"`
	PeriodLabel string `json:"periodLabel"`
	StartMin    int    `json:"startMin"`
	EndMin      int    `json:"endMin"`
	TimeRange   string `json:"timeRange"`
	ElecPrice   string `json:"elecPrice,omitempty"`
	ServicePrice string `json:"servicePrice,omitempty"`
	TotalPrice  string `json:"totalPrice"`
	Current     bool   `json:"current"`
}

// priceView is the whole pricing card: the segment in effect now plus the rest
// of the day, so the page can render "当前时段" and "其他时段" from one call.
type priceView struct {
	Source      string             `json:"source"` // plan | none
	PlanID      string             `json:"planId,omitempty"`
	EffectiveAt string             `json:"effectiveAt,omitempty"`
	Timezone    string             `json:"timezone"`
	NowMinute   int                `json:"nowMinute"`
	Current     *PriceSegmentView  `json:"current"`
	Segments    []PriceSegmentView `json:"segments"`
	// NextChangeInSec lets the page schedule exactly one refresh at the band
	// boundary instead of polling the price every few seconds.
	NextChangeInSec int `json:"nextChangeInSec"`
}

// WithPricePlans attaches the editable price plan store. Without it the price
// route still answers, but reports source=none so the page hides the card
// instead of inventing a rate.
func (a *API) WithPricePlans(p storage.PricePlanStore) *API {
	a.plans = p
	return a
}

// WithClock replaces the time source; tests use it to pin the band boundary.
func (a *API) WithClock(now func() time.Time) *API {
	if now != nil {
		a.now = now
	}
	return a
}

func (a *API) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// handlePrice reports the price in effect at this station right now. The scan
// page shows it before the user commits to a charge; the settlement snapshot
// (tariff_version) still decides the final bill, and both derive from the same
// published plan so the display cannot drift from what is charged.
func (a *API) handlePrice(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	s, ok := a.requireSession(w, r)
	if !ok {
		return
	}
	deviceID := strings.TrimSpace(r.URL.Query().Get("deviceId"))
	d, ok := a.deviceFor(r, s, deviceID)
	if !ok {
		badRequest(w, ErrInvalidQR)
		return
	}

	view := priceView{Source: "none", Timezone: stationTimezone(r, a.registry, d), Segments: []PriceSegmentView{}}
	plan, found := a.currentPlan(r, d)
	if !found || len(plan.Segments) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "price": view})
		return
	}

	loc, err := time.LoadLocation(view.Timezone)
	if err != nil {
		loc = time.Local
		view.Timezone = loc.String()
	}
	now := a.clock().In(loc)
	nowMinute := now.Hour()*60 + now.Minute()

	view.Source = "plan"
	view.PlanID = plan.ID
	view.EffectiveAt = plan.EffectiveAt.In(loc).Format(time.RFC3339)
	view.NowMinute = nowMinute

	for _, seg := range plan.Segments {
		item := PriceSegmentView{
			Seq: seg.Seq, Period: string(seg.Period), PeriodLabel: seg.Period.Label(),
			StartMin: seg.StartMin, EndMin: seg.EndMin, TimeRange: seg.TimeRange(),
			ElecPrice: price4(seg.ElecPrice), ServicePrice: price4(seg.ServicePrice),
			TotalPrice: price4(seg.Total()),
		}
		if nowMinute >= seg.StartMin && nowMinute < seg.EndMin {
			item.Current = true
			c := item
			view.Current = &c
			// End boundaries are minutes from midnight; 1440 is midnight
			// tomorrow, so build the instant explicitly instead of adding
			// minutes to a truncated "today at 00:00".
			end := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).
				Add(time.Duration(seg.EndMin) * time.Minute)
			view.NextChangeInSec = int(end.Sub(now) / time.Second)
		}
		view.Segments = append(view.Segments, item)
	}
	// A plan always covers the full day, but a hand-edited row could leave a
	// gap. Fall back to the last window ending at or before now rather than
	// returning a card with no "current" price.
	if view.Current == nil {
		for _, item := range view.Segments {
			if nowMinute >= item.EndMin {
				c := item
				view.Current = &c
				view.NextChangeInSec = 0
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "price": view})
}

// currentPlan resolves the plan that governs this device. Piles are registered
// with a protocol and no model string, so Current(…, "") can never match; ask
// for the station's newest valid plan instead, exactly like the 0x58 downlink.
func (a *API) currentPlan(r *http.Request, d storage.Device) (storage.PricePlan, bool) {
	if a.plans == nil {
		return storage.PricePlan{}, false
	}
	if d.DeviceType != "" {
		if plan, ok, err := a.plans.Current(r.Context(), d.TenantID, d.StationID, d.DeviceType); err == nil && ok {
			return plan, true
		}
	}
	list, err := a.plans.List(r.Context(), d.TenantID, d.StationID, "", false)
	if err != nil || len(list) == 0 {
		return storage.PricePlan{}, false
	}
	return list[0], true
}

// stationTimezone prefers the station's IANA zone (tariffs and "now" must be
// read in the operator's local day, not the server's). Missing or unknown
// zones fall back to the process zone instead of failing the price call.
func stationTimezone(r *http.Request, reg storage.RegistryStore, d storage.Device) string {
	if st, ok, err := reg.GetStation(r.Context(), d.TenantID, d.StationID); err == nil && ok {
		if tz := strings.TrimSpace(st.Timezone); tz != "" {
			if _, err := time.LoadLocation(tz); err == nil {
				return tz
			}
		}
	}
	name := time.Local.String()
	if name == "" || name == "Local" {
		return "Asia/Shanghai"
	}
	return name
}

// price4 renders a scale=5 price as the 4-decimal Yuan/kWh figure drivers see
// (0.88000 -> "0.8800"). Half-up keeps 0.91995 from displaying as 0.9199.
func price4(p money.Price) string {
	q := (p.Units() + 5) / 10
	return fmt.Sprintf("%d.%04d", q/10000, q%10000)
}
