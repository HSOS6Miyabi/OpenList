# WPS 365 驱动逆向研究文档

本研究针对本机安装的 WPS Office 与 OpenList WPS 驱动的真实行为，目标是回答三个问题：

1. 截图中展示的 WPS 365 是独立的网页端，还是桌面客户端？团队文档与凭据续期分别由哪一层负责？
2. WPS 的 Cookie 会话如何续期？驱动应如何安全地自动续期、处理轮换并持久化？
3. WPS 云同步客户端暴露了哪些本地 IPC、远端接口、普通文件/文件夹操作与同步流程，哪些适合作为驱动实现参考或备选接入方式？

## 文档索引

- [01-client-architecture.md](01-client-architecture.md)：WPS 365 客户端与 CEF 网页层的边界、进程/模块、团队文档与认证归属。
- [02-auth-renewal.md](02-auth-renewal.md)：原生 `kaccountsdk`、Web SDK、`grant_token` 实测行为、Cookie 轮换、驱动实现与边界。
- [03-file-ops-and-sync.md](03-file-ops-and-sync.md)：原生客户端普通文件/文件夹操作、云同步引擎、本地 IPC 与远端同步接口目录。
- [04-evidence-and-method.md](04-evidence-and-method.md)：分析对象、哈希、工具、证据等级、复现方法及未决问题。
- [05-ipc-method-catalogue.md](05-ipc-method-catalogue.md)：本机 qingbangong/qingipc/Thrift 方法名原始附录。
- [openapi/wps-native-openapi.yaml](openapi/wps-native-openapi.yaml)：OpenAPI 3.0.3，246 个路径 / 262 个操作（33 个实测、2 个驱动代码、217 个原生静态、6 个网页静态、1 个推断路径、3 个假设候选），含认证、登录/OAuth、文件/文件夹、上传、下载、分享权限、回收站、搜索、同步/漫游、设备/互传与故障码扩展；[build_spec.py](openapi/build_spec.py) 为可复现生成源。
- [06-live-probe-results.md](06-live-probe-results.md)：真实登录后的只读端点演练结果（含支持/404/403/方法纠错）及本轮测试发现并修复的账户续期主机、Cookie 轮换问题。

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

## 对驱动的直接结论

OpenList WPS 驱动使用浏览器/客户端导出的 `Cookie` 文本而不是原生加密账户库，因此无法直接调用仅限进程内的 DPAPI/内存对象；正确做法是**复用原生与 Web SDK 共用的 `grant_token` 刷新协议**，把服务端轮换的 Cookie 合并回配置并在 OpenList 进程内周期性续期。测试驱动出的关键修正是：业务模式也必须向原生 `account.wps.cn` 续期，不能因 API 路径带 `365.kdocs.cn` 就误用 `account.kdocs.cn`。驱动不依赖本机必须安装或运行 WPS，也不逆向私有加密数据即可跨平台工作。
