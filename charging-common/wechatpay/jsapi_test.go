package wechatpay

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestJSAPIPaySendsOpenIDAndSignsParams covers the in-WeChat payment path: the
// order must carry the official-account appid, mchid, payer openid and a cent
// amount, and the returned parameter set must verify with the merchant key.
func TestJSAPIPaySendsOpenIDAndSignsParams(t *testing.T) {
	m := testMerchant(t)
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v3/pay/transactions/jsapi" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		_, _ = io.WriteString(w, `{"prepay_id":"wx_prepay_123"}`)
	}))
	defer srv.Close()

	cl := &Client{Merchant: m, BaseURL: srv.URL, HTTP: srv.Client(),
		Now: func() time.Time { return time.Unix(1700000000, 0) }}

	params, err := cl.JSAPIPay(context.Background(), JSAPIPayRequest{
		AppID: "wx_official_account", OutTradeNo: "RC123", Description: "充电钱包充值",
		AmountCents: 2000, NotifyURL: "https://l.rarhe.cn/api/pay/wechat/notify",
		OpenID: "o5QV72GoXk4C8bgqA015VSdcQAu0",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Request body contract.
	if got["appid"] != "wx_official_account" || got["mchid"] != m.MchID {
		t.Fatalf("body appid/mchid wrong: %v", got)
	}
	if got["out_trade_no"] != "RC123" {
		t.Fatalf("out_trade_no = %v", got["out_trade_no"])
	}
	payer, _ := got["payer"].(map[string]any)
	if payer["openid"] != "o5QV72GoXk4C8bgqA015VSdcQAu0" {
		t.Fatalf("payer.openid = %v", payer["openid"])
	}
	amount, _ := got["amount"].(map[string]any)
	if amount["total"] != float64(2000) {
		t.Fatalf("amount.total = %v", amount["total"])
	}

	// Bridge parameter set and signature contract.
	if params.Package != "prepay_id=wx_prepay_123" {
		t.Fatalf("package = %q", params.Package)
	}
	if params.AppID != "wx_official_account" || params.TimeStamp != "1700000000" ||
		params.SignType != "RSA" || len(params.NonceStr) != 32 {
		t.Fatalf("params = %+v", params)
	}
	sig, err := base64.StdEncoding.DecodeString(params.PaySign)
	if err != nil {
		t.Fatalf("paySign not base64: %v", err)
	}
	message := params.AppID + "\n" + params.TimeStamp + "\n" + params.NonceStr + "\n" + params.Package + "\n"
	digest := sha256.Sum256([]byte(message))
	if err := rsa.VerifyPKCS1v15(&m.PrivateKey.PublicKey, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("paySign does not verify: %v", err)
	}
}

// TestJSAPIPayRequiresOpenID guards the hardest-to-debug input mistake.
func TestJSAPIPayRequiresOpenID(t *testing.T) {
	m := testMerchant(t)
	cl := &Client{Merchant: m, BaseURL: "http://127.0.0.1:1"}
	if _, err := cl.JSAPIPay(context.Background(), JSAPIPayRequest{
		AppID: "wx_app", OutTradeNo: "RC1", AmountCents: 100,
	}); err == nil {
		t.Fatal("expected error when payer openid is empty")
	}
}

// TestQueryOrderPath checks the active-query fallback builds the documented URL.
func TestQueryOrderPath(t *testing.T) {
	m := testMerchant(t)
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		_, _ = io.WriteString(w, `{"out_trade_no":"RC123","trade_state":"SUCCESS","amount":{"total":2000}}`)
	}))
	defer srv.Close()

	cl := &Client{Merchant: m, BaseURL: srv.URL, HTTP: srv.Client()}
	got, err := cl.QueryOrder(context.Background(), "RC123")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(gotPath, "/v3/pay/transactions/out-trade-no/RC123") {
		t.Fatalf("path = %q", gotPath)
	}
	if gotQuery != "mchid="+m.MchID {
		t.Fatalf("query = %q", gotQuery)
	}
	if got.TradeState != "SUCCESS" || got.Amount.Total != 2000 {
		t.Fatalf("parsed = %+v", got)
	}
}
