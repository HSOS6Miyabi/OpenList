# 12. WPS 原生云缩略图与云文件属性（逆向 + 实测）

日期：2026-12-22。目标：确认 WPS 原生客户端用于 Cloud Filter 占位符的「云缩略图」和可无下载取得的「云属性」到底走什么接口，并用真实会话验证；本次只更新研究文档与 CloudSync/SDK，不修改 OpenList 驱动代码。

## 结论

- **云缩略图存在，接口是 `GET /api/v5/files/pic/thumbnail?fileids=<id>[,<id>…]&max_edge=<n>`**。它是 `files_thumbnail_url` / `failed` 的批处理 JSON 接口：成功项给出短时签名图片 URL（实测 `https://hwc-bj.ag.kdocs.cn/api/thumbnail/...`、`https://ksc-bj.ag.kdocs.cn/...`），无 Cookie 取回为缩放后的 JPEG；不支持的文件在 `failed.<id>` 中给出 `result:"thumbnailNotSupported"`。**参数必须用 `fileids`（复数）和 `max_edge`**；OpenAPI 里现有的 `file_id` / `width` / `height` 候选写法实测返回 403 `InvalidArgument`。
- **没有独立的「云属性 / EXIF / 原图尺寸」HTTP 接口**。可无下载获取的云属性来自 `GET /api/v5/files/{file_id}/metadata?include=group&review=true&with_link=true`：`fileinfo`（文件 ID、父 ID、名称、大小、物理大小、SHA-1、类型、fver、ctime/mtime、所有者昵称、分享 link）、`file_acl`、`user_acl`、`groupinfo`、`file_zone`（vendor/region/bucket）。`include=group,exif|image|all`、`with_exif=true` 实测均不增加字段；图片格式/尺寸只能从缩略图字节头解析。
- **原生同步客户端如何使用**：Windows SyncRootManager 的 `WPSCloudProvider!…` 注册 `ThumbnailProvider={BD0EE609-3E41-4DA5-993F-4CA96C0B08F4}`（`WpsDriveThumbnailProvider`，`office6\qingnse64.dll`）；`ksyncengine.dll` 有 `enableCfApiSyncFolderThumbnail` / `enableDriveThumbnail` / `clouddoc.getThumbnailV5`；`qingbangong.dll` 的 `getThumbnailV5` 拼接 `/api/v5/files/pic/thumbnail` + `&fileids=%1&max_edge=%1`。`KFileThumbnailStorage` 的本地 SQLite 表 `file_thumbnail_table` 缓存 `format,width,height,version,state,extendInfo`，属于本机缓存记账，不是服务端云属性。
- 旧的两个候选路径在本账号**不是可用缩略图来源**：`/api/v3/groups/{g}/files/{f}/thumbnail[?redirect=false&w=…&h=…]` 对 JPEG/PPTX/PDF/POF 全返回 403 `thumbnailNotSupported`；`/api/v1/thumbnail/{file_id}` 返回 405。`/api/v5/files/pic/thumbnail` 是唯一实测能返回图片的接口。

## 静态证据（WPS Office 12.1.0.20784）

| 位置 | 观察到的事实 |
| --- | --- |
| `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Explorer\SyncRootManager\WPSCloudProvider!S-1-5-21-…` | `Provider=WPSCloudProvider`、`ThumbnailProvider={BD0EE609-3E41-4DA5-993F-4CA96C0B08F4}`、`Flags=2`。 |
| `HKLM\SOFTWARE\Classes\CLSID\{BD0EE609-3E41-4DA5-993F-4CA96C0B08F4}` | `WpsDriveThumbnailProvider Class`，`InProcServer32 = C:\Program Files (x86)\Kingsoft\WPS Office\12.1.0.20784\office6\qingnse64.dll`；`qingnse64.dll` 含 `KThumbnailProvider`、`IThumbnailProvider`、`getFileThumbnail`、`getFileThumbnailForWpsDrive`。 |
| `office6\addons\qing\qingbangong.dll`（30,448,000 字节）字符串文件偏移 | `23605388` `/api/v3/groups/%1/files/%2/thumbnail`、`23605428` `redirect=false`、`23605444` `&w=%1`、`23605460` `/api/v5/files/pic/thumbnail`、`23605488` `&fileids=%1`、`23605500` `&max_edge=%1`；另有 `getThumbnailV5`、`GetThumbnailCompleteHandlerV5`、`files_thumbnail_url`、`thumbnailNotSupported`、`thumbnial_url`（原生拼写）。 |
| `office6\addons\ksyncengine\ksyncengine.dll`（1,169,280 字节）字符串文件偏移 | `874328` `enableDriveThumbnail`、`874352` `ThumbnailProvider`、`886336` `enableCfApiSyncFolderThumbnail`、`894236` `clouddoc.getBatchImageFileThumbnailUrl`、`895152` `clouddoc.getThumbnail`、`896008` `clouddoc.getThumbnailV5`。 |
| `qingbangong.dll` 字符串 | `KFileThumbnailStorage` 表结构：`uid, groupId, id, format, width, height, version, state, extendInfo`（`file_thumbnail_table`）；`format/width/height/version/state` 是原生本地缓存列，HTTP 响应不返回它们。 |
| `qingbangong.dll` 元数据参数 | `include=group`、`review=true`、`with_link=true` 与 `/api/v5/files/%1/metadata` 相邻（偏移 2360xxxx 区域）；无 `exif` 字符串。 |

说明：上述偏移是文件内 ASCII 字符串偏移，不是经过绑定验证的 VA；用于复核时可用任意字符串扫描工具在同版本文件定位。

## Live 实测（2026-12-22，真实 WPS Cookie，只读；未打印 Cookie/完整签名 URL）

测试文件：`group 2522670793`（我的企业文档）下的 `IMG_6283.JPG`，`file_id=512339766031`，`fsize=2315841`，`fsha=8e15ea6a9694527ccbe024a3338b09636a094f9f`。测试还用了 PPTX `410587359817`、PDF `396485263338`、POF `396684638777`（均在 group `2438391622` / `2438412517` 可访问目录）。

| 请求 | 观察结果 |
| --- | --- |
| `GET /api/v5/files/pic/thumbnail?fileids=512339766031&max_edge=256` | **200** `{"failed":{},"files_thumbnail_url":{"512339766031":"https://hwc-bj.ag.kdocs.cn/api/thumbnail/3_…/compatible?x-image-process=image/resize,m_lfit,h_256,w_256&AccessKeyId=…&Expires=…&Signature=…"},"result":"ok"}`；不带 Cookie 取该 URL → **200** `content-type: image/jpeg`，**40,018 字节**，解码宽高 **256×192**，魔数 `FF D8 FF E1`。 |
| 同上 `max_edge=64` | 签名 URL 带 `image/resize,h_64,w_64,m_lfit`；无 Cookie 取回 **31,083 字节** JPEG，**64×48**。 |
| 同上 `fileids=512339766031,512339765942,410587359817&max_edge=64` | 两个 JPG 均进入 `files_thumbnail_url`（其中一张在 `ksc-bj.ag.kdocs.cn`）；PPTX 进入 `failed.410587359817 = {"result":"thumbnailNotSupported","msg":"此文件不支持缩略图"}`；顶层 `result:"ok"`。 |
| 同上 `file_id=…&width=256&height=256`（旧候选名） | **403** `{"result":"InvalidArgument","msg":"请求参数错误"}`。 |
| `GET /api/v3/groups/2438391622/files/410587359817/thumbnail[?redirect=false&w=256&h=256]` | **403** `thumbnailNotSupported`（PPTX）。 |
| `GET /api/v3/groups/2522670793/files/512339766031/thumbnail[?redirect=false&w=256&h=256]` | 对 JPEG 也是 **403** `thumbnailNotSupported`。 |
| `GET /api/v1/thumbnail/512339766031` | **405**，空 body。 |
| `GET /api/v5/files/512339766031/metadata?include=group&review=true&with_link=true` | **200**；`fileinfo` 键：`fileid,groupid,parentid,fname,fsize,physical_size,fsha,ftype,fver,ctime,mtime,user_nickname,link_id,link_url`；`groupinfo={groupid:2522670793,name:"我的企业文档",type:"corpspecial",ctime,mtime,corpid:619603640}`；`file_zone={bucket:"wps-file",region:"beijing",vendor:"obscn"}`；`file_acl={"modify":"1"}`；`user_acl={comment:1,copy:1,copycontent:1,delete:1,download:1,history:1,manage_link:1,manage_perm:1,move:1,new_empty:1,print:1,read:1,rename:1,saveas:1,secret:0,share:1,update:1,upload:1}`；`result:"ok"`。 |
| metadata 换 `include=group,exif` / `include=group,image` / `include=all` / `with_exif=true` | 均 200，顶层键和 `fileinfo` 键与上相同（无 EXIF/尺寸）。 |

注意：
- `file_acl` / `user_acl` 的值可能是数字 `0/1`，也可能是字符串 `"0"/"1"`（真实响应里 `file_acl.modify` 是字符串 `"1"`，`user_acl.*` 是数字）；集成时需归一化。
- `failed.<id>` 的 `result` 是「已请求但此文件不支持」的权威信号；顶层仍是 `result:"ok"`。不存在「没有缩略图」与「服务端失败」的 HTTP 状态区分，两种情况都应视为可回退的云端失败。
- 签名 URL 自带 `Expires` / `Signature` / `AccessKeyId`，不要持久化或写入文档；它是短时地址。

## 可直接复现的只读请求形状

Cookie 会话与现有驱动一致（`drive.wps.cn`，`Cookie: wps_sid=…; kso_sid=…`，UA 使用桌面 Chrome UA）。以下不含 Cookie 值：

```http
GET /api/v5/files/pic/thumbnail?fileids=512339766031&max_edge=64 HTTP/1.1
Host: drive.wps.cn
Cookie: <session>
User-Agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36
Accept: application/json
```

成功响应：

```json
{
  "failed": {},
  "files_thumbnail_url": { "512339766031": "https://hwc-bj.ag.kdocs.cn/api/thumbnail/3_<opaque>/compatible?x-image-process=image/resize,m_lfit,h_64,w_64&AccessKeyId=<...>&Expires=<unix>&Signature=<...>" },
  "result": "ok"
}
```

```http
GET /api/v5/files/512339766031/metadata?include=group&review=true&with_link=true HTTP/1.1
Host: drive.wps.cn
Cookie: <session>
```

签名缩略图 URL 的 GET **不要带 Cookie**（实测仅 UA 即返回图片）；返回 `Content-Type: image/jpeg`，并带标准 EXIF APP1 标记（`FF D8 FF E1 …Exif`），但元数据接口不解析 EXIF。

## OpenAPI 候选纠正

`openapi/build_spec.py` 里目前是（`native-static` 候选）：

- `/api/v5/files/pic/thumbnail`：`file_id` + `width` + `height` → **实测应为** `fileids`（可逗号分隔多个）+ `max_edge`；响应为 `{failed, files_thumbnail_url, result}` JSON，不是直接图片。
- `/api/v3/groups/{group_id}/files/{file_id}/thumbnail`：`redirect=false&w=&h=` 是 qingbangong 旧 handler 的静态形状，但本账号对 JPEG/PPTX/PDF/POF 均 `thumbnailNotSupported`；不能作为通用缩略图端点（文档/服务端灰度可能不同，未验证）。
- `/api/v1/thumbnail/{file_id}`：本账号 405；保留为 legacy 候选。
- `/api/v5/files/{file_id}/metadata`：`include=group`、`review=true`、`with_link=true` 实测有效，返回形状见上；与旧候选一致，无 EXIF。

本轮只改研究文档，未改 `build_spec.py`/OpenAPI 生成物（由后续整合者决定是否把 v5 缩略图参数与响应 schema 标为 `verified-live`）。

## CloudSync / SDK 落地（同轮实现，供驱动复用协议）

- Rust SDK：`CloudSync/sdk/rust/src/cloud_media.rs` 提供 `WpsClient::cloud_thumbnail(file_id, max_edge)`、`cloud_thumbnail_url`、`cloud_properties(group_id, file_id)`；`CloudMedia`、`CloudThumbnail`、`CloudFileProperties`（typed + `attributes: BTreeMap<String,String>`）、`ThumbnailPolicy`。安全：签名 URL 仅 HTTPS + 主机白名单（默认 `*.kdocs.cn`/`*.wps.cn`/`*.wpscdn.cn`）、拒绝重定向、签名 URL 不发送 WPS Cookie、4 MiB 上限、JPEG/PNG/GIF/WebP magic 与尺寸上限（单边 ≤4096、≤8MP、≤2×max_edge）。
- CloudSync HTTP：`/v1/thumbnail` 新增可选 `max_edge` 与 `thumbnail_policy=local|cloud|cloud_first|local_first`（`cloud` 为 `cloud_first` 别名；`cloud_thumbnail_preferred` 布尔简写）。`cloud_first`：云端失败（`thumbnailNotSupported`、网络/鉴权/非法字节/尺寸等）自动回退本地 DocumentIndexer；`local_first`：本地不可用（加密/压缩或在线占位符）再试云端；`local`：不发云请求；响应头 `x-cloudsync-thumbnail-source: cloud|local`。`GET /v1/wps/properties?path=…&modified=…&size=…[&hash=…]` 返回 typed 云属性（不下载内容）。启用：`server` 命令设 `CLOUDSYNC_WPS_STORAGE=<WPS storage JSON>`（与 `wps --state` 同一 state 目录，读取 `wps-sync.db` 的 `wps_base` 做路径→`(group_id,file_id)` 校验映射）。
- 本地映射要求条目与基线一致（下载文件 `baseline.hash/size == entry.hash/size`，干净占位符匹配 `WpsIdentity::synthetic_hash`）；本地未同步修改的文件回退本地，不展示旧云端版本。

## 边界与未决

- **未植入 OpenList 驱动**：本次仅文档 + CloudSync/SDK；OpenList 的 `drivers/wps` 尚无缩略图/属性接口或 `thumb_url` 爆炸图支持。
- **加密/压缩对象**：启用 CloudSync transform 后 WPS 云端存的是 gzip/crypt 对象，原生缩略图服务对这类内容的响应**未做真实账号 live 验证**（预计可能 `thumbnailNotSupported`）；CloudSync 在 `cloud_first` 会自动回退本地，`local_first` 在本地不可用后回退云端。详见 CloudSync `docs/wps-sync.md`。
- **无 EXIF/原图尺寸**：`CloudFileProperties` 只覆盖 metadata/ACL/zone/share；缩略图宽高是缩略图字节解析的尺寸。原生本地 `file_thumbnail_table` 的缓存字段未通过 HTTP 暴露。
- `files_thumbnail_url` 的签名字段/过期时间不保证跨请求固定；每次调用都应重新获取。签名 URL 主机可能使用不同 CDN 子域（已见 `hwc-bj.ag.kdocs.cn`、`ksc-bj.ag.kdocs.cn`），消费方应按 `*.kdocs.cn` 后缀白名单而不是固定子域。
- 云属性接口是否对旧版/共享/外链文件返回相同字段未穷举；`file_acl` 在样本中只有 `modify`，完整权限请看 `user_acl`。`/api/v3/groups/.../thumbnail` 在其它租户或文档类型上是否可用未知。
