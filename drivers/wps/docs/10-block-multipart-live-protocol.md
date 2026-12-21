# 10. WPS 分块上传（block merge）完整 live 协议

日期：2026-12-22。基于新会话真实验证 `POST/merge`、分片票、对象分片 PUT 与 commit 全链路，补全 [08](08-upload-resume-conflict-protocol.md) 中未恢复的 merge 请求体与票据语义。

## 实测流程（20 MiB，2 × 10 MiB 分片）

1. **门槛**：同一测试文件夹 `POST /api/v5/files/upload/block`：4B、8MiB、16MiB 均 HTTP403 `BelowMultipartUploadMinSize`；20MiB 成功。
2. **创建会话** `POST /api/v5/files/upload/block` JSON：
   ```json
   {"file_id":"0","group_id":"2438391622","parent_id":"<folder>","name":"block-20.bin","hash":"<file sha1>","size":"20971520","tried_store":[]}
   ```
   HTTP200：`{"key":"af1862247727c19df44e73b4770a644a94ea377f","store":"bigks3","upload_id":"4_e7e496e73b674318aa9102e88c653e92","limit":{"min_part_size":5242880,"max_part_size":5368709120,"max_parts":10000},"result":"ok"}`。注意 `key` 是文件内容 key（内容 SHA1），19MiB 以下普通上传；服务端最低门槛当前为20MiB。
3. **取得分片票** `PUT /api/v5/files/upload/block` JSON：
   ```json
   {"key":"<content key>","store":"bigks3","upload_id":"<upload_id>","part_number":1,"md5":"<part md5 hex>","part_size":10485760}
   ```
   HTTP200 → `{"method":"PUT","url":"<signed ks3 multipart URL>","request":{"body_type":"file","headers":{"Authorization":"KSS ...","Content-MD5":"<base64>","Content-Type":"application/octet-stream","x-kss-date":"..."}},"response":{"expect_code":[200],"arg_etag":"header.ETag"},"result":"ok"}`。
4. **上传分片**：对票 URL 用票给的 `request.headers` PUT 原始分片字节；HTTP200 空响应，`ETag` 响应头（本例 MD5 `9b5cef...`）。分片2同理。
5. **合并票据** `POST /api/v5/files/upload/block/merge` JSON（实测接受）：
   ```json
   {"group_id":"2438391622","parent_id":"<folder>","upload_id":"<upload_id>","part_number":2,"part_size":10485760,"store":"bigks3","key":"<content key>","part_infos":[{"part_number":1,"etag":"<unquoted etag>","md5":"<md5>"},{"part_number":2,"etag":"<etag>","md5":"<md5>"}]}
   ```
   HTTP200 → `{"method":"POST","url":"<signed complete URL>","request":{"body_type":"data","body_data":"<CompleteMultipartUpload><Part>...","headers":{"Authorization":"KSS ...","Content-Type":"application/octet-stream","..."}},"response":{"expect_code":[200],"arg_etag":"body.CompleteMultipartUploadResult.ETag"},"result":"ok"}`。
6. **执行合并**：对票 URL POST `request.body_data`（XML），带票 `headers`。HTTP200 XML：`<CompleteMultipartUploadResult><Location>...</Location><Bucket>bigfile</Bucket><Key>af186...</Key><ETag>"b6b64c5717af7d9fa35958bb5ff62366"</ETag></CompleteMultipartUploadResult>`。
7. **提交** `POST /api/v5/files/file` JSON（实测接受并返回 fileinfo；`key` 为 upload_id、`storekey` 为内容 key）：
   ```json
   {"etag":"b6b64c5717af7d9fa35958bb5ff62366","groupid":2438391622,"key":"<upload_id>","name":"block-20.bin","parentid":<folder>,"sha1":"<file sha1>","size":20971520,"store":"bigks3","storekey":"<content key>"}
   ```
   → `result:"ok"`, new id602618591470, fver1, fsize20971520, fsha=file sha1, store16。随后列表核对存在，测试目录已删除。

## 备注

- `part_infos` 的 etag 用去掉引号的响应 ETag；合并响应 XML 的 ETag 保留/解析后去掉引号用于 commit `etag`。
- 这是 S3 兼容 multipart 语义（KSS 签名）；Authorization、Content-MD5 必须用每张票据下发的 `request.headers`，不要重构或加入 WPS Cookie。
- `.cache` 续传状态字段见08；本轮未 crash-resume 实测，重启续传需持久化 `upload_id/key/store/part etags` 并跳过已完成分片。
- CloudSync 已按此状态机实现：新文件达到 20 MiB 且 rapid 未命中时默认使用 block 上传；实测 20 MiB（20,971,520B）本地文件，日志 `ACTIVITY uploaded block-live.bin size=20971520`，远端 fver1、fsize 与 SHA-1 匹配，测试目录已清理。后续加入 `state/wps-block-cache.json` 保存 session 与已完成 part ETag；100MiB 中断实测保留1个缓存分片，旧会话复用遇 HTTP409 时清缓存，下一次 `wps --once` 以新会话成功上传。因此是“缓存复用尝试 + 失败重开”的保守续传，非保证零重传的原生 `.cache` 兼容；已有文件更新的 block 路径仍未实现。
