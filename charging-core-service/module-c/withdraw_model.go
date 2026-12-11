package customer

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
)

// Withdrawal lifecycle. The order row itself is the freeze: "money is
// committed" simply means a row exists in one of the active states, so no
// wallet column has to be kept in sync and no transaction has to span two
// tables.
//
//	pending_review ──> approved ──> refunding ──> succeeded
//	      │               │             └──────> failed
//	      ├──> rejected   └──> rejected
//	      └──> canceled
const (
	WithdrawPendingReview = "pending_review"
	WithdrawApproved      = "approved"
	WithdrawRefunding     = "refunding"
	WithdrawSucceeded     = "succeeded"
	WithdrawRejected      = "rejected"
	WithdrawCanceled      = "canceled"
	WithdrawFailed        = "failed"
)

// WithdrawActive reports whether the amount of this order is still frozen.
func WithdrawActive(status string) bool {
	switch status {
	case WithdrawPendingReview, WithdrawApproved, WithdrawRefunding:
		return true
	}
	return false
}

// WithdrawStatusText is the operator/customer facing label. Kept server-side so
// the H5 page and the admin console never disagree on wording.
func WithdrawStatusText(status string) string {
	switch status {
	case WithdrawPendingReview:
		return "待审核"
	case WithdrawApproved:
		return "已通过，待退款"
	case WithdrawRefunding:
		return "退款处理中"
	case WithdrawSucceeded:
		return "已退回微信"
	case WithdrawRejected:
		return "已拒绝"
	case WithdrawCanceled:
		return "已撤销"
	case WithdrawFailed:
		return "退款失败"
	}
	return "未知状态"
}

// WithdrawOrder is one customer withdrawal request. Amount is what the user
// asked for; NetAmount is what will actually be refunded (Amount - Fee).
type WithdrawOrder struct {
	ID             string
	TenantID       string
	OpenID         string
	CardNo         string
	Amount         money.Money
	Fee            money.Money
	NetAmount      money.Money
	Status         string
	Reason         string
	ReviewOperator string
	ReviewNote     string
	ReviewedAt     *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
	FinishedAt     *time.Time
}

// WithdrawFilter narrows the admin list. Zero value means "all statuses".
type WithdrawFilter struct {
	Status  string
	Keyword string // openid / cardNo
	OpenID  string
	Limit   int
	Offset  int
}

// WithdrawPatch is the nullable part of a status transition: a rejection needs
// a note, an automatic approval does not.
type WithdrawPatch struct {
	ReviewOperator *string
	ReviewNote     *string
	ReviewedAt     *time.Time
	FinishedAt     *time.Time
}

// WithdrawStore persists withdrawal requests.
type WithdrawStore interface {
	// Save withdraws a new order. Implementations MUST reject a second active
	// order for the same user with ErrWithdrawPending (single-flight guard):
	// concurrent submits would otherwise freeze twice the available balance.
	SaveWithdraw(ctx context.Context, o WithdrawOrder) error
	GetWithdraw(ctx context.Context, tenantID, id string) (WithdrawOrder, bool, error)
	ListWithdrawsByUser(ctx context.Context, tenantID, openID string, limit, offset int) ([]WithdrawOrder, error)
	ListWithdraws(ctx context.Context, tenantID string, f WithdrawFilter) ([]WithdrawOrder, error)
	// AdvanceWithdraw moves from -> to only if the row is still in `from`.
	// The bool is false when another caller already moved it (CAS).
	AdvanceWithdraw(ctx context.Context, tenantID, id, from, to string, p WithdrawPatch) (WithdrawOrder, bool, error)
	// SumFrozen is Σ amount of the user's active orders.
	SumFrozen(ctx context.Context, tenantID, openID string) (money.Money, error)
	// SumSince is Σ amount and count of orders created at/after `since`,
	// excluding rejected/canceled/failed ones (they never left the platform).
	SumSince(ctx context.Context, tenantID, openID string, since time.Time) (money.Money, int, error)
}

// WithdrawSettings is the tenant-level policy. Stored as one JSON value under
// the `withdraw` key of tenant_setting.
type WithdrawSettings struct {
	Enabled         bool        `json:"enabled"`
	ReviewEnabled   bool        `json:"reviewEnabled"`
	AutoApproveBelow money.Money `json:"autoApproveBelow"`
	DailyLimit      money.Money `json:"dailyLimit"`
	DailyMaxCount   int         `json:"dailyMaxCount"`
	MinAmount       money.Money `json:"minAmount"`
	FeePermille     int         `json:"feePermille"`
}

// DefaultWithdrawSettings is safe-by-default: withdrawal is on, every request
// is reviewed by a human, 1 yuan minimum, 500 yuan / 3 times per day, no fee.
func DefaultWithdrawSettings() WithdrawSettings {
	return WithdrawSettings{
		Enabled:          true,
		ReviewEnabled:    true,
		AutoApproveBelow: money.Zero(),
		DailyLimit:       money.MustParseYuan("500"),
		DailyMaxCount:    3,
		MinAmount:        money.MustParseYuan("1"),
		FeePermille:      0,
	}
}

// SettingsStore reads and writes tenant policy (defaults when unset).
type SettingsStore interface {
	WithdrawSettings(ctx context.Context, tenantID string) (WithdrawSettings, error)
	SaveWithdrawSettings(ctx context.Context, tenantID string, s WithdrawSettings) error
}

// TopUp is one paid recharge the platform could still refund through WeChat.
type TopUp struct {
	PaymentID     string
	OutTradeNo    string
	AmountCents   int64
	RefundedCents int64
	PaidAt        time.Time
}

// RefundableCents is what WeChat will still accept for this top-up.
func (t TopUp) RefundableCents() int64 {
	n := t.AmountCents - t.RefundedCents
	if n < 0 {
		return 0
	}
	return n
}

// TopUpSource exposes a user's paid top-ups. Optional: without it the platform
// cannot know what WeChat will still refund, so the withdrawable amount is not
// capped and an admin has to judge.
type TopUpSource interface {
	ListTopUps(ctx context.Context, tenantID, openID string) ([]TopUp, error)
}

// WithdrawPayout turns an approved withdrawal into an actual refund. Step 4 of
// the plan (FIFO split over top-ups + WeChat refund) plugs in here; while it is
// nil an approved order simply keeps the money frozen and touches no wallet.
type WithdrawPayout interface {
	Payout(ctx context.Context, o WithdrawOrder) (status string, err error)
}

var (
	ErrWithdrawDisabled   = errors.New("customer: withdrawal is disabled")
	ErrWithdrawCharging   = errors.New("customer: please finish charging first")
	ErrWithdrawPending    = errors.New("customer: another withdrawal is in progress")
	ErrWithdrawTooSmall   = errors.New("customer: amount is below the minimum")
	ErrWithdrawExceeds    = errors.New("customer: amount exceeds the withdrawable balance")
	ErrWithdrawDailyLimit = errors.New("customer: daily withdrawal limit reached")
	ErrWithdrawDailyCount = errors.New("customer: daily withdrawal count reached")
	ErrWithdrawState      = errors.New("customer: withdrawal cannot change state now")
	ErrWithdrawNotFound   = errors.New("customer: withdrawal not found")
	ErrWithdrawNoteNeeded = errors.New("customer: a rejection reason is required")
)

// encodeWithdrawSettings serialises the policy for tenant_setting.
func encodeWithdrawSettings(s WithdrawSettings) (string, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// decodeWithdrawSettings parses a stored policy, falling back to the safe
// defaults for keys a older row does not carry yet.
func decodeWithdrawSettings(raw string, def WithdrawSettings) (WithdrawSettings, error) {
	out := def
	if strings.TrimSpace(raw) == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return def, err
	}
	return out, nil
}
