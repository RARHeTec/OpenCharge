package billing

import (
	"context"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// screenshotTariff is the operator's price card (计费模型 0001):
//
//	谷 0.6000+0.1800 = 0.78000
//	平 0.8800+0.1500 = 1.03000
//	峰 1.1950+0.0950 = 1.29000
//	尖 1.5000+0.2000 = 1.70000
//
// Prices are the total the driver pays (1e-5 Yuan/kWh), and every slot carries
// its band because a 0x3B record only splits energy by band.
func screenshotTariff(t *testing.T, cs storage.TariffStore) {
	t.Helper()
	band := func(i int) (storage.Period, string) {
		switch {
		case i < 14, i >= 22 && i < 28: // 00:00-07:00, 11:00-14:00
			return storage.PeriodValley, "0.78000"
		case i >= 32 && i < 45: // 16:00-22:30
			return storage.PeriodPeak, "1.29000"
		default: // 07:00-11:00, 14:00-16:00, 22:30-24:00
			return storage.PeriodFlat, "1.03000"
		}
	}
	slots := make([]storage.TariffSlot, 48)
	for i := range slots {
		period, price := band(i)
		slots[i] = storage.TariffSlot{Slot: i, Period: period, Price: money.MustParsePrice(price)}
	}
	if err := cs.Save(context.Background(), storage.TariffVersion{
		ID: "TV-DZ", TenantID: "T1", StationID: "DZ",
		Effective: time.Unix(1000, 0), Slots: slots,
	}); err != nil {
		t.Fatal(err)
	}
}

func screenshotFixture(t *testing.T) *SettlementService {
	t.Helper()
	orders := storage.NewMemoryOrderStore()
	tariffs := storage.NewMemoryTariffStore()
	wallets := storage.NewMemoryWalletStore()
	audits := storage.NewMemoryAuditStore()
	screenshotTariff(t, tariffs)
	if err := wallets.Save(context.Background(), storage.Wallet{
		UserID: "U1", TenantID: "T1", Principal: money.MustParseYuan("200"),
	}); err != nil {
		t.Fatal(err)
	}
	return NewSettlementService(orders, tariffs, wallets, audits,
		WithIDGenerator(func() string { return "ord-dz-1" }),
		WithClock(func() time.Time { return time.Unix(2000, 0) }),
		WithAutoLimit(money.MustParseYuan("500")),
	)
}

// A device bill reports energy per band only, so settlement must price it by
// band. The historical defect wired 峰 to slot 1 and 平 to slot 3 — both inside
// the 00:00-01:30 valley window — so every band was billed at 0.78.
func TestRepriceUsesBandPriceNotSlotIndex(t *testing.T) {
	svc := screenshotFixture(t)
	bill := Bill{
		TransactionID: "TXN-DZ-1", TenantID: "T1", StationID: "DZ",
		UserID: "U1", DeviceID: "55031412782301", GunNo: 1, TariffVersionID: "TV-DZ",
		EnergyUnits: 170000, // 17 kWh
		// 峰 10 kWh @1.29 = 12.90, 谷 5 kWh @0.78 = 3.90, 平 2 kWh @1.03 = 2.06
		PileAmount:     money.MustParseYuan("18.86"),
		PileSegmentSum: money.MustParseYuan("18.86"),
		Segments: []BillSegment{
			// The bogus slot values the old code shipped must no longer matter.
			{Period: "peak", Slot: 2, EnergyUnits: 100000},
			{Period: "valley", Slot: 0, EnergyUnits: 50000},
			{Period: "flat", Slot: 3, EnergyUnits: 20000},
		},
		TraceID: "trace-dz-1", SettledAt: time.Unix(2000, 0),
	}
	res, err := svc.Settle(context.Background(), bill)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResultSettled {
		t.Fatalf("status = %s reason = %s", res.Status, res.ReasonCode)
	}
	if got := res.PlatformAmount.String(); got != "18.8600" {
		t.Fatalf("platform = %s, want 18.8600 (peak 12.90 + valley 3.90 + flat 2.06)", got)
	}
}

// ToBill now leaves Slot at -1; settlement must still price a banded bill.
func TestRepriceWithoutSlotIndex(t *testing.T) {
	svc := screenshotFixture(t)
	bill := Bill{
		TransactionID: "TXN-DZ-2", TenantID: "T1", StationID: "DZ",
		UserID: "U1", DeviceID: "55031412782301", GunNo: 1, TariffVersionID: "TV-DZ",
		EnergyUnits: 10000,
		PileAmount:     money.MustParseYuan("1.29"),
		PileSegmentSum: money.MustParseYuan("1.29"),
		Segments:       []BillSegment{{Period: "peak", Slot: -1, EnergyUnits: 10000}},
		TraceID:        "trace-dz-2", SettledAt: time.Unix(2000, 0),
	}
	res, err := svc.Settle(context.Background(), bill)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResultSettled || res.PlatformAmount.String() != "1.2900" {
		t.Fatalf("status = %s platform = %s reason = %s",
			res.Status, res.PlatformAmount.String(), res.ReasonCode)
	}
}

// A snapshot that predates the band field can still settle a flat 24h price.
func TestRepriceFallsBackToFlatSnapshot(t *testing.T) {
	orders := storage.NewMemoryOrderStore()
	tariffs := storage.NewMemoryTariffStore()
	wallets := storage.NewMemoryWalletStore()
	audits := storage.NewMemoryAuditStore()
	slots := make([]storage.TariffSlot, 48)
	for i := range slots {
		slots[i] = storage.TariffSlot{Slot: i, Price: money.MustParsePrice("0.60000")}
	}
	if err := tariffs.Save(context.Background(), storage.TariffVersion{
		ID: "V-FLAT", TenantID: "T1", StationID: "S1",
		Effective: time.Unix(1000, 0), Slots: slots,
	}); err != nil {
		t.Fatal(err)
	}
	if err := wallets.Save(context.Background(), storage.Wallet{
		UserID: "U1", TenantID: "T1", Principal: money.MustParseYuan("10"),
	}); err != nil {
		t.Fatal(err)
	}
	svc := NewSettlementService(orders, tariffs, wallets, audits,
		WithIDGenerator(func() string { return "ord-flat" }),
		WithClock(func() time.Time { return time.Unix(2000, 0) }))

	bill := Bill{
		TransactionID: "TXN-FLAT", TenantID: "T1", StationID: "S1",
		UserID: "U1", TariffVersionID: "V-FLAT", EnergyUnits: 20000,
		PileAmount:     money.MustParseYuan("1.20"),
		PileSegmentSum: money.MustParseYuan("1.20"),
		Segments:       []BillSegment{{Period: "peak", Slot: -1, EnergyUnits: 20000}},
	}
	res, err := svc.Settle(context.Background(), bill)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResultSettled || res.PlatformAmount.String() != "1.2000" {
		t.Fatalf("status = %s platform = %s", res.Status, res.PlatformAmount.String())
	}
}

// A banded snapshot must never silently price a foreign band: no guessing.
func TestRepriceRejectsUnknownBand(t *testing.T) {
	svc := screenshotFixture(t)
	bill := Bill{
		TransactionID: "TXN-DZ-3", TenantID: "T1", StationID: "DZ",
		UserID: "U1", TariffVersionID: "TV-DZ", EnergyUnits: 1000,
		PileAmount:     money.MustParseYuan("0.10"),
		PileSegmentSum: money.MustParseYuan("0.10"),
		Segments:       []BillSegment{{Period: "super-peak", Slot: -1, EnergyUnits: 1000}},
	}
	res, err := svc.Settle(context.Background(), bill)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResultException || res.ReasonCode != ReasonNoTariff {
		t.Fatalf("status = %s reason = %s, want exception/%s",
			res.Status, res.ReasonCode, ReasonNoTariff)
	}
}
