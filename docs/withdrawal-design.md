# 余额提现设计（C 端提现 + 管理端审核 + 微信原路退回）

状态：**五步全部落地**（2026-12-11）。Q1 原路退回 / Q2 充电中拒绝 / Q3 总开关默认开 / Q4 赠送与无原单不可提 / Q5 手续费 0 / Q6 充电会话落库（hold），均按推荐实现。见文末「十六、实现记录」。

## 一、结论先行

| 问题 | 结论 |
|---|---|
| 提现走什么通道 | **原路退回**（微信支付 V3 退款），复用现有 `module-payment-clearing/refund`；不用「商家转账到零钱」 |
| 已发给桩的钱怎么防被提走 | 新增**充电占用（hold）**：`可提现 = 本金 − Σhold − 提现冻结 − 赠送余额` |
| hold 取多少 | **最近一次下发给桩的余额**（启动时 = 当时本金，充电中充值后 = 推送的新余额） |
| 充电中能提现吗 | 当前实现下天然为 0（下发的是全部余额），同时**显式拒绝**并提示"请先结束充电" |
| 审核开关 | 租户级总开关 + 自动放行阈值；开启时走 `pending_review`，关闭时直接进入退款 |
| 资金一致性 | 提现单、退款分配、hold 全部落库；退款幂等靠 `out_refund_no`，钱不会重复出 |

## 二、现状盘点（已有什么，不用重造）

| 能力 | 位置 | 现状 |
|---|---|---|
| 钱包（本金/赠送） | `storage.Wallet` + `wallet` 表 | `principal`、`bonus`，`Debit/Credit` 均按 txnID 幂等 |
| 充值单 | `c_recharge_order` | `id`=RC…，`amount`、`status`、`paid_at` |
| 支付单登记（可退款） | `Channel.RecordPaidPayment` | 充值成功即写 `refund.Payment{ID: RC…, Source: "wallet_topup"}` |
| 退款域 | `module-payment-clearing/refund` | 行锁 + 累计上限 + 先记账后调用 + 回调幂等（`ReserveRefund`） |
| 微信退款 API | `wechatpay.Client.Refund/QueryRefund` | 已实现，回调处理已在 `notify.go` 挂好 |
| 管理端退款接口 | `module-admin/refund_handler.go` | `/api/admin/payments`、`/api/admin/refunds` 已有 |
| 充电会话跟踪 | `module-c/balance_push.go` | 内存 map，网关重启即丢（本次要用持久化 hold 取代） |
| 管理端 UI | `admin/src/App.vue` | tab 式单页，加 tab 即可 |

缺口：提现单模型、hold 持久化、可提现计算、审核流程、租户设置、H5 提现入口。

## 三、风险模型（为什么必须冻结）

一笔钱在同一时刻可能被三处认领：

```
钱包 principal  →  已通过 0x34 / 0x42 授权给桩的额度（桩可花）
                →  用户正在申请提现的金额
                →  赠送余额（不可提）
```

最坏路径：启动时下发余额 100 元 → 桩以此为止损上限 → 用户立刻提走 100 元 → 桩充 100 元 → 结算 `Debit` 时钱包只剩 0 → **负余额 / 坏账**。

行业三种解法：

| 方案 | 做法 | 优点 | 代价 |
|---|---|---|---|
| A 充电中禁止提现 | 有进行中订单直接拒 | 零风险、实现最简 | 用户在充值时想提现被挡，体验差 |
| B 预授权冻结 | 启动时冻结预计消费额，剩余可提 | 主流做法，体验好 | 需改成"下发固定额度"而非全部余额；降额要下发更低上限，可能触发停机 |
| C 实时动态冻结 | 按已消费电量动态调整冻结 | 资金利用率最高 | 依赖高频遥测，并发与精度复杂，易出错 |

**本方案取 A+B 的合体，且不改变现有下发行为**：把"已下发给桩的额度"如实记为 hold，可提现自动扣掉它。当前下发的是全部余额，所以充电中可提现=0（等价于 A）；将来若改成"下发固定 50 元额度"，无需改提现逻辑，多余部分自动可提（升级为 B）。

## 四、资金口径（唯一算法）

```
hold(user)          = Σ 该用户所有活跃会话下发给桩的余额    ← 新表 c_wallet_hold
withdraw_frozen     = Σ 该用户 pending_review/approved/refunding 提现单金额  ← wallet 冗余列，事务内维护
available           = principal − hold − withdraw_frozen      （不小于 0 才可提现）
refundable          = Σ 每笔已支付充值单 (amount − 已退)      ← 微信侧硬约束
withdrawable        = min(available, refundable)
```

- 赠送余额 `bonus` **不参与提现**（行业惯例：充值送的不退）。
- `refundable` 是微信的硬限制：钱包里可能有"很久以前充的、已过退款时效"的钱，或"管理员手工加的钱"，这部分平台能扣但微信退不了 → 必须先按 `refundable` 封顶，否则会出现"钱包扣了、钱退不出去"。

## 五、充电占用 hold 的生命周期

| 时机 | 动作 |
|---|---|
| `POST /api/c/charge/start` 成功后 | upsert hold：`(tenant, open_id, device, gun) → cents = 本次下发额` |
| 充值到账推送 0x42 成功后 | 更新同一条 hold 的 cents = 新下发额 |
| 枪变 idle / faulted / offline | 释放 hold（Sweeper 每 30s 扫一次，读 `state.Store`） |
| hold 超过 12h | 强制释放（与现有 `chargeStaleAfter` 一致） |
| 网关重启 | 不影响：hold 在 PG 里，Sweeper 起来后按枪状态回收 |

Sweeper 放在 `module-c`，与 API 同生命周期（`go a.sweepHolds(ctx)`），无需网关改动。这把原来内存里的 `activeCharge` 也顺手持久化了——顺带修掉"网关重启后充值不再下发"的已知缺陷（可选，见 Q6）。

## 六、提现单状态机

```
                    ┌──────────── 拒绝（解冻）
                    │
created ──┬─> pending_review ──┬─> approved ──> refunding ──┬─> succeeded（终态）
          │                    └─> rejected（解冻，终态）    └─> failed（解冻，可重试/终态）
          └─> approved（开关关闭或低于自动阈值，跳过人工）
                     ↑
              canceled（仅 pending_review 可撤，解冻）
```

| 状态 | 资金状态 | 谁推动 |
|---|---|---|
| `pending_review` | 已冻结 | 用户提交 |
| `approved` | 已冻结 | 管理员通过 / 规则自动 |
| `refunding` | 已冻结，退款进行中 | 系统 |
| `succeeded` | 扣减本金、解除冻结 | 退款回调 / 查单 |
| `rejected` / `canceled` / `failed` | 解冻回本金 | 管理员 / 用户 / 补偿 |

关键约束：`pending_review → approved` 用 CAS（带 version 或 `WHERE status='pending_review'`），两个管理员同时点是只有一个生效，避免双倍退款。

## 七、审核开关与规则（租户级）

新增 `tenant_setting` 表（`tenant_id + key + value`，JSON 文本），提现相关键：

| 键 | 类型 | 建议默认 | 作用 |
|---|---|---|---|
| `withdraw.reviewEnabled` | bool | **true** | 总开关：是否人工审核 |
| `withdraw.autoApproveBelow` | 分 | 0 | 低于此额自动放行（开关开启时仍生效，提升体验） |
| `withdraw.dailyLimit` | 分 | 50000（500 元） | 单用户单日累计上限 |
| `withdraw.dailyMaxCount` | 次 | 3 | 单用户单日次数上限 |
| `withdraw.minAmount` | 分 | 100（1 元） | 最低提现额 |
| `withdraw.feePermille` | ‰ | 0 | 手续费（0 表示不扣；微信退款本身不退商户手续费） |

判定顺序：金额合法 → 实名/账号状态 → 日限额 → 可提现额 → `reviewEnabled && amount >= autoApproveBelow` ? 人工 : 自动。

## 八、微信退款对接细节

一笔提现可能跨多笔充值（用户先充 10 再充 50，现在提 30），微信退款只能按 `out_trade_no` 单笔退，所以要拆：

```
按 paid_at 升序（FIFO）取可退余额，逐笔扣减：
  payment#1 余 10  → 退 10
  payment#2 余 50  → 退 20
  → 两条 c_withdraw_refund，out_refund_no = RW{提现单ID}-01 / -02
```

| 事项 | 处理 |
|---|---|
| 幂等 | `out_refund_no` 由提现单 ID + 序号确定性生成，重放返回原记录（`ReserveRefund` 已支持） |
| 单笔上限 | 该 payment 的 `amount − refunded`；累计不退爆 |
| 时效 | 微信退款一般支持一年内订单；超期的 payment 不计入 `refundable`，提现在发起前就会把它排除 |
| 到账时间 | 用户看到"微信支付退款"，零钱实时、银行卡 1–3 个工作日 → H5 文案必须写清 |
| 回调 | 复用 `/api/pay/wechat/refund-notify` → `refundSvc.OnNotify` → 回写提现单 |
| 回调丢失 | 补偿任务按 `out_refund_no` 主动 `QueryRefund`（与支付一样只认服务端结果） |
| 部分失败 | 已成功的仍算退；失败的那笔把提现单置 `failed` 并解冻**未退部分**（不是整单重退），避免多退 |
| 商户余额不足 | 退款会失败，需在管理端展示"微信商户余额不足"并提示充值 |

**术语澄清**：这是"余额原路退回"，不是"提现到零钱"。微信的「商家转账到零钱」是独立产品（需单独开通、实名、单笔限额、用户确认收款）。要真做转账需另立方案。

## 九、数据模型

```sql
-- 提现单
c_withdraw_order(
  id text pk,                 -- WD + 序列
  tenant_id text, open_id text, card_no text,
  amount numeric(18,4),       -- 申请金额
  fee numeric(18,4) default 0,
  net_amount numeric(18,4),   -- 实际退款金额 = amount - fee
  status text,                -- pending_review|approved|refunding|succeeded|rejected|canceled|failed
  reason text,                -- 用户填写/备注
  review_operator text, review_note text, reviewed_at timestamptz,
  created_at timestamptz, updated_at timestamptz, finished_at timestamptz
)

-- 每笔退款分配（一笔提现 → N 条）
c_withdraw_refund(
  id text pk, withdraw_id text, payment_id text, out_trade_no text,
  out_refund_no text unique, amount numeric(18,4),
  status text,                -- pending|success|failed
  wx_refund_id text, created_at timestamptz, notified_at timestamptz
)

-- 充电占用
c_wallet_hold(
  tenant_id text, open_id text, device_id text, gun_no int,
  card_no text, cents bigint, updated_at timestamptz,
  pk (tenant_id, open_id, device_id, gun_no)
)

alter table wallet add column withdraw_frozen numeric(18,4) not null default 0;
```

## 十、接口清单

C 端（`module-c`）：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/c/withdraw/config` | 可提现额、hold 明细、最低额、是否需审核、到账说明文案 |
| POST | `/api/c/withdraw` | 发起；body `{amount, reason}`；带锁 `lock:withdraw:{tenant}:{openid}` |
| GET | `/api/c/withdraw/list` | 我的提现记录（分页） |
| GET | `/api/c/withdraw/{id}` | 单笔状态（H5 轮询） |
| POST | `/api/c/withdraw/{id}/cancel` | 仅 `pending_review` 可撤 |

管理端（`module-admin`）：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/admin/withdraws?status=&keyword=` | 列表（含用户名/卡号/充值构成） |
| GET | `/api/admin/withdraws/{id}` | 详情：可退来源明细、退款分配、日志 |
| POST | `/api/admin/withdraws/{id}/approve` | 通过并触发退款 |
| POST | `/api/admin/withdraws/{id}/reject` | 拒绝并解冻（必填理由） |
| GET/PUT | `/api/admin/settings/withdraw` | 总开关与阈值 |

## 十一、H5 交互

- 余额卡右侧：`充值` / `提现`（余额可用额 >0 才显示提现）。
- 提现面板：可提现金额（大字）、说明"充电中 ¥X 已被本次充电占用，结束充电后可提"、到账时间提示、提交。
- 提交后三种文案：`待审核（预计 X 小时内处理）` / `退款处理中` / `已退回微信，1–3 个工作日到账`。
- 提现记录入口放在面板内（`查看记录`），列表展示金额/状态/时间。
- 充电中点提现：按钮禁用 + 明确文案，不静默失败。

## 十二、边界与异常

| 场景 | 行为 |
|---|---|
| 用户连续点提交 | 分布式锁 + 单用户进行中提现单唯一约束，第二单拒绝 |
| 管理员重复点通过 | CAS 状态推进，第二次返回 409，不重复退款 |
| 提现中充电 | hold 已计入 available，充电不受影响（钱还在钱包，只是冻结） |
| 充电中充值 | hold 随 0x42 上调，可提现额不虚高 |
| 结算扣款与提现并发 | 同一事务内先校验 available；扣款走 `Debit` 幂等，冲突则提现失败返回重试 |
| 退款失败（商户余额不足等） | `failed` + 解冻未退部分，管理端标红并提示原因 |
| 部分退款成功 | 只解冻失败部分，成功部分视为已出账 |
| 网关重启 | hold 在 PG，不受影响 |
| 老固件忽略 0x42 | 只影响下发，不影响提现口径（hold 仍按平台下发额记） |
| 已过退款时效的余额 | 不计入 refundable，H5 提示"该部分余额为历史充值，暂不支持退回"（Q4） |

## 十三、测试计划

- 单元：available 计算（hold/frozen/bonus 组合）、FIFO 分配、超额拒绝、开关判定顺序、状态机 CAS。
- 幂等：同一提现单重复 approve → 只产生一组退款；退款回调重放不重复扣。
- 集成：真实微信退款（小额 0.01/1 元，走 sandbox 商户）→ 回调 → 提现单 `succeeded` → 钱包本金减少。
- 手工：充电中提现被拒、结束充电后可提、审核开关开/关两种路径、管理端拒绝后余额恢复。

## 十四、决策点

| # | 问题 | 建议 |
|---|---|---|
| Q1 | 提现方式：原路退回 vs 商家转账到零钱 | **原路退回**（无需新开产品，已有代码） |
| Q2 | 充电中提现：直接拒绝 vs 允许提未占用部分 | **直接拒绝**（当前口径下可提额本就是 0） |
| Q3 | 审核总开关默认值 | **默认开启**（安全优先，管理员可关） |
| Q4 | 赠送余额、超期充值余额能否提现 | **都不能**（`bonus` 排除；超期只在 H5 提示原因） |
| Q5 | 手续费 | **0**（保留字段，先不收） |
| Q6 | 是否顺手把 `activeCharge` 内存跟踪一起落库（修"网关重启后充值不下发"） | **是**，同一张 hold 表，顺手解决 |

## 十五、实施顺序

1. **地基**：表结构 + `tenant_setting` + wallet.frozen 列 + hold 写入/释放 Sweeper（此时无 UI，行为不变）
2. **C 端**：可提现额计算 + 发起/查询/撤销 + H5 面板
3. **审核**：管理端列表/通过/拒绝 + 开关设置页
4. **退款**：FIFO 分配 + 真实退款调用 + 回调/补偿 + 对账
5. 文档与测试补齐

每步可独立上线，第 2 步之前提现不会真正动钱（只有冻结），第 4 步才出账。

---

## 十六、实现记录（2026-12-11）

### 五步落地清单

| 步 | 内容 | 代码落点 |
|---|---|---|
| 1 地基 | `c_wallet_hold` / `c_withdraw_order` / `tenant_setting` 三表 + PG/内存实现；hold 落库替代内存 `activeCharge`，Sweeper 按 idle/faulted 或 12h 过期释放 | `module-c/hold.go`、`withdraw_pg.go`、`withdraw_memory.go` |
| 2 C 端 | `Quote`（本金−hold−冻结，按每笔可退额封顶）+ 发起/查询/撤销 + H5 提现面板 | `module-c/withdraw_service.go`、`withdraw_handler.go`、`uni-app/index.vue` |
| 3 审核 | 管理端列表/详情/通过/拒绝/开关 + 前端提现审核页 | `module-admin/withdraw_handler.go`、`module-c/admin_withdraw.go` |
| 4 退款 | 审核二次校验 + FIFO 原路退款 + 回调结算 + 查单补偿 | `module-c/withdraw_payout.go`、网关 `withdraw_adapter.go` |
| 5 文档测试 | 单测 + PG 集成测试 + 本文档 | `withdraw_payout_test.go`、`pg_withdraw_integration_test.go` |

### 第 4 步三个安全闸门（重点）

1. **审核二次校验（`recheckSafety`）**：提现单提交时余额是安全的，但操作员点「通过」之前用户可能已经开始充电。Approve 前重新算 `Quote`：
   - 有新 hold → 拒绝（这正是"钱已下发给桩又被提走"的事故场景）；
   - 可用余额或非本单冻结额变化导致不够 → 拒绝；
   - 原支付单可退额度被并发退款吃掉 → 拒绝。
   拒绝时状态保持 `pending_review`，供操作员驳回或请用户撤销。错误类型 `WithdrawUnsafeError` 带中文原因，直接展示给管理员。

2. **FIFO 原路退款（`FifoPayout`）**：按 `PaidAt` 从旧到新拆分 `NetAmount`，每笔走 `refund.Service.Refund` 的四道闸（行锁 + 累计校验 + `out_refund_no` 幂等 + 先记账后调用）。提现单号写入退款流水 `order_id`，使回执能反查。网关调用失败但已预留（`OutRefundNo` 非空）视为已发出，留给补偿查单；一笔都预留不了才回退到 `approved` 供人工重试。

3. **回调结算 + 补偿（`SettleFromRefund` / `StartRefundCompensator`）**：微信退款回调或补偿查单后，重新汇总该提现单的所有退款分片：
   - 全部 success → `succeeded`，按提现单号作幂等键扣减钱包本金（重复回执不会二次扣款），并释放残留 hold；
   - 任一 failed → `failed`，不扣钱、冻结自动释放；
   - 否则停在 `refunding`。补偿器每分钟扫描超过 10 分钟的 `refunding` 单，按 `out_refund_no` 向微信查单，调用**与真实回调同一个** `OnNotify` 幂等入口。

### 接线与默认行为

- Payout / Stream / 补偿器仅在配置了微信商户（`OC_WX_MERCHANTS`）时注入；dev 模式无商户，审核通过只冻结、不出账，与前三步的安全默认一致。
- 退款回调无 API Key，靠平台证书/公钥验签；回调从退款流水反查 `WD...` 开头的 `order_id` 触发结算。
- 手续费默认 0；退款金额口径全程 `int64` 分，`money.Money` 只在跨边界 `ToCents()` 一次。

### 验证

- `go build ./charging-iot-gateway/... ./charging-core-service/...` 通过；`go vet` 无新增告警。
- `go test ./charging-core-service/... ./charging-iot-gateway/... ./charging-common/...` 全绿。
- PG 集成测试（`OC_TEST_DSN`，`TestPGWithdrawIntegration`）通过。
- 新增单测：`TestApproveBlockedByChargeStartedAfterSubmit`（提现后充电拦截）、`TestApproveSucceedsWhenSafe`、`TestFifoPayoutSplitsOldestFirst`、`TestFifoPayoutNoRefundableTopUp`、`TestSettleFromRefundSuccessDebitsWalletOnce`（含重复回执幂等）、`TestSettleFromRefundFailureKeepsWallet`。

### 待办（需真实资金联调）

- 第 4 步的微信退款真实出账需要生产商户环境与真实退款权限；当前 dev/测试商户可跑通预留与回调链路，但不会真的把钱退回用户微信。
- 对账（每日 `payment.refunded_cents` 与退款流水汇总核对）尚未做定时任务，设计恒等式已在模型中留好。

---

## 补充规则：一客一桩——余额已下发时禁止第二次启动

这不是提现的子功能，而是同一资金安全模型的**源头闸门**：与其在提现/审核时补救"钱已下发给桩又被提走"，不如在启动 Second gun 时就不让同一笔钱包余额下发两次。

### 问题现场

2026-12-11 的联调数据：23:21 用户真实支付 ¥30.10，钱包 ¥150.10；23:24 启动 gun2 锁定 ¥130.10；23:35 又启动 gun1，钱包仍显示 ¥150.10，于是同一笔余额被再次下发到 gun1。`handleStart` 旧逻辑只验 `wallet.Principal >= min`，不查验这笔钱是否已承诺给别的桩。

### 规则（用户拍板：结算后可复用）

- 一个用户（tenant + openid）同一时刻只允许**一笔活跃下发占用**（`c_wallet_hold` 中的 hold）。
- 已有活跃 hold 时，任何第二把枪 / 第二台设备的启动请求一律拒绝，返回 `400 balance_on_pile`，不发送 0x34。
- hold 对应枪变 `idle` / `faulted`（StopTransaction 结算路径）或超过 12h 陈旧上限后，hold 释放，剩余余额可启动下一笔——即"结算后可复用"。
- 未知枪状态（心跳丢失）**不**视为结束，避免离线充电时误解锁。

### 实现

- 用户级互斥锁：`lock:connector:user:{tenant}:{openid}:0`，与枪锁同一命名空间但 `user:` 前缀保证不冲突；`handleStart` 在检查 hold 前获取，覆盖"检查→下发→写 hold"全过程，跨枪并发扫码只会放行一笔。
- `API.activeHold()`（`hold.go`）：列出用户 hold，顺手清理已结束/过期项，返回是否仍有活跃占用。启动路径在钱包读取**之前**调用。
- 新增 `ErrBalanceOnPile` / code `balance_on_pile`；H5 `doStart` 命中后刷新余额并提示"上一笔充电尚未结束，余额已下发到充电桩，请等它结束并结算后再启动"。
- 失败启动（0x34 被拒）不写 hold，可立即重试。

### 测试

新增 `start_occupancy_test.go`：跨枪拒绝、结算后放行、陈旧 hold 放行、8 路并发只放行 1 笔、失败启动不留 hold 且可重试。全量 build/test/vet 与 PG 集成测试通过。
