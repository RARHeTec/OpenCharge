# 微信公众号授权接入配置清单（2026-12-11）

C 端扫码充电页已接入微信公众号网页授权（`snsapi_userinfo`），授权后自动建卡并保存
微信资料（openid / unionid / 昵称 / 头像）。代码侧已完成，以下配置需在**公众号后台**
和**隧道侧**完成，否则微信内授权会失败。

## 一、代码侧已完成（无需操作）

- 后端 `module-c`：`WeChatProvider` 扩展为 `CodeToUser`，`HTTPWeChatProvider` 依次调用
  `sns/oauth2/access_token` + `sns/userinfo` 拉取资料。
- `Customer` 表新增 `union_id / nickname / avatar`，GORM 自动迁移已生效。
- 新增公开接口 `GET /api/c/oauth/config` 下发 appid（前端不硬编码凭据）。
- `handleAuth` 授权即建卡，并在每次授权时刷新昵称/头像。
- 新增 `H5` 授权跳转：微信内自动跳 `oauth2/authorize?scope=snsapi_userinfo`，回调带
  `code` 换 token；非微信环境仍用 dev 假授权（方便本地调试）。
- 凭据写入根目录 `.env`（已在 `.gitignore`，不会进仓库）：
  ```
  WECHAT_OA_APPID=wx52230730c6d40f29
  WECHAT_OA_SECRET=<已配置，32位>
  ```
  `scripts/dev.sh start` 会自动加载；手动启动网关时也可 `set -a; source .env; set +a`。

## 二、公众号后台必须配置（需你操作）

1. **网页授权域名**
   - 路径：公众号后台 → 设置与开发 → 公众号设置 → 功能设置 → **网页授权域名**
   - 填你隧道的完整域名（如 `l.rarhe.cn`，**不带** `http://`、不带端口、不带路径）。
   - 下载后台提供的 `MP_verify_xxxxx.txt`，放到**域名根路径可访问**的位置。
     - 若隧道指向 HBuilderX 的 H5（`:5176`），把文件放到
       `charging-frontends/uni-app/` 根目录（vite 会当静态文件托管）。
     - 验证 URL 形如：`http://l.rarhe.cn/MP_verify_xxxxx.txt` 必须返回文件内容。

2. **接口权限**
   - 确认公众号已获得 **网页授权** 接口权限（微信认证的服务号/订阅号均有；未认证账号无此权限）。
   - `snsapi_userinfo` 会弹授权确认页，属正常现象。

3. **UnionID（可选）**
   - 只有把公众号绑定到**微信开放平台**账号后，`unionid` 才会返回；否则为空，不影响建卡。
   - 多应用打通身份时才需要，单体部署可跳过。

## 三、隧道侧要求（需你操作）

- 当前本机没有隧道进程，`l.rarhe.cn` 解析到公网 IP `43.130.44.184`，但回调链路未验证。
- 需要把公网域名的 **80/443** 转发到本地 H5 服务（`http://127.0.0.1:5176`），因为：
  - 微信授权回调的 `redirect_uri` 必须是你配置的网页授权域名；
  - 微信只访问 80/443，不带端口。
- 验证方式：公网访问 `http://l.rarhe.cn/` 应能打开扫码充电页。

## 四、回调链路（自动，无需操作）

1. 微信内打开 `http://l.rarhe.cn/#/?deviceId=xxx&gunNo=1&tenantId=T1`
2. 页面检测在微信内 + 已配置 appid → 跳
   `https://open.weixin.qq.com/connect/oauth2/authorize?appid=...&redirect_uri=<当前页>&response_type=code&scope=snsapi_userinfo&state=T1#wechat_redirect`
3. 用户同意授权 → 微信回调 `redirect_uri?code=xxx&state=T1`
4. 页面 `onLoad` 读到 `code`，调用 `POST /api/c/auth/wechat` → 后端换 openid + 资料 → 建卡/刷新资料 → 返回 token
5. 页面显示微信昵称头像，进入查枪态流程

业务参数（deviceId/gunNo）在跳转前存入 `oc_wx_pending`，回调后恢复，不会丢失。

## 五、验证清单

- [ ] 公网 `http://l.rarhe.cn/MP_verify_xxxxx.txt` 返回验证文本
- [ ] 公众号后台网页授权域名保存成功
- [ ] 公网 `http://l.rarhe.cn/` 打开扫码页
- [ ] 微信内打开扫码页 → 弹出授权页 → 同意 → 回到页面显示昵称头像
- [ ] 数据库 `c_customer` 有 `nickname/avatar/union_id` 数据
- [ ] `GET /api/c/oauth/config` 返回真实 appid、`devMode:false`

## 六、当前服务状态

- 网关：`:8768`/`:8081`，provider = `customer.HTTPWeChatProvider`（真实模式）
- H5：HBuilderX 托管 `:5176`，已加载新代码
- PG/Redis 容器运行中；`c_customer` 新增列已迁移
