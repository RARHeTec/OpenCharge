package customer

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
)

// registerWithdrawRoutes mounts the customer-facing withdrawal surface. Every
// route is inside the C-end CORS envelope and verifies its own session.
func (a *API) registerWithdrawRoutes(mux *http.ServeMux) {
	mountC(mux, "/api/c/withdraw/config", a.handleWithdrawConfig)
	mountC(mux, "/api/c/withdraw", a.handleWithdrawRoot)
	// The record list needs its own pattern: ServeMux prefers the longest
	// match, so without this "/list" is swallowed by the {id} prefix route and
	// answered with "withdrawal not found".
	mountC(mux, "/api/c/withdraw/list", a.handleWithdrawRoot)
	mountC(mux, "/api/c/withdraw/", a.handleWithdrawItem)
}

// handleWithdrawConfig explains what can be withdrawn right now and why not
// more. The H5 page renders the numbers as-is: recomputing them in JavaScript
// would let a stale page ask for an amount the server never offered.
func (a *API) handleWithdrawConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	s, ok := a.requireSession(w, r)
	if !ok {
		return
	}
	q, err := a.withdraws.Quote(r.Context(), s.TenantID, s.OpenID)
	if err != nil {
		fail(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	holds := make([]map[string]any, 0, len(q.Holds))
	for _, h := range q.Holds {
		holds = append(holds, map[string]any{"deviceId": h.DeviceID, "gunNo": h.GunNo,
			"amount": h.Amount.String(), "amountYuan": h.Amount.FormatYuan()})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"principal": q.Principal.String(), "principalYuan": q.Principal.FormatYuan(),
		"bonus": q.Bonus.String(), "bonusYuan": q.Bonus.FormatYuan(),
		"onHold": q.OnHold.String(), "onHoldYuan": q.OnHold.FormatYuan(),
		"frozen": q.Frozen.String(), "frozenYuan": q.Frozen.FormatYuan(),
		"refundableYuan": q.Refundable.FormatYuan(), "refundCapped": q.RefundCapped,
		"available": q.Available.String(), "availableYuan": q.Available.FormatYuan(),
		"availableCents": q.Available.ToCents(),
		"minYuan":        q.Settings.MinAmount.FormatYuan(),
		"reviewEnabled":  q.Settings.ReviewEnabled,
		"autoApproveBelowYuan": q.Settings.AutoApproveBelow.FormatYuan(),
		"dailyLimitYuan":       q.Settings.DailyLimit.FormatYuan(),
		"dailyUsedYuan":        q.DailyUsed.FormatYuan(),
		"dailyCount":           q.DailyCount, "dailyMaxCount": q.Settings.DailyMaxCount,
		"feePermille": q.Settings.FeePermille,
		"canWithdraw": q.CanWithdraw(), "blockedReason": q.BlockedReason,
		"holds": holds,
	})
}

// handleWithdrawRoot is the create (POST) and my-records (GET) endpoint.
func (a *API) handleWithdrawRoot(w http.ResponseWriter, r *http.Request) {
	s, ok := a.requireSession(w, r)
	if !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		rows, err := a.withdraws.ListByUser(r.Context(), s.TenantID, s.OpenID, limit, offset)
		if err != nil {
			fail(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
		out := make([]map[string]any, 0, len(rows))
		for _, o := range rows {
			out = append(out, withdrawJSON(o))
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": out})
	case http.MethodPost:
		var req struct {
			Amount string `json:"amount"`
			Reason string `json:"reason"`
			All    bool   `json:"all"`
		}
		if err := decodeBody(r, &req); err != nil {
			fail(w, http.StatusBadRequest, "bad_json", "invalid json")
			return
		}
		c, found, err := a.store.FindByOpenID(r.Context(), s.TenantID, s.OpenID)
		if err != nil || !found {
			badRequest(w, ErrUnauthorized)
			return
		}
		if !c.Enabled() {
			badRequest(w, ErrUserDisabled)
			return
		}
		amount, perr := money.ParseYuan(req.Amount)
		if req.All {
			// "全部提现" is resolved server-side so the client cannot send a
			// stale maximum that exceeds what is available now.
			q, qerr := a.withdraws.Quote(r.Context(), s.TenantID, s.OpenID)
			if qerr != nil {
				fail(w, http.StatusInternalServerError, "store_error", qerr.Error())
				return
			}
			amount, perr = q.Available, nil
		}
		if perr != nil {
			badRequest(w, ErrInvalidAmount)
			return
		}
		order, err := a.withdraws.Create(r.Context(), CreateWithdrawRequest{
			TenantID: s.TenantID, OpenID: s.OpenID, CardNo: c.CardNo,
			IP: clientIP(r), Amount: amount, Reason: req.Reason,
		})
		if err != nil {
			writeWithdrawError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true,
			"order": withdrawJSON(order), "needReview": order.Status == WithdrawPendingReview,
			"statusText": WithdrawStatusText(order.Status)})
	default:
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	}
}

// handleWithdrawItem serves /api/c/withdraw/{id} and /{id}/cancel.
func (a *API) handleWithdrawItem(w http.ResponseWriter, r *http.Request) {
	s, ok := a.requireSession(w, r)
	if !ok {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/c/withdraw/")
	id := strings.Trim(strings.TrimSuffix(rest, "/"), "")
	if id == "" {
		fail(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	switch {
	case strings.HasSuffix(id, "/cancel"):
		if r.Method != http.MethodPost {
			fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		order, err := a.withdraws.Cancel(r.Context(), s.TenantID, s.OpenID,
			strings.TrimSuffix(id, "/cancel"))
		if err != nil {
			writeWithdrawError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "order": withdrawJSON(order),
			"statusText": WithdrawStatusText(order.Status)})
	case r.Method == http.MethodGet:
		order, err := a.withdraws.GetForUser(r.Context(), s.TenantID, s.OpenID, id)
		if err != nil {
			writeWithdrawError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "order": withdrawJSON(order),
			"statusText": WithdrawStatusText(order.Status)})
	default:
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	}
}

// withdrawJSON is the customer-visible shape. Money keeps both the exact
// scale=4 string and the yuan display so the page never does float math.
func withdrawJSON(o WithdrawOrder) map[string]any {
	out := map[string]any{
		"id": o.ID, "status": o.Status, "statusText": WithdrawStatusText(o.Status),
		"amount": o.Amount.String(), "amountYuan": o.Amount.FormatYuan(),
		"fee": o.Fee.String(), "feeYuan": o.Fee.FormatYuan(),
		"netAmount": o.NetAmount.String(), "netAmountYuan": o.NetAmount.FormatYuan(),
		"reason": o.Reason, "reviewNote": o.ReviewNote,
		"createdAt": o.CreatedAt.Format(time.RFC3339),
	}
	if o.ReviewedAt != nil {
		out["reviewedAt"] = o.ReviewedAt.Format(time.RFC3339)
	}
	if o.FinishedAt != nil {
		out["finishedAt"] = o.FinishedAt.Format(time.RFC3339)
	}
	return out
}

// writeWithdrawError maps the domain errors to the codes the H5 page branches
// on, with wording a customer can act on.
func writeWithdrawError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	code := "withdraw_error"
	msg := err.Error()
	switch {
	case errors.Is(err, ErrWithdrawDisabled):
		status, code, msg = http.StatusForbidden, "withdraw_disabled", "提现功能暂未开放，请联系场站运营人员"
	case errors.Is(err, ErrWithdrawCharging):
		status, code, msg = http.StatusConflict, "charging", "充电中不能提现，请先结束充电再试"
	case errors.Is(err, ErrWithdrawPending):
		status, code, msg = http.StatusConflict, "withdraw_pending", "已有一笔提现正在处理中，请等待处理完成"
	case errors.Is(err, ErrWithdrawTooSmall):
		status, code, msg = http.StatusBadRequest, "withdraw_too_small", "提现金额低于最低提现额"
	case errors.Is(err, ErrWithdrawExceeds):
		status, code, msg = http.StatusBadRequest, "withdraw_exceeds", "提现金额超过可提现余额"
	case errors.Is(err, ErrWithdrawDailyLimit):
		status, code, msg = http.StatusBadRequest, "withdraw_daily_limit", "超过今日提现额度，请明天再试"
	case errors.Is(err, ErrWithdrawDailyCount):
		status, code, msg = http.StatusBadRequest, "withdraw_daily_count", "超过今日提现次数，请明天再试"
	case errors.Is(err, ErrWithdrawNoteNeeded):
		status, code, msg = http.StatusBadRequest, "withdraw_note_required", "请填写拒绝理由"
	case errors.Is(err, ErrWithdrawState):
		status, code, msg = http.StatusConflict, "withdraw_state", "该提现单状态已变更，请刷新后再试"
	case errors.Is(err, ErrWithdrawNotFound):
		status, code, msg = http.StatusNotFound, "withdraw_not_found", "提现单不存在"
	case errors.Is(err, ErrInvalidAmount):
		status, code, msg = http.StatusBadRequest, "invalid_amount", "提现金额必须为整数分（最多两位小数）"
	}
	writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": msg})
}
