package customer

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// priceFixture extends the shared fixture with a station in Beijing time and a
// published plan, which is what the real database looks like.
func priceFixture(t *testing.T, pins ...string) (*fixture, *storage.MemoryPricePlanStore) {
	t.Helper()
	f := newFixture(t)
	ctx := context.Background()
	if err := f.api.registry.SaveStation(ctx, storage.Station{
		ID: "S1", TenantID: "T1", Name: "演示场站", Timezone: "Asia/Shanghai",
	}); err != nil {
		t.Fatalf("save station: %v", err)
	}
	plans := storage.NewMemoryPricePlanStore()
	if len(pins) == 0 {
		return f, plans
	}
	if err := plans.Save(ctx, storage.PricePlan{
		ID: "pp-1", TenantID: "T1", StationID: "S1",
		DeviceType: "yunkuaichong-v1.6", Status: "valid", Source: "manual",
		EffectiveAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Segments: []storage.PriceSegment{
			{Seq: 1, StartMin: 0, EndMin: 420, Period: storage.PeriodValley,
				ElecPrice: money.MustParsePrice("0.60000"), ServicePrice: money.MustParsePrice("0.18000")},
			{Seq: 2, StartMin: 420, EndMin: 660, Period: storage.PeriodFlat,
				ElecPrice: money.MustParsePrice("0.88000"), ServicePrice: money.MustParsePrice("0.15000")},
			{Seq: 3, StartMin: 660, EndMin: 960, Period: storage.PeriodPeak,
				ElecPrice: money.MustParsePrice("1.19500"), ServicePrice: money.MustParsePrice("0.09500")},
			{Seq: 4, StartMin: 960, EndMin: 1440, Period: storage.PeriodValley,
				ElecPrice: money.MustParsePrice("0.60000"), ServicePrice: money.MustParsePrice("0.18000")},
		},
	}); err != nil {
		t.Fatalf("save plan: %v", err)
	}
	f.api.WithPricePlans(plans)
	return f, plans
}

func pinClock(t *testing.T, f *fixture, at time.Time) {
	t.Helper()
	f.api.WithClock(func() time.Time { return at })
}

func priceOf(t *testing.T, f *fixture, token, deviceID string) map[string]any {
	t.Helper()
	status, out := f.do(t, http.MethodGet, "/api/c/price?deviceId="+deviceID, token, "")
	if status != http.StatusOK {
		t.Fatalf("price -> %d %v", status, out)
	}
	view, ok := out["price"].(map[string]any)
	if !ok {
		t.Fatalf("price payload = %v", out)
	}
	return view
}

// The card must show the band in effect at the station's local time, with the
// electricity and service parts split so the driver can see what they pay for.
func TestPriceShowsCurrentBandSplit(t *testing.T) {
	f, _ := priceFixture(t, "plan")
	token := auth(t, f, "price")
	// 09:00 Beijing = minute 540, inside the 07:00-11:00 flat window.
	pinClock(t, f, time.Date(2026, 12, 12, 9, 0, 0, 0, time.FixedZone("CST", 8*3600)))

	view := priceOf(t, f, token, testStartDevice)
	if view["source"] != "plan" || view["timezone"] != "Asia/Shanghai" {
		t.Fatalf("view = %v", view)
	}
	cur, ok := view["current"].(map[string]any)
	if !ok {
		t.Fatalf("current = %v", view["current"])
	}
	if cur["period"] != "flat" || cur["periodLabel"] != "平" || cur["timeRange"] != "07:00~11:00" {
		t.Fatalf("current band = %v", cur)
	}
	if cur["elecPrice"] != "0.8800" || cur["servicePrice"] != "0.1500" || cur["totalPrice"] != "1.0300" {
		t.Fatalf("current prices = %v", cur)
	}
	// 09:00 -> 11:00 is exactly two hours.
	if view["nextChangeInSec"].(float64) != 7200 {
		t.Fatalf("nextChangeInSec = %v", view["nextChangeInSec"])
	}
	segs, ok := view["segments"].([]any)
	if !ok || len(segs) != 4 {
		t.Fatalf("segments = %v", view["segments"])
	}
	first := segs[0].(map[string]any)
	if first["timeRange"] != "00:00~07:00" || first["elecPrice"] != "0.6000" || first["current"] != false {
		t.Fatalf("first segment = %v", first)
	}
}

// Piles are registered with a protocol and an empty device type, so the plan
// lookup has to fall back to the station's newest valid plan — otherwise the
// card would be empty for every real device in the database.
func TestPriceResolvesStationPlanWhenDeviceTypeEmpty(t *testing.T) {
	f, _ := priceFixture(t, "plan")
	token := auth(t, f, "pricetype")
	pinClock(t, f, time.Date(2026, 12, 12, 3, 0, 0, 0, time.FixedZone("CST", 8*3600)))

	view := priceOf(t, f, token, testStartDevice)
	if view["source"] != "plan" {
		t.Fatalf("view = %v", view)
	}
	cur := view["current"].(map[string]any)
	if cur["period"] != "valley" || cur["totalPrice"] != "0.7800" {
		t.Fatalf("current = %v", cur)
	}
}

// No published plan: say so plainly. A guessed price is worse than no price
// because the driver would budget against a rate that is not charged.
func TestPriceWithoutPlanReportsNone(t *testing.T) {
	f, _ := priceFixture(t)
	token := auth(t, f, "noplan")
	view := priceOf(t, f, token, testStartDevice)
	if view["source"] != "none" || view["current"] != nil {
		t.Fatalf("view = %v", view)
	}
	if segs, ok := view["segments"].([]any); !ok || len(segs) != 0 {
		t.Fatalf("segments = %v", view["segments"])
	}
}

// Prices arrive as strings: a JSON number would be re-parsed as a float and
// 0.9199 would come back as 0.9198999999999999 in the page.
func TestPriceRoundsToFourDecimals(t *testing.T) {
	cases := map[string]string{
		"0.88000": "0.8800",
		"0.91995": "0.9200",
		"1.19500": "1.1950",
		"0.00004": "0.0000",
	}
	for in, want := range cases {
		if got := price4(money.MustParsePrice(in)); got != want {
			t.Errorf("price4(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestPriceRequiresSessionAndValidDevice(t *testing.T) {
	f, _ := priceFixture(t, "plan")
	status, out := f.do(t, http.MethodGet, "/api/c/price?deviceId="+testStartDevice, "", "")
	if status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated price -> %d %v", status, out)
	}
	token := auth(t, f, "badqr")
	status, out = f.do(t, http.MethodGet, "/api/c/price?deviceId=nope", token, "")
	if status != http.StatusNotFound || out["code"] != "invalid_qr" {
		t.Fatalf("unknown device -> %d %v", status, out)
	}
}
