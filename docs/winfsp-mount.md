# WinFsp 原生挂载（`openlist mount`）

OpenList 现在可以直接在 Windows 上把已配置的存储挂载成盘符或目录。挂载层在
OpenList 进程内运行，使用 [WinFsp](https://winfsp.dev) 与纯 Go 的
`github.com/winfsp/go-winfsp` 原生接口；不需要安装或调用 rclone 可执行文件，
也不需要通过 WebDAV/FTP 中转。

> 仅 Windows 支持挂载。其他平台仍可编译本项目，`mount` 会给出明确提示；缓存、
> 选项调优和 VFS 核心是跨平台代码并有单元测试。

## 快速开始

先按现有方式在 OpenList 中配置存储（Web 管理界面或既有数据目录）。然后在
OpenList 可执行文件所在机器上运行：

```powershell
# 默认：网络驱动器（Windows DriveType=4）
.\openlist.exe --data data mount cloud: X:

# 只挂载某个存储的子目录，并改为本地磁盘驱动器（DriveType=3）
.\openlist.exe --data data mount cloud:Documents O: --network-mode=false

# 若挂载点是目录，必须使用本地模式；目录在挂载前不能已存在
.\openlist.exe --data data mount media: C:\mnt\media --network-mode=false

# 不真正挂载，只显示解析后的参数、自动调优结果和后端能力
.\openlist.exe --data data mount cloud: X: --dry-run
```

`remote` 的参数风格与 rclone 一致：`存储名:存储内路径`。存储名就是 OpenList
中该存储 `mount_path` 去掉开头的 `/`；挂载根路径为 `/` 的存储使用 `root:`
（也可以直接写 OpenList 绝对路径，例如 `cloud:Documents` 与
`/cloud/Documents` 等价）。只挂载已启用的存储，路径大小写不敏感，但会保留
服务端真实文件名；以 `/` 开头时，若冒号前恰好匹配已启用存储名，仍兼容
`/storage:path` 的 rclone 写法；否则按 OpenList 绝对路径解析，子路径中的
冒号作为普通字符（如 `/drive/2026:archive`）。如果所选存储是带
`ref:/...` Remark 的 Reference 驱动，挂载会先递归初始化它引用的已启用存储。
大小写敏感后端同时存在 `Report.txt` 与 `report.txt` 时优先精确匹配请求拼写。
解析 `remote` 时会去除前导空白与尾部的 tab/CR/LF，但保留尾部普通空格：
非 extended 的 Windows 本地根中 `foo/.. `、`foo/. ` 等 Win32 尾随空格别名
依赖这一空格；不需要别名时请避免无意添加尾随空格。`\\?\` extended 根中这些
尾随点/空格是字面名称，不作别名折叠。所有后端（含非 Windows/远端驱动）的
字面名称若以 tab/CR/LF 结尾，目前都会被上述清理截断，不能通过该语法寻址。

默认挂载是 **网络驱动器**。例如挂载到 `Z:` 时，`Get-PSDrive` 会显示
`DisplayRoot = \\OpenList\OpenList-Z`，同时也可以通过该 UNC 路径访问。共享名
包含盘符后缀，因此不同盘符可以同时挂载同一个存储而不会发生 WinFsp 前缀冲突。
卷标会去除首尾空白并限制为 31 个 UTF-16 code unit（与 WinFsp 卷标缓冲区一致），
网络模式的 UNC 共享名取自已截断的 effective 卷标，再经字符清理并追加 `-<盘符>` 后缀。

### 运行要求

- Windows 10/11（测试环境：Windows amd64，WinFsp 2.1 SxS）。
- 已安装 WinFsp 2.1 或更新版本。项目构建不需要 C 编译器（`go-winfsp` 是纯 Go
  DLL 调用，可使用 `CGO_ENABLED=0`）。
- 默认网络模式只支持盘符挂载点（如 `X:`）。需要挂载到目录时加
  `--network-mode=false`，该目录必须尚不存在，WinFsp 会创建临时 junction 并在
  卸载时删除。
- 挂载盘符必须空闲；工具会在挂载前检查，避免覆盖已有盘符。
- 结束挂载按 `Ctrl+C`。命令行收到中断后会卸载、提交暂存写入并清理缓存；
  若最终提交失败会返回非零错误并保留暂存文件。此时再按一次 `Ctrl+C` 会恢复
  默认信号处理，可强制结束可能卡在失效连接上的上传。异常终止（崩溃、强杀、
  断电）后，无主的块缓存会话会在下次挂载启动时通过租约识别并回收；暂存目录
  可能残留，其中的脏数据需要手动恢复或删除。
  挂载后命令行每秒检查挂载点是否仍存在：若盘符或目录 junction 被外部移除
  （连续两次检测不到），会自动执行卸载、暂存提交与清理。直接启动的
  `network-mode` 挂载在部分 WinFsp 配置下可能不接受 `net use X: /delete`
  （需要 WinFsp.Launcher 管理的实例才能被网络提供程序停止），此时请用
  `Ctrl+C` 结束。

## 自动调优

`--vfs-cache-mode` 等参数未显式指定时，会按存储后端能力自动选择。可用
`--dry-run` 查看当前后端实际采用的 profile 和每个参数。参数值/组合会在
bootstrap 前先通过 `Validate` 检查；显式缓存目录会去除首尾空白（仅空白在
需要缓存时按空目录报错或回退默认目录）；挂载点形状/占用与请求的 `full` 模式
缓存路径会在 bootstrap 前预检，`auto` 及其他缓存模式的路径在能力解析后、远端
Stat/List 之前校验，后端能力解析和选项组合检查也在此时完成。
目录挂载时，实际使用的缓存目录与可写暂存目录不能等于或位于挂载点内（防止
NewVFS 提前创建挂载点，或暂存 I/O 递归回到刚挂载的文件系统）。
WinFsp 的目录挂载端点使用普通 Win32 路径，extended 目录路径中的尾随空格/点
会被归一（例如 `\\?\C:\work\mnt ` 实际挂载到 `C:\work\mnt`）。overlap 预检
使用归一后的实际挂载目标；缓存路径若以 `\\?\` extended 形式保留字面尾随字符（如
`\\?\C:\work\mnt \cache`），则按字面路径与归一后的挂载点比较。普通 extended
目录（不含尾随空格/点）可直接挂载。
dry-run 解析完成后还会检查缓存路径及可写挂载的 `openlist-vfs-writes` 暂存路径
是否被已有文件占用，并预检挂载点/网络模式/盘符占用等 WinFsp 挂载条件，不会
创建缓存目录或挂载点。非 Windows 的 dry-run 也执行相同的路径形状/网络
模式/父目录检查（仅不做盘符占用探测）；缓存路径为悬空符号链接或指向文件
的符号链接时会被拒绝。后端方法也拒绝含 `..` 的相对路径（即使
清理后会落回挂载根内），防止直接调用后端时越过挂载子目录。
非 Windows 主机按 POSIX 路径解析执行 dry-run；`\\?\`/`//./` 等 Windows
extended/device 前缀与实际 WinFsp endpoint 归一规则只在 Windows 运行时生效。

| 自动 profile | 触发条件（按顺序） | 缓存模式 | 读取块 | 预读 | 预读上限 | 目录 TTL | 属性 TTL | 缓存上限 | 缓存保留 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `local` | `Local` 驱动 / 后端标记为本地 | `off` | 256 KiB | 0 | 无 | 1s | 1s | 无限制 | 不保留 |
| `streaming` | 仅流式或不能范围读取（非本地） | `full` | 8 MiB | 32 MiB | 256 MiB | 5m | 1s | 20 GiB | 24h |
| `generic` | 支持范围读取，但使用代理、`PreferProxy` 或 `NoCache` | `full` | 8 MiB | 32 MiB | 256 MiB | 5m | 1s | 20 GiB | 24h |
| `cloud` | 其余普通云端/网络后端 | `full` | 4 MiB | 16 MiB | 64 MiB | 1m | 1s | 10 GiB | 24h |

选择依据来自驱动的 `driver.Config`（`NoUpload`、`OnlyProxy`、`PreferProxy`、
`NoCache`、`OnlyIndices`、`NoLinkURL`）和解析出的存储驱动名称，不依赖存储账号
或固定驱动白名单。

任何自动值都可以手动覆盖；显式传入的值优先于 profile，包括显式的 0：

```powershell
# 关闭磁盘缓存（本地后端自动值），并强制 32 KiB 读取块
openlist.exe --data data mount media: X: --vfs-cache-mode off --vfs-read-chunk-size 32Ki

# 云端强制关闭读缓存（要求后端支持 RangeReader/范围下载）并关闭元数据缓存
openlist.exe --data data mount cloud: X: --vfs-cache-mode off --dir-cache-time 0 --attr-timeout 0

# 云端改成 64 MiB 块、128 MiB 预读、缓存最多 4 GiB、1 小时后过期
openlist.exe --data data mount cloud: X: --vfs-read-chunk-size 64Mi --vfs-read-ahead 128Mi `
  --vfs-cache-max-size 4Gi --vfs-cache-max-age 1h

# 强制只读，或自定义网络盘卷标
openlist.exe --data data mount cloud: X: --read-only --volname MyCloud
```

### 参数说明

大小参数支持 `B`、`K`/`Ki`、`M`/`Mi`、`G`/`Gi`、`T`/`Ti`、`P`/`Pi`、`E`/`Ei`（单字母与
IEC 后缀均按 1024 进制；也接受 `KB`/`MB`/`GB`/`TB`/`PB`/`EB` 扩展写法及前导 `+`），
也接受小数和 `off`。与 rclone 的 `SizeSuffix` 一致，
**无后缀数字按 KiB 解析**；纯字节数请加 `B`（例如 `512B`）。时间参数支持 Go
风格时长（`500ms`、`30s`、`1.5h` 等）以及 `d`（天）、`w`（周）、`M`（30 天，
注意 `m` 是分钟）、`y`/`Y`（365 天），`off`/`0` 表示禁用或
永不过期。例外：`--vfs-read-chunk-size` 必须为正数（`off`/`0` 会被拒绝，
省略该参数则使用自动 profile 值）。
除 `M` 外单位不区分大小写（例如 `Ms`/`MS` 按毫秒解析）；`+0`/`-0` 同样表示 0。

| 参数 | 默认 | 含义 |
| --- | --- | --- |
| `--vfs-cache-mode` | `auto` | `auto`、`off`、`minimal`、`writes`、`full`。显式非 `auto` 值立即覆盖自动选择。 |
| `--vfs-cache-max-size` | 随 profile | 磁盘缓存上限；`0`/`off` 不限。实际缓存按 LRU 逐块淘汰。 |
| `--vfs-cache-max-age` | 随 profile | 缓存块年龄上限；`0`/`off` 永不过期。 |
| `--vfs-cache-dir` | `<系统临时目录>/openlist-vfs` | 本次挂载的块缓存与待上传暂存目录；可写 `off` 模式显式空值/仅空白会回退该默认目录，只读 `off` 或只读且无需读缓存的 `minimal`/`writes` 不使用目录时可保持为空。块缓存使用独立会话目录并持有租约，正常卸载时删除、下次启动回收无主残留；写入暂存位于 `openlist-vfs-writes`，正常卸载时清理，异常终止可能残留需手动处理。 |
| `--vfs-read-chunk-size` | 随 profile | 读块大小，也是 `full` 模式稀疏块缓存的文件块大小。 |
| `--vfs-read-ahead` | 随 profile | 每次请求结束后异步预读的字节数；`0` 关闭预读。 |
| `--vfs-read-chunk-size-limit` | 随 profile | 预读窗口上限（读块 + 预读总大小）；`0` 不限。读块大小固定为 `--vfs-read-chunk-size`，该上限不会让块自动增长。 |
| `--buffer-size` | 随 profile | 非 `full` 模式的单句柄内存读窗口；`0` 表示使用读块大小。 |
| `--dir-cache-time` | 随 profile | 目录列表缓存时间；`0` 禁用。 |
| `--attr-timeout` | 随 profile | 文件属性缓存时间；`0` 禁用。 |
| `--network-mode` | `true` | 默认网络盘；`--network-mode=false` 挂成本地磁盘。 |
| `--volname` | `OpenList` | 卷标，去首尾空白并截断至 31 个 UTF-16 code unit；网络共享名的 UNC 后缀派生自该 effective 卷标并另含盘符。WinFsp 的“文件系统”名称固定为 `OpenList`。 |
| `--read-only` | `false` | 强制只读。后端标记为 `NoUpload` 时自动只读。 |
| `--dry-run` | `false` | 解析后端和参数并打印，不创建挂载；仍会执行 OpenList bootstrap（可能初始化/迁移数据库与配置）并调用 `LoadStorage` 加载驱动（驱动可能持久化刷新后的状态）。 |

`--debug` 是根命令已有全局开关，也会传给 WinFsp 调试日志。

## 缓存、读写与并发行为

- **`full`（云端/流式自动选择）**：按块稀疏文件缓存读取内容，使用引用计数和
  singleflight 合并同一块的并发未命中，后台预读由 2 个固定 worker 和有限队列
  执行。块只在完整收到后原子落入缓存；损坏和失败不会当作缓存命中，未知大小
  读取的短终端块/空 EOF 标记按实际观测缓存并按重验证窗口刷新。
  支持 LRU 上限、年龄过期、块失效代际，取消/关闭会中止并等待后台工作。
  某文件的所有块被淘汰或过期后，其空 key 状态也会从缓存索引中释放；超过整个
  缓存预算的块不再被预读。仅 EOF/空范围的读取不会遗留空 key 状态；VFS 用于目录失效的路径索引也会按倍增阈值清理已经
  不在缓存中的 key，避免只读挂载长期访问大量不同文件时无限增长。
  仍有在途 fetch 或排队预读引用的 key 状态不会被释放；VFS 对进行中的 range
  读取保留路径失效跟踪，防止与清理并发时漏掉目录失效。
  被失效/淘汰但仍被 pin 的块在释放前同样计入预算；若块文件因占用/只读等原因删除失败，其字节仍计入预算（直到后续读取、新块
  提交或关闭时重试删除成功），并立即淘汰其他可淘汰块使 `total+orphan` 回到
  `--vfs-cache-max-size` 内；未入索引的新块/临时文件删除失败同样计入 orphan。
  缓存块命中会复用已验证的只读文件句柄（每次校验文件大小与路径仍指向同一
  文件），避免每次命中都 open/close；最多保留 256 个句柄，超出时新命中使用
  临时句柄并在读后关闭。淘汰、失效或关闭时在最后一个 pin 释放后关闭句柄再
  删除文件。Windows 句柄以 `FILE_SHARE_DELETE` 打开，允许外部删除/替换块文件
  （先删除再替换；直接用 rename 覆盖打开的句柄仍受 Windows 语义限制）。
  每次 range 读取只计算一次路径 SHA-256，同时用于块缓存查找和 VFS 活跃 key
  跟踪；活跃路径/失效跟踪使用独立的锁，不再在每次读取的 begin/end 与目录
  列表和属性缓存争用元数据全局锁；没有删除失败孤儿文件时不会在每次读取前
  额外获取孤儿重试锁。
- **`off` / `minimal` / `writes`**：在支持正常范围读取的后端上，读取绕过磁盘
  缓存，直接用后端的 RangeReader 读取。每个句柄复用一个小读窗口（同时受
  `--buffer-size` 和 `--vfs-read-chunk-size-limit` 约束），避免把每次 64 KiB
  系统调用都变成一次网络请求。当前实现中这三种模式的写入都暂存到本地临时
  文件并整文件上传，因此 `minimal`/`writes` 相比 `off` 不会限制写入。
  对于 `StreamingOnly` 或不能范围读取的后端，`minimal`/`writes` 会自动启用与
  `full` 相同的读块缓存，避免随机读退化；`off` 在这类后端上会被参数校验拒绝。
  使用读块缓存时 `--vfs-read-chunk-size` 最大为 256 MiB；超过会在参数解析
  `--dry-run` 阶段直接报错，而不是等创建缓存时才失败。
  对有限长度的 `OpenRange` 会在返回的 reader 外再收紧读取上限，避免未知大小
  对象或范围实现返回超过请求长度的字节；链接 reader 的重复/并发关闭是幂等的。
  `OpenRange` 在完成目录/大小检查后把已解析对象交给 `LinkWithObj`，link 缓存
  未命中时不再重复 `GetUnwrap`；TTL 缓存命中仍复用已缓存 link，前置大小检查
  始终基于本次解析出的最新对象。
- **写入**：新文件或已存在文件的写句柄使用独立暂存文件；对已存在文件的部分
  覆写会先读取原内容，再合并修改。`Flush`/`Sync` 或关闭句柄时调用后端 `Put`
  上传完整文件，然后更新元数据缓存并清除该文件的读块缓存。若上传失败，暂存
  会话及临时文件会保留在 `--vfs-cache-dir` 下供后续打开/同步重试，最终
  `VFS.Close` 也会再尝试提交；日志会给出保留路径，不会静默丢弃唯一一份脏
  数据。进程退出后只能按日志路径手动恢复；同一 VFS 实例上再次调用
  `VFS.Close` 会重试仍 pending 的上传，上传成功且 backend 关闭、暂存文件清理
  与缓存关闭均无错误时返回 nil；backendClose 失败后不会重试。上传由驱动完成，
  因此只有实现 `Put`（及对应目录/重命名/删除接口）的存储才可写；只读存储
  自动变成只读挂载（只读挂载上的 `O_CREATE|O_RDONLY` 也只能打开已有文件）。
  已存在文件以 `O_RDWR` 打开但未发生写入/截断时不会重新上传；只有新建文件或
  实际修改的会话才会在 `Sync`/`Close` 时提交。
  大小未知（`Size < 0`）的已有文件非截断写打开会按后端 EOF 流式物化完整旧
  内容，再做局部合并，避免未知大小被当成空文件导致覆盖后丢失原尾部；
  物化遇到 Range 416 Not Satisfiable 时按 EOF 处理，兼容按固定块大小探测尾部
  的 HTTP 范围服务。未知大小的读路径同样把 416 归一化为干净 EOF；读句柄
  的 `Stat`/`SeekEnd` 会按需扫描后端确定真实大小，不再把 -1 当作文档长度。
  已发现的大小只在对象 ID/名称/修改时间未变时复用；观测身份变化后会重新扫描，
  以看到未知大小对象的增长或替换；后端之后给出已知大小再回到未知时，也会清除
  旧的发现记录重新扫描。未知大小对象在 full cache 下的范围块按路径+固定大小
  缓存；按观测身份（ID/名称/修改时间）记录，身份变化时才失效旧块，同一对象
  的多个读句柄可复用缓存，替换或截断后不会继续返回旧内容。未知大小不启用跨块
  预读，避免在 EOF 后反复探测不会缓存的短块/空块；身份只在新鲜元数据观测
  （Open/属性刷新）时更新，仅在无记录时用缓存观测播种；旧句柄的过期缓存
  元数据不会在读路径覆盖新身份。未知大小读到 EOF 时的最后一个短块会按实际
  长度缓存，完全落在已缓存前缀内的重复读取直接命中；读取到达或越过缓存尾端时
  在 200ms 重验证窗口内返回缓存 EOF，窗口过期后重新探测该块，以发现同一身份下
  文件的原地增长或缩减。未知大小读的已缓存 full block 使用独立 1s TTL，过期后
  按需重验证，避免原地截断后继续返回过期的下层块，同时减少短时间重读的重复拉取。
  `Stat`/`SeekEnd` 扫描出的
  大小只在元数据仍未知时作为展示/定位值，读路径继续使用未知大小缓存键；
  读到超过旧发现长度的数据或读到早于旧发现长度的 EOF 时会丢弃旧长度，下一次
  `Stat` 重新扫描。`Stat`/`SeekEnd` 的已发现长度按自适应 TTL（至少 200ms，随
  上次扫描耗时最多 5 分钟）重扫；大小发生变化（增长或缩减）时失效旧范围缓存块。
  首次扫描若已有范围缓存块，会按新大小裁剪不兼容的块并保留兼容前缀，避免先读后
  首次 `Stat` 时遗留旧尾块；保留块下次命中会强制重验证，裁剪同时推进 key 代次
  使旧在途 fetch 不得再提交。每次未知大小扫描若已有缓存覆盖都会重新裁剪并强制
  重验证，覆盖同大小改写；短终端块到达/越过缓存尾端按 200ms 窗口重验证，完全
  落在缓存前缀内的读取使用 1s 窗口。扫描/缩减会清空直读缓冲，附着写会话时
  `Stat` 返回实时暂存大小；未知大小身份表也随缓存 key 淘汰裁剪。
  空文件或恰好块对齐 EOF 的空终端标记同样受该重验证窗口保护。
  确定未知大小的扫描按配置读块/预读大小请求（上限 32 MiB），减少串行请求数。
  上传和 `Sync` 只持有写会话表的共享锁，并在网络 I/O 期间释放会话互斥锁（仅
  短暂加锁取得快照/更新版本号），所以上传阻塞时，其他路径的读取、同目录枚举
  以及正在上传文件的属性查询仍可继续。上传期间的新写入通过版本号标记为仍然
  脏，后续 `Sync`/`Close` 会上传最新版本。读侧元数据与目录 overlay 使用原子
  发布的不可变写会话快照；`Remove`/`Rename` 在独占写会话表并执行后端网络
  I/O 时，无关路径的 `Stat`/只读 `Open`/`Readdir` 仍可继续。仍附着在活动
  写会话上的只读句柄在关闭时可能短暂等待该独占段。
- **元数据**：目录列表和属性按 TTL 缓存，目录/属性读取使用 singleflight 合并。
  VFS 通过规范化父目录列表解析真实大小写：大小写不敏感的别名访问共享同一个
  写会话、属性项和读块缓存，不会因 `A.txt`/`a.txt` 分裂缓存或产生两个写会话。
  目录缓存同时维护精确/折叠名称索引，属性 TTL 过期后的重复查询无需线性扫描
  整个目录。写会话快照按父目录建立索引，只有当前目录存在活动写会话时才复制
  列表并 overlay 该目录的会话，无关目录不会因其他位置有写会话而扫描或复制。
  目录项的 `FileID` 使用内联 FNV-1a 计算，不分配临时 hash 对象；无待删除 orphan
  时 `removePaths` 直接返回，避免每次读取分配去重 map。
  重命名、创建、删除和上传会递增缓存代际，使已经开始的旧列表/属性加载不能
  在失效后重新写回过期数据；删除/重命名目录还会清除子项的读缓存。
- **重命名替换**：OpenList 各驱动对覆盖目标的行为不一致，因此适配层会先检查
  目标。同目录时先直接调用驱动的 `Rename`；若驱动拒绝覆盖，则把目标改名到
  临时备份后重试，失败时恢复目标。跨目录时先把目标和该目录中与源旧文件名
  相同的无关文件都备份，再 `Move` 并把源改名为目标名，成功后删除被覆盖目标
  的备份、放回无关文件名，失败时把源移回并恢复备份。Windows 上大小写-only
  的重命名按源目标同一文件处理，不会先删除源文件；大小写不敏感的目录别名
  也按同目录重命名处理。若回滚时连源移回都失败，不会用无关文件备份覆盖仍在
  目标目录的源内容，而是保留备份并在错误中给出路径。
- **进行中写入的删除/重命名**：`Remove` 会同步取消并丢弃对应（及子目录下）
  的暂存写会话，避免删除后 `Close` 把文件重新上传；`Rename` 会先提交源路径上
  的脏会话，再把会话键（包括目录重命名时的子孙路径）重绑定到新路径，并丢弃
  被覆盖目标上的旧暂存会话。多句柄 `O_APPEND` 的“取末尾偏移 + 写入”在同一
  会话锁内完成，gofs 的 `FileWriteEx` 扩展也走原子实现。
- **写打开的并发控制**：打开已有文件进行写时，先把原内容读入暂存文件，这个
  `materialize` 过程不再持有全局会话表锁，其他路径的读取/元数据/目录枚举可
  继续；同路径并发写打开通过 opening 占位合并并共享一个会话。若读取期间该
  路径被删除、重命名或其他上传更新，会重新查找并重试，不会在旧路径复活已删
  文件；并发 `O_CREATE|O_EXCL` 只有一个打开者成功，其余得到 `EEXIST`。
  `VFS.Close` 与文件写入通过独立生命周期读写锁互斥，关闭 flush 期间到达的
  写入会等待，关闭后返回 `ErrClosed`，不会发生已接收写入却被关闭遗漏的情况。

### 需要注意的语义

- 目前只支持普通文件和目录；没有符号链接、扩展属性、ACL、稀疏文件或
  Alternate Data Stream 语义。
- `go-winfsp/gofs` 的 `SetBasicInfo` 当前返回 `ACCESS_DENIED`。修改时间
  属性会显示服务端/上传时的时间；`Set-Content`、`Copy-Item`、cmd 复制、
  Go `os.WriteFile` 等常规写入不受影响，但显式 `Set-ItemProperty LastWriteTime`
  或 `attrib +r` 会失败。
- 写提交发生在 WinFsp 的 `Close` 回调中。VFS 会把仍在暂存的活动写会话覆盖到
  目录枚举、属性和读路径上，因此 `CloseHandle` 返回后立刻通过挂载点重开/枚举
  也能看到新内容，不需要等待上传完成；真正卸载或直接观察后端时，提交会在
  `Close` 回调执行后完成。需要强制提交时可先 `Flush`/`Sync`；`VFS.Close`
  也会先尝试提交仍有脏数据的暂存会话再关闭缓存；若关闭时仍然失败，暂存文件
  保留在缓存目录并记录日志路径。后续再次调用 `VFS.Close` 会重新尝试仍在
  pending 的脏会话上传（每轮共享约 30s 超时预算，后续调用才重试，全部成功后
  才执行一次 backend 关闭）；命令行会把最终提交失败作为非零退出错误返回。
  `VFS.Close` 完成后，仍打开的句柄对新发起的 Read/ReadAt/Stat/Seek 等操作统一
  返回 `ErrClosed`，不再依赖底层驱动是否已关闭而出现部分可读的旧数据。
- 长期打开的读句柄会在每次读取/查询属性前查询当前 VFS 元数据；另一个句柄
  上传后，它会刷新大小并丢弃旧的直读缓冲，跨写入前后的 `ReadAt` 仍可读到
  新内容。即使覆写/删除后重建使大小、时间和 ID 全部相同，缓存代际变化也会
  使旧直读缓冲失效。已有读句柄在其他写句柄仍打开时会临时接入其暂存会话，
  直接看到进行中的写入。对同一文件用不同大小写别名打开的文件共享同一句柄会话。
  覆盖重命名时，旧目标的已打开句柄继续读写旧暂存数据直到最后一个句柄关闭，
  不会立刻变成 `ErrClosed`；`VFS.Close` 会清理这些 detached 会话的暂存文件。
  已打开的读句柄会跟随重命名（包括所在目录被重命名）到新路径，读取后续 range
  时不会继续访问旧路径；别名带重命名代次，晚注册句柄只应用 lookup 之后发生的
  重命名。别名历史按代次保留并按最早适用的重命名逐次重放，优先跟随原对象而
  非被复用的旧路径/更晚的子路径重命名；历史最多保留 4096 条，超出时丢弃最旧
  记录以限制长期重命名负载的内存与扫描开销；旧路径已被新对象重建时不会误把新句柄
  重定向到旧目标。重命名进行中打开的句柄结合观察到的是缓存旧快照还是新后端
  对象、以及 ID 身份（存在时）判断：观察来源由 lookup 实际返回的缓存命中
  标志确定（后端新查或 session 不算旧快照；写会话活跃时目录缓存命中仍算
  旧快照；rename 活跃期间重新缓存的新占用对象元数据算新鲜观测），lookup 前后 rename 代次变化
  也算进行中重叠；
  新鲜观测以元数据实际读取时的 rename 代次为起点（backend.Stat 调用前、目录
  列表返回时采样），已完成的 rename 不会被
  再次应用；lookup 期间完成多次 rename 时从 lookup 前的代次重放完整别名链；新占用
  对象保持原路径，旧快照或已移动对象跟随原重命名目标。目录句柄的
  `Stat`/`Readdir` 同样跟随更新。
  在属性 TTL 内且缓存代际/写会话未变化时，读路径会跳过重复的元数据 lookup，
  只做轻量检查以降低热读开销；写会话快照每次发布都会递增独立的 session 代次，
  读句柄在探测写会话前后校验该代次，避免漏掉刚安装的写会话。
- 跨目录重命名要求后端实现 `Move`；仅支持同目录 `Rename` 的驱动可能返回
  “not implement”。
- 缓存只在本次挂载会话内有效，正常卸载时删除；崩溃或强杀留下的
  `rangecache-*` 会话目录会在下次启动以租约确认无主后回收，
  `openlist-vfs-writes` 暂存文件可能需手动处理；`--vfs-cache-max-age` 约束会话内
  缓存块寿命，不用于跨会话恢复。外部修改同一文件且大小不变时，需要在 TTL 内
  刷新属性或重新挂载才会丢弃旧缓存。
- 相对 URL 资源需要配置 OpenList 的 `site_url`，且挂载模式要求它是带
  scheme/host 的绝对 `http(s)` URL；URL 可包含路径前缀（例如
  `https://host/openlist`），根相对链接和相对链接都会拼到该前缀下。仅配置
  `/openlist` 这类路径前缀仍会报 `invalid site_url`。返回绝对 URL 或原生
  RangeReader 的驱动不需要。
  只读/代理驱动可能要求 OpenList HTTP 服务提供 URL 中的代理端点。

## 实现位置

| 文件 | 作用 |
| --- | --- |
| `cmd/mount.go` | rclone 风格 `mount` 子命令、参数解析与覆盖表和信号退出 |
| `internal/mount/options.go` | 参数校验、显式覆盖和后端 profile 自动调优 |
| `internal/mount/cache.go` | 并发、稀疏、带预读与容量/年龄回收的磁盘块缓存 |
| `internal/mount/vfs.go` | Windows 无关的 VFS：元数据缓存、读写、重命名等 |
| `internal/mount/backend_openlist.go` | 将 OpenList 驱动、`op.Link`、`RangeReader`、`Put` 接到挂载后端 |
| `internal/mount/winfs_windows.go` | WinFsp/go-winfsp 挂载适配、盘符/网络共享名、卸载校验 |
| `internal/mount/winfs_other.go` | 非 Windows 平台占位（编译可用、挂载返回明确错误） |

## 测试

自动测试：

```powershell
# 选项、缓存、VFS、真实 Local 驱动的 OpenList 后端集成测试
go test -count=1 ./internal/mount

# 竞态检测
go test -race -count=1 ./internal/mount

# 真实 WinFsp 挂载（会占用一个空闲盘符并在测试后卸载）
$env:OPENLIST_WINFSP_E2E = '1'
go test -count=1 -run '^TestWinFSP' -v ./internal/mount

go test -count=1 -run 'TestParseMount' ./cmd
go vet ./internal/mount ./cmd
```

注意：在当前 Go/Windows 环境中，`-race` 构建与真实 WinFsp 挂载同时运行时，
POSIX 测试进程会在第一次访问挂载点的 `CreateFile` 调用处阻塞（栈停在
`go-winfsp` 的 syscall callback）；请把上面的真实 WinFsp 测试用
`CGO_ENABLED=0` 单独运行，`-race` 用于其余单元/集成测试。本次验证的 race
测试均在未设置 `OPENLIST_WINFSP_E2E` 的情况下运行。

`TestWinFSPEndToEnd` 使用真实 WinFsp 2.1 验证：默认网络盘
（`DRIVE_REMOTE`、UNC DisplayRoot）、跨块随机读、整文件读、创建/覆写/删除、
跨目录移动、写穿到后端、卸载后盘符释放，以及 `--network-mode=false`
（`DRIVE_FIXED`）与带尾斜杠盘符的兼容。`TestWinFSPDirectoryReadOnly` 验证
目录挂载点和只读强制。`TestOpenListBackendLocalRoundTrip` 使用真实
`Local` 驱动（不是 mock）验证 `op.Link` 范围读取、`Put` 上传、跨目录
重命名、大小写-only 重命名和子目录挂载范围。

仓库级 `go test ./...` 也已运行：除 `pkg/aria2/rpc` 的 3 个测试因本机没有
在 `localhost:6800` 启动 aria2 RPC 而连接失败外，其余包（包括
`internal/mount`、`cmd`、`internal/op`、`internal/fs`、`server/*`）全部通过。

命令行手工冒烟测试（2026-12-22，Windows amd64 / WinFsp 2.1 SxS）同样验证了：
`--dry-run` 的 local profile 自动选择；默认网络挂载后盘符类型为 4、UNC 为
`\\OpenList\OpenList-Z`，可通过盘符创建/追加文件，Ctrl+C 后优雅卸载并落盘；
`--network-mode=false` 加 `--vfs-cache-mode full` 时盘符类型为 3，显式缓存参数
生效，写入后卸载仍保留在存储根目录中。
