# 11. NWAFU 直接登录与 WPS365 SDK

日期：2026-12-22。

## NWAFU 纯 HTTP 登录（已验证）

不需要浏览器或 Geetest。WPS 专属账号 `company_code=nwafu` 的官方 SSO 流程可直接由 HTTP 客户端完成：

1. `GET https://account.wps.cn/` → `GET /p/oauth/url?action=verify&utype=plus&lt=applogin&keeponline=1&company_code=nwafu&cb=https://account.wps.cn/v1/verifycallbackapp?lt=applogin&cb=` 取 `url`。
2. GET 校园 CAS 登录页，**只在 `form#pwdFromId` 内**解析 `execution`、`lt`、`pwdEncryptSalt`。
3. 密码 AES-128-CBC/PKCS#7：key=`pwdEncryptSalt` 的 16 字节、随机16字符 IV、明文=`randomString(64)+password`，base64 提交 `authserver/login`；期望 302 `reAuthLoginView`。
4. 解析 `var reAuthParams = {...}`；`changeReAuthType.do` 切 `reAuthType=10`（安全令牌OTP）。
5. RFC6238 TOTP（SHA1/30s/6位）提交 `reAuthSubmit.do`（`skipTmpReAuth=false`）。**同一30秒窗口 TOTP 单次有效**，重试必须等下一窗口生成新码。
6. GET `authserver/login?service=...` → 302 到 `account.wps.cn/permit/ssoafterlogin.html`，跟随 callback。
7. 生成随机32字符 `csrf`（写 `.wps.cn` cookie），POST `/api/v4/oauth/plus/verify_active`（callback query + csrfmiddlewaretoken，带 X-CSRFToken）。
8. GET `/api/v3/login/users?ssid=...` 取单用户 `userid`。
9. POST `/passport/secure/api/login` JSON `{user_ids:[userid],ssid,from:"",page:"applogin",append_only:false,slv:"none"}`；`slv:"none"` 被接受，无需设备 ECDSA。
10. `/api/v3/islogin` 验证 `result=ok`；实测 `userid=1662033382, companyid=619603640`，`drive.wps.cn/api/v5/groups` 200。

实测 WPS Cookie 名包含：`csrf,_ku,cid,coa_id,cv,exp,kso_sid,nexp,uid,wps_sid,rtk,itk,rtk_p`（不同实现/版本可能多 `platformMultilingual`）。CAS 的 `CASTGC/JSESSIONID` 等不发往 WPS。

完整逐请求说明和可运行原型见临时资料 `Temp\nwafu-login-spec\spec.md`、`final_flow.py`（不入库真实凭据）。原原型多次 live 通过。注意：同一账号短时间多客户端并发登录会触发 CAS 账号冻结/图形验证码；冻结不是代码错误，需等待解冻/串行登录。

**2026-12-22 10:49–10:51 最终复核**：CAS 风控冷却后，Rust SDK NWAFU 示例直登成功；CloudSync release `wps-inspect` 在无 Cookie、仅配置环境凭据时自动登录成功，并在故意提供失效 Cookie 时自动完成完整 NWAFU 重登后成功；Java SDK `NwafuLoginExample` 也直登成功（`userId=1662033382`, `Spaces=4`）。Go/Java/Rust 三条直登路径均完成 live 验证。

## 可分发的 NWAFU 滑块验证码自动识别（2026-12-22 补充）

NWAFU CAS 生产配置 `captchaSwitch=2` 为滑块拼图验证码（`checkNeedCaptcha.htl` 可能因失败次数返回 `isNeed:true`）。CloudSync 已在 `sdk/rust/src/captcha.rs` 实现纯 Rust、自包含的自动识别并集成到 `auth::nwafu`：

- 流程：`GET common/toSliderCaptcha.htl` → `GET common/openSliderCaptcha.htl`（返回 `bigImage`/`smallImage`/`tagWidth`/`yHeight`）→ 离线定位目标 x 并生成 19–22 点拟人轨迹 → `POST common/verifySliderCaptcha.htl`（`sign=encryptPassword(JSON.stringify({canvasLength,moveLength,tracks}), safeSecure)`，`safeSecure` 为 smallImage base64 解码后末 16 个 atob 字符；AES-128-CBC/PKCS7，随机16字符 IV + 64字符前缀）→ `errorCode:1` 后同会话重新解析轮换后的 `execution`/`pwdEncryptSalt` 再提交正确密码。
- 算法：alpha 轮廓/白色描边一维相关峰定位，不依赖浏览器、云 API 或模型；`moveLength = x0 * 280 / bigImageNaturalWidth`；等待 `sum(tracks[].c)` 后验证。
- 分发：`nwafu-captcha.exe`（`--open-json <challenge.json|->` 或 `--big <jpg> --small <png>`，输出 target/moveLength/tracks/payload/sign/waitMs）已随 CloudSync 安装包分发。Go/OpenList 与 Java SDK 当前内置流程尚未自动调用该 CLI/移植该逻辑；CAS 要求滑块时仍可能返回验证码错误，可直接调用此 CLI 或按同一协议移植。
- 证据：Python 同协议原型与 Rust SDK 均真实验证 `verifySliderCaptcha` 返回 `{"errorCode":1,"errorMsg":"success"}`；Rust 强制滑块 trace 后继续完成正确密码 + TOTP 登录（`user_id=1662033382`）。3 组真实图片夹具 + 5 项测试通过；仓库只含图片/签名，不含 Cookie/凭据。
- 边界：`captchaSwitch=1` 的 80×30 字符图形 OCR 尚未实现（当前生产为滑块）；设计参考 `nju-unified-auth`（MIT）的轨迹形状与加密调用顺序，独立实现，NOTICE 见 `CloudSync/sdk/captcha/NOTICE.md`。

## OpenList Go 实现

- `meta.go` 新增 `nwafu_username`、`nwafu_password`(secret)、`nwafu_totp_secret`(secret)；Cookie 可选，未配置 NWAFU 时行为不变。
- `nwafu_login.go` 纯 Go `net/http` 实现上述全流程（AES/TOTP/CSRF/选账号/login/验证）；`nwafu_cookie.go` 实现按 domain/path/Secure/expiry 的 cookie jar；`nwafu_relogin.go` 实现重登。
- `Init`：无 Cookie + NWAFU 凭据→直接登录；Cookie 失效且 grant_token 失败→完整 NWAFU 重登；运行时 401/userNotLogin/TokenInvalid→一次重登+重试；续期失败→完整重登，指数退避有界。
- 24 个 NWAFU 单测/模拟测试；`go test ./drivers/wps`、`go test -race ./drivers/wps`、`go vet ./drivers/wps` 通过。`nwafu_live_test.go` 由 `WPS_NWAFU_LIVE=1` + 环境变量控制。

## Rust / Java SDK

- **Rust** `CloudSync/sdk/rust` (`wps365-sdk`): `WpsClient` 文件操作/上传(rapid/block)/历史/cloudpush；`auth::nwafu` 纯 HTTP 直登；`Syncer` 两向同步（SQLite baseline、copy/latest/local/remote、删除开关、exclude、原子下载、上传验证）。CloudSync `src/wps` 已改为 SDK wrapper，`src/wps/sync.rs` 的 Windows Cloud Filter 编排调用 SDK。`cargo test -p wps365-sdk` 为 18 unit + 5 doctest 通过；CloudSync 现有 WPS mock/cloud 测试回归通过。
- **Java** `CloudSync/sdk/java`: `Wps365Client` 直接 API；`wps365://` NIO `FileSystemProvider`；`WpsFolderSync`；`NwafuLoginClient` + 自动重登；mock 19 tests、examples 编译、只读 live smoke 通过。

## 安全边界

- 凭据不写入仓库；日志/错误/Debug 输出脱敏 Cookie/密码/TOTP。
- 仅完整三项 NWAFU 字段启用直登；部分字段明确报错。
- 自动重登只在 cookie 缺失/认证失败/续期失败时触发；有界重试并等待 TOTP 新窗口，不无限循环。
