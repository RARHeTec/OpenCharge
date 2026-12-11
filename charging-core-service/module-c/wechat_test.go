package customer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RARHeTec/OpenCharge/charging-common/lock"
	"github.com/RARHeTec/OpenCharge/charging-common/state"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// profileProvider is a fixed WeChat identity with a profile, for auth tests.
type profileProvider struct{ nickname string }

func (p profileProvider) CodeToUser(_ context.Context, _ string) (WeChatUser, error) {
	return WeChatUser{OpenID: "openid-profile", UnionID: "union-1",
		Nickname: p.nickname, Avatar: "https://img/a.png"}, nil
}

// TestAuthPersistsAndRefreshesProfile verifies that authorization stores the
// WeChat profile and refreshes it on a later login (nickname change).
func TestAuthPersistsAndRefreshesProfile(t *testing.T) {
	store := NewMemoryStore()
	states := state.NewMemoryStore()
	wallets := storage.NewMemoryWalletStore()
	registry := storage.NewMemoryRegistryStore()
	starter := &fakeStarter{}
	api := NewAPI(store, states, registry, wallets, starter, lock.NewMemoryLocker(),
		profileProvider{nickname: "旧昵称"}, Config{Secret: "s"})
	mux := http.NewServeMux()
	api.Register(mux)
	do := func(body string) map[string]any {
		req := httptest.NewRequest(http.MethodPost, "/api/c/auth/wechat", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("auth status %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	out := do(`{"code":"c","tenantId":"T1"}`)
	if out["nickname"] != "旧昵称" || out["avatar"] != "https://img/a.png" {
		t.Fatalf("auth response missing profile: %v", out)
	}
	c, ok, _ := store.FindByOpenID(context.Background(), "T1", "openid-profile")
	if !ok || c.Nickname != "旧昵称" || c.UnionID != "union-1" {
		t.Fatalf("profile not persisted: %+v", c)
	}

	// Re-auth with a refreshed provider/nickname; same card, updated profile.
	api2 := NewAPI(store, states, registry, wallets, starter, lock.NewMemoryLocker(),
		profileProvider{nickname: "新昵称"}, Config{Secret: "s"})
	mux2 := http.NewServeMux()
	api2.Register(mux2)
	req := httptest.NewRequest(http.MethodPost, "/api/c/auth/wechat", strings.NewReader(`{"code":"c","tenantId":"T1"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux2.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("re-auth status %d: %s", rec.Code, rec.Body.String())
	}
	c2, _, _ := store.FindByOpenID(context.Background(), "T1", "openid-profile")
	if c2.Nickname != "新昵称" || c2.CardNo != c.CardNo {
		t.Fatalf("profile not refreshed or card changed: %+v", c2)
	}
}

// TestHTTPWeChatProvider_Userinfo verifies code -> access_token + openid, then
// sns/userinfo -> nickname/avatar/unionid (scope=snsapi_userinfo path).
func TestHTTPWeChatProvider_Userinfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/sns/oauth2/access_token":
			if r.URL.Query().Get("code") != "the-code" {
				t.Errorf("unexpected code: %q", r.URL.Query().Get("code"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "AT", "openid": "openid-abc", "scope": "snsapi_userinfo",
				"unionid": "union-xyz",
			})
		case "/sns/userinfo":
			if r.URL.Query().Get("access_token") != "AT" {
				t.Errorf("unexpected access_token")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"openid": "openid-abc", "nickname": "张三", "headimgurl": "https://img/avatar.png",
				"unionid": "union-xyz",
			})
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	p := HTTPWeChatProvider{AppID: "wx-test", Secret: "secret", BaseURL: srv.URL}
	u, err := p.CodeToUser(context.Background(), "the-code")
	if err != nil {
		t.Fatalf("CodeToUser: %v", err)
	}
	if u.OpenID != "openid-abc" || u.UnionID != "union-xyz" {
		t.Fatalf("identity mismatch: %+v", u)
	}
	if u.Nickname != "张三" || u.Avatar != "https://img/avatar.png" {
		t.Fatalf("profile mismatch: %+v", u)
	}
}

// TestHTTPWeChatProvider_BaseScopeNoUserinfo: snsapi_base has no userinfo
// access; identity must still resolve and profile stays empty.
func TestHTTPWeChatProvider_BaseScopeNoUserinfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/sns/oauth2/access_token" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "AT", "openid": "openid-base", "scope": "snsapi_base",
			})
			return
		}
		t.Errorf("userinfo must not be called for snsapi_base, got %s", r.URL.Path)
	}))
	defer srv.Close()

	p := HTTPWeChatProvider{AppID: "wx-test", Secret: "secret", BaseURL: srv.URL}
	u, err := p.CodeToUser(context.Background(), "code")
	if err != nil {
		t.Fatalf("CodeToUser: %v", err)
	}
	if u.OpenID != "openid-base" || u.Nickname != "" {
		t.Fatalf("unexpected result: %+v", u)
	}
}

// TestHTTPWeChatProvider_OAuthError verifies error propagation.
func TestHTTPWeChatProvider_OAuthError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 40029, "errmsg": "invalid code"})
	}))
	defer srv.Close()

	p := HTTPWeChatProvider{AppID: "wx-test", Secret: "secret", BaseURL: srv.URL}
	if _, err := p.CodeToUser(context.Background(), "bad"); err == nil {
		t.Fatal("expected error on invalid code")
	}
}

// TestDevWeChatProvider_Profile keeps dev mode returning a usable profile.
func TestDevWeChatProvider_Profile(t *testing.T) {
	u, err := DevWeChatProvider{}.CodeToUser(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if u.OpenID != "openid-dev-alice" || u.Nickname == "" {
		t.Fatalf("unexpected: %+v", u)
	}
}

// TestAuthProvisionsWalletAndAuditsCardAssignment covers the two side effects of
// a first authorization: an empty wallet exists afterwards, and exactly one
// customer.created + one wallet.created audit row carry the card number.
// A second authorization must not duplicate them.
func TestAuthProvisionsWalletAndAuditsCardAssignment(t *testing.T) {
	store := NewMemoryStore()
	states := state.NewMemoryStore()
	wallets := storage.NewMemoryWalletStore()
	registry := storage.NewMemoryRegistryStore()
	api := NewAPI(store, states, registry, wallets, &fakeStarter{},
		lock.NewMemoryLocker(), profileProvider{nickname: "新人"}, Config{Secret: "s"})
	mux := http.NewServeMux()
	api.Register(mux)

	auth := func() {
		req := httptest.NewRequest(http.MethodPost, "/api/c/auth/wechat",
			strings.NewReader(`{"code":"c","tenantId":"T1"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", "203.0.113.9, 10.0.0.1")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("auth status %d: %s", rec.Code, rec.Body.String())
		}
	}

	auth()
	w, ok, err := wallets.Get(context.Background(), "openid-profile", "T1")
	if err != nil || !ok {
		t.Fatalf("wallet not provisioned: ok=%v err=%v", ok, err)
	}
	if !w.Principal.IsZero() || !w.Bonus.IsZero() {
		t.Fatalf("new wallet must start empty, got %+v", w)
	}

	events := store.Events()
	if len(events) != 2 {
		t.Fatalf("want 2 audit rows, got %d: %+v", len(events), events)
	}
	var created, walletEvent *CustomerEvent
	for i := range events {
		switch events[i].Action {
		case EventCustomerCreated:
			created = &events[i]
		case EventWalletCreated:
			walletEvent = &events[i]
		}
	}
	if created == nil || walletEvent == nil {
		t.Fatalf("missing audit rows: %+v", events)
	}
	if created.CardNo == "" || created.OpenID != "openid-profile" ||
		created.Actor != ActorWeChatOAuth || created.IP != "203.0.113.9" ||
		created.CreatedAt.IsZero() {
		t.Fatalf("customer.created row incomplete: %+v", *created)
	}
	if created.CardNo != "OCT1000000000001" {
		t.Fatalf("unexpected card number: %s", created.CardNo)
	}

	// Second login: same identity, no duplicate audit rows.
	auth()
	if got := len(store.Events()); got != 2 {
		t.Fatalf("re-auth must not add audit rows, got %d", got)
	}
}
