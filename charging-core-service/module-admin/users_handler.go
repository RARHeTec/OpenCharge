package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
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

// UserRecharge is an operator-initiated top-up. The amount travels as a Yuan
// string and is parsed exactly once, on the server: the browser never does
// money arithmetic.
type UserRecharge struct {
	AmountYuan string `json:"amount"`
	Reason     string `json:"reason"`
	Operator   string `json:"operator"`
	// RequestID makes a retried submit harmless: the wallet credits once per
	// request id, so a double click cannot add the money twice.
	RequestID string `json:"requestId"`
}

// RechargeResult reports what the top-up changed, so the console can show the
// new balance without a second round-trip.
type RechargeResult struct {
	User         User   `json:"user"`
	RechargeID   string `json:"rechargeId"`
	AmountCents  int64  `json:"amountCents"`
	BalanceCents int64  `json:"balanceCents"`
	Channel      string `json:"channel"`
}

// UserStore is the customer persistence surface the admin API needs.
type UserStore interface {
	ListUsers(ctx context.Context, tenantID string, q UserQuery) ([]User, error)
	GetUser(ctx context.Context, tenantID, userID string) (User, bool, error)
	UpdateUser(ctx context.Context, tenantID, userID string, p UserPatch) (User, bool, error)
	// RechargeUser credits the customer wallet. The store owns the money path:
	// the handler only validates input.
	RechargeUser(ctx context.Context, tenantID, userID string, r UserRecharge) (RechargeResult, error)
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

// handleUserDetail serves GET (one profile), PATCH (partial update) and the
// nested POST /recharge on /api/admin/users/{openid}.
func (a *API) handleUserDetail(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := a.authorize(w, r)
	if !ok {
		return
	}
	userID := strings.TrimPrefix(r.URL.Path, "/api/admin/users/")
	// A top-up is a sub-resource of the user, not a second id segment: strip
	// the suffix before the "/" guard below so the route stays unambiguous.
	if strings.HasSuffix(userID, "/recharge") {
		a.handleUserRecharge(w, r, tenantID, strings.TrimSuffix(userID, "/recharge"))
		return
	}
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

// Recharge bounds, in cents. A manual top-up is a correction tool, not a
// payment channel: the ceiling keeps a fat-fingered extra zero from moving
// five figures into a stranger's wallet.
const (
	rechargeMinCents int64 = 1       // ¥0.01
	rechargeMaxCents int64 = 1000000 // ¥10,000.00
)

// Errors the customer adapter reports back through the neutral port. They live
// here so module-c can return them without module-admin importing module-c.
var (
	ErrUserNotFound       = errors.New("user not found")
	ErrRechargeNotAllowed = errors.New("invalid recharge amount")
)

// handleUserRecharge credits a customer wallet by hand (POST only).
func (a *API) handleUserRecharge(w http.ResponseWriter, r *http.Request, tenantID, userID string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if userID == "" || strings.Contains(userID, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "user id required"})
		return
	}
	if a.users == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "customer store not configured"})
		return
	}
	var req UserRecharge
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if msg := validateRecharge(&req); msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	res, err := a.users.RechargeUser(r.Context(), tenantID, userID, req)
	switch {
	case errors.Is(err, ErrUserNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
	case errors.Is(err, ErrRechargeNotAllowed):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid amount"})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

// validateRecharge enforces the operator-facing rules before any money moves:
// a parsable exact-cent amount inside the bounds, an operator name and a
// reason that will still make sense to an auditor next quarter.
func validateRecharge(r *UserRecharge) string {
	r.Operator = strings.TrimSpace(r.Operator)
	r.Reason = strings.TrimSpace(r.Reason)
	r.AmountYuan = strings.TrimSpace(r.AmountYuan)
	r.RequestID = strings.TrimSpace(r.RequestID)
	if r.Operator == "" {
		return "operator required"
	}
	if r.Reason == "" {
		return "reason required"
	}
	if utf8.RuneCountInString(r.Reason) > 200 {
		return "reason is too long"
	}
	if len(r.RequestID) > 64 {
		return "requestId is too long"
	}
	amount, err := money.ParseYuan(r.AmountYuan)
	if err != nil {
		return "invalid amount"
	}
	cents := amount.ToCents()
	// The wallet keeps 4 decimals but a top-up is a cash amount: accepting
	// 12.3456 would silently round when the balance is displayed in Yuan.
	if money.FromCents(cents) != amount {
		return "amount must be an exact cent value"
	}
	if cents < rechargeMinCents || cents > rechargeMaxCents {
		return "amount must be between 0.01 and 10000.00"
	}
	return ""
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
