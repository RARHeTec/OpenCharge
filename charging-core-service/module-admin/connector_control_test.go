package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RARHeTec/OpenCharge/charging-common/state"
)

type fakeStopper struct {
	calls []string
	err   error
}

func (f *fakeStopper) RemoteStop(deviceID string, gun byte) error {
	f.calls = append(f.calls, fmt.Sprintf("%s/%d", deviceID, gun))
	return f.err
}

func newStopAPI() (*http.ServeMux, *fakeStopper, *state.MemoryStore) {
	states := state.NewMemoryStore()
	stopper := &fakeStopper{}
	mux := http.NewServeMux()
	NewAPI(nil, nil, states).WithRemoteStop(stopper).Register(mux)
	return mux, stopper, states
}

func stopRequest(t *testing.T, mux *http.ServeMux, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/api/admin/connectors/stop", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	return rec
}

func TestConnectorStopSendsRemoteStopForChargingGun(t *testing.T) {
	mux, stopper, states := newStopAPI()
	if err := states.Update(context.Background(), state.ConnectorState{
		DeviceID: "55031412782301", GunNo: 1, Status: "charging",
	}); err != nil {
		t.Fatal(err)
	}
	rec := stopRequest(t, mux, http.MethodPost, `{"deviceId":"55031412782301","gunNo":1}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if len(stopper.calls) != 1 || stopper.calls[0] != "55031412782301/1" {
		t.Fatalf("stop calls = %v", stopper.calls)
	}
}

func TestConnectorStopAllowsOccupiedGunMidSession(t *testing.T) {
	mux, stopper, states := newStopAPI()
	// A pile reports "occupied" between meter frames while a session runs; the
	// stop command must still go through.
	if err := states.Update(context.Background(), state.ConnectorState{
		DeviceID: "55031412782301", GunNo: 1, Status: "occupied",
		TransactionID: "30303030303030303030303030303031",
	}); err != nil {
		t.Fatal(err)
	}
	rec := stopRequest(t, mux, http.MethodPost, `{"deviceId":"55031412782301","gunNo":1}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("occupied mid-session => %d %s", rec.Code, rec.Body.String())
	}
	if len(stopper.calls) != 1 {
		t.Fatalf("expected one stop frame, got %v", stopper.calls)
	}
}

func TestConnectorStopRefusesIdleGun(t *testing.T) {
	mux, stopper, states := newStopAPI()
	if err := states.Update(context.Background(), state.ConnectorState{
		DeviceID: "55031412782301", GunNo: 2, Status: "idle",
	}); err != nil {
		t.Fatal(err)
	}
	rec := stopRequest(t, mux, http.MethodPost, `{"deviceId":"55031412782301","gunNo":2}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("idle gun must be refused: %d %s", rec.Code, rec.Body.String())
	}
	if len(stopper.calls) != 0 {
		t.Fatalf("no frame may be sent to an idle gun, got %v", stopper.calls)
	}
}

func TestConnectorStopValidatesGunNumber(t *testing.T) {
	mux, _, _ := newStopAPI()
	for _, body := range []string{
		`{"deviceId":"55031412782301","gunNo":0}`,
		`{"deviceId":"","gunNo":1}`,
		`{"deviceId":"55031412782301","gunNo":256}`,
		`not json`,
	} {
		if rec := stopRequest(t, mux, http.MethodPost, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s => %d, want 400", body, rec.Code)
		}
	}
}

func TestConnectorStopReportsOfflinePile(t *testing.T) {
	mux, stopper, states := newStopAPI()
	if err := states.Update(context.Background(), state.ConnectorState{
		DeviceID: "55031412782301", GunNo: 1, Status: "charging",
	}); err != nil {
		t.Fatal(err)
	}
	stopper.err = errors.New("ykc: device 55031412782301 is not connected")
	rec := stopRequest(t, mux, http.MethodPost, `{"deviceId":"55031412782301","gunNo":1}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("offline pile => %d, want 502", rec.Code)
	}
}

func TestConnectorStopRejectsNonPost(t *testing.T) {
	mux, _, _ := newStopAPI()
	if rec := stopRequest(t, mux, http.MethodGet, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET => %d, want 405", rec.Code)
	}
}
