package customer

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// WithdrawService owns the withdrawal rules: what may be withdrawn, when a
// human must review it, and how the order moves through its states.
//
// It never moves money. Freezing is expressed by the existence of an order in
// an active state (see WithdrawActive); the wallet is debited only when the
// refund actually succeeds, which is step 4 of the plan.
type WithdrawService struct {
	store     WithdrawStore
	holds     HoldStore
	settings  SettingsStore
	wallets   storage.WalletStore
	customers CustomerStore
	topups    TopUpSource
	payout    WithdrawPayout
	stream    RefundStream
	events    EventStore
	now       func() time.Time
	loc       *time.Location
}

func NewWithdrawService(store WithdrawStore, holds HoldStore, settings SettingsStore,
	wallets storage.WalletStore) *WithdrawService {
	svc := &WithdrawService{store: store, holds: holds, settings: settings,
		wallets: wallets, now: time.Now, loc: time.Local}
	// The C-end audit trail is append-only and lives beside the orders; reuse it
	// when the store provides one so a withdrawal is traceable next to logins.
	if es, ok := store.(EventStore); ok {
		svc.events = es
	}
	return svc
}

// WithCustomers lets the admin view show the card number and nickname behind an
// openid.
func (s *WithdrawService) WithCustomers(c CustomerStore) *WithdrawService {
	s.customers = c
	return s
}

// WithTopUps caps the withdrawable amount by what WeChat will still refund.
func (s *WithdrawService) WithTopUps(t TopUpSource) *WithdrawService {
	s.topups = t
	return s
}

// WithPayout wires the actual refund (step 4). Without it an approved order
// stays approved and the money stays frozen — never silently paid out.
func (s *WithdrawService) WithPayout(p WithdrawPayout) *WithdrawService {
	s.payout = p
	return s
}

// WithLocation sets the timezone used for daily limits.
func (s *WithdrawService) WithLocation(loc *time.Location) *WithdrawService {
	if loc != nil {
		s.loc = loc
	}
	return s
}

// WithClock is the test seam for daily windows and audit timestamps.
func (s *WithdrawService) WithClock(now func() time.Time) *WithdrawService {
	if now != nil {
		s.now = now
	}
	return s
}

// WithdrawQuote is everything the H5 page and the admin console need to explain
// "how much can I take out, and why not more".
type WithdrawQuote struct {
	Principal     money.Money
	Bonus         money.Money
	OnHold        money.Money // already delivered to a pile
	Frozen        money.Money // active withdrawal orders
	Refundable    money.Money // what WeChat can still refund
	RefundCapped  bool        // false when no top-up source is wired
	Available     money.Money
	Settings      WithdrawSettings
	DailyUsed     money.Money
	DailyCount    int
	Holds         []WalletHold
	BlockedReason string
}

// CanWithdraw reports whether the quote currently allows a request at the
// minimum amount.
func (q WithdrawQuote) CanWithdraw() bool {
	return q.BlockedReason == "" && !q.Available.LessThan(q.Settings.MinAmount)
}

// Quote computes the single authoritative withdrawable amount:
//
//	available = principal − Σhold − Σactive withdrawals   (never below zero)
//	available = min(available, Σ refundable top-ups)      (when known)
//
// Bonus money is excluded on purpose: top-up gifts are not refundable under the
// usual operator policy, and WeChat has no original transaction to refund.
func (s *WithdrawService) Quote(ctx context.Context, tenantID, openID string) (WithdrawQuote, error) {
	q := WithdrawQuote{Available: money.Zero()}
	st, err := s.settings.WithdrawSettings(ctx, tenantID)
	if err != nil {
		return q, err
	}
	q.Settings = st
	if s.wallets != nil {
		w, found, err := s.wallets.Get(ctx, openID, tenantID)
		if err != nil {
			return q, err
		}
		if found {
			q.Principal, q.Bonus = w.Principal, w.Bonus
		}
	}
	if s.holds != nil {
		holds, err := s.holds.ListHoldsByUser(ctx, tenantID, openID)
		if err != nil {
			return q, err
		}
		q.Holds = holds
		for _, h := range holds {
			q.OnHold = q.OnHold.Add(h.Amount)
		}
	}
	frozen, err := s.store.SumFrozen(ctx, tenantID, openID)
	if err != nil {
		return q, err
	}
	q.Frozen = frozen
	if s.topups != nil {
		tops, err := s.topups.ListTopUps(ctx, tenantID, openID)
		if err != nil {
			return q, err
		}
		cents := int64(0)
		for _, t := range tops {
			cents += t.RefundableCents()
		}
		q.Refundable = money.FromCents(cents)
		q.RefundCapped = true
	}
	available := q.Principal.Sub(q.OnHold).Sub(q.Frozen)
	if available.IsNegative() {
		available = money.Zero()
	}
	if q.RefundCapped && available.GreaterThan(q.Refundable) {
		available = q.Refundable
	}
	q.Available = available
	used, count, err := s.store.SumSince(ctx, tenantID, openID, s.startOfToday())
	if err != nil {
		return q, err
	}
	q.DailyUsed, q.DailyCount = used, count
	q.BlockedReason = s.blockedReason(q)
	return q, nil
}

// blockedReason is the single place that decides whether a request can even be
// attempted. The order matters: "you are charging" must win over "you have no
// money", otherwise the page tells the user the wrong thing.
func (s *WithdrawService) blockedReason(q WithdrawQuote) string {
	if !q.Settings.Enabled {
		return "提现功能暂未开放，请联系场站运营人员"
	}
	if q.Frozen.GreaterThan(money.Zero()) {
		return "有一笔提现正在处理中，请等待处理完成"
	}
	if q.OnHold.GreaterThan(money.Zero()) {
		return "充电中，已下发给充电桩的金额暂不可提，请先结束充电"
	}
	if q.RefundCapped && q.Refundable.IsZero() {
		return "当前余额来自人工充值或赠送，不支持原路退回"
	}
	if q.Available.IsZero() {
		return "暂无可提现余额"
	}
	if q.Available.LessThan(q.Settings.MinAmount) {
		return "可提现金额低于最低提现额"
	}
	if q.Settings.DailyMaxCount > 0 && q.DailyCount >= q.Settings.DailyMaxCount {
		return "今日提现次数已用完，请明天再试"
	}
	if q.DailyUsed.Add(q.Settings.MinAmount).GreaterThan(q.Settings.DailyLimit) {
		return "今日提现额度已用完，请明天再试"
	}
	return ""
}

// CreateWithdrawRequest is one customer submission.
type CreateWithdrawRequest struct {
	TenantID string
	OpenID   string
	CardNo   string
	IP       string
	Amount   money.Money
	Reason   string
}

// Create validates the request against the tenant policy and freezes the money
// by inserting an order. The insert is the freeze: no wallet write happens
// here, so a rejected/canceled order releases everything simply by leaving the
// active set.
func (s *WithdrawService) Create(ctx context.Context, req CreateWithdrawRequest) (WithdrawOrder, error) {
	amount := req.Amount
	// Withdrawal must be an exact cent amount: WeChat refunds cannot carry the
	// 4th decimal, and rounding here would silently change what the user asked.
	if amount.Units() <= 0 || money.FromCents(amount.ToCents()) != amount {
		return WithdrawOrder{}, ErrInvalidAmount
	}
	q, err := s.Quote(ctx, req.TenantID, req.OpenID)
	if err != nil {
		return WithdrawOrder{}, err
	}
	switch {
	case !q.Settings.Enabled:
		return WithdrawOrder{}, ErrWithdrawDisabled
	case q.OnHold.GreaterThan(money.Zero()):
		// Charge-in-progress is refused explicitly (decision Q2): the balance
		// that would be withdrawn is exactly the ceiling the pile holds.
		return WithdrawOrder{}, ErrWithdrawCharging
	case q.Frozen.GreaterThan(money.Zero()):
		return WithdrawOrder{}, ErrWithdrawPending
	case amount.LessThan(q.Settings.MinAmount):
		return WithdrawOrder{}, ErrWithdrawTooSmall
	case amount.GreaterThan(q.Available):
		// Balance first, policy second: a user who typed more than they have
		// needs to hear about the balance, not about a daily cap.
		return WithdrawOrder{}, ErrWithdrawExceeds
	case q.Settings.DailyMaxCount > 0 && q.DailyCount >= q.Settings.DailyMaxCount:
		return WithdrawOrder{}, ErrWithdrawDailyCount
	case q.DailyUsed.Add(amount).GreaterThan(q.Settings.DailyLimit):
		return WithdrawOrder{}, ErrWithdrawDailyLimit
	}

	status := WithdrawApproved
	if q.Settings.ReviewEnabled && amount.Units() >= q.Settings.AutoApproveBelow.Units() {
		status = WithdrawPendingReview
	}
	fee := withdrawFee(amount, q.Settings.FeePermille)
	now := s.now()
	order := WithdrawOrder{
		ID: "WD" + newTraceID(), TenantID: req.TenantID, OpenID: req.OpenID,
		CardNo: req.CardNo, Amount: amount, Fee: fee, NetAmount: amount.Sub(fee),
		Status: status, Reason: strings.TrimSpace(req.Reason),
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.SaveWithdraw(ctx, order); err != nil {
		return WithdrawOrder{}, err
	}
	detail := "amount=" + amount.String() + " status=" + status
	if fee.Units() > 0 {
		detail += " fee=" + fee.String()
	}
	s.audit(ctx, req.TenantID, req.OpenID, req.CardNo, EventWithdrawCreated,
		"ActorCustomer", req.IP, detail)
	return order, nil
}

// Approve moves a pending request forward. Two admins clicking at once produce
// exactly one transition: the CAS fails for the second one.
//
// The re-check before the transition is the safety gate the money model needs:
// a withdrawal is submitted against the balance at that moment, but the pile
// may start charging in the minutes before an operator clicks Approve. Without
// this gate the payout would refund money that has since been delivered to the
// pile as a spending ceiling. Any change that makes the request unsafe (a new
// hold, or a balance below the requested amount) refuses approval and leaves
// the order pending for the operator to reject or ask the customer to cancel.
func (s *WithdrawService) Approve(ctx context.Context, tenantID, id, operator, note string) (WithdrawOrder, error) {
	order, found, err := s.store.GetWithdraw(ctx, tenantID, id)
	if err != nil {
		return WithdrawOrder{}, err
	}
	if !found {
		return WithdrawOrder{}, ErrWithdrawNotFound
	}
	if err := s.recheckSafety(ctx, order); err != nil {
		return WithdrawOrder{}, err
	}
	now := s.now()
	operator = strings.TrimSpace(operator)
	note = strings.TrimSpace(note)
	updated, moved, err := s.store.AdvanceWithdraw(ctx, tenantID, id,
		WithdrawPendingReview, WithdrawApproved,
		WithdrawPatch{ReviewOperator: &operator, ReviewNote: &note, ReviewedAt: &now})
	if err != nil {
		return WithdrawOrder{}, err
	}
	if !moved {
		// Already approved/refunding/settled: report a conflict instead of
		// paying a second time.
		return WithdrawOrder{}, ErrWithdrawState
	}
	s.audit(ctx, tenantID, updated.OpenID, updated.CardNo, EventWithdrawReviewed,
		operator, "", "status=approved amount="+updated.Amount.String())
	return s.payoutIfPossible(ctx, updated)
}

// recheckSafety is the approval-time gate. Quote.Available subtracts this
// order's own frozen amount, so we add it back when asking "is there still
// enough" — the comparison is against the balance *excluding* this request.
// Holds are checked separately because a fresh charging session after submit
// is exactly the money-already-delivered case that must never be refunded.
func (s *WithdrawService) recheckSafety(ctx context.Context, o WithdrawOrder) error {
	q, err := s.Quote(ctx, o.TenantID, o.OpenID)
	if err != nil {
		return err
	}
	if !q.Settings.Enabled {
		return &WithdrawUnsafeError{Reason: "提现功能已关闭"}
	}
	if q.OnHold.GreaterThan(money.Zero()) {
		return &WithdrawUnsafeError{Reason: "用户已开始充电，下发到充电桩的金额不可提现，请先结束充电"}
	}
	// Quote.Available = min(principal − holds − frozen, refundable), and
	// `frozen` already includes THIS order. To judge whether this request is
	// still fundable, remove this order from both sides of that formula and
	// re-derive the cap for this amount alone.
	otherFrozen := q.Frozen.Sub(o.Amount)
	if otherFrozen.IsNegative() {
		otherFrozen = money.Zero()
	}
	balanceForThis := q.Principal.Sub(q.OnHold).Sub(otherFrozen)
	if balanceForThis.LessThan(o.Amount) {
		return &WithdrawUnsafeError{Reason: "可用余额不足，无法放行"}
	}
	// The original WeChat payments can also be consumed by a concurrent
	// refund after submit. Re-check the refundable cap against this order.
	if q.RefundCapped && q.Refundable.LessThan(o.Amount) {
		return &WithdrawUnsafeError{Reason: "原支付单可退额度不足，无法原路退回"}
	}
	return nil
}

// Reject cancels a request and releases the frozen amount. A reason is
// mandatory: the customer sees it on the H5 page.
func (s *WithdrawService) Reject(ctx context.Context, tenantID, id, operator, note string) (WithdrawOrder, error) {
	note = strings.TrimSpace(note)
	if note == "" {
		return WithdrawOrder{}, ErrWithdrawNoteNeeded
	}
	order, found, err := s.store.GetWithdraw(ctx, tenantID, id)
	if err != nil {
		return WithdrawOrder{}, err
	}
	if !found {
		return WithdrawOrder{}, ErrWithdrawNotFound
	}
	now := s.now()
	operator = strings.TrimSpace(operator)
	updated, moved, err := s.store.AdvanceWithdraw(ctx, tenantID, id,
		WithdrawPendingReview, WithdrawRejected,
		WithdrawPatch{ReviewOperator: &operator, ReviewNote: &note, ReviewedAt: &now})
	if err != nil {
		return WithdrawOrder{}, err
	}
	if !moved {
		// An approved-but-not-yet-refunded order may still be rejected: no money
		// has left the platform in that state.
		if order.Status != WithdrawApproved {
			return WithdrawOrder{}, ErrWithdrawState
		}
		updated, moved, err = s.store.AdvanceWithdraw(ctx, tenantID, id,
			WithdrawApproved, WithdrawRejected,
			WithdrawPatch{ReviewOperator: &operator, ReviewNote: &note, ReviewedAt: &now})
		if err != nil {
			return WithdrawOrder{}, err
		}
		if !moved {
			return WithdrawOrder{}, ErrWithdrawState
		}
	}
	s.audit(ctx, tenantID, updated.OpenID, updated.CardNo, EventWithdrawReviewed,
		operator, "", "status=rejected amount="+updated.Amount.String())
	return updated, nil
}

// Cancel lets the owner withdraw a request that no operator has looked at yet.
func (s *WithdrawService) Cancel(ctx context.Context, tenantID, openID, id string) (WithdrawOrder, error) {
	order, found, err := s.store.GetWithdraw(ctx, tenantID, id)
	if err != nil {
		return WithdrawOrder{}, err
	}
	if !found || order.OpenID != openID {
		return WithdrawOrder{}, ErrWithdrawNotFound
	}
	note := "customer canceled"
	updated, moved, err := s.store.AdvanceWithdraw(ctx, tenantID, id,
		WithdrawPendingReview, WithdrawCanceled, WithdrawPatch{ReviewNote: &note})
	if err != nil {
		return WithdrawOrder{}, err
	}
	if !moved {
		return WithdrawOrder{}, ErrWithdrawState
	}
	s.audit(ctx, tenantID, openID, updated.CardNo, EventWithdrawCanceled,
		"ActorCustomer", "", "amount="+updated.Amount.String())
	return updated, nil
}

// ListByUser is the customer's own history.
func (s *WithdrawService) ListByUser(ctx context.Context, tenantID, openID string, limit, offset int) ([]WithdrawOrder, error) {
	return s.store.ListWithdrawsByUser(ctx, tenantID, openID, limit, offset)
}

// GetForUser reads one order, refusing another customer's id.
func (s *WithdrawService) GetForUser(ctx context.Context, tenantID, openID, id string) (WithdrawOrder, error) {
	order, found, err := s.store.GetWithdraw(ctx, tenantID, id)
	if err != nil {
		return WithdrawOrder{}, err
	}
	if !found || order.OpenID != openID {
		return WithdrawOrder{}, ErrWithdrawNotFound
	}
	return order, nil
}

// List is the admin console view.
func (s *WithdrawService) List(ctx context.Context, tenantID string, f WithdrawFilter) ([]WithdrawOrder, error) {
	return s.store.ListWithdraws(ctx, tenantID, f)
}

// Get reads one order for the admin console.
func (s *WithdrawService) Get(ctx context.Context, tenantID, id string) (WithdrawOrder, bool, error) {
	return s.store.GetWithdraw(ctx, tenantID, id)
}

// Customer resolves the profile behind an order (card number, nickname).
func (s *WithdrawService) Customer(ctx context.Context, tenantID, openID string) (Customer, bool) {
	if s.customers == nil {
		return Customer{}, false
	}
	c, ok, err := s.customers.Get(ctx, tenantID, openID)
	if err != nil {
		return Customer{}, false
	}
	return c, ok
}

// Settings exposes the tenant policy to the admin console.
func (s *WithdrawService) Settings(ctx context.Context, tenantID string) (WithdrawSettings, error) {
	return s.settings.WithdrawSettings(ctx, tenantID)
}

// TopUps lists the top-ups that could still be refunded. The admin detail view
// uses it to show where the money came from before approving a payout.
func (s *WithdrawService) TopUps(ctx context.Context, tenantID, openID string) ([]TopUp, error) {
	if s.topups == nil {
		return nil, nil
	}
	return s.topups.ListTopUps(ctx, tenantID, openID)
}

// SaveSettings validates and persists the tenant policy.
func (s *WithdrawService) SaveSettings(ctx context.Context, tenantID string, v WithdrawSettings) (WithdrawSettings, error) {
	if v.DailyMaxCount < 0 || v.FeePermille < 0 || v.FeePermille > 1000 {
		return WithdrawSettings{}, ErrInvalidAmount
	}
	if v.MinAmount.IsNegative() || v.DailyLimit.IsNegative() || v.AutoApproveBelow.IsNegative() {
		return WithdrawSettings{}, ErrInvalidAmount
	}
	if v.DailyLimit.LessThan(v.MinAmount) {
		return WithdrawSettings{}, ErrInvalidAmount
	}
	if err := s.settings.SaveWithdrawSettings(ctx, tenantID, v); err != nil {
		return WithdrawSettings{}, err
	}
	return v, nil
}

// payoutIfPossible hands an approved order to the refund channel. With no
// channel wired (steps 1-3) the order simply stays approved: frozen, unpaid,
// and visible to the operator as "待退款".
func (s *WithdrawService) payoutIfPossible(ctx context.Context, o WithdrawOrder) (WithdrawOrder, error) {
	if s.payout == nil {
		log.Printf("INFO withdraw approved without payout channel id=%s amount=%s (awaiting refund integration)",
			o.ID, o.Amount.String())
		return o, nil
	}
	status, err := s.payout.Payout(ctx, o)
	if err != nil {
		log.Printf("WARN withdraw payout failed id=%s err=%v", o.ID, err)
		return o, err
	}
	if status == "" {
		return o, nil
	}
	updated, _, err := s.store.AdvanceWithdraw(ctx, o.TenantID, o.ID,
		WithdrawApproved, status, WithdrawPatch{})
	if err != nil {
		return o, err
	}
	return updated, nil
}

func (s *WithdrawService) startOfToday() time.Time {
	now := s.now().In(s.loc)
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.loc)
}

func (s *WithdrawService) audit(ctx context.Context, tenantID, openID, cardNo, action, actor, ip, detail string) {
	if s.events == nil {
		return
	}
	e := CustomerEvent{TenantID: tenantID, OpenID: openID, CardNo: cardNo,
		Action: action, Actor: actor, IP: ip, Detail: detail, CreatedAt: s.now()}
	if e.ID == "" {
		e.ID = "AE" + newTraceID()
	}
	if err := s.events.WriteEvent(ctx, e); err != nil {
		log.Printf("WARN withdraw audit write failed tenant=%s action=%s err=%v", tenantID, action, err)
	}
}

// withdrawFee applies a permille fee with half-up integer rounding. It is zero
// by default; the field exists so an operator can cover the refund cost without
// a schema change.
func withdrawFee(amount money.Money, permille int) money.Money {
	if permille <= 0 {
		return money.Zero()
	}
	units := (amount.Units()*int64(permille) + 500) / 1000
	return money.FromUnits(units)
}
