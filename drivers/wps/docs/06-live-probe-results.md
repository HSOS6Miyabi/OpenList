# 06. 真实接口演练结果与测试驱动修复

> 本轮由独立测试子任务使用真实账号在有网络的环境调用只读接口；凭据/临时 Cookie 仅在系统临时目录，不写入仓库或本文。文档只记录状态、参数名、顶层字段与脱敏后的统计。所有请求为读取/续期，无上传、删除、改名、分享变更。

## 1. 测试环境与会话恢复

- 原用户提供 Cookie 在较早阶段完成过团队读、写、续期实测；随后再次使用返回 HTTP403 `{"result":"userNotLogin","msg":"userNotLogin","reason":"RESET_MY_PASSWORD"}`。这是 WPS 账户侧会话重置，不是驱动误写。
- 测试子任务用用户授权账号在官方登录页完成密码登录。登录出现 **Geetest v4 滑块拼图验证码**：第1次选孔失败，重新取题、按缺口颜色/纹理匹配后第2次通过。浏览器最终 Cookie 包含 `.wps.cn` 原生会话。
- 测试由浏览器登录获取 Cookie，再由独立 Node/Python 只读请求程序发送到 `drive.wps.cn` 与 `365.kdocs.cn/3rd/drive`；后者均返回真实数据。`account.kdocs.cn` 与 `account.wps.cn` 的读取接口也都可用（只读请求未修改浏览器/驱动 Cookie Jar）。
- 请求总数 **120**：HTTP200 **62**、404 **45**、403 **6**、405 **5**、503 **1**、400 **1**。许多404是故意探查的候选路径/错误动词/错误主机，不能解释为WPS整体不可用。

## 2. 续期：测试发现并修复的关键问题

### 2.1 Cookie 子集导致两种行为

完整新会话包含根 Cookie 及 `/passport`、`/passport/secure` 路径限定的 `rtk/rtk_p/itk`。子任务对照实验：

- **仅根 Cookie（无 rtk/rtk_p/itk）**：`account.kdocs.cn` 与 `account.wps.cn` 都返回 HTTP200 `result=ok,data={}`，只更新 `exp=nexp=64800` 及 Max-Age64800，重复2–3次幂等，不轮换会话。
- **完整 Cookie（含路径限定令牌）**：`account.wps.cn` 返回200，`data.jwk` 存在；轮换 `kso_sid,cv,rtk,rtk_p,itk`。`account.kdocs.cn` 返回401 `TokenInvalid: authorization unsupported`，尽管响应仍下发 `exp/nexp=64800`。
- **驱动修复：** 旧实现按 Business/Personal 选 `account.kdocs.cn`/`account.wps.cn`；仅旧混合会话碰巧都可用。现统一使用原生 `account.wps.cn`，并继续支持两种响应（仅TTL更新或整Jar轮换）。`account.kdocs.cn` 对无路径令牌子集仍可用，但不是原生完整会话的安全主选。
- **真实 Go 复验：** 新会话驱动 `Init` →200；第二次刷新再次轮换不同 `kso_sid/cv/rtk/itk/rtk_p`，持久化 hook 两次都被调用且新 `itk/rtk_p` 已保存；返回延迟 `36h`；`List(root)` 4项。新会话已实际证明整头合并/轮换，而非只改TTL。
- `islogin` 在新 `.wps.cn` 会话下 `account.kdocs.cn` 与 `account.wps.cn` 均200，因此以登录检查是否成功不能推断续期主机。

### 2.2 驱动代码修复及回归测试

除续期主机外，审计与实测驱动本次修正：

1. 续期成功严格要求 HTTP成功、`result=="ok"`、响应有 Set-Cookie；`islogin` 也要求 `result=="ok"`，不把200空结果当有效登录。
2. 15秒超时移入 `refreshSession`，覆盖 Init 与后台刷新，并增加30ms缩短超时的单测。
3. 增加 HTTP200 缺 `result` 不写Cookie、Init 拒绝缺 `ok` 登录等测试。
4. 明确持久化为框架 `MustSaveDriverStorage` 的尽力写回（最多5次重试，失败只记日志），日志不再宣称数据库一定已落盘。
5. OpenAPI置信度区分实测、原生静态、网页静态、推断路径、假设，不把网页路径或粗猜路径冒充原生静态；`authCheck` 记录实际 CSRF403 探测。

## 3. 新会话只读成功接口

以下均返回 HTTP200 JSON；除特别说明两个业务主机结果一致。

| 操作 | 方法与路径 | 参数/观察 |
| --- | --- | --- |
| 登录检查 | GET `https://account.{kdocs.cn,wps.cn}/api/v3/islogin` | result=ok；字段 account_num,companyid,current_companyid,is_company_account,is_plus,loginmode,result,userid |
| 团队列表 | GET `/api/v5/groups` | companyid=619603640,with_external_type=true,offset=0,count=100；返回 **2** 个企业团队：MoeTeam(2438391622)、数据集(2438412517)。与旧会话的 `/api/v5/groups` 4项含私人空间/备份不同，当前账号模式返回2团队；驱动合并逻辑仍工作 |
| 通用分组列表 | GET `/api/v3/groups` | 200，顶层 groups/has_next/result |
| Quick列表 | GET `/api/v5/groups/{gid}/files/quick` | MoeTeam、数据集；带/不带 linkgroup 均200；数据集空文件夹可用 |
| 文件夹列表 | GET `/api/v5/groups/{gid}/files` | MoeTeam根、数据集根/子文件夹；linkgroup和include参数可调用。文件字段见 `metadata` |
| 文件元数据 | GET `/api/v5/files/{fid}/metadata` | 测 410587359817、396684638777、396485263338、401509158112。`include=group` 返回fileinfo,groupinfo,user_acl,file_acl,file_zone,result；不带include少groupinfo；`with_link=true&from=preview&check_collaboration=true` 可调用 |
| 组内路径 | GET `/api/v5/groups/{gid}/files/{fid}/path` | 200，顶层 group_type,path,result |
| 按路径查文件 | GET `/api/v5/files/path?groupid&parentid&path` | 文件夹 `羊只品种数据集`200返回完整FileInfo(id401509158112,ftype folder,store1,…)；错误相对路径403 fileNotExists；含 `/` 名称403 illegalFname。注意规范已从旧POST改为GET |
| 全路径(v6) | GET `/api/v6/files/fullpath?fileids=410587359817,396684638777,396485263338` | 200，顶层 failed,paths,result；两主机一致 |
| 搜索v3 | GET `/api/v3/search/files` | `keyword=苏武` 与 `searchname=苏武` 均200返回2个文件；还返回 total,status,cloud_policy,recall_policy,files,extra,nlp_result |
| 搜索v5 | GET `/api/v5/search/files` | 200，返回files/groups/extra/result/status/total/cloud_policy/recall_policy/nlp_result |
| 搜索v6 | GET `/api/v6/search/files` | 200，返回 switch,total,files,cloud_policy,recall_rule,nlp_result,extended_recall_keywords等；本次`苏武`返回0，v3/v5为2，可能索引/召回差异，不是路由失败 |
| 回收站v5 | GET `/api/v5/recycles` | corpid=619603640,offset=0,count=20,withgroup=true；返回20项，顶层 expire,recycles,result；不带corpid也200 |
| 回收站v3 | GET `/api/v3/recycles` | 200 JSON数组，26项 |
| 收藏 | GET `/api/v3/favorite` | with_link=true&with_sharefolder_type=true；空列表，顶层 favorites,result |
| 同步标签 | GET `/api/v5/tags/4/items` | profile_key=syncfolder,offset0,count20 或省略profile_key；空 item_list/offset/result |
| 全局事件 | GET `/api/v3/events` | 200，顶层 events（约3.3KB） |
| 组事件 | GET `/api/v3/groups/2438391622/events` | offset0,count20；200，顶层 events（约8.8KB） |
| 事件状态 | GET `/api/v3/events/status_info` | 200，顶层 groups,last_event_operatorid,last_eventid,shared |
| 用户信息 | GET `/api/v3/userinfo` | 200，顶层 id,name,avatar,status,roamingswitch,regtime,vipinfo,corp,first_login,web_guide_versions |
| 企业空间用量 | GET `https://plussvr.wps.cn/spaces/v2/user/spaces/usage/companies/619603640` | 200，quota,usage |
| 团队空间用量 | GET `https://plussvr.wps.cn/spaces/v1/u/companies/619603640/groups/2438391622/spaces` | 200，group_usage,result |
| 公司空间v1 | GET `https://plussvr.wps.cn/spaces/v1/companies/619603640/space` | 200，comp_id,total,usage；drive/v365主机此路径404，必须 plussvr |

OpenAPI 的对应成功操作已提升 `x-confidence: verified-live`，并记录经核实的方法、主机、参数及响应顶层形状。`x-runtime-validation` 对未实测动词/字段仍保持诚实。

## 4. 方法/路径纠错与负结果

| 探测 | 结果 | 规范/实现处理 |
| --- | --- | --- |
| GET `/api/v5/search/files` vs POST | **GET200 result=ok**；POST404 | 规范把原错误POST改为GET并标实测；新增 v6搜索实测 |
| GET `/api/v5/files/fullpath` | 403 `ApiAccessDenied`（参数个数/不存在） | 旧 native静态POST保留为legacy候选；新增 v6 GET实测。POST v5最小/完整参数均404 |
| `/api/v5/files/path/fullpath` GET/POST | 404 | 新增假设候选并标负结果；v6为替代 |
| `/api/v5/files/path` POST vs GET | GET200（文件夹）；POST未成功 | 规范已修改为GET带groupid/parentid/path，标实测 |
| `/spaces/v1/companies/{id}/space` on drive/v365 | 404 | 规范改server为 plussvr，实测200 |
| `/api/mix/user/license` | account两域404 `result=LicenseNotFound` | 保留静态/实测负结果；需 license上下文或其他host |
| `/api/v5/spaces/userinfo/license` GET/POST `{}` | 两者405；OPTIONS200 result=ok | 标假设候选；仍需发现有效动词/上下文 |
| `/drive/v1/user/sync/folder/list` | v365/drive均404；换 `/3rd/drive/v1`、`/v1/user` 前缀仍404 | 规范标404，不将静态路径误当已验证 |
| `/drive/v1/user/group/files/{fid}/localedit/check` | v365/drive GET、POST及另一前缀均404 | 标404；可能需不同运行时/功能条件 |
| `/api/v5/developer/fileoplog/query` | GET、POST 404；末尾斜杠GET 503 | 标404/503；其他fileoplog写POST未实测 |
| 不存在路由对照 | `/api/v5/route...` 400/405；`/drive/v1/route...`404 | 说明404可能是路由/前缀或功能未启用，不能单独证明实现绝不存在 |

## 5. 2026-12-21 事件形状只读探测与未验证边界

本轮在既有会话上追加只读事件接口探测，**不计入 §1 的 120 次统计**。所有请求仅 GET，无写入；已对 cloudpush connector 与配置做只读 HTTP 探测（§5.3），但**没有连接 `cloudpushsdk` 的持久 TCP/UDP 推送通道**，因此持久通道行为仍未 live 验证。

### 5.1 成功探测与响应形状

| 探测 | 结果 |
| --- | --- |
| `GET https://drive.wps.cn/api/v3/events/status_info` | HTTP 200；顶层字段 `groups,last_event_operatorid,last_eventid,shared`。`groups`/`shared` 的内层形状未在本轮断言。 |
| `GET https://drive.wps.cn/api/v3/groups/2438391622/events?offset=0&count=3` | HTTP 200；顶层 `events`；**新→旧**顺序；`offset`/`count` 参数被接受。 |
| `GET https://drive.wps.cn/api/v3/events?offset=0&count=3` | HTTP 200；顶层 `events`；与组事件同为**新→旧**，同样支持 `offset`/`count`。 |

组/全局事件中观察到的事件对象字段（字段名来自 live 响应；值的类型按形状记录，不把推测当验证）：

```text
id, groupid, group_name, fileid, commentid, type, data_version,
data { fname, fver, fsize, ext, parentid, parent_name },
hidden, ctime, mtime,
operator { id, name, avatar, corpid },
unread
```

- 实测 `type` 仅 `file_create`、`file_delete`、`file_update`；**不是事件类型的穷举列表**，其他类型/字段可能在未观察事件中出现。
- `commentid`、`data_version`、`unread` 的标量类型在 OpenAPI 用 `oneOf` 或描述保留未知；`ctime`/`mtime` 按 Unix 秒（int64）描述，属于字段命名推断。`operator.avatar` 可能含敏感查询参数，未在文档中复述 URL。
- 事件列表按新→旧返回；不要假定后端保证严格排序或全量分页结束语义，驱动若使用应自行按 `id`/时间排序并处理重复。

OpenAPI 对应更新（已重新生成并校验）：新增 `WpsEvent`/`EventData`/`Operator`/`EventStatus`/`EventsEnvelope` 组件；`eventsGroup` 与 `eventsGlobal` 增加 `offset`/`count` 查询参数和 `EventsEnvelope` 响应；`eventsStatus` 使用 `EventStatus`；三者均提升为 `verified-live`，`x-runtime-validation` 与 `x-evidence` 标注 **2026-12-21**。`eventsFile` 未被本轮覆盖，仍保持 native-static。

### 5.2 负结果、未验证端点与 cloudpush 边界

| 项 | 状态/边界 |
| --- | --- |
| `GET /api/v3/files/{file_id}/events` | 本轮**未实测**，保留 native-static 候选；不能把组/全局事件成功外推到文件事件。 |
| `GET /api/v1/pull`、`pullInterval` | 原生静态字面量，作为离线回退候选收录；**未 live 请求**，`pullInterval` 是 query/body/响应字段未验证，OpenAPI 标 native-static。 |
| `login.psvr.wps.cn/api/v1/connectors` | **live 2026-12-21：GET HTTP 200 JSON**（需 Cookie 与 `client-type`/`client-chan`/`client-ver` 头；`client-type` 需 `wps-pc`、`client-chan` 仅校验非空；忽略 `protocol` query，默认 UDP）；响应 `Connectors[{Weight,Addr,Protocol:'udp'}]`、`Token`（不透明十六进制临时值，32–40 hex 观察值，已脱敏）、`Timeout:150`、`is_mark_chan:0`。OpenAPI 为 `verified-live`。 |
| `logintcp.wps.cn/api/v1/connectors`、`logintcpnv.wps.cn/api/v1/connectors` | **live 2026-12-21：必须带小写 `?protocol=tcp|udp`**，200 返回 3 个 TCP（:11111）或 UDP（:21111）connector；缺 query 或 `Protocol` 大写返回 400 非 JSON（缺 `LoginReq.Protocol`），POST JSON `{"Protocol":"tcp"}` 返回 404。OpenAPI 同一 `pushConnectors` 操作标 `verified-live`，含 `protocol` query。 |
| `login.wpscdn.cn/params/login_params_tcp.json`、`login_params_udp.json` | **live 2026-12-21：GET HTTP 200 `{"login_retry_rate":100}`**；OpenAPI 为 `verified-live`。 |
| `login.wpscdn.cn/params/public_keys.json` | **live（匿名）2026-12-21：GET HTTP 200 返回 keys**；具体 key 名/内容不在文档复述；OpenAPI 为 `verified-live`。 |
| `push.psvr.wps.cn` | 仅恢复主机字面量，未恢复路径；未连接；记录在 `x-wps-research.native-push`，不伪造 OpenAPI path。 |
| `cookieCheck` | 可选网页/校验参数，不是原生 `kaccountsdk`/`kqingaccountsdk` 字面量；未作为必需字段加入原生登录契约。 |
| 原生登录 URL `https://account.wps.cn/v1/accountlogin?hidetitle=true` | 2026-12-21 匿名 GET HTTP 200（WebView2 官方页可达）；**只证明页面可达**，未提交凭据/验证码，未证明登录成功。 |
| §4 既有负结果 | 仍有效；本次新增事件探测不改变任何既有 403/404/405/503 结论。 |

### 5.3 cloudpush connector / 配置 HTTP 实测（2026-12-21）

- **成功**：`GET https://login.psvr.wps.cn/api/v1/connectors`，请求头 `client-type: wps-pc`、`client-chan: wps-pc`（`client-chan` 仅校验非空）、`client-ver: 12.1.0.20784`，携带有效会话 Cookie；返回 **HTTP 200 JSON**：`Connectors: [{Weight, Addr, Protocol: "udp"}]`、`Token`（不透明十六进制临时值，32–40 hex；**实际值已脱敏，不写入报告**）、`Timeout: 150`、`is_mark_chan: 0`。`Connectors` 的具体地址/权重属于运行时临时数据，本文不复述。
- **TCP connector**：`GET https://logintcp.wps.cn/api/v1/connectors?protocol=tcp` 与 `logintcpnv` 同路径返回 200，3 个 `Protocol:"tcp"` 端点（当前端口 :11111）；`?protocol=udp` 返回 3 个 UDP（:21111）端点。**query 名必须小写**：缺 query 或 `Protocol=tcp` 返回 400 非 JSON（缺 `LoginReq.Protocol`，`x-kso-auth-status: notLogin`）；`POST` JSON `{"Protocol":"tcp"}` 返回 404。缺少三个客户端头依次报 400（`client-type`/`client-ver`/`client-chan is required`）；无 `wps_sid` Cookie 为 401。
- **配置**：`GET https://login.wpscdn.cn/params/login_params_tcp.json` 与 `.../login_params_udp.json` 均返回 **HTTP 200 `{"login_retry_rate":100}`**（24 字节，`application/octet-stream`，`Cache-Control: max-age=60`）；`.../public_keys.json` 匿名 GET 返回 **HTTP 200** `{"keys":[{"pkey1":"<base64 PEM>"},...]}`（3 个 pkey1；另一次 504 网关超时，需容错；未复述 key 内容）。
- **仍未验证**：拿到 ephemeral `Token`/`Connectors` 后未建立持久 TCP/UDP 连接，未做 `KConnection::connectToServer/onReadyRead/reconnect`、heartbeat、`KAuth`/`KCloudChannelEncrypt` 握手/解密；`push.psvr.wps.cn` 路径仍未恢复。OpenAPI 中 4 个 HTTP 操作已提升 `verified-live`（`pushConnectors`、`pushConfigLoginTcp`、`pushConfigLoginUdp`、`pushConfigPublicKeys`），新增 `PushConnector`/`PushConnectorsResponse`/`PushLoginParams`；持久通道仍非 live 结果。完整帧/握手静态协议与负向矩阵见 [07-cloudpush-protocol.md](07-cloudpush-protocol.md)。

**未测试持久 cloudpush 通道的明确含义**：`cloudpushsdk` 的加密 TCP/UDP 长连接、`KConnection::connectToServer/onReadyRead/reconnect`、heartbeat、`KAuth`/`KCloudChannelEncrypt` 的线上行为均未动态验证；文档与 OpenAPI 中关于长连接的内容仍是静态符号/字符串与调用方证据。不得描述为“已实测推送通道可用”或“已解密推送帧”。

## 6. 测试完整性说明

- `live-auth`、`live-drive` 子任务在给出主要结果后因框架错误 `PI_AI_ERROR` 未形成最终长报告；其结构化运行产物已由根代理读取核对，成功结论已写入06与OpenAPI，失败/未完成项不冒充成功。失败时刻之前的命令输出及已保存 sanitized JSON 可用。
- 新会话的120次探测没有执行写入，因此“新登录后写操作”尚待有权限上下文时回归；之前旧会话真实写入清单见03/04。测试发现的两个核心代码问题（续期主机、严格结果判定）已修复并通过单测+真实新会话续期/列表验证。
- 仅对 WPS 私有 API 测试当前账号权限；不同企业策略、应用版本、租户、角色可能返回不同结果。404/403不应向用户直接暴露为“接口不存在”的绝对结论。
- 测试未读取/输出真实 Cookie、密码、验证码答案、头像URL或签名查询值；报告中的用户名/团队名/文件名是用户账号内可见的非秘密业务数据。
