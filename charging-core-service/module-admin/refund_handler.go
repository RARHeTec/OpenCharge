package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-common/trace"
)

// RefundStore is the read surface of the payment/refund store needed by admin.
type RefundStore interface {
	ListPayments(ctx context.Context, tenantID string) ([]RefundPayment, error)
	ListRefunds(ctx context.Context, tenantID, paymentID string) ([]RefundRecord, error)
}

// RefundPayment / RefundRecord are neutral views so module-admin does not need
// to import the refund package (avoids a dependency cycle).
type RefundPayment struct {
	ID            string `json:"id"`
	TenantID      string `json:"tenantId"`
	UserID        string `json:"userId"`
	OutTradeNo    string `json:"outTradeNo"`
	MerchantID    string `json:"merchantId"`
	Source        string `json:"source"`
	AmountCents   int64  `json:"amountCents"`
	RefundedCents int64  `json:"refundedCents"`
	Status        string `json:"status"`
}

type RefundRecord struct {
	ID           string `json:"id"`
	PaymentID    string `json:"paymentId"`
	OutRefundNo  string `json:"outRefundNo"`
	AmountCents  int64  `json:"amountCents"`
	Status       string `json:"status"`
	Reason       string `json:"reason"`
	Operator     string `json:"operator"`
	TraceID      string `json:"traceId"`
}

// Refunder is the refund service surface used by both the standalone endpoint
// and the exception-order `decision=refund` path.
type Refunder interface {
	Refund(ctx context.Context, req RefundRequest) (RefundResult, error)
}

// OrderRefunder resolves the payment backing an exception order and refunds it
// (decision Q3A: exception disposition `refund`). It is optional; without it a
// `refund` decision is rejected rather than silently charging the wallet.
type OrderRefunder interface {
	RefundForOrder(ctx context.Context, tenantID, orderID, userID string, cents int64, reason, operator string) (RefundResult, error)
}

type RefundRequest struct {
	PaymentID   string
	TenantID    string
	AmountCents int64
	Reason      string
	Operator    string
	OrderID     string
	TraceID     string
}

type RefundResult struct {
	OutRefundNo   string `json:"outRefundNo"`
	PaymentID     string `json:"paymentId"`
	AmountCents   int64  `json:"amountCents"`
	RefundedCents int64  `json:"refundedCents"`
	Status        string `json:"status"`
	Replayed      bool   `json:"replayed"`
}

// WithRefunds wires payment/refund management into the admin API.
func (a *API) WithRefunds(store RefundStore, refunder Refunder) *API {
	a.refundStore = store
	a.refunder = refunder
	return a
}

func (a *API) RegisterRefundRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/admin/payments", a.handlePayments)
	mux.HandleFunc("/api/admin/payments/", a.handlePaymentDetail)
	mux.HandleFunc("/api/admin/refunds", a.handleRefunds)
}

func (a *API) handlePayments(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	tenantID, ok := a.authorize(w, r)
	if !ok {
		return
	}
	if a.refundStore == nil {
		writeJSON(w, http.StatusOK, map[string]any{"data": []any{}})
		return
	}
	rows, err := a.refundStore.ListPayments(r.Context(), tenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}

func (a *API) handlePaymentDetail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	tenantID, ok := a.authorize(w, r)
	if !ok {
		return
	}
	if a.refundStore == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "refund store not configured"})
		return
	}
	paymentID := strings.TrimPrefix(r.URL.Path, "/api/admin/payments/")
	refunds, err := a.refundStore.ListRefunds(r.Context(), tenantID, paymentID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"paymentId": paymentID, "refunds": refunds})
}

func (a *API) handleRefunds(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if a.refunder == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "refund not configured"})
		return
	}
	var req struct {
		PaymentID string `json:"paymentId"`
		Amount    string `json:"amount"` // Yuan string, converted to cents ONCE
		Reason    string `json:"reason"`
		Operator  string `json:"operator"`
		OrderID   string `json:"orderId"`
		TenantID  string `json:"tenantId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	tenantID, ok := a.resolveTenant(r, req.TenantID)
	if !ok || tenantID == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant mismatch"})
		return
	}
	if req.PaymentID == "" || req.Operator == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "paymentId and operator required"})
		return
	}
	amount, err := money.ParseYuan(req.Amount)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid amount"})
		return
	}
	cents := amount.ToCents() // the single conversion at this boundary (Q2)
	// ParseYuan accepts 4 decimals; refund must be an exact cent value, so
	// reject anything that would be rounded rather than represented exactly.
	if cents <= 0 || money.FromCents(cents) != amount {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "amount must be an exact cent value"})
		return
	}
	res, err := a.refunder.Refund(r.Context(), RefundRequest{
		PaymentID: req.PaymentID, TenantID: tenantID, AmountCents: cents,
		Reason: req.Reason, Operator: req.Operator, OrderID: req.OrderID,
		TraceID: trace.FromContext(r.Context()),
	})
	if err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "exceeds") || strings.Contains(err.Error(), "fully refunded") || strings.Contains(err.Error(), "positive") {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

var _ = strconv.Itoa
