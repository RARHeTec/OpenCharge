package payment

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/wechatpay"
	"github.com/RARHeTec/OpenCharge/charging-core-service/module-payment-clearing/refund"
)

// Channel implements the C-end PayChannel port with a real WeChat client, and
// exposes the payment-recorder + refund store used by both modules.
type Channel struct {
	Merchants *MerchantRegistry
	Refunds   refund.Store
	NotifyURL string
	HTTP      *http.Client
}

// ClientFor returns a WeChat v3 client for a tenant.
func (c *Channel) ClientFor(tenantID string) (*wechatpay.Client, bool) {
	if c == nil || c.Merchants == nil {
		return nil, false
	}
	m, ok := c.Merchants.Get(tenantID)
	if !ok {
		return nil, false
	}
	cl := wechatpay.NewClient(m)
	if c.HTTP != nil {
		cl.HTTP = c.HTTP
	}
	return cl, true
}

// CreateNativePay satisfies customer.PayChannel. It converts the already-final
// cent amount into a Native QR payment; no further money conversion occurs.
func (c *Channel) CreateNativePay(ctx context.Context, tenantID, outTradeNo, description string, amountCents int64, notifyURL string) (string, error) {
	cl, ok := c.ClientFor(tenantID)
	if !ok {
		return "", fmt.Errorf("payment: no merchant for tenant %s", tenantID)
	}
	if notifyURL == "" {
		notifyURL = c.NotifyURL
	}
	res, err := cl.NativePay(ctx, wechatpay.NativePayRequest{
		OutTradeNo: outTradeNo, Description: description,
		AmountCents: amountCents, NotifyURL: notifyURL,
	})
	if err != nil {
		return "", err
	}
	return res.CodeURL, nil
}

// CreateJSAPIPay satisfies customer.PayChannel for in-WeChat payments. It
// returns the signed parameter set for WeixinJSBridge; the cents amount is
// already final, so no money conversion happens here.
func (c *Channel) CreateJSAPIPay(ctx context.Context, tenantID, outTradeNo, description, appID, openID string, amountCents int64, notifyURL string) (wechatpay.JSAPIParams, error) {
	cl, ok := c.ClientFor(tenantID)
	if !ok {
		return wechatpay.JSAPIParams{}, fmt.Errorf("payment: no merchant for tenant %s", tenantID)
	}
	if notifyURL == "" {
		notifyURL = c.NotifyURL
	}
	return cl.JSAPIPay(ctx, wechatpay.JSAPIPayRequest{
		AppID: appID, OutTradeNo: outTradeNo, Description: description,
		AmountCents: amountCents, NotifyURL: notifyURL, OpenID: openID,
	})
}

// QueryOrder satisfies customer.OrderQuerier: active-query fallback for a lost
// callback. It returns WeChat's trade_state (SUCCESS/NOTPAY/...) verbatim.
func (c *Channel) QueryOrder(ctx context.Context, tenantID, outTradeNo string) (state string, cents int64, err error) {
	cl, ok := c.ClientFor(tenantID)
	if !ok {
		return "", 0, fmt.Errorf("payment: no merchant for tenant %s", tenantID)
	}
	res, err := cl.QueryOrder(ctx, outTradeNo)
	if err != nil {
		return "", 0, err
	}
	return res.TradeState, res.Amount.Total, nil
}

// Refund satisfies refund.Gateway using the tenant's WeChat client. It is the
// post-commit network call (gate 4): no DB lock is held here.
func (c *Channel) Refund(ctx context.Context, tenantID, outTradeNo, outRefundNo string,
	refundCents, totalCents int64, reason string) (string, error) {
	cl, ok := c.ClientFor(tenantID)
	if !ok {
		return "", fmt.Errorf("payment: no merchant for tenant %s", tenantID)
	}
	res, err := cl.Refund(ctx, wechatpay.RefundRequest{
		OutTradeNo: outTradeNo, OutRefundNo: outRefundNo,
		RefundCents: refundCents, TotalCents: totalCents, Reason: reason,
		NotifyURL: c.NotifyURL,
	})
	if err != nil {
		return "", err
	}
	return res.RefundID, nil
}

// MerchantID exposes the configured mch_id for a tenant (used when recording
// a paid payment). The C-end detects this optional method by interface.
func (c *Channel) MerchantID(tenantID string) string {
	if m, ok := c.Merchants.Get(tenantID); ok {
		return m.MchID
	}
	return ""
}

// RecordPaidPayment satisfies customer.PaymentRecorder: it writes a paid
// payment row keyed by the recharge order id, enabling original-path refunds.
func (c *Channel) RecordPaidPayment(ctx context.Context, tenantID, userID, outTradeNo, merchantID string, amountCents int64, at time.Time) error {
	// outTradeNo is the recharge order id (RC...); use it as the payment id so
	// the exception-refund flow can find it from the order.
	now := at
	return c.Refunds.SavePayment(ctx, refund.Payment{
		ID: outTradeNo, TenantID: tenantID, UserID: userID, OutTradeNo: outTradeNo,
		MerchantID: merchantID, Source: "wallet_topup", AmountCents: amountCents,
		Status: "paid", CreatedAt: now, PaidAt: &now,
	})
}
