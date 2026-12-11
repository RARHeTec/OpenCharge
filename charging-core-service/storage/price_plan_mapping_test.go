package storage

import (
	"strings"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
)

// The operator's screenshot: 6 variable windows, valley/flat repeated with
// the same price, one peak band. It must expand losslessly into 48 slots.
func screenshotPlan() PricePlan {
	seg := func(seq, start, end int, period Period, elec, svc string) PriceSegment {
		return PriceSegment{Seq: seq, StartMin: start, EndMin: end, Period: period,
			ElecPrice: money.MustParsePrice(elec), ServicePrice: money.MustParsePrice(svc)}
	}
	return PricePlan{ModelCode: 1,
		// The card's 完整五档单价 block lists a 尖 rate even though no window uses
		// it; 0x58 always carries four rate pairs.
		SharpElec: money.MustParsePrice("1.5"), SharpService: money.MustParsePrice("0.2"),
		Segments: []PriceSegment{
		seg(1, 0, 420, PeriodValley, "0.6", "0.18"),
		seg(2, 420, 660, PeriodFlat, "0.88", "0.15"),
		seg(3, 660, 840, PeriodValley, "0.6", "0.18"),
		seg(4, 840, 960, PeriodFlat, "0.88", "0.15"),
		seg(5, 960, 1350, PeriodPeak, "1.195", "0.095"),
		seg(6, 1350, 1440, PeriodFlat, "0.88", "0.15"),
	}}
}

func TestPriceToProtocolScreenshot(t *testing.T) {
	code, rates, slots, err := PriceToProtocol(screenshotPlan())
	if err != nil {
		t.Fatal(err)
	}
	if code != 1 {
		t.Errorf("model code = %d", code)
	}
	if rates.ValleyElec != 60000 || rates.ValleyService != 18000 {
		t.Errorf("valley rates = %d/%d", rates.ValleyElec, rates.ValleyService)
	}
	if rates.FlatElec != 88000 || rates.FlatService != 15000 {
		t.Errorf("flat rates = %d/%d", rates.FlatElec, rates.FlatService)
	}
	if rates.PeakElec != 119500 || rates.PeakService != 9500 {
		t.Errorf("peak rates = %d/%d", rates.PeakElec, rates.PeakService)
	}
	// No 尖 window, but the card's 尖 rate (1.5000 + 0.2000) must still ship:
	// sending zeros made the pile display a free 尖 band.
	if rates.SharpElec != 150000 || rates.SharpService != 20000 {
		t.Errorf("sharp rates = %d/%d, want 150000/20000", rates.SharpElec, rates.SharpService)
	}
	// 00:00-07:00 = 14 slots valley; 11:00-14:00 = 6 slots valley.
	valleyCount := 0
	for i, s := range slots {
		if s == 3 {
			valleyCount++
		}
		if i == 0 && s != 3 {
			t.Error("slot 0 should be valley")
		}
		if i == 14 && s != 2 {
			t.Error("slot 14 should be flat")
		}
		if i == 32 && s != 1 {
			t.Error("slot 32 (16:00) should be peak")
		}
	}
	if valleyCount != 20 {
		t.Errorf("valley slots = %d, want 14+6=20", valleyCount)
	}
}

func TestPriceToProtocolRejectsInconsistentPeriod(t *testing.T) {
	p := screenshotPlan()
	// Make the second valley window a different price.
	p.Segments[2].ElecPrice = money.MustParsePrice("0.7")
	_, _, _, err := PriceToProtocol(p)
	if err == nil || !strings.Contains(err.Error(), "inconsistent") {
		t.Fatalf("err = %v, want inconsistent period", err)
	}
}

func TestPriceToProtocolRejectsUncoveredSlot(t *testing.T) {
	p := screenshotPlan()
	p.Segments[0].EndMin = 330 // gap 330-420 covers slots 11,12,13
	_, _, _, err := PriceToProtocol(p)
	if err == nil || !strings.Contains(err.Error(), "uncovered") {
		t.Fatalf("err = %v, want uncovered slot", err)
	}
}

// TestTariffSnapshotFromScreenshotPlan is the settlement half of the same card:
// publishing a plan must also produce the priced snapshot settlement reads,
// with the band on every slot and the total (electricity + service) per kWh.
func TestTariffSnapshotFromScreenshotPlan(t *testing.T) {
	p := screenshotPlan()
	p.TenantID, p.StationID, p.DeviceType = "T1", "DZ", "yunkuaichong-v1.6"
	eff := time.Unix(1765000000, 0)
	tv, err := TariffSnapshot(p, eff)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateTariff(tv); err != nil {
		t.Fatalf("snapshot fails its own validation: %v", err)
	}
	if tv.ID != "tv-"+p.ID {
		t.Errorf("id = %s", tv.ID)
	}
	if tv.TenantID != "T1" || tv.StationID != "DZ" || !tv.Effective.Equal(eff) {
		t.Errorf("scope = %s/%s/%v", tv.TenantID, tv.StationID, tv.Effective)
	}
	if len(tv.Slots) != 48 {
		t.Fatalf("slots = %d", len(tv.Slots))
	}
	// 谷 0.6000+0.1800, 平 0.8800+0.1500, 峰 1.1950+0.0950 (Yuan * 1e5).
	want := map[Period]struct {
		price string
		slots []int
	}{
		PeriodValley: {"0.78000", []int{0, 13, 22, 27}},  // 00:00-07:00 + 11:00-14:00
		PeriodFlat:   {"1.03000", []int{14, 21, 28, 31}}, // 07:00-11:00 + 14:00-16:00
		PeriodPeak:   {"1.29000", []int{32, 44}},         // 16:00-22:30
	}
	for period, exp := range want {
		price := money.MustParsePrice(exp.price)
		for _, i := range exp.slots {
			if tv.Slots[i].Period != period {
				t.Errorf("slot %d period = %s, want %s", i, tv.Slots[i].Period, period)
			}
			if tv.Slots[i].Price != price {
				t.Errorf("slot %d price = %s, want %s", i, tv.Slots[i].Price, price)
			}
		}
	}
	// 22:30-24:00 is flat.
	for _, i := range []int{45, 46, 47} {
		if tv.Slots[i].Period != PeriodFlat || tv.Slots[i].Price != money.MustParsePrice("1.03000") {
			t.Errorf("slot %d = %s/%s, want flat/1.03000",
				i, tv.Slots[i].Period, tv.Slots[i].Price)
		}
	}
}
