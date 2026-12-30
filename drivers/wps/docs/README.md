# WPS 365 驱动逆向研究文档

> **当前落地边界（非阻塞）**：已实现并 live 验证 rapid upload、原生 multipart block 上传与保守分片缓存、文件历史 `list/download/recover`、更新前乐观 `fver/fsize/fsha` 复核、CloudPush connector + `use_encrypt=1` EncryptInfo + 未加密 Auth 握手。`fcsync_update` 在当前账号、PDF/DOCX/真实 PPTX 上均返回 `NotSupportFcsyncUpload`（未取得补丁票）；`checkConflictBeforeCommit2Server` 内部 RPC 需原生抓包，由客户端乐观复核替代；CloudPush 外层 AES-256-CBC 配对解密已成功，但内层 SoftBus `register.body` 尚未解出，因此不接入推送事件源，继续使用原生 HTTP events 游标。以上均已标记为跳过/未启用，不阻塞同步功能。

本研究针对本机安装的 WPS Office 与 OpenList WPS 驱动的真实行为，目标是回答三个问题：

1. 截图中展示的 WPS 365 是独立的网页端，还是桌面客户端？团队文档与凭据续期分别由哪一层负责？
2. WPS 的 Cookie 会话如何续期？驱动应如何安全地自动续期、处理轮换并持久化？
3. WPS 云同步客户端暴露了哪些本地 IPC、远端接口、普通文件/文件夹操作与同步流程，哪些适合作为驱动实现参考或备选接入方式？

> **2026-12-21 增补**：本轮补充验证了原生云端推送（`cloudpushsdk.dll`）的 connector/配置 HTTP 端点、原生登录 URL/Cookie 路径、版本冲突相关证据，以及 `/api/v3/events*` 的 live 响应形状。**connector 与配置已 live 验证；持久 TCP/UDP 推送通道仍未做握手/抓包/解密**；冲突内容仍是静态观察或推断。详见各文档的置信度说明。

## 文档索引

- [当前维护者交接及兼容契约](MAINTAINER-HANDOFF-20261230-ZH.md)：用户历史要求、实际驱动/SDK接口差异、验收边界及持续文档维护。

- [01-client-architecture.md](01-client-architecture.md)：WPS 365 客户端与 CEF 网页层的边界、进程/模块、团队文档与认证归属，以及原生 `cloudpushsdk` 推送通道与 `KQingNotifyServices` 本地通知的区分。
- [02-auth-renewal.md](02-auth-renewal.md)：原生 `kaccountsdk`、Web SDK、`grant_token` 实测行为、Cookie 轮换、驱动实现与边界；新增原生登录 URL、`/passport` 与 `/passport/secure` Cookie 路径、`cookieCheck` 非原生必需字段的说明。
- [03-file-ops-and-sync.md](03-file-ops-and-sync.md)：原生客户端普通文件/文件夹操作、云同步引擎、本地 IPC 与远端同步接口目录；新增云端推送/拉取回退、事件拉取实测形状、版本/同名冲突的静态证据与推断边界。
- [04-evidence-and-method.md](04-evidence-and-method.md)：分析对象、哈希、工具、证据等级、复现方法及未决问题；说明未绑定 REA 原生 provider 时允许 Capstone 直接 PE 偏移反汇编并需记录偏移/哈希/工具。
- [05-ipc-method-catalogue.md](05-ipc-method-catalogue.md)：本机 qingbangong/qingipc/Thrift 方法名原始附录。
- [openapi/wps-native-openapi.yaml](openapi/wps-native-openapi.yaml)：OpenAPI 3.0.3，**261 个路径 / 278 个操作 / 68 个 schema**（12.1.0.20784-research.5，fcsync/rapid/block/commit 字段已由 08 overlay 校正；**新增 NWAFU 直登/CAS 验证码与 WPS 邮箱密码登录全部端点**）（58 个 `verified-live`、3 个 `driver-code`、204 个 `native-static`、6 个 `web-static`、1 个 `inferred-path`、3 个 `hypothesis`，另有4个复合置信标签），含认证、登录/OAuth、NWAFU SSO 与滑块/图片验证码、WPS 邮箱密码登录、文件/文件夹、上传、下载、分享权限、回收站、搜索、同步/漫游、事件、原生推送 connector/配置（已 live 验证）、设备/互传与故障码扩展；[build_spec.py](openapi/build_spec.py) 为可复现生成源。
- **OpenAPI Rev.5 登录流程补充（2026-12-22）**：新增 `NWAFU SSO & Captcha`（`authserver.nwafu.edu.cn` 的 CAS 登录页/密码提交/TOTP MFA/checkNeedCaptcha/getCaptcha/滑块三端点 + WPS `verify_active`、`ssoafterlogin.html`）与 `WPS Email/Password Login` 标签；原地补全 `/p/oauth/url`、`/v1/accountlogin`、`/v1/verifycallbackapp`、`/api/v3/login/users`、`/passport/secure/api/login`、`/api/v3/islogin`、`grant_token` 的实测查询字段、请求/响应 schema 与 runtime 证据。机器可读流程摘要见 `x-wps-research.login-flows-2026-12-22`（NWAFU 步骤、滑块/图片验证码、邮箱/GeeTest v4 helper 与自动重登规则）；图片验证码端点标 `driver-code`：生产 CAS 当前 `captchaSwitch=2`，switch=1 仅 mock/真实夹具 helper 验证，未在生产完整登录触发。详细协议仍见 [11](11-nwafu-direct-login-and-sdks.md) 与 [13](13-wps-email-password-login.md)。
- [06-live-probe-results.md](06-live-probe-results.md)：真实登录后的只读端点演练结果（含支持/404/403/方法纠错）、2026-12-21 事件形状与 cloudpush connector/配置探测、logintcp/logintcpnv 负结果及未验证边界（明确持久推送通道未 live 测试），以及本轮测试发现并修复的账户续期主机、Cookie 轮换问题。
- [07-cloudpush-protocol.md](07-cloudpush-protocol.md)：WPS CloudPush 原生推送协议（`cloudpushsdk.dll` / `qingbangong`）：connector 请求头与 `protocol` 查询参数实测、CDN 配置、帧格式、Thrift Compact、`KAuth` 与 `KCloudChannelEncrypt`、`folderHasChange` 信号归属及 Rust 实现/桥接可行性；附独立草稿 [openapi/wps-cloudpush-openapi.yaml](openapi/wps-cloudpush-openapi.yaml)（OpenAPI 3.1，connector/CDN 端点）。
- [08-upload-resume-conflict-protocol.md](08-upload-resume-conflict-protocol.md)：上传协议校正与深入分析（`fcsync_update` 请求/响应、`rapidupload` GET、`with_rapid` 位置、block create/part/merge/续传 `.cache`、`checkConflictBeforeCommit2Server` 的 RPC 边界、`fileVerConflict`/本地版本比较）；附 [openapi/wps-upload-protocol-extra.yaml](openapi/wps-upload-protocol-extra.yaml)，并已叠加进主 OpenAPI（替换旧候选字段，不把未验证算法伪装为已实现）。
- [09-file-history-protocol.md](09-file-history-protocol.md)：WPS 上游文件历史版本 API 实测与 CloudSync `wps-history` 集成（列表、详情、历史版本签名下载校验、恢复）；OpenAPI 中四个 histories 路由已标 `verified-live`。
- [10-block-multipart-live-protocol.md](10-block-multipart-live-protocol.md)：20MiB 文件真实完成分块上传全链路（门槛、create 响应、分片票、分片 PUT+ETag、merge 请求体、merge 票 XML POST、commit），补全08未恢复的 merge 语义。
- [11-nwafu-direct-login-and-sdks.md](11-nwafu-direct-login-and-sdks.md)：NWAFU 纯 HTTP 直登（AES 密码 + TOTP + CAS + WPS verify/login）、OpenList 自动重登、Rust/Java SDK 与测试边界。
- [12-cloud-thumbnails-and-properties.md](12-cloud-thumbnails-and-properties.md)：WPS 原生云缩略图（`/api/v5/files/pic/thumbnail?fileids=…&max_edge=…`，实测 JPEG 256×192 / 64×48 与 `thumbnailNotSupported`）和云属性（metadata/ACL/file_zone，无 EXIF 接口）；纠正 v3/v1 候选、记录原生 `WpsDriveThumbnailProvider`/`clouddoc.getThumbnailV5` 证据与 CloudSync/SDK 落地边界。
- [13-wps-email-password-login.md](13-wps-email-password-login.md)：WPS 原生邮箱/密码登录（非 NWAFU SSO）：Geetest v4 helper 分发（纯 JS CV、Node + 系统 Chrome/Edge）、`wps_email`/`wps_password`/`wps_email_helper` 配置与优先级、islogin 验证/持久化、运行时 401 与 grant_token 失败的自动重登、live 证据与限制。

## 证据标记

文档中的结论按以下等级区分，避免把静态字符串或推断当作已观察到的运行行为：

| 标记 | 含义 |
| --- | --- |
| **实测** | 使用提供的会话对本机 WPS 或 WPS 服务实际发起只读/可回滚请求并观察到响应；或在 Go 测试中真实执行。 |
| **静态观察** | 直接来自已安装二进制、导出/导入表、字符串表、PE 元数据、网页脚本或本机配置；地址为镜像虚拟地址（VA）或文件偏移时会注明。 |
| **动态观察** | 来自运行中进程、已加载模块、文件时间戳、注册表键名等运行时状态，不代表已抓取对应网络包。 |
| **推断** | 由上述证据组合得到的强推断，尚未通过反编译完整控制流或服务端实验单独证明。 |
| **未知** | 当前证据边界，未做无限外推。 |

## 目标版本

- WPS Office：`12.1.0.20784`（WPS365 EDU 版本；安装目录见各文档）
- OpenList 仓库基线：本工作区 `main`，起点提交 `8694677b`
- 浏览器/客户端凭据：只用于运行时实验；仓库、日志和文档均不写入实际 Cookie、`wps_sid`、`kso_sid`、CSRF 或签名 URL。

## 核心结论摘要

- **当前 WPS 365 不是独立网站，而是“原生 Qt/金山模块 + 嵌入式 CEF”的混合桌面客户端。** 主 `wps.exe` 与 `wpscloudsvr.exe` 加载原生账户、云同步、团队文档与权限模块；CEF renderer 负责首页和 kdocs 网页内容，并通过 `jscefservice`/`kcefwebview` 等桥接取得原生注入的 Cookie。
- **会话所有权与续期主路径在原生客户端。** `kaccountsdk.dll` 的 `KUpdateAuthInfoController` 定时调用 `/passport/secure/api/grant_token`，请求体为紧凑 JSON `{"grant_type":"refresh_token"}`；`kqingaccountsdk.dll` 另有 OAuth 与会话接口，主要服务于 WPS365 登录/会话交换。
- **浏览器 JavaScript 也会使用同一续期端点。** kdocs 前端账户 SDK 在 `_ku` 存在且 `exp`/`nexp` 缺失时发同样的 `grant_token` 请求。它与原生路径共享协议，属于兼容/兜底通道，不是独立网站拥有会话。
- **实测 `grant_token` 有两种成功形态。** 旧桌面会话副本：返回 `{"result":"ok","data":{}}`，仅把 `exp`、`nexp` 写为 `64800`（Max-Age 64800），观测期内 SID 不变。新密码登录后得到的原生 `.wps.cn` 会话：**完整 Cookie（含路径限定 rtk/rtk_p/itk）必须请求 `account.wps.cn`**（`account.kdocs.cn` 返回 401 `TokenInvalid: authorization unsupported`），响应 `data` 含 `jwk`，并实际轮换 `kso_sid`、`cv`、`rtk`，新增 `itk`/`rtk_p`，删除 `rtk_s`；`exp/nexp` 保持 `259200/129600`。若人为只保留根 Cookie（去掉路径限定令牌），两域都退化为只更新64800的幂等形式。两种形态均被驱动的通用 Set-Cookie 合并支持，并且新会话已用 Go 驱动实测连续两次续期都发生轮换、两次都持久化。
- **驱动已实现自动续期：** 对齐原生 `KUpdateAuthInfoController` 的 TTL 语义——把响应 `nexp` 值作为下次刷新间隔，最小 30 秒。实测旧会话为 64800 秒（18 小时），新原生会话为 129600 秒（36 小时）。成功必须同时满足 HTTP 成功、`result=="ok"` 且响应更新了 Cookie。`Init` 主动续期，失败时区分“仍可用 Cookie 的暂时失败”与“登录与续期同时失败”；`Init` 登录检查过期时先尝试续期再重查；后台刷新失败从 30 秒起指数退避至 15 分钟；每次刷新（含 Init/后台）都有 15 秒超时。更新在写锁内请求 `op.MustSaveDriverStorage` 写回。框架持久化最多重试5次但最终只记录错误，因此数据库长时间不可用时是内存已更新、落盘尽力而为。`Drop` 取消并等待后台任务退出；互斥保护正常请求的 Cookie 读取与续期保存。
- **团队文档静态/实测均确认属于企业团队 API。** `/api/v5/groups?companyid=...` 在 `kaccountsdk`/`qingbangong.dll` 与 Web 前端中均有对应端点；驱动保留私人空间接口并合并团队列表，组内文件复用 `/api/v5/groups/{gid}/files` 的列表、下载、上传、移动等能力。
- **文件同步客户端是另一条可研究路线但不等同于稳定公开 SDK。** 原生 `wpscloudsvr`/`qingbangong`/`ksyncengine` 持有登录态、同步文件夹、上传任务队列、IPC 与大量内部接口；具体接口目录、可复用性与限制见第三篇。
- **原生推送是真实存在的持久通道，不是“仅轮询”；其 connector/配置 HTTP 已 live 验证，持久 TCP/UDP 通道仍未 live 测试。** `addons\cloudpushsdk\cloudpushsdk.dll`（458,112 字节，SHA-256 `c4dfcf3a…4ceb`）包含 `KCloudNotifyManagerPrivate::_initPushConnection`、`KConnection::connectToServer/onReadyRead/reconnect`、heartbeat 与 `KAuth`/`KCloudChannelEncrypt`，使用加密 TCP/UDP `QAbstractSocket` 长连接；端点包含 `login.psvr.wps.cn` / `logintcp.wps.cn` / `logintcpnv.wps.cn` 的 `/api/v1/connectors` 与 `push.psvr.wps.cn`，配置在 `login.wpscdn.cn/params/{login_params_tcp.json,login_params_udp.json,public_keys.json}`。**live 2026-12-21：**`GET login.psvr.wps.cn/api/v1/connectors` 带 `client-type: wps-pc`、`client-chan: wps-pc`（`client-chan` 仅校验非空）、`client-ver: 12.1.0.20784`、Cookie 返回 HTTP200 JSON：`Connectors[{Weight,Addr,Protocol:'udp'}]`、`Token`（不透明十六进制临时值，32–40 hex，已脱敏）、`Timeout:150`、`is_mark_chan:0`；`logintcp/logintcpnv` 必须带小写 `?protocol=tcp|udp` 才返回 200 TCP/UDP connector 列表（缺 query 400 缺 `LoginReq.Protocol`；POST 404）；`login_params_tcp/udp` 返回 200 `{"login_retry_rate":100}`；`public_keys.json` 匿名 200 返回 keys（另次 504）。`qingbangong` 动态加载 `CloudNotifyManagerInstance` 并调用 `KCloudPushBizSdkInstance::registerPush`（`KDirectPushMsgAgent`/`KCloudFileoplogAgent`/`KCloudDocAgent`），`ksyncengine` 以 `KSyncEngineNotifySyncTask`/`cloudNotify`/`slot_folderHasChange` 接入。`/api/v3/events*` 是原生也调用的拉取接口，`/api/v1/pull` + `pullInterval` 是离线回退候选；`KQingNotifyServices` 与 `QingBanGong_LocalPush` 仅是本地 IPC 通知。**未对持久 TCP/UDP 推送连接做握手、抓包或解密；完整静态协议见 [07-cloudpush-protocol.md](07-cloudpush-protocol.md)。**
- **原生登录入口与 Cookie 路径更完整。** `kqingaccountsdk.dll` 含 `account.wps.cn/v1/accountlogin?hidetitle=true`；2026-12-21 匿名 GET 官方 WebView2 登录 URL 返回 200（仅页面可达）。`itk` 的 Path 为 `/passport`，`rtk_p`/`rtk` 为 `/passport/secure`；完整原生会话只向 `account.wps.cn` 续期成功。`cookieCheck` 是可选网页/校验参数，不是原生字面量。
- **版本/同名冲突有证据但不能夸大为 HTTP 乐观锁。** 上传错误索引 2=`fileVerConflict`、23=`fileNameConflict`；`KQingAsynUploaderBase::_checkFileVersionConflict` 比较云端 `fver` 与本地版本；`checkConflictBeforeCommit2Server` 是 yunkitapi RPC 名（未证明 HTTP）；可见 `.CONFLICTBK`/`.QINGBACKUP`、冲突 UI/RPC 串及 `versionConflict2020` 默认 true。普通 create_update/commit 请求字段列表未见 `fver`，也未发现 `baseversion`/`base_version`/`baseVersion` 明文串（负向静态搜索）。不能假定存在普通 HTTP 的 baseversion 参数；文件锁 IPC 更可能服务在线文档协作（推断）。未 live 触发冲突。
- **事件拉取形状已 live 观察（2026-12-21）。** `GET drive.wps.cn/api/v3/events/status_info` 200，顶层 `groups,last_event_operatorid,last_eventid,shared`；`/api/v3/groups/2438391622/events?offset=0&count=3` 与 `/api/v3/events?offset=0&count=3` 均 200，顶层 `events` 为新→旧；事件含 `id,groupid,group_name,fileid,commentid,type,data_version,data{fname,fver,fsize,ext,parentid,parent_name},hidden,ctime,mtime,operator{id,name,avatar,corpid},unread`。实测 `type` 仅 `file_create/file_delete/file_update`，非穷举。OpenAPI 已新增事件 schema 并标 `verified-live`（日期 2026-12-21）。

## 对驱动的直接结论

OpenList WPS 驱动使用浏览器/客户端导出的 `Cookie` 文本而不是原生加密账户库，因此无法直接调用仅限进程内的 DPAPI/内存对象；正确做法是**复用原生与 Web SDK 共用的 `grant_token` 刷新协议**，把服务端轮换的 Cookie 合并回配置并在 OpenList 进程内周期性续期。测试驱动出的关键修正是：业务模式也必须向原生 `account.wps.cn` 续期，不能因 API 路径带 `365.kdocs.cn` 就误用 `account.kdocs.cn`。驱动不依赖本机必须安装或运行 WPS，也不逆向私有加密数据即可跨平台工作。

## 已知限制（2026-12-21）

- **cloudpush 仅 connector/配置 HTTP 已验证**：三个 connector 主机（`login.psvr` 默认 UDP；`logintcp/logintcpnv` 需小写 `protocol=tcp|udp`）与 `login.wpscdn.cn` 三个配置已 live 验证（Token 已脱敏；`public_keys.json` 另次 504）；**未建立 `cloudpushsdk` 的持久 TCP/UDP 连接、未做加密帧解密、心跳或抓包**；`push.psvr.wps.cn` 路径未恢复。不能称为已验证可用的完整推送客户端。
- **事件类型非穷举**：live 仅观察到 `file_create/file_delete/file_update`；其他类型、`groups`/`shared` 内层结构、分页终止语义及文件级 `/api/v3/files/{id}/events` 尚未实测。
- **版本冲突未动态触发**：`fileVerConflict`/`fileNameConflict`、`_checkFileVersionConflict`、`.CONFLICTBK`/`.QINGBACKUP`、`checkConflictBeforeCommit2Server` 均为静态/派生；是否存在未文档化 HTTP 版本字段、冲突后 UI/RPC 流程均未知。
- **登录仅验证页面可达**：官方登录 URL 匿名 200 不代表登录流程/会话有效；`cookieCheck` 非原生字段；`itk`/`rtk_p` 的路径属性由静态字面量与 live 续期响应交叉支持。
- **既有边界仍适用**：OpenAPI 的 `native-static` 动词/字段是候选；真实租户 404/403/405 不证明端点绝不存在；未运行 `-race`；未做整仓测试；未等待 18/36 小时真实定时续期。
