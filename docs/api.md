# API 与事件约定

## HTTP

- 网关健康：`GET /healthz`
- 核心服务健康：`GET /healthz`
- 租户白标配置：`GET /api/tenant/config?appId=...` 或 `?domain=...`

所有请求头携带 `X-Trace-Id`（缺失则网关注入）。响应统一为 `{code, message, data, traceId}`。

## Kafka Topic

| Topic | 用途 | 分区键 |
|---|---|---|
| `charging.telemetry.metervalues.v1` | MeterValues 批量遥测 | deviceId |
| `charging.state.events.v1` | 插枪/启动/停机/结算 | `{deviceId}:{gunNo}` |
| `charging.commands.v1` | 下行指令 | deviceId |

**快慢隔离**：遥测积压不得阻塞结算。遥测 batch 写入 TDengine，状态事件同步驱动订单状态机。

## 金额表示

全链路 `int64`，1 单位 = 0.0001 元（scale=4）。JSON 序列化为字符串（如 `"0.6234"`）避免 JS 精度丢失。仅在**边界层**（API 出参、结算落库、对账单）格式化到 2 位小数，half-up 舍入。

## 枪头锁

启动前必须持有 `lock:connector:{deviceId}:{gunNo}`，TTL 建议 30s，token 用 TraceId，释放走 Lua CAS 防止误删他人锁。


## C 端扫码充电 API（/api/c/）

与 admin API 共用监听器，但**不使用** `X-API-Key`：先 `POST /api/c/auth/wechat` 拿 HMAC bearer token，租户在授权时封进 token。错误响应为 `{ok:false, code, error}`。

| 方法 | 路径 | 用途 |
|---|---|---|
| POST | `/api/c/auth/wechat` | code 换 openid，首登自动建卡号 |
| GET | `/api/c/connector?deviceId=&gunNo=` | 扫码查枪态，返回 `stage`/`plugged`/`canStart` |
| GET/PUT | `/api/c/user/settings` | 卡号、余额、`cardStartEnabled` |
| POST | `/api/c/recharge` | 创建充值意图（10–500 元），返回 `payToken` |
| POST | `/api/c/recharge/notify` | 回调幂等入账（dev 模式凭 `payToken`） |
| POST | `/api/c/charge/start` | 校验 → 加锁 → 下发 0x34 |

`stage` 取值：`auth` / `unplug` / `plugged` / `paying` / `ready` / `starting` / `charging` / `invalid`。H5 跨域已放行 `Authorization`。

## 微信支付与退款 API（Q1A/Q2/Q3A/Q4）

**C 端充值**：`POST /api/c/recharge` 在未配置商户时返回 `{payMode:"dev", payToken}`；配置 `OC_WX_MERCHANTS` 后返回 `{payMode:"wechat", codeUrl, amountCents}`，前端用 `codeUrl` 生成二维码。金额跨边界只 `ToCents()` 一次。

**微信回调（无 API Key，平台证书验签）**：
| 方法 | 路径 | 用途 |
|---|---|---|
| POST | `/api/pay/wechat/notify` | 支付成功通知：验签→解密→标记订单 paid→入账钱包→记 payment |
| POST | `/api/pay/wechat/refund-notify` | 退款结果通知：验签→解密→按 out_refund_no 幂等更新流水 |

回调头 `Wechatpay-Serial/Timestamp/Nonce/Signature`，body 为 API v3 加密资源；验签失败返回 `{"code":"FAIL"}` 400。

**Admin 退款（X-API-Key，租户从凭证解析）**：
| 方法 | 路径 | 用途 |
|---|---|---|
| GET | `/api/admin/payments?tenantId=` | 支付单列表 |
| GET | `/api/admin/payments/{id}` | 支付单的退款流水 |
| POST | `/api/admin/refunds` | 发起退款 `{paymentId, amount, reason, operator, orderId?}` |
| POST | `/api/admin/exceptions/resolve` | `decision=refund` 委托退款服务，不再扣钱包 |

`amount` 必须是精确整分字符串（如 `30.00`），`1.2345` 会被拒。超可退额返回 400，跨租户 403。

**配置**：env `OC_WX_MERCHANTS` 为 JSON（`{tenantId:{mchId,serialNo,privateKeyPem,apiV3Key,platformCertDer}}`），flag `-notify-url` 为回调公网基址。未配置则保持 dev 模式。

## 0x12 定时召唤

网关 flag `-poll-interval`（如 `30s`），**默认 0=关闭**。开启后按间隔对每台在线桩的每把枪下发 0x12，桩回 0x13 走既有 MeterValues 状态通道。真实桩是否支持 0x12/0x13 需现场确认后再开；虚拟桩已支持。
