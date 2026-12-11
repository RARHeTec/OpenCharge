# 微信 JSAPI 支付接入清单（网页内直接支付）

> 结论：微信内置浏览器里**只能**用 JSAPI 支付调起支付面板。Native 扫码在微信内不可用，
> H5 支付（MWEB）在微信内被官方禁止。本清单描述代码已就绪部分与商户号到位后需要做的事。

## 一、代码已就绪（本次已实现并测试）

| 能力 | 位置 |
|---|---|
| JSAPI 下单（`trade_type=jsapi` + `payer.openid`） | `charging-common/wechatpay/client.go` `JSAPIPay` |
| 调起参数签名（`appId\ntimeStamp\nnonceStr\npackage\n`，RSA-SHA256） | 同上，返回 `JSAPIParams` |
| 通道适配 | `module-payment-clearing/channel.go` `CreateJSAPIPay` / `QueryOrder` |
| C 端下单分流（有商户走 JSAPI，无商户保持 dev） | `module-c/handler.go` `handleRecharge` |
| 到账统一入口（幂等，防重复加余额） | `module-c/handler.go` `CreditRecharge` |
| 前端调起支付面板 + 轮询到账 | `uni-app/src/pages/index/index.vue` `invokeWeChatPay` / `pollRecharge` |
| 订单状态查询 | `GET /api/c/recharge/status?orderId=...` |
| 安全闸：真实模式下拒绝前端自报 | `handleNotify` 在 `a.pay != nil` 时返回 403 |

金额规则不变：下单前只 `ToCents()` 一次，微信边界以**整分**为准，内部结算仍是 scale=4。

## 二、你需要准备（我无法代劳）

1. **微信支付商户号 mchid**（当前没有，日志 `merchants=0`）
2. 商户平台 → 产品中心 → **AppID 账号管理**：绑定公众号 `wx52230730c6d40f29`
3. 商户平台 → 产品中心 → 开通 **JSAPI 支付**
4. 商户平台 → 产品中心 → 开发配置 → **支付授权目录** 配置为：
   ```
   https://l.rarhe.cn/
   ```
   要求：https、域名已 ICP 备案、目录精确到 `/`（多一层或少一层都会报"商家参数格式错误"）
5. 商户平台 → 账户中心 → API 安全：
   - **APIv3 密钥**（32 位）
   - **商户 API 证书**（`apiclient_key.pem` + 证书序列号）
   - **微信支付平台证书**（老商户）或 **微信支付公钥 + 公钥 ID**（2024 年后新开的商户默认此项）

> **验签方式二选一，必须与实际一致**：
> - **公钥模式**：商户平台显示 `PUB_KEY_ID_...`。回调头 `Wechatpay-Serial` 带的是**公钥 ID**，
>   配置用 `publicKeyId` + `publicKeyPem`（公钥 PEM 原样，一行或标准 PEM 块均可）。
> - **平台证书模式**：只有证书可下载。配置用 `platformCertDer`（base64 DER）。
>
> 两者可以同时存在，验签时按 serial 自动匹配。**配错方式的表现是回调全部被拒
> （日志 `unknown verifier serial`），但用户付款成功、余额不入账**——这类故障最隐蔽，
> 上线前务必确认。

## 三、注入配置

### 3.1 生成环境变量片段

```bash
# 商户私钥（JSON 转义换行）
python3 -c "import json;print(json.dumps(open('apiclient_key.pem').read()))"

# 公钥模式：微信支付公钥的 PEM（整段 JSON 转义）
python3 -c "import json;print(json.dumps(open('wechatpay_pub_key.pem').read()))"

# 平台证书模式：平台证书 DER 的 base64（单行）
openssl x509 -in wechatpay_platform_cert.pem -outform DER | base64 | tr -d '\n'

# 商户证书序列号
openssl x509 -in apiclient_cert.pem -noout -serial | cut -d= -f2
```

### 3.2 写入本地 `.env`（已被 .gitignore 忽略，不会进仓库）

公钥模式（2024 年后新商户，推荐）：

```bash
OC_WX_MERCHANTS={"T1":{"mchId":"1503964751","serialNo":"<商户证书序列号>","privateKeyPem":"<私钥JSON串>","apiV3Key":"<32位APIv3密钥>","publicKeyId":"PUB_KEY_ID_0115...","publicKeyPem":"<公钥JSON串>"}}
```

平台证书模式（老商户）：

```bash
OC_WX_MERCHANTS={"T1":{"mchId":"1503964751","serialNo":"<商户证书序列号>","privateKeyPem":"<私钥JSON串>","apiV3Key":"<32位APIv3密钥>","platformCertDer":"<平台证书DER base64>"}}
```

字段说明见 `module-payment-clearing/merchants.go`。缺任一必填项（mchId / serialNo / privateKeyPem / apiV3Key）启动会直接报错，不会静默降级。

### 3.3 回调地址

网关启动参数 `-notify-url` 必须是**公网可访问**的基址，实际回调为：

```
<notify-url>/api/pay/wechat/notify
<notify-url>/api/pay/wechat/refund-notify
```

对当前环境应为 `https://l.rarhe.cn`（走分流反代 `/api/*` → 网关）。

## 四、联调步骤

1. 注入 `OC_WX_MERCHANTS` 与 `-notify-url` 后重启网关，确认启动日志 `merchants=1`
2. 手机微信打开 `https://l.rarhe.cn/#/?deviceId=<桩号>&gunNo=1&tenantId=T1`
3. 完成授权 → 选金额 → 点"确认充值"，应弹出微信支付面板
4. 支付成功后页面轮询 `/api/c/recharge/status`，返回 `status=paid` 后余额更新
5. 查网关日志：`wechat paid: wallet credited`
6. 若回调丢失，轮询接口会触发主动查单兜底（`QueryOrder`），同样只能入账一次

## 五、常见错误码对照

| errcode / 现象 | 原因 |
|---|---|
| `商户号该产品权限未开通` | 未开通 JSAPI 支付 |
| `商家参数格式错误` / `redirect_url 未配置` | 支付授权目录与实际页面域名/路径不一致 |
| `appid 和 mch_id 不匹配` | 公众号未绑定该商户号 |
| `openid 错误` | openid 不属于该 appid（务必用本公众号授权得到的 openid） |
| `签名错误` | 商户私钥/序列号/APIv3 密钥配错，或证书已过期 |
| 支付面板不弹出 | 不在微信内、或页面未走 JSAPI（检查 `payMode` 是否 `jsapi`） |

## 六、当前状态（2026-12-11 更新）

- 商户号 `1503964751` 已接入，公钥模式：`OC_WX_PUBLIC_KEY_ID=PUB_KEY_ID_0115039647512026120400211697000403`，公钥 `OC_WX_PUBLIC_KEY_PATH=/Users/joe/cert/wepayV3/pub_key.pem`，回调基址 `OC_WX_NOTIFY_URL=https://l.rarhe.cn`。
- 启动日志确认 `wechat=customer.HTTPWeChatProvider merchants=1`，真实支付通道已生效。
- 只读探针 `go run -ldflags='-linkmode=external' ./charging-iot-gateway/cmd/wxcheck` 通过：`OK: signature accepted, credentials are valid`。
- 真实 JSAPI 下单目前停在微信侧的业务校验：

```
HTTP 400 APPID_MCHID_NOT_MATCH appid和mch_id不匹配
```

即**公众号 `wx52230730c6d40f29` 与商户号 `1503964751` 尚未建立绑定**，属商户平台配置，不是代码问题。解锁步骤：

1. 商户平台 <https://pay.weixin.qq.com> → 产品中心 → AppID 账号管理 → 关联 AppID，填写 `wx52230730c6d40f29`；
2. 公众号后台 <https://mp.weixin.qq.com> → 微信支付 → 待关联商户号 → 管理员确认授权；
3. 确认已开通「JSAPI 支付」产品；
4. 生效后重试下单，`/api/c/recharge` 应返回 `payMode:"jsapi"` 与 `WeixinJSBridge` 所需参数。

## 七、历史状态（商户号未到位时）

- 无商户号 ⇒ `merchants=0` ⇒ 仍是 dev 模式：`/api/c/recharge` 返回 `payMode:"dev"`，前端走后端允许的模拟到账。
- 代码与单测已全部就绪（`wechatpay` 3 个新用例全绿，核心服务全量测试通过），商户号到位后只需注入配置即可联调，无需再改代码。
