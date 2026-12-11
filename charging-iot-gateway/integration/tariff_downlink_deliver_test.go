package integration

import (
	"context"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/protocol"
)

// sender captures the 0x58 bodies the downlink would put on the wire.
type sender struct {
	bodies map[string][]byte
}

func (s *sender) SendTariffModel(deviceID string, body []byte) error {
	if s.bodies == nil {
		s.bodies = make(map[string][]byte)
	}
	s.bodies[deviceID] = body
	return nil
}

func deliverFixture(t *testing.T) (*TariffDownlink, *sender, *storage.MemoryRegistryStore) {
	t.Helper()
	ctx := context.Background()
	reg := storage.NewMemoryRegistryStore()
	plans := storage.NewMemoryPricePlanStore()

	for _, id := range []string{"55031412782301", "55031412782303", "55031412788999"} {
		dt := ""
		if id == "55031412788999" {
			dt = "DC240" // explicit, unrelated model
		}
		if err := reg.SaveDevice(ctx, storage.Device{
			DeviceID: id, TenantID: "T1", StationID: "DZ",
			Protocol: "yunkuaichong-v1.6", DeviceType: dt, GunCount: 2,
		}); err != nil {
			t.Fatal(err)
		}
	}

	plan := storage.PricePlan{
		ID: "pp-dz-1", TenantID: "T1", StationID: "DZ",
		DeviceType: "yunkuaichong-v1.6", EffectiveAt: time.Now(), EffectiveNow: true,
		Status: "valid", Source: "manual", Operator: "admin", ModelCode: 1,
		Segments: []storage.PriceSegment{
			{Seq: 1, StartMin: 0, EndMin: 420, Period: storage.PeriodValley,
				ElecPrice: money.MustParsePrice("0.6"), ServicePrice: money.MustParsePrice("0.18")},
			{Seq: 2, StartMin: 420, EndMin: 1440, Period: storage.PeriodFlat,
				ElecPrice: money.MustParsePrice("0.88"), ServicePrice: money.MustParsePrice("0.15")},
		},
	}
	if err := plans.Save(ctx, plan); err != nil {
		t.Fatal(err)
	}
	snd := &sender{}
	return NewTariffDownlink(snd, reg, plans, nil), snd, reg
}

// A pile is registered with a protocol but no device model string. Deliver must
// still reach it: requiring an exact device_type match made the button a no-op
// (sent:0) and the pile kept showing its stale local price card.
func TestDeliverReachesDeviceWithoutDeviceType(t *testing.T) {
	d, snd, _ := deliverFixture(t)
	res, err := d.Deliver(context.Background(), "pp-dz-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := snd.bodies["55031412782301"]; !ok {
		t.Fatalf("pile 55031412782301 not targeted (targeted=%v skipped=%v)",
			res.Targeted, res.Skipped)
	}
	if _, ok := snd.bodies["55031412782303"]; !ok {
		t.Fatalf("pile 55031412782303 not targeted (targeted=%v)", res.Targeted)
	}
	if _, ok := snd.bodies["55031412788999"]; ok {
		t.Fatal("a device with a different explicit device type must not be targeted")
	}
	if res.Sent != 2 {
		t.Fatalf("sent = %d", res.Sent)
	}
}

// The frame itself must carry the price card: model 0001, valley 0.60000 +
// 0.18000 and flat 0.88000 + 0.15000 at 1e-5 Yuan, 48 half-hour band codes.
func TestDeliverBuildsSpecModelFrame(t *testing.T) {
	d, snd, _ := deliverFixture(t)
	if _, err := d.Deliver(context.Background(), "pp-dz-1"); err != nil {
		t.Fatal(err)
	}
	body := snd.bodies["55031412782301"]
	if len(body) != protocol.TariffBodyLen {
		t.Fatalf("0x58 body = %d bytes, want %d", len(body), protocol.TariffBodyLen)
	}
	m, err := protocol.ParseTariffModel(body)
	if err != nil {
		t.Fatal(err)
	}
	if m.ModelCode != 1 {
		t.Errorf("model code = %d, want 1", m.ModelCode)
	}
	if m.Rates.ValleyElec != 60000 || m.Rates.ValleyService != 18000 {
		t.Errorf("valley = %d/%d, want 60000/18000", m.Rates.ValleyElec, m.Rates.ValleyService)
	}
	if m.Rates.FlatElec != 88000 || m.Rates.FlatService != 15000 {
		t.Errorf("flat = %d/%d, want 88000/15000", m.Rates.FlatElec, m.Rates.FlatService)
	}
	// 00:00-07:00 = 14 valley slots, the rest flat; band code 3 = valley, 2 = flat.
	if m.Slots[0] != 3 || m.Slots[13] != 3 || m.Slots[14] != 2 {
		t.Errorf("slots = %v..%v, want valley then flat", m.Slots[0], m.Slots[14])
	}
}
