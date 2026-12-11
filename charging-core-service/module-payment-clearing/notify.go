package payment

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/RARHeTec/OpenCharge/charging-common/wechatpay"
)

// PaidHook is called after a VERIFIED WeChat payment notification. The tenant
// comes from the merchant certificate serial matched in the registry, never
// from the request body (Q4).
type PaidHook func(tenantID, outTradeNo, transactionID string, amountCents int64)

// RefundHook is called after a VERIFIED refund notification.
type RefundHook func(tenantID, outRefundNo, status, wxRefundID string, amountCents int64)

// RegisterNotify mounts WeChat Pay v3 callbacks. These routes have no API Key:
// authenticity comes from the platform-callback signature (Q4).
func (c *Channel) RegisterNotify(mux *http.ServeMux, onPaid PaidHook, onRefund RefundHook) {
	mux.HandleFunc("/api/pay/wechat/notify", func(w http.ResponseWriter, r *http.Request) {
		c.handleNotify(w, r, "transaction", onPaid, onRefund)
	})
	mux.HandleFunc("/api/pay/wechat/refund-notify", func(w http.ResponseWriter, r *http.Request) {
		c.handleNotify(w, r, "refund", onPaid, onRefund)
	})
}

func (c *Channel) handleNotify(w http.ResponseWriter, r *http.Request, kind string, onPaid PaidHook, onRefund RefundHook) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	serial := r.Header.Get("Wechatpay-Serial")
	timestamp := r.Header.Get("Wechatpay-Timestamp")
	nonce := r.Header.Get("Wechatpay-Nonce")
	signature := r.Header.Get("Wechatpay-Signature")

	// The callback serial identifies the tenant: a platform certificate serial
	// (平台证书模式) or a WeChat Pay public key id (公钥模式). Both are registered
	// per tenant at boot, so an unknown serial is rejected here.
	tenantID, merchant, ok := c.Merchants.findByVerifierKey(serial)
	if !ok {
		slog.Warn("wechat notify: unknown verifier serial", "serial", serial)
		writeAck(w, false)
		return
	}
	if err := merchant.VerifyCallbackHeader(serial, timestamp, nonce, signature, string(body)); err != nil {
		slog.Warn("wechat notify: bad signature", "tenant", tenantID, "err", err)
		writeAck(w, false)
		return
	}
	var n wechatpay.Notification
	if err := json.Unmarshal(body, &n); err != nil {
		writeAck(w, false)
		return
	}
	plain, err := merchant.DecryptResource(n.Resource)
	if err != nil {
		slog.Warn("wechat notify: decrypt failed", "tenant", tenantID, "err", err)
		writeAck(w, false)
		return
	}

	if kind == "refund" || strings.Contains(n.ResourceType, "refund") {
		var p wechatpay.ParsedRefund
		if json.Unmarshal(plain, &p) != nil || onRefund == nil {
			writeAck(w, false)
			return
		}
		onRefund(tenantID, p.OutRefundNo, wechatRefundStatus(p.RefundStatus), p.RefundID, p.Amount.Refund)
	} else {
		var p wechatpay.ParsedPayment
		if json.Unmarshal(plain, &p) != nil || onPaid == nil {
			writeAck(w, false)
			return
		}
		if p.TradeState != "SUCCESS" {
			writeAck(w, true) // non-success states are acknowledged, not applied
			return
		}
		onPaid(tenantID, p.OutTradeNo, p.TransactionID, p.Amount.Total)
	}
	writeAck(w, true)
}

func writeAck(w http.ResponseWriter, ok bool) {
	w.Header().Set("Content-Type", "application/json")
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"FAIL","message":"signature or decrypt failed"}`))
		return
	}
	_, _ = w.Write([]byte(`{"code":"SUCCESS","message":"ok"}`))
}

// wechatRefundStatus maps WeChat's CLOSED/SUCCESS/PROCESSING/ABNORMAL into our
// monotonic pending|success|failed model.
func wechatRefundStatus(s string) string {
	switch strings.ToUpper(s) {
	case "SUCCESS":
		return "success"
	case "CLOSED", "ABNORMAL":
		return "failed"
	default: // PROCESSING
		return "pending"
	}
}

func (r *MerchantRegistry) findByVerifierKey(serial string) (string, wechatpay.Merchant, bool) {
	if r == nil {
		return "", wechatpay.Merchant{}, false
	}
	for tenantID, m := range r.merchants {
		if _, ok := m.Verifier(serial); ok {
			return tenantID, m, true
		}
	}
	return "", wechatpay.Merchant{}, false
}
