package customer

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// TestPGWithdrawIntegration exercises the PostgreSQL implementation, which the
// in-memory store cannot cover: the partial unique index that makes "one active
// withdrawal per user" real, and the ::text aggregates behind the frozen and
// daily figures.
//
// It is opt-in because it needs a live database:
//
//	OC_TEST_DSN='postgres://opencharge:opencharge@127.0.0.1:5432/opencharge?sslmode=disable' \
//	  go test ./charging-core-service/module-c/ -run TestPGWithdrawIntegration
func TestPGWithdrawIntegration(t *testing.T) {
	dsn := os.Getenv("OC_TEST_DSN")
	if dsn == "" {
		t.Skip("OC_TEST_DSN not set")
	}
	pg, err := storage.OpenPostgres(dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	// Start from a clean tenant so repeated runs do not collide.
	const tenant, openID = "T-PGTEST", "openid-pgtest"
	ctx := context.Background()
	pg.DB().Exec(`DELETE FROM c_withdraw_order WHERE tenant_id = ?`, tenant)
	pg.DB().Exec(`DELETE FROM c_wallet_hold WHERE tenant_id = ?`, tenant)
	pg.DB().Exec(`DELETE FROM wallet WHERE tenant_id = ?`, tenant)
	pg.DB().Exec(`DELETE FROM tenant_setting WHERE tenant_id = ?`, tenant)

	store := NewPGStore(pg)
	if err := store.AutoMigrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	wallets := &storage.PGWalletStore{S: pg}
	if err := wallets.Save(ctx, storage.Wallet{UserID: openID, TenantID: tenant,
		Principal: money.MustParseYuan("100")}); err != nil {
		t.Fatalf("wallet: %v", err)
	}
	if err := store.UpsertHold(ctx, WalletHold{TenantID: tenant, OpenID: openID,
		DeviceID: "D1", GunNo: 1, CardNo: "OCT999", Amount: money.MustParseYuan("30"),
		CreatedAt: time.Now()}); err != nil {
		t.Fatalf("hold: %v", err)
	}
	svc := NewWithdrawService(store, store, store, wallets).WithCustomers(store)
	q, err := svc.Quote(ctx, tenant, openID)
	if err != nil {
		t.Fatalf("quote: %v", err)
	}
	if q.OnHold != money.MustParseYuan("30") || q.Available != money.MustParseYuan("70") {
		t.Fatalf("quote onHold=%s available=%s", q.OnHold.String(), q.Available.String())
	}

	// A live session must block the request outright.
	if _, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: tenant, OpenID: openID,
		Amount: money.MustParseYuan("10")}); err != ErrWithdrawCharging {
		t.Fatalf("create while holding = %v", err)
	}
	if err := store.ReleaseHold(ctx, tenant, openID, "D1", 1); err != nil {
		t.Fatalf("release: %v", err)
	}
	order, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: tenant, OpenID: openID,
		Amount: money.MustParseYuan("20")})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// The partial unique index must reject a second active order.
	if _, err := svc.Create(ctx, CreateWithdrawRequest{TenantID: tenant, OpenID: openID,
		Amount: money.MustParseYuan("5")}); err != ErrWithdrawPending {
		t.Fatalf("second create = %v, want ErrWithdrawPending", err)
	}
	q, _ = svc.Quote(ctx, tenant, openID)
	if q.Frozen != money.MustParseYuan("20") || q.Available != money.MustParseYuan("80") {
		t.Fatalf("quote frozen=%s available=%s", q.Frozen.String(), q.Available.String())
	}
	// Daily aggregates read back as exact money, never floats.
	used, count, err := store.SumSince(ctx, tenant, openID, svc.startOfToday())
	if err != nil || used != money.MustParseYuan("20") || count != 1 {
		t.Fatalf("SumSince = %s/%d err=%v", used.String(), count, err)
	}
	if _, err := svc.Approve(ctx, tenant, order.ID, "ops", "ok"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if _, err := svc.Approve(ctx, tenant, order.ID, "ops", "ok"); err != ErrWithdrawState {
		t.Fatalf("second approve = %v, want ErrWithdrawState", err)
	}
	if _, _, err := store.AdvanceWithdraw(ctx, tenant, order.ID, WithdrawApproved,
		WithdrawSucceeded, WithdrawPatch{}); err != nil {
		t.Fatalf("settle: %v", err)
	}
	q, _ = svc.Quote(ctx, tenant, openID)
	if q.Frozen.Units() != 0 || q.Available != money.MustParseYuan("100") {
		t.Fatalf("after settle frozen=%s available=%s", q.Frozen.String(), q.Available.String())
	}
}
