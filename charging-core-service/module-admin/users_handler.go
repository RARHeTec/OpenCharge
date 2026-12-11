package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// User is the admin console's view of a C-end customer. It is a neutral type
// on purpose: module-admin never imports module-c, the same one-way dependency
// used for the refund port.
type User struct {
	ID               string    `json:"id"` // openid, the id every order/payment carries
	TenantID         string    `json:"tenantId"`
	OpenID           string    `json:"openId"`
	CardNo           string    `json:"cardNo"`
	Nickname         string    `json:"nickname"`
	Avatar           string    `json:"avatar"`
	Status           string    `json:"status"` // enabled | disabled
	StatusReason     string    `json:"statusReason"`
	Remark           string    `json:"remark"`
	CardStartEnabled bool      `json:"cardStartEnabled"`
	BalanceCents     int64     `json:"balanceCents"` // wallet principal, cents
	CreatedAt        time.Time `json:"createdAt"`
	UpdatedAt        time.Time `json:"updatedAt"`
	UpdatedBy        string    `json:"updatedBy"`
}

// UserQuery narrows the list. Zero values mean "any status, no keyword".
type UserQuery struct {
	Keyword string
	Status  string
	Limit   int
	Offset  int
}

// UserPatch is a partial update. Nil fields are left untouched, so editing a
// remark can never flip the account state by accident.
type UserPatch struct {
	Nickname         *string `json:"nickname"`
	Remark           *string `json:"remark"`
	Status           *string `json:"status"`
	StatusReason     *string `json:"statusReason"`
	CardStartEnabled *bool   `json:"cardStartEnabled"`
	Operator         string  `json:"operator"`
}

// UserStore is the customer persistence surface the admin API needs.
type UserStore interface {
	ListUsers(ctx context.Context, tenantID string, q UserQuery) ([]User, error)
	GetUser(ctx context.Context, tenantID, userID string) (User, bool, error)
	UpdateUser(ctx context.Context, tenantID, userID string, p UserPatch) (User, bool, error)
}

// WithUsers wires customer account management into the admin API.
func (a *API) WithUsers(s UserStore) *API {
	a.users = s
	return a
}

func (a *API) RegisterUserRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/admin/users", a.handleUsers)
	mux.HandleFunc("/api/admin/users/", a.handleUserDetail)
}

func (a *API) handleUsers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	tenantID, ok := a.authorize(w, r)
	if !ok {
		return
	}
	if a.users == nil {
		// No customer store in this deployment: an empty page beats a 500.
		writeJSON(w, http.StatusOK, map[string]any{"data": []User{}})
		return
	}
	q := r.URL.Query()
	rows, err := a.users.ListUsers(r.Context(), tenantID, UserQuery{
		Keyword: strings.TrimSpace(q.Get("keyword")),
		Status:  strings.TrimSpace(q.Get("status")),
		Limit:   atoiDefault(q.Get("limit"), 200),
		Offset:  atoiDefault(q.Get("offset"), 0),
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}

// handleUserDetail serves GET (one profile) and PATCH (partial update) on
// /api/admin/users/{openid}.
func (a *API) handleUserDetail(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := a.authorize(w, r)
	if !ok {
		return
	}
	userID := strings.TrimPrefix(r.URL.Path, "/api/admin/users/")
	if userID == "" || strings.Contains(userID, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "user id required"})
		return
	}
	if a.users == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "customer store not configured"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		u, found, err := a.users.GetUser(r.Context(), tenantID, userID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
			return
		}
		writeJSON(w, http.StatusOK, u)
	case http.MethodPatch, http.MethodPost:
		var patch UserPatch
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&patch); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		if msg := validateUserPatch(&patch); msg != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
			return
		}
		u, found, err := a.users.UpdateUser(r.Context(), tenantID, userID, patch)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
			return
		}
		writeJSON(w, http.StatusOK, u)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// validateUserPatch enforces the operator-facing rules: a known status, an
// operator name on every write, and bounded free text.
func validateUserPatch(p *UserPatch) string {
	if p.Status != nil {
		switch *p.Status {
		case "enabled", "disabled":
		default:
			return "status must be enabled or disabled"
		}
	}
	if strings.TrimSpace(p.Operator) == "" {
		return "operator required"
	}
	p.Operator = strings.TrimSpace(p.Operator)
	for _, f := range []struct {
		name  string
		value *string
		max   int
	}{
		{"nickname", p.Nickname, 32},
		{"remark", p.Remark, 200},
		{"statusReason", p.StatusReason, 200},
	} {
		if f.value == nil {
			continue
		}
		trimmed := strings.TrimSpace(*f.value)
		if utf8.RuneCountInString(trimmed) > f.max {
			return f.name + " is too long"
		}
		*f.value = trimmed
	}
	return ""
}

func atoiDefault(s string, def int) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return def
		}
		n = n*10 + int(s[i]-'0')
		if n > 100000 {
			return def
		}
	}
	return n
}
