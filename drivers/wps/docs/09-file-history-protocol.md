# 09. WPS 文件历史版本协议（逆向 + 实测）

日期：2026-12-21/22。目标：确认上游 WPS 是否提供文件历史版本 API，并集成到 CloudSync。

## 结论

有。WPS 原生云文件接口提供历史版本列表、单版本详情、历史版本签名下载和恢复四个接口；经新会话真实 WPS 文件实测全部可用。CloudSync 已集成 `wps-history` CLI（列出、下载校验、恢复）。

## 接口与实测

所有请求使用 Cookie 会话，作用于 `https://drive.wps.cn`（也可用 `365.kdocs.cn/3rd/drive`，实测同形）。`file_id` 是稳定文件 ID；历史列表的 `id` 是历史版本 ID，**不是** `fver`。当前版本通常 `id=0`，旧版本才有非零不透明 ID。

### 1. 列出历史版本

`GET /api/v3/files/{file_id}/histories?groupid={gid}&offset=0&count=20`

- HTTP 200 → `{"result":"ok","histories":[...]}`，按新到旧排列（当前版本在前）。
- 实测三版 `history.txt`（fver1/2/3）返回：
  - `id=0, fver=3, fsize=25, fsha=1b237f...`
  - `id=452917389721, fver=2, fsize=19, fsha=892a67...`
  - `id=452913551111, fver=1, fsize=12, fsha=4ff7f9...`
- 每条字段：`groupid,parentid,fname,fsize,ftype,mtime,store,storeid,fver,fsha,deleted,devicename,id,creator,modifier,fileid,reason,tag_info`。

### 2. 单版本详情

`GET /api/v3/files/{file_id}/histories/{history_id}?groupid={gid}`

- 必须带 `groupid`；缺失返回 HTTP403 `InvalidArgument`。
- 路径必须用旧版本的 opaque `history_id`；把 `fver` 或 `0` 当路径返回 403/404。
- HTTP200 → `{"history":{"Id":file_id,"UserId":...,"GroupId":gid,"Name":...,"Size":19,"CTime":...,"MTime":...,"StoreType":"obscn","Version":2,"BinFSha":"...","HexSha1":"892a67..."},"devicename":"chrome","creator":{...},"modifier":{...},"tag_info":{...}}`。

### 3. 历史版本下载

`GET /api/v3/files/{file_id}/histories/{history_id}/download?groupid={gid}`

- 必须带 `groupid`。
- HTTP200 → `{"result":"ok","fileinfo":{"url":"<signed URL>","sha1":"<历史SHA1>","md5":"<此次响应等于SHA1，不能当MD5>","store":"ks3","real_store":"obscn","mtime":0,"login_check":false,...}}`。
- 对返回 URL 无 Cookie GET，HTTP200、19 字节、SHA-1 `892a67...` 与历史版本一致。该数据即旧 fver2 的 `version two longer\n`。

### 4. 恢复历史版本

`POST /api/v3/files/{file_id}/histories/{history_id}/recover?groupid={gid}`，JSON body `{}` 即可。

- 恢复旧 fver2（当时 current 为 fver3/25B）→ HTTP200 顶层返回 fileinfo 式对象：`id:0, fileid:<稳定ID>, fver:4, fsize:19, fsha:892a67...`；随后 v5 列表显示 fver4、恢复到旧内容。即恢复通常生成新版本而非原地回退，可继续保留回滚历史。
- 若恢复内容与当前内容相同，实测 fver 未再递增（仍为4）。
- 恢复的是文件内容/大小，不影响 CloudSync 本地同步；下一次 WPS 同步会把它视为远端新版本拉取/更新。

## CloudSync 集成

`src/wps/client.rs`：

- `WpsHistoryEntry`（带 list 与 detail 的 snake/Pascal 字段兼容）。
- `list_histories(group_id,file_id,offset,count)`：列表并解析。
- `download_history_to(group_id,file_id,history_id,path)`：校验历史大小与 SHA-1（来自 list 元数据），下载到新路径，拒绝覆盖已有文件。
- `recover_history(group_id,file_id,history_id)`：调用恢复并返回服务器 JSON。

CLI：

```text
cloudsync wps-history --storage wps.json [--state state-dir] list --group 2438391622 --file 602609380873 --count 20
cloudsync wps-history --storage wps.json [--state state-dir] download --group ... --file ... --version 452917389721 --output old.txt
cloudsync wps-history --storage wps.json [--state state-dir] restore --group ... --file ... --version 452917389721
```

`--state` 可加载已轮换的 `wps-session.json`；不传则用配置 Cookie。实测 CLI 输出：list 返回当前 fver4 与历史 fver3/2/1；download 输出 `saved,history_id,file_id,fver,size,sha1` 且文件内容为 `version two longer`；restore 退出0并返回恢复后对象。

## 边界

- 这是原生/网页文件历史 API，不是回收站或 WPS 云文档在线协作的“版本历史”对话框；在线 Office 文档的版本可能经专用 kdocs 接口，未逐一验证。
- `md5` 字段实测不可靠地等于 SHA1，应以 history/list 的 `HexSha1/fsha` 与 `Size` 校验。
- 当前 CLI 为按 ID 操作；向导/桌面 GUI 还没加入历史浏览器。普通文件历史保留策略由 WPS 套餐/租户决定；无权限时可能返回 403/permissionDenied。
- 恢复旧版本不直接操作本地基线；若 WPS agent 正在运行，它会按正常远端变更检测并同步。对历史版本的完整权限/在线文档类型未穷举。
