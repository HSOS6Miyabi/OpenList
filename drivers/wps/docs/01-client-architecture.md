# 01. WPS 365 客户端架构：原生主体与 CEF 网页层

## 结论

**静态与动态证据均指向“原生桌面客户端为主、嵌入式网页为展示层”的混合架构**，不是仅靠独立浏览器访问的网站。更准确地说：

- 进程外壳、账户会话、云文档/团队文档模型、权限、同步、云端推送（`cloudpushsdk.dll` 持久加密 TCP/UDP 连接）与本地 IPC 由原生 x86 Qt/金山模块实现；
- WPS 首页、WPS365/kdocs 的网页内容、在线编辑器由内嵌 Chromium CEF 渲染；
- 原生账户模块把认证 Cookie 注入 CEF；网页 JavaScript 只能通过桥接接口感知登录状态，并在部分场景使用相同续期端点兜底。

因此用户给出的 WPS 客户端截图应作为**客户端参考实现**。同时，驱动是一个无 GUI、跨平台的 Go 进程，直接复现原生私有 IPC 不是首要路线；应提取原生客户端使用的稳定 HTTP/ Cookie 契约。

## 安装与版本

| 项 | 静态/动态观察 |
| --- | --- |
| 安装根 | `C:\Program Files (x86)\Kingsoft\WPS Office\12.1.0.20784\office6` |
| 版本 | `12.1.0.20784` |
| 产品类别 | 本机注册表 `HKCU\Software\Kingsoft\Office\6.0\Common\category` 为 `wps365_edu` |
| 账户库 | `kaccountsdk.dll`，2,404,736 字节，SHA-256 `2b5659addf6302afe4da17f36858ff02c671b007b4a4eafbc26f3f02fd01bf30` |
| WPS365/青丘账户库 | `kqingaccountsdk.dll`，3,727,744 字节，SHA-256 `555aa46bc4ecf23312b532bee698d789b09a0f9be633c2b27aa76ae708886d1f` |
| 云同步/团队服务 | `addons\qing\qingbangong.dll`，30,448,000 字节，SHA-256 前缀 `ea6c610f…343c` |
| 云端推送 | `addons\cloudpushsdk\cloudpushsdk.dll`，458,112 字节，SHA-256 `c4dfcf3a193626370d51bebde21eb73a619cfa2af698a059e137fdf1c27f4ceb` |

## 运行时拓扑（动态观察）

以下为分析时实际运行进程与关键模块；PID 仅代表当时快照。

```text
wps.exe (PID 31948，原生主进程)
├─ kaccountsdk.dll / kqingaccountsdk.dll
├─ kpromeaccountpanel.dll / kstartpage.dll / kwpscloudmodule.dll / kpromebrowser.dll
├─ kcefwebview.dll 等原生 UI 与账户桥
└─ wpscloudsvr.exe (PID 40896，子进程)
   ├─ 启动参数含 /qingbangong /start_from=qingipc … silentautologin
   ├─ kaccountsdk.dll / kqingaccountsdk.dll / kcefwebview.dll
   ├─ qingbangong.dll / kwpsserver.dll / ksyncengine.dll / qingipc.dll / qingbatchupload.dll
   ├─ kccsdk.dll / kccservice.dll / ksoftbus.dll / ksoftbuscore.dll / knetwork.dll
   └─ wps.exe (PID 27516，CEF browser 宿主)
      ├─ 由 kcef\jsapibrowser.dll 启动
      ├─ libcef.dll / jscefservice.dll / ksojscore.dll
      └─ wps.exe (多 PID，--type=renderer)
         ├─ Entry=CefRenderEntryPoint
         ├─ AppUserModelID=Kingsoft.Office.cefhomepage
         ├─ --user-data-dir=%LOCALAPPDATA%\CEF\User Data
         └─ 仅加载 libcef/jscefservice/ksojscore 等网页运行时，不直接加载账户/云模块
```

`cfgs\host_handler_config.ini` 声明的 `wpscloudsvr` 模块包括 `kcef, kmodule, knewshare, krpt, perfmon, qing, konlinefileconfig, wpsbox, ksolog, cloudpushsdk, krecentfile, messagepush`。这与模块表和运行进程相互印证：**云服务与账户逻辑位于原生宿主，渲染进程是隔离的网页环境。** 其中 `cloudpushsdk` 提供真实的云端持久推送；`QingBanGong_LocalPush` 与 `KQingNotifyServices` 只是本机 IPC 通知，不是同一条通道。

## 认证与 Cookie 注入层

### 原生账户 SDK

`kaccountsdk.dll` 的字符串/符号与数据字段（静态观察）表明它管理原生账户状态：

- 认证字段：`wps_sid`、`kso_sid`、`kso_sids`、`wps_sids`、`uid`、`cid`、`csrf/cv` 等 Cookie 与 `rtk`、`itk`、`rtk_` 等令牌字段；登录表示还包含 `wpsSids`、`ksoSid`、`idToken`、`refreshToken`、`refreshTokenList`、`expire`、`nearExpire`、`nextExpiredDateTime`、`lastRefreshDateTime`。
- 续期控制器：`KUpdateAuthInfoController` 的方法标记包括 `start`、`checkIfUpdateAuthInfo`、`startUpdateAuthInfo`、`requestAuthInfo`、`onRequestAuthInfoFinished`、`restartCheckTimer`、`restartCheckTimerWithSeconds`、`onUpdateAuthInfoTimeout`、`stopCheckTimer`、`stopUpdateTimer`，并有跨进程协调 `startCheckIfOtherProcessUpdateAuthInfo`。
- 状态日志：`update auth info success, use kso_sid...`、`update auth info fail, use wps_sid...`、`current is not logined`、`invalid lastRefreshDateTime`、`continue retry update auth info...`、`wait for try update auth info again...`。这表明原生端不仅刷新 Cookie，还管理 `kso_sid` 与 `wps_sid` 的能力降级/升级和多进程同步。
- `KAccountCookieFactory::queryAuthCookies`、`queryWebviewAuthCookies`、`queryCompatibleWebviewAuthCookies` 以及 `KAuthSignHandler::attachAuthCookiesToWebview` 负责按 URL/域筛选并注入认证 Cookie。

`kaccountsdk.dll` 同时包含原生 `grant_token` 续期协议，详见 [02-auth-renewal.md](02-auth-renewal.md)。

### WPS365/青丘账户 SDK

`kqingaccountsdk.dll`（静态观察）包含：

- `WPS365Login`、`ksoAuthCode`、`UpdateUserSession`、`LoginFromWebSite` 等 WPS365 登录/会话交换能力；
- `%1/passport/secure/api/grant_token`、`/oauthapi/token`、`/oauthapi/token/refresh`、`/api/session/exchange/`、`/api/v3/session/info`、`/api/v3/session/fork`；
- `KAccountController.GetToken` 相关错误串与 `KUserSessionUpdater`。它更偏向 OAuth/青丘会话交换，与 `kaccountsdk` 的 Cookie/`kso_sid` 续期不是同一条函数路径。

两者均被 `wps.exe` 与 `wpscloudsvr.exe` 加载。静态证据不能单独证明某一时刻哪条定时器先触发；但都能说明**续期行为主要发生在原生层**。

### 原生到 CEF 的桥

动态/静态观察到的桥接符号：

- `kpromewebapp.dll`：`POLICY_AUTO_ADD_RELIABLE_COOKIES`、`webappNeedUpdateCookie`、`webappCookieValidity`、`getAccountSDK/getAccount/getAuthProvider`，以及 `wps_sid=%1` Cookie 组装。
- `kcefwebview.dll`：`getAccountSDK/getAccountService/getAccountUrl/getAuthProvider`、`KxCefSetCookieCallback`、`ksointernalaccountapi`。
- `kpromebrowser.dll`：`onSdkCurrentAccountChanged`、`KPromeCloudDocsPage`、`refreshPage`、`onlogincookieupdated`、`wpssid`、`notifyLoginStatus&logined=%1&userid=%2&wpskey=%3`。

推断：原生账户状态变化或 Cookie 更新后，会把新 Cookie 注入内嵌浏览器并触发状态通知/页面刷新。CEF renderer 自身不链接账户模块，进一步支持该分工。

### 本机会话状态痕迹

- `HKCU\Software\Kingsoft\Office\6.0\plugins\kaccountsdk\…\data` 中存在账户 SDK 数据记录（包含 `LastRefreshId` 等字段名）；内容为二进制/加密记录，未解密。
- `HKCU\Software\Kingsoft\Wpscloud\userinfo` 观察到 `userid`、`companyid`、`wpsid`、`forceLoginState`、`templogin` 等值名；其账号/企业 ID 与提供 Cookie 的 `islogin` 响应一致。
- CEF 持久化 Cookie 数据库位于 `%APPDATA%\Kingsoft\wps_international\addons\data\win-i386\cef\1.75\cache\Network\Cookies`；观察到 `.kdocs.cn`、`.365.kdocs.cn` 等持久 Cookie。部分会话字段可能只在内存中，不出现于磁盘数据库。

## 云端推送与变更通知（原生）

**原生客户端存在真正的服务器推送通道，并非只轮询 `/api/v3/events*`。** `cloudpushsdk.dll` 的 connector/配置 HTTP 端点已于 2026-12-21 做只读 live 验证；**持久 TCP/UDP 推送通道本身仍未做 live 握手、抓包或解密验证**，故连接是否当前可用、帧格式与加密细节仍待验证。

- `addons\cloudpushsdk\cloudpushsdk.dll`（458,112 字节，SHA-256 `c4dfcf3a…4ceb`）包含 `KCloudNotifyManagerPrivate::_initPushConnection`、`KConnection::connectToServer`、`KConnection::onReadyRead`、`KConnection::reconnect`、heartbeat 等符号，以及基于 `QAbstractSocket` 的持久 TCP/UDP 通道和 `KAuth`/`KCloudChannelEncrypt` 加密/认证符号。它是长连接实现，不是一次性 HTTP 请求。
- 连接器/推送端点字面量：`login.psvr.wps.cn/api/v1/connectors`、`logintcp.wps.cn/api/v1/connectors`、`logintcpnv.wps.cn/api/v1/connectors`、`push.psvr.wps.cn`。配置字面量：`login.wpscdn.cn/params/login_params_tcp.json`、`login_params_udp.json`、`public_keys.json`。**live 2026-12-21：**`GET login.psvr.wps.cn/api/v1/connectors` 带 `client-type: wps-pc`、`client-chan: wps-pc`（`client-chan` 仅校验非空）、`client-ver: 12.1.0.20784` 和 Cookie 返回 HTTP 200 JSON：`Connectors[{Weight,Addr,Protocol:"udp"}]`、`Token`（不透明十六进制临时值，32–40 hex，已脱敏）、`Timeout:150`、`is_mark_chan:0`。`logintcp/logintcpnv` 必须带小写 `?protocol=tcp|udp`，返回 200 TCP（:11111）或 UDP（:21111）connector 列表；缺该 query 或大小写写错返回 400 非 JSON（缺 `LoginReq.Protocol`），POST 返回 404。`login_params_tcp/udp` 返回 200 `{"login_retry_rate":100}`；`public_keys.json` 匿名 200 返回 keys。详见 [07-cloudpush-protocol.md](07-cloudpush-protocol.md)。
- 鉴权相关名称：Cookie，以及 `wps_sid_auth=%1;wps_sids_auth=%2`、`auth-key`、`client-type`、`client-ver`、`Auth`、`sid`、`authToken`、`KAuth`、`KCloudChannelEncrypt`；实际令牌值未从二进制中还原。
- 业务接线：`qingbangong.dll` 动态加载 `CloudNotifyManagerInstance`，并调用 `KCloudPushBizSdkInstance::registerPush`；推送代理包括 `KDirectPushMsgAgent`、`KCloudFileoplogAgent`、`KCloudDocAgent`。`ksyncengine.dll` 中可见 `KSyncEngineNotifySyncTask`、`cloudNotify` 任务类型与 `slot_folderHasChange`，说明推送/通知会进入同步任务调度。
- 拉取与回退：`/api/v3/events`、`/api/v3/events/status_info`、`/api/v3/groups/{gid}/events` 是原生也调用的 pull 接口；`/api/v1/pull` 是离线回退候选，相关字面量为 `pullInterval`。实测事件响应形状见 [06-live-probe-results.md](06-live-probe-results.md)。
- 本地通知：`KQingNotifyServices`（Thrift 服务端→客户端通知）与 `\\.\pipe\QingBanGong_LocalPush` 只负责本机进程间广播/通知，不等同 `cloudpushsdk` 的云端推送。

## 团队文档与普通云文档的归属

### 原生模型与控制面

`qingbangong.dll`（只在云服务进程加载）包含：

- `Cloud Team Document`
- `COMPANY_TEAMDOC_FILE_ID`
- `wpsdrive::KCompanyTeamDocRootDataItem`
- `wpsdrive::KCompanyGroupFolderMaker::_ensureTeamDocFolder`
- `_dealRemoveCompanyTeamDoc`

`kstartpage.dll`（主进程）包含 `onSelectCompanyTeamDocItem`、`selectCompanyTeamDocItem`、`teamDocs`、`myCompanyDocs`、`teamInfoRefreshed`、`TeamPermission`、`Jump to the team documentation page` 等原生 Qt 导航/管理代码。`kwpscloudmodule.dll` 提供原生协作者、团队成员、权限与 Cookie 更新处理。`kpromebrowser.dll` 则列出 `365.kdocs.cn` 内部浏览器允许列表并处理登录状态更新。

### 网页层

WPS 首页与 kdocs/WPS365 页面在 CEF 中运行。下载的 `www.kdocs.cn/latest` 页面（请求会落到 `365.kdocs.cn`）内嵌 `window.__API_CACHED__` 与 `window.__INITIAL_STATE__`，可观察到：

- 账户登录态 `is_company_account=true`、`companyid=619603640`；
- 左侧目录树分类 `my_group`（如“我的企业文档”）与 `groups`（“团队文档”及成员团队 MoeTeam、数据集）；
- 团队对象字段 `group.group_id`、`category:"group"`；
- 实际页面缓存的请求 `GET http://drive.wps.cn/api/v5/groups?companyid=619603640&count=20&offset=0` 返回团队列表。

**结论：团队文档的数据模型和权限在原生 `wpsdrive/qingbangong` 中，列表/内容页面由 CEF 中的 kdocs 应用展示，两端调用同一套云文档 API。** 因此驱动实现团队文档支持时使用 `/api/v5/groups` 与 `/api/v5/groups/{gid}/files` 符合客户端实际契约，而非仅依赖浏览器页面行为。

## 对驱动路线选择的含义

1. **参考协议而非重放私有进程状态。** 原生客户端持有的加密登录记录、进程内单例、命名管道和跨进程锁适合文档化，但不适合直接嵌入 Go 驱动；共享的 `grant_token`、Cookie 与 REST API 可跨平台使用。
2. **续期语义参考原生客户端。** 使用 `grant_type=refresh_token`、定时器主动刷新、15 秒级超时、处理会话更新与持久化；对用户只暴露 Cookie 配置，不要求本机安装 WPS。
3. **团队文档与普通云文档统一走组模型。** 私人空间与企业团队是不同列表 API，但文件读写/同步操作共享同一组 ID 与远端路径。
4. **原生文件同步客户端接口是补充方向，且包含真实推送。** 它披露了更完整的云同步状态机、持久加密推送与 IPC，但依赖当前桌面会话和本机进程；Go 驱动目前使用 `/api/v3/events*` 拉取作为变更感知的可用替代，不声称已实现私有推送协议，也不替代纯 HTTP 驱动。

## 局限

- 未运行时抓包，因此无法给某次实际刷新归因到 `kaccountsdk` 还是 CEF 内账户 JS；两者端点与请求体相同且本机均有触发条件证据。
- 原生加密记录未解密；未读取或记录真实令牌原文。
- 团队文档部分页面仍是远程 kdocs 应用，原生侧重模型、权限、同步与导航；不能将全部 UI 都归为 Qt。
- 已 live 验证三个 connector 主机（`login.psvr` 默认 UDP；`logintcp/logintcpnv` 需小写 `protocol=tcp|udp`）与 `login.wpscdn.cn` 三个配置；**仍未对 `cloudpushsdk` 的持久 TCP/UDP 通道做 live 连接、TLS/加密帧解密或心跳抓包**，`KCloudChannelEncrypt` 算法未恢复。`push.psvr.wps.cn` 路径未解；`/api/v1/pull` 与 `pullInterval` 也没有 live 样本。
