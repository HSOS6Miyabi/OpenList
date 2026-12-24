# 13. WPS 原生邮箱密码登录（非 NWAFU SSO）

日期：2026-12-22。

> OpenAPI：邮箱登录页/GeeTest 流程与相关验证端点已补入 [openapi/wps-native-openapi.yaml](openapi/wps-native-openapi.yaml)（`WPS Email/Password Login` 标签，Rev.5）；浏览器 helper 边界与自动重登规则见 `x-wps-research.login-flows-2026-12-22`。

## 结论

OpenList WPS 驱动现在支持 **WPS 原生账号邮箱/密码登录**（`account.wps.cn/v1/accountlogin`），与已有的 NWAFU 校园 SSO 直登并存：

- 未配置 Cookie、仅配置 `wps_email` + `wps_password` 时，`Init` 自动调用分发在 `tools/wps-email-login/` 的登录 helper，捕获 WPS 原生会话 Cookie，经 `islogin` 验证后持久化并启动既有 `grant_token` 续期。
- Cookie 过期/续期失败、运行时 401/`userNotLogin`/`TokenInvalid` 等认证失效时自动重登（有界，默认每次重登只调用 helper 一次；helper 自身含 headless→headed 一次回退），不会回退到 NWAFU。
- 仅 Cookie、仅 NWAFU、Cookie+NWAFU 的原行为不变；凭据优先级为 **Cookie > `wps_email`/`wps_password` > NWAFU SSO**（两者同时配置时使用原生邮箱登录，失败也不静默切 NWAFU；与 CloudSync Rust SDK 的约定一致）。

**Live 验证（2026-12-22 15:08–15:09 +08）**：Go 驱动经真实 helper + 真实 WPS 服务完成原生邮箱登录、`islogin` 双域验证、`grant_token` 续期、云盘分组读取，以及一次强制的运行时 401 → helper 自动重登 → 重试成功。详见“测试与 live 证据”。

## 为什么需要 helper

WPS 原生邮箱登录会在提交账号密码后弹出 **Geetest v4 滑块**；服务端要求的 `w` 参数由登录页自身混淆 JavaScript 生成，纯 HTTP 无法稳定复现。因此只能把“提交密码 + 解滑块 + 拿到会话”这一步交给真实浏览器：

- helper 是 `tools/wps-email-login/wps-email-login.mjs`（Node.js >= 20），通过 `playwright-core` 启动系统已安装的 Chrome/Edge。
- 滑块偏移由纯 JS 计算：从页面 canvas 取 `ImageData`，在 Node 中做 shape IoU + luminance correlation；**不再需要 Python/Pillow/numpy**，也不使用任何云 API/模型。
- 默认 headless；若 headless 被风控挑战/失败，helper 自动以 headed 重试一次；`--headed`（或 `WPS_HEADLESS=0`）可直接 headed。
- 独立 `pkg` 单文件 exe 打包尝试失败（`@yao-pkg/pkg` 6.27.0 node20-win-x64 基础包 404、源码构建补丁失败），当前分发形态为 `.mjs` + `playwright-core` 13.5 MB，无 exe。

helper 只输出会话 Cookie，不保存任何账户状态；OpenList 的单个 Go 二进制仍负责其余全部 HTTP 逻辑。helper 位于仓库/发行目录旁（`tools/wps-email-login`）而不是 embed 进二进制，原因是它需要 Node 运行时与系统浏览器；部署时需把该目录放在 OpenList 可执行文件旁（或配置路径/env），详见“分发与配置”。

## 配置

Addition 字段（`meta.go`）：

| 字段 | JSON | 说明 |
|---|---|---|
| `WPSEmail` | `wps_email` | WPS 原生账号邮箱（或手机号）。与 `wps_password` 同时填写即启用原生邮箱登录/自动重登。 |
| `WPSPassword` | `wps_password`（`secret:"true"`） | WPS 原生账号密码；只通过环境变量 `WPS_PASSWORD` 传给本地 helper，不写 argv/日志。 |
| `WPSEmailHelper` | `wps_email_helper` | 可选：helper 文件（`.exe` 或 `.mjs`）或所在目录。 |
| `WPSEmailHeaded` | `wps_email_headed`（bool，默认 `false`） | `true` 时给 helper 传 `--headed`；默认 headless，helper 内部仍会自动 headed 回退。 |

环境变量回退：

- 凭据：Additions 未填时读取 `WPS_EMAIL` / `WPS_PASSWORD`（字段优先）。
- helper 路径：`OPENLIST_WPS_EMAIL_HELPER` → `WPS_EMAIL_HELPER` → `WPS_EMAIL_HELPER_DIR`（`wps_email_helper` 字段优先）。
- helper 运行环境：`WPS_NODE`（Node 可执行文件）、`WPS_BROWSER_PATH`（Chrome/Edge）、`WPS_HEADLESS=0`（headed）、`WPS_DRAG_DX`（调试）等原样透传给子进程。

helper 发现顺序（`wps_email_login.go`）：

1. `wps_email_helper` 字段（文件或目录）；
2. `OPENLIST_WPS_EMAIL_HELPER` / `WPS_EMAIL_HELPER` / `WPS_EMAIL_HELPER_DIR`；
3. 可执行文件旁的 `tools/wps-email-login/`、`wps-email-login/`；
4. 工作目录（仅当前目录本身，**不再向上搜索父目录**）下的 `tools/wps-email-login/`、`wps-email-login/`。

目录内优先 `wps-email-login-helper.exe` / `wps-email-login.exe`，其次 `wps-email-login.mjs`。`.mjs` 通过 `node`（或 `WPS_NODE`）运行；其它可执行文件直接运行。

**信任边界（M5）**：自动发现的 helper 会以 `WPS_EMAIL`/`WPS_PASSWORD` 环境变量收到明文密码并在本机执行。显式 `wps_email_helper`/环境变量最优先；为避免从不可信目录启动时误用父目录中植入的 helper，自动发现只检查**可执行文件旁**与**当前工作目录**（不遍历父目录）。若从包目录（如 `go test ./drivers/wps`）或不可信目录启动，请显式设置 helper 路径（live 测试默认显式指向 `../../tools/wps-email-login`）或把 helper 放到可执行文件旁。显式配置的路径不存在时直接报错，**不会**静默回退到 env/自动发现的其他 helper（避免 stale path 被替换执行）；实际使用的 helper 路径会以 Info 日志输出，便于核对是否过期路径。

部分字段错误：只填 `wps_email` 或只填 `wps_password` 时 `Init` 在创建 client 前返回 `wps email credentials incomplete: wps_email and wps_password are both required`，不会发起请求。既有 NWAFU 部分字段错误消息保持原样（NWAFU 不完整优先报告）。

## 登录与重登流程

1. **helper 调用**：`exec.CommandContext` 启动 helper，参数仅 `--cookie-out <临时文件>`（headed 时加 `--headed`）；`WPS_EMAIL`、`WPS_PASSWORD` 仅通过子进程环境传入；stdout 最多 1 MiB、stderr 最多 64 KiB；**整体 240s 预算**（即使调用方传入无 deadline/更长 deadline 的 context 也在 `wpsEmailLoginViaHelper` 内兜底；与 CloudSync Rust SDK 的 240s 一致），其中 helper 进程最多 `227s = 240s − taskkill 5s − WaitDelay 8s`，为清理留出余量，保证 `Run` 在 240s 预算内返回；使用 `os.MkdirTemp("openlist-wps-email-*")` 隔离 cookie 文件并在返回后删除。**进程树有界（M3）**：`cmd.Cancel` 在超时/取消时杀整棵进程树（Windows `taskkill /T /F /PID`，Unix `Setpgid` + `kill(-pgid)`），`cmd.WaitDelay=8s` 兜底持有 stdout/stderr 管道的后代进程，`taskkill` 自身限时 5s 并回退 `Process.Kill()`；`.cmd`/`.bat` 通过 `cmd.exe /d /s /c` 显式命令行（`SysProcAttr.CmdLine`，支持带空格路径）同样走该取消/WaitDelay 路径，因此 `Run` 不会因 `.cmd` 子进程/Chrome 管道无限阻塞。
2. **输出/文件校验**：stdout 必须是 `{"result":"ok",...}` JSON；Cookie 文件必须存在、非空、≤128 KiB、无控制字符（防 header 注入）、可被 `pkg/cookie.Parse` 解析、包含非空 `wps_sid`。stderr 诊断在进入错误信息前用 `redactWPSEmailDiagnostics` 脱敏密码、邮箱与 `wps_sid/kso_sid/rtk/rtk_p/itk/csrf/_ku/cv/uid/token/ticket` 值，并截断为末尾 600 rune。
3. **islogin 验证 + 持久化**：临时把候选 Cookie 放入内存，用既有 `https://account.kdocs.cn/api/v3/islogin` 验证 `result=ok`；成功才 `saveWpsDriverStorage` 并返回按 `nexp/exp` 计算的续期延迟；失败则**恢复旧 Cookie** 且不保存（不会用坏会话覆盖可用会话）。不直接改 `d.login`，`Init` 在登录后重新查询 islogin 填充登录态，避免运行时重登与 `isPersonal()` 的并发读写。
4. **续期**：沿用既有 `refreshSession`（`account.wps.cn/passport/secure/api/grant_token` + Set-Cookie 合并/持久化）；原生会话的路径限定 `rtk/rtk_p/itk` 在完整 Cookie 头中保留并由既有轮换逻辑处理。
5. **自动重登**：
   - `Init` 无 Cookie：先 helper 登录，再 islogin + 主动 `grant_token`；
   - `Init` Cookie 失效且 `grant_token` 失败：helper 重新登录 → islogin 重查；
   - `Init` Cookie 仍有效但主动续期失败：尝试 helper 登录；若失败保留仍有效的 Cookie（与 NWAFU 行为一致，只告警）；
   - 运行时 API 返回 401 或 `wpsResponseAuthExpired` 识别到的 `userNotLogin`/`notLogin`/`tokenexpired`/`invalidtoken` 等：resty retry condition 调用一次 helper 重登并用新 Cookie 重放请求（同一请求用 `nwafuReloginAttemptKey` 防循环；`islogin` 与 `grant_token` 路径不进入该重试）；
   - 续期循环 `grant_token` 失败：调用一次 helper 重登；失败进入既有 30s 起、指数退避到 15min 的续期重试；`Drop`/`stopRenewal` 取消循环并取消 helper 子进程 context。
6. **有界与去重**：`wpsEmailLoginMaxAttempts=1`（helper 自身已含一次 headed 回退；测试可调大验证重试循环）；`emailMu` 串行化所有 helper 调用；重登入口 `wpsEmailRelogin(ctx, staleCookie)` 在拿到锁后若发现 Cookie 已被其他 goroutine 替换则直接跳过 helper，避免并发 401 触发多次浏览器登录。`wps_email_headed`/`wps_email_helper` 由 `WPSEmailHeaded`/`WPSEmailHelper` 字段控制。

`nwafu_relogin.go` 的 `enableNWAFUAutoRelogin` 保留为兼容别名；新增 `enableAutoRelogin` / `wpsAuthRetryCondition` 在两种凭据模式下统一安装重试条件；`enableNWAFUAutoRelogin` 旧测试无需改动。`wpsLoginDisplayMethod()` 用于日志中标注 `WPS email/password` 或 `NWAFU`。

## 分发与配置（tools/wps-email-login）

仓库内复制了可分发 helper（无 Cookies/captures/诊断脚本）：

| 文件 | 说明 |
|---|---|
| `tools/wps-email-login/wps-email-login.mjs` | 入口；SHA-256 `ECF4F80B86C07C8575FC6A259370F8D5A7E0C21AE3FB1B14FEDB675559593CC6`（18,532 字节，与 CloudSync 复制件一致）。 |
| `tools/wps-email-login/node_modules/playwright-core/` | 运行时依赖 `playwright-core@1.66.1`（Apache-2.0，约 13.5 MB），无需 `npm install`。 |
| `tools/wps-email-login/package.json`、`package-lock.json` | 依赖锁定信息。 |
| `tools/wps-email-login/spec.md` | 原生邮箱登录协议/逆向记录（无真实密码或 Cookie 值）。 |
| `tools/wps-email-login/README.md` | helper 用法、要求、集成与限制。 |
| `tools/wps-email-login/.gitignore` | 根 `.gitignore` 全局忽略 `*.json`/`*.exe`；该文件用 `!package.json`、`!node_modules/playwright-core/**/*.json` 等重新纳入分发所需 JSON（`git ls-files --others --exclude-standard tools/` 可见 131 个文件）。 |

运行要求：Node.js >= 20 + 系统 Chrome/Edge（标准安装位置；或 `WPS_BROWSER_PATH`）。不需要 Python、Playwright 浏览器下载、npm 安装或联网云 API；第一次登录仍由 helper 访问 WPS 官方页面完成。

helper 运行时可能在自身目录生成 `captures/run-*/`（滑块图与 `offset.json` 调试）或 `captures/timeout-*.png`；已由 `tools/wps-email-login/.gitignore` 忽略，不含凭据/Cookie，可随时删除。本次 live 后已清理，不随仓库分发。

部署：把 `tools/wps-email-login/` 放在 OpenList 可执行文件旁的 `tools/` 下可自动发现；或设置 `wps_email_helper`/`WPS_EMAIL_HELPER` 指向 `.mjs` 或目录（从仓库根目录运行 `go run .` 时当前工作目录的 `tools/wps-email-login` 也可自动发现）。从其他目录/包目录启动时请显式配置路径（自动发现只查可执行文件旁与当前工作目录，不查父目录）。也可设置 `WPS_EMAIL`/`WPS_PASSWORD` 环境变量 + `--headed` 环境（`WPS_HEADLESS=0`）运行。`.mjs` 需要 `node` 在 `PATH` 中，或设置 `WPS_NODE`。

## 测试与 live 证据

新增离线测试（`wps_email_login_test.go` + `wps_email_flow_test.go` + `wps_email_live_test.go`）：

- helper 子进程契约（用 Go 测试二进制 re-exec 充当 fake helper，无需 Node/浏览器）：环境凭据传递、`--cookie-out` 临时文件与清理、stdout JSON、stdout 单行/带噪声容错、非零退出、stderr 脱敏、超时、空/缺/坏/换行注入 Cookie 拒绝、`result != ok` 拒绝；`.mjs` 经 `WPS_NODE` 的 Node 调用路径与 `--headed` 参数顺序。
- helper 发现：显式缺失/目录优先 exe/env/工作目录自动发现/Node 缺失提示；父目录不被搜索；显式 stale 路径不静默回退（报错）。
- 进程树/超时清理（M3）：直接 exe 与 `.cmd`（含空格路径）helper 各启动一个继承 stdout/stderr 的孙进程写心跳；超时后 `wpsEmailLoginViaHelper` 在截止时间 + 清理宽限内返回 `timed out`，心跳停止增长（整棵进程树被杀死）；另校验 `cmd.WaitDelay` 与非空 `Cancel` 钩子。
- `Init`：无 Cookie+env 凭据+env helper 的真实 fake 子进程端到端；字段路径；过期 Cookie+grant_token 失败→helper 回退；有效 Cookie 续期失败→helper 回退；有效 Cookie 不调用 helper；部分字段报错；helper 失败/过期 Cookie+helper 失败时 Cookie 保留、不落盘、不启动续期。
- 偏好：两者都配置时原生邮箱优先且不触发 NWAFU；邮箱失败也不回退 NWAFU。
- 验证失败回滚：候选 Cookie 被 islogin 拒绝时恢复旧 Cookie、不保存。
- 运行时：401 → 一次 helper 重登 → 重试成功；helper 失败时最多一次且不循环；并发两个重登只调用 helper 一次；续期循环 `grant_token` 失败→helper 重登；helper 失败时保持退避且可停止；配置的 2 次重试上限与第二次成功；已取消 context 不调用 helper。
- 解析/脱敏：`normalizeWPSEmailCookie`、`parseWPSEmailHelperOutput`、`redactWPSEmailDiagnostics`、`tailRunes`。

命令与结果（2026-12-22）：

```text
go test ./drivers/wps -count=1                 # 通过（含既有 44 NWAFU 测试与 renew/teams）
go test -race ./drivers/wps -run 'TestWPSEmail|...' -count=1   # 通过
go vet ./drivers/wps                           # 通过（无输出）
```

新增离线测试共 27 个顶层测试（含子测试；`.cmd` 超时测试仅 Windows 运行）；`TestWPSEmailLiveLogin` 默认跳过。

**Live（gated）**：`WPS_EMAIL_LIVE=1 WPS_EMAIL=... WPS_PASSWORD=... go test ./drivers/wps -run '^TestWPSEmailLiveLogin$' -v -count=1`（凭据仅来自环境变量，不写入仓库）。两次运行：

1. 15:08：helper 40.49s 成功（userid `1662033382`，`loginmode="email:n***o@nwafu.edu.cn"`，cookie 1400 字节）；`Init` 40.87s 完成；捕获 13 个 Cookie：`rtk,rtk_p,itk,csrf,_ku,cid,coa_id,cv,exp,kso_sid,nexp,uid,wps_sid`；`islogin` 对 `account.wps.cn` 与 `account.kdocs.cn` 均 HTTP 200 `result:ok`；云盘分组 4 个（`我的企业文档`、`自动备份`、`MoeTeam`、`数据集`）；`grant_token` 主动续期成功（下一次 36h）；成功后 `islogin` 仍 200。`helper invocations=1`。
2. 15:09（`WPS_EMAIL_LIVE_RELOGIN=1`）：helper 首次 13.45s 成功；随后将内存 Cookie 强制置为无效 → `getGroups` 收到 401 → retry condition 调用 helper 第二次（14.39s，Cookie 1428 字节）→ 日志 `detected expired WPS session (HTTP 401), WPS email/password re-login succeeded; retrying GET .../groups/private` → 重试成功返回 4 个分组；`helper invocations=2`。

未在仓库保存任何真实 Cookie、密码或 TOTP；`artifacts/`、`captures/` 仅存在于临时 helper 目录，未复制进仓库。

## 安全边界

- 密码只经子进程环境变量传入 helper，不出现在 argv、URL、日志或错误信息中；错误诊断使用脱敏后的 stderr 片段。
- 自动发现只从可执行文件旁与当前工作目录查找 helper；接受自动发现即表示信任该位置（密码会经环境变量交给该 helper）。从不可信目录启动时请显式配置 helper；显式路径失效直接报错不回退；使用中的 helper 路径写入 Info 日志。
- Cookie 仅写入 `0700` 级临时目录下的 `--cookie-out` 文件（helper 原子写），读取校验后立即删除临时目录；不落盘到仓库。
- 仅当 islogin 验证成功才持久化新 Cookie；失败恢复旧 Cookie。
- 自动重登仅在 Cookie 缺失/失效/grant_token 失败/运行时认证错误时触发，且每次重登有界；并发请求复用同一新会话。
- `WPS_EMAIL`/`WPS_PASSWORD` 作为环境回退可能与宿主环境变量同名；若在导出这两个变量的 shell 中跑整个 `drivers/wps` 包测试，既有 NWAFU 测试会因凭据优先级切换路径，请用 `-run '^TestWPSEmailLiveLogin$'`（本项目 live 命令即如此），或在测试 env 中清空它们。

## 已知限制

- helper 依赖本机浏览器会话语义：无桌面/无 Chrome/Edge 的最小容器无法登录；此时需预置 Cookie 或改用 NWAFU 模式。
- 仅针对当前观测到的 Geetest v4 滑块（当前生产）。若 WPS 更换验证码类型/页面结构、或 headless/headed 均被挑战，helper 返回失败诊断；需重试，避免高频重复登录触发风控。
- 默认 headless 被挑战时 helper 会弹一次可见浏览器窗口（有桌面会话的环境可用；服务进程可能没有交互式桌面，需保证 Chrome 可在该会话启动，或提前设置 `wps_email_headed`/`WPS_HEADLESS=0` 并运行在有桌面的会话）。
- 超时/取消时会杀整棵 helper 进程树（`taskkill /T` / Unix 进程组）并用 `WaitDelay` 兜底；极端情况下（`taskkill` 不可用且后代已脱离进程树/持有管道）仍可能残留 Chrome 进程或最多多等 `WaitDelay`（8s）后返回。helper 正常路径会在 finally 关闭浏览器。
- helper 为外部 `.mjs` + 13.5 MB `node_modules/playwright-core`，未嵌入单个 OpenList 二进制；部署需带 `tools/wps-email-login/`，或设置 `wps_email_helper`。独立 exe 暂不可用。
- 原生邮箱登录与 NWAFU 登录是同一 WPS 账号的两条入口（本次账号 `userid` 均为 `1662033382`）；WPS 可能仍对重复登录做风控挑战，需控制调用频率。
- Go 的 `wps_email_headed`（默认 false）与 CloudSync Rust 的 `wps_email_headless`（默认 true）命名方向不同，语义一致；跨端配置时注意。

## 改动文件

- 新增：`drivers/wps/wps_email_login.go`、`wps_email_process_windows.go`、`wps_email_process_unix.go`、`wps_email_login_test.go`、`wps_email_flow_test.go`、`wps_email_live_test.go`、`docs/13-wps-email-password-login.md`、`tools/wps-email-login/**`。
- 修改：`drivers/wps/meta.go`（4 个字段）、`driver.go`（`emailMu`、`Init` 凭据分支与回退、统一 `enableAutoRelogin`）、`nwafu_relogin.go`（统一重试条件/重登、保留 `enableNWAFUAutoRelogin` 别名）、`renew.go`（续期失败时邮箱重登）、`docs/README.md`（文档索引）。

## 复审修复（task-20，2026-12-22）

- **M3**：`wps_email_process_windows.go`（`taskkill /T /F /PID` + 5s 限时 + `Process.Kill` 回退；`.cmd/.bat` 用 `SysProcAttr.CmdLine` 显式引号命令行支持空格路径）、`wps_email_process_unix.go`（`Setpgid` + `kill(-pgid)`）；所有 helper 变体统一设置 `Cancel` 与 `WaitDelay=8s`；`wpsEmailLoginViaHelper` 自身兜底 240s 总预算（helper 227s + 清理 13s）。新增进程树超时测试（exe + `.cmd`）。
- **M5/Low**：自动发现移除父目录遍历（仅显式/环境 → 可执行文件旁 → 当前工作目录），文档化信任边界；显式路径缺失直接报错且不回退；记录实际使用的 helper 路径日志；新增父目录不搜索、stale 显式路径不回退测试；live 测试改为显式指向仓库 helper。Rust/Java/internal/mount 未改动（Rust M1/M2/M4 由其他修复处理）。
