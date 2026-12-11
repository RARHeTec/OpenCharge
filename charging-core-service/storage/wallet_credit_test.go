package storage

import (
	"context"
	"testing"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
)

// A manual top-up is the first thing that creates a balance, so Credit must
// open the wallet instead of answering ErrWalletNotFound the way Debit does.
func TestCreditOpensWallet(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryWalletStore()

	w, err := store.Credit(ctx, "U1", "T1", "txn-1", money.FromCents(5000))
	if err != nil {
		t.Fatalf("credit: %v", err)
	}
	if w.Principal.ToCents() != 5000 {
		t.Fatalf("principal = %d cents, want 5000", w.Principal.ToCents())
	}
	got, ok, err := store.Get(ctx, "U1", "T1")
	if err != nil || !ok {
		t.Fatalf("wallet not persisted: ok=%t err=%v", ok, err)
	}
	if got.Principal.ToCents() != 5000 {
		t.Fatalf("stored principal = %d, want 5000", got.Principal.ToCents())
	}
}

func TestCreditIsIdempotentPerTransaction(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryWalletStore()
	amount := money.FromCents(5000)

	if _, err := store.Credit(ctx, "U1", "T1", "req-1", amount); err != nil {
		t.Fatalf("first credit: %v", err)
	}
	// A double click submits the same request id twice; the balance must move
	// once.
	w, err := store.Credit(ctx, "U1", "T1", "req-1", amount)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if w.Principal.ToCents() != 5000 {
		t.Fatalf("replay changed balance to %d", w.Principal.ToCents())
	}

	// A different request id is a real second top-up.
	w, err = store.Credit(ctx, "U1", "T1", "req-2", amount)
	if err != nil {
		t.Fatalf("second credit: %v", err)
	}
	if w.Principal.ToCents() != 10000 {
		t.Fatalf("second credit -> %d cents, want 10000", w.Principal.ToCents())
	}
}

// A credit and a debit sharing one transaction id must still be independent:
// sharing the idempotency table would let one silently cancel the other.
func TestCreditAndDebitDoNotShareIdempotency(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryWalletStore()
	if _, err := store.Credit(ctx, "U1", "T1", "same-id", money.FromCents(1000)); err != nil {
		t.Fatalf("credit: %v", err)
	}
	w, err := store.Debit(ctx, "U1", "T1", "same-id", money.FromCents(300))
	if err != nil {
		t.Fatalf("debit: %v", err)
	}
	if w.Principal.ToCents() != 700 {
		t.Fatalf("after debit -> %d cents, want 700", w.Principal.ToCents())
	}
}

func TestCreditRejectsNegativeAmount(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryWalletStore()
	if _, err := store.Credit(ctx, "U1", "T1", "req-neg", money.FromCents(-100)); err != ErrInvalidAmount {
		t.Fatalf("negative credit err = %v, want ErrInvalidAmount", err)
	}
	if _, ok, _ := store.Get(ctx, "U1", "T1"); ok {
		t.Fatal("a rejected credit must not create a wallet")
	}
}
