package customer

import (
	"context"
	"errors"
	"testing"

	admin "github.com/RARHeTec/OpenCharge/charging-core-service/module-admin"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

func adminRechargeStore(f *fixture) *AdminUserStore {
	return &AdminUserStore{Store: f.store, Wallets: f.wallets, API: f.api}
}

// A manual top-up must move the wallet, leave one audit row flagged as manual,
// and be safe to retry with the same request id.
func TestAdminRechargeCreditsOnceAndRecordsManualChannel(t *testing.T) {
	f := newFixture(t)
	auth(t, f, "quinn") // first login creates the profile
	ctx := context.Background()
	store := adminRechargeStore(f)

	res, err := store.RechargeUser(ctx, "T1", "openid-dev-quinn", admin.UserRecharge{
		AmountYuan: "20", Reason: "投诉补偿", Operator: "ops", RequestID: "req-abc",
	})
	if err != nil {
		t.Fatalf("recharge: %v", err)
	}
	if res.AmountCents != 2000 || res.BalanceCents != 2000 {
		t.Fatalf("result money wrong: %+v", res)
	}
	if res.Channel != RechargeChannelManual {
		t.Fatalf("channel = %q, want manual", res.Channel)
	}
	if res.User.BalanceCents != 2000 {
		t.Fatalf("profile balance = %d, want 2000", res.User.BalanceCents)
	}

	order, found, err := f.store.GetOrder(ctx, "T1", res.RechargeID)
	if err != nil || !found {
		t.Fatalf("audit order missing: found=%t err=%v", found, err)
	}
	if order.Channel != RechargeChannelManual || order.Operator != "ops" || order.Reason != "投诉补偿" {
		t.Fatalf("audit row not attributable: %+v", order)
	}
	if order.Status != "paid" || order.PaidAt == nil {
		t.Fatalf("manual top-up must be recorded as paid: %+v", order)
	}

	// Same request id: the money moves once and the order id is stable.
	again, err := store.RechargeUser(ctx, "T1", "openid-dev-quinn", admin.UserRecharge{
		AmountYuan: "20", Reason: "投诉补偿", Operator: "ops", RequestID: "req-abc",
	})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if again.BalanceCents != 2000 || again.RechargeID != res.RechargeID {
		t.Fatalf("replay changed state: %+v vs %+v", again, res)
	}
	w, ok, err := f.wallets.Get(ctx, "openid-dev-quinn", "T1")
	if err != nil || !ok {
		t.Fatalf("wallet: ok=%t err=%v", ok, err)
	}
	if w.Principal.ToCents() != 2000 {
		t.Fatalf("replay double-credited: %d cents", w.Principal.ToCents())
	}
}

func TestAdminRechargeAccumulatesAcrossRequests(t *testing.T) {
	f := newFixture(t)
	auth(t, f, "rhea")
	store := adminRechargeStore(f)
	ctx := context.Background()

	for i, reqID := range []string{"req-1", "req-2"} {
		res, err := store.RechargeUser(ctx, "T1", "openid-dev-rhea", admin.UserRecharge{
			AmountYuan: "12.5", Reason: "两次补偿", Operator: "ops", RequestID: reqID,
		})
		if err != nil {
			t.Fatalf("recharge %d: %v", i, err)
		}
		want := int64(1250 * (i + 1))
		if res.BalanceCents != want {
			t.Fatalf("after %d top-ups balance = %d, want %d", i+1, res.BalanceCents, want)
		}
	}
}

func TestAdminRechargeUnknownUser(t *testing.T) {
	f := newFixture(t)
	store := adminRechargeStore(f)
	_, err := store.RechargeUser(context.Background(), "T1", "openid-missing", admin.UserRecharge{
		AmountYuan: "20", Reason: "补偿", Operator: "ops", RequestID: "req-x",
	})
	if !errors.Is(err, admin.ErrUserNotFound) {
		t.Fatalf("err = %v, want ErrUserNotFound", err)
	}
	// A rejected top-up must not leave a wallet behind.
	if _, ok, _ := f.wallets.Get(context.Background(), "openid-missing", "T1"); ok {
		t.Fatal("wallet created for an unknown user")
	}
}

// The admin console must be able to top up a disabled account: settling a debt
// before re-enabling is exactly the case operators hit. The account state is
// enforced on the C-end write paths, not here.
func TestAdminRechargeWorksForDisabledAccount(t *testing.T) {
	f := newFixture(t)
	auth(t, f, "sasha")
	disable(t, f, "openid-dev-sasha")

	res, err := adminRechargeStore(f).RechargeUser(context.Background(), "T1", "openid-dev-sasha",
		admin.UserRecharge{AmountYuan: "30", Reason: "结清欠费", Operator: "ops", RequestID: "req-dis"})
	if err != nil {
		t.Fatalf("recharge disabled: %v", err)
	}
	if res.User.Status != CustomerDisabled {
		t.Fatalf("status changed by a top-up: %q", res.User.Status)
	}
	if res.BalanceCents != 3000 {
		t.Fatalf("balance = %d, want 3000", res.BalanceCents)
	}
}

var _ storage.WalletStore = storage.NewMemoryWalletStore()
