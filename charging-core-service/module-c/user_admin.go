package customer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	admin "github.com/RARHeTec/OpenCharge/charging-core-service/module-admin"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// AdminUserStore bridges the C-end customer store to module-admin's neutral
// user port, keeping the dependency one-way (admin never imports module-c).
// It is the customer-side counterpart of payment.AdminAdapter.
type AdminUserStore struct {
	Store   Store
	Wallets storage.WalletStore
	// API is optional. When set, a manual top-up pushes the new balance to the
	// piles the customer is charging on right now — the same rule the WeChat
	// callback follows, otherwise the money exists but the gun still stops at
	// the old ceiling.
	API *API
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

// RechargeUser credits a wallet by hand. The money path is the store's
// responsibility: the adapter resolves the customer, credits once per request
// id, records the top-up and pushes the balance to any live session.
func (a *AdminUserStore) RechargeUser(ctx context.Context, tenantID, userID string, r admin.UserRecharge) (admin.RechargeResult, error) {
	c, found, err := a.Store.Get(ctx, tenantID, userID)
	if err != nil {
		return admin.RechargeResult{}, err
	}
	if !found {
		return admin.RechargeResult{}, admin.ErrUserNotFound
	}
	amount, err := money.ParseYuan(r.AmountYuan)
	if err != nil || amount.ToCents() <= 0 {
		return admin.RechargeResult{}, admin.ErrRechargeNotAllowed
	}
	// One key for both sides of the write: the wallet txn and the audit row are
	// derived from the same request id, so a replayed submit credits once and
	// leaves one row behind.
	reqID := strings.TrimSpace(r.RequestID)
	if reqID == "" {
		reqID = newTraceID()
	}
	txnID := "ADM:" + tenantID + ":" + reqID
	orderID := manualRechargeID(tenantID, reqID)

	w, err := a.Wallets.Credit(ctx, c.OpenID, tenantID, txnID, amount)
	if err != nil {
		return admin.RechargeResult{}, err
	}
	now := time.Now()
	order := RechargeOrder{
		ID: orderID, TenantID: tenantID, UserID: c.OpenID, CardNo: c.CardNo,
		Amount: amount, Status: "paid", Channel: RechargeChannelManual,
		Operator: r.Operator, Reason: r.Reason, CreatedAt: now, PaidAt: &now,
	}
	if err := a.Store.SaveOrder(ctx, order); err != nil {
		return admin.RechargeResult{}, err
	}
	if a.API != nil {
		a.API.pushBalance(ctx, tenantID, c.OpenID)
	}
	u, _, err := a.GetUser(ctx, tenantID, userID)
	if err != nil {
		return admin.RechargeResult{}, err
	}
	return admin.RechargeResult{
		User:         u,
		RechargeID:   orderID,
		AmountCents:  amount.ToCents(),
		BalanceCents: w.Principal.ToCents(),
		Channel:      RechargeChannelManual,
	}, nil
}

// manualRechargeID turns a request id into a stable order id. Hashing keeps the
// primary key bounded and safe whatever the client sends, while staying
// tenant-scoped so two tenants may reuse the same request id.
func manualRechargeID(tenantID, requestID string) string {
	sum := sha256.Sum256([]byte(tenantID + "\x00" + requestID))
	return "RCM" + hex.EncodeToString(sum[:10])
}

func statusOrDefault(status string) string {
	if s, err := NormalizeStatus(status); err == nil {
		return s
	}
	return CustomerDisabled
}
