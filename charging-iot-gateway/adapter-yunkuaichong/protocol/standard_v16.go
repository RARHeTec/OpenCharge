package protocol

// Reference: ykc_protocol.py ProtocolConfig / YKCProtocolCodec, mode
// "standard_v16". Keep field offsets and byte order identical to that codec so
// the Go virtual pile is wire-compatible with the Python integration harness.

import (
	"encoding/binary"
	"fmt"
	"strings"
	"time"
)

// Mode selects one of the two profiles exposed by the reference codec.
type Mode string

const (
	ModeStandard Mode = "standard_v16"
	ModeCompat   Mode = "custom_compat"
)

// Config mirrors ProtocolConfig.from_mode in the reference codec.
// Standard V1.6 uses high-nibble-first BCD, Modbus CRC and a 60-byte 0x13 body.
// The legacy gateway profile swaps BCD nibbles and emits a 69-byte 0x13 body.
type Config struct {
	Mode         Mode
	SwapBCD      bool
	CRCMode      string
	TelemetryLen int
}

// ConfigFromMode returns the profile for name. Unknown names fall back to
// custom_compat, matching the reference codec's set_mode behaviour.
func ConfigFromMode(name string) Config {
	if strings.EqualFold(strings.TrimSpace(name), string(ModeStandard)) {
		return Config{Mode: ModeStandard, SwapBCD: false, CRCMode: "modbus", TelemetryLen: 60}
	}
	return Config{Mode: ModeCompat, SwapBCD: true, CRCMode: "modbus", TelemetryLen: 69}
}

// PackBCD packs decimal digits into byteLen BCD bytes using the configured
// global nibble order. Non-digits are dropped; short input is zero-padded on
// the left and long input is truncated on the left.
func PackBCD(s string, byteLen int) []byte {
	digits := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			digits = append(digits, s[i]-'0')
		}
	}
	for len(digits) < byteLen*2 {
		digits = append([]byte{0}, digits...)
	}
	if len(digits) > byteLen*2 {
		digits = digits[len(digits)-byteLen*2:]
	}
	out := make([]byte, byteLen)
	for i := 0; i < byteLen; i++ {
		out[i] = joinNibbles(digits[i*2], digits[i*2+1])
	}
	return out
}

// GenerateTradeNo builds the standard 16-byte BCD transaction id:
// 14-digit pile id + 2-digit gun + yyMMddHHmmss + 4-digit sequence.
// The returned string is the unpacked 32-digit decimal form (for logging).
func GenerateTradeNo(pileID string, gunNo int, seq uint16, at time.Time) ([]byte, string) {
	pileDigits := ""
	for _, c := range pileID {
		if c >= '0' && c <= '9' {
			pileDigits += string(c)
		}
	}
	for len(pileDigits) < 14 {
		pileDigits = "0" + pileDigits
	}
	if len(pileDigits) > 14 {
		pileDigits = pileDigits[len(pileDigits)-14:]
	}
	digits := fmt.Sprintf("%s%02d%s%04d", pileDigits, gunNo&0xFF, at.Format("060102150405"), seq&0xFFFF)
	return PackBCD(digits, 16), digits
}

// TelemetrySample carries already-scaled integer values so no floating point
// is involved in a frame that may later feed settlement logic.
type TelemetrySample struct {
	TradeNo         []byte
	PileID          string
	GunNo           byte
	Online          bool
	FaultCode       uint16
	Charging        bool
	ContactorClosed bool
	Plugged         bool
	VoltageTenths   uint16 // 0.1 V
	CurrentTenths   uint16 // 0.1 A
	GunTempOffset   byte   // gun temperature + 50
	SOC             byte   // 0..100
	BatteryTempOff  byte   // battery temperature + 50
	ChargedSeconds  int
	RemainMinutes   int
	EnergyUnits     uint32 // 0.0001 kWh
	LossUnits       uint32 // 0.0001 kWh
	AmountUnits     uint32 // 0.0001 Yuan
}

// BuildTelemetryBody builds the 0x13 body. Standard V1.6 uses 60 bytes; the
// compat profile keeps the historical 69-byte layout with trailing zeroes.
// In compat mode the battery temperature offset is +52 instead of +50, as in
// the reference codec.
func BuildTelemetryBody(cfg Config, s TelemetrySample) []byte {
	n := cfg.TelemetryLen
	if n == 0 {
		n = 69
	}
	rt := make([]byte, n)
	if len(s.TradeNo) > 0 {
		copy(rt[0:16], s.TradeNo[:16])
	}
	copy(rt[16:23], DeviceBCD(s.PileID))
	rt[23] = s.GunNo
	switch {
	case !s.Online:
		rt[24] = 0x00
	case s.FaultCode != 0:
		rt[24] = 0x01
	case s.Charging:
		rt[24] = 0x03
	default:
		rt[24] = 0x02 // idle
	}
	if s.ContactorClosed {
		rt[25] = 0x01
	}
	if s.Plugged {
		rt[26] = 0x01
	}
	binary.LittleEndian.PutUint16(rt[27:29], s.VoltageTenths)
	binary.LittleEndian.PutUint16(rt[29:31], s.CurrentTenths)
	if s.GunTempOffset > 255 {
		rt[31] = 255
	} else {
		rt[31] = s.GunTempOffset
	}
	if cfg.Mode == ModeStandard {
		if s.SOC > 100 {
			rt[40] = 100
		} else {
			rt[40] = s.SOC
		}
		rt[41] = s.BatteryTempOff
	} else {
		rt[40] = s.SOC
		battery := int(s.BatteryTempOff) + 2
		if battery > 255 {
			battery = 255
		}
		rt[41] = byte(battery)
	}
	binary.LittleEndian.PutUint16(rt[42:44], uint16(s.ChargedSeconds/60))
	binary.LittleEndian.PutUint16(rt[44:46], uint16(s.RemainMinutes))
	binary.LittleEndian.PutUint32(rt[46:50], s.EnergyUnits)
	binary.LittleEndian.PutUint32(rt[50:54], s.LossUnits)
	binary.LittleEndian.PutUint32(rt[54:58], s.AmountUnits)
	binary.LittleEndian.PutUint16(rt[58:60], s.FaultCode)
	return rt
}

// ParseReadRealtime parses the 0x12 poll: 7-byte pile id + gun number.
func ParseReadRealtime(body []byte) (pileID string, gunNo byte, err error) {
	if len(body) < 8 {
		return "", 0, fmt.Errorf("ykc: 0x12 body %d bytes, want 8", len(body))
	}
	return DecodeBCD(body[:7]), body[7], nil
}

// WorkParams is the 0x52 work-parameter downlink.
type WorkParams struct {
	PileID       string
	AllowWork    byte // 0x01 allowed
	PowerPercent byte // 1 = 1% of rated output
}

func ParseWorkParams(body []byte) (WorkParams, error) {
	if len(body) < 9 {
		return WorkParams{}, fmt.Errorf("ykc: 0x52 body %d bytes, want 9", len(body))
	}
	return WorkParams{PileID: DecodeBCD(body[:7]), AllowWork: body[7], PowerPercent: body[8]}, nil
}

// BuildWorkParamsAckBody builds the 0x51 ack (pile id + result, 0x01 success).
func BuildWorkParamsAckBody(pileID []byte, result byte) []byte {
	out := make([]byte, 0, 8)
	out = append(out, pileID...)
	return append(out, result)
}

// BalanceUpdate is the 0x42 remote-balance downlink.
type BalanceUpdate struct {
	PileID       string
	GunNo        byte
	PhysicalCard []byte // 8 bytes
	AmountCents  uint32
}

func ParseBalanceUpdate(body []byte) (BalanceUpdate, error) {
	if len(body) < 20 {
		return BalanceUpdate{}, fmt.Errorf("ykc: 0x42 body %d bytes, want 20", len(body))
	}
	card := append([]byte(nil), body[8:16]...)
	return BalanceUpdate{
		PileID:       DecodeBCD(body[:7]),
		GunNo:        body[7],
		PhysicalCard: card,
		AmountCents:  binary.LittleEndian.Uint32(body[16:20]),
	}, nil
}

// BuildBalanceUpdateBody builds the 0x42 body: 7-byte BCD pile id, gun number,
// the 8-byte physical card and the new account balance in fen (little endian).
// The pile treats that balance as the spending ceiling of the running
// transaction, so sending a higher value lets a session keep charging after a
// top-up instead of stopping when the old ceiling runs out.
func BuildBalanceUpdateBody(pileID []byte, gun byte, physicalCard []byte, cents uint32) []byte {
	out := make([]byte, 0, 20)
	id := make([]byte, 7)
	copy(id, pileID)
	out = append(out, id...)
	out = append(out, gun)
	card := make([]byte, 8)
	copy(card, physicalCard)
	out = append(out, card...)
	var bal [4]byte
	binary.LittleEndian.PutUint32(bal[:], cents)
	return append(out, bal[:]...)
}

// BuildBalanceAckBody builds the 0x41 ack: pile id + 8-byte card + result.
// Result: 0x00 success, 0x01 bad device id, 0x02 bad card number.
func BuildBalanceAckBody(pileID, physicalCard []byte, result byte) []byte {
	out := make([]byte, 0, 16)
	out = append(out, pileID...)
	card := make([]byte, 8)
	copy(card, physicalCard)
	out = append(out, card...)
	return append(out, result)
}

// CardSyncEntry is one logical/physical card pair in a 0x44 downlink.
type CardSyncEntry struct {
	Logical, Physical []byte
}

func ParseOfflineCardSync(body []byte) ([]CardSyncEntry, error) {
	if len(body) < 8 {
		return nil, fmt.Errorf("ykc: 0x44 body %d bytes, want 8", len(body))
	}
	count := int(body[7])
	if len(body) != 8+16*count {
		return nil, fmt.Errorf("ykc: 0x44 has %d cards but body is %d bytes", count, len(body))
	}
	out := make([]CardSyncEntry, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, CardSyncEntry{
			Logical:  append([]byte(nil), body[8+16*i:16+16*i]...),
			Physical: append([]byte(nil), body[16+16*i:24+16*i]...),
		})
	}
	return out, nil
}

// BuildOfflineCardAckBody builds the 0x43 ack (pile id + result + reason).
func BuildOfflineCardAckBody(pileID []byte, result, reason byte) []byte {
	out := make([]byte, 0, 9)
	out = append(out, pileID...)
	return append(out, result, reason)
}

// CardClearEntry is one result row of a 0x45 ack.
type CardClearEntry struct {
	Physical     []byte
	Flag, Reason byte
}

// ParseOfflineCardClear parses the 0x46 downlink: pile id + N × 8-byte card.
func ParseOfflineCardClear(body []byte) ([][]byte, error) {
	if len(body) < 8 {
		return nil, fmt.Errorf("ykc: 0x46 body %d bytes, want 8", len(body))
	}
	count := int(body[7])
	if len(body) != 8+8*count {
		return nil, fmt.Errorf("ykc: 0x46 has %d cards but body is %d bytes", count, len(body))
	}
	out := make([][]byte, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, append([]byte(nil), body[8+8*i:16+8*i]...))
	}
	return out, nil
}

func BuildOfflineCardClearAckBody(pileID []byte, results []CardClearEntry) []byte {
	out := make([]byte, 0, 7+10*len(results))
	out = append(out, pileID...)
	for _, r := range results {
		card := make([]byte, 8)
		copy(card, r.Physical)
		out = append(out, card...)
		out = append(out, r.Flag, r.Reason)
	}
	return out
}

// CardQueryResult is one result row of a 0x47 ack.
type CardQueryResult struct {
	Physical []byte
	Exists   byte
}

// ParseOfflineCardQuery parses the 0x48 downlink: pile id + N × 8-byte card.
func ParseOfflineCardQuery(body []byte) ([][]byte, error) {
	if len(body) < 8 {
		return nil, fmt.Errorf("ykc: 0x48 body %d bytes, want 8", len(body))
	}
	count := int(body[7])
	if len(body) != 8+8*count {
		return nil, fmt.Errorf("ykc: 0x48 has %d cards but body is %d bytes", count, len(body))
	}
	out := make([][]byte, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, append([]byte(nil), body[8+8*i:16+8*i]...))
	}
	return out, nil
}

func BuildOfflineCardQueryAckBody(pileID []byte, results []CardQueryResult) []byte {
	out := make([]byte, 0, 7+9*len(results))
	out = append(out, pileID...)
	for _, r := range results {
		card := make([]byte, 8)
		copy(card, r.Physical)
		out = append(out, card...)
		out = append(out, r.Exists)
	}
	return out
}

// RemoteStart is the 0x34 downlink.
type RemoteStart struct {
	TradeNo      []byte
	GunNo        byte
	LogicalCard  []byte
	PhysicalCard []byte
	BalanceCents uint32
}

func ParseRemoteStart(body []byte) (RemoteStart, error) {
	if len(body) < 44 {
		return RemoteStart{}, fmt.Errorf("ykc: 0x34 body %d bytes, want 44", len(body))
	}
	return RemoteStart{
		TradeNo:      append([]byte(nil), body[0:16]...),
		GunNo:        body[23],
		LogicalCard:  append([]byte(nil), body[24:32]...),
		PhysicalCard: append([]byte(nil), body[32:40]...),
		BalanceCents: binary.LittleEndian.Uint32(body[40:44]),
	}, nil
}

// StartConfirm is the 0x32 confirmation in standard_v16 mode (not compat).
// The compat profile reuses 0x32 as a lock command, handled separately.
type StartConfirm struct {
	TradeNo      []byte
	GunNo        byte
	LogicalCard  []byte
	BalanceCents uint32
	Success      byte
	Reason       byte
}

func ParseStartConfirm(body []byte) (StartConfirm, error) {
	if len(body) < 38 {
		return StartConfirm{}, fmt.Errorf("ykc: 0x32 body %d bytes, want 38", len(body))
	}
	return StartConfirm{
		TradeNo:      append([]byte(nil), body[0:16]...),
		GunNo:        body[23],
		LogicalCard:  append([]byte(nil), body[24:32]...),
		BalanceCents: binary.LittleEndian.Uint32(body[32:36]),
		Success:      body[36],
		Reason:       body[37],
	}, nil
}

// ParseRemoteStop parses 0x36: 7-byte pile id + gun number.
func ParseRemoteStop(body []byte) (string, byte, error) {
	if len(body) < 8 {
		return "", 0, fmt.Errorf("ykc: 0x36 body %d bytes, want 8", len(body))
	}
	return DecodeBCD(body[:7]), body[7], nil
}

// ParseTransactionAck parses 0x40: 16-byte trade id + result byte.
func ParseTransactionAck(body []byte) ([]byte, byte, error) {
	if len(body) < 17 {
		return nil, 0, fmt.Errorf("ykc: 0x40 body %d bytes, want 17", len(body))
	}
	return append([]byte(nil), body[:16]...), body[16], nil
}

// BuildRemoteStartAckBody builds the 0x33 ack: 16-byte trade id + pile id +
// result + gun. The gateway reads the gun at offset 24, so the gun must come
// after the result byte.
func BuildRemoteStartAckBody(tradeNo, pileID []byte, gun byte, success bool) []byte {
	out := make([]byte, 0, 25)
	txn := make([]byte, 16)
	copy(txn, tradeNo)
	out = append(out, txn...)
	pile := make([]byte, 7)
	copy(pile, pileID)
	out = append(out, pile...)
	if success {
		out = append(out, 0x01)
	} else {
		out = append(out, 0x00)
	}
	return append(out, gun)
}

// BuildRemoteStopAckBody builds the 0x35 ack with the same layout as 0x33.
func BuildRemoteStopAckBody(tradeNo, pileID []byte, gun byte, success bool) []byte {
	return BuildRemoteStartAckBody(tradeNo, pileID, gun, success)
}
