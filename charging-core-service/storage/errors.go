package storage

import "errors"

var (
	ErrWalletNotFound = errors.New("storage: wallet not found")
	ErrNotFound       = errors.New("storage: not found")
	ErrInsufficient   = errors.New("storage: insufficient balance")
	// ErrInvalidAmount rejects a credit that is negative: a top-up adds money,
	// it never subtracts. Corrections go through a refund, not through a
	// negated deposit.
	ErrInvalidAmount = errors.New("storage: invalid amount")
)
