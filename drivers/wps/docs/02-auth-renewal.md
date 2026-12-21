# 02. WPS Cookie 会话与自动续期

## 1. 问题与协议来源

驱动原来只做两件事：

1. `Init` 用配置的 `Cookie` 请求 `GET https://account.kdocs.cn/api/v3/islogin` 检查登录类型；
2. 每个业务请求原样带同一个 `Cookie` 头。

它不解析响应 `Set-Cookie`，不保存服务端更新的会话，也不在运行期间重新认证。因此浏览器签发的 `exp`/`nexp` 等元数据过期后，即使服务端仍允许续期，驱动也不会主动延长会话。

本机原生模块 `kaccountsdk.dll` 与 kdocs Web 前端的账户 SDK 指向同一个刷新端点。驱动采用两者共有的公开 HTTP 行为，而不是依赖本机安装。

## 2. 原生 `kaccountsdk.dll` 证据

以下地址为 `kaccountsdk.dll` 的镜像 VA（ImageBase `0x10000000`）；IDA 完整分析很慢，主要证据来自 Capstone 精确反汇编、交叉引用和字符串/PE 表。

### 2.1 请求构造

函数 `kacctoutsdk::AccountRequestBuilder::buildUpdateDataRequest`，入口 `0x100509F0`。请求类型 `30`（`0x1e`）分支：

- 分支位于 `0x10050B25`，先调用 `0x1003BC20(account)` 检查账户能力；读取 `bNeedUpdateAuthInfo` 等标志，失败走 `unsupport authinfo`（`0x10050C13`）。
- `0x10050B3D` 压入字面量 `refresh_token`，`0x10050B51` 压入 `grant_type`。
- 调用 `QJsonObject::insert` 将 `"grant_type"` 映射到 `"refresh_token"`；`QJsonDocument::toJson(..., Compact=1)`（`0x10050BAE`）生成无空格紧凑 JSON。
- `0x10050BF3` 设置路径 `/passport/secure/api/grant_token`。

因此原生请求语义为：

```http
POST /passport/secure/api/grant_token HTTP/1.1
Content-Type: application/json
Cookie: <WPS session cookies>

{"grant_type":"refresh_token"}
```

要点：

- 请求体只有 `grant_type=refresh_token`，没有把 `refreshToken` 字段放入 JSON；认证凭据来自 `Cookie`（`wps_sid`/`kso_sid` 等）。
- 构建器本身未添加 `X-Pop-Token`、`WPS-1/WPS-2` 签名、`Authorization` 或自定义业务头。`X-Pop-Token` 在 `/passport/secure/api/switch_user` 构建分支（约 `0x10050533`）显式设置；`KAuthSignHandler::attachAuthHeaders` 可设置任意原始头，但未发现与类型 30 构建器直接相连。
- DLL 中有通用请求签名代码（`WPS-1:`/`WPS-2:`、`Date`、`Content-Md5`、`Authorization` 等字符串），并非该 grant 分支必需；实测仅 Cookie + JSON 即成功，带 `Origin` 也成功。
- 原生账户请求层包含 `wps-Dist`、`Client-Type`、`wps-pc`、`WPS-2`、`x-client-ver`、`User-Agent` 等通用头候选；OpenList 使用自身通用 UA/JSON 请求即可，原生客户端自行附加的头不作为服务端必需条件。
- 账户域名在原生层由通用配置/域名层决定；DLL 内可见 `https://account.wps.cn`、`https://kdocs.cn`、`kdocs.cn`、`.kdocs.cn`、`.wps.cn`，没有 `account.kdocs.cn` 字面量，后者来自配置/派生并由实测确认可用。

### 2.2 超时、定时器与触发条件

`KAccountData::update`，入口 `0x10046750`：

- 参数含更新类型及来源字符串；当日志格式 `type:%1 source:%2` 对应的类型为 `0x1e` 且来源为 `"timer"`（`0x1019a51c`）时，在 `0x100469D2` 把请求超时设为 `0x3a98` 毫秒，即 **15000 ms**，随后交给 `KRequestManager::asyncRequest`。

`KUpdateAuthInfoController::restartCheckTimer`，入口约 `0x100FAE20`：

- 读取账户 `AuthInfo`；`lastRefreshDateTime` 无效时记录 `invalid lastRefreshDateTime`。
- 计算：

```text
until = currentDateTime().secsTo(lastRefreshDateTime.addSecs(nearExpire))
delay = max(30, until)  // 秒；至少 30 秒
```

- `restartCheckTimerWithSeconds`（`0x100FB6A0`）把秒数乘 1000 后设置到 `QTimer` 并启动，超时回调进入 `startCheckIfOtherProcessUpdateAuthInfo`，之后可到 `startUpdateAuthInfo`/`requestAuthInfo`。
- `KUpdateAuthInfoController` 以 `checkIfUpdateLoginInfo` 等任务调度名注册到原生任务调度器；外层调度周期不在该 DLL 的单一常量中，但成功刷新后的下一次检查时间由以上公式决定。
- 失败处理：`onRequestAuthInfoFinished` 记录错误/结果/Cookie 数量；请求失败时有约 30 秒后重试的调度；认证签名重试路径 `onNotifyRertyUpdateAuthInfo` 可更短重试并带最大次数计数。原生还有跨进程“其他进程正在更新”的协调，避免多个 WPS 进程同时刷新。

### 2.3 `AuthInfo` 与响应处理

原生序列化/解析逻辑给出的字段及偏移：

| 偏移 | 字段 | 来源/含义 |
| --- | --- | --- |
| `+0x00` | `expire` (`expire`) | `exp` Cookie 值解析为无符号整数秒 |
| `+0x08` | `nearExpire` | `nexp` Cookie 值解析为无符号整数秒 |
| `+0x10` | `nextExpiredDateTime` | 刷新时刻 `now + exp` 秒 |
| `+0x14` | `lastRefreshDateTime` | 成功解析响应的当前时刻 |
| 后续 | `ksoSid`、`idToken`、`refreshToken`、`refreshTokenList`、`wpsSids` 等 | 账户状态其它字段 |

`onRequestAuthInfoFinished` 入口 `0x100F9D10`：

1. 解析响应体 JSON，读取顶层 `result`；错误/结果/Cookie 数量仅记录计数，不打印密钥。
2. HTTP/请求成功且 `result == "ok"` 时，读取 `data`；当前 normal case 的 `data` 为 `{}`。`data.hints == "upgraded"` 时进入原生升级/切换账户流程，普通 `data:{}` 直接应用 Cookie 列表。
3. 对每个 `QNetworkCookie`，将名称和值写入映射；对 `kso_sid` 还根据 `isSessionCookie()` 设置 `bAutoLogin`。映射处理的关键 Cookie 名包括 `wps_sid`、`uid`、`kso_sid`、`rtk`、`itk`、`cv`、`cid`、`exp`、`nexp`、`_ku`。
4. `exp`、`nexp` 作为十进制 TTL 秒数写入新的 `AuthInfo`，设置 `lastRefreshDateTime=now`、`nextExpiredDateTime=now+exp`，再保存账户认证对象。
5. 普通成功路径不读取 JSON 中的 token 字段；实测 `data:{}` 即可。**轮换值通过 `Set-Cookie` 返回。**
6. `result != "ok"` 或传输错误时不应用 Cookie，记录 `update auth info fail...`，回退使用 `wps_sid` 并进入重试。不能因为错误响应也带 `Set-Cookie: exp=...` 就把它当成续期成功。

原生认为 `kso_sid` 是较强认证信息：成功时日志 `update auth info success, use kso_sid...`，失败时保留/回退 `wps_sid`。`Max-Age` 属性在时间调度中不被直接读取；值 `exp`/`nexp` 才是 TTL 秒数。`kso_sid` 是否 persistent/session 影响 `bAutoLogin`。

## 3. kdocs Web SDK 的续期逻辑

下载的 `init.dwmj.npm.ede226ec.js`（webpack 模块）包含账户登录 SDK。其 `checkKsoSid` 逻辑：

```text
if exp cookie absent and _ku present:
    await refresh; "update ksosid success"
else if nexp cookie absent and _ku present:
    "get ksosid success,need refresh"; refresh asynchronously
else:
    "get ksosid success"
```

刷新实现 `ie()`：

```javascript
POST "https://account.<top-level host>/passport/secure/api/grant_token"
     withCredentials (Cookie)
body: { grant_type: "refresh_token" }
```

对 `365.kdocs.cn`/`www.kdocs.cn` 即 `account.kdocs.cn`；对 `drive.wps.cn` 即 `account.wps.cn`。失败时若返回 `TokenExpired` 会被记录；其他错误抛给调用方。浏览器 Cookie 的 `Max-Age=64800` 到点删除，SDK 下一次需要 `kso_sid` 时缺 Cookie 才刷新。这与原生主动 QTimer 不同，但端点和请求体一致。

结论：Web SDK 是同一账户协议的兼容消费者，桌面安装包主路径是原生账户库；Go 驱动采用两者共同的服务器契约。

## 4. kqingaccountsdk 的 OAuth/会话端点

`kqingaccountsdk.dll` 还包含：

- `/oauthapi/token`、`/oauthapi/token/refresh`、`&refresh_token=`、`access_token`、`id_token`、`expires_in`；
- `/api/session/exchange/`、`/api/session/`、`/api/v3/session/info`、`/api/v3/session/fork`、`/api/v3/session/app_exchange/`；
- `KAccountController.GetToken accessToke or refreshToken empty!`、`Refresh Failed`、`KUserSessionUpdater`、`UpdateUserSession`、`WPS365Login`、`ksoAuthCode`。

它体现 WPS365/青丘的 OAuth 及应用会话交换能力。对只配置浏览器 `Cookie` 的 OpenList 驱动，不需要第三方 app 的 `access_token/refresh_token` 交换；普通 Cookie 会话的定时续期由 `kaccountsdk` 的 `grant_token` 路径直接覆盖。具体调用者区分见[证据与方法](04-evidence-and-method.md)对静态边界的说明。

### 4.1 原生登录入口、Cookie 路径与 `cookieCheck`

- **原生登录 URL（静态 + 匿名可达性）**：`kqingaccountsdk.dll` 中的登录 URL 字面量为 `https://account.wps.cn/v1/accountlogin?hidetitle=true`。2026-12-21 对官方登录 URL 做匿名只读 GET，返回 HTTP 200；这证明 WebView2 官方登录页可达，**不代表完成了登录**，也不证明任何账号会话有效。
- **Cookie 路径分层（与 live 续期响应一致）**：根 Cookie（`wps_sid`、`kso_sid`、`cv`、`exp`、`nexp` 等）是根路径；`itk` 限定在 `/passport`；`rtk_p` 与 `rtk` 限定在 `/passport/secure`，且为 `HttpOnly`。驱动合并 `Set-Cookie` 时必须保留 `Path`/`Domain` 属性，不能把路径限定 Cookie 扁平化成根 Cookie。§5.1 已实测：仅保留根 Cookie 时续期退化为只更新 TTL；保留路径限定令牌后才会发生多 Cookie 轮换。
- **续期主机（实测）**：完整原生 `.wps.cn` 会话只向 `account.wps.cn` 续期成功；`account.kdocs.cn` 仍可用于 `islogin` 检查。实测续期响应中的 `Set-Cookie` 也证明 `itk`/`rtk_p` 的 Path 作用域。
- **`cookieCheck` 非原生必需字段**：`cookieCheck` 可作为可选的网页/校验参数，但不是 `kaccountsdk.dll`/`kqingaccountsdk.dll` 中的原文字面量，也不是实测原生登录或续期所需；OpenAPI/驱动不应把它当作原生契约的必填项。

## 5. 真实服务端协议实测

### 5.1 成功续期：两种真实会话形态

所有实验只使用临时 Cookie 副本，不在文档记录明文。通用请求为：

```http
POST /passport/secure/api/grant_token HTTP/1.1
Content-Type: application/json

{"grant_type":"refresh_token"}
```

#### 形态 A：旧桌面/混合会话副本

最初用户提供的是较早的桌面会话，Cookie 含 `.kdocs.cn` 的 `exp=259200/nexp=129600` 等字段。对 `account.kdocs.cn` 与 `account.wps.cn` 均实测：

```http
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
Cache-Control: no-store, no-cache
Access-Control-Allow-Credentials: true
Access-Control-Allow-Origin: https://365.kdocs.cn
X-Pop-Token is exposed by CORS (response header name; not required in request)

{"result":"ok","data":{}}
```

`Set-Cookie`（原始属性）：

```http
exp=64800; Path=/; Domain=kdocs.cn; Max-Age=64800; Secure
nexp=64800; Path=/; Domain=kdocs.cn; Max-Age=64800; Secure
```

`account.wps.cn` 返回同一值但 `Domain=wps.cn`。

| 观察项 | 续期前提供 Cookie | 续期后 |
| --- | --- | --- |
| `exp` 值 | `259200` | `64800` |
| `nexp` 值 | `129600` | `64800` |
| `wps_sid` | 50 字节，指纹 `8cc75eea27` | 不变 |
| `kso_sid` | 226 字节，指纹 `1d44223ce9` | 不变（该次） |
| `csrf` | 32 字节，指纹 `fa42084346` | 不变 |
| `cv` | 84 字节，指纹 `f1b677ec36` | 不变 |
| `uid` / `cid` / `_ku` / `wpsua` | 保持 | 不变 |

指纹为 SHA-256 前 10 位，仅用于比较不泄露原值。随后用更新后的 Cookie 调 `islogin`、团队列表、根目录 `List` 均成功，根目录为我的企业文档、自动备份、MoeTeam、数据集四项。重复调用（已是更新值）仍返回成功并重新下发相同 `exp/nexp=64800`；该阶段观测未发生 SID 轮换。

#### 形态 B：真实密码登录后的原生 `.wps.cn` 会话（最终驱动验证会话）

原旧会话随后被 WPS 侧重置（403 `userNotLogin`，`reason:"RESET_MY_PASSWORD"`）。测试子任务通过官方登录页完成账号密码登录，Geetest v4 滑块验证码第2次尝试通过，得到新的原生 `.wps.cn` Cookie（含 `wps_sid,kso_sid,csrf,cv,uid,cid,_ku,coa_id,exp,nexp,rtk,plusua,lang,arrowMore`，不含旧 `.kdocs.cn` Cookie）。将其用于服务端实测：

- `GET https://account.kdocs.cn/api/v3/islogin` 与 `https://account.wps.cn/api/v3/islogin` 均 HTTP200 `result=ok`；业务 API 在 `drive.wps.cn` 与 `365.kdocs.cn/3rd/drive` 均可用。
- **对包含 `rtk/rtk_p/itk` 的完整新会话，仅 `account.wps.cn` 续期成功，`account.kdocs.cn` 续期失败**：

```http
POST https://account.kdocs.cn/passport/secure/api/grant_token
HTTP/1.1 401 Unauthorized

{"result":"TokenInvalid","msg":"authorization unsupported"}
```

错误响应仍附带 `Set-Cookie exp=64800/nexp=64800`，但 `result` 非 ok，驱动不得应用。

```http
POST https://account.wps.cn/passport/secure/api/grant_token
HTTP/1.1 200 OK

{"result":"ok","data":{"jwk": ...}}
```

该会话的成功响应不是只有 TTL：**每次续期都实际轮换多个认证 Cookie**。两次连续续期观察到的 `Set-Cookie` 名称/属性（值均不记录）：

| Cookie 名 | 响应属性/长度 | 观察到的变化 |
| --- | --- | --- |
| `wps_sid` | 50 字节；`Path=/; Domain=wps.cn; Max-Age=31536000; Secure; HttpOnly` | 值不变（该两次） |
| `kso_sid` | 306 字节；Domain=wps.cn；Max-Age=31536000；Secure；HttpOnly | **每次变化**，与最初密码登录提供的 `d53885ec94` 不同 |
| `cv` | 84 字节；Domain=wps.cn；Max-Age=31536000；Secure | **每次变化** |
| `rtk` | 309 字节；Domain=wps.cn；path=/passport/secure；HttpOnly；Max-Age=31536000 | **每次变化** |
| `itk` | 309 字节；Domain=account.wps.cn；path=/passport；HttpOnly；Max-Age=31536000 | 新增且**每次变化** |
| `rtk_p` | 187 字节；Domain=account.wps.cn；path=/passport/secure；HttpOnly；Max-Age=31536000 | 新增且**每次变化** |
| `rtk_s` | 空值；`Max-Age=0` | 删除：若旧 Cookie 存在应移除，不在最终头中追加空值 |
| `exp` / `nexp` | 值 `259200` / `129600`，Max-Age分别259200/129600 | 保持原值；调度 TTL 为 nexp=129600 秒=36 小时 |
| `uid,cid,coa_id,_ku` | 长期 Max-Age31536000 | 值不变 |

随后使用保留轮换值的临时 Go 驱动集成测试实测：`Init` 向 `account.wps.cn` 续期成功，新增 `itk,rtk_p`，移除 `rtk_s`；第二次 `refreshSession` 再收到新一轮不同的 `kso_sid/cv/rtk/itk/rtk_p` 并再次触发持久化；返回延迟为 `36h0m0s`，`List(root)` 仍返回四个根对象。这证明驱动的整头 Cookie Jar 合并对原生账号真实轮换有效，也说明**Business 模式固定用 `account.kdocs.cn` 续期是错误假设**，因此实现已改为所有模式统一请求 `account.wps.cn`。`islogin` 仍可请求 `account.kdocs.cn`。

补充对照（live-auth）：把新会话拆成仅根 Cookie 子集（不含 `rtk/rtk_p/itk`）后，`account.kdocs.cn` 与 `account.wps.cn` 均返回200 `data:{}`、只写 `exp/nexp=64800`，重复2–3次幂等不轮换；加入路径限定令牌后即出现上述401/200分叉并真实轮换。因此只看“是否200”或旧会话会掩盖主机差异；驱动统一走 wps 域兼容两种子集。

### 5.2 失败与边界实测

| 实验 | 响应 | 结论 |
| --- | --- | --- |
| 从 Cookie 副本仅删 `exp`/`nexp` | 200 `{"result":"ok","data":{}}`，重新设置两者 | TTL Cookie 缺失可由有效会话续回；驱动不能以 TTL 元数据缺失直接判定过期 |
| 删除 `exp` 或仅删除 `nexp` | 均成功并重新设置对应 Cookie | 与 Web SDK “缺失即刷新”一致 |
| 仅保留 `_ku=1`、移除认证 Cookie | 403 `{"result":"userNotLogin",...}`，同时仍下发 `exp/nexp` | `_ku` 不是认证凭据；错误响应 Cookie 不应持久化 |
| 移除 `wps_sid` 与 `kso_sid` | 403 `userNotLogin` | 认证依赖会话 Cookie |
| `POST {}` | 400 `InvalidArgument: invalid grant type argument` | `grant_type` 必填且必须正确 |
| `grant_type=authorization_code` | 400 `InvalidArgument: invalid code argument` | 需对应 code，不用于 Cookie 续期 |
| 错误 body 带 `refresh_token:"invalid"` 字段但 Cookie 有效 | 仍 200 ok | 服务端此流程主要读 Cookie；字段名与 `refresh_token` grant 值不要混淆 |
| 请求不存在/无效的登录会话 | 403 `userNotLogin`，并可能带错误路径的 Set-Cookie | 驱动保留原 Cookie，进入重试/最终要求用户更新凭据 |

## 6. OpenList 驱动实现

实现位于 `drivers/wps/renew.go`、`drivers/wps/driver.go`、`drivers/wps/util.go`。

### 6.1 与原生协议对齐

- 端点：所有账户统一使用原生 `https://account.wps.cn/passport/secure/api/grant_token`。业务 API 走 `365.kdocs.cn/3rd/drive` 并不代表续期应走 account.kdocs.cn；实测新密码会话只在 wps 域成功且返回真实轮换。
- 请求：复用 `jsonRequest`（Cookie、Accept JSON、UA、Content-Type JSON、Origin）发送 `{"grant_type":"refresh_token"}`。
- 检查：先看 HTTP/传输错误与 API `result`，非 ok 不应用任何响应 Cookie；HTTP 200 但缺少 `result` 也按失败处理，不持久化其 Cookie。
- 成功判定：HTTP 成功、`result == "ok"` 且 `Set-Cookie` 非空；普通 `data:{}` 即走 Cookie 更新。`islogin` 同样要求 `result=="ok"`，不仅检查 HTTP 2xx。
- 调度：解析 `nexp` 数值（其次 `exp`）为 TTL 秒；刷新延迟 `max(TTL, 30s)`，与原生 `lastRefreshDateTime + nearExpire`、最小 30 秒一致。实测旧混合会话返回 64800 秒（18 小时），新原生密码会话返回129600秒（**36 小时**）。解析失败/超范围才回退到保守默认 9 小时。
- 超时：`refreshSession` 自身为每次调用（包括 Init 初始续期和后台刷新）加 15 秒 context deadline，对齐原生 timer 更新的 `0x3a98` ms。
- 重试：初次失败 30 秒后重试，连续失败按 30s→1m→2m→4m→8m→15m 封顶；成功后重置。原生有 30 秒失败重试，这里的指数退避避免长时间故障时高频请求。

### 6.2 Cookie 合并与轮换

`mergeResponseCookies` 使用仓库 `pkg/cookie` 解析现有 Cookie 头，逐项应用响应的 `Set-Cookie`：

- 同名：更新值，保持字段原位置；
- 新名称：追加；
- `Max-Age < 0` 或空值删除：移除；
- 只有属性变化、值不变：保留原字符串不写数据库。

旧混合会话的成功响应仅把 `exp/nexp` 更新为64800，第二次值相同不重复写库。新原生密码会话的成功响应实际轮换 `kso_sid/cv/rtk/itk/rtk_p` 并下发 `rtk_s` 删除，驱动每次都会合并这些新值/删除并再次保存。实现按完整 Set-Cookie Jar 语义处理，不硬编码只更新 exp/nexp。错误响应虽可能带 `Set-Cookie`（例如错误域名401也带 exp/nexp），但 `checkAPI` 与 `result=="ok"` 检查先失败，不会污染已保存会话。

### 6.3 持久化与并发生命周期

- `d.cookieMu` 保护 `d.Cookie`；业务请求通过 `cookieHeader()` 取得一致快照。
- 新 Cookie 在写锁内更新后立即调用 `op.MustSaveDriverStorage(d)`。框架尝试将 `Addition` JSON 写回存储数据库并对暂时锁冲突最多重试5次；旧混合会话实测 SQLite 中 `Addition.cookie` 的 `exp/nexp` 已持久化为 `64800`，内存与数据库一致。新会话真实 `Init` 通过持久化 hook 验证两次轮换均收到含新 `itk/rtk_p` 的 Cookie（hook 只计数，不替代SQLite；SQLite机制与字段路径同一）。接口不向驱动返回最终错误，持续故障时框架仅记录日志：此时内存新 Cookie 仍可用于当前进程，但数据库可能保留旧值，重启后可能回到旧 Cookie，属于**尽力持久化**。
- `Init` 先 `islogin` 得到真实账户类型。若 HTTP 检查失败，则尝试 `grant_token`，成功后清空临时登录状态、重发 `islogin`，通过才启动调度。若原检查已成功则主动续期；续期暂时失败但现有 Cookie 仍可用时不使存储不可用，而是启动重试调度。
- `Drop` 取消后台 context 并等待续期 goroutine 退出后再清理 `client/login`；`stopRenewal` 验证停止后无新续期请求。互斥只覆盖正常请求路径的 `cookieHeader()` 读锁与续期写锁内保存；`GetAddition()` 仍返回 Addition 原始指针供框架序列化，`login/client` 生命周期字段不加锁，且未运行 `-race` 检测，因此不能宣称所有字段已被 race-detector 证明无竞争。
- `isPersonal` 增加登录状态未加载时的回退：零值 `loginState` 不再误判为企业 Cookie 的个人路径，而是按 `Mode` 决定业务 API 主机/Origin。续期本身统一到 `account.wps.cn`，不依赖该判定。

### 6.4 测试

`drivers/wps/renew_test.go` 覆盖：

- Cookie 轮换/新增/删除/值不变/忽略 nil 或无名 Cookie；
- 原生 TTL 调度、nexp 优先、exp 回退、30 秒下限、溢出与缺失回退；
- 重试指数退避；
- 成功时请求方法、主机、路径、Origin、Cookie 头、JSON 仅有 `grant_type=refresh_token`；测试未断言 User-Agent，UA 兼容性依据实测而非单测；
- 首次更新持久化一次，后续轮换再持久化，值未变不写库；
- 续期主机统一为 `account.wps.cn`，业务/个人 Origin 分别为365或drive；`isPersonal` 零值回退。
- 403/400/200 无 Cookie 等错误不覆盖 Cookie；
- `Init` 主动续期与启动调度、登录检查先失败后续期重查、续期暂时失败保留可用 Cookie、两者均失败报错；
- 请求超时（测试缩短超时变量并验证 context deadline）、HTTP 200 缺 `result` 不写 Cookie、`Init` 拒绝缺 `ok` 的登录检查；
- 后台循环真实按短 TTL 重复执行且 `stopRenewal` 后不再调用；另等待确认停止后的窗口内无新请求，未使用 goroutine leak detector。

另外使用临时真实集成测试对提供账号运行两次不同会话：

1. 旧混合会话：`Init` 成功续期，响应将 `exp/nexp` 从 `259200/129600` 更新为 `64800/64800`，SQLite 写回成功，第二次值不变不重复写库，随后列出4个根对象。之后该旧会话被 WPS 侧 `RESET_MY_PASSWORD` 重置，驱动返回登录/续期失败并保留旧Cookie。
2. 新密码登录原生会话：第一次错误地发往 `account.kdocs.cn` 得到401 `TokenInvalid: authorization unsupported`，修正为 `account.wps.cn` 后 `Init` 成功；两次连续续期各自轮换 `kso_sid/cv/rtk/itk/rtk_p`，持久化 hook 调用2次，延迟36小时，列出4个根对象。临时测试代码和所有凭据文件最终未提交。

## 7. 边界与安全说明

- 自动续期保持的是**仍然有效的登录会话**；若服务端已撤销会话/Refresh 凭据彻底过期，返回 `userNotLogin`，最终仍需用户重新登录并替换 Cookie。
- 续期不保存账号密码，不自动过验证码、二次验证或设备风险确认。
- 文档不记录实际 Cookie 值；日志仅记录续期成功与延迟，错误只输出服务端结果/消息。`op.MustSaveDriverStorage` 本身会把 Cookie 存在 OpenList 存储配置中，这是原驱动的既有模型。
- 当前实测 `X-Pop-Token` 不是该 grant 请求必需；若服务端未来改变策略，应重新抓包/验证原生构建器，不应把它与 `/switch_user` 的升级路径混淆。
- 原生 `data.hints=="upgraded"` 的账户升级/切换流程未在 OpenList 实现；当前在线实验返回普通 `data:{}`，对 Cookie 驱动的续期无影响。
- 未验证最长可持续多少天：新原生会话已观察到连续两轮真实 SID 轮换，但没有等待36小时的真实定时抓包；调度公式来自原生静态控制流和服务端 TTL 值，单元测试验证短周期循环。若未来服务端改变轮换字段名或要求 `data.jwk`/PoP 证明，需重新验证；当前连续续期不需驱动解析 `jwk`。
- 原生登录 URL 的匿名 HTTP 200 只证明 WebView2 登录页可达；未自动提交账号密码/验证码，也未用无头请求完整复现登录后 Set-Cookie 的路径属性（路径属性来自 live 续期响应与静态字面量交叉验证）。
