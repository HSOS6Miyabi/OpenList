# 07. WPS CloudPush 原生推送协议（`cloudpushsdk.dll` / `qingbangong`）

> 研究日期：2026-12-21。目标：从本机安装的 WPS 12.1.0.20784 的 `cloudpushsdk.dll`、`qingbangong.dll` 与在线 connector/CDN 配置还原 WPS 原生云推送协议，评估 Rust 重写或桥接可行性。
>
> 证据标签：**实测**＝本轮带真实登录 Cookie 或匿名在线探测得到；**静态**＝从安装二进制反汇编/字符串/RTTI/导入表得到；**推断**＝由静态结构推导但未用真实推送包验证。Cookie、Token 均不写入本文；实际运行值仅在系统临时目录。
>
> 约束：全程只读接口；未上传、未修改账号数据；未读取或输出 Cookie 原文。

## 0. 结论摘要

1. **当前部署同时提供 UDP 与 TCP connector。** 三个入口都按 **小写 `protocol=tcp|udp`** 选择协议；`protocol` 缺省时返回 UDP endpoint（21111）。`protocol=tcp` 返回 TCP endpoint（11111）。在 `logintcp*` 上 `protocol` 必需且大小写敏感（大写 `Protocol` 报 Go validator 400）；`login.psvr` 也接受 `?protocol=tcp`（实测 200）。
2. **连接器请求已实测打通**：必填头 `client-type`、`client-ver`、`client-chan` 与 `Cookie`；`client-type: wps-pc`、`client-ver: 12.1.0.20784`、`client-chan: wps-pc` 配合完整登录 Cookie 返回 HTTP 200 与 connector/Token。`client-chan` 服务端只校验“非空”，`wps-pc` 可用；二进制里它由配置读取，回退 `"unknown"`。
3. **线上帧不是裸 JSON。** TCP 与 UDP 共用 4 字节 magic `0x4b837900` 及同形前缀；TCP 为 24/25 字节头，UDP 为 33/34 字节头（多 8 字节 sessionId 与 1 字节 flag）。消息体是 **Apache Thrift Compact Protocol**（`TCompactProtocolT<TTransport>`），外层还有自定义帧头。
4. **UDP 系统包（`msgType==0x3c00`）明文传输**，内部 Thrift `m_header.m_type` 区分 InitSession(2)/UpDetect(5)/DownOfflineDetect(0x21)/DownCloseSession(0x25)/DownDataDetect(0x26)/DownAliveDetect(0x28)。握手后业务包在 `msgType` 不属于 `0x3c00..0x4000` 时进入 `KCloudChannelEncrypt::decrypt`；`0x1c00`（`MSGTYPE_SYS_AUTH`）与 `0x2001` 明文并绕过加密。
5. **KAuth 握手**：`Auth` 结构字段名已恢复（`appid`、`clientType`、`clientChannel`、`clientVersion`、`authToken`、`extend`、`accountDeviceId`、`accountDeviceName`、`roamingDeviceId`）；类型常量 `MSGTYPE_SYS_AUTH = 0x1c00`；接收端校验 `msgId == m_authMsgId`、响应结果字符串（`authSucc`）后才置认证成功。`Token` 是否直接填入 `authToken` 仍属**推断**。
6. **KCloudChannelEncrypt** 依赖本机 OpenSSL：RSA-OAEP(mgf1)+SHA256、AES-CBC、RC4、3DES-CBC。算法枚举 1/2/3 依次构造 AES-CBC/RC4/3DES-CBC 对象（枚举到类名映射为推断，vtable 0x1004f610/624/638 已观察到）。公钥可从 CDN `public_keys.json`（3 个 `pkey1`）和内置 PEM 取得。
7. **`folderHasChange` 不是 wire 字段或云推送 topic**：它是 `ksyncengine`/缓存归属层的 Qt 信号（见 03 文档），在 `cloudpushsdk` 与 `qingbangong` 的 ASCII/UTF-16 字符串中均未找到。云推送侧的订阅名是 `directRegisterPush`、`directPushMsg`、`cloudDocUdp.cloudDocPushMsg` 等，业务 payload 的 `topic/type/seqId/groupId/folderId/fileId/oldG/oldF` 由 `qingbangong!KNotifyMsgReceiverPrivate` 解码。
8. **可行性**：Rust 可独立实现 connector/HTTP 与 TCP/UDP 帧、Thrift compact、认证与加密；不需要 Qt。最大未决项是 **Thrift IDL 字段号**与 **KCloudChannelEncrypt 的密钥交换顺序/字段**（当前响应未返回 `EncryptInfo`，需抓真实推送包确认）。短期最稳的“推送可用”方案是先实现 connector+UDP InitSession/Auth（或直接抓包校验），长期用 Rust 原生重写；桥接 `cloudpushsdk.dll` 仅在必须复用 WPS 登录态时才有价值，且要求 32 位宿主/Qt5 KSO 运行时。

---

## 1. 组件、导出与 ABI

| 项 | 值 | 证据 |
| --- | --- | --- |
| 二进制 | `C:\Program Files (x86)\Kingsoft\WPS Office\12.1.0.20784\office6\addons\cloudpushsdk\cloudpushsdk.dll` | 实测路径 |
| 大小 / SHA-256 | 458,112 字节 / `c4dfcf3a193626370d51bebde21eb73a619cfa2af698a059e137fdf1c27f4ceb` | 静态（REA `inspect_native_exports`） |
| 格式 | PE32 x86，ImageBase `0x10000000`；`.text` RVA 0x1000、`.rdata` RVA 0x49000 | 静态（`pefile`） |
| 导出 | **仅 1 个**：序号 1 `CloudNotifyManagerInstance`，RVA **0x74a0** / VA `0x100074a0`；无转发 | 静态（导出表） |
| 调用约定 | x86 **`__cdecl`、无形参**；函数尾部为无 `ret imm` 的 `ret`，`eax` 为返回值 | 静态（`0x100074a0` 反汇编） |
| 返回值 | 一次性初始化后 `mov eax, 0x10063b20`：返回单例对象地址（vptr `0x1004abdc`；`0x10063b24` 存 0x64 字节内部对象） | 静态 |
| 关联宿主 | `qingbangong.dll`（30,448,000 字节，SHA-256 `ea6c610fc236d723a8ae273202854cc4d7a52fa9659502bb0e69087e3259343c`）的 `KCloudPushSdkProxy` 动态加载 | 静态 |

**`qingbangong` 集成（静态）**：字符串 `cloudpushsdk.dll`、`cloudpushsdk`、`tcp`、`udp`、`KCloudPushSdkProxy::_loadLib`、`CloudNotifyManagerInstance` 位于 `qingbangong` 约 0x15e8a50；随后调用导出并连接 `sigStatusChanged(int)`、`sigReportDcData(const QString&, QMap<QString,QString>)`、`sigMessageReceived` 等信号。`KCloudPushSdkProxy::_loadLib,loadlib fail! error=%1` 表明失败可退化。`cloudpushsdk/key_%1/` 是 SDK 配置命名空间。

**SDK 内部类（RTTI/字符串，静态）**：
- 管理器/业务：`ICloudNotifyManager`、`IBusinessNotify`、`KCloudNotifyManager`、`BusinessNotify`、`KCloudNotifyManagerPrivate`、`KCloudNotifyBase`、`KCloudNotify`、`KUdpNotify`。
- 传输：`KConnection`（`QTcpSocket`）、`KUdpConnection`（`QUdpSocket`）、`KLoginService`、`KAuth`、`KCdnService`、`KUdpInfoCollector`、`InfoCollector`。
- 加密：`KEncrypt::KCloudChannelEncrypt`、`ICloudChannelEncrypt`、`KAesCbcEncrypt`、`KRc4Encrypt`、`KTripleDesCbcEncrypt`。
- 观测到的管理器/业务方法名（静态，完整签名未恢复）：`KCloudNotifyManager::login`、`logout`、`createBusinessNotify`、`freeBusinessNotify`；`BusinessNotify::send`；信号 `sigMessageReceived(quint64, quint32, const MessageItem&)`、`sigError(ErrorInfo)`、`sigStatusChanged(int)`、`sigReportDcData(...)`、`sigConnectError(int)`。
- 依赖：`Qt5CoreKso.dll`、`Qt5NetworkKso.dll`（`kso_qt` 命名空间，Qt5 风格 `QMetaObject`/`QObject`/`QJsonDocument`）、`krt.dll`、`ksolite.dll`、`libcrypto-kso-1_1.dll`（OpenSSL 1.1 风格符号）、`WS2_32` 延迟导入；MSVC 2015+ 运行库（`VCRUNTIME140`/`MSVCP140`）。**Qt 精确小版本未从二进制证实**；仅能确认 Qt5 与 `kso_qt` 命名空间（静态）。

**桥接注意**：DLL 是 32 位，`wpscloudsvr.exe`/`qingbangong.dll` 也是 32 位；64 位 Go/Rust 进程不能直接 `LoadLibrary`。若走桥接，需要 32 位 helper 或通过 `qingipc` 管道；纯协议 Rust 客户端不受此限。

---

## 2. 登录与 Connector HTTP 接口

### 2.1 端点来源（静态）

`KLoginService::_request`（约 `0x1002b4b0` 起，反汇编证据 `0x1002b95f`–`0x1002be20`）包含端点与头名常量：

```
http://login.psvr.wps.cn/api/v1/connectors      https://login.psvr.wps.cn/api/v1/connectors
http://logintcp.wps.cn/api/v1/connectors        https://logintcp.wps.cn/api/v1/connectors
https://logintcpnv.wps.cn/api/v1/connectors
/api/v1/connectors
POST / GET / PUT / DELETE
client-type   client-ver   client-chan   auth-key   Cookie
wps_sid_auth=%1;wps_sids_auth=%2
```

配置键：`loginServiceUrlHttps`、`ksopush-login`、`ksopush-login-tcp`、`login-psvr`、`logintcp`、`logintcpnv`。源码先用 `ksopush-login`/`ksopush-login-tcp` 经 `KDomainMgr::getDomainUrl` 解析域名（`0x1002b95f`，`KDomainMgr::isIntranet` 为真时跳过），`[this+0x85]` 为 0 选 `ksopush-login`，否则 `ksopush-login-tcp`；实际 HTTPS URL 见上。`protocol` 字符串在 `0x1004e1d0`，`_request` 会走带 query 的 URL 构造（推断用于 `?protocol=tcp|udp`）。

### 2.2 请求头与实际生效值

反汇编 `0x1002ba0c`–`0x1002bc2b` 顺序设置：

| Header | 值 / 来源 | 实测 |
| --- | --- | --- |
| `client-type` | 常量 `"wps-pc"`（VA `0x1004ee28`） | 必填；`wps-pc` 成功 |
| `client-ver` | `0x1000b1b0` 读取版本配置（默认模板 `"8.1.0.X"`，键 `Version`），失败回退？ | 必填；`12.1.0.20784` 成功 |
| `client-chan` | `0x1000b0a0` 从配置读取，空则回退 `"unknown"`（`0x1004b7f8`） | 必填；**`wps-pc` 可用**；任意非空值（`ksopush-login`、`login-psvr` 等）也都通过 |
| `auth-key` | 条件分支：静态开关 `[0x100628ac]!=0 && [this+0xa0]==0 && !0x10009a70()`；值由 `0x1002a880` 计算；同时 `Cookie` 用 `wps_sid_auth=%1;wps_sids_auth=%2` 拼接 | 本轮**未发送** `auth-key` 也成功；属可选/旧分支 |
| `Cookie` | 正常分支通过 `IAccountSdk::getAuthProvider()` 注入；或调用方显式指定 | 必填；缺 `wps_sid` 时 401 |

实测请求（`GET`，`Cookie` 为登录后完整 Jar，含 `wps_sid`、`kso_sid` 等 16 项；值不记录）：

```
GET https://login.psvr.wps.cn/api/v1/connectors
client-type: wps-pc
client-ver: 12.1.0.20784
client-chan: wps-pc
Cookie: <full logged-in cookie jar>
```

### 2.3 匿名 + 已登录探测矩阵（实测 2026-12-21）

| 请求 | HTTP | Content-Type / body 摘要 |
| --- | --- | --- |
| `login.psvr…/connectors` 无头 | 400 | `text/plain; charset=utf-8`：`header client-type is required` |
| + `client-type: wps-pc` | 400 | `header client-ver is required` |
| + `client-ver`（任意非空） | 400 | `header client-chan is required` |
| + `client-chan`（任意非空） | 401 | `cookie wps_sid is required` |
| 上述三头 + 完整 Cookie（`client-chan: wps-pc`） | **200** | `{"Connectors":[...],"Token":"<redacted>","Timeout":150,"is_mark_chan":0}` |
| `login.psvr…/connectors?protocol=tcp`（三头+Cookie） | **200** | 3 个 `Protocol:"tcp"` endpoint（11111）；`?protocol=udp` 返回 UDP（21111） |
| `logintcp…/connectors` 无/错 query + 三头 + Cookie | 400 | 响应头 `x-kso-auth-status: notLogin`；Go validator：`Key: 'LoginReq.Protocol' Error:Field validation for 'Protocol' failed on the 'required' tag`（91 字节） |
| `logintcp…/connectors?Protocol=tcp`（大写） | 400 | 同上；**query 名区分大小写，必须小写 `protocol`** |
| `logintcp…/connectors?protocol=tcp` | **200** | 3 个 `Protocol:"tcp"` endpoint，端口 **11111**，`Token` 32 位十六进制 |
| `logintcp…/connectors?protocol=udp` | **200** | 3 个 `Protocol:"udp"` endpoint，端口 **21111** |
| `logintcpnv…` 同上 | **200** | 返回同样的 TCP :11111 / UDP :21111 列表（当前 DNS/网关结果相同） |
| `POST logintcp…/connectors` JSON `{"Protocol":"tcp"}` | 404 | `404 page not found`（不是该服务的正确调用形态） |

**为何 GET 会报 Go `LoginReq.Protocol required`**：服务端从 query 绑定到 `LoginReq.Protocol`（小写 `protocol`）；不是必须 POST。`login.psvr` 与 `logintcp*` 都按 `protocol` 返回对应协议列表；`login.psvr` 省略该参数时也返回 UDP（且接受任意非空 `client-chan`）。`x-kso-auth-status`/`x-kso-auth-raw-error` 是网关在匿名时先给出的认证诊断；`login.psvr` 的 401 是 `wps_sid` cookie 检查。

### 2.4 实测响应形状（脱敏）

`https://login.psvr.wps.cn/api/v1/connectors`（`client-chan: wps-pc`）与 `logintcp…?protocol=udp` 形状相同：

```json
{
  "Connectors": [
    {"Weight": 20, "Addr": "123.249.42.199:21111", "Protocol": "udp"},
    {"Weight": 20, "Addr": "124.70.93.189:21111", "Protocol": "udp"},
    {"Weight": 20, "Addr": "123.249.42.199:21111", "Protocol": "udp"}
  ],
  "Token": "<redacted; opaque hex string>",
  "Timeout": 150,
  "is_mark_chan": 0
}
```

`logintcp.wps.cn/api/v1/connectors?protocol=tcp`（及 `logintcpnv`）：

```json
{
  "Connectors": [
    {"Weight": 20, "Addr": "124.70.93.189:11111", "Protocol": "tcp"},
    {"Weight": 20, "Addr": "123.249.42.199:11111", "Protocol": "tcp"},
    {"Weight": 20, "Addr": "124.70.93.189:11111", "Protocol": "tcp"}
  ],
  "Token": "<redacted>",
  "Timeout": 150,
  "is_mark_chan": 0
}
```

说明：
- 列表长度、顺序、IP、端口本轮会变化（同一主机多次请求 IP 顺序变化，且有重复项），客户端应按列表加权/容错，不应写死。
- `Token` 长度/大小写在本轮两次入口不同：`login.psvr` 两次出现 40 位十六进制，`logintcp` 为 32 位十六进制；**视作不透明字符串**，不要假设固定长度。
- `Timeout:150` 单位未在二进制中证实（推断为秒），可作为登录/重连 TTL 上限；`is_mark_chan` 含义未知。
- 静态解析器（`KLoginService::_doForSuc`，0x10029e20 起）读取的键：`Connectors`、`Weight`、`Addr`、`Protocol`、`Timeout`、`Token`、`EncryptInfo`、`AlgorithmType`。**本轮响应没有 `EncryptInfo`**（因此当前大概率走未加密/兼容模式；推断）。
- `login.psvr` 返回 `Protocol:"udp"` 时，二进制仍会把它记为 UDP 连接；IP:port 中端口不是协议选择依据（11111 vs 21111 仅是当前服务端约定）。

### 2.5 CDN 参数与公钥

静态 URL（`0x1004e514` 等）：

- `http://login.wpscdn.cn/params/login_params_tcp.json`
- `http://login.wpscdn.cn/params/login_params_udp.json`
- `http://login.wpscdn.cn/params/public_keys.json`

实测（HTTPS 同路径也 200）：

| URL | 状态 | 响应 |
| --- | --- | --- |
| `/params/login_params_tcp.json` | 200 | 24 字节 JSON：`{"login_retry_rate":100}`，`Content-Type: application/octet-stream`，`Cache-Control: max-age=60` |
| `/params/login_params_udp.json` | 200 | 同上 |
| `/params/public_keys.json` | 本轮首次 504 `Gateway Timeout`；另一轮 200 长 1849 | `{"keys":[{"pkey1":"<base64 PEM>"},{"pkey1":"<base64 PEM>"},{"pkey1":"<base64 PEM>"}]}`；每个值 600 个 base64 字符 |

样本已保存为脱敏文件：[login_params_tcp.json](openapi/cloudpush-configs/login_params_tcp.json)、[login_params_udp.json](openapi/cloudpush-configs/login_params_udp.json)、[public_keys.sanitized.json](openapi/cloudpush-configs/public_keys.sanitized.json)。

**“二进制字节”问题**：本轮两个 params URL 均为合法明文 JSON（`7b226c6f67696e…`）。先前观察到的非明文响应更可能是该 CDN 对 `Accept-Encoding: gzip` 返回压缩体、或网关短暂返回了错误页；下载时应按原始字节/按 `Content-Encoding` 解压后解析，不应假定为 protobuf/加密。

配置键（静态）：`loginRetryRate`（对应 CDN `login_retry_rate`；100 可能代表 1.0 或毫秒/百分比，未定）、`login_retry_rate`、`authPubKeyUrl`、`cdnServiceUrl`、`publicKey`、`keys.ini`、`pkey%1`、`buildin`。SDK 还内置一个 PEM 公钥（`0x1004e638`…`0x1004e7e2`，`MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8A…`）作为 CDN 公钥不可用时的回退（静态）。

---

## 3. 传输帧格式

### 3.1 公共 magic 与前缀

抓到的/静态确认的帧头常量（均为小端）：

- magic：`u32 = 0x4b837900` → 字节 `00 79 83 4b`
- TCP version：`1`（内网/intranet 时 `3`）；UDP version：`2`（intranet 时 `6`）
- 两个解析器都校验 magic、version、header_len、`header_len + body_len == 可用帧长度`，否则返回错误/等待更多数据。

### 3.2 TCP 帧（`cloud_notify::protocol::Message::deserialize`，0x10036aa0；serialize 0x10036dd0）

| 偏移 | 类型 | 字段 | 说明 |
| --- | --- | --- | --- |
| 0x00 | u32 LE | magic | `0x4b837900` |
| 0x04 | u16 LE | version | `1`；intranet `3`（`0x10036b2e`–`0x10036b64`） |
| 0x06 | u16 LE | header_len | ≥ `0x18`(24)，intranet ≥ `0x19`(25)；正常为 24/25 |
| 0x08 | u32 LE | body_len | 负载字节数 |
| 0x0c | u32 LE | msg_type | 见 3.4 |
| 0x10 | u64 LE | msg_id | 递增/随机消息号，用于 ack/去重 |
| 0x18 | u8（仅 intranet） | intranet flag | 只有 `0x10009a70()` 为真时读取（静态） |
| header_len | bytes | body | Thrift Compact 序列化内容 |

解析返回码（反汇编）：`0`=成功；`1`=magic 错；`2`=数据不足（等待下一次 `readyRead`）；`3`=version 不在 {1,3}；`4`=header_len 小于 24/25。调用方 `KCloudNotify::onDataRecieved` 允许一个 TCP 读缓冲里拼多个帧并缓存残余（日志 `Too short data,wait left data.`、`Error: data split too times!`、`m_pushDataCache.size()`）。

### 3.3 UDP 帧（`KCloudNotify`/`KUdpConnection`，构造器 0x100241a0；解析 0x10024290；序列化 0x10024610）

| 偏移 | 类型 | 字段 | 说明 |
| --- | --- | --- | --- |
| 0x00 | u32 LE | magic | `0x4b837900` |
| 0x04 | u16 LE | version | `2`；intranet `6`（0x100245e0 返回 2/6） |
| 0x06 | u16 LE | header_len | `0x21`(33)；intranet `0x22`(34) |
| 0x08 | u32 LE | body_len | 负载字节数 |
| 0x0c | u32 LE | msg_type | 系统/加密标记；见下 |
| 0x10 | u64 LE | msg_id | 初始化由 `0x10024600` 分配；同一请求/响应复用 |
| 0x18 | u8（仅 intranet） | intranet flag | 仅 `0x10009a70()` 为真时出现（构造器默认写 1） |
| 0x20 | u64 LE | session_id | 客户端 InitSession 时为 0；服务端 InitSessionRsp 头里给出，之后必须匹配 |
| 0x28 | u8 | flag | 构造器默认 0；`_trySendInitSession` 的 flag 参数=1（字段映射未完全证实） |
| header_len | bytes | body | 系统包为 Thrift Compact；非系统包经加密后放入 |

UDP 解析校验（`0x1001a9ff`–`0x1001aa78`）：magic 必须等于 `0x4b837900`；version 必须等于 `2/6`；若本地已保存 session_id 非 0，则 `body+0x20` 的 u64 必须相等；`msg_type` 与 `0x3c00` 的差决定路径。一个 UDP datagram 只含一帧。

### 3.4 `msg_type` 与 body 路由（静态，决定性常量）

**UDP（外层头 `+0x0c`）**（`_dispatchPendingDatagram`，0x1001a930 起）：

- 连接中（state==6）只接受 `msg_type ∈ [0x3c00, 0x4000]`（即 `msg_type - 0x3c00 <= 0x400`）；否则丢弃/等待。
- 非连接中：若 `msg_type ∉ [0x3c00, 0x4000]` → 先 `_decryptMsg`（`0x1001a750` → `KCloudChannelEncrypt::decrypt`），再按普通 Message 处理；若在范围内 → 明文 Thrift 解析。
- `msg_type == 0x3c00` 是系统包，明文 body 是 Thrift `Message`；解析后按内层 `m_header.m_type` 分派（`0x1001ae1a`–`0x1001b053`）：

| 内层 m_type | 处理器 | 含义（由日志名推断） |
| --- | --- | --- |
| `2` | `_handleInitSessionRsp` (0x1001cdf0) | 初始化会话响应；头 `session_id` 从此包学习 |
| `5` | `_handleUpDetectRsp` (0x1001ae43…) | 客户端检测响应 |
| `0x21` | `0x1001cb50` | DownOfflineDetect |
| `0x25` | `_handleDownCloseSession` (0x1001af5c…) | 服务端要求关闭会话（带原因/Ip 处理） |
| `0x26` | `0x1001c950` | DownDataDetect |
| `0x28` | `0x1001c740` | DownAliveDetect |
| 其他 | 可能忽略/按版本处理 | 未逐个验证 |

- 连接状态 `[this+0x50]`：`6`=connecting（InitSession 阶段），`7`=已连接（收到init响应后）；其它状态包括 closed/connect failed 等。InitSession 响应中的 u64 头字段 `session_id` 必须 ≥1，否则走 token 相关失败分支（`0x1001ced6`–`0x1001cf2f`）。收到响应后设置心跳/检测周期，缺省回退 **60000 ms**（`0xea60`，`0x1001cf9b`/`0x1001cfef`）。

**TCP（外层头 `+0x0c`，`KCloudNotify::onDataRecieved`，0x100131e0/0x100132b0 起）**：

- `0x1c00`：**认证/系统认证**。`KAuth::receiveAuthAck` 明确校验 `0x1c00 == MSGTYPE_SYS_AUTH` 且 `msgId == m_authMsgId`；成功响应体里的结果字符串为 `authSucc`；失败分支 `authFail`、`authError`。收到后还会解析 `channel_name` 等字段。
- `0x1c04`：独立分支（跳转 `0x10013b22`），推断为认证相关扩展响应/控制包；具体语义未完全恢复。
- `0x2001`：不投递为业务消息（`0x10013935` 中跳过 `BusinessNotify` 提交）；推断为心跳/链路检测。
- 其他 `msg_type`：调用 `BusinessNotify` 的 `msgPush` 分发（`0x1001378c`–`0x10013935`），并触发 `0x1000cab0` 的 ACK 回调；日志含 `msgPush`、`msg.m_header.m_msgId`、`emit fail:`。

> 注意：TCP 外层 `msg_type`（`0x1c00` 等）与消息体 Thrift `m_header.m_type` 是两套字段；`KAuth::receiveAuthAck` 还读取了 `[message+0xc] == 0x1c00`，推测该对象是复用外层解析结果的 `MessageItem`。字段号/IDL 未逐项恢复，接入前需用真实包验证。

### 3.5 消息体编码

- RTTI：`TCompactProtocolT<TTransport>`、`TMemoryBuffer`、`TVirtualProtocol`；字符串 `Bad protocol identifier`、`Bad protocol version`、`Variable-length int over 10 bytes.`、`unrecognized type code`。**结论：Thrift Compact Protocol**（非 Binary/JSON）。
- 代码中同时存在 Thrift `TBase` 派生类与手写 framing：`cloud_notify::protocol::Message`、`MessageItem`（字段 `type`、`reqId`）、`ErrorInfo`、`Auth`、`UdpAuth`、`EventPayload`、`ClientLinkUp`、`ServerLinkDown`（RTTI/字段名字符串，如 `m_header.m_type`、`m_header.m_msgId`、`header`、`event_data`、`event_type`、`revision`）。
- `MessageItem` 字段字符串（VA 0x1004a3f0/0x1004a3fc）：`type`、`reqId`；`Msg` 头部字段日志：`m_header.m_msgId`、`m_header.m_type`。`EventPayload` 字段：`header`、`event_data`、`event_type`、`revision`；`event_type` 可取值见字符串 `file_create` / `file_update` / `file_delete` / `file_rename` / `file_move`（静态，具体是否字符串枚举或整型映射未证实）。

---

## 4. KAuth 握手、心跳与连接生命周期

### 4.1 KAuth（静态）

- 发送函数 `KAuth::sendAuth`（函数起点 0x10028bc0；日志串在 0x100294b7）；结构 `Auth` 的字段名（VA 0x1004f408–0x1004f480）：
  `appid`、`clientType`、`clientChannel`、`clientVersion`、`authToken`、`extend`、`accountDeviceId`、`accountDeviceName`、`roamingDeviceId`。
- 另有 `UdpAuth`（字段 `version`、`deviceID`、`data`），用于 UDP 版本切换路径（`UdpVersionSwitch` 配置）；`KAuth` 同时处理 TCP 的 `MSGTYPE_SYS_AUTH` 与 UDP 的 UdpAuth（推断，RTTI 同属 `cloudnotify::apps::notifyapp::msg::protocol::msgdata`）。
- 认证请求的外层 `msg_type = 0x1c00`；`m_authMsgId` 由发送端保存为 u64，ACK 必须带相同 ID。`KAuth::receiveAuthAck`（0x100286a0）流程：
  1. 校验 `m_authMsgId` 非 0；
  2. 校验 `msg_type == 0x1c00`；
  3. 校验 `msg_id == m_authMsgId`；
  4. 打印 `MSGTYPE_SYS_AUTH`；取 `Message` 的 body 转 UTF-8/解析为 `MessageItem` 或结果对象，字段名 `result`；
  5. 比较结果是否等于 `"authSucc"`（静态字符串 `0x1004b394` 及静态 `0x100628a8`；`authFail`/`authError` 分支）；
  6. 成功：设认证状态、记录 `channel_name`；失败：`authFail`、`authError`。
- 推断的 `authToken` 来源：connector 响应里的 `Token`；字段 `clientType`=`wps-pc`、`clientChannel`=渠道值、`clientVersion`=`12.1.0.20784`；`appid` / 设备字段的具体取值未恢复。`extend` 可能承载 `UdpVersion` 或加密信息。

### 4.2 心跳与检测

- TCP：`KCloudNotify` 有 `QTimer`，槽 `onSendHeartbeat`、`onAuthTimeout`；字段 `m_nMaxTryHeartbeat`、`m_nTryHeartbeatCount`，日志 `[cloudpushsdk]send heartbeat` / `heartbeat fail`；配置键 `heartbeatswitch`、`heartbeatcheckelpase`、`heartbeatmaxcheckcount`。心跳大概率为外层 `0x2001`（推断，未抓包确认）；默认周期未从代码中恢复。
- UDP：`KUdpConnection::_sendUpHeartBeat`（日志 `send heart beat`）、`_sendUpDetect`（`send client detect`）、`_handleUpDetectRsp`、`_handleDownAliveDetect`、`_handleDownDataDetect`、`_handleDownOfflineDetect`、`_handleDownCloseSession`。InitSession 响应的 body 字段写入心跳/检测参数；缺省 60s（`0xea60`）。配置键 `udpBizPkgInterval`、`udpBizPkgMaxTryTimes`、`udpBizPkgMaxCache`、`udpReconnectMaxInterval`、`udpReconnectExpiredInterval`、`m_clientDetectMaxTryNum`、`m_clientDetectDistance`、`m_clientHeartbeatInterval`。
- 重连：`tcpReconnectMaxInterval`、`tcpReconnectExpiredInterval`、`CldntfyRetryWaitSeconds`、`CldntfyServerList`；`onReconnectTimeout`、`_resetRetryWaitTime`。
- 加密失败降级：`KCloudNotifyBase::doForEncryptFail`（0x100189f1/0x10018a6d）；达到 `maxReportTimesForEncryptFail` 或 `maxReloginTimesForEncryptFail` 后打印 `switch to unencrypt channel.`，并置 `use_encrypt` 开关。相关配置：`enableCloudChannelSecurity`、`enableReportEncryptInfo`、`encryptInfoOkRatio`、`encryptInfoFailRatio`、`cloud_push_encrypt`。这说明旧部署可回退明文。

---

## 5. KCloudChannelEncrypt 与公钥

### 5.1 已观察到的密码学原语（导入表，静态）

`libcrypto-kso-1_1.dll`：`RSA_public_encrypt`、`RSA_PKCS1_OAEP_mgf1`（实际导入了 `RSA_padding_add_PKCS1_OAEP_mgf1`）、`RSA_size`、`PEM_read_bio_RSA_PUBKEY`、`BIO_new_mem_buf`、`EVP_sha256`、`AES_set_encrypt_key`、`AES_set_decrypt_key`、`AES_cbc_encrypt`、`RC4_set_key`、`RC4`、`DES_ede3_cbc_encrypt`、`DES_set_key_unchecked`。→ **RSA-OAEP（MGF1 + SHA-256）+ AES-CBC / RC4 / 3DES-CBC**。

### 5.2 `KCloudChannelEncrypt::init`（0x10031ca0 起）

- 参数：`(int algType, QByteArray key, QByteArray iv)`（`[ebp+8]`、`[ebp+0xc]`、`[ebp+0x10]`；尾部把后两个复制到对象 +8/+0xc）。返回对象经 `KEncrypt::KCloudChannelEncrypt::encrypt/decrypt` 委托给 `ICloudChannelEncrypt` 虚表。
- `algType` 分支（`0x10031d0c`–`0x10031e13`）：
  - `1` → 分配对象、vtable `0x1004f610`
  - `2` → vtable `0x1004f624`
  - `3` → vtable `0x1004f638`
  - 其他值 → `m_encrypt init failed.`，失败
- RTTI 中三类实现：`KAesCbcEncrypt`、`KRc4Encrypt`、`KTripleDesCbcEncrypt`。按代码分支顺序与 RTTI 顺序**推断**：`1=AES-CBC`，`2=RC4`，`3=3DES-CBC`（映射本身未做运行验证，置信中）。AES 类校验 key/IV 长度（看到 `cmp ...,0x10`/`>0x10` 检查，AES-128/IV 16 字节量级；未完整恢复）。
- 公钥：`KCdnService::getPubKeys` 从 `login.wpscdn.cn/params/public_keys.json` 的 `keys[].pkey1` 读取（base64 PEM），并加载本地 `keys.ini`/内置 `pkey%1`；SDK 内置 PEM 公钥在 0x1004e638。`KLoginService` 的 `EncryptInfo`（字段 `AlgorithmType`）来自 connector 响应；当前在线响应**未包含** `EncryptInfo`，因此线上可能直接不启用通道加密，或依赖其他下发路径（推断）。
- RSA 用途（推断）：客户端用服务端公钥以 RSA-OAEP 加密随机对称密钥/`EncryptInfo` 相关请求数据，得到 `EncryptInfo` 返回给登录/认证层；随后 `KCloudChannelEncrypt` 以协商出的 `key/iv` 做对称加解密。**未在真实加密包上验证密钥派生、方向、IV 传递及填充**。
- 代码路径：`KUdpConnection::_decryptMsg`（0x1001a750）读取 `[this+0xf4]` 开关；取消息 body，调用全局加密单例 `0x10031fa0`，`0x10031b40` 执行解密，失败日志 `encrypt failed, errorCode:%1` / `_decryptMsg error`。`KUdpNotify::_emitMessage` 在发送非 `0x1c00`/`0x2001` 的消息时调用 `0x10031bf0` 加密（失败 `encryptFailed`）。`KCloudNotify` 另见 `tcp_encryptFail`。

---

## 6. 业务消息、Topic 与 qingbangong 的桥接

### 6.1 cloudpushsdk 层

- `cloud_notify::protocol::Message` 有 `m_header`（`m_type`、`m_msgId`）和 payload；`MessageItem` 有 `type`、`reqId` 字段。
- `MessageItem` 经 `BusinessNotify` 的 `sigMessageReceived` 上报；`KCloudNotify::onDataRecieved` 对应 `msgPush` 分支。JSON/字符串化的载荷在 `qingbangong` 解。
- `EventPayload` 字段名：`header`、`event_data`、`event_type`、`revision`；`event_type` 候选字面量：`file_create`、`file_update`、`file_delete`、`file_rename`、`file_move`（**静态字符串**，可能只是日志/枚举名，不等于 wire 字段值；置信中）。
- `InfoCollector`/`KUdpInfoCollector` 把连接质量（`reqId`、`msgType`、`auth`、`channel_health_status_report` 等）上报到 `http://tj.psvr.wps.cn/wpsv6internet/v2`；与本协议功能性无关，可忽略。

### 6.2 qingbangong（静态字符串/RTTI，均位于 `qingbangong.dll` 约 0x15e0000 之后）

| 组件 | 已观察字符串/行为 | 解释 |
| --- | --- | --- |
| `KCloudPushSdkProxy` | `cloudpushsdk.dll`、`tcp`、`udp`、`CloudNotifyManagerInstance`、`_loadLib`、信号 `sigStatusChanged`/`sigReportDcData`/`sigMessageReceived` | 动态加载 SDK，按开关选 TCP/UDP |
| `KDirectPushMsgAgent` | `directRegisterPush`、`directPushMsg`；`subscribe`、`_subscribe`、`onMessageReceived push msg close` | **直推消息**；`directPushMsg` 很可能是订阅 topic，`directRegisterPush` 是注册动作/相关键（推断）；用于文件/文件夹直推 |
| `KFileoplogAgent` | `1onOplogMessageReceived(const QString&)`、`2sigOplogMessageReceived(const QString&)`、`subscribe`、`msg received` | 文件操作日志推送；具体 topic 字面量未在附近恢复（可能在注册处） |
| `KCloudDocAgent` | `cloudDocUdp.cloudDocPushMsg.key_%1`、`cloudDocUdp`、`cloudDocPushMsg`、`cloudDocPushMsg`、`cloudpushsdk/pullInterval`、`cloudpushsdk/pullAfterRetryMax`、`cloudDocUdp.cloudDocPushMsg` | 云文档推送 + 离线拉取；UDP 开关、轮询间隔。`KCloudDocAgent` 支持 `on_offlineMessage(PushMessageList)`；与 KDirectPushMsgAgent 并行 |
| `KCloudDocNotifyBiz` | `wpsdrive_file_push_notification`、`syncfolder in use`、`cloudsyncfolder in use`、`autoUpdateFolders in use` | 企业/同步场景是否启用文件推送的开关判断 |
| `KNotifyMsgReceiverPrivate` | `invalid header message topic: %1 type: %2 seqId: %3`；`_appendToFolderNotifyMsgs type:%1 seqId:%2`；`_appendFileMoveMsg msg type:%1 seqId:%2 groupId:%3 folderId:%4 fileId:%5 oldG:%6 oldF:%7`；`_appendFileNormalMsg msg type:%1 seqId:%2 groupId:%3 parentId:%4 fileId:%5`；`FileDeleteEvent`；`DecodedMessage::decode()`；`cloudNotify.cloudNotifyInfoSwitch`、`newestoffline`、`usercenter/%1/cloudpushsdk/lstMsgTime` | 文件/文件夹通知**业务解码器**：有 topic/type/seqId/groupId/folderId/parentId/fileId/oldG/oldF；文件删除/移动/普通消息；本地保存 `lstMsgTime` 游标。 |
| 同步信号 | `slot_folderHasChange`（03 文档） | 本地 KSyncEngine 信号；**不在** `cloudpushsdk` / `qingbangong` 字符串中，故不是 wire topic |

**结论**：文件/文件夹推送的真实 wire 层不是 `folderHasChange`，而是 `directPushMsg`（或 `cloudDocUdp.cloudDocPushMsg` 等）订阅下的业务消息；`cloudpushsdk` 只负责连接、认证、加解密、重连与 `MessageItem` 投递；`qingbangong` 解码出 `groupId/folderId/fileId` 等字段后再通过 Qt 信号通知 `ksyncengine`，最终在同步层产生 `folderHasChange` 之类信号。`KFileoplogAgent` 是文件操作日志流，并非目录变更信号本身。

---

## 7. 独立复现步骤 / Rust 实现计划

### 7.1 最小在线复现（已验证到 connector 层）

1. 准备登录 Cookie（完整 Jar；必须含 `wps_sid`，建议含 `kso_sid` 及路径限定的 `rtk/rtk_p/itk`）。
2. `GET https://login.psvr.wps.cn/api/v1/connectors` 带 `client-type: wps-pc`、`client-ver: <WPS 版本>`、`client-chan: wps-pc`、`Cookie: <Jar>`。解析 `Connectors`（优先 UDP）与 `Token`、`Timeout`。
3. 需要 TCP 时请求 `https://logintcp.wps.cn/api/v1/connectors?protocol=tcp` 或 `logintcpnv…?protocol=tcp`；UDP 用 `?protocol=udp`。**小写 `protocol`**。当前 TCP 端口 11111、UDP 端口 21111。
4. 可选：`GET https://login.wpscdn.cn/params/login_params_{tcp,udp}.json` 与 `public_keys.json`；当前仅 `login_retry_rate` 与 3 个 `pkey1`。

### 7.2 传输层实现（可直接按静态格式写）

- UDP：33 字节（非内网）头 + body。Init 请求：`version=2`、`header_len=33`、`msg_type=0x3c00`、`msg_id=1`（自增）、`session_id=0`、`flag` 取 0/1 试验（构造器默认 0，但 `_trySendInitSession` 的 flag 参数=1，究竟映射到 +0x28 待抓包确认）、body 为 Thrift Compact 的 `Message`（`m_header.m_type` 可能为 1 或空；见 7.4 未知项）。
- 响应：`msg_type=0x3c00`、头 `session_id` 非 0；body 解码 `m_header.m_type == 2` 的 InitSessionRsp，记录 `session_id`、心跳/检测间隔（默认 60s）。
- KAuth：发送外层 `msg_type=0x1c00`，Thrift `Auth` 字段（`appid/clientType/clientChannel/clientVersion/authToken/extend/accountDeviceId/accountDeviceName/roamingDeviceId`），`msg_id=m_authMsgId`；等待同 `msg_id` 的 `msg_type=0x1c00` 响应，`result == "authSucc"`。
- 之后：
  - 若 `msg_type ∈ [0x3c00,0x4000]` 按系统包明文解析；`0x1c00`/`0x2001` 不加密。
  - 其余按 `msg_type` 对应的加密通道处理：调用与 `KCloudChannelEncrypt` 等价的 AES-CBC/RC4/3DES；密钥/IV 来源待确认（见 5.2/8）。
  - 业务消息：按 `MessageItem{type,reqId}` 与外层 `msg_type` 分发；`msgId` 用于 ACK。
- TCP：24 字节头（`version=1`、`header_len=24`、`msg_type/msg_id/body_len`），body 为 Thrift Compact；`0x1c00` 认证，`0x2001` 心跳/系统，其余 `msgPush`；解析需支持粘包/半包（返回码 2 等待；多帧循环）。
- 心跳/重连：按 4.2 参数；当前实现可先使用服务端 InitSession 下发值，缺省 60s；失败按 `Timeout`/max interval 退避。

### 7.3 Rust 侧建议 crate 与分层

| 层 | 建议 |
| --- | --- |
| HTTP | `reqwest`（rustls/native-tls）或 `ureq`；Cookie 从 `wps-session` 注入；不要日志打印 Cookie/Token |
| Thrift | `thrift` crate 的 `TCompactProtocol`（或手写 compact 编解码器；字段号需从观测包反推）；Unknown fields 跳过 |
| UDP/TCP | `tokio::net::UdpSocket` / `TcpStream`；按第 3 节重新封帧；加超时/重连状态机 |
| 加密 | `aes` + `cbc`、`des` + `cbc`、`rc4`、`rsa`（OAEP + Sha256）、`sha2`、`base64`；先实现 RSA-OAEP 公钥加密与 AES-CBC 解密入口 |
| 结构 | `connector.rs`（HTTP/模型）→ `frame.rs`（magic/头/粘包）→ `thrift_codec.rs` → `crypto.rs` → `session.rs`（init/auth/heartbeat/重连）→ `push.rs`（MessageItem/topic 映射） |
| 登录态 | 复用现有 WPS Cookie（与 `drivers/wps` 现有认证层共用）；Token 是短时凭据，不入库 |

### 7.4 最小验证顺序（降低未知量）

1. **M0（已完成）**：connector + CDN 请求；确认 token/端点。
2. **M1**：在本机 WPS 登录并让 `wpscloudsvr.exe` 运行云服务时，用 `pktmon`（Windows 自带）或 Wireshark 仅抓 `21111/udp`、`11111/tcp`；记录 InitSession/Auth 明文包，验证 3.2/3.3 帧头与 4.1 Auth 字段；在此之前可用本二进制常量写一个 UDP 发送器试发 `0x3c00` InitSession，观察是否回包。
3. **M2**：若 `EncryptInfo` 出现或业务包为加密态，按 5.2 实现 RSA-OAEP 解密 `EncryptInfo` 并初始化对称算法；用抓到的密文与密钥交叉验证算法枚举 1/2/3 的实际映射与填充/IV。
4. **M3**：解析 `directPushMsg` / `directRegisterPush` / `cloudDocUdp.cloudDocPushMsg` 的 payload，与 `qingbangong!KNotifyMsgReceiverPrivate` 字段（topic/type/seqId/groupId/folderId/fileId）对齐；再把事件接到驱动刷新逻辑。
5. **M4（可选）**：桥接 32 位 `cloudpushsdk.dll`（需 Qt5 KSO 和 WPS 登录态）或通过 `qingipc` 复用 `KQingNotifyServices`；纯 Rust 稳定后可不桥接。

---

## 8. 明确未知 / 风险

| 未知 | 影响 | 下一步 |
| --- | --- | --- |
| Thrift IDL：各结构字段号/类型、`Message.m_header` 字段号、`Auth`/`UdpAuth` 实传值 | 无法仅靠静态写出可互通的新客户端 | 抓真实包并用 Thrift compact 解码器 dump；本机 `pktmon`/Wireshark 过滤 21111/11111 |
| 加密通道密钥交换：RSA-OAEP 加密的是随机对称密钥还是凭据？`EncryptInfo` 具体字段？加密/解密方向与 IV/填充 | 启用加密后无法收发业务包 | 抓含 `EncryptInfo` 的 connector 响应/加密 Init/业务包；用 `KCloudChannelEncrypt` 单例行为反推 |
| `algType` 1/2/3 与 AES/RC4/3DES 的精确对应、密钥/IV 长度 | 选错解密算法 | 动态 hook 或抓包验证；先按“1=AES-CBC,2=RC4,3=3DES”实现并保留开关 |
| InitSession 请求 body 的 `m_header` 初始值（`m_type` 等）与 flag 字段映射 | 握手第一包可能被丢 | 抓包；或用二进制函数 `0x1001bb00` 构造逻辑对照 |
| `Token` 与 `Auth.authToken` 的关系（是否需 base64/大小写转换）、`appid`/设备字段值 | KAuth 被拒 | 抓 Auth 明文包头，比对 connector Token |
| `client-chan` 的规范取值/配置键 | 服务端目前只校验非空；将来可能收紧 | 用 `wps-pc`；从 `0x1000b0a0` 的 QSettings 键继续静态确认 |
| `folderHasChange` 的具体触发点 | 仅影响同步层通知，不影响推送协议 | 看 `ksyncengine`/cache 管理器信号，与 `KNotifyMsgReceiverPrivate` 的上层通知对接 |
| `login.psvr` 令牌 40hex vs `logintcp` 32hex 的解析差异 | 统一客户端若按固定长度会出错 | 当做不透明字符串；优先使用 logintcp 带 protocol=udp/tcp 的返回 |
| `Timeout`/`is_mark_chan`/`Weight` 的精确语义 | 重连/节点选择策略 | 观察多次响应与 `KLoginService` 重试路径；暂按 Weight 加权、150s 超时处理 |
| 当前是否有真实用户/账户灰度开关（`enableTcpLoginService`、`enableCloudChannelSecurity`、`use_encrypt` 等） | 不同账号/版本行为不同 | 多账号对照与 FPC/配置读取 `KFpccomb` |

---

## 9. 证据索引（便于复核）

**静态（cloudpushsdk.dll）**：导出 `0x100074a0`；登录请求头 `0x1002ba18`–`0x1002bb2a`；Cookie/auth-key 分支 `0x1002bb5f`–`0x1002bc41`；端点/头名常量 `0x1004dd24`–`0x1004e8e0`；public key URL `0x1004e514`–`0x1004e57c`；内嵌 PEM `0x1004e638`–`0x1004e7e2`；UDP header 构造/序列化/解析 `0x100241a0` / `0x10024610` / `0x10024290`；UDP version `0x100245e0`；UDP dispatch `0x1001a930`–`0x1001b130`；UDP `_decryptMsg` `0x1001a750`；UDP Init rsp `0x1001cdf0`–`0x1001d0a0`；TCP frame 解析/序列化 `0x10036aa0` / `0x10036dd0`；TCP `msg_type` 分支 `0x100134a2`、`0x1001378c`、`0x10013935`；KAuth ack `0x100286a0`–`0x1002897a`；KAuth send `0x10028bc0`–`0x100295d1`；`KCloudChannelEncrypt::init` `0x10031ca0`–`0x10031f97`；算法对象 vtable `0x1004f610`/`0x1004f624`/`0x1004f638`；RTTI `0x1006213c`–`0x1006230c`；字段名字符串 `0x1004f35c`–`0x1004f530`；`MSGTYPE_SYS_AUTH` 0x1004e83c；`authSucc` 0x1004b394；`wps_sid_auth` 构造 0x1002aaf1。

**静态（qingbangong.dll，文件偏移）**：`KCloudPushSdkProxy`/`cloudpushsdk`/`CloudNotifyManagerInstance` 约 `0x15e8a50`；`directRegisterPush`/`directPushMsg`/`KDirectPushMsgAgent` 约 `0x15e9e54`；`KFileoplogAgent` 约 `0x15ec24c`；`KCloudDocAgent` / `cloudDocPushMsg` 约 `0x15eda0c`；`KCloudDocNotifyBiz` / `wpsdrive_file_push_notification` 约 `0x15d9104`；`KNotifyMsgReceiverPrivate`（topic/type/seqId）约 `0x15d713e` 之后。

**实测**：2026-12-21 匿名/登录探测矩阵见 §2.3；connector 返回见 §2.4；CDN 参数见 §2.5。原始 JSON 仅含脱敏 Token/Cookie 不落库；样本文件位于 `docs/openapi/cloudpush-configs/`。

**关联文档**：[03-file-ops-and-sync.md](03-file-ops-and-sync.md)（同步引擎/`folderHasChange` 本地信号）、[04-evidence-and-method.md](04-evidence-and-method.md)（二进制清单/方法）、[06-live-probe-results.md](06-live-probe-results.md)（真实会话只读探测基线）、[wps-cloudpush-openapi.yaml](openapi/wps-cloudpush-openapi.yaml)（本轮新增的 connector/CDN OpenAPI 草稿）。

---

## 10. 第二轮实测：独立客户端握手尝试（2026-12-22，阴性结果）

原型与脱敏日志位于 `C:\Users\azusa\AppData\Local\Temp\cloudpush-probe\`（`probe_cloudpush.py`、`README.md`、`attempt_summary.json`、`last_run*.json`、`2026-12-22-handshake-notes.md`），未提交 Cookie/Token，未改仓库代码。

### 10.1 结论

- **connector 再次实测成功**：`logintcp.wps.cn/api/v1/connectors?protocol=udp|tcp`（三头 + 新鲜 Cookie）均 200、3 个 endpoint、32 字符 Token。
- **UDP 初始握手未获响应**：对 `124.70.93.189:21111`、`123.249.42.199:21111` 共 26 次发送（2.5s 超时），**0 回复、全部 `socket.timeout`**。发送帧为恢复出的合法 UDP 头（magic `0x4b837900`、v2、hdrlen 33、`msg_type=0x3c00`、`msg_id=1`、`session_id=0`、flag 0/1）；body 依次尝试空 body 与 `UdpAuth` 形状紧凑 Thrift（字段 1=i32 version 1/8，2=string deviceID，3=string data 空；deviceID 试本机 `HKCU\Software\roamingdevice\deviceid`、其 MD5、占位串）。
- **TCP 初始握手未获响应**：连接 `124.70.93.189:11111` 成功，发送 24 字节头（v1、hdrlen 24、msg_id 1），`msg_type=0x1c00/0x3c00/0x2001/0x1c04`，body 为空、`Auth` 九字符串猜测（字段 1..9，authToken=connector Token）或 `UdpAuth` 猜测（data=Token）；共 15 次（2–2.5s），**全部 timeout、0 回复**；连接保持打开，未被拒绝/RST。
- **旁证**：本轮观测到 `wpscloudsvr.exe`（PID 40896）存在 TCP `10.105.10.241:58917 -> 124.70.93.189:11111` **ESTABLISHED**，说明 TCP connector 与 11111 端口在真实 WPS 客户端中活跃；我们的裸探针未达认证门槛。
- `pktmon` 需要管理员权限；本会话非管理员（`拒绝访问` 于 PktMon 驱动），无法抓取 WPS 已有 TCP 流作 ground truth。这是本轮未闭环的主要原因。

### 10.2 本轮新增静态证据（InitSession 构造与 msgId）

- `_trySendInitSession`（0x1001dec0）对通用 UDP 包构建函数 `0x1001bb00` 的调用参数见 0x1001e0b9–0x1001e0f3：`out`；`arg2=0x3c00`（外层 msg_type）；`arg3/arg4 = u64 msgId`（来自 `0x10024600`）；`arg5=1`；`arg6=empty`；`session_id` 读取 `this+0x58`；`msg_id` 随后存到 `this+0xa8`。调用顺序与二进制一致。
- 构建器 `0x1001bb00`：`arg5` 被写入 Thrift 整数型字段；仅当 `arg5==1 || arg5==8` 时把 `this+0x10` 作为字符串字段加入；`arg6` 作为另一字符串字段。此行为与 `.rdata` 中 `UdpAuth` 后紧随的字段名 `version, deviceID, data` 对应，**推断** InitSession 请求体是 `UdpAuth { version=1, deviceID=conn+0x10, data="" }`；字段序号 1/2/3 仍为推断（正是本轮尝试值）。
- `KUdpConnection::setConnectionInfo`（0x1001fb10）：`conn+0xc = arg1`；`conn+0x14 = arg2`；`conn+0x10 = 0x10008e80(&arg2)`（派生字符串）；`conn+0x18 = host handler`。调用点 `KUdpNotify::_startUdp` 传 `[notify+0x48]`、`[notify+0x34]`、对象指针（0x100263fc）。arg1/arg2 哪个是 user/device 尚未最终确认；本轮试过把本机 registry deviceid 作为 `deviceID`。
- `0x10024600` 跳转至 `0x10036db0`：对 `0x10063dd0` 处 u64 计数器递增，初值来自字面量 `"cloudpushsdk"` 的 32 位字节值（并由 `0x10063dd4` 高位初值）。**首次 `msgId` 不是 1**；本轮探针固定用 `msgId=1`，可能影响服务端校验/去重，是下一步调整点。

### 10.3 阴性结果的合理解释与下一步

1. 服务端可能静默丢弃 body 不符合 IDL 的 UDP/TCP 包；`UdpAuth` 字段号/类型或外层包装（`Message`/header）未知，空 body/猜测 body 都不够。
2. `Auth` 猜测的 9 个字符串字段号可能与真实 Thrift IDL 不同；`appid`、device 字段、`extend` 的真实值未知。
3. `msgId`、deviceID/派生 `conn+0x10` 必须与 WPS 会话一致；本轮未还原 `0x10008e80` 与 `0x10036db0` 初值。
4. 服务端可能只在同一登录会话/源 IP/时机下接受 InitSession；本轮 connector 与探针同机，但使用独立临时 UDP/TCP 端口。
5. **最有效下一步**：管理员 shell 用 Wireshark/pktmon 抓 `21111/udp`、`11111/tcp`（让 WPS 重新登录或重启 `wpscloudsvr`）；或 32 位 helper/调试器 hook `0x1001bb00`、`sendto`，直接 dump 真正 InitSession/Auth 字节。若抓包仍不可行，按本节 2/3 点调整 `msgId` 与字段号再试。

> 本节记录的是**阴性实测**：不能据此宣称 UDP/TCP 已可用，也不能据未回复证明 plaintext `0x3c00` 被服务端拒绝；目前只证明“按上述猜测发送未被回应，可能是 body 不符，而非协议不存在”。connector 层继续为 `verified-live`。

### 10.4 第三轮修正 `msgId` 与 TLS/第二 endpoint 复测（2026-12-22，仍阴性）

记录：`Temp\cloudpush-probe\round10_summary.json`、`udp_msgid_retry.py`、`tcp_msgid_retry.py`、`tcp_socket_check.py`。

- **真 `msgId` 初值已静态算出**：`0x10036db0` 把 `0x10063dd0` 的前 4 字节作为低 dword、`0x10063dd4` 的 4 字节作为高 dword；这两处其实是 UTF-16 字符串 `"cloudpushsdk"` 的原始字节。故 seed = `0x0075006f006c0063`（小端读 `63 00 6c 00 6f 00 75 00`，即 UTF-16 `"clou"+"dou"` 的不寻常复用），`0x10024600` 先 `add eax,1 / adc edx,0` 再返回，**第一次返回 `0x0075006f006c0064`**（十进制 32919811913093476；不是 1）。上一轮使用的 `msgId=1` 已修正。
- **UDP 修正后复测**：`msgId = 0x75006f006c0064` 与 `+1`；每个 `msgId` 对两个 21111 endpoint 各发送 5 种 body（空；UdpAuth v1+registry deviceid，flag 0/1；UdpAuth v1+占位 deviceid，flag 0；UdpAuth v8+registry deviceid，flag 0）；共 20 次、1.5s 超时，**0 回复**。
- **TCP 第二 endpoint 复测**：`123.249.42.199:11111`（第二个 connector），两个修正 `msgId` × `msg_type=0x1c00/0x3c00/0x2001/0x1c04` × 4 种 body（空；Auth 九字符串猜测；UdpAuth v1/v8 且 data=Token）；共 32 次、1.5s 超时，**0 回复**。
- **TCP 套接字行为**：两个 endpoint 连接后均无 banner；用 `ssl.wrap_socket` 发 TLS ClientHello（SNI `logintcp.wps.cn` / `push.psvr.wps.cn` / `login.psvr.wps.cn`）均在发送后收到 `WinError 10054`（远端关闭），**判定 11111 为明文帧协议，不是 TLS**。超时不是由于 TLS 包装缺失。
- **抓包权限**：`pktmon` 与 `netsh trace start capture=yes` 均提示需要管理员/elevation（当前非管理员），本轮仍未能抓取 WPS 现有 TCP 流。
- **当前判断**：`msgId` 初值并非障碍；更可能是 InitSession/Auth 的 Thrift 结构（或外层 `Message` 包装）与字段号仍是错的，或服务端只对真实客户端/特定时机（如已注册会话/源端口）回复。下一步仍以管理员抓包/调试器 hook 为最高优先级；否则需从 `0x1001bb00` 完整还原 Thrift 写入顺序与字段号（本轮时间不足）。

---

## 11. 原生 TCP 握手抓包解码（2026-12-22 夜，订正先前假设）

管理员抓包：`D:\Users\azusa\AppData\Local\Temp\cloudpush-native-handshake.pcapng`（6604B，WPS 原生登录会话；`tshark` 位于 `C:\Program Files\Wireshark\tshark.exe`）。四个 payload 帧均使用 **TCP 头 version=3、header_len=25（内网布局，+0x18 多 1 字节，实际值 1）**；此前探针用 v1/24 是错误方向之一。完整的脱敏字段表、报文参数和重放结果已存 `Temp\cloudpush-probe\native_handshake_sanitized.json`，原始帧在 `native_frames.tsv`。

### 11.1 帧级事实（`tcp.stream==0`，来源 10.105.10.241:49291 → 124.70.93.189:11111）

| 帧 | 方向 | 总长 | body_len | msg_type | msg_id | 关键内容 |
| --- | --- | --- | --- | --- | --- | --- |
| 4 | C→S | 254 | 229 | **`0x1c05`** | 1 | Thrift compact **Auth 请求**（11 字段，见 11.2） |
| 6 | S→C | 122 | 97 | **`0x1c00`** | 1 | field1 map `{content_type:"text", channel_name:"tcp_<clientip>:<port>_<ts>_<rand>_hw"}`；field2 string **`"OK"`**（认证成功；失败时此字段为 `Client uid check fail` 等） |
| 8 | C→S | 553 | 528 | **`0x7`** | 2 | 528=33×16 字节随机体；不是合法 Thrift compact；推测为 **AES-CBC 加密帧**（密钥交换后的首个加密消息） |
| 10 | S→C | 681 | 656 | **`0x1c00`** | 2 | 656=41×16 字节随机体；同样非 Thrift；推测为加密应答 |

> 订正：之前把“认证请求”?假设为 `0x1c00`；实际**客户端 Auth 请求是 `0x1c05`**，`0x1c00` 是服务端 ack/应答的类型。`0x1c05` 需补入实现的发送分支。

### 11.2 Frame 4 Auth 的精确 Thrift Compact 字段（逐字节解析，无截断）

Thrift compact 解析 consume 全部 229 字节（首字节 `18 00`：field 1，type string，长度 0）。字段均为 string，除 field 8 是空 map：

| 字段号 | 类型 | 长度 | 值（脱敏说明） | 推断语义 |
| --- | --- | --- | --- | --- |
| 1 | string | 0 | `""` | appid（空） |
| 2 | string | 32 | `<32 位十六进制，已脱敏>` | 不透明 hex 标识（可能与 uid/auth 相关） |
| 3 | string | 10 | **`wps-office`** | clientType |
| 4 | string | 2 | **`pc`** | clientChannel / 设备形态 |
| 5 | string | 14 | **`00051.00000720`** | build/dist id |
| 6 | string | 12 | **`12.1.0.20784`** | clientVersion |
| 7 | string | 32 | `<32 位十六进制，已脱敏；**必须是当前 connector 返回的 Token**>` | **authToken**（已由重放证实） |
| 8 | map | 0 | `{}` | extend |
| 9 | string | 44 | `<base64；解码为 32 位 hex，已脱敏>` | accountDeviceId（base64 包装） |
| 10 | string | 4 | `<base64；解码为 ASCII "WVM"，已脱敏>` | accountDeviceName?（base64） |
| 11 | string | 56 | `<base64；解码为 UUID-939A...，已脱敏>` | roamingDeviceId（base64） |

字段 3/4/5/6 的字面值不是秘密；2/7/9/10/11 具体值在原始抓包/`native_frames.tsv` 中，报告不复制。字段号 3/4/5/6 与 9/10/11 的语义命名是结合 `.rdata` 中 `Auth` 字段名（`appid, clientType, clientChannel, clientVersion, authToken, extend, accountDeviceId, accountDeviceName, roamingDeviceId`，VA 0x1004f408 起）的**推断**；field 7 = authToken 已由在线重放证实。

### 11.3 在线重放验证（已成功）

把抓到的 frame 4 原样重放到 `124.70.93.189:11111` 与 `123.249.42.199:11111`，服务端均回 141/142 字节、`msg_type=0x1c00`、`msg_id=1`、field2 = `"Client uid check fail"`（旧 Token 已过期但帧格式/IDL 正确）。将 **field 7** 替换为**当前** connector `Token` 后重放，服务端回 122 字节、field2 = **`"OK"`**；仅替换 field 2 仍报 `Client uid check fail`；同时替换 2 与 7 也 `OK`。→ **框架/字段号已验证，Auth 可用当前 Token 通过在线认证。** 原型见 `Temp\cloudpush-probe\replay_frame4_token.py`（读取抓包模板并以当前 Token 替换 field 7）。本项未写出 Cookie/Token。

### 11.4 Frame 8/10 加密判定与 Key/Iv 来源（尚未闭环）

- Frame 8 体：528 字节 = 33×16；Frame 10：656 = 41×16。两者用通用 Thrift compact 解析很快在随机字节处失败（首字节分别为 `f2`/`83`，读出的 type 为 2/13 等不合法组合）。结合导入表（AES-CBC/RC4/3DES + RSA-OAEP）与长度对齐，**推断为 AES-CBC 密文**（PKCS#7 填充）；RSA-OAEP 在这些帧中未见 256 字节 RSA 密文，可能仅用于别处/加密通道初始化；本轮四帧内没有直接可识别的 RSA 密钥交换字段。
- 静态确认 **`EncryptInfo` 的字段是 `AlgorithmType`、`Key`、`Iv`**：`KLoginService::_doForSuc` 在 `0x1002a4a9` 读取 connector JSON 的 `EncryptInfo`；`0x1002a4fc`–`0x1002a65c` 读取 `AlgorithmType` (int) 与长度 3/2 的键名（原始字节 `Key` @0x1004e888、`Iv` @0x1004ef6c），写入 `KLoginService+0x5c/0x60/0x64`；随后 `KCloudNotify::onLoginServiceFinished` 在 `0x10018e80` 调用 `KCloudChannelEncrypt::init(AlgorithmType, Key, Iv)`。即**对称 Key/Iv 是服务端在 connector JSON 的 `EncryptInfo` 中下发的**（Alg=1 推定为 AES-CBC）。
- **但**本轮多次请求 `login.psvr`/`logintcp`（tcp/udp，多种 `client-type/client-chan`）均只返回 `Connectors/Token/Timeout/is_mark_chan`，**没有 `EncryptInfo`**；当前在线 connector 默认不开启该字段。原生抓包中的 WPS 使用了某个带 `EncryptInfo` 的会话/下发（或另一 host/auth-key 分支），未抓到其 HTTP 响应。
- 尝试以 frame 4 字段作为 AES Key/Iv 穷举：100 组候选（`f2/f7/f9` 的 ASCII、hex 解码、base64 解码；zero IV、字段前 16 字节、frame8 前 16 字节作 IV；AES-128/192/256-CBC）→ 未得到可打印明文。故 Key/Iv 很可能来自缺失的 `EncryptInfo`，不是 Auth 字段直接值。
- 下一步：抓原生 connector 的 HTTPS 响应（或浏览器/curl 登录态下带 WPS 真实请求头的 `EncryptInfo`），取 `AlgorithmType/Key/Iv` 后 AES-CBC 解密 frame8/10；或重放 Auth 成功连接并发送抓到的 frame8 看是否返回可识别错误（本轮时间已到，未及）。

### 11.5 从 `wpscloudsvr` 内存提取 `EncryptInfo`（2026-12-22 夜，新证据但 Key 与抓包不配对）

- 本会话仍以同一用户运行 `wpscloudsvr.exe`（PID 10424）；用 Python `ReadProcessMemory` 扫描其可读用户态内存（1894 个区域、约 394 MB），在地址 `0x0a09d29b` 找到一段 **UTF-8 connector JSON**，其尾部为：

```json
"EncryptInfo":{"AlgorithmType":1,"Key":"<32 hex，已脱敏>","Iv":"<16 hex，已脱敏>"}
```

- 该响应里 `Token`（32 hex，已脱敏）与抓包 frame4 field 7 的值**不同**，说明它是 WPS 之后又一次 connector 请求的响应（内存只保留了这一份），并非抓包当次会话的 `EncryptInfo`。原始记录在 `Temp\cloudpush-probe\memory_encryptinfo.json`；报告不复制明文 Key/Iv/Token。
- **价值**：证实服务端真实返回的格式就是 `EncryptInfo:{AlgorithmType:int, Key:32-hex, Iv:16-hex}`，且典型为 `AlgorithmType=1`；`Iv` 只有 16 个 hex 字符（8 字节）而 Key 为 32 hex 字符（16 字节），**不必然按“ASCII 字符串直接当 AES key/IV”使用**，可能经 fromHex/截断/填充或它实际服务于 3DES 的 8 字节 IV。需结合 `KAesCbcEncrypt`/`KTripleDesCbcEncrypt` 实现确认。
- **算法枚举得到 RTTI 确认**：vtable `0x1004f610` 的 type descriptor 为 `std::_Ref_count_obj2<KAesCbcEncrypt>`；`0x1004f624` → `KRc4Encrypt`；`0x1004f638` → `KTripleDesCbcEncrypt`。因此 `AlgorithmType 1=AES-CBC, 2=RC4, 3=3DES-CBC` 的映射升级为高置信（静态 RTTI 证实，非推断）。
- 用该内存 `EncryptInfo` 尝试解密抓到的 frame8/frame10：AES-256-CBC（Key ASCII 32B + Iv ASCII 16B）、AES-128-CBC（Key hex→16B + Iv ASCII 16B）、IV hex→8B 补零/复制、IV=zero/frame 前 16B、3DES/2-key-3DES 多种 Key 组合，均 `bad decrypt`（填充不匹配）；Node 的 `rc4` 在当前 OpenSSL 3 不可用，未完成 RC4 试解。由于 Token 与抓包 field7 对不上，**Key/Iv 属于另一次会话**，解密失败不能否定 AES-CBC 判断。
- 下一步：在 WPS **刚完成登录/重连**时同时抓 connector HTTPS 响应（需解密 TLS 或从内存取），并立刻读取同一时刻内存的 `EncryptInfo`；或重启 `wpscloudsvr` 触发新的登录并重抓这一对 (Token, Key, Iv, frame8, frame10)。当前 `wpscloudsvr` 已登出，但进程内仍留有该旧 JSON；若能在下一次登录瞬间暂停进程读内存，可直接配对该会话 Key/Iv。

**追加管理员抓包尝试（2026-12-22 02:00–02:03）**：取得管理员权限后用 Wireshark 抓 Bridge 接口 TCP 443/11111 全量、登录 connector 主机以及 loopback SOCKS 端口，同时在启动 WPS 前设置 `SSLKEYLOGFILE`。TLS keylog 可成功解密 WPS 的 HTTPS（365.kdocs/account/clouddoc 等），但从完整捕获中未找到 `login.psvr` / `logintcp` 的 SNI、`Connectors` 响应或 `EncryptInfo` 字样，说明重启后原生客户端复用了缓存 connector/token，本轮没有重新拉取 connector JSON。因此 Key/Iv 仍缺失；需要触发一次真正的登录/connector 刷新（例如退出并重新登录新账号）后抓 connector 响应，或 hook `KLoginService::_doForSuc` 打印 EncryptInfo 字段。

**尝试强制重新登录（2026-12-22 02:08–02:17）**：新账号 `neko@nwafu.edu.cn` 通过官方网页登录成功（`/api/v3/islogin` 返回 ok），但映射到同一 WPS userid1662033382；用新 Cookie 请求 fcsync 仍为 `NotSupportFcsyncUpload`。在管理员权限下成功操作原生 WPS 账号中心并选择退出登录（清空账号登录态），随后原生登录窗体（西北农林科技大学校园账号登录）输入邮箱/邮箱前缀及密码均提示“该账号非备用账号或用户名密码有误”/触发滑块验证仍未成功登录；本次登出期间抓到的 14.8MB 全流量仍无 `psvr`/`Connectors`/`EncryptInfo` 明文响应。因此 connector 的 `EncryptInfo` 尚未拿到；下一步需原生校园账号可接受的身份或 hook `KLoginService::_doForSuc`/`KCloudChannelEncrypt::init` 直接取 Key/Iv。

### 11.6 PID10424 内存中查找配对密文（2026-12-22 夜，阴性）

- 扫描 `wpscloudsvr.exe` PID 10424 约 394 MB 可读内存（1836 区域），搜索：
  - frame8 body 前缀 `f232b6585a462854c811ea54fc8eb1aa` 及其后续片段；
  - frame10 body 前缀 `830bbdd748965c6e2a37f36ff360282e`；
  - `Token":"`、`EncryptInfo":{` 等 JSON 片段。
- 结果：**0 个 frame8/frame10 密文命中**（无 528/656 字节缓冲保留）；`Token`/`EncryptInfo` 仅命中一份实体 connector JSON（Token 与抓包 field7 不一致，Key/Iv 见 §11.5）；另找到若干账号缓存 JSON（`idToken`/`refreshToken`/`ksoSid` 等，少量已脱敏到 `scan_ciphertext_mem.py` 输出），无其他 `EncryptInfo`。
- 证据：`Temp\cloudpush-probe\memory_ciphertext_scan.json`、`scan_ciphertext_mem.py`、`memory_encryptinfo.json`。
- 结论：进程内存已不保留抓包当次的密文/EncryptInfo；无法用现有内存 Key/Iv 与 frame8 配对。下一步必须在**新登录/重连的同一窗口**内同时抓取 connector 响应（或立即读内存）与对应的 frame8，再做 AES-CBC 解密。

### 11.7 Connector 返回 EncryptInfo 的实测开关（2026-12-22 02:26）

**关键发现**：connector 请求加查询参数 `use_encrypt=1` 后，线上立即返回加密参数。实测 `GET https://login.psvr.wps.cn/api/v1/connectors?protocol=tcp&use_encrypt=1`（正确 Cookie+client 三个请求头）HTTP200 的 JSON 增加 `EncryptInfo`：
`{"AlgorithmType":1,"Key":"<32 hex>","Iv":"<16 hex>"}`，同时仍返回 `Connectors/Token/Timeout/is_mark_chan`。不加 `use_encrypt` 或传 `encrypt=1`/`encrypttype=1` 均不返回该字段；曾试 `auth-key` 头但非关键。因一次 connector 请求的 Token/Key/Iv 属于同一会话，后续只需用该次 Token 的 Auth + 同一 Key/Iv，即可针对新连接解密/加密 frame8/10，不再依赖进程内存。

CloudSync `wps-cloudpush-probe` 已改为请求 `use_encrypt=1` 并解析 `EncryptInfo`；live 返回：
`{"protocol":"tcp","endpoint":"124.70.93.189:11111","result":"OK","auth_bytes":262,"encryption_algorithm":1,"encryption_key_hex_len":32,"encryption_iv_hex_len":16}`。
说明连接器、加密参数获取、未加密 Auth 握手已在独立 Rust 客户端中闭环；剩余是用该 Key/Iv 构造 frame8（解密值为 AES-CBC）并解析业务帧/推送事件。

### 11.9 同一会话配对解密成功（2026-12-22 03:03–03:05）

使用原生校园账号 `2012110003` 登录 WPS（本次由系统可信设备直接通过，未弹出 TOTP 输入），Wireshark 抓到新会话：Token `6937caf4…` Auth OK → 客户端 frame 13236 `msg_type=0x7` 528B → 服务端 frame 13860 `msg_type=0x1c00` 656B。同时扫描当时 `wpscloudsvr.exe` PID15524 内存，发现唯一 `EncryptInfo{Token 6937caf4…, AlgorithmType:1, Key:32hex, Iv:16hex}`，与抓包 Token/会话配对。

成功解密算法/Key 转换（关键）：

- **AES-256-CBC + PKCS7**。
- `key = ASCII bytes of the 32-char hex Key`（不是 hex 解码后的 16B）；`iv = ASCII bytes of the 16-char hex Iv`（不是 hex 解码后的 8B 或补零）。
- 对照：hex 解码 key(16B)/ASCII iv 为 AES-128 错解；zero IV 产生偏移但可见片段。

解密结果：

- Frame8 明文 **514B UTF-8 JSON**：`{"body":"<336B binary 的 base64>","header":{"X-report":0},"operation":"register","ver":1}`。内层 336B register body 不是明文 UTF-8，待继续恢复其结构/签名。
- Frame10 明文 **641B Thrift Compact**：field1 map `{content_type:"json", upmsgtype:"7"}`，field2 为长度604的 binary（base64），解码后 JSON：`{"ver":1,"operation":"ack_status","body":"<base64 opaque>","header":{"X-report":0}}`。说明注册已获服务端 ack。
- 已保存脱敏证据 `evidence/cloudpush-paired-decryption-2026-12-22.json`（不写入 Token/Key/Iv 原值）。

在线重放试验：用 `use_encrypt=1` 新取 Token(这次40字符)/Key/Iv → Auth 返回137B `OK` → 把已解 register 明文用新 Key/Iv 重新 AES-CBC 加密成528B，msg_type7/msg_id2 发送 → 5秒内无响应。说明 register body（336B）很可能会话绑定，或内部字段需按新会话生成；下一步需解析该336B body。

### 11.10 Register body / ack body 属于第二层 SoftBus 封装（未解）

- `register.body` 336B=21×16、熵约7.37，不是 Thrift/JSON；用同一通道 AES-256-CBC Key/Iv 解不开；`ack_status.body` 也高熵（24×16）。因此外层 CloudPush AES 通道已理解，内层是独立加密/签名载荷。
- 静态线索：`cloudpushsdk.dll` 没有 `register`/`X-report` 字符串，外层 JSON 由上层组装；`ksoftbusproxy.dll` 含对应 schema（`X-report,body,operation,device_id,user_id,app_id,identify_info,...`）；`ksoftbuscore.dll` 有 `SoftBus::headerEncrypt/headerDecrypt` 与 OpenSSL AES_cbc、`register_device_info/update_device_info/get_device_info`；`qingbangong.dll` 有 `ksoqing/KsoProtocolLocalKey`、`KsoProtocolFixUrlPubKey`、RSA/AES 相关字符串，以及 `/office/v5/message/tools/ksoqing/pubkey` 请求。
- 推断 336B 是 SoftBus/ksoqing 注册控制载荷（AES/RSA/签名），cloudpush 仅外层通道；尚未定位其构造点或本地 ksoqing key，因此新会话发送 register 仍无响应。下一步应逆向 `register_device_info` 构造及 `headerEncrypt`，或捕获同会话 HTTP pubkey 响应/本地 ksoqing key。

### 11.8 TCP `_send` 加密路径与 msg_type 0x7 探查（2026-12-22 夜）

- **Auth 明文原因已闭合**：`0x10009290()` 返回动态认证类型：特性字节 `[0x10063b80]` 非 0 时为 `0x1c05`，否则为 `1`（0x100092dc）。`KCloudNotify::sendData`（0x10015b30）的明文跳过列表为 `0x10009290()`、`0x1c00`、`0x2001`、`0x1c03`；因此抓包中的 `0x1c05` Auth 是明文，符合观察。
- **真正加密/发送在 `KCloudNotify::_send`（0x10011670）**：取 `Message` 对象（`[ebp+8]`）的 body `QByteArray`（`+0x20`）复制；调用 `0x10015e00(msg_type)` 判断是否需要加密；需要时调用单例 `KCloudChannelEncrypt::encrypt`（0x10031bf0）；成功后把密文写回 `Message` body、更新 body length，再由 `Message::serialize`（0x10036dd0）输出帧并经回调发送（0x1001175e 虚调用 `[eax+0x40]`）。加密输入/输出均为 `QByteArray`，密文即完整 Thrift 明文 body 的 AES-CBC/PKCS#7 结果；528B 密文对应明文 513–527B。
- **Auth 成功后的直接动作**：`KCloudNotify::onDataRecieved` 在 `authSucc` 后仅调用 `_setStatus(5)`（0x10011820，日志 `cloud_notify::KCloudNotify::_setStatus`），随后清理并返回；`0x7` 帧（528B）不是在该函数内直接发送。`_setStatus` 会启动/停止定时器和调用 0x100158f0 等内部函数；`0x7` 的调用方（可能是状态切换后的缓存发送/握手定时器）本轮尚未闭合定位。
- **在线试验**（`Temp\cloudpush-probe\live_after_auth_probe.py`）：`use_encrypt=1` 返回 `Token+EncryptInfo{1,32hex,16hex}`；用新 Token 替换 frame4 field7 → 服务端 122B `OK` 成功；紧接着发送 `msg_type=7,msg_id=2` 的以下候选：空 body、旧抓包 frame8 密文、msg_type1 空 body、旧 frame8 密文冒充 0x3c00 → 均 **2.5s 无响应/静默**（服务端不返回错误）。说明不合法加密帧被丢弃，需正确明文或正确的 Key/Iv 变换。
- 用新 `Key/Iv` 对空 Thrift struct (`00`) 做 AES 候选发送的脚本（`live_encrypted_candidate.js`）已启动并发起 Auth，但因脚本事件循环缺陷超时，未取得各候选结论；留待下一轮修复。
