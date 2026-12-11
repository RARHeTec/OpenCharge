package customer

import (
	"context"

	admin "github.com/RARHeTec/OpenCharge/charging-core-service/module-admin"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// AdminUserStore bridges the C-end customer store to module-admin's neutral
// user port, keeping the dependency one-way (admin never imports module-c).
// It is the customer-side counterpart of payment.AdminAdapter.
type AdminUserStore struct {
	Store   Store
	Wallets storage.WalletStore
}

var _ admin.UserStore = (*AdminUserStore)(nil)

func (a *AdminUserStore) ListUsers(ctx context.Context, tenantID string, q admin.UserQuery) ([]admin.User, error) {
	rows, err := a.Store.List(ctx, tenantID, ListFilter{
		Keyword: q.Keyword, Status: q.Status, Limit: q.Limit, Offset: q.Offset,
	})
	if err != nil {
		return nil, err
	}
	out := make([]admin.User, 0, len(rows))
	for _, c := range rows {
		out = append(out, a.toAdminUser(ctx, c))
	}
	return out, nil
}

func (a *AdminUserStore) GetUser(ctx context.Context, tenantID, userID string) (admin.User, bool, error) {
	c, found, err := a.Store.Get(ctx, tenantID, userID)
	if err != nil || !found {
		return admin.User{}, false, err
	}
	return a.toAdminUser(ctx, c), true, nil
}

func (a *AdminUserStore) UpdateUser(ctx context.Context, tenantID, userID string, p admin.UserPatch) (admin.User, bool, error) {
	c, found, err := a.Store.Update(ctx, tenantID, userID, UserPatch{
		Nickname:         p.Nickname,
		Remark:           p.Remark,
		Status:           p.Status,
		StatusReason:     p.StatusReason,
		CardStartEnabled: p.CardStartEnabled,
		Operator:         p.Operator,
	})
	if err != nil || !found {
		return admin.User{}, found, err
	}
	return a.toAdminUser(ctx, c), true, nil
}

// toAdminUser maps a customer plus its wallet balance. The wallet is read per
// row: the admin list is capped at a few hundred users and the lookup is a
// primary-key hit, which keeps the port free of a second store abstraction.
func (a *AdminUserStore) toAdminUser(ctx context.Context, c Customer) admin.User {
	var balanceCents int64
	if a.Wallets != nil {
		if w, ok, err := a.Wallets.Get(ctx, c.OpenID, c.TenantID); err == nil && ok {
			balanceCents = w.Principal.ToCents()
		}
	}
	return admin.User{
		ID:               c.OpenID,
		TenantID:         c.TenantID,
		OpenID:           c.OpenID,
		CardNo:           c.CardNo,
		Nickname:         c.Nickname,
		Avatar:           c.Avatar,
		Status:           statusOrDefault(c.Status),
		StatusReason:     c.StatusReason,
		Remark:           c.Remark,
		CardStartEnabled: c.CardStartEnabled,
		BalanceCents:     balanceCents,
		CreatedAt:        c.CreatedAt,
		UpdatedAt:        c.UpdatedAt,
		UpdatedBy:        c.UpdatedBy,
	}
}

func statusOrDefault(status string) string {
	if s, err := NormalizeStatus(status); err == nil {
		return s
	}
	return CustomerDisabled
}
