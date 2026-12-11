// Command ykc-sim is a virtual YunKuaiChong V1.6 charging pile for integration
// testing. It connects to the gateway as a real pile would, walks through
// login, heartbeat, telemetry and a transaction record, and can stay online to
// answer every downlink command defined by the standard_v16 profile.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-iot-gateway/adapter-yunkuaichong/protocol"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8768", "gateway TCP address")
	device := flag.String("device", "55031412782301", "device id (14 BCD digits)")
	gun := flag.Int("gun", 1, "gun number")
	priceStr := flag.String("price", "0.60000", "tariff price Yuan/kWh the pile bills at (5 decimals)")
	minutesAgo := flag.Int("minutes-ago", 0, "charge start time offset in minutes (simulates a delayed offline bill)")
	listen := flag.Bool("listen", false, "stay online and answer downlink frames")
	parked := flag.Bool("parked", false, "report plugged but not charging (car parked, gun inserted)")
	hold := flag.Duration("hold", 0, "stay online this long sending heartbeats after telemetry, no bill")
	mode := flag.String("mode", string(protocol.ModeStandard), "protocol profile: standard_v16 or custom_compat")
	bcdOrder := flag.String("bcd-order", "", "device-id nibble order: high|low (default follows mode)")
	flag.Parse()

	cfg := protocol.ConfigFromMode(*mode)
	order := *bcdOrder
	if order == "" {
		if cfg.SwapBCD {
			order = "low"
		} else {
			order = "high"
		}
	}
	if err := protocol.SetBCDOrder(order); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("profile=%s bcd-order=%s telemetry-len=%d\n", cfg.Mode, order, cfg.TelemetryLen)

	conn, err := net.Dial("tcp", *addr)
	if err != nil {
		log.Fatalf("connect: %v", err)
	}
	defer conn.Close()
	fmt.Printf("connected to %s as device %s gun %d\n", *addr, *device, *gun)

	pile := NewPile(conn, cfg, *device, byte(*gun), parsePriceUnits(*priceStr))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := pile.Login(); err != nil {
		log.Fatalf("login: %v", err)
	}

	if *listen {
		_ = conn.SetReadDeadline(time.Time{})
		fmt.Println("listen mode: answering downlink frames (Ctrl+C to stop)")
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := pile.Serve(ctx); err != nil {
			log.Printf("listen ended: %v", err)
		}
		return
	}

	pile.tradeNo = pile.newTradeNo()
	pile.energy = 5000 // 0.5 kWh
	pile.amount = uint32((uint64(pile.PriceUnits) * uint64(pile.energy)) / 100000)
	pile.seconds = 300
	pile.charging = !*parked
	pile.contactor = !*parked

	// 2. realtime telemetry first: this is what latches charging/occupied
	if err := pile.Telemetry(); err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	// 3. keep beating after telemetry, like a real pile does during a session.
	// A heartbeat must never reset the latched charging/occupied state.
	if err := pile.Heartbeat(); err != nil {
		log.Fatalf("heartbeat: %v", err)
	}
	if *hold > 0 {
		fmt.Printf("holding %s (heartbeat every 5s, no bill)\n", *hold)
		deadline := time.Now().Add(*hold)
		for time.Now().Before(deadline) {
			time.Sleep(5 * time.Second)
			// The read deadline is absolute (set once before login); refresh it
			// so a long hold does not trip on the original 5s window.
			_ = pile.Conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			if err := pile.Heartbeat(); err != nil {
				log.Fatalf("heartbeat: %v", err)
			}
		}
		fmt.Println("hold complete")
		return
	}
	// 4. transaction record (settles the session and returns the gun to idle)
	if err := pile.Transaction(*minutesAgo); err != nil {
		log.Fatalf("transaction: %v", err)
	}
	fmt.Println("flow complete")
	time.Sleep(500 * time.Millisecond)
}

// parsePriceUnits converts a decimal Yuan string with up to 5 decimals into
// 1e-5 Yuan integer units, without using floating point.
func parsePriceUnits(s string) uint32 {
	var intPart, frac uint64
	var seenDot bool
	digitsAfter := 0
	for _, c := range s {
		if c == '.' {
			seenDot = true
			continue
		}
		if c < '0' || c > '9' {
			continue
		}
		d := uint64(c - '0')
		if seenDot {
			if digitsAfter < 5 {
				frac = frac*10 + d
				digitsAfter++
			}
		} else {
			intPart = intPart*10 + d
		}
	}
	for digitsAfter < 5 {
		frac *= 10
		digitsAfter++
	}
	return uint32(intPart*100000 + frac)
}
