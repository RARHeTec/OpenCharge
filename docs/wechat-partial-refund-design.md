# 微信支付部分退款设计（对齐方案 B 风控规则）

> 状态：**已按决策实现**（2026-12-11）。原记录日期：2026-12-10。
> 适用范围：OpenCharge。参考输入：`~/Downloads/ai_b.md`（方案 B 执行手册 Step 6）。
>
> **拍板结论（2026-12-10）**：`Q1A`（微信=钱包充值渠道）、`Q2按推荐`（分口径权威、跨边界只换算一次）、`Q3A`（先做异常单 `refund` 决策）、`Q4每租户`（商户号按租户独立、凭证 env 注入）。第 11 节的 Step 1–5 已落地，Step 6 真实商户沙箱联调待凭证。见文末「14. 实现记录」。

---

## 0. 结论先行

方案 B 的退款风控（事务行锁 + 累计校验 + 唯一单号 + 回调幂等）可以整体移植，但它的**前提是有一笔「原微信支付单」**。我们仓库现在是**后付费扣钱包**，`SettlementService.Settle` 直接 `WalletStore.Debit`，全程没有 payment 实体。

所以第一件事不是写退款代码，而是拍板：**微信支付接在资金链的哪个位置**。位置定了，风控才有锁的对象。

---

## 1. 现状盘点（已核对代码，非推测）

| 事实 | 证据 |
|---|---|
| 金额是 `money.Money`，int64 scale=4（1 元 = 10000 units），`ToCents()` half-up 到分 | `charging-common/money/money.go` |
| 结算是后付费：0x3B 账单 → 平台重算 → 直接扣 `Wallet.Principal` | `module-order-billing/settlement_service.go:120-217` |
| 扣款幂等靠 `applied_debit` 表，键为 `transactionId` | `storage/postgres.go:249-277`、`init.sql` |
| 异常单人工处置三选一：`platform` / `pile` / `custom`，都是**扣款方向** | `module-order-billing/resolve_service.go` |
| 库是 PostgreSQL（GORM），`FOR UPDATE` 可用 | `storage/postgres.go` |
| admin API 有 API Key 鉴权 + 租户从凭证解析，无 key 401、跨租户 403 | `module-admin/auth.go` |
| 仓库中**没有** wechat / wxpay / jsapi / refund 的实现代码 | 全文检索，仅文档提及 |
| 订单有不可变电价快照 `tariff_version_id`，历史回溯已验证 | `storage/models.go:23-41` |

---

## 2. 与方案 B 的差距

| 维度 | 方案 B | OpenCharge 现状 | 影响 |
|---|---|---|---|
| 资金模型 | 微信 JSAPI 预充值 + 部分退款 | 后付费钱包，无支付单 | **缺支付单实体，退款无从挂靠** |
| 金额类型 | `shopspring/decimal` → 落库转分 int64 | 自研 `money.Money` scale=4 | 需定义跨边界换算规则 |
| 数据库 | MySQL 8.0 | PostgreSQL | `FOR UPDATE` 语法一致，GORM 写法适配 |
| 退款风控 | `FOR UPDATE` + 累计校验 + `out_refund_no` | 无 | 本次要新增 |
| 租户 | 单商户 | 多租户，商户号应随租户隔离 | 退款要带 tenant 与商户配置 |
| 双枪 | 双枪模式二，一枪失败退其份额 | 单枪为主，并充未做 | 「部分退款」的业务触发点不同 |

**关键洞察**：方案 B 的「部分退款」主要服务于双枪预充值分账（一枪失败退它那份）。我们单枪后付费没有这个场景，因此必须先明确退款来源，否则会做出一套没有触发条件的空壳。

---

## 3. 待拍板决策点

### Q1：微信支付接在哪？（决定一切）

| 选项 | 说明 | 取舍 |
|---|---|---|
| **A. 微信 = 钱包充值渠道（推荐）** | 用户微信充值到钱包 → 充电仍按现有后付费扣钱包 → 退款 = 原路退回某笔充值 | 改动最小，不破坏已跑通的结算闭环；「部分退款」= 退一笔充值的部分金额 |
| B. 引入预支付订单（方案 B 原味） | 下单即微信支付一笔预授权金额 → 充电结束按实际消费部分退款 | 业务最贴近方案 B，但要新增下单/预授权/回调推进状态机，工作量大，且 C 端尚未接入微信支付 |
| C. 双轨并存 | A 用于日常，B 预留给双枪/并充 | 最灵活但接口和数据模型都要设计两套 |

**推荐 A**：先把风控闭环跑通；B 作为 Q1 的后续演进，接口上预留 `payment.source` 字段即可。

### Q2：金额口径以谁为准？（最容易埋 bug 的地方）

- 微信 API 只认**分**（int64）。
- 我们内部 `money.Money` 是 scale=4，`ToCents()` 是 half-up。
- **推荐**：支付单/退款单一经创建，权威金额就是 `int64` 分（`amount_cents` / `refunded_cents`）；内部结算继续用 `money.Money`，**只在跨边界那一刻调用一次 `ToCents()`**，不反复换算。
- **风控闸门必须在分口径做**：`refunded_cents + amount_cents <= amount_cents(payment)`。若在 scale=4 口径校验，可能出现「4 位小数刚好不超、但转成分后超 1 分」的越界。

### Q3：退款入口在哪？

| 选项 | 说明 |
|---|---|
| **A. 复用异常单处置（推荐先做）** | 在 `ResolveException` 增加一个决策 `refund`：校验该订单有关联支付单 → 原路退款；无支付单则拒绝 |
| B. 独立退款 API | `POST /api/admin/payments/{id}/refund`，运营手动发起，不依赖异常单 |
| C. C 端自助退款 | 用户 H5 申请，风险最高，最后做 |

**推荐 A + 预留 B 的接口**：A 复用了现有的鉴权、审计、幂等链路，改动收敛。

### Q4：多租户商户号怎么来？

- 每租户一个微信商户配置（`mch_id` + 证书/密钥），存 `payment_merchant` 表或配置中心。
- 退款请求必须带 `tenantId`，从 API Key 解析，**不信任请求体**；支付单归属租户与凭证不符 → 403。
- 微信回调 URL 不带 API Key，靠**平台证书验签**确认来源。

### Q5：回调一致性策略

- 微信退款是异步最终一致：发起成功 ≠ 退款成功。
- 流水状态单调流转：`pending → success | failed`，`failed` 可重试，`success` 不可回退。
- 回调按 `out_refund_no` 幂等更新，重复/乱序回调不得重复入账。

---

## 4. 目标架构（推荐方案 A 的资金链）

```
微信支付 → 支付单 payment(paid) → 钱包 Principal 增加 → 充电结算扣钱包（现有闭环不变）
                                                    ↓
异常单/退款申请 → RefundService → 支付单行锁 → 风控闸门 → 退款流水(pending) → 微信原路退款 → 回调幂等入账
```

要点：**退款不反向修改充电订单金额**（订单是已结算事实），只冲销支付单的已退额度并记独立流水。账面上「消费 + 退款」两笔并存，符合财务口径。

---

## 5. 数据模型（PostgreSQL / GORM）

新增三张表。金额列统一 `BIGINT`（单位：分），时间列沿用现有 `BIGINT` 毫秒风格。

```sql
-- 支付单：一笔微信支付/充值
CREATE TABLE IF NOT EXISTS payment (
  id                TEXT PRIMARY KEY,
  tenant_id         TEXT NOT NULL,
  user_id           TEXT NOT NULL,
  out_trade_no      TEXT NOT NULL,          -- 商户订单号
  wx_transaction_id TEXT,                   -- 微信支付单号
  merchant_id       TEXT NOT NULL,          -- 商户号，随租户配置
  source            TEXT NOT NULL DEFAULT 'wallet_topup', -- wallet_topup | prepay(预留)
  amount_cents      BIGINT NOT NULL CHECK (amount_cents > 0),
  refunded_cents    BIGINT NOT NULL DEFAULT 0 CHECK (refunded_cents >= 0),
  status            TEXT NOT NULL,          -- paid | partial_refunded | refunded
  created_at        BIGINT NOT NULL,
  paid_at           BIGINT,
  CONSTRAINT uq_payment_trade UNIQUE (tenant_id, out_trade_no),
  CONSTRAINT ck_payment_refund_le CHECK (refunded_cents <= amount_cents)
);

-- 退款流水：每次退款申请一行
CREATE TABLE IF NOT EXISTS payment_refund (
  id             TEXT PRIMARY KEY,
  tenant_id      TEXT NOT NULL,
  payment_id     TEXT NOT NULL REFERENCES payment(id),
  order_id       TEXT,                      -- 关联充电订单（可空，纯充值退款为空）
  out_refund_no  TEXT NOT NULL UNIQUE,      -- 幂等键，服务端生成
  wx_refund_id   TEXT,
  amount_cents   BIGINT NOT NULL CHECK (amount_cents > 0),
  status         TEXT NOT NULL,             -- pending | success | failed
  reason         TEXT NOT NULL,             -- exception_resolve | manual | ...
  operator       TEXT,
  trace_id       TEXT,
  created_at     BIGINT NOT NULL,
  notified_at    BIGINT
);
CREATE INDEX IF NOT EXISTS idx_refund_payment ON payment_refund(payment_id);

-- 退款幂等：与 applied_debit 对称，按 out_refund_no 去重
CREATE TABLE IF NOT EXISTS applied_refund (
  out_refund_no TEXT PRIMARY KEY,
  tenant_id     TEXT NOT NULL,
  created_at    BIGINT NOT NULL
);
```

`Order` 增加可选字段 `PaymentID TEXT`（关联支付单），用于异常单退款时定位原支付；为空表示后付费/钱包直扣，不可退款。

---

## 6. 风控四道闸（方案 B 铁律的落地）

### 闸 1：禁浮点
- 支付/退款金额全程 `int64` 分；内部金额用 `money.Money`，不引入 `float64`，不引 `shopspring/decimal`（保持零依赖策略）。
- 拒绝任何来自请求体的浮点金额；API 只接受字符串金额，用 `money.ParseYuan` 或整分解析。

### 闸 2：事务 + 行锁
```go
err := db.Transaction(func(tx *gorm.DB) error {
    var p paymentRow
    // FOR UPDATE 锁住支付单，串行化同一笔支付的并发退款
    if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
        Where("id = ? AND tenant_id = ?", paymentID, tenantID).
        First(&p).Error; err != nil {
        return err
    }
    // ... 闸 3、闸 4 均在此事务内
    return nil
})
```
- 锁粒度：**支付单行**，不用表锁。
- 加锁顺序统一按 `payment.id`，多笔退款涉及多单时避免死锁。
- 事务内不做微信 HTTP 调用（见闸 4）。

### 闸 3：累计校验（核心）
```go
refundable := p.AmountCents - p.RefundedCents
if amountCents <= 0 || amountCents > refundable {
    return ErrRefundAmountInvalid  // 不写流水、不调微信
}
```
- 校验通过后立即在事务内 `UPDATE payment SET refunded_cents = refunded_cents + ? WHERE id = ?`。
- 数据库 CHECK 约束 `refunded_cents <= amount_cents` 作为最后防线。

### 闸 4：幂等 + 先记账后调用
1. 服务端生成 `out_refund_no`（不信任客户端），插入 `applied_refund`；唯一键冲突 → 直接返回已有结果，不重复调微信。
2. 在同一事务写 `payment_refund(status=pending)`。
3. **事务提交后**才调微信退款 API——避免长事务持锁等网络。
4. 微信回调按 `out_refund_no` 幂等更新 `pending → success/failed`；重复回调忽略。
5. 调用超时/失败：流水保持 `pending` 或置 `failed`，由补偿任务按 `out_refund_no` 向微信查单，不盲目重试发起新退款。

---

## 7. 状态机

**支付单**：`paid → partial_refunded → refunded`（全额退完为终态；`refunded` 不可再退）

**退款流水**：

```
        发起
         ↓
     pending ──回调成功──→ success（终态）
         │
         └──回调失败/超时──→ failed ──人工/补偿重试──→ pending
```

不变式：
- `sum(success 流水.amount_cents) == payment.refunded_cents`（对账恒等式）
- 状态只能前进或 `failed → pending` 重试，不能 `success → 任何`

---

## 8. API 与回调

| 方法 | 路径 | 说明 | 鉴权 |
|---|---|---|---|
| GET | `/api/admin/payments/{id}` | 支付单详情 + 退款流水 | API Key + 租户 |
| POST | `/api/admin/payments/{id}/refund` | 发起退款 `{amount, reason, operator}` | API Key + 租户 |
| GET | `/api/admin/payments` | 支付单列表（按租户） | API Key + 租户 |
| POST | `/api/pay/wechat/refund-notify` | 微信退款回调 | **平台证书验签**（无 API Key） |
| POST | `/api/admin/exceptions/resolve` | 扩展 `decision=refund` | API Key + 租户 |

错误码约定：
- `400` 金额非法 / 超可退额 / 订单无关联支付单
- `403` 跨租户
- `409` 重复 `out_refund_no`（返回已有流水，非错误失败）
- `502` 微信通道不可用（流水保持 pending，可补偿）

---

## 9. 与现有结算引擎的衔接

- 不把退款塞进 `Settle` 或 `ResolveException` 的扣款逻辑里——退款是**反向资金流**，职责不同。
- 新增 `payment.RefundService`（独立 service），`ResolveException` 在 `decision=refund` 时委托给它：
  1. 查订单 → 取 `PaymentID`；为空则拒绝（后付费订单无原路可退）。
  2. 调 `RefundService.Refund(ctx, paymentID, amount, reason, operator)`。
  3. 成功后写 `billing_audit`（`rule=manual_refund`），标记异常单已处理。
- 退款**不修改** `Order.ChargeAmount` / `State`——订单结算事实保留。

---

## 10. 测试计划（验收标准）

| 层级 | 用例 | 预期 |
|---|---|---|
| 单测 | `ToCents()` 边界（0.0001/0.0050/0.9999） | half-up 精确，无浮点 |
| 单测 | 累计校验：已退 60、本次 40、原 100 | 通过；本次 41 → 拒绝 |
| 并发 | 同一支付单 2 笔并发各退 60（原 100） | 仅一笔成功，另一笔拒绝，累计 ≤ 100 |
| 幂等 | 同 `out_refund_no` 重复请求 10 次 | 微信调用 1 次，流水 1 条 |
| 回调 | 同一回调重复投递、乱序投递 | 入账一次，状态不回退 |
| 租户 | 用 T1 的 key 退 T2 的支付单 | 403 |
| 端到端 | 微信充值 100 → 充电消费 30 → 退 70 → 再退 1 | 第二笔拒绝；对账恒等式成立 |

并发用例必须用真实 PostgreSQL（内存实现无法验证行锁），可复用现有 Docker 测试库。

---

## 11. 分步落地清单（每步验收后再下一步）

1. **Step 1** 数据模型：三张表 + `Order.PaymentID` + GORM row/adapter，迁移脚本可跑。验收：DDL 在 PG 零报错。
2. **Step 2** `money` 边界：确认 `ToCents()` 语义，补分口径解析与边界单测。验收：单测全绿。
3. **Step 3** `RefundService` 四道闸：行锁、累计校验、幂等表、先记账后调用（微信通道先用 mock）。验收：第 10 节单测/并发/幂等全过。
4. **Step 4** 回调 + 补偿：验签、幂等更新、查单补偿任务。验收：重复/乱序回调不重复入账。
5. **Step 5** admin API + 异常单 `refund` 决策 + 前端入口。验收：端到端用例通过。
6. **Step 6** 真实微信商户沙箱联调 + 对账报表。验收：沙箱退款闭环。

---

## 12. 风险与未决

- **异步窗口**：`pending` 期间用户已看到「退款中」，实际到账取决于微信；前端文案需说明。
- **微信手续费**：退款金额口径应以**实收金额**为准，商户手续费退还规则按微信文档处理，草案未展开。
- **原路限制**：微信退款只能退回原支付账户，不支持退到钱包余额；若用户充值后已消费部分，退款额度以支付单剩余可退额为准，与钱包余额无强一致约束（需在产品上说明）。
- **商户配置**：多租户商户号/证书的存储与轮换未设计，Step 5 前需定。
- **C 端微信支付接入不在本草案范围**（Q1 选 A 时，支付入口仍需单独做）。
- **0x12 定时召唤**仍是待办，与本草案无依赖。

---

## 13. 需要你拍板

1. **Q1**：A（微信=钱包充值渠道，推荐）/ B（预支付订单）/ C（双轨并存）
2. **Q2**：确认「支付单以分为权威口径，跨边界只换算一次」（推荐）
3. **Q3**：先做异常单 `refund` 决策（推荐）/ 直接做独立退款 API
4. **Q4**：商户号是每租户独立，还是平台统一商户 + 分账？（影响 `payment.merchant_id` 与数据模型）

回复选项字母即可，例如 `go A A A 独立`；确认后按第 11 节 Step 1 开工。

---

## 14. 实现记录（2026-12-11）

按 Q1A / Q2 / Q3A / Q4每租户 落地，保持原有 dev payToken 流程不受影响。

**代码位置**
- 协议层 `charging-common/wechatpay/`：纯标准库实现 API v3 请求签名（RSA-SHA256）、回调验签、AES-256-GCM 资源解密、Native 下单、退款、退款查单。零第三方依赖。
- 退款域 `charging-core-service/module-payment-clearing/refund/`：`Payment`/`Refund` 模型、四道闸 `Service`、`MemoryStore`（单测）与 `PGStore`（`SELECT ... FOR UPDATE` 行锁）。
- 支付编排 `charging-core-service/module-payment-clearing/`：`Channel`（每租户商户、下单、退款、回调验签解密）、`MerchantRegistry`（从 `OC_WX_MERCHANTS` env 加载）、`AdminAdapter`（对接 admin 中性端口）、`PaidHook`/`RefundHook` 回调。
- admin：`/api/admin/payments`、`/api/admin/payments/{id}`、`/api/admin/refunds`；`POST /api/admin/exceptions/resolve` 新增 `decision=refund`。
- C 端：`POST /api/c/recharge` 在配置商户时返回 `codeUrl`（真实二维码），未配置时仍返回 dev `payToken`；回调 `/api/pay/wechat/notify` 与 `/api/pay/wechat/refund-notify` 无 API Key，靠平台证书验签。

**四道闸落点**
1. 禁浮点：支付/退款金额全程 `int64` 分；admin 收元字符串，`ParseYuan → ToCents()` 一次，且用 `FromCents(cents)==amount` 拒绝非整分输入。
2. 行锁：`PGStore.ReserveRefund` 在一个事务内 `FOR UPDATE` 锁 payment 行，做累计校验、累加 `refunded_cents`、插 pending 流水与 `applied_refund` 幂等键。
3. 累计校验：`refunded + amount <= total`，数据库 CHECK 兜底；超额返回 `ErrExceedsRefundable`/`ErrPaymentRefunded`，不写流水、不调微信。
4. 先记账后调用：事务提交后才调微信退款；同 `out_refund_no` 重放直接返回已有流水；回调按 `out_refund_no` 幂等更新，状态单调（success 终态）。

**租户隔离**：商户按租户从 env 注入，退款网关用请求租户的商户号；admin 写路径 `resolveTenant` 拒绝跨租户；回调从平台证书 serial 反查租户，不信任请求体。

**验证结果**
- 单测：wechatpay 签名/验签/AES-GCM 解密；refund 累计校验、并发（8 并发各退 60 仅 1 成功）、回调幂等与状态单调、租户隔离、网关失败留 pending；admin 退款端点整分校验。四模块 `go test` / `go vet` 全绿。
- 端到端（带 PG 测试网关）：支付单落库 → 退款 30.00 成功预留（网关失败仍先记账，`payment.refunded_cents=3000`、`payment_refund=pending`、`applied_refund` 占位）→ 退 80.00 被拒（超可退）→ 退 70.00 通过风控并转 `refunded` → 跨租户 403 → 非整分金额 400 → 未授权回调返回 FAIL/400（不再被 admin 鉴权拦截）。

**待办（需外部条件）**
- Step 6 真实商户沙箱联调：需注入 `OC_WX_MERCHANTS`（mchId、商户私钥、APIv3 key、平台证书 DER）并配置 `-notify-url`；当前 dev 模式无商户，退款会预留额度但网关调用失败、流水保持 pending，需补偿任务按 `out_refund_no` 查单。
- 补偿任务（pending 流水定时向微信查单）与平台证书轮换未实现。
- 历史异常单的 `decision=refund` 依赖该用户有可退的微信支付单；纯钱包充值的订单会返回 `payment not found`，需人工改用 platform/pile/custom。
