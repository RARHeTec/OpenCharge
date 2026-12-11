package customer

import (
	"net/http"
	"strings"
	"time"
)

// GunView is one charging gun as the scan page needs it: enough to render a
// picker without one request per gun. Stage reuses the same vocabulary as
// /api/c/connector so the H5 can share its status maps.
type GunView struct {
	GunNo         int       `json:"gunNo"`
	Status        string    `json:"status"`
	Stage         string    `json:"stage"`
	Plugged       bool      `json:"plugged"`
	FaultCode     int       `json:"faultCode,omitempty"`
	EnergyWh      int64     `json:"energyWh"`
	AmountUnits   int64     `json:"amountUnits"`
	TransactionID string    `json:"transactionId,omitempty"`
	LastSeen      time.Time `json:"lastSeen"`
	CanStart      bool      `json:"canStart"`
	Online        bool      `json:"online"`
}

// RegisterDevice mounts the device-level scan endpoint. A device QR only
// carries deviceId; the page then needs every gun of that device at once.
func (a *API) RegisterDevice(mux *http.ServeMux) {
	mux.HandleFunc("/api/c/device", a.handleDevice)
}

// gunStage maps a stored connector status to the H5 stage vocabulary. It is
// the single place that knows "occupied" is what the C-end calls "plugged".
func gunStage(status string) (stage string, plugged bool) {
	switch status {
	case "occupied", "plugged":
		return "plugged", true
	case "idle":
		return "unplug", false
	case "charging":
		return "charging", false
	case "faulted":
		return "faulted", false
	default:
		return "offline", false
	}
}

func (a *API) handleDevice(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	s, ok := a.requireSession(w, r)
	if !ok {
		return
	}
	deviceID := strings.TrimSpace(r.URL.Query().Get("deviceId"))
	d, ok := a.deviceFor(r, s, deviceID)
	if !ok {
		badRequest(w, ErrInvalidQR)
		return
	}

	stationName := ""
	if st, ok, err := a.registry.GetStation(r.Context(), s.TenantID, d.StationID); err == nil && ok {
		stationName = st.Name
	}

	gunCount := d.GunCount
	if gunCount <= 0 {
		gunCount = 1
	}
	guns := make([]GunView, 0, gunCount)
	for gunNo := 1; gunNo <= gunCount; gunNo++ {
		st, found, err := a.states.Get(r.Context(), deviceID, gunNo)
		if err != nil {
			fail(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
		if !found {
			// Same rule as the single-gun endpoint: no record means we have
			// never seen this gun (or its TTL lapsed), i.e. offline.
			guns = append(guns, GunView{GunNo: gunNo, Status: "offline", Stage: "offline"})
			continue
		}
		stage, plugged := gunStage(st.Status)
		guns = append(guns, GunView{
			GunNo: gunNo, Status: st.Status, Stage: stage, Plugged: plugged,
			FaultCode: st.FaultCode, EnergyWh: st.EnergyWh,
			AmountUnits: st.AmountUnits, TransactionID: st.TransactionID,
			LastSeen: st.LastSeen, CanStart: stage == "plugged",
			Online: true,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true,
		"deviceId": deviceID, "tenantId": d.TenantID, "stationId": d.StationID,
		"stationName": stationName, "gunCount": gunCount, "guns": guns})
}
