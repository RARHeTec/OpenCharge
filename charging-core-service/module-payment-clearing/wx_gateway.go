package payment

import (
	"context"
	"encoding/json"

	"github.com/RARHeTec/OpenCharge/charging-common/wechatpay"
	"github.com/RARHeTec/OpenCharge/charging-core-service/module-payment-clearing/refund"
)

// WXGateway adapts the WeChat Pay v3 client to the refund gateway port.
type WXGateway struct {
	Client *wechatpay.Client
}

var _ refund.Gateway = (*WXGateway)(nil)

func (g *WXGateway) Refund(ctx context.Context, tenantID, outTradeNo, outRefundNo string,
	refundCents, totalCents int64, reason string) (string, error) {
	res, err := g.Client.Refund(ctx, wechatpay.RefundRequest{
		OutTradeNo: outTradeNo, OutRefundNo: outRefundNo,
		RefundCents: refundCents, TotalCents: totalCents, Reason: reason,
	})
	if err != nil {
		return "", err
	}
	return res.RefundID, nil
}

// NotifyGateway verifies and decrypts a WeChat refund callback, returning the
// parsed status. Signature is checked BEFORE decryption (never trust the body).
func NotifyGateway(m wechatpay.Merchant, serial, timestamp, nonce, signature, body string) (wechatpay.ParsedRefund, error) {
	var n wechatpay.Notification
	if err := json.Unmarshal([]byte(body), &n); err != nil {
		return wechatpay.ParsedRefund{}, err
	}
	if err := m.VerifyCallbackHeader(serial, timestamp, nonce, signature, body); err != nil {
		return wechatpay.ParsedRefund{}, err
	}
	plain, err := m.DecryptResource(n.Resource)
	if err != nil {
		return wechatpay.ParsedRefund{}, err
	}
	var parsed wechatpay.ParsedRefund
	if err := json.Unmarshal(plain, &parsed); err != nil {
		return wechatpay.ParsedRefund{}, err
	}
	return parsed, nil
}
