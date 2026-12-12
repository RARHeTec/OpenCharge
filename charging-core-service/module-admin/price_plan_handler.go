package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-common/tariff"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// TariffDeliverer sends a price plan down to matching online piles.
type TariffDeliverer interface {
	Deliver(ctx context.Context, planID string) (tariff.DeliverResult, error)
}

// RegisterPricePlanRoutes mounts the adjustable pricing endpoints.
func (a *API) RegisterPricePlanRoutes(mux *http.ServeMux) {
	if a.pricePlans == nil {
		return
	}
	mux.HandleFunc("/api/admin/price-plans", a.handlePricePlans)
	mux.HandleFunc("/api/admin/price-plans/", a.handlePricePlanDetail)
	mux.HandleFunc("/api/admin/device-types", a.handleDeviceTypes)
}

type segmentDTO struct {
	Seq          int    `json:"seq"`
	StartMin     int    `json:"startMin"`
	EndMin       int    `json:"endMin"`
	Period       string `json:"period"`
	ElecPrice    string `json:"elecPrice"`
	ServicePrice string `json:"servicePrice"`
}

type createPricePlanRequest struct {
	TenantID      string       `json:"tenantId"`
	StationID     string       `json:"stationId"`
	DeviceTypes   []string     `json:"deviceTypes"`
	EffectiveNow  bool         `json:"effectiveNow"`
	EffectiveAt   string       `json:"effectiveAt"`
	Source        string       `json:"source"`
	Note          string       `json:"note"`
	Operator      string       `json:"operator"`
	// ModelCode pins the 0x58 model number instead of auto-incrementing, so a
	// plan can reproduce the card already shown on the pile (e.g. 0001).
	ModelCode     int          `json:"modelCode,omitempty"`
	SharpElec     string       `json:"sharpElec,omitempty"`
	SharpService  string       `json:"sharpService,omitempty"`
	Segments      []segmentDTO `json:"segments"`
}

// deviceTypes derives the list shown as selectable cards on the admin UI.
// Registered devices win; seeded fallbacks keep the demo usable before any
// devices are registered.
func (a *API) handleDeviceTypes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	tenant, ok := a.authorize(w, r)
	if !ok {
		return
	}
	seen := make(map[string]int)
	if a.registry != nil {
		devices, err := a.registry.ListDevices(r.Context(), tenant, "")
		if err == nil {
			for _, d := range devices {
				t := d.DeviceType
				if t == "" {
					t = d.Protocol
				}
				if t != "" {
					seen[t]++
				}
			}
		}
	}
	if len(seen) == 0 {
		seen["直流160kW-浙江艾充ZJAC-DC-160KW"] = 1
		seen["直流240kW-浙江艾充ZJAC-DC-240KW"] = 1
	}
	type item struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	out := make([]item, 0, len(seen))
	for name, count := range seen {
		out = append(out, item{Name: name, Count: count})
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (a *API) handlePricePlans(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		tenant, ok := a.authorize(w, r)
		if !ok {
			return
		}
		if tenant == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tenantId required"})
			return
		}
		history := r.URL.Query().Get("view") == "history"
		plans, err := a.pricePlans.List(r.Context(), tenant,
			r.URL.Query().Get("stationId"), r.URL.Query().Get("deviceType"), history)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": plans})

	case http.MethodPost:
		var req createPricePlanRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json: " + err.Error()})
			return
		}
		tenant, ok := a.resolveTenant(r, req.TenantID)
		if !ok || tenant == "" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant mismatch or missing"})
			return
		}
		if req.StationID == "" || len(req.DeviceTypes) == 0 || len(req.Segments) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "stationId, deviceTypes and segments required"})
			return
		}
		if req.Operator == "" {
			req.Operator = "admin"
		}
		effAt := time.Now()
		if !req.EffectiveNow && req.EffectiveAt != "" {
			parsed, err := time.Parse(time.RFC3339, req.EffectiveAt)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid effectiveAt: " + err.Error()})
				return
			}
			effAt = parsed
		}
		segments := make([]storage.PriceSegment, 0, len(req.Segments))
		for _, d := range req.Segments {
			elec, err := money.ParsePrice(d.ElecPrice)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid elecPrice: " + err.Error()})
				return
			}
			svc, err := money.ParsePrice(d.ServicePrice)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid servicePrice: " + err.Error()})
				return
			}
			segments = append(segments, storage.PriceSegment{
				Seq: d.Seq, StartMin: d.StartMin, EndMin: d.EndMin,
				Period: storage.Period(d.Period), ElecPrice: elec, ServicePrice: svc,
			})
		}

		sharpElec, sharpService, err := parseSharpRates(req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		// Build and validate everything BEFORE touching the live plan. Doing the
		// invalidate first meant a rejected request (a bad segment, a deep-valley
		// band, an unpriceable snapshot) left the station with no valid plan at
		// all, so the pile stopped receiving 0x0A and refused to charge.
		type publishable struct {
			plan storage.PricePlan
			tv   storage.TariffVersion
			hasTV bool
		}
		ready := make([]publishable, 0, len(req.DeviceTypes))
		for _, dt := range req.DeviceTypes {
			nextCode := 1
			if old, ok, err := a.pricePlans.Current(r.Context(), tenant, req.StationID, dt); err == nil && ok {
				nextCode = old.ModelCode + 1
			}
			if req.ModelCode > 0 {
				nextCode = req.ModelCode
			}
			plan := storage.PricePlan{
				ID: fmt.Sprintf("pp-%d", time.Now().UnixNano()), TenantID: tenant,
				StationID: req.StationID, DeviceType: dt, EffectiveAt: effAt,
				EffectiveNow: req.EffectiveNow, Status: "valid", Source: req.Source,
				Operator: req.Operator, Note: req.Note, Segments: segments,
				ModelCode: nextCode, CreatedAt: time.Now(),
				SharpElec: sharpElec, SharpService: sharpService,
			}
			if plan.Source == "" {
				plan.Source = "manual"
			}
			if err := storage.ValidatePlan(plan); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			item := publishable{plan: plan}
			// Snapshot the same prices for settlement. Without this the plan only
			// reached the pile (0x58) while settlement kept looking for a
			// hand-built tariff_version and parked every order as
			// tariff_version_missing.
			if a.tariffs != nil {
				tv, err := storage.TariffSnapshot(plan, effAt)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
					return
				}
				item.tv, item.hasTV = tv, true
			}
			ready = append(ready, item)
		}
		created := make([]storage.PricePlan, 0, len(ready))
		for _, item := range ready {
			// Publish atomically per device type: invalidate old, save new.
			if err := a.pricePlans.InvalidateCurrent(r.Context(), tenant, req.StationID, item.plan.DeviceType); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			if err := a.pricePlans.Save(r.Context(), item.plan); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			if item.hasTV {
				if err := a.tariffs.Save(r.Context(), item.tv); err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
					return
				}
			}
			created = append(created, item.plan)
		}
		writeJSON(w, http.StatusCreated, map[string]any{"data": created})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// parseSharpRates reads the optional 尖 rate pair shown on the pile's five-band
// card. Absent or empty fields leave the rates at zero.
func parseSharpRates(req createPricePlanRequest) (money.Price, money.Price, error) {
	var elec, svc money.Price
	if req.SharpElec != "" {
		p, err := money.ParsePrice(req.SharpElec)
		if err != nil {
			return 0, 0, fmt.Errorf("invalid sharpElec: %w", err)
		}
		elec = p
	}
	if req.SharpService != "" {
		p, err := money.ParsePrice(req.SharpService)
		if err != nil {
			return 0, 0, fmt.Errorf("invalid sharpService: %w", err)
		}
		svc = p
	}
	return elec, svc, nil
}

func (a *API) handlePricePlanDetail(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.authorize(w, r); !ok {
		return
	}
	path := r.URL.Path[len("/api/admin/price-plans/"):]
	// /api/admin/price-plans/{id}/deliver
	if strings.HasSuffix(path, "/deliver") {
		a.handleDeliver(w, r, strings.TrimSuffix(path, "/deliver"))
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	id := path
	plan, ok, err := a.pricePlans.Get(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "price plan not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": plan})
}

func (a *API) handleDeliver(w http.ResponseWriter, r *http.Request, planID string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if a.deliverer == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "downlink not configured"})
		return
	}
	res, err := a.deliverer.Deliver(r.Context(), planID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}
