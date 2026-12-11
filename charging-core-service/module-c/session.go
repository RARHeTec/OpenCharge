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

// WeChatUser is the identity resolved from an OAuth code. OpenID is the
// per-app id; UnionID (when the app is bound to an WeChat Open Platform
// account) is stable across apps of the same developer. Profile fields are
// filled by sns/userinfo under scope=snsapi_userinfo, and left empty under
// snsapi_base.
type WeChatUser struct {
	OpenID   string `json:"openid"`
	UnionID  string `json:"unionId,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Avatar   string `json:"avatar,omitempty"`
}

// WeChatProvider exchanges an OAuth code for a WeChat identity.
type WeChatProvider interface {
	CodeToUser(ctx context.Context, code string) (WeChatUser, error)
}

// DevWeChatProvider is deterministic for local联调: code "alice" maps to
// openid "openid-dev-alice". It never talks to WeChat.
type DevWeChatProvider struct{}

func (DevWeChatProvider) CodeToUser(_ context.Context, code string) (WeChatUser, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return WeChatUser{}, errors.New("customer: missing wechat code")
	}
	return WeChatUser{
		OpenID:   "openid-dev-" + code,
		UnionID:  "",
		Nickname: "演示用户-" + code,
		Avatar:   "",
	}, nil
}

// CodeToOpenID keeps the old call site/test compiling; it returns just the id.
func (p DevWeChatProvider) CodeToOpenID(ctx context.Context, code string) (string, error) {
	u, err := p.CodeToUser(ctx, code)
	return u.OpenID, err
}

// HTTPWeChatProvider calls the WeChat sns/oauth2 endpoints. Configure appid
// and secret at composition time; leave it unset to stay in dev mode.
type HTTPWeChatProvider struct {
	AppID   string
	Secret  string
	Client  *http.Client
	BaseURL string // defaults to https://api.weixin.qq.com; overridable in tests
}

func (p HTTPWeChatProvider) baseURL() string {
	if p.BaseURL != "" {
		return strings.TrimRight(p.BaseURL, "/")
	}
	return "https://api.weixin.qq.com"
}

// oauthToken is the response of sns/oauth2/access_token.
type oauthToken struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	OpenID       string `json:"openid"`
	Scope        string `json:"scope"`
	UnionID      string `json:"unionid"`
	ErrCode      int    `json:"errcode"`
	ErrMessage   string `json:"errmsg"`
}

// userInfo is the response of sns/userinfo (scope=snsapi_userinfo).
type userInfo struct {
	OpenID     string   `json:"openid"`
	Nickname   string   `json:"nickname"`
	Sex        int      `json:"sex"`
	Province   string   `json:"province"`
	City       string   `json:"city"`
	Country    string   `json:"country"`
	HeadImg    string   `json:"headimgurl"`
	Privilege  []string `json:"privilege"`
	UnionID    string   `json:"unionid"`
	ErrCode    int      `json:"errcode"`
	ErrMessage string   `json:"errmsg"`
}

func (p HTTPWeChatProvider) httpClient() *http.Client {
	if p.Client != nil {
		return p.Client
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (p HTTPWeChatProvider) getJSON(ctx context.Context, rawURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := p.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("customer: wechat response: %w", err)
	}
	return nil
}

func (p HTTPWeChatProvider) CodeToUser(ctx context.Context, code string) (WeChatUser, error) {
	if p.AppID == "" || p.Secret == "" {
		return WeChatUser{}, errors.New("customer: wechat appid/secret not configured")
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return WeChatUser{}, errors.New("customer: missing wechat code")
	}
	// Step 1: code -> access_token + openid.
	q := url.Values{}
	q.Set("appid", p.AppID)
	q.Set("secret", p.Secret)
	q.Set("code", code)
	q.Set("grant_type", "authorization_code")
	var tok oauthToken
	if err := p.getJSON(ctx, p.baseURL()+"/sns/oauth2/access_token?"+q.Encode(), &tok); err != nil {
		return WeChatUser{}, err
	}
	if tok.ErrCode != 0 || tok.OpenID == "" {
		return WeChatUser{}, fmt.Errorf("customer: wechat oauth failed: %s (errcode %d)", tok.ErrMessage, tok.ErrCode)
	}
	u := WeChatUser{OpenID: tok.OpenID, UnionID: tok.UnionID}

	// Step 2: snsapi_userinfo only — fetch profile when scope allows it.
	// Failures here are non-fatal: the identity is still usable for charging.
	if strings.Contains(tok.Scope, "userinfo") && tok.AccessToken != "" {
		uq := url.Values{}
		uq.Set("access_token", tok.AccessToken)
		uq.Set("openid", tok.OpenID)
		uq.Set("lang", "zh_CN")
		var info userInfo
		if err := p.getJSON(ctx, p.baseURL()+"/sns/userinfo?"+uq.Encode(), &info); err == nil && info.ErrCode == 0 {
			u.Nickname = info.Nickname
			u.Avatar = info.HeadImg
			if info.UnionID != "" {
				u.UnionID = info.UnionID
			}
		}
	}
	return u, nil
}

// CodeToOpenID keeps the legacy call site/test compiling.
func (p HTTPWeChatProvider) CodeToOpenID(ctx context.Context, code string) (string, error) {
	u, err := p.CodeToUser(ctx, code)
	return u.OpenID, err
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
