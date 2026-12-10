package customer

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Session is carried in an HMAC-signed bearer token. Tenant is sealed into the
// token at authorization time so a customer cannot read another tenant's data
// by changing a query parameter.
type Session struct {
	OpenID    string `json:"o"`
	TenantID  string `json:"t"`
	CardNo    string `json:"c"`
	ExpiresAt int64  `json:"e"`
}

// WeChatProvider exchanges an OAuth code for an openid.
type WeChatProvider interface {
	CodeToOpenID(ctx context.Context, code string) (string, error)
}

// DevWeChatProvider is deterministic for local联调: code "alice" maps to
// openid "openid-dev-alice". It never talks to WeChat.
type DevWeChatProvider struct{}

func (DevWeChatProvider) CodeToOpenID(_ context.Context, code string) (string, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return "", errors.New("customer: missing wechat code")
	}
	return "openid-dev-" + code, nil
}

// HTTPWeChatProvider calls the WeChat sns/oauth2 endpoint. Configure appid and
// secret at composition time; leave it unset to stay in dev mode.
type HTTPWeChatProvider struct {
	AppID  string
	Secret string
	Client *http.Client
}

func (p HTTPWeChatProvider) CodeToOpenID(ctx context.Context, code string) (string, error) {
	if p.AppID == "" || p.Secret == "" {
		return "", errors.New("customer: wechat appid/secret not configured")
	}
	q := url.Values{}
	q.Set("appid", p.AppID)
	q.Set("secret", p.Secret)
	q.Set("code", code)
	q.Set("grant_type", "authorization_code")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://api.weixin.qq.com/sns/oauth2/access_token?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return "", err
	}
	var result struct {
		OpenID     string `json:"openid"`
		ErrCode    int    `json:"errcode"`
		ErrMessage string `json:"errmsg"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", fmt.Errorf("customer: wechat response: %w", err)
	}
	if result.ErrCode != 0 || result.OpenID == "" {
		return "", fmt.Errorf("customer: wechat oauth failed: %s", result.ErrMessage)
	}
	return result.OpenID, nil
}

func sign(secret, payload string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// IssueToken signs a session. Token format: base64url(json).base64url(hmac).
func IssueToken(secret string, s Session) string {
	raw, _ := json.Marshal(s)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + sign(secret, payload)
}

// ParseSession verifies the signature and expiry.
func ParseSession(secret, token string) (Session, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return Session{}, ErrUnauthorized
	}
	want := sign(secret, parts[0])
	if !hmac.Equal([]byte(want), []byte(parts[1])) {
		return Session{}, ErrUnauthorized
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Session{}, ErrUnauthorized
	}
	var s Session
	if err := json.Unmarshal(raw, &s); err != nil {
		return Session{}, ErrUnauthorized
	}
	if s.TenantID == "" || s.OpenID == "" || s.ExpiresAt <= time.Now().Unix() {
		return Session{}, ErrUnauthorized
	}
	return s, nil
}

// NewPayToken is returned by the recharge API so the simulated callback can
// prove it knows the server secret without ever exposing the secret itself.
func NewPayToken(secret, orderID string) string {
	return sign(secret, "pay:"+orderID)
}

func bearerToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return strings.TrimSpace(r.URL.Query().Get("token"))
}

// newTraceID gives each start attempt a unique lock token.
func newTraceID() string {
	b := make([]byte, 12)
	now := time.Now().UnixNano()
	for i := range b {
		b[i] = byte(now >> (uint(i) * 8))
	}
	return hex.EncodeToString(b)
}
