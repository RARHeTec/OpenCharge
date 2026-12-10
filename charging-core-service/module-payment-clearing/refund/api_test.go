package refund_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	adminapi "github.com/RARHeTec/OpenCharge/charging-core-service/module-admin"
	"github.com/RARHeTec/OpenCharge/charging-core-service/module-payment-clearing/refund"
)

type fakeGW struct{}

func (fakeGW) Refund(_ context.Context, _, _, _ string, _, _ int64, _ string) (string, error) {
	return "wx-r", nil
}

// basicRefundStore is the minimal store needed for the admin list endpoints in
// this test; refund operations use the real memory store.
type basicRefundStore struct{ *refund.MemoryStore }

func (b basicRefundStore) ListPayments(ctx context.Context, tenantID string) ([]adminapi.RefundPayment, error) {
	rows, err := b.MemoryStore.ListPayments(ctx, tenantID)
	out := make([]adminapi.RefundPayment, 0, len(rows))
	for _, p := range rows {
		out = append(out, adminapi.RefundPayment{ID: p.ID, TenantID: p.TenantID,
			UserID: p.UserID, OutTradeNo: p.OutTradeNo, AmountCents: p.AmountCents,
			RefundedCents: p.RefundedCents, Status: p.Status})
	}
	return out, err
}

func (b basicRefundStore) ListRefunds(ctx context.Context, tenantID, paymentID string) ([]adminapi.RefundRecord, error) {
	rows, err := b.MemoryStore.ListRefunds(ctx, tenantID, paymentID)
	out := make([]adminapi.RefundRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, adminapi.RefundRecord{ID: r.ID, PaymentID: r.PaymentID,
			OutRefundNo: r.OutRefundNo, AmountCents: r.AmountCents, Status: r.Status})
	}
	return out, err
}

func TestAdminRefundEndpoint(t *testing.T) {
	store := refund.NewMemoryStore()
	_ = store.SavePayment(context.Background(), refund.Payment{
		ID: "pay-1", TenantID: "T1", UserID: "u1", OutTradeNo: "trade-1",
		AmountCents: 10000, Status: "paid",
	})
	svc := refund.NewService(store, fakeGW{})
	api := adminapi.NewAPI(nil, nil).WithRefunds(nil, &adminRefunder{svc})

	mux := http.NewServeMux()
	api.RegisterRefundRoutes(mux)

	// POST /api/admin/refunds with an exact cent amount.
	body := `{"paymentId":"pay-1","amount":"30.00","reason":"test","operator":"op1","tenantId":"T1"}`
	req := httptest.NewRequest(http.MethodPost, "/api/admin/refunds", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out adminapi.RefundResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.AmountCents != 3000 || out.Status != "pending" {
		t.Fatalf("result = %+v", out)
	}

	// A 4-decimal (non-cent) amount must be rejected at the boundary.
	body = `{"paymentId":"pay-1","amount":"1.2345","reason":"test","operator":"op1","tenantId":"T1"}`
	req = httptest.NewRequest(http.MethodPost, "/api/admin/refunds", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-cent amount status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// adminRefunder adapts refund.Service to admin.Refunder in the test.
type adminRefunder struct{ s *refund.Service }

func (a *adminRefunder) Refund(ctx context.Context, req adminapi.RefundRequest) (adminapi.RefundResult, error) {
	r, err := a.s.Refund(ctx, refund.Request{PaymentID: req.PaymentID, TenantID: req.TenantID,
		AmountCents: req.AmountCents, Reason: req.Reason, Operator: req.Operator})
	if err != nil {
		return adminapi.RefundResult{}, err
	}
	return adminapi.RefundResult{OutRefundNo: r.OutRefundNo, PaymentID: r.PaymentID,
		AmountCents: r.AmountCents, Status: r.Status}, nil
}
