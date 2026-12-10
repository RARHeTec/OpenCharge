package main

// Pile is a virtual YunKuaiChong V1.6 pile. It owns one TCP connection and a
// single frame splitter for its whole lifetime; creating a splitter per read
// would drop cached bytes when several frames arrive in one TCP segment.

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/protocol"
)

type Pile struct {
	Conn       net.Conn
	Cfg        protocol.Config
	Seq        uint16
	DeviceID   string
	Gun        byte
	GunCount   byte
	Firmware   string
	PriceUnits uint32 // 1e-5 Yuan/kWh

	splitter *protocol.Splitter
	tradeNo   []byte
	energy    uint32
	amount    uint32
	seconds   int
	charging  bool
	plugged   bool
	contactor bool
	fault     uint16
	cards     map[string]struct{}
	Rebooting bool
}

func NewPile(conn net.Conn, cfg protocol.Config, deviceID string, gun byte, priceUnits uint32) *Pile {
	p := &Pile{
		Conn:       conn,
		Cfg:        cfg,
		Seq:        uint16(time.Now().UnixNano()),
		DeviceID:   deviceID,
		Gun:        gun,
		GunCount:   2,
		Firmware:   "v1.6.0",
		PriceUnits: priceUnits,
		splitter:   protocol.NewSplitter(conn),
		plugged:    true,
		cards:      make(map[string]struct{}),
	}
	return p
}

func (p *Pile) nextSeq() uint16 {
	p.Seq++
	return p.Seq
}

func (p *Pile) sendWithSeq(seq uint16, typ byte, body []byte) error {
	wire := protocol.Encode(seq, false, typ, body)
	fmt.Printf("-> type=0x%02X seq=%d len=%d hex=%X\n", typ, seq, len(wire), wire)
	_, err := p.Conn.Write(wire)
	return err
}

func (p *Pile) send(typ byte, body []byte) error {
	return p.sendWithSeq(p.nextSeq(), typ, body)
}

func (p *Pile) recv() (protocol.Frame, error) {
	wire, err := p.splitter.NextFrame()
	if err != nil {
		return protocol.Frame{}, err
	}
	f, err := protocol.Decode(wire)
	if err != nil {
		return protocol.Frame{}, err
	}
	fmt.Printf("<- type=0x%02X seq=%d body=%X\n", f.Type, f.Seq, f.Body)
	return f, nil
}

func (p *Pile) recvWant(want byte) (protocol.Frame, error) {
	f, err := p.recv()
	if err != nil {
		return f, err
	}
	if f.Type != want {
		return f, fmt.Errorf("ykc-sim: want ack 0x%02X, got 0x%02X", want, f.Type)
	}
	return f, nil
}

// Login sends 0x01 and waits for 0x02.
func (p *Pile) Login() error {
	body := make([]byte, 30)
	copy(body[:7], protocol.DeviceBCD(p.DeviceID))
	body[7] = 0x00 // DC pile
	body[8] = p.GunCount
	body[9] = 0x10 // V1.6
	fw := []byte(p.Firmware)
	if len(fw) > 8 {
		fw = fw[:8]
	}
	copy(body[10:18], fw)
	body[18] = 0x01 // LAN
	body[29] = 0x04 // operator other
	if err := p.send(protocol.TypeLogin, body); err != nil {
		return err
	}
	f, err := p.recvWant(protocol.TypeLoginAck)
	if err != nil {
		return err
	}
	if len(f.Body) < 8 || f.Body[7] != 0x00 {
		return fmt.Errorf("ykc-sim: login rejected, result=0x%X", f.Body[len(f.Body)-1])
	}
	return nil
}

// Heartbeat sends 0x03 and waits for 0x04.
func (p *Pile) Heartbeat() error {
	body := append(append([]byte(nil), protocol.DeviceBCD(p.DeviceID)...), p.Gun, 0x00)
	if err := p.send(protocol.TypeHeartbeat, body); err != nil {
		return err
	}
	_, err := p.recvWant(protocol.TypeHeartbeatAck)
	return err
}

func (p *Pile) newTradeNo() []byte {
	txn, _ := protocol.GenerateTradeNo(p.DeviceID, int(p.Gun), p.Seq, time.Now())
	return txn
}

func (p *Pile) sample() protocol.TelemetrySample {
	return protocol.TelemetrySample{
		TradeNo:         p.tradeNo,
		PileID:          p.DeviceID,
		GunNo:           p.Gun,
		Online:          true,
		FaultCode:       p.fault,
		Charging:        p.charging,
		ContactorClosed: p.contactor,
		Plugged:         p.plugged,
		VoltageTenths:   1000, // 100.0 V
		CurrentTenths:   720,  // 72.0 A
		GunTempOffset:   75,   // 25 degC + 50
		SOC:             42,
		BatteryTempOff:  68, // 18 degC + 50
		ChargedSeconds:  p.seconds,
		RemainMinutes:   120,
		EnergyUnits:     p.energy,
		LossUnits:       p.energy / 100,
		AmountUnits:     p.amount,
	}
}

// Telemetry sends a 0x13 body sized for the configured profile.
func (p *Pile) Telemetry() error {
	return p.send(protocol.TypeRealtime, protocol.BuildTelemetryBody(p.Cfg, p.sample()))
}

// Transaction sends a 0x3B settlement record and waits for 0x40.
func (p *Pile) Transaction(minutesAgo int) error {
	p.energy = 5000       // 0.5 kWh
	p.amount = uint32((uint64(p.PriceUnits) * uint64(p.energy)) / 100000)
	body := make([]byte, 158)
	copy(body[:16], p.tradeNo)
	copy(body[16:23], protocol.DeviceBCD(p.DeviceID))
	body[23] = p.Gun
	binary.LittleEndian.PutUint32(body[38:42], p.PriceUnits)
	binary.LittleEndian.PutUint32(body[42:46], p.energy)
	binary.LittleEndian.PutUint32(body[50:54], p.amount)  // sharp segment
	binary.LittleEndian.PutUint32(body[112:116], p.energy)
	binary.LittleEndian.PutUint32(body[120:124], p.amount) // total
	start := time.Now().Add(-time.Duration(minutesAgo) * time.Minute)
	copy(body[24:31], protocol.EncodeCP56Time2a(start))
	copy(body[31:38], protocol.EncodeCP56Time2a(time.Now()))
	fmt.Printf("charge start=%s (minutes-ago=%d)\n", start.Format(time.RFC3339), minutesAgo)
	body[141] = 0x01 // app start
	if err := p.send(protocol.TypeTransaction, body); err != nil {
		return err
	}
	_, err := p.recvWant(protocol.TypeTransactionAck)
	return err
}

// Serve reads downlink frames until the connection closes or ctx is cancelled.
func (p *Pile) Serve(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = p.Conn.Close()
		case <-done:
		}
	}()
	defer close(done)

	for {
		wire, err := p.splitter.NextFrame()
		if err != nil {
			if ctx.Err() != nil || err == io.EOF {
				return nil
			}
			return err
		}
		f, err := protocol.Decode(wire)
		if err != nil {
			log.Printf("bad frame: %v", err)
			continue
		}
		fmt.Printf("<- type=0x%02X len=%d body=%X\n", f.Type, len(f.Body), f.Body)
		if err := p.handleDownlink(f); err != nil {
			log.Printf("downlink 0x%02X failed: %v", f.Type, err)
		}
		if p.Rebooting {
			return nil
		}
	}
}

func (p *Pile) handleDownlink(f protocol.Frame) error {
	pileID := protocol.DeviceBCD(p.DeviceID)
	ack := func(typ byte, body []byte) error { return p.sendWithSeq(f.Seq, typ, body) }

	switch f.Type {
	case protocol.TypeLoginAck:
		if len(f.Body) >= 8 {
			fmt.Printf("login ack result=0x%02X\n", f.Body[7])
		}
	case protocol.TypeHeartbeatAck:
		fmt.Println("heartbeat ack")

	case protocol.TypeWorkParamsSet:
		wp, err := protocol.ParseWorkParams(f.Body)
		if err != nil {
			return err
		}
		fmt.Printf("work params allow=%d power=%d%%\n", wp.AllowWork, wp.PowerPercent)
		return ack(protocol.TypeWorkParamsAck, protocol.BuildWorkParamsAckBody(pileID, 0x01))

	case protocol.TypeBalanceUpdate:
		u, err := protocol.ParseBalanceUpdate(f.Body)
		if err != nil {
			return err
		}
		fmt.Printf("balance update gun=%d card=%X amount=%d cents\n", u.GunNo, u.PhysicalCard, u.AmountCents)
		return ack(protocol.TypeBalanceUpdateAck, protocol.BuildBalanceAckBody(pileID, u.PhysicalCard, 0x00))

	case protocol.TypeOfflineCardSync:
		cards, err := protocol.ParseOfflineCardSync(f.Body)
		if err != nil {
			return err
		}
		for _, c := range cards {
			p.cards[string(c.Logical)] = struct{}{}
		}
		fmt.Printf("offline card sync count=%d\n", len(cards))
		return ack(protocol.TypeOfflineCardSyncAck, protocol.BuildOfflineCardAckBody(pileID, 0x00, 0x00))

	case protocol.TypeOfflineCardClear:
		cards, err := protocol.ParseOfflineCardClear(f.Body)
		if err != nil {
			return err
		}
		results := make([]protocol.CardClearEntry, 0, len(cards))
		for _, card := range cards {
			delete(p.cards, string(card))
			results = append(results, protocol.CardClearEntry{Physical: card, Flag: 0x01})
		}
		fmt.Printf("offline card clear count=%d\n", len(cards))
		return ack(protocol.TypeOfflineCardClearAck, protocol.BuildOfflineCardClearAckBody(pileID, results))

	case protocol.TypeOfflineCardQuery:
		cards, err := protocol.ParseOfflineCardQuery(f.Body)
		if err != nil {
			return err
		}
		results := make([]protocol.CardQueryResult, 0, len(cards))
		for _, card := range cards {
			_, exists := p.cards[string(card)]
			b := byte(0x00)
			if exists {
				b = 0x01
			}
			results = append(results, protocol.CardQueryResult{Physical: card, Exists: b})
		}
		fmt.Printf("offline card query count=%d\n", len(cards))
		return ack(protocol.TypeOfflineCardQueryAck, protocol.BuildOfflineCardQueryAckBody(pileID, results))

	case protocol.TypeReadRealtime:
		_, gun, err := protocol.ParseReadRealtime(f.Body)
		if err != nil {
			return err
		}
		fmt.Printf("telemetry poll gun=%d\n", gun)
		return ack(protocol.TypeRealtime, protocol.BuildTelemetryBody(p.Cfg, p.sample()))

	case protocol.TypeRemoteStart:
		rs, err := protocol.ParseRemoteStart(f.Body)
		if err != nil {
			return err
		}
		p.tradeNo = rs.TradeNo
		p.charging, p.plugged, p.contactor = true, true, true
		fmt.Printf("remote start gun=%d balance=%d cents\n", rs.GunNo, rs.BalanceCents)
		return ack(protocol.TypeRemoteStartAck, protocol.BuildRemoteStartAckBody(rs.TradeNo, pileID, rs.GunNo, true))

	case protocol.TypeStartConfirm:
		if p.Cfg.Mode == protocol.ModeCompat {
			// custom_compat reuses 0x32 as a connector lock command.
			action := byte(0x01)
			if len(f.Body) > 8 {
				action = f.Body[8]
			} else if len(f.Body) > 7 {
				action = f.Body[7]
			}
			fmt.Printf("compat lock locked=%t\n", action == 0x01)
			return ack(0x31, pileID)
		}
		sc, err := protocol.ParseStartConfirm(f.Body)
		if err != nil {
			return err
		}
		fmt.Printf("start confirm gun=%d success=%d reason=%d\n", sc.GunNo, sc.Success, sc.Reason)
	case protocol.TypeRemoteStop:
		_, gun, err := protocol.ParseRemoteStop(f.Body)
		if err != nil {
			return err
		}
		p.charging, p.contactor = false, false
		fmt.Printf("remote stop gun=%d\n", gun)
		return ack(protocol.TypeRemoteStopAck, protocol.BuildRemoteStopAckBody(p.tradeNo, pileID, gun, true))

	case protocol.TypeTransactionAck:
		_, result, err := protocol.ParseTransactionAck(f.Body)
		if err != nil {
			return err
		}
		fmt.Printf("transaction ack result=0x%02X\n", result)

	case protocol.TypeTariffSet:
		model, err := protocol.ParseTariffModel(f.Body)
		if err != nil {
			fmt.Printf("tariff model parse failed: %v\n", err)
			return ack(protocol.TypeTariffSetAck, protocol.BuildTariffSetAckBody(pileID, false))
		}
		fmt.Printf("tariff model accepted: code=%d valley=%d/%d peak=%d/%d slots=%d\n",
			model.ModelCode, model.Rates.ValleyElec, model.Rates.ValleyService,
			model.Rates.PeakElec, model.Rates.PeakService, len(model.Slots))
		return ack(protocol.TypeTariffSetAck, protocol.BuildTariffSetAckBody(pileID, true))

	case protocol.TypeTariffRequestAck:
		model, err := protocol.ParseTariffModel(f.Body)
		if err != nil {
			return err
		}
		fmt.Printf("tariff model delivered: code=%d\n", model.ModelCode)

	case protocol.TypeReboot:
		fmt.Println("reboot requested")
		p.Rebooting = true
	case protocol.TypeOTA:
		fmt.Printf("ota requested body=%X\n", f.Body)
	}
	return nil
}
