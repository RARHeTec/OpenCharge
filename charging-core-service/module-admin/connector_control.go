package admin

import (
	"encoding/json"
	"net/http"
	"strings"

	trace "github.com/RARHeTec/OpenCharge/charging-common/trace"
)

// RemoteStopper delivers a stop command to a connected pile. The IoT gateway
// implements it with the yunkuaichong 0x36 frame; the interface keeps this
// package free of a gateway dependency (same shape as Resolver/Refunder).
type RemoteStopper interface {
	// RemoteStop sends the stop command for one gun. An error means the frame
	// never left the gateway (pile offline, encoding failure) — the caller must
	// not report success in that case.
	RemoteStop(deviceID string, gun byte) error
}

// WithRemoteStop attaches the downlink stop channel and mounts the connector
// control route.
func (a *API) WithRemoteStop(s RemoteStopper) *API {
	a.stopper = s
	return a
}

type connectorStopRequest struct {
	DeviceID string `json:"deviceId"`
	GunNo    int    `json:"gunNo"`
	TenantID string `json:"tenantId"`
}

// connectorMayBeCharging rejects only the states that prove no session exists.
// An unknown (empty) status is allowed on purpose: refusing to stop a pile we
// merely failed to observe is worse than sending one harmless frame.
func connectorMayBeCharging(status string) bool {
	switch status {
	case "idle", "faulted", "offline":
		return false
	}
	return true
}

// handleConnectorStop ends a running charging session remotely.
//
// It refuses only connectors that provably have no session: idle, faulted and
// offline. A pile that is mid-session reports "occupied" between meter frames,
// so treating that as "nothing to stop" would make the command unusable
// exactly when it is needed. 0x36 on a genuinely idle gun only yields a
// negative ack, so the permissive side is the safe one.
func (a *API) handleConnectorStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req connectorStopRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	req.DeviceID = strings.TrimSpace(req.DeviceID)
	if req.DeviceID == "" || req.GunNo < 1 || req.GunNo > 255 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "deviceId and gunNo (1-255) are required"})
		return
	}
	tenant, ok := a.resolveTenant(r, strings.TrimSpace(req.TenantID))
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant mismatch"})
		return
	}
	// Stopping another tenant's pile would cut a stranger's electricity, so the
	// device ownership check is mandatory whenever master data is available.
	if a.registry != nil {
		dev, found, err := a.registry.GetDevice(r.Context(), req.DeviceID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown device " + req.DeviceID})
			return
		}
		if tenant != "" && dev.TenantID != tenant {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "device belongs to another tenant"})
			return
		}
	}
	if a.states != nil {
		st, found, err := a.states.Get(r.Context(), req.DeviceID, req.GunNo)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if found && !connectorMayBeCharging(st.Status) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":  "connector is not charging",
				"status": st.Status,
				"gunNo":  req.GunNo,
			})
			return
		}
	}
	if a.stopper == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "remote stop not wired"})
		return
	}
	if err := a.stopper.RemoteStop(req.DeviceID, byte(req.GunNo)); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error":   err.Error(),
			"traceId": trace.FromContext(r.Context()),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "deviceId": req.DeviceID, "gunNo": req.GunNo, "command": "0x36",
	})
}
