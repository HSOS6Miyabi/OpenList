# 08 — 上传、秒传、分块续传与版本冲突协议（native-static 复核）

> 结论先行：旧文档/OpenAPI 对上传族有若干**字段类型和归属错误**。本轮以 `qingbangong.dll` 的 Qt `QJsonObject` 构造/解析代码和 ksyncengine 的 RPC 字符串重新核对。最重要的更正是：
>
> 1. `fcsync_update` 的 `full_size`、`accept_fcsync_versions`、`accept_base_metadata_checksum_types` 都是 **JSON string**（后两者是逗号连接串），不是 integer/array；`full_digest`/`base_digest` 是**响应**字段，不在请求里；请求还包含 `file_id, group_id, mac(可选), need_file_metadata=true, full_checksums, unlimited_size, secure_guid, mb_guid, mb_info_guid`。
> 2. `rapidupload` 是 **GET**（本轮 live 已验证路由，见 §6）；`with_rapid` 不是它的 query，而是 `create_update` 请求体里的布尔字段。
> 3. 分块 `block` 创建请求实际含 `file_id, group_id, parent_id, name, hash, size, tried_store(数组), mac`；分块 PUT 请求体实际为 `key, store, upload_id, part_number, md5, part_size`，**没有** `etag`/`part_infos`；`X-Content-MD5` 是分块 PUT 的内容 MD5 头。
> 4. `checkConflictBeforeCommit2Server` 是 **Yunkit RPC 方法名**（不是 HTTP 路由）：`ksyncengine.dll` 只出现 `clouddoc.commit2Server` / `clouddoc.requestRapidUpload` 等 RPC 名；`qingbangong.dll` 的 `KQingAsynUploaderBase::_checkFileVersionConflict` 用 Qt RPC 信号 `rpcComplete(int,int,const QString&)` 调用它。普通 commit 请求体没有已恢复的 `fver`/目标版本前置条件；版本冲突是 **commit 前的前置检查 RPC + fileinfo.fver 比较**。
>
> 所有结论分级：**[保真]**=原生静态或本轮 live；**[推断]**=由调用形状/字符串推断；**[未知]**=本轮未恢复。没有把未验证 HTTP 动词、响应包装或 RPC 入参写成事实。

## 1. 证据范围与方法

| 项 | 值 |
| --- | --- |
| 主二进制 | `C:\Program Files (x86)\Kingsoft\WPS Office\12.1.0.20784\office6\addons\qing\qingbangong.dll`（**注意不在 `office6` 根目录**），PE32，30,448,000 B |
| SHA-256 | `ea6c610fc236d723a8ae273202854cc4d7a52fa9659502bb0e69087e3259343c` |
| 同步引擎 | `office6\addons\ksyncengine\ksyncengine.dll`，1,169,280 B；与上传相关的可读字符串只有 `clouddoc.commit2Server`、`clouddoc.requestRapidUpload`、`fileNameConflict`（说明 ksync 经 Yunkit RPC 进入） |
| 方法 | 自写 Python + `pefile` + `capstone` 反汇编；用 PE Import Table 标注 Qt/`kdownload`/`ksrt` 调用。地址均为 **VA（ImageBase=0x10000000）**；RVA = VA − `0x10000000`（旧文档的 `0x157db10` 等是 RVA） |
| 时间 | 2026-12-21 23:15–23:38（Asia/Singapore）；只读 live 探测 1 次 rapid 路由 |
| 关键符号 | `KQingAsyncPatchUploader`、`KQingAsyncUploaderV2`、`KQingAsynRapidUploader`、`KQingAsyncBlockUploader`、`KQingAsynUploaderBase`、`KPatchAsyncUploader`、`KYunkitCommit2ServerHandler`、`KYunkitRequestRapidUploadHandler` |

**重要限制**：REA 的 Ghidra/IDA provider 在本机未配置，无法生成 C 伪代码；本轮是基于 `QJsonObject::operator[]`、`QJsonValue` 构造/读取调用、字符串引用和 import 标注的**手读汇编**。因此字段名、顺序和 JSON 类型可信度高；复杂逻辑（补丁算法、RPC 入参的全部类型、merge 请求体）仍需后续动态抓包或进一步反编译确认。

---

## 2. `fcsync_update` — 增量/补丁上传入口

### 2.1 请求：`PUT /api/v5/files/upload/fcsync_update`，`application/json`

**[保真]** `KQingAsyncPatchUploader::_requestUpload`（VA 0x1033a600 起）在 0x1033a757 引用 `/api/v5/files/upload/fcsync_update`，0x1033a8bb 与 0x1033a9a3 引用方法常量 `put`，并设 `Content-Type: application/json`。旧文档的 PUT 判断成立。

请求体由 `KQingAsyncPatchUploader::_build...`（函数入口 VA **0x10338430**）构造，按代码插入顺序（每次 `QJsonObject::operator[]` 前的字符串）：

| 顺序 | JSON 字段 | 实际 JSON 类型 | 证据/说明 |
| --- | --- | --- | --- |
| 1 | `file_id` | string | 0x103384a5，`QJsonValue(const char*)` |
| 2 | `group_id` | string | 0x10338528，`QJsonValue(const char*)` |
| 3 | `full_size` | **string**（十进制） | 0x103385b1；由 `QString::number(qulonglong, 10)` 再 `toUtf8`→`QJsonValue(const char*)`。不是 int64 |
| 4 | `mac` | string，可选 | 0x10338636；仅当对象成员 `+0x90` 所指 QString 非空时插入；通常由 `generate_mac` 得到 |
| 5 | `need_file_metadata` | boolean = **true** | 0x10338684 `QJsonValue(bool)`，`push 1`；0x1033868c key |
| 6 | `accept_fcsync_versions` | **string** | 0x103386e8；0x103386e0 `QJsonValue(const QString&)`。代码在 0x103386e8 后由运行时值构造（不是数组）；值来源/分隔符未恢复 |
| 7 | `full_checksums` | **object**（算法→hex） | 0x103388f8；0x103388f0 `QJsonValue(QJsonObject)`；键依次硬编码 `sha1`、`md5`、`sha256`（0x10338739/0x10338758/0x10338778、0x10338948/0x1033897c/0x103389b1）；仅插入已算出的项 |
| 8 | `accept_base_metadata_checksum_types` | **string** | 0x10338a16；由 `QStringList{"sha1","md5","sha256"}` 经 `QtPrivate::QStringList_join`（0x103389f3）逗号连接，再 `QJsonValue(QString)`（0x10338a0e）。典型值 `"sha1,md5,sha256"`；顺序由代码固定 |
| 9 | `unlimited_size` | boolean | 0x10338a88；0x10338a80 `QJsonValue(bool)`；具体取值取决于上传参数/策略（未恢复） |
| 10 | `secure_guid` | string | 0x10338aff |
| 11 | `mb_guid` | string | 0x10338b7c |
| 12 | `mb_info_guid` | string | 0x10338bf9 |

之后 `JsonHelper::convertQJsonToString`（ksolite，0x10338c4e）→ `toUtf8()` 作为 JSON body。

**请求字段修正**：旧 OpenAPI 把 `accept_fcsync_versions`/`accept_base_metadata_checksum_types` 写成 array、把 `full_size` 写成 integer，并把 `full_digest`/`base_digest` 列入请求——都应改。`full_digest`/`base_digest` 是响应字段。

最小请求（保留观测顺序；是否必须所有字段未在服务端验证）：

```json
{
  "file_id": "123456789",
  "group_id": "2438391622",
  "full_size": "1048576",
  "need_file_metadata": true,
  "accept_fcsync_versions": "<runtime value, string>",
  "full_checksums": {"sha1": "…", "md5": "…", "sha256": "…"},
  "accept_base_metadata_checksum_types": "sha1,md5,sha256",
  "unlimited_size": false,
  "secure_guid": "",
  "mb_guid": "",
  "mb_info_guid": ""
}
```

`mac` 仅在本地对象已持有 MAC 时出现。不要把 `full_digest`/`base_digest` 发进请求。

### 2.2 响应：补丁票 + 基线/全文摘要 + 元数据地址

响应解析器位于 VA 0x103392e0–0x1033a1xx（`_parse...`）；它先检查一个对象（错误串 `fcsyncInfo not object.`，0x10339358），从该对象按以下顺序取值。**[未知]** 精确顶层包装键未定：对象来自 `this+0x128`，很可能是响应 `result` 对象（同类接口均用 `result`），但本轮未直接恢复赋值点。以下字段位于该对象内：

| 字段（优先） | 兼容旧名 | 类型 | 代码地址 | 说明 |
| --- | --- | --- | --- | --- |
| `base_metadata_url` | — | string | 0x10339396 | 基线 metadata 下载地址；非空时用 kdownload 下载到 `<local>.metadata`（suffix `.metadata`，0x10339569） |
| `base_metadata_key` | — | string | 0x10339406 | metadata 对象 key |
| `base_metadata_checksums` | — | object | 0x10339692 | 必须非空且包含受支持算法；对 `sha256`/`md5`/`sha1` 依次查找（0x1033971b/0x10339727/0x10339737）；否则报 `base_metadata_checksums is empty.` / `base_metadata_checksums not find support checksum.`（0x103396dd/0x1033982f） |
| `patch_upload_url` | — | string | 0x1033993a | 补丁上传目标 URL（不是 WPS API；是直传/预签名地址） |
| `fcsync_version` | — | string | 0x103399b4 | fcsync 协议/版本号 |
| `full_digest` | `fullFileDigest` | string | 0x10339a19 / 0x10339a6d | 全文摘要；旧名 fallback 兼容 |
| `base_digest` | `baseFileDigest` | string | 0x10339b1f / 0x10339b73 | 基线摘要；旧名 fallback 兼容 |
| `patch_max_size` | `patchMaxSize` | number/string | 0x10339c13 / 0x10339c59 | 补丁大小上限；兼容旧名 |
| 本地生成的路径（非服务端字段） | `baseFileMetadataFilePath`, `newFilePath`, `newFileShmId`, `patchFilePath` | — | 0x10339cf4/0x10339d7a/0x10339e03/0x10339ee8 | 通过 `+ ".metadata"` / `+ ".patch"` 拼装，供 kdownload 与后续 `_doPatchUpload` 使用 |

`suffix` 证据：`0x103398e9` 推 `.patch`，`0x10339569` 推 `.metadata`（与 base_metadata_url 下载路径一起）。这些是**本地缓存文件后缀**，不是 HTTP 字段。

### 2.3 patch 上传阶段（不是 `PUT fcsync_update`，也不是 Content-Range）

**[保真]** `KQingAsyncPatchUploader::_doPatchUpload`（符号串 VA 0x1157f0c0；引用在 VA 0x1033e0xx–0x1033e500）通过 **kdownload.dll 的 `KDownloadTask`** 发上传任务，使用：

- `KDownloadParams::setUrl(patch_upload_url)`（0x1033e1f3）
- `KDownloadParams::setUploadFilePath(patchFilePath)`（0x1033e300）
- 头 `Content-Length` = 本地 `.patch` 文件大小（`QFileInfo::size` → `QString::number(qint64)`，0x1033e203–0x1033e23d）
- 头 `X-Content-MD5`（0x1033e271）
- 头 `X-Asimov-Patch-Base-Parts`，值为十进制数字串（`QString::number(uint)`，0x1033e2b5；很可能是基线分片数/ID，具体语义 **[未知]**）
- 头 `Expect: 100-continue`（0x1033e35c/0x1033e368）
- 服务端响应可能带 `headers` 对象（0x1033e4d1），逐项 `setHeader`（0x1033e49d/0x1033e4bd）；也解析 URL host
- 之后 `KDownloadMgr::createTask`/`KDownloadTask::run` 执行

**更正**：
- 没有找到 `Content-Range`/`Range` 字面量用于 patch 上传（`Content-Length` 明确存在）；把 patch 上传描述成“带 Content-Range 的 HTTP PUT”目前**没有静态证据**。
- `patch_upload_url` 的传输由 kdownload 的 upload task 完成，method 很可能由预签名 URL/任务参数决定（未直接恢复 `KDownloadTask` 内部 HTTP 动词）。**建议第一次实现只支持服务端给出的 URL 直传；不要把 Cookie 附加到该 URL**（与旧文档“对象存储直传不带 Cookie”一致）。
- 算法：`_calculateSha1`、`slot_onDiffFileFinished`、`_doPatchUpload`、`.patch`/`.metadata` 表明客户端计算 full digest、下载 base metadata、生成 patch 文件（可能由 `fcsync_sdk`/`K7Niu...` 库完成），但**具体 delta 算法本轮未恢复**，不要凭字符串猜二进制 diff 格式。

---

## 3. 秒传 `rapidupload` 与 `with_rapid`

### 3.1 `GET /api/v5/files/rapidupload`

**[保真/live]** 2026-12-21 用新会话 Cookie（只读、未创建对象）请求：

```
GET https://drive.wps.cn/api/v5/files/rapidupload?size=12345&md5=000…&sha1=000…&sha256=000…
Cookie: <session>
x-kso-app-name: pc-office
x-kso-app-version: 12.1.0.20784
x-kso-platform-type: pc
```

得到 **HTTP 403**、body `{"result":"fileNotExists","msg":"文件(夹)不存在"}`。同 URL 改 POST + `{}` 返回 HTTP 404 `{"result":"ok"}`。因此 **GET 是有效路由**，假哈希的 miss 表现是 `result=fileNotExists`（HTTP 状态可能为 403，不能只看 200）。

调用方有两条路径：
- `KQingAsyncUploaderV2::_requestFileSupportRapidUpload`（符号串 0x1157fb48；实现在 VA 0x10343700 附近）；
- `KQingAsynRapidUploader::_requestFileSupportRapidUpload`（符号串 0x1157ffa0；实现在 VA 0x10348038 附近）。

两者都构造 query：`size=%1`（0x1034377a）、`&md5=%1`（0x103437f4）、`&sha1=%1`（0x1034385f）、`&sha256=%1`（0x103438ca），并按字节标志选择性追加：`md5` 由 `[this+0xf1]` 且字段非空、`sha1` 由 `[this+0xf0]`、`sha256` 由 `[this+0xf2]`（0x103480fd–0x1034823a）。所以 **query 参数不是全部必填**，取决于策略允许的 checksum 类型和本地是否计算。
- 响应解析 `_parseFileSupportRapidUpload`（V2 在 VA 0x10343298；Asyn 在 ~0x103478b9）：读取 `result` 对象的 `store`（0x103432ea）、`etag`（0x1034336a）、`key`（0x103433e7）。**命中即这三个字段可用**；随后走提交（ksync/异步层看到的是 `clouddoc.commit2Server`，见 §5）。
- miss 的解析分支未逐指令追踪；live 已确认至少会返回 `fileNotExists`。把 `result!=ok` 或错误码 2/4 都当作 miss 进入普通上传更安全（`fileNotExists`=4，见错误表）。

**`with_rapid` 的正确位置**：字符串 `with_rapid`（VA 0x1157fbc4）只被 VA 0x103428b1 引用，属于 `KQingAsyncUploaderV2::_requestUpload`（`PUT /api/v5/files/upload/create_update`）的请求体构造；它**不是** `rapidupload` 的 query。

`create_update` 请求体按代码顺序（VA 0x103424xx–0x103428b1）：
`group_id`、`parent_id`、`name`、`sha1`、`sha256`、`size`、`mac`、`tried_store`（以上为字符串/数字混合；ID、hash、size 均以字符串构造）、`with_rapid`（boolean）。其中 `tried_store` 在 create_update 是 **string**（0x10342830 附近为 QString→QJsonValue，与 block 的数组不同——类型以 0x103428b1 后的 ctor 为准；本轮未逐一列出全部 ctor，建议按旧驱动保持 string 并 live 验证）。

**实现建议**：
1. 先计算 SHA1/SHA256（MD5 仅在政策要求时），对 `GET /api/v5/files/rapidupload` 发查询；
2. 若 `result` 为 object 且 `store`/`etag`/`key` 非空 → 跳过对象上传，直接调用 commit（HTTP `POST /api/v5/files/file`，或原生 RPC `commit2Server`）；
3. 否则走 `PUT /api/v5/files/upload/create_update`，body 加 `with_rapid: true`（以及已有字段）；
4. 不要把 `with_rapid` 加到 rapidupload query；不要把 `md5`/`sha256` 强制加入（策略允许时）。旧 OpenAPI 的 rapid query 应删除 `with_rapid`。

---

## 4. 分块上传、MAC、续传状态

### 4.1 创建分块会话 `POST /api/v5/files/upload/block`

**[保真] 方法与端点**：`KQingAsyncBlockUploader::_requestCreateBlock`（符号串 0x1157d9fc；xref 0x10331ec5/0x10331f9d）引用 `/api/v5/files/upload/block`，方法字面量 `post`（0x10332037/0x103320e9）与 `application/json`。旧 OpenAPI POST 正确。

请求体构造（VA 0x1032eb4d–0x1032efd6，字段出现顺序）：

| 字段 | 实际 JSON 类型 | 证据 |
| --- | --- | --- |
| `file_id` | string | 0x1032eb8b，`QJsonValue(const char*)` |
| `group_id` | string | 0x1032ebf4，`QJsonValue(const char*)` |
| `parent_id` | string | 0x1032ec6d，`QJsonValue(QString)` |
| `name` | string | 0x1032ecdf |
| `hash` | string | 0x1032ed51（应为文件内容 hash，通常 sha1；未在服务端确认） |
| `size` | string | 0x1032eddb（`QJsonValue(const char*)`，即先用 `QString::number` 转字符串） |
| `tried_store` | **array** | 0x1032ef0e；0x1032ef00 `QJsonValue(QJsonArray)`（现有 OpenAPI 写 string，应改 array；元素类型未取） |
| `mac` | string，可选 | 0x1032ef8f；同 fcsync 的 MAC |

现有 OpenAPI 的 block create 只列了 `group_id,parent_id,tried_store`，至少需补 `file_id,name,hash,size,mac`，并把 `tried_store` 改成 array、`group_id`/`parent_id` 改成 string。

**响应/本地状态**：创建响应解析和 `.cache` 状态构造（VA 0x1032f05d–0x1032f40f、0x10332a24–0x10333032）看到字段：
`key, store, upload_id, etag, part_number, part_infos, min_part_size, max_part_size`（`min_part_size` 0x10334135、`max_part_size` 0x1033416c 另在 `_updateCreateBlockToken` 附近）。
`part_infos` 是数组；旧文档已有响应 `upload_id,min_part_size,max_part_size,part_infos` 的候选，可保留，但类型需按实际响应验证。**请求里没有 `upload_id`**。

### 4.2 上传分块 `PUT /api/v5/files/upload/block`

`KQingAsyncBlockUploader::_requestUploadBlock`（xref 0x1033263e/0x103326fb）→ `put`（0x10332795/0x10332847）、`application/json`；构建器 VA 0x1032f430 起：

| 字段 | JSON 类型 | 证据 |
| --- | --- | --- |
| `key` | string | 0x1032f465 |
| `store` | string | 0x1032f4e6 |
| `upload_id` | string | 0x1032f55b |
| `part_number` | number | 0x1032f5d5，`QJsonValue(double)` |
| `md5` | string | 0x1032f63e（分块内容 MD5 hex） |
| `part_size` | number | 0x1032f6ce（分块字节数） |

之后设置 `X-Content-MD5` 请求头（字符串 VA 0x1157f758；0x1033e272 引用；与 `_readBlockAndCalculateMd5` 计算的分块 MD5 配套）。**没有** `etag`、`part_infos` 在 PUT body（旧 OpenAPI 多列了）；它们属于状态/响应。若服务端要求 `etag`，需 live capture 再补；静态 builder 不发送。

### 4.3 合并 `POST /api/v5/files/upload/block/merge`

- `_requestMergeBlock`（xref 0x1033225e）→ `/api/v5/files/upload/block/merge`（0x10332298）→ `post`（0x103323a9）JSON。
- 合并**响应**是直传票据形状：`_parseMergeBlock`（符号串 0x1157d9a4）读 `result` 及 `url`（0x1033078b）、`method`（0x1033080e）、`request`（0x1033087b）、`response`（0x103308d7）；`_parseUploadBlock`（0x10330a59）也是同样四字段。也就是说 block 子操作返回的 `result` 里带嵌套 request/response 票据；**merge 请求体本轮未逐字段恢复**（字符长串只有 `post`/`application/json` 和状态缓存字段）。旧 OpenAPI 的 `upload_id,part_number,infos likely` 只能算假设，需抓包确认。
- 本地 `.cache` 状态结构（构建于 VA 0x10332a24–0x10333032，供断点续传）完整字段为：
  `parts`（数组）、`partSize`、`store`、`taskStore`、`uploadId`、`current`、`mergeEtag`、`storeKey`、`mac`、`fileSha1`、`etags`（数组）。这是**本地续传状态 schema**，不是 HTTP 请求；可用于恢复 `upload_id`、已上传 `etags`、当前分片、mergeEtag 等。旧文档只列出了 `batch_upload_table`；本结构是块级续传的更直接证据。

### 4.4 取消 `DELETE /api/v5/files/upload/block`

`_requestCancelBlock`（xref 0x10331a8c）→ `/api/v5/files/upload/block`，query 拼接 `store=%1`（0x1037dce8 附近）、`&key=%1`、`&upload_id=%1`，方法 `delete`（需在附近的 QString 常量中确认；旧静态分析为 DELETE，保留）。删除块更新 `deleteBlockUpdate` 是另一条状态更新路径。

### 4.5 `POST /api/v5/developer/generate_mac`

- 端点 `/api/v5/developer/generate_mac`（VA 0x1168445c；xref 0x10e5ba67）；调用处构造 JSON：`api_path`（0x10e5bac2/0x10e5bb10，字符串）、`file_id`（0x10e5bb6d）、`group_id`（0x10e5bbb6）、`folder_id`（0x10e5bbf6）、`auth_type`（0x10e5bc3e）；`generateMac`（0x10e5bcbc）为操作名/日志，`application/json`（0x10e5bccc）。方法字面量在此范围未直接显示（旧文档按 POST 推断）。
- 返回 `mac`；同一字符串 `mac` 被 fcsync、block create、create_update 等 builder 插入（0x10338636、0x1032ef8f、0x10342878 等），说明 `generate_mac` 是统一 MAC 签发入口。`api_path` 应填目标上传 API 路径（如 `/api/v5/files/upload/block` 或 `/api/v5/files/upload/fcsync_update`；值来自调用方，未逐分支确认），`auth_type` 取值未恢复。

---

## 5. 冲突检查、`fileVerConflict` 与提交

### 5.1 `checkConflictBeforeCommit2Server` 是 RPC，不是 HTTP 路径

**[保真]** 字符串 `checkConflictBeforeCommit2Server`（VA 0x11584200）只在 `KQingAsynUploaderBase::_checkFileVersionConflict`（VA ≈0x1038d535；方法名串 0x1038d61f、0x11584100）内被引用（0x1038d6d8、0x1038d813）：

- 记录日志：`upload: feature=VersionConflict, taskId=%1, filePath=%2, fileId=%3, detail=check conflict before commit`（0x11584138）。
- 连接 Qt 信号：`rpcComplete(int,int,const QString&)` → `onCheckFileVersionConflict(int,int,const QString&)`（0x1038d6af/0x1038d6b5，`QObject::connect` 0x1038d6bf）。
- 在 0x1038d6d8 以 `fromAscii_helper` 构造方法名（长度 `0x20`=32），随后调用 VA 0x109919d0（封装 Yunkit RPC 的请求派发/信号对象），参数含 `this+0x80` 的上传上下文对象与 `ebx`。**没有 `/api/...` 路径字面量、没有 Qt HTTP header 设置**。
- 备选分支（0x1038d71a 起）新建一个 RPC 结果对象，塞入 `result="ok"`（0x1153d778/0x1153d560）并手工 `rpcComplete(...)`——像本地快速路径/测试兜底。
- `ksyncengine.dll` 仅见 `clouddoc.commit2Server`、`clouddoc.requestRapidUpload`，确认同步引擎把提交/秒传作为 Yunkit RPC 调用；`qingbangong.dll` 注册了 `KYunkitCommit2ServerHandler`、`KYunkitRequestRapidUploadHandler` 等（RTTI/字符串 0x116b2eac、0x116b3310）。**结论**：`checkConflictBeforeCommit2Server` 属于 `yunkitapi/clouddoc` RPC 族，不是可猜测的 HTTP endpoint；外部 Go 驱动目前无法直接调用（除非实现 Yunkit 协议）。

### 5.2 比较逻辑与 `fileVerConflict`

- 日志 `cloudVer=%4, localVer=%5, detail=file version conflict`（0x11584258）表明比较的是云 `fver` 与本地版本；该分支提取 `fileinfo` 对象（0x11551364）中的 `fver`（0x1153e028）。
- 错误名表（0x11582c68/0x11591040）零基索引 `2` 为 `fileVerConflict`；映射串中还出现 `edition_conflict`（0x1161b140，错误展示文本）与 `versionConflict2020`（旧文档；本轮未复核默认值）。`KPatchAsyncUploader::_parseCommit`（VA 0x1033fdxx）对提交响应解析 `fileinfo` 及 `fileid, fver, mtime, fsha, fname, creator{name}, parentid, groupid, user_nickname, parent`（0x10340091–0x103402b0），并在 `fver` 缺失时记录 `kp:fileversion can't be empty!!!`（0x1033ff80）——进一步证明**版本号来自提交响应的 `fileinfo.fver`**。
- 普通 `create_update`/`commit` 请求体（驱动当前字段：`group_id,parent_id,name,sha1,sha256,size` 与 `etag,groupid,key,name,parentid,sha1,size,store,storekey`）的 builder 里**未出现** `fver`/`baseversion`/`expected_etag` 之类的目标版本前置条件。本轮未看到 HTTP 提交带 `fver` 的新字段；`versionConflict2020` 只是配置串，不是字段名。

### 5.3 CloudSync 可执行的冲突处理（不依赖 Yunkit）

1. 上传前读取目标文件的 `fver`（`GET/POST /api/v5/files/{id}/metadata` 的 `fver`，或上传路径返回的 `fileinfo.fver`）；保存为 `baseFver`。
2. 上传对象到存储并准备 commit 前，再取一次目标 `fver`；若 `fver != baseFver`，**先不 commit**，返回可重试的冲突错误（映射 `fileVerConflict` / 本地“版本冲突”文案）。
3. 若仍调用现有 `POST /api/v5/files/file` commit，不要把 `fver` 作为未经验证的字段发送（静态 builder 无；服务端可能忽略或报参数错）。可选实验：若 live 证明把 `fver` 放 commit body 有前置条件效果，再加；否则用“预检 + 冲突失败”保证不静默覆盖。
4. 不能从 ksync 的 RPC 拿 `checkConflictBeforeCommit2Server` 的完整参数形状；不要假设 HTTP 路径 `/api/v5/files/upload/checkConflict...`。如需完整原生冲突 UI/RPC，需要另做 Yunkit RPC 协议或抓包；本轮未做。

---

## 6. Live 探测记录（只读）

| 时间 | 请求 | 结果 |
| --- | --- | --- |
| 2026-12-21 23:34 | `GET https://drive.wps.cn/api/v5/files/rapidupload?size=12345&md5=<32×0>&sha1=<40×0>&sha256=<64×0>` + 新会话 `Cookie` + `x-kso-app-name: pc-office` 等 WPS 客户端头 | **HTTP 403** `{"result":"fileNotExists","msg":"文件(夹)不存在"}`。说明 GET 路由存在、假哈希按 miss (`fileNotExists`) 返回；HTTP 状态非 200 是正常业务 miss |
| 同上 | 同 query 改 `POST` + `Content-Type: application/json`、body `{}` | **HTTP 404** `{"result":"ok"}`。不是 rapid 的正常命中入口；支持使用 GET |
| 2026-12-21 23:47 | 用已有 4,510,618B PDF 的 `size/md5/sha1/sha256` GET `rapidupload` | **HTTP 200 命中**：`{"etag":"<MD5>","key":"<SHA1>","result":"ok","store":"obscn"}`；MD5 与文件 etag 一致、key 与 SHA1 一致 |
| 同上 | 临时文件夹中 `PUT create_update`（含 `with_rapid:true` 的 body）→ 用 rapid 三字段直接 `POST /api/v5/files/file` commit | create_update 返回普通上传票据（`rapid_upload_checksums:["md5","sha1","sha256"]`）；直接 commit 200 返回完整 fileinfo（新 ID、fver1、fsize/fsha 匹配）；列表可见该文件。随后 batch/delete 清理测试文件夹 |
| 2026-12-21 23:53 | CloudSync release/debug 代码按上述流程集成后，用新文件夹和已有 PDF 副本执行真实 `wps --once` | **PASS**：日志 `ACTIVITY uploaded rapid-copy.pdf size=4510618`；远端列出一个新 file ID、fver1、fsize4510618、fsha `<PDF SHA1>`；测试文件夹已清理 |
| 2026-12-22 00:13 | CloudSync 更新路径实现上传前/commit 前 metadata `fver/fsize/fsha` 复核（未改变协议） | 主/mock/Cloud Files 回归通过；非服务端原子条件提交，RPC 入参仍未恢复 |
| 2026-12-22 00:16 | 临时文件夹 `POST /api/v5/files/upload/block`，`file_id:"0", group_id, parent_id, name, hash, size, tried_store:[]`；4B 与 8MiB 明文负载 | 均 HTTP403 `BelowMultipartUploadMinSize`（`低于分块上传文件大小最低限制`）；证明 block create 请求体被接受且服务端有最小大小门槛；需更大文件/正确阈值继续 live。临时文件夹已清理 |
| 2026-12-22 00:28 | 已有 PDF fcsync 探测：`PUT /api/v5/files/upload/fcsync_update`，上述 builder 字段但 `accept_fcsync_versions`/`secure_guid`/`mb_guid`/`mb_info_guid` 为空 | HTTP400 `InvalidArgument: value of required argument can't not be empty`；说明至少这些参数服务端要求非空 |
| 同上 | 填 `accept_fcsync_versions:"1"|"2"|"1,2"`、三个 guid 为32位十六进制、`unlimited_size:false` | `"1.0"`/`"v1"` → HTTP400 `invalid int: AcceptFcsyncVersions`；`"1"`/`"2"`/`"1,2"` → HTTP403 `NotSupportFcsyncUpload: 文件不支持增量上传操作`（该 PDF 内容/类型不支持 fcsync，非路由/参数错误）。未提交/修改远端文件 |
| 2026-12-22 01:00 | 新建最小 `.docx`（ZIP/OpenXML，通过 CloudSync 普通上传，fver1/875B），修改本地内容后用相同 fcsync 请求探测 | 三种 `accept_fcsync_versions` 仍 HTTP403 `NotSupportFcsyncUpload`。说明 fcsync 不是对所有 Office 文件默认启用；可能需要原生客户端创建的文件元数据/策略开关或受支持服务端类型。未获得补丁票，不能继续 live patch 阶段；测试目录已清理 |
| 2026-12-22 01:17 | 对真实 WPS 既有演示文稿 `苏武.pptx`（id410587359817，80,567,611B，已下载且 SHA1 与远端 fsha 一致）用当前 full_checksums+accept_fcsync_versions=1 再试 fcsync_update | 仍 HTTP403 `NotSupportFcsyncUpload`；三种已测文件（现有 PDF、CloudSync 上传 docx、真实 WPS pptx）均未获补丁票。推测该账号/版本服务端未开 fcsync 灰度，或需原生上传会话/策略参数；需要能触发 fcsync 的客户端抓包继续。未改动远端文件 |
| 2026-12-22 00:30 | 分块上传（block）全链路 live | 见 [10-block-multipart-live-protocol.md](10-block-multipart-live-protocol.md) 与 CloudSync 实现；20MiB 上传通过 |
| 未做 | `fcsync_update` live、block live、冲突强触发 | 本轮未执行，避免在未验证请求体/响应形状时创建远端上传会话；所有字段为 native-static |

安全：Cookie 仅从 `D:\Users\azusa\AppData\Local\Temp\cloudsync-wps-login3\session_cookie.txt` 读取到进程内，未打印；探测只发送 GET/无副作用 POST，未创建/修改远端对象。

---

## 7. 对现有 OpenAPI 的字段级勘误

以下针对 `docs/openapi/wps-native-openapi.yaml` 第 4024–4330 行（文件未修改）：

### 7.1 `fcsync_update`

| 现有 | 应改为 | 置信度 |
| --- | --- | --- |
| request `full_size: integer(int64)` | `type: string`，十进制 | **native-static**（`QString::number`→`QJsonValue(const char*)`） |
| request `accept_fcsync_versions: array<string>` | `type: string`（运行时串；分隔符未知） | **native-static** |
| request `accept_base_metadata_checksum_types: array<string>` | `type: string`（逗号连接；`sha1,md5,sha256`） | **native-static**（join + QJsonValue(QString)） |
| request `full_digest`, `base_digest` | 从 request 移除；放入 response | **native-static** |
| 缺少 `file_id`, `group_id`, `mac`, `unlimited_size`, `secure_guid`, `mb_guid`, `mb_info_guid` | 补上；`file_id`,`group_id`,`*_guid` string，`unlimited_size` boolean，`mac` optional string | **native-static** |
| response 只写 `NativeFreeformResponse` / 文字描述 | 补显式字段：`patch_upload_url` string, `fcsync_version` string, `full_digest`|`fullFileDigest`, `base_digest`|`baseFileDigest`, `patch_max_size`|`patchMaxSize`, `base_metadata_url`, `base_metadata_key`, `base_metadata_checksums` object | **native-static**（包装对象键 `result` vs `fcsyncInfo` 仍属 **[未知]**，先按 `result` 写并在 `x-caveats` 注明） |
| `x-evidence` 只列 0x157db10/0x157f110 | 增加：builder VA 0x10338430–0x10338c70；parser VA 0x103392e0–0x1033a1xx；`_doPatchUpload` kdownload 调用 0x1033e1f3–0x1033e4bd；headers `X-Content-MD5`,`X-Asimov-Patch-Base-Parts`,`Expect: 100-continue` | — |

### 7.2 `rapidupload` / `create_update`

| 现有 | 应改为 | 置信度 |
| --- | --- | --- |
| rapid `GET` 为“inferred by sync-api” | **GET 已 live 验证路由**（403 `fileNotExists`）；`x-runtime-validation: live-miss-verified (2026-12-21)` | **verified(live)** |
| rapid query `with_rapid` | 从 rapid 参数删除，移到 `PUT /api/v5/files/upload/create_update` 请求体，`type: boolean` | **native-static**（`with_rapid` 唯一 xref 在 create_update builder 0x103428b1） |
| rapid query 参数全列 `required:false` | 保持 optional；补说明：`size` 总发；`md5`/`sha1`/`sha256` 按策略与本地可用性条件追加（标志 `+0xf0/f1/f2`） | **native-static** |
| rapid response 仅 freeform | 补 `result` 对象：`store:string`, `etag:string`, `key:string`；命中三字段；miss 可 `result=fileNotExists`（HTTP 可能 403） | **native-static** + **live(miss)** |
| create_update 请求体未列 `with_rapid` | 加 `with_rapid:boolean`；并确保字段序列按 `group_id,parent_id,name,sha1,sha256,size,mac,tried_store,with_rapid`（`mac`,`tried_store` 可缺省） | **native-static** |

### 7.3 `block`

| 现有 | 应改为 | 置信度 |
| --- | --- | --- |
| create `group_id:integer`, `parent_id:integer`, `tried_store:string` | `group_id:string`, `parent_id:string`, `tried_store: array<string>`（元素类型未取） | **native-static**（0x1032ecd6–0x1032ef17） |
| create 仅 3 字段 | 补 `file_id:string, name:string, hash:string, size:string, mac?:string`（按 0x1032eb8b–0x1032ef8f） | **native-static** |
| part body 有 `etag`, `part_infos` | 移除；实际 `key,store,upload_id,part_number(number),md5,part_size(number)`；`X-Content-MD5` header 保留 | **native-static**（0x1032f465–0x1032f6ce；PUT 方法 0x10332795） |
| delete query `store,key,upload_id` | 保留（原生 `_requestCancelBlock` 拼 `store=%1&key=%1&upload_id=%1`） | **native-static** |
| merge body `GenericCandidateRequest` | 标记为 **[未知]**：响应读取 `result{url,method,request,response}`；请求字段未恢复，建议 live capture 后再写 schema | **native-static（仅响应）** |
| 缺生成 MAC / 续传状态 | 另加 `POST /api/v5/developer/generate_mac`，body `{api_path,file_id,group_id,folder_id,auth_type}`；文档记录 `.cache` 状态 `parts,partSize,store,taskStore,uploadId,current,mergeEtag,storeKey,mac,fileSha1,etags`（非 HTTP schema） | **native-static** |

### 7.4 冲突/commit

| 现有 | 应改为 | 置信度 |
| --- | --- | --- |
| `checkConflictBeforeCommit2Server` 只写“yunkitapi clouddoc.* RPC; not verified as HTTP” | 加强为：**确定是 Yunkit RPC 方法名**，由 `KQingAsynUploaderBase::_checkFileVersionConflict` 通过 RPC 派发（VA 0x1038d6d8/0x109919d0）；信号 `rpcComplete(int,int,const QString&)`；不是 HTTP 路径；`ksyncengine.dll` 仅见 `clouddoc.commit2Server`/`clouddoc.requestRapidUpload` | **native-static** |
| 普通 commit 是否带 fver 未知 | **未在 create_update/commit builder 找到 fver**；冲突预检比较 `fileinfo.fver`（云）与 localVer；`KPatchAsyncUploader::_parseCommit` 强制响应含 `fileinfo.fver`（否则日志 `kp:fileversion can't be empty!!!`） | **native-static（builder 范围）**；服务端是否接受额外 `fver` 未知 |
| commit 响应仅 freeform | 补响应 `fileinfo` 字段：`fileid, fver, mtime, fsha, fname, creator{name}, parentid, groupid, user_nickname, parent`（旧文档已有部分 FileInfo；确认 commit 解析路径使用这些） | **native-static**（0x10340091–0x103402b0） |

---

## 8. CloudSync 实现优先级与安全落地顺序

**P0（低风险、立即收益）**
1. **rapidupload 改为 GET + 修正 with_rapid 位置**：在 `create_update` 前置 `GET /api/v5/files/rapidupload?size=…[&md5=…][&sha1=…][&sha256=…]`；仅当 HTTP 200 且 `result` 对象含非空 `store/etag/key` 时走 commit 命中；`fileNotExists` 等 4xx 业务响应视为 miss，进入普通上传。`create_update` body 可加 `with_rapid: true` 做 A/B；失败时保持旧行为。
2. **冲突前置检查**：上传前/commit 前各取一次目标 `fver`；若变化则返回冲突（fileVerConflict 语义），不提交。不要向 commit 请求乱加未证明的 `fver` 字段。
3. **commit 响应解析**：读取 `fileinfo.fver/fsha`（若可获取），与现有顶层/旧字段兼容；将 `fver` 持久化以支持 P0.2 和后续条件提交。

**P1（分块续传）**
4. 用 §4.1/4.2 新 schema 重写 block create/part：create 增 `file_id,name,hash,size,mac`，`tried_store` 用 JSON array，`group_id/parent_id` 用 string；part PUT 删 `etag/part_infos`，加 `md5` 并设 `X-Content-MD5`。
5. 本地持久化 §4.3 的 `.cache` 状态（`parts,partSize,store,taskStore,uploadId,current,mergeEtag,storeKey,mac,fileSha1,etags`），实现按 `upload_id` + 已完成 `etags` 续传；merge 请求先抓包/逐字段恢复再启用，别猜 body。
6. `generate_mac` 作为 `mac` 字段供应者；若服务端未强制 MAC，可先保留空/省略（builder 中 `mac` 可选）。

**P2（fcsync 增量补丁，高复杂度）**
7. 仅在完成一次真实抓包后实现：`PUT fcsync_update` 请求按 §2.1 修正；解析 `patch_upload_url/fcsync_version/full_digest/base_digest/patch_max_size/base_metadata_url/base_metadata_key/base_metadata_checksums`；下载 `base_metadata_url` 到 `.metadata`，生成 `.patch`，用 kdownload 风格直传（Content-Length/X-Content-MD5/X-Asimov-Patch-Base-Parts/Expect:100-continue，不加 Cookie），再按原生提交流程提交。先支持“服务端给出 patch_upload_url 的单文件直传”，不要假设 Content-Range，也不要猜 delta 算法。
8. 若服务端对 `fcsync_update` 返回普通上传票据（无 patch_upload_url），按旧 `create_update`/`uploadUrl` 兼容逻辑 fallback；否则回退普通上传。

**不建议**
- 不要把 `checkConflictBeforeCommit2Server` 伪装成 HTTP endpoint；它只在 Yunkit RPC 层可见。
- 不要在 `rapidupload` 发 POST（实测 404 `{"result":"ok"}`）、不要把 `with_rapid` 放 query、不要给 `fcsync_update` 请求发 `full_digest`/`base_digest` 或把 `full_size` 发成数字。
- 不要把 `accept_fcsync_versions`/`accept_base_metadata_checksum_types` 发成 JSON 数组。

---

## 9. 关键地址/证据索引

| 主题 | qingbangong VA（RVA） | 证据 |
| --- | --- | --- |
| fcsync request builder | 0x10338430–0x10338c70（0x1578430…） | `QJsonObject` keys/values；`put` at 0x1033a8bb/0x1033a9a3；endpoint 0x1033a757 |
| fcsync response parser | 0x103392e0–0x1033a1xx | `patch_upload_url` 0x1033993a, `fcsync_version` 0x103399b4, `full_digest` 0x10339a19, `fullFileDigest` 0x10339a6d, `base_digest` 0x10339b1f, `baseFileDigest` 0x10339b73, `patch_max_size` 0x10339c13, `patchMaxSize` 0x10339c59, `base_metadata_url` 0x10339396, `base_metadata_key` 0x10339406, `base_metadata_checksums` 0x10339692 |
| patch upload (kdownload) | 0x1033e1c0–0x1033e4bd | setUrl/setUploadFilePath/`Content-Length`/`X-Content-MD5`/`X-Asimov-Patch-Base-Parts`/`Expect:100-continue`/`headers` |
| rapid builder/parser | 0x10342500–0x10343a51（V2）；0x10347700–0x10348360（Asyn） | query strings 0x1034377a/0x103437f4/0x1034385f/0x103438ca；parser `store` 0x103432ea/`etag` 0x1034336a/`key` 0x103433e7；`with_rapid` 0x103428b1 |
| rapid live | `GET https://drive.wps.cn/api/v5/files/rapidupload?...` | 2026-12-21 HTTP 403 `{"result":"fileNotExists","msg":"文件(夹)不存在"}`；POST HTTP 404 `{"result":"ok"}` |
| block create | 0x1032eb4d–0x1032efd6；`_requestCreateBlock` 0x10331ec5 | fields order in §4.1；`tried_store` QJsonArray at 0x1032ef00 |
| block part | 0x1032f400–0x1032f840；`_requestUploadBlock` 0x1033263e | `key,store,upload_id,part_number,md5,part_size`；PUT 0x10332795 |
| block merge/parse | `_requestMergeBlock` 0x1033225e；`_parseMergeBlock` 0x1033073a；`_parseUploadBlock` 0x10330a59 | `result{url,method,request,response}`；merge request 未恢复 |
| block cache state | 0x10332a24–0x10333032 | `parts,partSize,store,taskStore,uploadId,current,mergeEtag,storeKey,mac,fileSha1,etags` |
| generate_mac | 0x10e5ba66–0x10e5bccc | `/api/v5/developer/generate_mac`；`api_path,file_id,group_id,folder_id,auth_type`；`generateMac`；`application/json` |
| conflict RPC | 0x1038d535–0x1038d860；`_checkFileVersionConflict` | `checkConflictBeforeCommit2Server` 0x1038d6d8/0x1038d813；`rpcComplete`/`onCheckFileVersionConflict`；`fileinfo`/`fver`；`fileVerConflict` 表 index 2 |
| commit RPC/parse | 0x10e544d4/0x10e544f0；`KPatchAsyncUploader::_parseCommit` 0x1033fdxx–0x10340300 | `fileinfo{fileid,fver,mtime,fsha,fname,creator{name},parentid,groupid,user_nickname,parent}`；缺 fver 日志 0x1033ff80 |
| ksyncengine RPC | ksyncengine.dll 字符串 | `clouddoc.commit2Server`, `clouddoc.requestRapidUpload`, `fileNameConflict` |

### 9.1 仍然未知 / 需要动态验证

- fcsync 响应包装键（`result` vs `fcsyncInfo`/`fcsync_info`）；`accept_fcsync_versions` 运行时值/分隔符；`unlimited_size` 取值逻辑。
- fcsync delta 算法与 `.patch`/`.metadata` 二进制格式；`X-Asimov-Patch-Base-Parts` 的数值语义；kdownload upload task 的实际 HTTP 动词及是否分片。
- rapid 命中时响应完整形状（是否含 `etag`/`key` 大小写变体、`result` 是否直接是 object）；`store/etag/key` 组合缺失时的行为。
- block merge 请求体；`part_infos` 元素结构；block create 完整响应包装；`auth_type` 枚举；`api_path` 取值。
- `checkConflictBeforeCommit2Server` 的 RPC 入参字段/类型（`this+0x80` 对象内容）；RPC 返回码与 `fileVerConflict` 的精确映射；commit 请求是否在特定版本出现 `fver`。
- HTTP commit `/api/v5/files/file` 与 RPC `clouddoc.commit2Server` 的精确映射（同服务端语义，但字段是否完全一致未本轮验证）。

> 以上未知均按未知处理；不要将推断字段写成 `verified`。建议下一轮以新 Cookie 做一次受控 `create_update`/`block create` 抓包，至少确认 `with_rapid` 响应和 block 完整响应，再决定是否实现 P1/P2。
