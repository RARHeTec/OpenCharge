package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/trace"
)

// The withdrawal review surface. Like the user and refund ports, module-admin
// keeps neutral types and the adapter lives on the customer side
// (customer.AdminWithdrawStore), because module-c already depends on this
// package. The rules themselves — what may be withdrawn, when review is needed,
// how the state machine advances — stay in exactly one place: module-c.

// WithdrawView is one request as the operator sees it. Money crosses the port
// as yuan strings already formatted by the domain, so the console never does
// float arithmetic.
type WithdrawView struct {
	ID             string
	OpenID         string
	CardNo         string
	Nickname       string
	UserStatus     string
	AmountYuan     string
	FeeYuan        string
	NetAmountYuan  string
	Status         string
	StatusText     string
	Reason         string
	ReviewOperator string
	ReviewNote     string
	CreatedAt      time.Time
	ReviewedAt     *time.Time
	FinishedAt     *time.Time
}

// WithdrawQuoteView explains the wallet behind an order.
type WithdrawQuoteView struct {
	PrincipalYuan  string
	BonusYuan      string
	OnHoldYuan     string
	FrozenYuan     string
	RefundableYuan string
	AvailableYuan  string
	RefundCapped   bool
}

// WithdrawTopUpView is one refundable WeChat top-up (cents, never yuan floats).
type WithdrawTopUpView struct {
	PaymentID       string
	OutTradeNo      string
	AmountCents     int64
	RefundedCents   int64
	RefundableCents int64
	PaidAt          time.Time
}

// WithdrawPolicy is the tenant-level policy in operator terms.
type WithdrawPolicy struct {
	Enabled              bool
	ReviewEnabled        bool
	AutoApproveBelowYuan string
	DailyLimitYuan       string
	DailyMaxCount        int
	MinYuan              string
	FeePermille          int
}

// WithdrawQuery narrows the review list.
type WithdrawQuery struct {
	Status  string
	Keyword string
	OpenID  string
	Limit   int
	Offset  int
}

// WithdrawStore is the withdrawal surface module-admin needs. Implemented by
// customer.AdminWithdrawStore.
type WithdrawStore interface {
	ListWithdraws(ctx context.Context, tenantID string, q WithdrawQuery) ([]WithdrawView, error)
	GetWithdraw(ctx context.Context, tenantID, id string) (WithdrawView, bool, error)
	ApproveWithdraw(ctx context.Context, tenantID, id, operator, note string) (WithdrawView, error)
	RejectWithdraw(ctx context.Context, tenantID, id, operator, note string) (WithdrawView, error)
	WithdrawQuote(ctx context.Context, tenantID, openID string) (WithdrawQuoteView, error)
	WithdrawTopUps(ctx context.Context, tenantID, openID string) ([]WithdrawTopUpView, error)
	WithdrawPolicy(ctx context.Context, tenantID string) (WithdrawPolicy, error)
	// SaveWithdrawPolicy accepts a partial policy: nil fields stay unchanged.
	SaveWithdrawPolicy(ctx context.Context, tenantID string, p WithdrawPolicyPatch) (WithdrawPolicy, error)
}

// WithdrawPolicyPatch carries only the fields the operator actually edited, so a
// single switch flip cannot rewrite the rest of the policy.
type WithdrawPolicyPatch struct {
	Enabled              *bool
	ReviewEnabled        *bool
	AutoApproveBelowYuan *string
	DailyLimitYuan       *string
	DailyMaxCount        *int
	MinYuan              *string
	FeePermille          *int
}

// WithdrawError carries the HTTP status the adapter decided on, keeping the
// domain → status mapping next to the domain errors.
type WithdrawError struct {
	Status  int
	Message string
}

func (e *WithdrawError) Error() string { return e.Message }

// WithWithdraws attaches the withdrawal review adapter.
func (a *API) WithWithdraws(s WithdrawStore) *API {
	a.withdraws = s
	return a
}

func (a *API) RegisterWithdrawRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/admin/withdraws", a.handleWithdraws)
	mux.HandleFunc("/api/admin/withdraws/", a.handleWithdrawAction)
	mux.HandleFunc("/api/admin/settings/withdraw", a.handleWithdrawSettings)
}

// handleWithdraws lists requests for review. Without `status` it returns every
// state so the operator sees the whole pipeline.
func (a *API) handleWithdraws(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	tenantID, ok := a.authorize(w, r)
	if !ok {
		return
	}
	if a.withdraws == nil {
		writeJSON(w, http.StatusOK, map[string]any{"data": []any{}})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	rows, err := a.withdraws.ListWithdraws(r.Context(), tenantID, WithdrawQuery{
		Status:  strings.TrimSpace(r.URL.Query().Get("status")),
		Keyword: strings.TrimSpace(r.URL.Query().Get("keyword")),
		OpenID:  strings.TrimSpace(r.URL.Query().Get("openId")),
		Limit:   limit, Offset: offset,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, v := range rows {
		out = append(out, withdrawViewJSON(v))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out,
		"traceId": trace.FromContext(r.Context())})
}

// handleWithdrawAction serves /api/admin/withdraws/{id}[/approve|/reject].
func (a *API) handleWithdrawAction(w http.ResponseWriter, r *http.Request) {
	if a.withdraws == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "withdraw not configured"})
		return
	}
	tenantID, ok := a.authorize(w, r)
	if !ok {
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/admin/withdraws/"), "/")
	if rest == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "withdraw id required"})
		return
	}
	switch {
	case strings.HasSuffix(rest, "/approve"):
		a.decideWithdraw(w, r, tenantID, strings.TrimSuffix(rest, "/approve"), true)
	case strings.HasSuffix(rest, "/reject"):
		a.decideWithdraw(w, r, tenantID, strings.TrimSuffix(rest, "/reject"), false)
	default:
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		v, found, err := a.withdraws.GetWithdraw(r.Context(), tenantID, rest)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "withdraw not found"})
			return
		}
		detail := map[string]any{"order": withdrawViewJSON(v)}
		if q, err := a.withdraws.WithdrawQuote(r.Context(), tenantID, v.OpenID); err == nil {
			detail["quote"] = map[string]any{
				"principalYuan": q.PrincipalYuan, "bonusYuan": q.BonusYuan,
				"onHoldYuan": q.OnHoldYuan, "frozenYuan": q.FrozenYuan,
				"refundableYuan": q.RefundableYuan, "availableYuan": q.AvailableYuan,
				"refundCapped": q.RefundCapped,
			}
		}
		if tops, err := a.withdraws.WithdrawTopUps(r.Context(), tenantID, v.OpenID); err == nil {
			list := make([]map[string]any, 0, len(tops))
			for _, t := range tops {
				list = append(list, map[string]any{
					"paymentId": t.PaymentID, "outTradeNo": t.OutTradeNo,
					"amountCents": t.AmountCents, "refundedCents": t.RefundedCents,
					"refundableCents": t.RefundableCents,
					"paidAt":          t.PaidAt.Format(time.RFC3339),
				})
			}
			detail["topUps"] = list
		}
		writeJSON(w, http.StatusOK, detail)
	}
}

// decideWithdraw approves or rejects one request. Both are CAS transitions, so
// a double click can never pay twice.
func (a *API) decideWithdraw(w http.ResponseWriter, r *http.Request, tenantID, id string, approve bool) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		Operator string `json:"operator"`
		Note     string `json:"note"`
		TenantID string `json:"tenantId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.TenantID != "" && req.TenantID != tenantID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant mismatch"})
		return
	}
	operator := strings.TrimSpace(req.Operator)
	if operator == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "operator required"})
		return
	}
	var (
		v   WithdrawView
		err error
	)
	if approve {
		v, err = a.withdraws.ApproveWithdraw(r.Context(), tenantID, id, operator, req.Note)
	} else {
		v, err = a.withdraws.RejectWithdraw(r.Context(), tenantID, id, operator, req.Note)
	}
	if err != nil {
		writeWithdrawPortError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "order": withdrawViewJSON(v),
		"statusText": v.StatusText})
}

// handleWithdrawSettings reads and writes the tenant policy.
func (a *API) handleWithdrawSettings(w http.ResponseWriter, r *http.Request) {
	if a.withdraws == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "withdraw not configured"})
		return
	}
	tenantID, ok := a.authorize(w, r)
	if !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		p, err := a.withdraws.WithdrawPolicy(r.Context(), tenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": withdrawPolicyJSON(p)})
	case http.MethodPut, http.MethodPost:
		var req struct {
			Enabled              *bool   `json:"enabled"`
			ReviewEnabled        *bool   `json:"reviewEnabled"`
			AutoApproveBelowYuan *string `json:"autoApproveBelowYuan"`
			DailyLimitYuan       *string `json:"dailyLimitYuan"`
			DailyMaxCount        *int    `json:"dailyMaxCount"`
			MinYuan              *string `json:"minYuan"`
			FeePermille          *int    `json:"feePermille"`
			TenantID             string  `json:"tenantId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		if req.TenantID != "" && req.TenantID != tenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant mismatch"})
			return
		}
		p, err := a.withdraws.SaveWithdrawPolicy(r.Context(), tenantID, WithdrawPolicyPatch{
			Enabled: req.Enabled, ReviewEnabled: req.ReviewEnabled,
			AutoApproveBelowYuan: req.AutoApproveBelowYuan,
			DailyLimitYuan:       req.DailyLimitYuan,
			DailyMaxCount:        req.DailyMaxCount, MinYuan: req.MinYuan,
			FeePermille: req.FeePermille,
		})
		if err != nil {
			writeWithdrawPortError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": withdrawPolicyJSON(p)})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func writeWithdrawPortError(w http.ResponseWriter, err error) {
	if we, ok := err.(*WithdrawError); ok {
		writeJSON(w, we.Status, map[string]string{"error": we.Message})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
}

func withdrawViewJSON(v WithdrawView) map[string]any {
	out := map[string]any{
		"id": v.ID, "openId": v.OpenID, "cardNo": v.CardNo, "nickname": v.Nickname,
		"userStatus": v.UserStatus,
		"amountYuan": v.AmountYuan, "feeYuan": v.FeeYuan, "netAmountYuan": v.NetAmountYuan,
		"status": v.Status, "statusText": v.StatusText,
		"reason": v.Reason, "reviewOperator": v.ReviewOperator, "reviewNote": v.ReviewNote,
		"createdAt": v.CreatedAt.Format(time.RFC3339),
	}
	if v.ReviewedAt != nil {
		out["reviewedAt"] = v.ReviewedAt.Format(time.RFC3339)
	}
	if v.FinishedAt != nil {
		out["finishedAt"] = v.FinishedAt.Format(time.RFC3339)
	}
	return out
}

func withdrawPolicyJSON(p WithdrawPolicy) map[string]any {
	return map[string]any{
		"enabled": p.Enabled, "reviewEnabled": p.ReviewEnabled,
		"autoApproveBelowYuan": p.AutoApproveBelowYuan,
		"dailyLimitYuan":       p.DailyLimitYuan,
		"dailyMaxCount":        p.DailyMaxCount,
		"minYuan":              p.MinYuan,
		"feePermille":          p.FeePermille,
	}
}
