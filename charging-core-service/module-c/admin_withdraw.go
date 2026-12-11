package customer

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	admin "github.com/RARHeTec/OpenCharge/charging-core-service/module-admin"
)

// AdminWithdrawStore adapts the withdrawal service to module-admin's neutral
// port. Same bridge pattern as AdminUserStore: the dependency stays one-way
// (module-c → module-admin), so the review rules live here and the HTTP surface
// lives there.
type AdminWithdrawStore struct {
	Svc *WithdrawService
}

var _ admin.WithdrawStore = (*AdminWithdrawStore)(nil)

func (a *AdminWithdrawStore) ListWithdraws(ctx context.Context, tenantID string, q admin.WithdrawQuery) ([]admin.WithdrawView, error) {
	rows, err := a.Svc.List(ctx, tenantID, WithdrawFilter{
		Status: q.Status, Keyword: q.Keyword, OpenID: q.OpenID,
		Limit: q.Limit, Offset: q.Offset,
	})
	if err != nil {
		return nil, err
	}
	out := make([]admin.WithdrawView, 0, len(rows))
	for _, o := range rows {
		out = append(out, a.toView(ctx, tenantID, o))
	}
	return out, nil
}

func (a *AdminWithdrawStore) GetWithdraw(ctx context.Context, tenantID, id string) (admin.WithdrawView, bool, error) {
	o, found, err := a.Svc.Get(ctx, tenantID, id)
	if err != nil || !found {
		return admin.WithdrawView{}, found, err
	}
	return a.toView(ctx, tenantID, o), true, nil
}

func (a *AdminWithdrawStore) ApproveWithdraw(ctx context.Context, tenantID, id, operator, note string) (admin.WithdrawView, error) {
	o, err := a.Svc.Approve(ctx, tenantID, id, operator, note)
	if err != nil {
		return admin.WithdrawView{}, withdrawPortError(err)
	}
	return a.toView(ctx, tenantID, o), nil
}

func (a *AdminWithdrawStore) RejectWithdraw(ctx context.Context, tenantID, id, operator, note string) (admin.WithdrawView, error) {
	o, err := a.Svc.Reject(ctx, tenantID, id, operator, note)
	if err != nil {
		return admin.WithdrawView{}, withdrawPortError(err)
	}
	return a.toView(ctx, tenantID, o), nil
}

func (a *AdminWithdrawStore) WithdrawQuote(ctx context.Context, tenantID, openID string) (admin.WithdrawQuoteView, error) {
	q, err := a.Svc.Quote(ctx, tenantID, openID)
	if err != nil {
		return admin.WithdrawQuoteView{}, err
	}
	return admin.WithdrawQuoteView{
		PrincipalYuan: q.Principal.FormatYuan(), BonusYuan: q.Bonus.FormatYuan(),
		OnHoldYuan: q.OnHold.FormatYuan(), FrozenYuan: q.Frozen.FormatYuan(),
		RefundableYuan: q.Refundable.FormatYuan(), AvailableYuan: q.Available.FormatYuan(),
		RefundCapped: q.RefundCapped,
	}, nil
}

func (a *AdminWithdrawStore) WithdrawTopUps(ctx context.Context, tenantID, openID string) ([]admin.WithdrawTopUpView, error) {
	tops, err := a.Svc.TopUps(ctx, tenantID, openID)
	if err != nil {
		return nil, err
	}
	out := make([]admin.WithdrawTopUpView, 0, len(tops))
	for _, t := range tops {
		out = append(out, admin.WithdrawTopUpView{
			PaymentID: t.PaymentID, OutTradeNo: t.OutTradeNo,
			AmountCents: t.AmountCents, RefundedCents: t.RefundedCents,
			RefundableCents: t.RefundableCents(), PaidAt: t.PaidAt,
		})
	}
	return out, nil
}

func (a *AdminWithdrawStore) WithdrawPolicy(ctx context.Context, tenantID string) (admin.WithdrawPolicy, error) {
	s, err := a.Svc.Settings(ctx, tenantID)
	if err != nil {
		return admin.WithdrawPolicy{}, err
	}
	return toPolicy(s), nil
}

func (a *AdminWithdrawStore) SaveWithdrawPolicy(ctx context.Context, tenantID string, p admin.WithdrawPolicyPatch) (admin.WithdrawPolicy, error) {
	cur, err := a.Svc.Settings(ctx, tenantID)
	if err != nil {
		return admin.WithdrawPolicy{}, err
	}
	if p.Enabled != nil {
		cur.Enabled = *p.Enabled
	}
	if p.ReviewEnabled != nil {
		cur.ReviewEnabled = *p.ReviewEnabled
	}
	if p.DailyMaxCount != nil {
		cur.DailyMaxCount = *p.DailyMaxCount
	}
	if p.FeePermille != nil {
		cur.FeePermille = *p.FeePermille
	}
	for _, f := range []struct {
		raw string
		dst *money.Money
	}{
		{deref(p.AutoApproveBelowYuan), &cur.AutoApproveBelow},
		{deref(p.DailyLimitYuan), &cur.DailyLimit},
		{deref(p.MinYuan), &cur.MinAmount},
	} {
		if strings.TrimSpace(f.raw) == "" {
			continue
		}
		parsed, err := money.ParseYuan(f.raw)
		if err != nil || parsed.IsNegative() {
			return admin.WithdrawPolicy{}, &admin.WithdrawError{Status: http.StatusBadRequest,
				Message: "金额格式不正确：" + f.raw}
		}
		*f.dst = parsed
	}
	saved, err := a.Svc.SaveSettings(ctx, tenantID, cur)
	if err != nil {
		return admin.WithdrawPolicy{}, withdrawPortError(err)
	}
	return toPolicy(saved), nil
}

func (a *AdminWithdrawStore) toView(ctx context.Context, tenantID string, o WithdrawOrder) admin.WithdrawView {
	v := admin.WithdrawView{
		ID: o.ID, OpenID: o.OpenID, CardNo: o.CardNo,
		AmountYuan: o.Amount.FormatYuan(), FeeYuan: o.Fee.FormatYuan(),
		NetAmountYuan: o.NetAmount.FormatYuan(),
		Status:        o.Status, StatusText: WithdrawStatusText(o.Status),
		Reason: o.Reason, ReviewOperator: o.ReviewOperator, ReviewNote: o.ReviewNote,
		CreatedAt: o.CreatedAt, ReviewedAt: o.ReviewedAt, FinishedAt: o.FinishedAt,
	}
	if c, ok := a.Svc.Customer(ctx, tenantID, o.OpenID); ok {
		v.Nickname = c.Nickname
		if c.CardNo != "" {
			v.CardNo = c.CardNo
		}
		v.UserStatus = c.Status
	}
	return v
}

func toPolicy(s WithdrawSettings) admin.WithdrawPolicy {
	return admin.WithdrawPolicy{
		Enabled: s.Enabled, ReviewEnabled: s.ReviewEnabled,
		AutoApproveBelowYuan: s.AutoApproveBelow.FormatYuan(),
		DailyLimitYuan:       s.DailyLimit.FormatYuan(),
		DailyMaxCount:        s.DailyMaxCount,
		MinYuan:              s.MinAmount.FormatYuan(),
		FeePermille:          s.FeePermille,
	}
}

// withdrawPortError turns a domain error into the HTTP status the admin
// endpoint should answer with.
func withdrawPortError(err error) error {
	if err == nil {
		return nil
	}
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, ErrWithdrawNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrWithdrawState), errors.Is(err, ErrWithdrawPending):
		status = http.StatusConflict
	case errors.Is(err, ErrWithdrawNoteNeeded):
		status = http.StatusBadRequest
	}
	return &admin.WithdrawError{Status: status, Message: err.Error()}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
