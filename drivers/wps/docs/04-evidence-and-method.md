# 04. 证据、方法、可复现性与未决问题

## 1. 研究对象与身份

安装位置：`C:\Program Files (x86)\Kingsoft\WPS Office\12.1.0.20784\office6`，产品版本 `12.1.0.20784`，本机类别 `wps365_edu`。

| 模块/产物 | 大小（字节） | SHA-256 / 摘要 |
| --- | ---: | --- |
| `kaccountsdk.dll` | 2,404,736 | `2b5659addf6302afe4da17f36858ff02c671b007b4a4eafbc26f3f02fd01bf30` |
| `kqingaccountsdk.dll` | 3,727,744 | `555aa46bc4ecf23312b532bee698d789b09a0f9be633c2b27aa76ae708886d1f` |
| `addons\qing\qingbangong.dll` | 30,448,000 | `ea6c610fc236d723a8ae273202854cc4d7a52fa9659502bb0e69087e3259343c` |
| `qingipc.dll` | 3,755,392 | `6c5d1a6034bc5802993b4050a56a6e0ee18ce6be646eec25710517cfc878b13c` |
| `addons\ksyncengine\ksyncengine.dll` | 1,169,280 | `43daf4501271fc6263c1f659cfae39422a90b6672e21977ba5125294079bac6c` |
| `addons\qingbatchupload\qingbatchupload.dll` | 313,728 | `4d157b6791b1e8e352556963324bc307e722f8be7c888b65513a8cea77cecb7` |
| `addons\yunkitapi\yunkitapi.dll` | 2,599,296 | `001c194be25af106d9e93a2677ae23af9abd09a29c31067f79765252c9e1d737` |
| `kdownload.dll` | 446,336 | `125547001c3b1e55a281f3c679e2e2cf75a1a93ce4d0ee871bbc84429083ed2` |
| `addons\kccsdk\kccsdk.dll` | 378,240 | `87279a253b9b8ce46175134764e143a5241555f45e96da7bd7509162f15a050a` |
| `addons\knetwork\knetwork.dll` | 650,624 | `074cc5a43e20c68336d4c3da869e8b652f8f74fb3b8815a969dfefa6d1fbf688` |
| `addons\ksoftbus\ksoftbus.dll` | 980,352 | `e9a348ed275011e0a9e68bdc1463af25865f6e7a61f45bb22d334797832d6e9a` |
| `addons\ksoftbuscore\ksoftbuscore.dll` | 1,163,648 | `c742bf495f21d40a19e479ff6ec91754ad155ac6f354ada30481daf2c18ab1b4` |
| `addons\kcef\kcefwebview.dll` | 1,211,776 | `7d371a9d7195483e60ca186b0504b601a0f746b3ac2cf3e8f6276b2551445e73` |
| `addons\kpromewebapp\kpromewebapp.dll` | 523,136 | `a4a57053e2183c7fc9db223c78ca1736716db6cef27dd29fad6b76d6e2e21e03` |
| `addons\kpromebrowser\kpromebrowser.dll` | 3,747,712 | `33ccb7b54dda15428aabd698c02127fba28b45bfd401a6d6d679a475af80f21e` |
| `addons\kwpscloudmodule\kwpscloudmodule.dll` | 2,615,168 | `06c5f33f3e4c0bde582f6fb0cbd9433e61b99823d69c93bb2ed33a8ddacf1c8d` |
| `wpscloudsvrimp.dll` | 655,744 | `68e90f2a24ffda9fb0c76769c07983f0d5e8853cde211fb5c8b35a0851a4d712` |
| `addons\cloudpushsdk\cloudpushsdk.dll` | 458,112 | `c4dfcf3a193626370d51bebde21eb73a619cfa2af698a059e137fdf1c27f4ceb` |

PE 为 Windows PE32 x86，IDA/Ghidra 镜像基址 `0x10000000`（若换基址需重定位）。调试符号路径中出现 `rc_bugfix_master_v12_2503`；未带完整 PDB，函数名部分来自导出、RTTI、日志格式字符串或调用启发式，文档已标注。

## 2. 证据来源与工具

1. **真实账号动态实验（实测）**
   - 使用用户提供的 WPS365 EDU Cookie 副本，仅存于本机临时文件；网络请求直接到 WPS 官方域名。
   - 只读：`islogin`、团队/私人列表、文件列表、下载票据及对象存储范围读取、`grant_token` 各类正反例。
   - 可回滚写实验：在 MoeTeam 中创建临时目录/文件，上传 37 字节文本，下载比对内容，改名、复制、移动到另一临时目录、删除；最后 Team 根恢复原三项。使用一次性的 Go 集成测试调用真实驱动方法，测试结束删除临时代码。
   - SQLite 内存库验证 `op.MustSaveDriverStorage` 写回续期 Cookie。
   - 2026-12-21 追加只读事件形状探测：`GET drive.wps.cn/api/v3/events/status_info`、`/api/v3/groups/2438391622/events?offset=0&count=3`、`/api/v3/events?offset=0&count=3`；均为 200，字段见 06/OpenAPI。同日补充 `GET login.psvr.wps.cn/api/v1/connectors`（Cookie+客户端头，200 JSON；Token 已脱敏）、`logintcp/logintcpnv` 负结果以及 `login.wpscdn.cn/params/{login_params_tcp.json,login_params_udp.json,public_keys.json}` 探测。**未建立 `cloudpushsdk` 持久 TCP/UDP 连接、未抓包/解密。**
2. **Web 前端静态/渲染输出**
   - `GET https://www.kdocs.cn/latest`（最终到365）保存响应，解析 `window.__API_CACHED__`、`window.__INITIAL_STATE__`、HTML script 列表，再下载初始 JS 分块到临时目录分析。仅用于确认同一端点及团队分类，不是凭据来源。
3. **原生 PE 静态分析**
   - Python `pefile` 读取节/导出/导入/RVA，字符串提取覆盖 ASCII/UTF-16LE；
   - Capstone 5.0.7 x86 反汇编（含 skipdata 扫描 xref）；**对未绑定 REA 原生 provider 的模块，允许直接以 PE 文件偏移/ImageBase 映射的 VA 做精确反汇编并作为可复核证据**，须记录文件偏移或 VA、模块 SHA-256、工具版本，且不把反汇编近似当原始源码。`cloudpushsdk.dll` 的推送符号/端点即采用此路径；直接文件偏移与镜像 VA 不可混写。
   - IDA Pro 8.3 本地便携版：`idat64.exe -A -S<script>` 对 kaccountsdk/kqingaccountsdk 副本做部分 Hex-Rays，子任务 oauth-refresh 得到 `KQingController::onLoginHasWps_sid`、`LoginWithExtParams`、OAuth token/refresh 等较完整伪代码；对 kaccountsdk 全量自动分析很慢，因此 rest timer/response 结论由精确指令证据支撑；
   - REA 目标无关的 PE/string/inventory 工具用于模块盘点；此机 REA 原生 provider 当时未绑定，直接使用 IDA/Capstone 补足。对 `cloudpushsdk.dll` 使用 Capstone 直接 PE 偏移反汇编；推送连接、encryption 与 connector 端点均按静态证据记录，未将其冒充 live 验证。没有使用 Frida 注入或内存改包。
4. **运行中系统只读观察**
   - PowerShell `.NET Process.Modules`/`Win32_Process`、Get-Process 观察父子进程与加载模块；
   - 读取注册表值名/非敏感开关与文件元数据；本机临时副本分析，敏感值只比较长度/哈希/存在性；
   - 子任务只读探测命名管道存在/同用户可打开、TLS 握手、未认证错误 JSON；未修改运行中客户端数据。
5. **独立复核**
   - 根代理先自行确认 web SDK 的 `refresh_token` 行为并用 Python/urllib 实测 grant_token。
   - 多个子任务独立反汇编原生账号、原生文件操作、同步引擎、IPC、其他桥接模块；结论交叉一致后才写入文档。静态推断/动态实测严格分开。

## 3. 关键证据索引

| 结论 | 直接证据 |
| --- | --- |
| 原生+CEF 混合客户端 | 进程/模块枚举；`wpscloudsvr` 加载 qing/account/ksync/cefwebview；renderer 只加载 libcef/jscefservice；`host_handler_config.ini` |
| 原生续期请求格式 | kaccountsdk `buildUpdateDataRequest 0x100509f0` 分支 `0x10050b25`：QJson insert grant_type→refresh_token，compact序列化，path `0x1019b470` |
| 原生 timer TTL/超时 | `KAccountData::update 0x10046750` type30/source timer→15,000ms；`KUpdateAuthInfoController::restartCheckTimer 0x100fae20` 公式；`onRequestAuthInfoFinished 0x100f9d10`；cookie映射 `0x10047630/0x10046ca0` |
| Web SDK 同端点 | `init.dwmj.npm.ede226ec.js` `ie()`→`/passport/secure/api/grant_token`、`checkKsoSid` |
| 实测续期 | 旧混合会话：Python POST两域成功，仅 exp/nexp→64800，缺元数据可续回，Go真实Init+SQLite持久化通过；新密码登录原生 `.wps.cn` 会话：account.wps.cn成功并轮换 kso_sid/cv/rtk/itk/rtk_p，account.kdocs.cn返回401 authorization unsupported；Go驱动修正主机后连续两轮真实轮换均保存并列出团队 |
| 团队文档 | 实时／api/v5/groups 返回 MoeTeam/数据集；原生 qingbangong 字符串 `/api/v5/groups`；kstartpage/qingbangong 团队符号 |
| 普通文件操作 | 驱动真实验证列目录、create_update上传、PUT存储、commit、下载、建目录、改名、复制、移动、删除；原生 KQingServices/Handler字段与HTTP表交叉 |
| 上传细节 | qingbangong 上传器 RTTI/字符串、v5 create/update/block/fcsync/rapid端点、chunk MD5、版本冲突日志、batch_upload_table列 |
| 同步状态机 | ksyncengine RTTI/方法名 `_fetchLocalDiff…_scheduleDownTask`、任务类、ReadDirectoryChangesW、CF API CLSID、yunkitapi RPC名 |
| 本地 IPC | 管道实时枚举/打开；Thrift RTTI/符号；kwpsserver TLS1.3、HTTP4709错误JSON；qingipc 23 exports、KQingServices方法；qingbangong 170注册项 |
| OAuth refresh 是分支 | kqing IDA：`LoginWithExtParams` flags→isGetToken；`onLoginHasWps_sid`→obtainAccessToken；`sub_10059F30/sub_10034960` refresh；普通会话直接vtbl+120 |
| WPS-2 | ksolite `0x102f4550` core signer；MD5/SHA1调用点与公式；kaccountsdk `0x1004c830` 等效 |
| softbus | ksoftbus `0x430c0–0x4342c` header builder、HMAC调用、格式字面量；ksoftbus/ksoftbuscore routes/stream字段 |
| 原生云端推送 | `cloudpushsdk.dll`（SHA-256 `c4dfcf3a…4ceb`）Capstone 直接 PE 偏移：`KCloudNotifyManagerPrivate::_initPushConnection`、`KConnection::connectToServer/onReadyRead/reconnect`、heartbeat、`KAuth`/`KCloudChannelEncrypt`；端点 `login.psvr.wps.cn`/`logintcp.wps.cn`/`logintcpnv.wps.cn /api/v1/connectors`、`push.psvr.wps.cn`、`login.wpscdn.cn/params/*.json`；`qingbangong` 动态加载 `CloudNotifyManagerInstance`、`KCloudPushBizSdkInstance::registerPush` 与三个 push agents；`ksyncengine` 的 `KSyncEngineNotifySyncTask`/`cloudNotify`/`slot_folderHasChange`。**live 2026-12-21：**`login.psvr` connectors 带 Cookie + `client-type`/`client-chan`/`client-ver` 返回 200 JSON（Connectors/Token/Timeout/is_mark_chan；Token 脱敏）；`logintcp/logintcpnv` 带小写 `?protocol=tcp|udp` 返回 200 TCP/UDP connector 列表，缺 query 为 400 缺 `LoginReq.Protocol`、POST 404；`login_params_tcp/udp` 200 `{"login_retry_rate":100}`；`public_keys.json` 匿名 200 keys（另次 504）。**持久 TCP/UDP 通道未 live 连接/抓包**；帧/握手静态分析见 07。 |
| 原生登录 URL/Cookie 路径 | `kqingaccountsdk.dll` raw `0x24b280`：`account.wps.cn/v1/accountlogin?hidetitle=true`；匿名 GET 200（2026-12-21）；live 续期响应的 `itk` Path `/passport`、`rtk_p`/`rtk` Path `/passport/secure`；`cookieCheck` 非原生字面量（详见 02 §4.1） |
| 冲突/版本（静态，推断分开） | 错误索引 2=`fileVerConflict`、23=`fileNameConflict`；`KQingAsynUploaderBase::_checkFileVersionConflict` 比较云端 `fver` 与本地；`checkConflictBeforeCommit2Server` 是 yunkit RPC（非已证 HTTP）；`.CONFLICTBK`/`.QINGBACKUP`、`versionConflict2020` 默认 true；未发现普通 create_update/commit 的 `fver` 或 `baseversion`/`base_version`/`baseVersion` 明文串。无 live 冲突触发。 |
| 事件拉取响应（live 2026-12-21） | `GET drive.wps.cn/api/v3/events/status_info` 200：顶层 `groups,last_event_operatorid,last_eventid,shared`；group/global `events?offset=0&count=3` 200：顶层 `events` 新→旧，事件含 `id,groupid,group_name,fileid,commentid,type,data_version,data{fname,fver,fsize,ext,parentid,parent_name},hidden,ctime,mtime,operator{id,name,avatar,corpid},unread`；实测类型仅 `file_create/file_delete/file_update`。 |

## 4. OpenAPI 规范说明

- 文件：[openapi/wps-native-openapi.yaml](openapi/wps-native-openapi.yaml)，由 [openapi/build_spec.py](openapi/build_spec.py) 生成，OpenAPI `3.0.3`，可用 Swagger UI/Redoc/Postman 导入，`openapi-spec-validator 0.9.0` 校验通过。
- 覆盖 **251 个路径、267 个操作、45 个 schema**（以最终生成命令输出为准）；每个操作带 `operationId,tags,summary,responses` 以及 `x-confidence,x-evidence,x-runtime-validation`；部分操作有补充 `description`。顶层 `security` 声明默认 Cookie 方案，具体操作未逐个重写操作级 security；公共登录候选在语义上不要求已有会话。
- **verified-live 38 项**：其中含 2026-12-21 匿名验证的官方登录页（`loginAccountPasswordPage`）、本轮 live 事件形状探测（`eventsGroup`/`eventsGlobal`/`eventsStatus`，均标明日期 2026-12-21），以及 cloudpush connector `login.psvr.wps.cn/api/v1/connectors` 与 `login_params_tcp.json`/`login_params_udp.json`/`public_keys.json` 配置（`pushConnectors`/`pushConfigLoginTcp`/`pushConfigLoginUdp`/`pushConfigPublicKeys`，均标明日期 2026-12-21）；**native-static 217 项**（含 `/api/v1/pull` 回退候选与 `logintcp/logintcpnv` 未解请求形态）；**web-static 6 项**；**driver-code 2 项**；**inferred-path 1 项**；**hypothesis 3 项**。新增 schema：`WpsEvent`、`EventData`、`Operator`、`EventStatus`、`EventsEnvelope`、`PushConnector`、`PushConnectorsResponse`、`PushLoginParams`；扩展 `x-wps-research.native-push`、`native-login`、`conflict-version` 明确区分静态证实、推断与未验证边界。静态候选的 HTTP 动词、请求体/响应体可能为推断；不应当作官方保证或全部真实可用。演练中返回403/404/405的候选保留原置信度，只在 `x-runtime-validation` 标明负结果，详见06。
- 敏感/动态值如 Cookie、签名 URL、appkey 不硬编码在示例中；`securitySchemes` 只声明 Cookie 名。
- 本地 Thrift/Qt IPC/JS bridge 不是 HTTP，无法诚实建模成普通 OpenAPI path；放在 `x-wps-research.native-ipc` 扩展与 markdown 文档/附录中，避免伪造可调用 HTTP 端点。

构建/校验：

```powershell
C:\miniconda3\python.exe drivers\wps\docs\openapi\build_spec.py
C:\miniconda3\python.exe -c "import yaml; from openapi_spec_validator import validate; validate(yaml.safe_load(open(r'drivers\wps\docs\openapi\wps-native-openapi.yaml',encoding='utf-8'))); print('valid')"
```

## 5. 驱动验证命令与结果

```powershell
go vet ./drivers/wps
go test ./drivers/wps -count=1 -timeout 90s
```

测试包含原团队功能与新增续期：Cookie 合并、原生 TTL/30s下限、重试退避、HTTP200但缺result/错误结束状态、请求超时、成功/失败/轮换、Init/login重试、后台循环/取消后无新请求、团队分页/去重/错误等。最终运行通过。完整仓库全部测试与 race detector 未运行；race 需要 cgo/gcc，环境无 C 编译器，故使用普通测试。互斥/取消逻辑经过单测与 `go vet`，未宣称 race-detector 验证。

真实环境驱动验证（临时测试最终删除，不提交凭据）：

- `Init` 对提供 Cookie 成功续期：`exp 259200→64800`，`nexp 129600→64800`；`wps_sid/kso_sid/csrf/cv` 指纹不变；
- SQLite 持久化的 `Addition.cookie` 与内存更新一致；第二次同值续期不重复保存。此路径为框架 `op.MustSaveDriverStorage` 的尽力写回：框架重试耗尽后只记日志，长期数据库故障时内存已更新而磁盘可能仍是旧值；
- 续期后 `List(root)` 返回四项；团队 API 可用。
- 新密码登录（Geetest v4 滑块验证码经第2次尝试通过）得到原生 `.wps.cn` 会话后复测：最初 Business 模式错误请求 account.kdocs.cn，续期返回401 `TokenInvalid: authorization unsupported`，驱动按“仍可用Cookie但续期暂时失败”启动重试；定位为域名不匹配后改为所有模式统一 account.wps.cn。随后 Go `Init` 成功，`data.jwk` 存在但不需解析，Cookie 实际轮换 `kso_sid/cv/rtk`，新增 `itk/rtk_p`、删除 `rtk_s`；第二次刷新再次轮换并再次调用持久化 hook（共2次），TTL=nexp129600秒返回36h，根目录4项。此最终实测修正并替代了仅依据旧会话/网页域名作出的 account.kdocs 假设。
- 新会话另有独立只读探测任务，共120次请求（62次200、45次404、6次403、5次405、1次503、1次400），覆盖用户/团队/事件/搜索/元数据/回收站/空间等；成功与负结果、方法纠错见 [06-live-probe-results.md](06-live-probe-results.md)。本轮据此修改了续期主机、严格结果判定、超时、文档置信度以及 OpenAPI 中的搜索/路径/空间等方法主机信息。
- 实测验证完成后、文档整理期间，同一份旧 Cookie 再次检查变为 HTTP403 `{"result":"userNotLogin","msg":"userNotLogin","reason":"RESET_MY_PASSWORD"}`（WPS 账户侧会话重置，不是驱动错误改写）。这验证了不可恢复失效路径：`grant_token` 同样403，`Init` 返回登录检查和续期双重失败，旧 Cookie 保持原样；需要用户重新登录取得新 Cookie。后续测试若拿到新会话应重跑真实 `Init`/SQLite 集成测试。

## 6. 已知未知与后续验证清单

### 6.1 续期/登录

- 未等待18或36小时观察实际定时刷新；周期由原生反汇编、服务端两次返回的TTL（64800/129600秒）与短 TTL 单测验证。原生外层任务调度器的周期与跨进程 `LastRefreshId` 完整协议未解。
- 新原生密码会话已提供真实轮换样本：`kso_sid/cv/rtk/itk/rtk_p` 连续两轮变化；`wps_sid` 两轮不变。旧混合会话曾仅更新 exp/nexp。长期轮换周期与 `data.jwk` 对PoP的完整用途未动态追踪。
- 原生授权升级 `data.hints=="upgraded"`、PKCE/PoP/`X-Pop-Token` switch_user、`kso_sid` 升级只是记录，驱动未实现升级；当前普通 Cookie 续期不需要。
- OAuth `isGetToken=1` 分支只静态确认，未在账号触发；`/oauthapi/*` 完整 host、字段/错误数值未抓包验证。第三方提供方实际回调参数未逐个恢复。
- 标准 WebAuthn/FIDO 与 passkey 后端的关系未知；QR 登录无独立轮询 URL 字面量，由 webview JS 完成，未动态抓取。
- 原生加密 token 存储（DPAPI/QSettings/自定义解密）未解；不打算在驱动复用本机密钥。

### 6.2 文件/上传/同步

- HTTP 动词：已验证 create_update PUT、GET列表/download、POST folder、PUT rename、POST batch/copy/move/delete、commit POST。原生静态支持 create/update/fcsync PUT、block POST/PUT/DELETE、merge POST；rapid GET、search v5 POST、v3列表GET 等为静态推断。批量异步进度/取消等映射未实测。
- 许多响应字段仅从解析器/错误日志恢复；OpenAPI为未确认部分保留 generic object/additionalProperties，不声称完整 JSON Schema。
- KQingIpcSvr 170 注册项、qingipc250 tokens、Thrift pargs322/246 named 已目录化；但同名方法的 typed arg字段ID、重载、实际转发路径和跨版本兼容未全解。
- Thrift framing/TAsync/TCompact握手未完成；`kwpsserver` sign/ks_local_token算法未恢复；`0.0.0.0:58949` 归属/协议未验证。
- 完整原生上传分块参数取值、fcsync补丁算法、uploadPing/deleteBlockUpdate请求体、重试数值间隔、冲突解决策略未动态验证；驱动目前只实现普通票据PUT/POST/commit。
- **版本/同名冲突未动态触发**：`fileVerConflict`(索引2)、`fileNameConflict`(索引23)、`_checkFileVersionConflict` 比较 `fver`、`checkConflictBeforeCommit2Server` RPC、`.CONFLICTBK`/`.QINGBACKUP` 与 `versionConflict2020` 均来自静态/派生证据；未制造冲突，也未验证 `checkConflictBeforeCommit2Server` 是否映射到 HTTP。未发现普通 create_update/commit 的 `fver` 或 `baseversion`/`base_version`/`baseVersion` 明文参数（负向静态搜索），不能据此断言服务端不存在未文档化版本条件。文件锁 IPC 的用途（在线文档协作 vs 通用同步互斥）是推断。
- 同步任务优先级/线程数/重试定时数值未全反编译；CF API行为仅静态。
- `softbus` HMAC canonical字符串、加密/stream状态码仅部分；HTTPDNS Authorization算法未恢复。
- 错误数字索引为静态派生；某些字段拼写（`destory`,`bSycing`,`Rerty`,`Get`等）保持二进制原样。

### 6.3 推送、事件拉取与登录入口

- **cloudpushsdk 仅 connector/配置 HTTP 已 live 验证**：`GET login.psvr.wps.cn/api/v1/connectors` 带 Cookie + `client-type`/`client-chan`/`client-ver` 返回 200 JSON（`Connectors/Token/Timeout/is_mark_chan`，Token 已脱敏）；`logintcp/logintcpnv` 带小写 `?protocol=tcp|udp` 返回 200 TCP/UDP connector 列表（缺 query 400 缺 `LoginReq.Protocol`，POST 404）；`login_params_tcp/udp` 200 `{"login_retry_rate":100}`；`public_keys.json` 匿名 200 keys。`push.psvr.wps.cn` 路径未解。**持久加密 TCP/UDP 连接仍未执行握手/心跳抓包/`KCloudChannelEncrypt` 解密**；对应 OpenAPI 操作已分别提升或保留 native-static，不能宣称整个推送客户端已验证。完整静态协议见 07。
- **事件拉取已 live 验证形状**：2026-12-21 只读探测 `status_info`、组事件与全局事件（`offset=0&count=3`）均 200；`events` 新→旧，字段见 §3/06。实测 `type` 仅 3 种，非穷举。`/api/v3/files/{file_id}/events` 未在本轮实测；`/api/v1/pull` 与 `pullInterval` 仍是 native-static 回退候选。
- **登录 URL 仅匿名可达**：官方登录页匿名 GET 200 不代表登录成功/会话有效；`cookieCheck` 非原生必需字段，`itk`/`rtk_p` 路径作用域由静态字面量与 live 续期 Set-Cookie 交叉支持。

## 7. 脱敏与临时环境

- 文档/仓库不包含实际 Cookie、wps_sid、kso_sid、CSRF、签名下载 URL、用户头像 URL 中的密钥参数或原生内嵌 appkey 私值。
- 临时凭据、下载的 JS、PE 副本、IDA 数据库、逆向脚本、Go 工具链位于系统临时目录，不属于交付物并在结束时清理。
- 为让本机 IDA 8.3 加载其自带 Python 3.11，设置过当前用户注册表 `HKCU\Software\Hex-Rays\IDA\Python3TargetDLL` 指向 `C:\Portable Softwares\IDA 8\python311\python3.dll`；`idapyswitch` 的自动复制因安装目录 ACL 部分失败但注册表配置使 IDAPython 可用。未修改 WPS 安装文件。
- 为静态/验证安装的临时 Python 包（capstone、pefile、PyYAML、openapi-spec-validator）位于用户 Python 环境；不写入 OpenList 的 go.mod。
