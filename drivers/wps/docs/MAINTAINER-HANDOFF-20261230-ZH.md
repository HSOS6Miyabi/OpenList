# OpenList / WPS365 维护者交接补充（2026-12-30）

当前本机正式代码目录 `D:\Users\azusa\Documents\OpenList`，本次静态读取 HEAD `61129e89`，最近历史 `61129e89` 集成验证与批量修改、`6b287833` 修正列表和完整上传响应、`5c56a546` 修正 chunk 逻辑范围、`938a35c1` 补精确 hash 和尾块边界。12-30 13:12 只读远端 main 为 `5c56a546`，不等于本机 `61129e89`；不将本机尚未推送的源码一并作为文档发布，不改变生产版本。Task10 与 CloudSync 已在前轮交接，12-30 新要求为文档维护，本次不再次运行真实账号测试或修改协议代码。

## 结构及接手顺序
- 根 [README](../../../README.md)、[仓库 AGENTS](../../../AGENTS.md) 说明项目及贡献方式；WPS 研究文档总入口 [README](README.md)；`drivers/wps/` 实际 Go 驱动；透明逻辑分块 `drivers/chunk/`、加密 `drivers/crypt/`。CloudSync 的 Rust/Java SDK 在其仓库 `sdk/rust`、`sdk/java`，各自 README 为公共契约入口。
- 用户特意给出的 [主 OpenAPI](openapi/wps-native-openapi.yaml)、[CloudPush 文档](openapi/wps-cloudpush-openapi.yaml)、[上传额外协议](openapi/wps-upload-protocol-extra.yaml) 和 [生成源](openapi/build_spec.py)。还有 [认证续期](02-auth-renewal.md)、[文件操作和同步](03-file-ops-and-sync.md)、[证据等级](04-evidence-and-method.md)、[上传、续传、冲突](08-upload-resume-conflict-protocol.md)、[文件历史](09-file-history-protocol.md)、[multipart](10-block-multipart-live-protocol.md)、[云缩略图](12-cloud-thumbnails-and-properties.md)。另有用户明确指出未回写的 [NWAFU 登录与 SDK 说明](11-nwafu-direct-login-and-sdks.md)、[WPS 邮箱登录说明](13-wps-email-password-login.md) 两份文档位置；对照当前维护的产品正常认证入口，此页不复制实现细节或会话。
- 研究 README 的路由、置信标记、特定客户端版本可能是历史，实际驱动/SDK 可能领先或落后；用户说同一作者的 SDK 与 OpenList 都可能有 bug，尤其上传/续期/同步响应，要以可信的实际接口文档为基线并对照源码、真实受授权测试，不能互相充当参考实现而循环证明。
- 变更接口时阅读真实调用者，按既有 Go package 收敛修改。检查 `driver.go`、`put.go`、`batch_mutation.go`、`listing_presence.go`、`details_presence.go`、`group_path_names.go`、`group_raw_metadata.go` 与同名测试等。对应历史源码见上述 commit；以实际当前树核实，不承诺所有字段已实现。

## 用户既有要求：兼容优先
2026-12-25 用户强调：修 SDK bug 和性能问题“任何契约都不得随便改”；若已经改动需撤回，可添加兼容扩展但不得破坏旧成员及现有缓存行为。公开 Rust API 中如 UploadOutcome 旧三字段、CompressMode 的 Off/Gzip、TransformConfig 既有序列化形状需要兼容（包括外部 exhaustive match、struct literal）；新增能力设计成显式 V2 API/可选扩展，Zstd 不能靠无关变更影响旧模式。Java SDK 同样保护现有方法签名、类型与状态语义；原有显式 state_dir 配置、会话缓存读取复用与重启行为继续保持；可加选用受保护存储，不强制更换既有契约，不把会话持久化砍掉或默认变成内存。用户要求此前更改若破坏兼容需撤回。
透明压缩需 Zstd，Crypt、split 与 OpenList/rclone 对拍要真实版本和向量，压缩先于加密、切块后于压缩；小文件聚合与大文件切块不同，范围读取应符合逻辑文件大小而非物理存储表示。不同代码库/协议之间不要宣称一对一完全兼容，除非实际 oracle 证明该版本的具体模式。SDK 优化例如零拷贝、异步 I/O、IOCP/io_uring、AVX 以真实测量为依据，优先减少不必要的复制、内存占用、网络传输与不必要的等待；不要只因为使用 async、SIMD 或高并发就声称性能提升。用户后续优先交付一版能用的 CS，SDK性能低优先级。

## 高风险数据语义与验收
- 长列表分页、版本/大小/etag/内容哈希及同名/目录冲突必须一致，未知字段不默认为安全结果。批量编辑、重命名、删除，必须区分单项成功/失败；不能因请求或返回不完整而错误补提交或把未确认的远端状态当成功。R3 重点是模糊提交结果不重复重发、R4 body 完整性、R7/R8 上传大小/分页/下载；R9 同步异步完成语义仍需实际服务端完成回执。
- WPS 真实账号回归：上传、秒传、block/multipart、下载、版本历史、恢复及双向同步。我方已见历史的 WPS 六步运行记录（写/rapid/sync-pair/revision/placeholder/large sync）并见空目录收尾；这不是生产全部版本、远端回收原对象精确恢复均通过的证明。用户明确“秒传可关闭”，禁用时常规上传/分片上传仍应工作；不要混淆客户端主动快速匹配与普通上传。SDK 后续线上验收基于实际受授权的账户配置；用户要求文档记明用于真实回归的配置文件路径，现有证据尚不能确认最新路径，接手者应从自己已核实的配置位置确认，不猜路径，不记录会话值。
- 缩略图：原生 WPS 支持云缩略图，实际支持格式及负结果见 12；本地文件优先本地系统缩略图；预处理后使用独立的加密跨设备预览存储。这不等于 OpenList 自有服务器或所有后端天然支持，该部分责任在 CloudSync 内核/客户端。
- 本地历史 OpenList Go 1.27.4 与 315/315 模块缓存资格已核过；历史独立 WPS 包测试批次最高 20 项通过，但没有从该结果推断现 HEAD 的真账号/完整 CI；Chunk 已有本地物理 oracle 的源码和范围回归，需核对当前版本。Java 25 项、Rust 独立兼容/转换测试通过记录属于各次候选与指定测试，非当前全量验收。历史官方 rclone v1.72.1 的 Zstd 默认行为问题可能与卡顿有关，必须区分 oracle 固定对应版本和实际工具成功运行。
- 复现/验证按现有仓库测试组织：最小对应 package 测试，标准独立工具/局部样例对拍，完整构建，再受控真实实测；只记录实际执行、对应提交、通过/失败/跳过与复现范围。勿用 mock 掩盖不具备的真实供应商验收。

## 历史来源、接手与维护
用户 12-23“compress和crypt对openlist的兼容性呢”“compress怎么没实现zstd”；12-25 提供明确 OpenAPI 路径及“若sdk有问题一并修复sdk源代码”“如果ol有问题你也一起修了吧”，随后纠正“任何契约都不得随便改”“已改契约则需要撤回”；12-25“优先发一版能使用的cs，sdk的事情低优先级”；12-26“秒传可关闭吗？如果可关闭则允许关闭”。历史 OpenList 与 CloudSync 外包工作包的验收证据已有整理，保留而不重跑，按源版本核对是否已经包含于此树。

每次修复更新本页/涉及的研究文档、协议文档、对应 SDK README 与验收台账；根 AGENTS.md 只更新索引与速查项，不复制完整技术内容。新增协议记录同时注明实际验证等级与兼容边界。当前资料修改只涉及 docs/AGENTS，不改变任何已交接实现。