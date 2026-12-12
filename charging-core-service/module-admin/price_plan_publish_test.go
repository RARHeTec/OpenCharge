package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

func newPlanAPI(t *testing.T) (*API, *storage.MemoryPricePlanStore, *storage.MemoryTariffStore) {
	t.Helper()
	plans := storage.NewMemoryPricePlanStore()
	tf := storage.NewMemoryTariffStore()
	api := NewAPI(storage.NewMemoryAuditStore(), storage.NewMemoryOrderStore()).
		WithTariffs(tf).
		WithPricePlans(plans).
		WithKeys(NewStaticKeys(map[string]Principal{
			"key-t1": {KeyID: "key-t1", TenantID: "T1"},
		}))
	return api, plans, tf
}

func planPayload(period string) []byte {
	body, _ := json.Marshal(map[string]any{
		"tenantId": "T1", "stationId": "DZ", "deviceTypes": []string{"yunkuaichong-v1.6"},
		"effectiveNow": true,
		"segments": []map[string]any{{
			"seq": 1, "startMin": 0, "endMin": 1440, "period": period,
			"elecPrice": "0.6000", "servicePrice": "0.1800",
		}},
	})
	return body
}

func postPlan(t *testing.T, mux *http.ServeMux, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/admin/price-plans", bytes.NewReader(body))
	req.Header.Set("X-API-Key", "key-t1")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// A rejected publish must not disturb the price card already in force. The
// handler used to invalidate the live plan before validating the new one, so a
// single bad segment (or a deep-valley band, which 0x58 cannot carry) left the
// station with no valid plan at all: the pile got no 0x0A and refused to charge.
func TestRejectedPlanKeepsLivePlan(t *testing.T) {
	api, plans, _ := newPlanAPI(t)
	mux := http.NewServeMux()
	api.Register(mux)

	if rec := postPlan(t, mux, planPayload("valley")); rec.Code != http.StatusCreated {
		t.Fatalf("first publish status = %d body=%s", rec.Code, rec.Body.String())
	}
	live, ok, err := plans.Current(context.Background(), "T1", "DZ", "yunkuaichong-v1.6")
	if err != nil || !ok {
		t.Fatalf("current plan missing after publish: ok=%v err=%v", ok, err)
	}

	for _, period := range []string{"deep", "深谷", "bogus"} {
		rec := postPlan(t, mux, planPayload(period))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("period %q status = %d body=%s, want 400", period, rec.Code, rec.Body.String())
		}
		still, ok, err := plans.Current(context.Background(), "T1", "DZ", "yunkuaichong-v1.6")
		if err != nil || !ok {
			t.Fatalf("after rejecting %q the station has no valid plan: ok=%v err=%v", period, ok, err)
		}
		if still.ID != live.ID {
			t.Fatalf("after rejecting %q live plan = %s, want %s", period, still.ID, live.ID)
		}
	}
}

// A deep-valley segment must be refused with an actionable message, because the
// pile's 0x58/0x0A only carry the four 尖/峰/平/谷 rate pairs.
func TestDeepValleyBandIsRefusedByName(t *testing.T) {
	api, _, _ := newPlanAPI(t)
	mux := http.NewServeMux()
	api.Register(mux)

	rec := postPlan(t, mux, planPayload("deep"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); !bytes.Contains([]byte(got), []byte("deep-valley")) {
		t.Fatalf("body = %s, want a deep-valley explanation", got)
	}
}
