package customer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/lock"
	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-common/state"
	"github.com/RARHeTec/OpenCharge/charging-common/trace"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// PayChannel is the real WeChat Native-pay surface. Dev mode leaves it nil and
// keeps the HMAC payToken callback; provide it to create real QR payments.
type PayChannel interface {
	CreateNativePay(ctx context.Context, tenantID, outTradeNo, description string, amountCents int64, notifyURL string) (codeURL string, err error)
}

// PaymentRecorder persists a payment row when a real top-up is paid, so a
// later refund has something to latch onto (decision Q1A).
type PaymentRecorder interface {
	RecordPaidPayment(ctx context.Context, tenantID, userID, outTradeNo, merchantID string, amountCents int64, at time.Time) error
}

// API owns the seven /api/c/ routes used by the scan-to-charge page.
type API struct {
	store    Store
	states   state.Store
	registry storage.RegistryStore
	wallets  storage.WalletStore
	locker   lock.Locker
	starter  Starter
	provider WeChatProvider
	pay      PayChannel
	payments PaymentRecorder
	cfg      Config
}

func NewAPI(store Store, states state.Store, registry storage.RegistryStore,
	wallets storage.WalletStore, starter Starter, locker lock.Locker,
	provider WeChatProvider, cfg Config) *API {
	if provider == nil {
		provider = DevWeChatProvider{}
	}
	if locker == nil {
		locker = lock.NewMemoryLocker()
	}
	if cfg.Secret == "" {
		cfg.Secret = "opencharge-dev-secret"
	}
	if cfg.MinStartBalance == 0 {
		cfg.MinStartBalance = money.MustParseYuan("1")
	}
	return &API{store: store, states: states, registry: registry, wallets: wallets,
		starter: starter, locker: locker, provider: provider, cfg: cfg}
}

// WithPayChannel attaches a real WeChat pay channel + payment recorder. When
// absent the API runs the deterministic dev payToken flow.
func (a *API) WithPayChannel(pay PayChannel, payments PaymentRecorder) *API {
	a.pay = pay
	a.payments = payments
	return a
}

// Register mounts C-end routes. Callers must NOT wrap these with the admin
// API-key middleware; sessions are verified per handler.
func (a *API) Register(mux *http.ServeMux) {
	mountC(mux, "/api/c/auth/wechat", a.handleAuth)
	mountC(mux, "/api/c/connector", a.handleConnector)
	a.RegisterDevice(mux)
	mountC(mux, "/api/c/user/settings", a.handleSettings)
	mountC(mux, "/api/c/recharge", a.handleRecharge)
	mountC(mux, "/api/c/recharge/notify", a.handleNotify)
	mountC(mux, "/api/c/charge/start", a.handleStart)
	// Unknown C paths still answer the preflight and fall through to JSON 404.
	mountC(mux, "/api/c/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, "not_found", "not found")
	})
}

// corsHeaders is the single definition of the C-end CORS envelope. The H5 page
// runs on its own origin during preview, and any request carrying an
// Authorization header makes the browser preflight first.
func corsHeaders(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization,Content-Type")
	w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,OPTIONS")
	// Cache the preflight so a page full of API calls pays for it once.
	w.Header().Set("Access-Control-Max-Age", "600")
}

// mountC registers a C-end route inside the CORS envelope. The preflight must
// be answered per route: ServeMux prefers the exact pattern, so relying on the
// /api/c/ catch-all made every real route reply 405 to OPTIONS and the browser
// reported the request as a network failure.
func mountC(mux *http.ServeMux, pattern string, h http.HandlerFunc) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		corsHeaders(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	corsHeaders(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": message})
}

func badRequest(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, ErrUnauthorized):
		status = http.StatusUnauthorized
	case errors.Is(err, ErrUserDisabled):
		// A disabled account is authenticated but not allowed to act.
		status = http.StatusForbidden
	case errors.Is(err, ErrInvalidQR), errors.Is(err, ErrOrderNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrConnectorBusy):
		status = http.StatusConflict
	}
	writeJSON(w, status, map[string]any{"ok": false, "code": errorCode(err), "error": errorMessage(err)})
}

// errorCode is a stable machine code the C-end page can branch on.
func errorCode(err error) string {
	switch {
	case errors.Is(err, ErrUnauthorized):
		return "unauthorized"
	case errors.Is(err, ErrUserDisabled):
		return "user_disabled"
	case errors.Is(err, ErrInvalidQR):
		return "invalid_qr"
	case errors.Is(err, ErrUnplug):
		return "unplug"
	case errors.Is(err, ErrConnectorBusy):
		return "busy"
	case errors.Is(err, ErrConnectorFault):
		return "fault"
	case errors.Is(err, ErrOffline):
		return "offline"
	case errors.Is(err, ErrAlreadyCharging):
		return "charging"
	case errors.Is(err, ErrInsufficient):
		return "insufficient"
	case errors.Is(err, ErrInvalidAmount):
		return "invalid_amount"
	case errors.Is(err, ErrOrderNotFound):
		return "order_not_found"
	case errors.Is(err, ErrBadPayToken):
		return "bad_pay_token"
	case errors.Is(err, ErrOrderPaid):
		return "order_paid"
	default:
		return "error"
	}
}

func errorMessage(err error) string {
	switch {
	case errors.Is(err, ErrUnplug):
		return "请插入充电枪。枪插入后状态变为占位，才能开始充电"
	case errors.Is(err, ErrInsufficient):
		return "余额不足，请先充值或调整金额"
	case errors.Is(err, ErrConnectorBusy):
		return "该枪正在被其他操作占用，请稍后重试"
	case errors.Is(err, ErrConnectorFault):
		return "该充电枪故障，请选择其他枪"
	case errors.Is(err, ErrOffline):
		return "设备当前离线，请稍后再试"
	case errors.Is(err, ErrAlreadyCharging):
		return "该枪正在充电中，请勿重复启动"
	case errors.Is(err, ErrInvalidQR):
		return "二维码无效或已过期，请重新扫码"
	case errors.Is(err, ErrUnauthorized):
		return "登录已过期，请重新授权"
	case errors.Is(err, ErrUserDisabled):
		return "账号已被禁用，请联系场站运营人员"
	case errors.Is(err, ErrInvalidAmount):
		return "请选择 10 至 500 之间的金额"
	case errors.Is(err, ErrBadPayToken):
		return "支付结果确认中，请勿重复支付"
	default:
		return err.Error()
	}
}

func decodeBody(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
	return dec.Decode(dst)
}

func (a *API) session(r *http.Request) (Session, bool) {
	s, err := ParseSession(a.cfg.Secret, bearerToken(r))
	if err != nil {
		return Session{}, false
	}
	return s, true
}

func (a *API) requireSession(w http.ResponseWriter, r *http.Request) (Session, bool) {
	s, ok := a.session(r)
	if !ok {
		fail(w, http.StatusUnauthorized, errorCode(ErrUnauthorized), "登录已过期，请重新授权")
	}
	return s, ok
}

func (a *API) deviceFor(r *http.Request, s Session, deviceID string) (storage.Device, bool) {
	if deviceID == "" {
		return storage.Device{}, false
	}
	d, ok, err := a.registry.GetDevice(r.Context(), deviceID)
	if err != nil || !ok || d.TenantID != s.TenantID {
		return storage.Device{}, false
	}
	return d, true
}

// handleAuth exchanges a WeChat code for a session and issues a card on first
// login (decision 3: 授权即建卡).
func (a *API) handleAuth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	var req struct {
		Code     string `json:"code"`
		TenantID string `json:"tenantId"`
	}
	if err := decodeBody(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", "invalid json")
		return
	}
	req.TenantID = strings.TrimSpace(req.TenantID)
	if req.TenantID == "" || strings.TrimSpace(req.Code) == "" {
		fail(w, http.StatusBadRequest, "missing_params", "code and tenantId required")
		return
	}
	openID, err := a.provider.CodeToOpenID(r.Context(), req.Code)
	if err != nil {
		fail(w, http.StatusUnauthorized, "wechat_auth_failed", "需要微信授权后才能充电，请重新授权")
		return
	}
	c, ok, err := a.store.FindByOpenID(r.Context(), req.TenantID, openID)
	if err != nil {
		fail(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if !ok {
		seq, err := a.store.NextCardSeq(r.Context(), req.TenantID)
		if err != nil {
			fail(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
		c = Customer{ID: customerID(req.TenantID, openID), TenantID: req.TenantID,
			OpenID: openID, CardNo: cardNumber(req.TenantID, seq), Status: CustomerEnabled,
			CreatedAt: time.Now()}
		if err := a.store.Save(r.Context(), c); err != nil {
			fail(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
	}
	// An operator-disabled account cannot obtain a session: the login attempt
	// is refused here instead of letting the page fail later at start-charge.
	if !c.Enabled() {
		badRequest(w, ErrUserDisabled)
		return
	}
	token := IssueToken(a.cfg.Secret, Session{OpenID: openID, TenantID: req.TenantID,
		CardNo: c.CardNo, ExpiresAt: time.Now().Add(24 * time.Hour).Unix()})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "token": token,
		"cardNo": c.CardNo, "tenantId": req.TenantID, "expiresIn": 86400})
}

// handleConnector reports gun state for a scanned QR. "occupied" means the
// connector is inserted but no transaction is running (decision from 0x13).
func (a *API) handleConnector(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	s, ok := a.requireSession(w, r)
	if !ok {
		return
	}
	deviceID := strings.TrimSpace(r.URL.Query().Get("deviceId"))
	gunNo, _ := strconv.Atoi(r.URL.Query().Get("gunNo"))
	if gunNo <= 0 {
		gunNo = 1
	}
	d, ok := a.deviceFor(r, s, deviceID)
	if !ok {
		badRequest(w, ErrInvalidQR)
		return
	}
	st, found, err := a.states.Get(r.Context(), deviceID, gunNo)
	if err != nil {
		fail(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if !found {
		// No state record means the gateway has never seen this gun, or its
		// record expired after the heartbeat window. That is an offline device,
		// not an empty connector — reporting "idle" here told users to plug in a
		// gun that was not even reachable.
		st = state.ConnectorState{DeviceID: deviceID, GunNo: gunNo, Status: "offline"}
	}
	status := st.Status
	plugged := status == "occupied"
	stage := status
	switch status {
	case "occupied":
		stage = "plugged"
	case "idle":
		stage = "unplug"
	case "faulted":
		stage = "faulted"
	case "offline":
		stage = "offline"
	}
	stationName := ""
	if st, ok, err := a.registry.GetStation(r.Context(), s.TenantID, d.StationID); err == nil && ok {
		stationName = st.Name
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true,
		"deviceId": deviceID, "gunNo": gunNo, "stationId": d.StationID,
		"stationName": stationName, "status": status, "stage": stage,
		"plugged": plugged, "faultCode": st.FaultCode,
		"lastSeen": st.LastSeen, "canStart": stage == "plugged"})
}

func (a *API) handleSettings(w http.ResponseWriter, r *http.Request) {
	s, ok := a.requireSession(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodPut {
		cur, found, err := a.store.FindByOpenID(r.Context(), s.TenantID, s.OpenID)
		if err != nil || !found {
			badRequest(w, ErrUnauthorized)
			return
		}
		if !cur.Enabled() {
			badRequest(w, ErrUserDisabled)
			return
		}
		var req struct {
			CardStartEnabled bool `json:"cardStartEnabled"`
		}
		if err := decodeBody(r, &req); err != nil {
			fail(w, http.StatusBadRequest, "bad_json", "invalid json")
			return
		}
		c, found, err := a.store.SetCardStart(r.Context(), s.TenantID, s.OpenID, req.CardStartEnabled)
		if err != nil || !found {
			badRequest(w, ErrUnauthorized)
			return
		}
		s.CardNo = c.CardNo
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	c, found, err := a.store.FindByOpenID(r.Context(), s.TenantID, s.OpenID)
	if err != nil || !found {
		badRequest(w, ErrUnauthorized)
		return
	}
	bal := money.Zero()
	if wlt, ok, err := a.wallets.Get(r.Context(), s.OpenID, s.TenantID); err == nil && ok {
		bal = wlt.Principal
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cardNo": c.CardNo,
		"cardStartEnabled": c.CardStartEnabled, "balance": bal.String(),
		"balanceYuan": bal.FormatYuan(), "balanceCents": bal.ToCents()})
}

// handleRecharge creates a top-up intent. Amount is validated in integer units
// only: 10.00 .. 500.00 Yuan (decision 2: amounts unchanged).
func (a *API) handleRecharge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	s, ok := a.requireSession(w, r)
	if !ok {
		return
	}
	// Check the account before validating the amount: a disabled user should
	// see the real reason, not an amount-validation message.
	c, found, err := a.store.FindByOpenID(r.Context(), s.TenantID, s.OpenID)
	if err != nil || !found {
		badRequest(w, ErrUnauthorized)
		return
	}
	if !c.Enabled() {
		badRequest(w, ErrUserDisabled)
		return
	}
	var req struct {
		Amount string `json:"amount"`
	}
	if err := decodeBody(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", "invalid json")
		return
	}
	amount, err := money.ParseYuan(req.Amount)
	if err != nil || amount.Units() < 100000 || amount.Units() > 5000000 {
		badRequest(w, ErrInvalidAmount)
		return
	}
	id := "RC" + newTraceID()
	order := RechargeOrder{ID: id, TenantID: s.TenantID, UserID: s.OpenID,
		CardNo: c.CardNo, Amount: amount, Status: "pending",
		PayToken: NewPayToken(a.cfg.Secret, id), CreatedAt: time.Now()}
	if err := a.store.SaveOrder(r.Context(), order); err != nil {
		fail(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	// Q2: convert to cents exactly ONCE at the WeChat boundary. The cent is the
	// authoritative amount for the payment; internal settlement stays scale=4.
	cents := amount.ToCents()
	if a.pay != nil {
		codeURL, err := a.pay.CreateNativePay(r.Context(), s.TenantID, id,
			"充电钱包充值", cents, a.cfg.NotifyURL)
		if err != nil {
			fail(w, http.StatusBadGateway, "pay_channel_error", "微信下单失败，请稍后重试")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "orderId": id,
			"amount": amount.String(), "amountCents": cents, "payMode": "wechat",
			"codeUrl": codeURL, "payToken": order.PayToken})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "orderId": id,
		"amount": amount.String(), "amountCents": cents, "payMode": "dev", "payToken": order.PayToken})
}

// handleNotify is the simulated WeChat callback. The payToken proves the
// caller received the server-signed intent; real WeChat can replace the
// verification step with its own signature check.
func (a *API) handleNotify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	s, ok := a.requireSession(w, r)
	if !ok {
		return
	}
	var req struct {
		OrderID  string `json:"orderId"`
		PayToken string `json:"payToken"`
	}
	if err := decodeBody(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", "invalid json")
		return
	}
	order, found, err := a.store.GetOrder(r.Context(), s.TenantID, req.OrderID)
	if err != nil || !found {
		badRequest(w, ErrOrderNotFound)
		return
	}
	if req.PayToken == "" || req.PayToken != NewPayToken(a.cfg.Secret, order.ID) {
		badRequest(w, ErrBadPayToken)
		return
	}
	changed, err := a.store.MarkPaid(r.Context(), s.TenantID, order.ID, time.Now())
	if err != nil {
		fail(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if changed {
		wlt, found, err := a.wallets.Get(r.Context(), order.UserID, order.TenantID)
		if err != nil {
			fail(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
		if !found {
			wlt = storage.Wallet{UserID: order.UserID, TenantID: order.TenantID}
		}
		wlt.Principal = wlt.Principal.Add(order.Amount)
		if err := a.wallets.Save(r.Context(), wlt); err != nil {
			fail(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
		// Record a payment row so this top-up can be refunded later (Q1A).
		if a.payments != nil {
			merchantID := ""
			if m, ok := a.pay.(interface{ MerchantID(string) string }); ok {
				merchantID = m.MerchantID(order.TenantID)
			}
			if err := a.payments.RecordPaidPayment(r.Context(), order.TenantID,
				order.UserID, order.ID, merchantID, order.Amount.ToCents(), time.Now()); err != nil {
				fail(w, http.StatusInternalServerError, "store_error", err.Error())
				return
			}
		}
	}
	bal := money.Zero()
	if wlt, ok, err := a.wallets.Get(r.Context(), order.UserID, order.TenantID); err == nil && ok {
		bal = wlt.Principal
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "orderId": order.ID,
		"amount": order.Amount.String(), "balance": bal.FormatYuan()})
}

// handleStart checks balance and gun state, takes the connector lock, then
// sends 0x34. A failure at any stage never leaves a partial charge behind.
func (a *API) handleStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	s, ok := a.requireSession(w, r)
	if !ok {
		return
	}
	// Account state is checked before any gun inspection: a disabled user must
	// be told the account is disabled, not "please insert the connector".
	// A session issued before the disable must stop working immediately.
	c, found, err := a.store.FindByOpenID(r.Context(), s.TenantID, s.OpenID)
	if err != nil || !found {
		badRequest(w, ErrUnauthorized)
		return
	}
	if !c.Enabled() {
		badRequest(w, ErrUserDisabled)
		return
	}
	var req struct {
		DeviceID string `json:"deviceId"`
		GunNo    int    `json:"gunNo"`
	}
	if err := decodeBody(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", "invalid json")
		return
	}
	if req.GunNo <= 0 {
		req.GunNo = 1
	}
	if _, ok := a.deviceFor(r, s, req.DeviceID); !ok {
		badRequest(w, ErrInvalidQR)
		return
	}
	if a.states != nil {
		st, found, err := a.states.Get(r.Context(), req.DeviceID, req.GunNo)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"ok": false, "code": "store_error", "error": err.Error()})
			return
		}
		// No live report yet means we cannot prove the connector is inserted;
		// fail closed instead of dispatching a start to an unknown gun.
		if !found {
			badRequest(w, ErrUnplug)
			return
		}
		switch st.Status {
		case "offline":
			badRequest(w, ErrOffline)
			return
		case "faulted":
			badRequest(w, ErrConnectorFault)
			return
		case "charging":
			badRequest(w, ErrAlreadyCharging)
			return
		case "idle":
			badRequest(w, ErrUnplug)
			return
		}
	}
	wallet, found, err := a.wallets.Get(r.Context(), s.OpenID, s.TenantID)
	if err != nil || !found || wallet.Principal.LessThan(a.cfg.MinStartBalance) {
		badRequest(w, ErrInsufficient)
		return
	}
	token := newTraceID()
	if acquired, err := a.locker.Acquire(r.Context(), req.DeviceID, req.GunNo, token, 30*time.Second); err != nil || !acquired {
		badRequest(w, ErrConnectorBusy)
		return
	}
	ctx := trace.WithTrace(r.Context(), token)
	card := []byte(c.CardNo)
	if err := a.starter.RemoteStart(req.DeviceID, byte(req.GunNo), card, card, uint32(wallet.Principal.ToCents())); err != nil {
		_, _ = a.locker.Release(context.Background(), req.DeviceID, req.GunNo, token)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "code": "start_failed", "error": "启动失败，请确认枪已插好并重试"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "starting",
		"traceId": trace.FromContext(ctx), "balance": wallet.Principal.FormatYuan()})
}
