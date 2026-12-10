package wechatpay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const defaultBaseURL = "https://api.mch.weixin.qq.com"

// Client talks to WeChat Pay v3 with a tenant's merchant credentials.
type Client struct {
	Merchant Merchant
	BaseURL  string
	HTTP     *http.Client
	Now      func() time.Time
}

func NewClient(m Merchant) *Client {
	return &Client{Merchant: m, BaseURL: defaultBaseURL,
		HTTP: &http.Client{Timeout: 10 * time.Second}, Now: time.Now}
}

// NativePayRequest creates a Native (QR-code) payment. Amount is in cents:
// Q2 says the cent is the authoritative currency across the WeChat boundary.
type NativePayRequest struct {
	OutTradeNo  string `json:"out_trade_no"`
	Description string `json:"description"`
	AmountCents int64  `json:"-"`
	NotifyURL   string `json:"notify_url"`
}

type nativePayPayload struct {
	OutTradeNo  string `json:"out_trade_no"`
	Description string `json:"description"`
	NotifyURL   string `json:"notify_url"`
	Amount      struct {
		Total    int64  `json:"total"`
		Currency string `json:"currency"`
	} `json:"amount"`
}

type NativePayResult struct {
	CodeURL    string `json:"code_url"`
	PrepayID   string `json:"prepay_id,omitempty"`
	OutTradeNo string `json:"out_trade_no,omitempty"`
}

// NativePay creates a QR payment and returns the code_url for the H5 page.
func (c *Client) NativePay(ctx context.Context, req NativePayRequest) (NativePayResult, error) {
	if req.AmountCents <= 0 {
		return NativePayResult{}, fmt.Errorf("wechatpay: amount must be positive cents")
	}
	var p nativePayPayload
	p.OutTradeNo = req.OutTradeNo
	p.Description = req.Description
	p.NotifyURL = req.NotifyURL
	p.Amount.Total = req.AmountCents
	p.Amount.Currency = "CNY"
	body, err := json.Marshal(p)
	if err != nil {
		return NativePayResult{}, err
	}
	var out NativePayResult
	if err := c.do(ctx, http.MethodPost, "/v3/pay/transactions/native", body, &out); err != nil {
		return NativePayResult{}, err
	}
	return out, nil
}

// RefundRequest issues a domestic refund. Both amounts are cents.
type RefundRequest struct {
	OutTradeNo   string
	OutRefundNo  string
	RefundCents  int64
	TotalCents   int64
	Reason       string
	NotifyURL    string
}

type refundPayload struct {
	OutTradeNo  string `json:"out_trade_no"`
	OutRefundNo string `json:"out_refund_no"`
	Reason      string `json:"reason,omitempty"`
	NotifyURL   string `json:"notify_url,omitempty"`
	Amount      struct {
		Refund   int64  `json:"refund"`
		Total    int64  `json:"total"`
		Currency string `json:"currency"`
	} `json:"amount"`
}

type RefundResult struct {
	RefundID    string `json:"refund_id"`
	OutRefundNo string `json:"out_refund_no"`
	Status      string `json:"status"`
}

func (c *Client) Refund(ctx context.Context, req RefundRequest) (RefundResult, error) {
	if req.RefundCents <= 0 || req.TotalCents <= 0 {
		return RefundResult{}, fmt.Errorf("wechatpay: refund amounts must be positive cents")
	}
	var p refundPayload
	p.OutTradeNo = req.OutTradeNo
	p.OutRefundNo = req.OutRefundNo
	p.Reason = req.Reason
	p.NotifyURL = req.NotifyURL
	p.Amount.Refund = req.RefundCents
	p.Amount.Total = req.TotalCents
	p.Amount.Currency = "CNY"
	body, err := json.Marshal(p)
	if err != nil {
		return RefundResult{}, err
	}
	var out RefundResult
	if err := c.do(ctx, http.MethodPost, "/v3/refund/domestic/refunds", body, &out); err != nil {
		return RefundResult{}, err
	}
	return out, nil
}

// QueryRefund returns the current state of a refund by out_refund_no.
func (c *Client) QueryRefund(ctx context.Context, outRefundNo string) (RefundResult, error) {
	path := "/v3/refund/domestic/refunds/" + outRefundNo
	var out RefundResult
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return RefundResult{}, err
	}
	return out, nil
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, out any) error {
	if !c.Merchant.Valid() {
		return ErrNoMerchant
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}
	auth, _, _, err := c.Merchant.Authorization(method, path, string(body), now())
	if err != nil {
		return err
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &apiErr)
		return fmt.Errorf("%w: HTTP %d %s %s", ErrWeChatAPI, resp.StatusCode, apiErr.Code, apiErr.Message)
	}
	if len(raw) == 0 || out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// Resource is the encrypted resource block inside an API v3 notification.
type Resource struct {
	Algorithm      string `json:"algorithm"`
	AssociatedData string `json:"associated_data"`
	Nonce          string `json:"nonce"`
	Ciphertext     string `json:"ciphertext"`
}

// Notification is the decrypted callback payload.
type Notification struct {
	ID           string   `json:"id"`
	EventType    string   `json:"event_type"`
	ResourceType string   `json:"resource_type"`
	Summary      string   `json:"summary"`
	Resource     Resource `json:"resource"`
}

// ParsedPayment is a decrypted transaction notification resource.
type ParsedPayment struct {
	OutTradeNo   string `json:"out_trade_no"`
	TransactionID string `json:"transaction_id"`
	TradeState   string `json:"trade_state"`
	Amount       struct {
		Total    int64  `json:"total"`
		Currency string `json:"currency"`
	} `json:"amount"`
	PaidAt string `json:"success_time"`
}

// ParsedRefund is a decrypted refund notification resource.
type ParsedRefund struct {
	OutTradeNo  string `json:"out_trade_no"`
	OutRefundNo string `json:"out_refund_no"`
	RefundID    string `json:"refund_id"`
	RefundStatus string `json:"refund_status"`
	Amount      struct {
		Refund int64 `json:"refund"`
		Total  int64 `json:"total"`
	} `json:"amount"`
}
