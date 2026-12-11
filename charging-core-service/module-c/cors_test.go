package customer

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// preflight fires the browser's OPTIONS probe the way a cross-origin H5 page
// does: no session, but a real route path.
func preflight(t *testing.T, f *fixture, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodOptions, path, nil)
	req.Header.Set("Origin", "http://127.0.0.1:5176")
	req.Header.Set("Access-Control-Request-Method", http.MethodGet)
	req.Header.Set("Access-Control-Request-Headers", "authorization")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec
}

// Every real C-end route must answer OPTIONS itself. Relying on the /api/c/
// catch-all left them all replying 405, which the browser reports as a failed
// fetch before the authenticated request is even sent.
func TestPreflightOnEveryRoute(t *testing.T) {
	f := newFixture(t)
	paths := []string{
		"/api/c/oauth/config",
		"/api/c/auth/wechat",
		"/api/c/connector",
		"/api/c/device",
		"/api/c/user/settings",
		"/api/c/recharge",
		"/api/c/recharge/status",
		"/api/c/recharge/notify",
		"/api/c/charge/start",
		"/api/c/not-such-route",
	}
	for _, p := range paths {
		rec := preflight(t, f, p)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("OPTIONS %s = %d, want 204", p, rec.Code)
		}
		h := rec.Header()
		if h.Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("OPTIONS %s missing allow-origin: %v", p, h)
		}
		if h.Get("Access-Control-Allow-Headers") == "" ||
			h.Get("Access-Control-Allow-Methods") == "" ||
			h.Get("Access-Control-Max-Age") == "" {
			t.Fatalf("OPTIONS %s incomplete CORS headers: %v", p, h)
		}
	}
}

// Normal responses share the same envelope, so a failure still carries the
// headers the browser needs to surface the status instead of a network error.
func TestCORSHeadersOnErrorResponse(t *testing.T) {
	f := newFixture(t)
	req := httptest.NewRequest(http.MethodGet, "/api/c/connector?deviceId=x", nil)
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no session = %d, want 401", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("error response missing CORS headers: %v", rec.Header())
	}
}
