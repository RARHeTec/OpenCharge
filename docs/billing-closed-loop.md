# 计费闭环实现说明（阶段 1 + 2）

> 2026-11-25 落地。数据落库 + 交叉校验计费 + 后台查看的最小闭环。

## 端到端链路

```
桩端 0x3B 账单 → YKC TCP 网关 → SettlementBridge 转换 Bill
    → SettlementService：幂等 → 硬排除 → 平台重算 → 容差判定 → 钱包扣款 → 订单 completed
    → 内存/PostgreSQL 存储 → admin REST API → Vue3 后台
```

网关是 MVP 的 composition root：TCP 服务、结算引擎、admin API 在同一进程共享存储，因此模拟器跑完一笔账单后立刻能在后台看到订单。

## 计费决策（已实现，全部整数运算）

设 `P` = 平台按电价快照重算金额、`D` = 桩端消费金额（scale=4，1 单位 = 0.0001 元）。

**硬排除（直接挂异常单，绝不扣款）**：

- 桩端四段金额之和 ≠ 消费金额
- 电量为负或分段电量与总电量偏差 >1 单位
- 金额超过自动结算上限（默认 500 元）
- 找不到对应电价版本快照 / 快照租户场站不匹配 / 分段时段在快照中无价格

**软容差**（`money.DefaultTolerance`）：`|P−D| ≤ min(0.01 元, 0.1% × 订单金额)` 时自动结算，记审计；否则挂异常单。容差内按 `min(P, D)` 扣款，保证用户不会比桩端屏显多付。

**电价精度**：协议电价 5 位小数，新增 `money.Price`（scale=5）；金额仍用 `money.Money`（scale=4）。`Price.MulEnergy(kWh scale=4)` 返回 `Money`，整数 half-up。

**幂等**：`charging_order.transaction_id` 唯一；钱包扣款用 `applied_debit` 表按 transactionId 去重。0x3B 重传不会重复扣款。

## 存储

- 端口定义在 `charging-core-service/storage`：`OrderStore` / `TariffStore` / `WalletStore` / `AuditStore`
- 两套实现：内存（测试与本地演示）、GORM + PostgreSQL（`-dsn` 启用）
- 新增表：`order_segments`、`billing_audit`、`exception_order`、`applied_debit`，见 `charging-deploy/sql/init.sql`

## 运行

```bash
cd charging-iot-gateway
CGO_ENABLED=0 go build -o gateway ./cmd/gateway
CGO_ENABLED=0 go build -o sim ./device-simulator/ykc

./gateway -addr :8768 -admin :8081      # 内存演示模式，内置电价 V1 与钱包 U1
./sim -addr 127.0.0.1:8768              # 另开终端，跑一笔 0.5kWh 账单

curl http://localhost:8081/api/admin/orders
curl http://localhost:8081/api/admin/audits
curl http://localhost:8081/api/admin/exceptions
```

前端管理页在 `charging-frontends/admin`，`npm run dev`，通过 `VITE_API_BASE` 指向 admin API。

## 尚未实现（后续阶段）

- Redis 实时枪态与分布式锁持久化
- TDengine 遥测曲线落库
- Kafka 快慢通道解耦（当前进程内分流）
- 电价版本管理后台页（当前通过存储接口写入）

---

## 阶段 3+4：中间件可切换实现（2026-11-25 追加）

三种中间件都采用**端口 + 双实现**，默认内存路径保持已验证的闭环不变：

| 能力   | 端口                   | 默认实现          | 生产实现                                    | 启用参数                         |
| ---- | -------------------- | ------------- | --------------------------------------- | ---------------------------- |
| 实时枪态 | `common/state.Store` | `MemoryStore` | `RedisStore`（TTL 5 分钟自动过期）              | `-redis host:port`           |
| 遥测落库 | `telemetry.Store`    | `MemoryStore` | `TDengineStore`（REST `/api/v2/sql`，批量写） | `-tdengine http://host:6041` |
| 事件分流 | `bus.Bus`            | `MemoryBus`   | `KafkaBus`（原生 Produce v3 协议，零第三方依赖）     | `-kafka host:port`           |

**关键设计**：

- Kafka 通道按 `channels.TopicTelemetry` / `TopicState` 物理隔离，状态主题用 `{deviceId}:{gunNo}` 作分区键保证同枪有序；原生协议实现带 CRC32C 与 trace 头。
- 遥测经 `Buffer` 按数量（50 条）或时间（3 秒）批量刷写；Push 非阻塞，不拖慢桩端读取与结算。
- 枪态更新与结算通过 `CompositeHandler` 串联，状态先更新、结算后执行；停机时保留最后一次电量/金额供后台查看。
- admin 新增 `/api/admin/connectors` 查询实时枪态。

**验证情况**：

- 默认路径：四模块 build/test/vet 全绿；真实 TCP 模拟器 → 结算 settled → admin 订单与枪态可见（回归通过）。
- Redis：用 Docker 容器实测，枪态写入并可通过 admin API 查询。
- TDengine：容器在本沙箱因内存限制无法启动，改用 HTTP mock 验证建库/建表/批量 INSERT 的 SQL 与数值正确。
- Kafka：容器同样受内存限制，改用协议级单测验证 Produce 请求结构、分区键、trace 头、变长编码与 CRC32C 已知向量（发现并修复了大端序与 CRC 偏移两个真实 bug）。

---

## 电价版本管理（2026-11-25 追加）

**不可变快照原则**：电价版本一经发布不可修改，变更即新建版本；历史订单的 `tariffVersionId` 始终指向当时的价格快照，重算/回溯不会受后续改价影响。

**API**（`module-admin/tariff_handler.go`）：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/admin/tariffs?tenantId=&stationId=` | 版本列表，按生效时间倒序 |
| GET | `/api/admin/tariffs/{id}` | 版本详情 |
| POST | `/api/admin/tariffs` | 新建版本；ID 由 `tenant-station-生效unix秒` 生成，同输入幂等 |

**校验**（`storage.ValidateTariff`）：必须恰好 48 个时段、slot 在 0..47、无重复、价格非负。价格用字符串传输（如 `"0.62345"`），避免 JSON 浮点丢精度。

**前端**（`charging-frontends/admin/src/views/Tariffs.vue`）：48 时段网格编辑器、尖峰平谷批量填充、5 位小数格式校验、历史版本一键载入再发布。

**验证**：API 单测覆盖创建/列表/详情/47 时段拒绝/重复 slot 拒绝/非法价格拒绝；前端 `vite build` 通过；实测通过 API 发布 0.90000 版本后，同一笔账单平台重算为 0.4500、与桩端 0.3000 差额超容差，正确挂起为异常单——证明新版本确实驱动了结算。

---

## 异常单人工处置 + 订单分时明细（2026-11-25 追加）

**此前的缺口**：`POST /api/admin/exceptions/resolve` 只把 `resolved` 置为 true，**钱没有动**，异常单永远无法变成已结算收入——闭环在异常分支上是断的。

**现在的处置流程**（`SettlementService.ResolveException`）：

| 决策 | 扣款金额 | 说明 |
|---|---|---|
| `platform` | 平台重算金额 | 平台权威 |
| `pile` | 桩端上报金额 | 采信设备 |
| `custom` | 人工输入 | 协商折扣，必须传 `amount` |

一次处置会：幂等扣款 → 订单 `exception → completed` → 写审计（`rule=manual_<decision>`）→ 标记异常单已处理。重复处置**不会二次扣款**，并返回真实钱包余额。

**为支持处置补的字段**：`Order.UserID`——此前订单没记钱包归属，异常单根本找不到该扣谁的款。

**订单分时明细**：`GET /api/admin/orders/{transactionId}` 返回订单 + `segments`（尖/峰/平/谷的单价、电量、金额）。异常单也会保存分段，便于运营核对；此前异常单只有总额没有明细。

**前端**：订单行可展开查看分时明细；异常单页改为真实处置（下拉选择平台/桩端/自定义金额），处置后提示扣款金额与余额。

**实测**：模拟器以 0.9 元计价产生异常单（桩端 0.4500 / 平台 0.3000）→ 自定义 0.35 处置 → 钱包 10.00 → 9.35，订单转 completed，异常单标记完成，重复处置余额仍为 9.35（未二次扣款）。

---

## 离线补单按历史电价 + 管理端鉴权（2026-11-25 追加）

### 1. 历史电价回溯（修了一个真 bug）

规划里要求"离线补单按充电时刻的历史电价计价"，但 `TariffStore.Latest` 的 `at` 参数**被完全忽略**——永远返回最新版本。也就是说延迟补传的账单会被新价格计价，多收或少收用户的钱。

修复内容：
- `MemoryTariffStore.Latest` / `PGStore.latestTariff` 真正按 `effective <= at` 选版本；若无任何版本生效则回退到最早一版（站点晚上线场景）。
- 新增 CP56Time2a 解析（IEC 60870-5-4，7 字节），从 0x3B 的充电起始时间取时刻。
- 网关 `BillConfig.TariffAt` 注入解析器，按起始时间解析版本；解析失败才回退到配置的固定版本。
- 模拟器新增 `-minutes-ago`，可模拟延迟补单。

**实测**：发布一个"1 小时前生效"的 0.9 版本后，同一时刻收到两笔账单——起始时间为"现在"的走 V1(0.6) 正常结算，起始时间为"30 分钟前"的走 V2(0.9) 触发异常单。版本选择确实由充电时刻决定。

### 2. 管理端 API Key 鉴权与多租户隔离

此前 admin API 完全裸奔：任何人传 `tenantId=T2` 就能读别的租户数据。

- `AuthMiddleware`：校验 `X-API-Key` 或 `Authorization: Bearer`，未带/错误 → 401；`/healthz` 保持开放供探针使用。
- **租户从凭证解析**，不再信任 query：请求里的 `tenantId` 与凭证不符 → 403（读写都校验）。
- `-admin-key 'key1:T1,key2:T2'` 配置；留空则单租户开发模式（会打 WARN）。
- 密钥比较用 `subtle.ConstantTimeCompare`，避免时序泄露。
- 前端 dev 代理注入 key，浏览器不接触密钥、也无需 CORS。

**验证**：7 个单测覆盖无 key/错 key/正确 key/跨租户读/跨租户写/租户取自凭证/healthz 开放。实测 401/401/200/403/200 全部符合预期。

> 注意：`-admin-key` 留空等于关闭鉴权，仅限本地开发；生产必须配置。

---

## 场站/设备台账（2026-11-25 追加）

**此前的问题**：租户、场站、钱包用户全靠网关启动参数写死（`-tenant T1 -station S1 -user U1`），一个网关进程只能服务一个场站，且无法登记新桩。

**台账模型**（`storage.RegistryStore`）：
- `Station`：id、tenantId、name、timezone
- `Device`：deviceId、tenantId、stationId、protocol、defaultUserId、gunCount

**API**：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET/POST | `/api/admin/stations` | 场站列表/新建 |
| GET/POST | `/api/admin/devices` | 设备列表（可按 stationId 过滤）/登记 |

**关键约束**：设备只能挂到**同租户的场站**下，否则 400；租户一律取自 API Key 凭证，跨租户返回 403。

**网关按设备计费**：账单到达时用 `deviceId` 查台账得到 tenant/station/user，替代硬编码；查不到才回退默认值（并打 WARN，不会丢单）。

**同时修了一个真 bug**：模拟器 BCD 打包写的是 `(lo<<4)|hi`，而解码端按 `hi` 在前读取，导致"输入 55031412782399、平台收到 55304121873299"——用户登记的设备号和实际上报的对不上，台账永远匹配失败。已修正为 `(hi<<4)|lo`。

**实测**：新建场站 S2 → 登记设备 55031412782399 到 S2 → 发布 S2 电价 → 模拟器上报后账单归属 S2、使用 `T1-S2-...` 电价版本并正常结算 0.3000。

---

## 心跳计数上报（2026-11-25 追加）

此前桩端上报 0x2B 心跳只更新 `LastSeen` 和在线状态，没有累计次数——运营分不清"从没上报过"和"已经上报几百次"。

- 新增 `charging-common/heartbeat.Store`：`Record` 按 `deviceId:gunNo` 原子递增，记录首次/末次心跳时间与故障心跳次数
- 内存实现带互斥锁（100 并发递增测试无丢失）；Redis 实现用 `HINCRBY`，计数器**不设 TTL**，与实时枪态的过期策略分离，并可在多网关实例间共享
- 网关 `StateHook` 收到 Heartbeat 事件即记录；`openHeartbeatStore` 与 `-redis` 开关联动，不可用时回退内存
- admin：`GET /api/admin/heartbeats?deviceId=`，租户经 API Key 校验
- 前端「场站设备」页每把枪旁显示 `♥ 次数`，悬停看最近心跳时间；故障心跳单独标红

实测：同一把枪连发 3 次心跳计数为 3，另一把枪独立为 1，经浏览器代理正常返回。

---

## 调整定价（可变时段 + 电费/服务费拆分，2026-11-25）

按用户提供的运营后台截图实现「设置定价 / 当前价格 / 历史定价 / 调整定价弹窗」。

**与 48 时段电价版本的区别**：`tariff_version` 是结算用的 48 半小时快照，和计费闭环、历史电价回溯绑定，保持不变；新增 `price_plan` 是运营可编辑的定价方案，采用**可变时间段**（分钟边界，支持 22:30 这种非整点）+ **电费/服务费拆分** + 尖峰平谷时段类型，也正是云快充 V1.6 协议 9.5 下发模型的字段口径。

**模型**：
- `PricePlan`：tenant/station/deviceType、生效方式（即时/定时）、状态（valid/invalid）、来源、操作人、下发计数
- `PriceSegment`：序号、起止分钟、时段类型、电费单价、服务费单价；总单价 = 两者之和
- 校验：所有时段必须从 00:00 连续覆盖到 24:00，无缺口/重叠，价格非负

**API**：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/admin/device-types` | 设备类型卡片（按已登记设备统计，含桩数） |
| GET | `/api/admin/price-plans?view=current\|history` | 当前/历史定价 |
| GET | `/api/admin/price-plans/{id}` | 定价详情 |
| POST | `/api/admin/price-plans` | 发布新定价：按设备类型作废旧版、保存新版 |

**前端**：当前价格页（设备卡片、下发统计、价格表）、历史定价页（状态/来源/操作人/详情）、调整定价弹窗（即时/定时、设备多选、可拖动时间轴按 30 分钟吸附、时段类型下拉、电费/服务费编辑与总单价联动）。快捷调价按钮先做占位提示。

**状态**：这是定价的**配置与版本管理**；0x58 协议下发和 0x57 应答尚未实现，下发计数字段已预留。

**实测**：两种设备类型各出卡片；发布 160kW 新价后当前页显示新价、旧版进入历史，240kW 不受影响；缺口时段 400、跨租户 403、无 key 401。

---

## 0x58 下发电价模型 + 0x57 应答（2026-11-25）

按云快充 V1.6 协议 9.5/9.6 与 6.5–6.8 实现真正的计费模型下发。

**报文**：0x58 body 90 字节 = 7 桩号 BCD + 2 模型号 BCD + 8×4 费率（小端 uint32，单位 1e-5 元）+ 1 计损比例 + 48 时段号（0尖1峰2平3谷）；帧长 0x5E=94。0x57 应答 = 7 桩号 + 1 结果（0失败/1成功）。

> 协议样例注释与字节值有出入：`9C400000` 实为 0.1654 元却注 0.4，`E0930400` 实为 3.0 元却注 2。实现以字节编码规则为准，单测逐字段比对样例字节。

**映射**：可变时间窗口展开成 48 个半小时槽；按 4 种时段类型归并 8 个费率。协议只允许每类型一组费率，若同一类型多段价格不一致则拒绝下发（不静默丢数据）。

**模型编号**：`PricePlan.ModelCode` 按场站递增分配（BCD 2 字节，0–9999）；新定价取当前版本 +1。

**下发**：
- `POST /api/admin/price-plans/{id}/deliver` → 找到该定价设备类型下**在线且空闲**的桩（忙/离线跳过）→ 逐台发 0x58 → 返回 targeted/skipped/sent
- `Server` 新增按 deviceID 的会话索引，0x58 **只发目标桩**，不再广播给所有连接
- 收到的 0x57 经 `TariffDownlink.OnEvent` 更新 `successCount`
- 模拟器加 `-listen` 常驻模式，收 0x58 解析后回 0x57

**修掉两个空壳**：
- 0x05 模型验证：真比对桩上报的模型编号与平台版本，不一致回 `0x01` 触发桩来拉取
- 0x09 模型请求：返回完整 90 字节模型，而不是原来的空 body（协议规定请求失败禁止充电）

**实测**：模拟器收到 `type=0x58 len=90`，解析出模型号 1、谷 60000/18000、峰 119500/9500、48 槽；回 0x57 后后台成功计数 1→2。集成测试验证 0x05 比对与 0x09 完整应答。

**又一处 BCD 坑**：新写的 `protocol.DeviceBCD` 一字节放一位数字，而 `DecodeBCD` 期望两字节位，导致 0x57 应答的 deviceID 解错、成功计数不更新。改为 `(hi<<4)|lo` 并加了往返单测。

---

## 真实桩 BCD 字节序问题（2026-11-25）

**症状**：服务器一直在收心跳（count 持续涨），但台账里的桩看不到心跳；幽灵设备 `55304121873210` 却有几千条记录。

**历史根因（已纠正）**：曾把桩号字节 `55 30 41 21 87 32 10` 判为 low-first，据此把网关默认切成 `low`。2026-12-12 对照官方 v1.6 文档复核后确认这个判断是错的：文档 8.7 的 0x3B 样例交易号 `55 03 14 12 78 23 05 01 20 18 06 19 10 26 23 92` 按 **high-first** 才能还原为「桩号 55031412782305 + 枪 01 + 时间 201806191023 + 序号 92」，low-first 解出的是乱码。文档所有桩编号样例均为 high-first 直写，无反序例外。字节 `55 30 41 21 87 32 10` 在 high-first 下解为 `55304121873210`，它本身就是台账里的另一条设备记录；切 low 只是把两台互为镜像的桩号对调，制造了"幽灵设备"的假象。

**现行修复**：`-bcd-order=low|high` 全局开关仍在，但**默认改为 `high`（v1.6 标准）**；`low` 仅作为兼容历史非标桩的例外选项。`DecodeBCD`/`DeviceBCD` 统一走该配置，所有上行解析（登录/心跳/实时/交易/0x57）自动跟随；下行帧（0x58 等）用同样字节序回给桩。`dev.sh`、`run-gateway.sh` 的 `BCD_ORDER` 默认值同步为 `high`，内置模拟器固定 `high`。

**限制**：字节序是网关级配置，同一实例不能混用两种桩型；确需兼容非标桩时，用 `BCD_ORDER=low` 单独跑一个进程。

**验证**：`TestDefaultBCDOrderMatchesSpecV16` 用文档样例交易号与桩编号断言默认 high-first；`TestSpecTransactionSampleEndToEnd` 验证 0x3B 字段解码；原 low-first 兼容测试保留，验证 `BCD_ORDER=low` 仍可用。

---

## 占位状态（已插枪未充电，2026-11-25）

用户提供的真实 0x13 报文显示：插枪/拔枪时 `State` 字段始终是 2（空闲），只有 `Plugged` 字段在 1/0 间变化，原先 StateHook 只看 `State`，所以插着枪也显示「空闲」，运营无法判断车是否占位。

**映射**：`connectorStatus(reported, plugged)` 在 `State=2` 且 `Plugged=1` 时返回 `occupied`（占位/已插枪）；`State=2` 且 `Plugged=0` 返回 `idle`。充电/故障/离线优先级更高，即使插枪也分别显示充电中/故障/离线。

**前端**：场站设备页新增 `占位(已插枪)` 状态文本与琥珀色样式。

**验证**：端到端测试用 `RealtimeBody{State:2, Plugged:1}` 驱动 StateHook，admin 状态变 `occupied`；`Plugged:0` 变回 `idle`；`State:3, Plugged:1` 仍显示 `charging`。

---

## 待办：0x12 定时召唤（2026-11-25 记录，未实现）

协议 7.1 定义 `0x12 读取实时监测数据`（平台→桩），桩回 0x13。用途是**主动探活**：对长时间没上报的在线桩召唤一次最新状态，弥补纯被动上报的盲区。

方案（等确认真实桩是否支持 0x12 应答后再做）：
- 定时器每 30s 扫描 `state.Store.LastSeen`，对超过 60s 未上报且会话在线的桩下发 0x12
- 复用 `Server.broadcast(deviceID, 0x12, body)`，body = 7 字节桩号 BCD + 1 字节枪号
- 召唤频率要克制，避免打扰正在充电的桩；充电中的桩直接跳过
- 桩端若不实现 0x12 应答，此功能无意义——**先确认真实桩支持情况**
- 更新（2026-12-10）：**虚拟桩已支持 0x12 应答**（监听态收到 0x12 回 0x13），网关侧定时召唤仍未实现，待确认真实桩

## 实时设备状态（SSE + Redis，2026-11-25）

- **采集侧**：维持桩主动上报（0x03 心跳 / 0x13 实时数据）为主路径
- **状态存储**：`state.NotifyingStore` 包装 Store，每次 Update 先写底层再向 Hub 广播；切到 Redis 实现（TTL 5 分钟），网关重启状态不丢、多实例可共享
- **推送**：`GET /api/admin/connector-events` SSE 长连接，订阅 Hub；每客户端独立缓冲 channel，慢客户端丢旧事件不阻塞桩上报；20s keepalive；鉴权支持 `X-API-Key` header / Bearer / `?api_key=`（EventSource 不能设 header，dev 代理已注入所以前端用同源即可）
- **前端**：Stations.vue 用 EventSource 订阅，收到 status 事件增量更新 stateMap，断线 EventSource 自动重连；工具栏显示 实时/连接中/已断开 指示；保留手动刷新兜底
- dev.sh 默认起 `oc-redis:16379` 并传 `-redis`

---

## 虚拟桩对齐 standard_v16（2026-12-10）

对照 `ykc_protocol.py` 的 `ProtocolConfig.from_mode("standard_v16")` 补齐，虚拟桩默认走标准模式。

**模式差异**：`standard_v16` = BCD 高位优先、Modbus CRC、0x13 报文体 60 字节；`custom_compat` = BCD 低位优先、0x13 报文体 69 字节（尾部补零）。新增 `-mode`（默认 `standard_v16`）与 `-bcd-order`（默认跟随模式）两个参数；`scripts/dev.sh seed` 显式传网关同款 BCD 序，避免桩号被解成幽灵设备。

**补齐的协议原语**（`protocol/standard_v16.go`）：`ConfigFromMode`、`PackBCD`、`GenerateTradeNo`（14 位桩号 + 2 位枪号 + yyMMddHHmmss + 4 位序号 = 32 位 BCD）、`BuildTelemetryBody`（按模式 60/69 字节、全字段填充、故障码覆盖状态）、`ParseReadRealtime`、工作参数 0x52/0x51、余额 0x42/0x41、离线卡 0x44~0x48 的解析与应答、0x34 远程启机、0x32 启动确认、0x36 停机、0x40 账单确认、0x33/0x35 应答构造。帧类型常量补齐 0x51/0x52、0x43~0x48、0x92、0x94。

**虚拟桩行为**（`device-simulator/ykc/pile.go`）：拆出独立 `Pile` 类型，单连接复用一个 Splitter（修复原先每次读都新建导致粘包丢帧的隐患）；监听态应答全部下行：0x52→0x51、0x42→0x41、0x44→0x43、0x46→0x45、0x48→0x47、0x12→0x13、0x34→0x33、0x36→0x35、0x58→0x57、0x92/0x94 记录；`custom_compat` 下 0x32 仍按锁枪命令回 0x31。

**验证**：协议包与虚拟桩新增 10 个测试函数（含 8 个子用例）；四模块 `go test ./...`、`go vet ./...` 全绿；标准模式实连网关完成登录→心跳→60B 遥测→账单→0x40 应答，设备号 `55031412782305` 正确落库。

---

## 修正：tariff_version_missing 的真正根因（2026-12-10）

此前把新账单全部挂异常单归因于「库里电价 slot 全 0 的脏数据」，**这个判断是错的**。库里 `tariff_version` 的 `slots_json` 原始数据 0–47 完整、价格正确，版本 ID/租户/场站也都匹配。

真正的 bug 在 `charging-core-service/storage/postgres_adapters.go` 的 `splitObjects`：切分 JSON 对象数组时把对象间的逗号留进了后续分片（`", {\"slot\": 1, ...}"`），`parseSlot` 用 `strings.Trim(obj, "{}")` 去括号后首个 key 变成 `{slot`，匹配不上 `"slot"`，于是**所有 48 个时段的编号都被静默解析成 0**。结算时账单携带的时段 slot 1/2/3 在快照里找不到，走 `reprice` 的 `errTariffMissing` 分支，全部挂成 `tariff_version_missing` 异常单。

**修复**：`splitObjects` 改为从每个 `{` 开始记录起点、在匹配的 `}` 处收尾，逗号/空白不再进入分片。回归测试 `storage/tariff_slots_test.go` 覆盖 48 对象解析，断言 slot 0–47 严格递增。

**验证**：修复后用带 PG 的网关跑真实账单，API 读回的 slot 序列为 `[0,1,2,...,47]`；同一笔账单 `state=completed`、`platform_amount=0.3000`、`pile_amount=0.3000`、`charge_amount=0.3000`，异常原因为空。历史异常单不会自动重算（设计如此），需人工处置或后续补重算工具。
