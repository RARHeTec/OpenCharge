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

// Customer account states. An empty Status is treated as enabled so rows
// created before the column existed keep working after migration.
const (
	CustomerEnabled  = "enabled"
	CustomerDisabled = "disabled"
)

// Customer is one WeChat identity within one tenant. cardNo is permanent once
// issued: OC + tenantId + 12-digit sequence (decision 1A, 2026-12-10).
type Customer struct {
	ID               string
	TenantID         string
	OpenID           string
	UnionID          string // stable across apps when bound to WeChat Open Platform
	Nickname         string // from snsapi_userinfo
	Avatar           string // headimgurl from snsapi_userinfo
	CardNo           string
	CardStartEnabled bool
	Status           string // enabled | disabled
	StatusReason     string // why operations disabled the account (audit trail)
	Remark           string // free-form operator note
	CreatedAt        time.Time
	UpdatedAt        time.Time
	UpdatedBy        string // operator who last changed the profile
}

// Enabled treats a legacy row without a status column as enabled.
func (c Customer) Enabled() bool { return c.Status != CustomerDisabled }

// C-end identity lifecycle events. Kept append-only: the first customer.created
// row for an openid is the record of who was assigned which card number, when.
const (
	EventCustomerCreated  = "customer.created"
	EventWalletCreated    = "wallet.created"
	EventWithdrawCreated  = "withdraw.created"
	EventWithdrawReviewed = "withdraw.reviewed"
	EventWithdrawCanceled = "withdraw.canceled"
)

// Actor recorded on events raised by the public authorization flow.
const (
	ActorWeChatOAuth = "wechat-oauth"
	ActorCustomer    = "customer"
	ActorSystem      = "system"
)

// CustomerEvent is one audit row for the C-end (B2C) side. Unlike
// storage.AuditRecord — which carries settlement amounts — this records
// identity facts: who, which card, from where, and when.
type CustomerEvent struct {
	ID        string
	TenantID  string
	OpenID    string
	CardNo    string
	Action    string // customer.created | wallet.created
	Actor     string // wechat-oauth | admin | system
	IP        string
	Detail    string // free-form context, e.g. "nickname=Joe wallet=new"
	CreatedAt time.Time
}

// EventStore persists C-end audit events. Optional: a store that does not
// implement it simply skips auditing.
type EventStore interface {
	WriteEvent(ctx context.Context, e CustomerEvent) error
}

// WalletEnsurer creates a zero-balance wallet once. Implementations must be
// idempotent and must never overwrite an existing balance: two concurrent first
// authorizations would otherwise zero a funded wallet.
type WalletEnsurer interface {
	EnsureWallet(ctx context.Context, tenantID, userID string) (created bool, err error)
}

// UserPatch is a partial profile/status update. Nil fields stay untouched, so
// an admin editing only the remark can never accidentally flip the account
// state or the card-start switch.
type UserPatch struct {
	Nickname         *string
	Remark           *string
	Status           *string
	StatusReason     *string
	CardStartEnabled *bool
	Operator         string
}

// ListFilter narrows a tenant's customer list. Zero value means "all enabled
// or disabled, no keyword, default page size".
type ListFilter struct {
	Keyword string // matches openid / cardNo / nickname
	Status  string // "" = any; enabled | disabled
	Limit   int
	Offset  int
}

// Recharge channels. A manual row is an operator top-up: it never went through
// a payment channel, so it must be distinguishable in the audit trail from a
// WeChat payment of the same amount.
const (
	RechargeChannelWeChat = "wechat"
	RechargeChannelManual = "manual"
)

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
	Channel   string // wechat | manual
	Operator  string // who moved the money (manual top-ups only)
	Reason    string // why (manual top-ups only)
	CreatedAt time.Time
	PaidAt    *time.Time
}

// CustomerStore persists identities, card numbers and user settings.
type CustomerStore interface {
	FindByOpenID(ctx context.Context, tenantID, openID string) (Customer, bool, error)
	Save(ctx context.Context, c Customer) error
	NextCardSeq(ctx context.Context, tenantID string) (int64, error)
	SetCardStart(ctx context.Context, tenantID, userID string, enabled bool) (Customer, bool, error)
	// List returns a tenant's customers for the admin console.
	List(ctx context.Context, tenantID string, f ListFilter) ([]Customer, error)
	// Get reads one customer by openid (the user id used everywhere else).
	Get(ctx context.Context, tenantID, userID string) (Customer, bool, error)
	// Update applies a partial profile/status change and returns the new row.
	Update(ctx context.Context, tenantID, userID string, p UserPatch) (Customer, bool, error)
}

// RechargeStore persists top-up intents with an atomic paid transition.
type RechargeStore interface {
	SaveOrder(ctx context.Context, o RechargeOrder) error
	GetOrder(ctx context.Context, tenantID, id string) (RechargeOrder, bool, error)
	// MarkPaid flips pending -> paid and returns true only on the first call.
	MarkPaid(ctx context.Context, tenantID, id string, at time.Time) (bool, error)
}

// Store is the combined persistence surface of this module. Identity, top-up
// intents, per-connector holds, withdrawal orders and the tenant policy share
// one store because they answer the same question — how much of a wallet is
// really the customer's to move — and splitting them invites drift.
type Store interface {
	CustomerStore
	RechargeStore
	HoldStore
	WithdrawStore
	SettingsStore
}

// Starter is the connector downlink surface. ykcserver.Server satisfies it.
type Starter interface {
	RemoteStart(deviceID string, gun byte, logicalCard, physicalCard []byte, balanceCents uint32) error
}

// BalancePusher raises the account balance a pile already holds for a card.
// It is optional: ykcserver.Server implements it with 云快充 0x42, while the
// dev/test fake starters simply do not, and the API degrades to "top-up only
// affects the next start".
type BalancePusher interface {
	UpdateBalance(deviceID string, gun byte, physicalCard []byte, balanceCents uint32) error
}

// Config holds the HMAC secret and the minimum balance required to start.
type Config struct {
	Secret          string
	MinStartBalance money.Money
	NotifyURL       string // public WeChat payment callback URL (real mode)
	OAuthAppID      string // WeChat OA appid, exposed to H5 so it can build the authorize URL
}

var (
	ErrUnauthorized    = errors.New("customer: invalid or expired session")
	ErrInvalidQR       = errors.New("customer: invalid or expired QR code")
	ErrUnplug          = errors.New("customer: please insert the charging connector")
	ErrConnectorBusy   = errors.New("customer: connector is busy")
	ErrConnectorFault  = errors.New("customer: connector fault")
	ErrOffline         = errors.New("customer: device offline")
	ErrAlreadyCharging = errors.New("customer: connector already charging")
	ErrBalanceOnPile   = errors.New("customer: balance already delivered to an active charger")
	ErrInsufficient    = errors.New("customer: insufficient balance, please recharge")
	ErrInvalidAmount   = errors.New("customer: amount out of range")
	ErrOrderNotFound   = errors.New("customer: recharge order not found")
	ErrOrderPaid       = errors.New("customer: recharge order already paid")
	ErrBadPayToken     = errors.New("customer: invalid payment token")
	ErrDuplicateCard   = errors.New("customer: card number collision")
	ErrUserDisabled    = errors.New("customer: account disabled by the operator")
	ErrInvalidStatus   = errors.New("customer: unknown account status")
)

func customerID(tenantID, openID string) string { return tenantID + ":" + openID }

// NormalizeStatus accepts only the two known states and maps "" to enabled so
// legacy rows and first-login inserts are always explicit in storage.
func NormalizeStatus(s string) (string, error) {
	switch s {
	case "", CustomerEnabled:
		return CustomerEnabled, nil
	case CustomerDisabled:
		return CustomerDisabled, nil
	default:
		return "", ErrInvalidStatus
	}
}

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
