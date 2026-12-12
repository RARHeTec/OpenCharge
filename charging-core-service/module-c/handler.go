package customer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/lock"
	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-common/state"
	"github.com/RARHeTec/OpenCharge/charging-common/trace"
	"github.com/RARHeTec/OpenCharge/charging-common/wechatpay"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
)

// PayChannel is the real WeChat payment surface. Dev mode leaves it nil and
// keeps the HMAC payToken callback. JSAPI is the only channel WeChat allows
// inside its built-in browser; Native QR remains available for other clients.
type PayChannel interface {
	CreateNativePay(ctx context.Context, tenantID, outTradeNo, description string, amountCents int64, notifyURL string) (codeURL string, err error)
	CreateJSAPIPay(ctx context.Context, tenantID, outTradeNo, description, appID, openID string, amountCents int64, notifyURL string) (params wechatpay.JSAPIParams, err error)
}

// OrderQuerier is the optional active-query surface used when a callback is
// lost. Real channels implement it; dev mode leaves it unimplemented.
type OrderQuerier interface {
	QueryOrder(ctx context.Context, tenantID, outTradeNo string) (state string, cents int64, err error)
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
	events   EventStore
	ensurer  WalletEnsurer
	cfg      Config

	// pusher is nil when the downlink surface has no 0x42 capability (dev
	// fake starters), in which case a mid-charge top-up only affects the next
	// start.
	pusher BalancePusher
	// holds is the durable record of what was handed to each pile. It is nil
	// for stores that do not implement HoldStore (older test doubles), which
	// simply disables withdrawable-amount accounting.
	holds HoldStore
	// withdraws is optional: without it the C-end withdraw routes are not
	// mounted at all.
	withdraws *WithdrawService
	// plans feeds the price card. Nil means "no pricing published", in which
	// case the route reports source=none instead of guessing a rate.
	plans storage.PricePlanStore
	// now is overridable in tests so a band boundary can be pinned exactly.
	now func() time.Time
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
	api := &API{store: store, states: states, registry: registry, wallets: wallets,
		starter: starter, locker: locker, provider: provider, cfg: cfg}
	// Optional side capabilities live on the same store; type assertions keep
	// test fakes (which implement only Store) working unchanged.
	if es, ok := store.(EventStore); ok {
		api.events = es
	}
	if we, ok := store.(WalletEnsurer); ok {
		api.ensurer = we
	}
	api.holds = store
	if bp, ok := starter.(BalancePusher); ok {
		api.pusher = bp
	}
	return api
}

// WithWithdrawals attaches the withdrawal domain. Without it the wallet is
// top-up only and the /api/c/withdraw routes stay unmounted.
func (a *API) WithWithdrawals(s *WithdrawService) *API {
	a.withdraws = s
	return a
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
	mountC(mux, "/api/c/oauth/config", a.handleOAuthConfig)
	mountC(mux, "/api/c/auth/wechat", a.handleAuth)
	mountC(mux, "/api/c/connector", a.handleConnector)
	// The price card needs one call per page load, not per gun: the plan is
	// scoped to the station, not the connector.
	mountC(mux, "/api/c/price", a.handlePrice)
	a.RegisterDevice(mux)
	mountC(mux, "/api/c/user/settings", a.handleSettings)
	mountC(mux, "/api/c/recharge", a.handleRecharge)
	mountC(mux, "/api/c/recharge/status", a.handleRechargeStatus)
	mountC(mux, "/api/c/recharge/notify", a.handleNotify)
	mountC(mux, "/api/c/charge/start", a.handleStart)
	if a.withdraws != nil {
		a.registerWithdrawRoutes(mux)
	}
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
	case errors.Is(err, ErrBalanceOnPile):
		return "balance_on_pile"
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
	case errors.Is(err, ErrBalanceOnPile):
		return "上一笔充电尚未结束，余额已下发到充电桩，请等本次充电结束并结算后再启动"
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

// handleOAuthConfig exposes the WeChat appid so the H5 page can build the
// snsapi_userinfo authorize URL without hardcoding credentials. Public: the
// appid is not a secret. An empty appid means the page stays in dev mode.
func (a *API) handleOAuthConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "appid": a.cfg.OAuthAppID, "devMode": a.cfg.OAuthAppID == "",
	})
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
	wxUser, err := a.provider.CodeToUser(r.Context(), req.Code)
	if err != nil {
		// 记录微信侧真实原因（code 只留前 8 位），便于现场排查授权失败。
		short := req.Code
		if len(short) > 8 {
			short = short[:8] + "..."
		}
		log.Printf("WARN c-end wechat auth failed tenant=%s code=%s err=%v",
			req.TenantID, short, err)
		fail(w, http.StatusUnauthorized, "wechat_auth_failed", "需要微信授权后才能充电，请重新授权")
		return
	}
	openID := wxUser.OpenID
	c, ok, err := a.store.FindByOpenID(r.Context(), req.TenantID, openID)
	if err != nil {
		fail(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	isNew := !ok
	if isNew {
		seq, err := a.store.NextCardSeq(r.Context(), req.TenantID)
		if err != nil {
			fail(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
		c = Customer{ID: customerID(req.TenantID, openID), TenantID: req.TenantID,
			OpenID: openID, CardNo: cardNumber(req.TenantID, seq), Status: CustomerEnabled,
			CreatedAt: time.Now()}
	}
	// An operator-disabled account cannot obtain a session: the login attempt
	// is refused here instead of letting the page fail later at start-charge.
	if !c.Enabled() {
		badRequest(w, ErrUserDisabled)
		return
	}
	// Refresh profile on every authorization: nickname/avatar may change, and
	// a first snsapi_base login may later be upgraded to snsapi_userinfo.
	if wxUser.UnionID != "" {
		c.UnionID = wxUser.UnionID
	}
	if wxUser.Nickname != "" {
		c.Nickname = wxUser.Nickname
	}
	if wxUser.Avatar != "" {
		c.Avatar = wxUser.Avatar
	}
	if err := a.store.Save(r.Context(), c); err != nil {
		fail(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	// Identity is durable here: hand the account an empty wallet and, on first
	// sight, leave an audit trail of the card assignment. Failures never block
	// the login — the user can still charge once the wallet is created lazily.
	a.afterAuthorize(r.Context(), c, isNew, clientIP(r))
	token := IssueToken(a.cfg.Secret, Session{OpenID: openID, TenantID: req.TenantID,
		CardNo: c.CardNo, ExpiresAt: time.Now().Add(24 * time.Hour).Unix()})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "token": token,
		"cardNo": c.CardNo, "tenantId": req.TenantID, "expiresIn": 86400,
		"nickname": c.Nickname, "avatar": c.Avatar})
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
		"nickname": c.Nickname, "avatar": c.Avatar,
		// The account state travels with the settings so the page can explain
		// a disabled account on entry instead of failing at start-charge.
		"status": c.Status, "statusReason": c.StatusReason,
		"cardStartEnabled": c.CardStartEnabled, "balance": bal.String(),
		"balanceYuan": bal.FormatYuan(), "balanceCents": bal.ToCents(),
		// The client uses this to decide whether a plugged gun can be started
		// straight from the wallet balance instead of forcing a top-up first.
		// Keeping the threshold server-side avoids drift between two clients.
		"minStartCents": a.cfg.MinStartBalance.ToCents()})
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
		PayToken: NewPayToken(a.cfg.Secret, id), Channel: RechargeChannelWeChat,
		CreatedAt: time.Now()}
	if err := a.store.SaveOrder(r.Context(), order); err != nil {
		fail(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	// Q2: convert to cents exactly ONCE at the WeChat boundary. The cent is the
	// authoritative amount for the payment; internal settlement stays scale=4.
	cents := amount.ToCents()
	if a.pay != nil {
		// Inside WeChat's built-in browser JSAPI is the only channel that can
		// open the payment panel; the payer openid comes from the session.
		if a.cfg.OAuthAppID == "" {
			fail(w, http.StatusBadGateway, "pay_config_error", "公众号 appid 未配置，无法发起微信支付")
			return
		}
		params, err := a.pay.CreateJSAPIPay(r.Context(), s.TenantID, id,
			"充电钱包充值", a.cfg.OAuthAppID, s.OpenID, cents, a.cfg.NotifyURL)
		if err != nil {
			log.Printf("WARN c-end jsapi pay failed tenant=%s order=%s err=%v", s.TenantID, id, err)
			fail(w, http.StatusBadGateway, "pay_channel_error", "微信下单失败，请稍后重试")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "orderId": id,
			"amount": amount.String(), "amountCents": cents, "payMode": "jsapi",
			"jsapi": params, "payToken": order.PayToken})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "orderId": id,
		"amount": amount.String(), "amountCents": cents, "payMode": "dev", "payToken": order.PayToken})
}

// CreditRecharge credits a paid top-up exactly once. The verified WeChat
// callback and the active-query fallback both funnel through here, so the money
// path has a single owner and stays idempotent via MarkPaid.
func (a *API) CreditRecharge(ctx context.Context, tenantID, orderID, txnID string, cents int64) (RechargeOrder, error) {
	order, found, err := a.store.GetOrder(ctx, tenantID, orderID)
	if err != nil {
		return RechargeOrder{}, err
	}
	if !found {
		return RechargeOrder{}, ErrOrderNotFound
	}
	changed, err := a.store.MarkPaid(ctx, tenantID, orderID, time.Now())
	if err != nil {
		return RechargeOrder{}, err
	}
	if !changed {
		return order, nil // already credited: idempotent no-op
	}
	w, ok, err := a.wallets.Get(ctx, order.UserID, tenantID)
	if err != nil {
		return order, err
	}
	if !ok {
		w = storage.Wallet{UserID: order.UserID, TenantID: tenantID}
	}
	// Credit the order's own amount, never the caller-supplied cents: the order
	// row is the authority for how much the user paid.
	w.Principal = w.Principal.Add(order.Amount)
	if err := a.wallets.Save(ctx, w); err != nil {
		return order, err
	}
	// A top-up during an active session must reach the pile, otherwise the user
	// pays and the gun still stops at the old ceiling.
	a.pushBalance(ctx, tenantID, order.UserID)
	return order, nil
}

// handleRechargeStatus lets the page poll a top-up. Credits are applied only by
// the verified callback or the active query, never by the page itself.
func (a *API) handleRechargeStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	s, ok := a.requireSession(w, r)
	if !ok {
		return
	}
	orderID := strings.TrimSpace(r.URL.Query().Get("orderId"))
	if orderID == "" {
		badRequest(w, ErrOrderNotFound)
		return
	}
	ctx := r.Context()
	order, found, err := a.store.GetOrder(ctx, s.TenantID, orderID)
	if err != nil {
		fail(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if !found {
		badRequest(w, ErrOrderNotFound)
		return
	}
	// Active-query fallback: a lost callback must not leave the user stuck.
	if order.Status == "pending" {
		if q, ok := a.pay.(OrderQuerier); ok && q != nil {
			if st, _, qerr := q.QueryOrder(ctx, s.TenantID, orderID); qerr == nil && strings.EqualFold(st, "SUCCESS") {
				if updated, cerr := a.CreditRecharge(ctx, s.TenantID, orderID, "", order.Amount.ToCents()); cerr == nil {
					order = updated
				} else {
					log.Printf("WARN c-end recharge credit failed tenant=%s order=%s err=%v", s.TenantID, orderID, cerr)
				}
			}
		}
	}
	bal := money.Zero()
	if wlt, ok, err := a.wallets.Get(ctx, s.OpenID, s.TenantID); err == nil && ok {
		bal = wlt.Principal
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "orderId": order.ID,
		"status": order.Status, "amountCents": order.Amount.ToCents(),
		"balance": bal.String(), "balanceYuan": bal.FormatYuan(),
		"balanceCents": bal.ToCents()})
}

// handleNotify is the simulated WeChat callback. The payToken proves the
// caller received the server-signed intent; real WeChat can replace the
// verification step with its own signature check.
func (a *API) handleNotify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	// Real payments are credited only by the verified WeChat callback or the
	// active query; the HMAC payToken path exists for dev mode alone.
	if a.pay != nil {
		fail(w, http.StatusForbidden, "notify_disabled", "真实支付模式下不接受模拟回调")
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
		// Same contract as CreditRecharge: a dev-mode top-up during a session
		// must also reach the pile.
		a.pushBalance(r.Context(), order.TenantID, order.UserID)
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
	// A customer's balance may fund only one live session. Before touching any
	// gun, take a user-wide lock: two guns scanned at the same instant must not
	// both see "no active hold" and hand the same wallet to two piles.
	userToken := newTraceID()
	uk := userLockKey(s.TenantID, s.OpenID)
	if acquired, err := a.locker.Acquire(r.Context(), uk, 0, userToken, 30*time.Second); err != nil || !acquired {
		badRequest(w, ErrConnectorBusy)
		return
	}
	defer func() { _, _ = a.locker.Release(context.Background(), uk, 0, userToken) }()

	// Reject a second start while the previous session is still funded by this
	// wallet. The hold is the durable proof of money already delivered to a
	// pile; settled / stale ones are cleared so the balance becomes reusable.
	_, busy, err := a.activeHold(r.Context(), s.TenantID, s.OpenID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "code": "store_error", "error": err.Error()})
		return
	}
	if busy {
		badRequest(w, ErrBalanceOnPile)
		return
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
	// Record the ceiling the pile may now spend: the balance just handed over
	// is committed to this session and must not be withdrawable. A later
	// top-up raises the same hold after the 0x42 frame is accepted.
	a.recordHold(ctx, WalletHold{TenantID: s.TenantID, OpenID: s.OpenID,
		DeviceID: req.DeviceID, GunNo: req.GunNo, CardNo: c.CardNo,
		Amount: wallet.Principal, SessionID: token})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "starting",
		"traceId": trace.FromContext(ctx), "balance": wallet.Principal.FormatYuan()})
}

// afterAuthorize runs the side effects of a successful authorization: ensure a
// zero-balance wallet exists, and audit the card assignment on first sight.
// Every failure is logged and swallowed — a missing wallet row or audit row must
// never cost the user their session.
func (a *API) afterAuthorize(ctx context.Context, c Customer, isNew bool, ip string) {
	walletCreated := false
	if a.ensurer != nil {
		created, err := a.ensurer.EnsureWallet(ctx, c.TenantID, c.OpenID)
		if err != nil {
			log.Printf("WARN c-end ensure wallet failed tenant=%s user=%s err=%v",
				c.TenantID, c.OpenID, err)
		} else {
			walletCreated = created
		}
	} else if a.wallets != nil {
		// Dev / test stores have no SQL-level ON CONFLICT: read-then-create on
		// the authoritative wallet store instead.
		if _, found, err := a.wallets.Get(ctx, c.OpenID, c.TenantID); err != nil {
			log.Printf("WARN c-end wallet lookup failed tenant=%s user=%s err=%v",
				c.TenantID, c.OpenID, err)
		} else if !found {
			w := storage.Wallet{UserID: c.OpenID, TenantID: c.TenantID,
				Principal: money.Zero(), Bonus: money.Zero()}
			if err := a.wallets.Save(ctx, w); err != nil {
				log.Printf("WARN c-end wallet create failed tenant=%s user=%s err=%v",
					c.TenantID, c.OpenID, err)
			} else {
				walletCreated = true
			}
		}
	}
	if a.events == nil {
		return
	}
	now := time.Now()
	if isNew {
		a.writeEvent(ctx, CustomerEvent{
			TenantID: c.TenantID, OpenID: c.OpenID, CardNo: c.CardNo,
			Action: EventCustomerCreated, Actor: ActorWeChatOAuth, IP: ip,
			Detail:    "nickname=" + c.Nickname,
			CreatedAt: now,
		})
	}
	if walletCreated {
		a.writeEvent(ctx, CustomerEvent{
			TenantID: c.TenantID, OpenID: c.OpenID, CardNo: c.CardNo,
			Action: EventWalletCreated, Actor: ActorWeChatOAuth, IP: ip,
			Detail:    "kind=empty",
			CreatedAt: now,
		})
	}
}

func (a *API) writeEvent(ctx context.Context, e CustomerEvent) {
	if e.ID == "" {
		e.ID = "AE" + newTraceID()
	}
	if err := a.events.WriteEvent(ctx, e); err != nil {
		log.Printf("WARN c-end audit write failed tenant=%s action=%s user=%s err=%v",
			e.TenantID, e.Action, e.OpenID, err)
	}
}

// clientIP prefers the left-most X-Forwarded-For hop (the reverse proxy sets it)
// and falls back to the socket address.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
			return first
		}
	}
	if xr := strings.TrimSpace(r.Header.Get("X-Real-Ip")); xr != "" {
		return xr
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
