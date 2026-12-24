# 11. NWAFU 直接登录与 WPS365 SDK

日期：2026-12-22。

> OpenAPI：本流程的 CAS 与 WPS 交接端点已补入 [openapi/wps-native-openapi.yaml](openapi/wps-native-openapi.yaml)（`NWAFU SSO & Captcha` 标签，Rev.5）；机器可读步骤、滑块/图片验证码与自动重登摘要见 `x-wps-research.login-flows-2026-12-22`。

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
- 分发：`nwafu-captcha.exe`（`--open-json <challenge.json|->` 或 `--big <jpg> --small <png>`，输出 target/moveLength/tracks/payload/sign/waitMs）已随 CloudSync 安装包分发。OpenList Go 已把同一算法与登录状态机**纯 Go 内置**，CloudSync Java SDK 也已内置纯 Java 实现（`NwafuSliderCaptcha`，JDK17 `ImageIO` + `javax.crypto`）；三端均无需外部 CLI（见下节）。
- 证据：Python 同协议原型与 Rust SDK 均真实验证 `verifySliderCaptcha` 返回 `{"errorCode":1,"errorMsg":"success"}`；Rust 强制滑块 trace 后继续完成正确密码 + TOTP 登录（`user_id=1662033382`）。3 组真实图片夹具 + 5 项测试通过；仓库只含图片/签名，不含 Cookie/凭据。
- 边界：`captchaSwitch=1` 的 80×30 字符图形 OCR 尚未实现（当前生产为滑块）；设计参考 `nju-unified-auth`（MIT）的轨迹形状与加密调用顺序，独立实现，NOTICE 见 `CloudSync/sdk/captcha/NOTICE.md`。

## OpenList Go 内置滑块求解（2026-12-22）

- **纯 Go、随单个 OpenList 二进制分发**：`nwafu_captcha.go` 仅用标准库（`image/jpeg`、`image/png`、`crypto/aes`、`crypto/cipher`、`crypto/rand`）解码图片、定位孔洞、生成轨迹、派生 `safeSecure` 并生成 `sign`；无 CGO、无外部 CLI、无 OCR 模型或云 API。
- 图像定位与 Rust 版同算法：smallImage alpha>128 取拼图块轮廓，bigImage 取 `min(R,G,B)` 亮度，对每个候选 x 计算“轮廓均值 − 外环 2–4px 均值”，取峰值；`moveLength = x*280/bigImageNaturalWidth`（兼容 590×360 与 500×332 等自然尺寸）。
- 轨迹：19–22 个点，smoothstep 缓动 ±0.4% 抖动，`a` 单调不减、中间为整数、末点为浮点 `moveLength`，`b∈{-1,0,1}`、末点 `b=0`，`c` 为 45–85 / 28–38 / 70–160 / 400–700ms；`verifySliderCaptcha` 前真实等待 `sum(c)`。
- 登录集成：`nwafu_login.go` 在每次密码 POST 前调用 `checkNeedCaptcha`（失败时降级为不预检，由 401 决定）；`isNeed:true` 时 `toSliderCaptcha → openSliderCaptcha → 求解 → 等待 → verifySliderCaptcha`；若密码 POST 返回带 `pwdFromId` 刷新表单的验证码错误/预检失败后的非凭据歧义错误，则从 401 表单**重新解析轮换后的 `execution`/`pwdEncryptSalt`/`lt`**，强制求解新滑块后重试（最多 3 次密码尝试）。明确“用户名或密码错误/密码有误/密码错误”不重试，避免消耗错误次数额度；`checkNeedCaptcha` 为 true 而关闭自动求解时明确报错。
- 自动重登：`nwafu_relogin.go` 共用 `nwafuLogin`，因此运行时 401/userNotLogin 自动重登、续期失败重登均自动经过同一滑块求解流程（无需额外代码分支）。
- 配置（环境变量，见 `nwafu_captcha_login.go`）：默认开启；`NWAFU_CAPTCHA_SLIDER=off|0|false|no|disabled` 关闭；`NWAFU_CAPTCHA_FORCE=1` 强制先解一次滑块自检；`NWAFU_CAPTCHA_TRACE=1` 输出孔洞 x/y、score、尺寸、moveLength、waitMs 与 verify 返回（不含任何凭据/Cookie/签名）；`NWAFU_CAPTCHA_MAX_ATTEMPTS=1..10` 控制每次登录最多尝试的新挑战数（默认 3，失败有界且不再由外层重复放大）。
- 测试：3 组真实夹具复制于 `drivers/wps/testdata/nwafu_captcha/`（case1 x=234/y=152/piece90；case2 x=215/y=115/piece90；case3 x=221/y=106/piece82，含 500×332 大图），覆盖定位、safeSecure 派生（最后 16 atob 字符按 UTF-8）、AES-CBC/PKCS#7 签名服务端视角解密、随机盲/IV、轨迹形状与 JSON 字段顺序/浮点格式；mock 覆盖强制滑块登录、只在 401 后要求滑块并在刷新 execution/salt 上重试、预检失败降级与歧义错误重试、错误密码不重试、挑战被拒后换新图、尝试次数有界、关闭开关、trace 脱敏、自动重登要求滑块、TOTP 单次窗口等。
- **Live 证据（2026-12-22 13:05 +08，单次串行强制滑块登录）**：`WPS_NWAFU_LIVE_CAPTCHA=1 NWAFU_CAPTCHA_FORCE=1 NWAFU_CAPTCHA_TRACE=1 go test ./drivers/wps -run '^TestNWAFULiveCaptchaLogin$' -v -count=1` → 第 1 张挑战 `hole x=255 y=199 score=53.9 moveLength=121.017 waitMs=1284` 被 `verifySliderCaptcha` 拒绝（`errorCode:0`）；同一登录内自动换新挑战 `hole x=195 y=152 score=154.3 moveLength=92.542 waitMs=1460` → `{"errorCode":1,"errorMsg":"success"}` → 正确密码 + TOTP 通过 → 捕获 14 个 WPS Cookie（含 `wps_sid`/`kso_sid`/`rtk`/`rtk_p`/`itk`）→ `account.wps.cn/api/v3/islogin` 返回 `result=ok, userid=1662033382, companyid=619603640`。未提交错误密码；未保存 Cookie/凭据。
- 边界：滑块求解依赖“拼图块 alpha 顶边 = 孔洞顶边”的生成器特性与白色描边峰；live 首张弱峰挑战（score≈54）被拒后由有界换图重试恢复（本次 1 次重试成功），极端低对比/布局变化仍可能全部失败并返回明确 `cas-captcha` 错误；`captchaSwitch=1` 的字符图像识别由 OpenList 的分布式原生 YOLO helper 补充（见下节与 `tools/captcha-yolo/README.md`；生产当前为滑块）。
- **Java SDK 对应实现**：`CloudSync/sdk/java/src/main/java/com/cloudsync/wps/auth/NwafuSliderCaptcha.java`（纯 JDK17，无第三方依赖），接入 `NwafuLoginClient` 直登/自动重登；23 项测试（含夹具/签名/mock 401 重试/强制/关闭/错误密码不重试）通过；2026-12-22 13:05 强制滑块 live：`hole x=341 y=23 score=68.4 → verify errorCode=1 → Signed in userId=1662033382, Spaces=4`。

## OpenList Go 实现

- `meta.go` 新增 `nwafu_username`、`nwafu_password`(secret)、`nwafu_totp_secret`(secret)；Cookie 可选，未配置 NWAFU 时行为不变。
- 另新增 WPS 原生邮箱/密码登录（非 NWAFU SSO，`wps_email`/`wps_password`/`wps_email_helper`）；与 NWAFU 同时配置时原生邮箱优先，详见 [13-wps-email-password-login.md](13-wps-email-password-login.md)。
- `nwafu_login.go` 纯 Go `net/http` 实现上述全流程（AES/TOTP/CSRF/选账号/login/验证），内置滑块预检/求解/401 刷新重试；`nwafu_captcha.go` + `nwafu_captcha_login.go` 为纯 Go 求解器与验证流程；`nwafu_cookie.go` 实现按 domain/path/Secure/expiry 的 cookie jar；`nwafu_relogin.go` 实现重登（共享带滑块的 `nwafuLogin`）。
- `Init`：无 Cookie + NWAFU 凭据→直接登录；Cookie 失效且 grant_token 失败→完整 NWAFU 重登；运行时 401/userNotLogin/TokenInvalid→一次重登+重试；续期失败→完整重登，指数退避有界。
- 44 个 NWAFU 测试（42 个离线单测/模拟测试 + 2 个 live 门控），另有 renew/teams 等驱动测试；`go test ./drivers/wps`、`go test -race ./drivers/wps`、`go vet ./drivers/wps` 通过。`nwafu_live_test.go` 由 `WPS_NWAFU_LIVE=1` / `WPS_NWAFU_LIVE_CAPTCHA=1` + 环境变量控制，凭据只从环境变量读取。

## Rust / Java SDK

- **Rust** `CloudSync/sdk/rust` (`wps365-sdk`): `WpsClient` 文件操作/上传(rapid/block)/历史/cloudpush；`auth::nwafu` 纯 HTTP 直登；`Syncer` 两向同步（SQLite baseline、copy/latest/local/remote、删除开关、exclude、原子下载、上传验证）。CloudSync `src/wps` 已改为 SDK wrapper，`src/wps/sync.rs` 的 Windows Cloud Filter 编排调用 SDK。`cargo test -p wps365-sdk` 为 18 unit + 5 doctest 通过；CloudSync 现有 WPS mock/cloud 测试回归通过。
- **Java** `CloudSync/sdk/java`: `Wps365Client` 直接 API；`wps365://` NIO `FileSystemProvider`；`WpsFolderSync`；`NwafuLoginClient` + 自动重登；mock 19 tests、examples 编译、只读 live smoke 通过。

## 安全边界

- 凭据不写入仓库；日志/错误/Debug 输出脱敏 Cookie/密码/TOTP。
- 仅完整三项 NWAFU 字段启用直登；部分字段明确报错。
- 自动重登只在 cookie 缺失/认证失败/续期失败时触发；有界重试并等待 TOTP 新窗口，不无限循环。

## OpenList：原生 ONNX Runtime YOLO 图像验证码（captchaSwitch=1，2026-12-22 补充）

- 分发：`tools/captcha-yolo/` 复制了 `bin/nwafu-captcha-yolo.exe`（原生 ONNX Runtime 1.31，静态链接 ORT core，无需 Python/pip）、`bin/nwafu-captcha-yolo.cmd`（优先 exe）、`DirectML.dll`、`onnxruntime_providers_cuda.dll/shared.dll`、`models/nwafu-captcha-yolo.onnx`、`models/metadata.json`、`native/` Rust 源码、上游 README 与 NOTICE/AGPL-3.0/MIT 许可证；总计约 141 MiB（~148 MB，其中 CUDA provider 93.8 MB）；`tools/captcha-yolo/.gitignore` 用否定规则让根 `.gitignore` 的 `*.exe`/`*.dll`/`*.json` 不忽略该运行时分发。CPU 推理只需要 exe + 模型。模型为 YOLO11n 微调（55 类字符集、固定 4 字符、80×30 输入），上游留出集 28/30 整串（93.3%）。
- 代码：`nwafu_captcha_image.go`（`captchaSwitch` 解析、getCaptcha 下载/JPEG 校验、私有临时文件、helper 解析与一次性执行、JSON `text` 4 位 ASCII 字母数字校验、provider 选择、错误包装）、`nwafu_captcha_image_exec_windows.go`（`.exe` 直接执行；`.cmd/.bat` 使用显式 `cmd.exe /d /s /c` 引用规则，支持含空格路径）、`nwafu_captcha_image_exec_unix.go`（其他平台直接执行自定义 helper）。`nwafu_login.go` 在每次密码 POST 前从**当前**登录页解析 `captchaSwitch`（缺失默认 2）：=1 时走 `getCaptcha.htl → 临时 JPEG → helper <img> --json --provider auto → captcha 表单字段`；≠1 时完全保留原纯 Go 滑块流程。401 刷新表单后重新解析 `captchaSwitch`/`execution`/`lt`/`pwdEncryptSalt` 并强制重新求解（图像模式必取新图）；密码尝试次数由 `NWAFU_CAPTCHA_MAX_ATTEMPTS` 约束（默认 3）。明确密码错误不重试。
- 配置：Addition 字段 `nwafu_captcha_yolo_cmd`（可填 exe/.cmd 或含标准 helper 的目录）> `NWAFU_CAPTCHA_YOLO_CMD`（别名 `OPENLIST_NWAFU_YOLO`）> 可执行文件旁/当前工作目录 `tools/captcha-yolo/bin/nwafu-captcha-yolo.exe`（其次 `.cmd/.bat`）。`NWAFU_CAPTCHA_YOLO_PROVIDER=auto|cpu|dml|cuda|winml` 默认 `auto`（CUDA→DirectML→CPU），随 `--provider` 传给 helper 并继承环境；`NWAFU_CAPTCHA_YOLO_MODEL` 原样传给 native；`NWAFU_CAPTCHA_IMAGE=off|0|false|no|disabled` 关闭图像模式并明确报错；`NWAFU_CAPTCHA_TRACE=1` 记录识别文本/置信度/provider/fallback（不含凭据）。无效 provider 在调用 helper 前报错。
- 内存：每次求解启动一个短生命周期进程，运行结束即退出；OpenList 不持有 session/常驻 helper。上游测量：加载 session 后 working set 41.8 MiB，`release()` 后 0.14 MiB；一次性进程 exit 由 OS 回收全部内存。CPU 冷启动约 0.3–0.8 s（auto 先探测失败的 CUDA/DML），推理约 15 ms；helper 退出码 3 表示显式 provider 失败，stdout 非 JSON/非 4 位答案/缺失 helper 均返回不可重试 `cas-captcha` 错误并清理临时文件。
- 测试：`go test ./drivers/wps -count=1` 全通过（14.0 s），保留所有滑块回归测试；新增 `nwafu_captcha_image_test.go` 覆盖 switch 解析/默认 2、4 位答案校验、配置与 provider、helper 路径优先级/自动发现（exe 旁 > cwd）、伪 helper 子进程 + mock 的 switch=1 成功、首答错误→401 刷新→新图→成功、预检 false 后 401 刷新→新图→成功、`NWAFU_CAPTCHA_MAX_ATTEMPTS=2` 有界、`NWAFU_CAPTCHA_IMAGE=off`、缺失 helper、无效 provider、strict exit 3、非 JSON、非法答案、helper 参数 `--json --provider auto|cpu`、临时文件清理。伪 helper 为测试二进制经带空格目录的 `.cmd`/`.sh` wrapper 真实子进程调用（Windows 上验证了 cmd 引用）。
- 原生 helper 证据（2026-12-22）：通过 Go 调用的原生 exe 在真实样本 `img_0000.jpg → jxrx`（conf 0.979）、`img_0001.jpg → XpiE`（conf 0.910）与标签一致；抽查 12 张真实样本 12/12 整串（48/48 字符），CPU 推理约 15 ms，`provider_used=cpu`，`fallback_reason` 记录 cublasLt64_13.dll 缺失与 DML 无设备。live 无登录 `GET getCaptcha.htl` 返回 HTTP 200 JPEG（1803 字节，FF D8 FF E0），原生 helper 识别 `Bash`（confidence 0.961，15.5 ms）。
- Live 回归：生产登录页当前 `captchaSwitch = "2"`；`NWAFU_CAPTCHA_FORCE=1` 强制滑块 live 登录通过（第 1/2 张滑块被拒，第 3 张 `errorCode=1` → 正确密码+TOTP → 捕获 14 个 WPS Cookie，`islogin result=ok`）。生产 switch=1 无法在不改服务端的情况下触发，switch=1 登录状态机由 mock + 伪 helper 与原生 helper 真实 JPEG 分开验证；未声称完成生产 switch=1 端到端登录。
- 边界：native exe 仅 Windows x64；DirectML/CUDA 已编译并接入 provider 选择但本机无 GPU，只实测 CPU（CUDA 需 NVIDIA 驱动 + CUDA 13/cuDNN 9 运行时；`winml` 不是 ORT EP，显式使用 `dml`）；模型权重为 AGPL-3.0（见 `tools/captcha-yolo/NOTICE.md`）；不改 CloudSync 文件。
