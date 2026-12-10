// Package customer implements the C-end (WeChat user) API used by the scan-to-
// charge page. It is deliberately separate from module-admin: admin credentials
// never authorise a customer, and customer tokens never reach admin routes.
package customer

import (
	"context"
	"errors"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
)

// Customer is one WeChat identity within one tenant. cardNo is permanent once
// issued: OC + tenantId + 12-digit sequence (decision 1A, 2026-12-10).
type Customer struct {
	ID               string
	TenantID         string
	OpenID           string
	CardNo           string
	CardStartEnabled bool
	CreatedAt        time.Time
}

// RechargeOrder is a wallet top-up intent. The dev payment callback is
// idempotent on MarkPaid; real WeChat pay can reuse the same shape.
type RechargeOrder struct {
	ID        string
	TenantID  string
	UserID    string // openid
	CardNo    string
	Amount    money.Money
	Status    string // pending | paid
	PayToken  string // HMAC(secret, "pay:"+id) for the simulated callback
	CreatedAt time.Time
	PaidAt    *time.Time
}

// CustomerStore persists identities, card numbers and user settings.
type CustomerStore interface {
	FindByOpenID(ctx context.Context, tenantID, openID string) (Customer, bool, error)
	Save(ctx context.Context, c Customer) error
	NextCardSeq(ctx context.Context, tenantID string) (int64, error)
	SetCardStart(ctx context.Context, tenantID, userID string, enabled bool) (Customer, bool, error)
}

// RechargeStore persists top-up intents with an atomic paid transition.
type RechargeStore interface {
	SaveOrder(ctx context.Context, o RechargeOrder) error
	GetOrder(ctx context.Context, tenantID, id string) (RechargeOrder, bool, error)
	// MarkPaid flips pending -> paid and returns true only on the first call.
	MarkPaid(ctx context.Context, tenantID, id string, at time.Time) (bool, error)
}

// Store is the combined persistence surface of this module.
type Store interface {
	CustomerStore
	RechargeStore
}

// Starter is the connector downlink surface. ykcserver.Server satisfies it.
type Starter interface {
	RemoteStart(deviceID string, gun byte, logicalCard, physicalCard []byte, balanceCents uint32) error
}

// Config holds the HMAC secret and the minimum balance required to start.
type Config struct {
	Secret          string
	MinStartBalance money.Money
	NotifyURL       string // public WeChat payment callback URL (real mode)
}

var (
	ErrUnauthorized   = errors.New("customer: invalid or expired session")
	ErrInvalidQR      = errors.New("customer: invalid or expired QR code")
	ErrUnplug         = errors.New("customer: please insert the charging connector")
	ErrConnectorBusy  = errors.New("customer: connector is busy")
	ErrConnectorFault = errors.New("customer: connector fault")
	ErrOffline        = errors.New("customer: device offline")
	ErrAlreadyCharging = errors.New("customer: connector already charging")
	ErrInsufficient   = errors.New("customer: insufficient balance, please recharge")
	ErrInvalidAmount  = errors.New("customer: amount out of range")
	ErrOrderNotFound  = errors.New("customer: recharge order not found")
	ErrOrderPaid      = errors.New("customer: recharge order already paid")
	ErrBadPayToken    = errors.New("customer: invalid payment token")
	ErrDuplicateCard  = errors.New("customer: card number collision")
)

func customerID(tenantID, openID string) string { return tenantID + ":" + openID }

func cardNumber(tenantID string, seq int64) string {
	return "OC" + tenantID + formatSeq(seq)
}

func formatSeq(seq int64) string {
	const digits = "0123456789"
	var buf [12]byte
	for i := 11; i >= 0; i-- {
		buf[i] = digits[seq%10]
		seq /= 10
	}
	return string(buf[:])
}
