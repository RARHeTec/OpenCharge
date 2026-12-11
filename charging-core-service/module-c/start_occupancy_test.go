package customer

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-common/state"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

const testStartDevice = "55031412782305"

// occupyGun puts a gun in the only state handleStart accepts for a fresh
// start: connector inserted, no transaction yet.
func occupyGun(t *testing.T, f *fixture, gun int) {
	t.Helper()
	if err := f.states.Update(context.Background(), state.ConnectorState{
		DeviceID: testStartDevice, GunNo: gun, Status: "occupied", LastSeen: time.Now(),
	}); err != nil {
		t.Fatalf("occupy gun %d: %v", gun, err)
	}
}

func startGun(t *testing.T, f *fixture, token string, gun int) (int, map[string]any) {
	t.Helper()
	return f.do(t, http.MethodPost, "/api/c/charge/start", token,
		`{"deviceId":"`+testStartDevice+`","gunNo":`+itoa(gun)+`}`)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// The core of the new rule: the wallet may fund one live session only. Once
// gun 1 holds the balance, gun 2 must be refused even though the wallet still
// shows the full amount and the gun itself is ready.
func TestSecondGunRejectedWhileBalanceOnPile(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token := auth(t, f, "occupy")
	openID := "openid-dev-occupy"
	fundWallet(t, f, openID, "150")

	occupyGun(t, f, 1)
	occupyGun(t, f, 2)

	if status, out := startGun(t, f, token, 1); status != http.StatusOK {
		t.Fatalf("first start -> %d %v", status, out)
	}
	if f.starter.calls != 1 {
		t.Fatalf("starts = %d, want 1", f.starter.calls)
	}
	holds, _ := f.store.ListHoldsByUser(ctx, "T1", openID)
	if len(holds) != 1 || holds[0].Amount != money.MustParseYuan("150") {
		t.Fatalf("holds after first start = %+v", holds)
	}

	// Same wallet, different gun: must be blocked with a stable machine code
	// the H5 can explain, and no second 0x34 may leave the gateway.
	status, out := startGun(t, f, token, 2)
	if status != http.StatusBadRequest || out["code"] != "balance_on_pile" {
		t.Fatalf("second start -> %d %v, want 400 balance_on_pile", status, out)
	}
	if f.starter.calls != 1 {
		t.Fatalf("second start dispatched %d starts, want still 1", f.starter.calls)
	}
	holds, _ = f.store.ListHoldsByUser(ctx, "T1", openID)
	if len(holds) != 1 {
		t.Fatalf("holds after rejected start = %+v", holds)
	}
}

// "结算后可复用": when the pile reports the session ended (StopTransaction
// drives the connector to idle), the hold is cleared on the next start and the
// remaining balance funds a new session.
func TestStartAllowedAfterSessionSettled(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token := auth(t, f, "reuse")
	openID := "openid-dev-reuse"
	fundWallet(t, f, openID, "150")

	occupyGun(t, f, 1)
	occupyGun(t, f, 2)
	if status, out := startGun(t, f, token, 1); status != http.StatusOK {
		t.Fatalf("first start -> %d %v", status, out)
	}
	if status, out := startGun(t, f, token, 2); status != http.StatusBadRequest {
		t.Fatalf("second start before settle -> %d %v", status, out)
	}

	// The first gun finishes and is settled; its connector goes idle.
	if err := f.states.Update(ctx, state.ConnectorState{
		DeviceID: testStartDevice, GunNo: 1, Status: "idle", LastSeen: time.Now(),
	}); err != nil {
		t.Fatalf("idle gun 1: %v", err)
	}

	if status, out := startGun(t, f, token, 2); status != http.StatusOK {
		t.Fatalf("start after settle -> %d %v", status, out)
	}
	if f.starter.calls != 2 {
		t.Fatalf("starts = %d, want 2", f.starter.calls)
	}
	holds, _ := f.store.ListHoldsByUser(ctx, "T1", openID)
	if len(holds) != 1 || holds[0].GunNo != 2 {
		t.Fatalf("holds after reuse = %+v, want only gun 2", holds)
	}
}

// A pile that stopped without a report must not locks the balance forever:
// beyond the staleness cap the hold is dropped and a new start is allowed.
func TestStaleHoldDoesNotBlockStart(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token := auth(t, f, "stale")
	openID := "openid-dev-stale"
	fundWallet(t, f, openID, "80")

	// A hold older than the cap, on a connector whose state is unknown.
	if err := f.store.UpsertHold(ctx, WalletHold{TenantID: "T1", OpenID: openID,
		DeviceID: testStartDevice, GunNo: 1, CardNo: "OCT1000000000001",
		Amount: money.MustParseYuan("80"), CreatedAt: time.Now().Add(-13 * time.Hour)}); err != nil {
		t.Fatalf("seed stale hold: %v", err)
	}
	occupyGun(t, f, 2)

	if status, out := startGun(t, f, token, 2); status != http.StatusOK {
		t.Fatalf("start with stale hold -> %d %v", status, out)
	}
	holds, _ := f.store.ListHoldsByUser(ctx, "T1", openID)
	if len(holds) != 1 || holds[0].GunNo != 2 {
		t.Fatalf("holds = %+v, want stale cleared and gun 2 recorded", holds)
	}
}

// Two guns scanned at the same instant must not both pass the check and hand
// the wallet to two piles. One lock request wins; the other is either refused
// by the user lock or by the hold it finds. Either way: one RemoteStart.
func TestConcurrentStartsFundOnlyOneSession(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "race")
	openID := "openid-dev-race"
	fundWallet(t, f, openID, "60")
	occupyGun(t, f, 1)
	occupyGun(t, f, 2)

	const n = 8
	results := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			status, _ := startGun(t, f, token, i%2+1)
			results[i] = status
		}(i)
	}
	wg.Wait()

	started := 0
	for _, s := range results {
		if s == http.StatusOK {
			started++
		}
	}
	if started != 1 {
		t.Fatalf("successful starts = %d, want exactly 1 (results %v)", started, results)
	}
	if f.starter.calls != 1 {
		t.Fatalf("RemoteStart calls = %d, want 1", f.starter.calls)
	}
	if holds, _ := f.store.ListHoldsByUser(context.Background(), "T1", openID); len(holds) != 1 {
		t.Fatalf("holds = %+v, want exactly 1", holds)
	}
}

// A failed start (pile rejected 0x34) must leave no hold behind; otherwise the
// customer would be blocked from retrying on their own money.
func TestFailedStartLeavesNoHold(t *testing.T) {
	f := newFixture(t)
	token := auth(t, f, "failstart")
	openID := "openid-dev-failstart"
	fundWallet(t, f, openID, "40")
	occupyGun(t, f, 1)
	f.starter.err = errStartRejected

	if status, out := startGun(t, f, token, 1); status != http.StatusInternalServerError {
		t.Fatalf("failed start -> %d %v", status, out)
	}
	if holds, _ := f.store.ListHoldsByUser(context.Background(), "T1", openID); len(holds) != 0 {
		t.Fatalf("holds after failed start = %+v, want none", holds)
	}

	// Retry must now succeed.
	f.starter.err = nil
	if status, out := startGun(t, f, token, 1); status != http.StatusOK {
		t.Fatalf("retry -> %d %v", status, out)
	}
}

var errStartRejected = &startError{"pile rejected"}

type startError struct{ msg string }

func (e *startError) Error() string { return e.msg }

// Compile-time guard: the wallet store must still be the shared port.
var _ storage.WalletStore = (*storage.MemoryWalletStore)(nil)
