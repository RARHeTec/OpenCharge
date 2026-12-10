package protocol

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"testing"
	"time"
)

func withOrder(t *testing.T, order string) {
	t.Helper()
	if err := SetBCDOrder(order); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetBCDOrder("") })
}

func TestConfigFromMode(t *testing.T) {
	standard := ConfigFromMode("standard_v16")
	if standard.Mode != ModeStandard || standard.SwapBCD || standard.TelemetryLen != 60 || standard.CRCMode != "modbus" {
		t.Fatalf("standard config = %+v", standard)
	}
	compat := ConfigFromMode("custom_compat")
	if compat.Mode != ModeCompat || !compat.SwapBCD || compat.TelemetryLen != 69 {
		t.Fatalf("compat config = %+v", compat)
	}
	if unknown := ConfigFromMode("something_else"); unknown.Mode != ModeCompat {
		t.Fatalf("unknown mode fell back to %s", unknown.Mode)
	}
}

func TestPackBCDAndGenerateTradeNo(t *testing.T) {
	withOrder(t, "high")
	got := PackBCD("12345678901234", 7)
	if hex.EncodeToString(got) != "12345678901234" {
		t.Fatalf("pack = %X", got)
	}
	packed, digits := GenerateTradeNo("55031412782305", 2, 7, time.Date(2026, 12, 10, 16, 9, 46, 0, time.UTC))
	if digits != "55031412782305022612101609460007" {
		t.Fatalf("trade digits = %s", digits)
	}
	if len(packed) != 16 {
		t.Fatalf("trade bytes = %d", len(packed))
	}
	if !bytes.Equal(packed, PackBCD(digits, 16)) {
		t.Fatalf("trade bcd mismatch: %X", packed)
	}
}

func TestBuildTelemetryBodyStandardV16(t *testing.T) {
	withOrder(t, "high")
	s := TelemetrySample{
		TradeNo:         PackBCD("1234567890123456", 16),
		PileID:          "55031412782305",
		GunNo:           1,
		Online:          true,
		Charging:        true,
		ContactorClosed: true,
		Plugged:         true,
		VoltageTenths:   1000,
		CurrentTenths:   720,
		GunTempOffset:   75,
		SOC:             42,
		BatteryTempOff:  68,
		ChargedSeconds:  300,
		RemainMinutes:   120,
		EnergyUnits:     5000,
		LossUnits:       50,
		AmountUnits:     3000,
	}
	body := BuildTelemetryBody(ConfigFromMode("standard_v16"), s)
	if len(body) != 60 {
		t.Fatalf("standard telemetry length = %d, want 60", len(body))
	}
	if body[24] != 0x03 || body[25] != 0x01 || body[26] != 0x01 {
		t.Fatalf("state bytes = %X %X %X", body[24], body[25], body[26])
	}
	if got := binary.LittleEndian.Uint16(body[27:29]); got != 1000 {
		t.Errorf("voltage = %d", got)
	}
	if body[40] != 42 || body[41] != 68 {
		t.Errorf("soc/battery = %d/%d", body[40], body[41])
	}
	if got := binary.LittleEndian.Uint16(body[42:44]); got != 5 {
		t.Errorf("charge minutes = %d", got)
	}
	if got := binary.LittleEndian.Uint32(body[46:50]); got != 5000 {
		t.Errorf("energy = %d", got)
	}
	if got := binary.LittleEndian.Uint16(body[58:60]); got != 0 {
		t.Errorf("fault = %X", got)
	}
	faulted := s
	faulted.FaultCode = 0x1234
	if got := BuildTelemetryBody(ConfigFromMode("standard_v16"), faulted); got[24] != 0x01 {
		t.Errorf("fault should override state, got 0x%02X", got[24])
	}
	parsed, err := ParseRealtime(body)
	if err != nil {
		t.Fatalf("ParseRealtime rejected 60-byte standard body: %v", err)
	}
	if parsed.State != 3 || parsed.Plugged != 1 || parsed.EnergyUnits != 5000 {
		t.Fatalf("parsed = %+v", parsed)
	}

	compat := BuildTelemetryBody(ConfigFromMode("custom_compat"), s)
	if len(compat) != 69 {
		t.Fatalf("compat telemetry length = %d, want 69", len(compat))
	}
	if compat[41] != 70 {
		t.Errorf("compat battery offset = %d, want 70", compat[41])
	}
}

func TestWorkParamsAndBalanceAcks(t *testing.T) {
	withOrder(t, "high")
	pile := DeviceBCD("55031412782305")
	wp, err := ParseWorkParams(append(append([]byte(nil), pile...), 0x01, 0x64))
	if err != nil || wp.AllowWork != 0x01 || wp.PowerPercent != 100 {
		t.Fatalf("work params = %+v err=%v", wp, err)
	}
	ack := BuildWorkParamsAckBody(pile, 0x01)
	if len(ack) != 8 || ack[7] != 0x01 {
		t.Fatalf("0x51 ack = %X", ack)
	}

	card := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	body := append(append([]byte(nil), pile...), 0x02)
	body = append(body, card...)
	var bal [4]byte
	binary.LittleEndian.PutUint32(bal[:], 12345)
	body = append(body, bal[:]...)
	u, err := ParseBalanceUpdate(body)
	if err != nil || u.GunNo != 2 || u.AmountCents != 12345 || !bytes.Equal(u.PhysicalCard, card) {
		t.Fatalf("balance update = %+v err=%v", u, err)
	}
	balanceAck := BuildBalanceAckBody(pile, card, 0x00)
	if len(balanceAck) != 16 || balanceAck[15] != 0x00 {
		t.Fatalf("0x41 ack = %X", balanceAck)
	}
}

func TestOfflineCardRoundTrip(t *testing.T) {
	withOrder(t, "high")
	pile := DeviceBCD("55031412782305")
	logical := []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88}
	physical := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}

	syncBody := append(append([]byte(nil), pile...), 0x01)
	syncBody = append(syncBody, logical...)
	syncBody = append(syncBody, physical...)
	cards, err := ParseOfflineCardSync(syncBody)
	if err != nil || len(cards) != 1 || !bytes.Equal(cards[0].Logical, logical) {
		t.Fatalf("sync cards = %+v err=%v", cards, err)
	}
	if ack := BuildOfflineCardAckBody(pile, 0x00, 0x00); len(ack) != 9 {
		t.Fatalf("0x43 ack len = %d", len(ack))
	}

	clearBody := append(append([]byte(nil), pile...), 0x01)
	clearBody = append(clearBody, physical...)
	cleared, err := ParseOfflineCardClear(clearBody)
	if err != nil || len(cleared) != 1 || !bytes.Equal(cleared[0], physical) {
		t.Fatalf("clear cards = %X err=%v", cleared, err)
	}
	clearAck := BuildOfflineCardClearAckBody(pile, []CardClearEntry{{Physical: physical, Flag: 0x01}})
	if len(clearAck) != 17 || clearAck[15] != 0x01 || clearAck[16] != 0x00 {
		t.Fatalf("0x45 ack len=%d tail=%X", len(clearAck), clearAck[15:])
	}

	queryAck := BuildOfflineCardQueryAckBody(pile, []CardQueryResult{{Physical: physical, Exists: 0x01}})
	if len(queryAck) != 16 || queryAck[15] != 0x01 {
		t.Fatalf("0x47 ack len=%d tail=%X", len(queryAck), queryAck[15:])
	}
}

func TestRemoteStartAndConfirmParsing(t *testing.T) {
	withOrder(t, "high")
	txn := PackBCD("1234567890123456", 16)
	body := append([]byte(nil), txn...)
	body = append(body, DeviceBCD("55031412782305")...)
	body = append(body, 0x02)
	body = append(body, make([]byte, 8)...)
	body = append(body, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x00, 0x11)
	var bal [4]byte
	binary.LittleEndian.PutUint32(bal[:], 9999)
	body = append(body, bal[:]...)
	rs, err := ParseRemoteStart(body)
	if err != nil || rs.GunNo != 2 || rs.BalanceCents != 9999 || !bytes.Equal(rs.PhysicalCard[0:8], []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x00, 0x11}) {
		t.Fatalf("remote start = %+v err=%v", rs, err)
	}

	confirm := append([]byte(nil), txn...)
	confirm = append(confirm, DeviceBCD("55031412782305")...)
	confirm = append(confirm, 0x02)
	confirm = append(confirm, make([]byte, 8)...)
	confirm = append(confirm, 0x10, 0x27, 0x00, 0x00)
	confirm = append(confirm, 0x01, 0x00)
	sc, err := ParseStartConfirm(confirm)
	if err != nil || sc.Success != 0x01 || sc.BalanceCents != 10000 {
		t.Fatalf("start confirm = %+v err=%v", sc, err)
	}

	ack := BuildRemoteStartAckBody(txn, DeviceBCD("55031412782305"), 2, true)
	if len(ack) != 25 || ack[23] != 0x01 || ack[24] != 0x02 {
		t.Fatalf("0x33 ack = %X", ack)
	}
}

func TestMaintenanceCodesExist(t *testing.T) {
	if TypeReboot != 0x92 || TypeOTA != 0x94 || TypeWorkParamsSet != 0x52 || TypeOfflineCardQueryAck != 0x47 {
		t.Fatal("standard_v16 frame codes drifted")
	}
}
