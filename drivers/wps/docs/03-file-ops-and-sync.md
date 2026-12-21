# 03. 原生文件/文件夹操作、云同步流程、登录授权与故障目录

> 本文汇总对 `wpscloudsvr.exe` 已加载模块、磁盘 DLL、Capstone/IDA 反汇编、字符串/RTTI/注册表和有限的只读探针。除非写“实测/动态观察”，接口与字段均来自静态逆向，可能包含旧版本路径、功能开关后不可达路径或仅用于特定客户端场景的接口。机器可读的 HTTP 目录见 [openapi/wps-native-openapi.yaml](openapi/wps-native-openapi.yaml)，IPC 方法全文见 [05-ipc-method-catalogue.md](05-ipc-method-catalogue.md)。

## 1. 两条控制面：本地 IPC 与远端 HTTP

WPS 云客户端不是单一 REST 客户端，而是三层协作：

```text
WPS/Office/资源管理器/Shell
  │  (进程内 C++ 调用、COM、Qt IPC、JS bridge)
  ▼
qingipc.dll / kwpscloudmodule.dll / ksoftbus*.dll
  │  Thrift over named pipe / 共享内存 / localhost HTTPS
  ▼
wpscloudsvr.exe + qingbangong.dll + ksyncengine.dll
  │  账户来自 kaccountsdk / kqingaccountsdk
  │  task/sync engine
  ▼
私有 HTTPS /api/v3 /api/v5 /drive/v1 /api/session ... + 对象存储上传下载
```

- **本地 IPC** 暴露 170+ 管道命令、约 250 个代理命令 token、322 个 Thrift pargs（服务端最终仅枚举出部分唯一方法名）以及桥接 JS 方法。它能力丰富，但绑定 Windows、WPS 版本与已登录进程。
- **HTTP 私有 API** 是更稳定的协议参考，也是 OpenList 当前驱动所用路线；官方公开的 WPS 开放平台 API 与这里逆向出的消费端私有 API 不是同一套。
- **同步引擎** `ksyncengine.dll` 在本地做文件监听、VFS/云文件占位符与水合，通过 `yunkitapi.dll` 动态调用 `clouddoc.*` RPC，再由 `qingbangong.dll` 的传输栈落盘到私有 HTTP/对象存储。
- **原生同步并不只靠轮询。** `cloudpushsdk.dll` 实现持久加密 TCP/UDP 推送连接；`qingbangong` 注册 `KCloudPushBizSdkInstance::registerPush`，`ksyncengine` 以 `KSyncEngineNotifySyncTask`/`cloudNotify`/`slot_folderHasChange` 接收变更；`/api/v3/events*` 是原生也会调用的拉取接口，`/api/v1/pull` 是离线回退。详见 §6.6。

## 2. 运行时同步模块、路径与监听端点

### 2.1 动态观察

- `wpscloudsvr.exe`（PID 40896）由主 `wps.exe` 启动，命令行 `/qingbangong /start_from=qingipc … silentautologin`。
- 已加载：`addons\qing\qingbangong.dll`、`qingipc.dll`、`addons\ksyncengine\ksyncengine.dll`、`addons\ksoftbus\ksoftbus.dll`、`addons\ksoftbuscore\ksoftbuscore.dll`、`kaccountsdk.dll`、`kqingaccountsdk.dll`、`qingnse.dll`、`qingbatchupload.dll`、`kdownload.dll`、`kwpsserver.dll`（来自 `%APPDATA%\Kingsoft\wps_international\addons\pool\win-i386\kwpsserver_3.1.0.8253\`）、`kccsdk.dll/kccservice.dll`、`kcefwebview.dll`、`jscefserviceipc.dll`。
- `cloudpushsdk.dll` 位于 `addons\cloudpushsdk\cloudpushsdk.dll`（458,112 字节，SHA-256 `c4dfcf3a…4ceb`）；`qingbangong` 动态加载 `CloudNotifyManagerInstance` 并调用 `KCloudPushBizSdkInstance::registerPush`，推送代理包括 `KDirectPushMsgAgent`/`KCloudFileoplogAgent`/`KCloudDocAgent`。该模块不在上一条早期模块快照中，属后续静态分析补入；connector/配置 HTTP 已 live 验证，持久 TCP/UDP 通道未 live 验证。
- 实际同步根配置：`%LOCALAPPDATA%\kingsoft\WPS Cloud Files\userdata\qing\filecache\configbackup\config_<userid>` 包含 `syncFileRoot`、`cacheFileRoot`；本机分别指向 `WPS Cloud Files\<userid>` 与隐藏缓存目录 `.‌<userid>`。另观察到 `WPSDrive\<userid>` 下的 `WPS云盘` 与企业云盘目录，说明客户端正在同步/缓存账户文件。
- `userdata\qing\config.ini` 的 `[General] autologin=1`；注册表 `HKCU\Software\Kingsoft\wpscloud\userinfo` 有活动账号、`autologin`/登录状态。
- `%APPDATA%\kingsoft\kaccountsdk\tokenTable.ini` 可见不透明 `IdentifierKey=…` 形式令牌缓存；另有加密账户数据与 CEF Cookie 数据库。内容未解密，不应把磁盘 token 当作可移植凭据。

### 2.2 本机 IPC/监听器

| 对象 | 协议/作用 | 可访问性/结果 | 置信度 |
| --- | --- | --- | --- |
| `\\.\pipe\_Thrift_Qing_IPC_`、`…_azusa`、`\\.\pipe\_Thrift_Qing_IPC_2_`、`…_2_azusa` | qingipc ↔ qingbangong，Apache Thrift；RTTI 出现 `TCompactProtocolT`、`TAsyncChannel`、`TAsyncProtocolProcessor`，服务 `KQingServices`。名称在 qingipc RVA `0x2f06ec` 等。 | 四个管道存在；同用户 `CreateFileW(RW)` 成功。发送紧凑 `getUserId/getLoginInfo` 原始或简单长度前缀探测，1.5s 无回复；**字段 ID/消息帧未完全恢复，未打通 RPC 往返**。 | 管道/名称/Thrift RTTI 静态+动态；帧与调用成功未知 |
| `\\.\pipe\WPSCloudSvr\<user>\WpsCloudSvr`、`…\<user>\yunbox` | `wpscloudsvr` 服务 IPC（`KxWpsCloudSvrIpc`；启动/注册/广播命令）。 | 消息模式管道；同用户可打开；简单写探针返回错误，未验证语法。 | 管道/模式动态；语法未知 |
| `\\.\pipe\_#_QingBanGong_Server_#_<user>`（另有 `_UWP` 字符串） | qingbangong 单实例/服务控制。 | 管道存在且可打开。 | 名称为观察，用途推断 |
| `\\.\pipe\QingBanGong_LocalPush` | 本机推送/广播（`broadcastLocalMessage`）；只做本地 IPC，**不是** `cloudpushsdk` 的云端推送。`KQingNotifyServices` 同理。 | 存在。 | 名称观察；与云端推送的边界由模块/符号区分 |
| `\\.\pipe\__#_KWPS_SHARE_WINDOWS_SERVER_KEY_0_#__`、`\\.\pipe\_#_KWpsCloudWidgets_#__#_SERVER_KEY_0_#_` | WPS 分享/云控件 IPC。 | 存在；不是普通文件同步主通道。 | 名称观察 |
| TCP `127.0.0.1:4709` | `kwpsserver.dll`，**HTTPS/TLS 1.3**，JSON 外壳。`/Server/Listen/Ports`、`/Server/Listen/OnlyLocal`、`localhost.wbridge.wps.cn`、`/command`、`/login`。 | 明文 HTTP 得到空回复；TLS 握手成功；未认证请求返回 HTTP400 JSON `{"api_ver":"1.0","call_status":"error","error_code":5,"error_msg":"sign lost","result":{}}`。参数含 `sign/app_token/ks_local_token/auth_code/state_code/cmd/token/expireMsec/redirect/loopbackUrl`，错误含 `not logined`、`invalid sign`、`ks_local_token not match`、`token has expired/used`。 | TLS/错误 JSON 动态；签名公式未恢复。用途偏 URL 协议调度/loopback 登录，不是文件 API |
| TCP `0.0.0.0:58949`（还见 IPv6） | 推测 `KQingThriftSocketServer`，配置键 `enableThriftSocketServer`、`thriftSocketServerPort`。 | 端口由 wpscloudsvr 监听；无 TLS，GET/OPTIONS/紧凑 Thrift无响应。 | 归属/协议推断，未验证 |

### 2.3 wpscloudsvr 管理命令（静态）

`_SERVER_START_`、`_SERVER_STOP_`、`_CLIENT_REGISTRATION_`、`_CLIENT_UNREGISTRATION_`、`_GET_CLIENT_LIST_`、`_RUN_PROCESS_`、`_RUN_STANDALONE_PROCESS_`、`_REQUEST_BROADCAST_`、`_NOTIFY_EXIT_`、`WH_BROADCAST`。表明它是按用户会话协调多个 WPS 进程的 broker。

## 3. 本地高能力接口目录

### 3.1 Thrift `KQingServices`

`qingipc.dll`/`qingbangong.dll` 中 `KQingServices_<method>_pargs` 共 322 个记录，生成代码 `<method> failed: unknown result` 可辨识约 246 个不同方法名；另有 `KQingNotifyServices`（77，服务端→客户端通知）、`KQingServices2`（23）、`KQingClientReverseServices`（10）。完整去重金属见附录 05。

代表方法：

- **登录/账户**：`getLoginInfo`、`getUserId`、`getPersonalSpace`、`getStorageInfo`、`getMultiAccountList`、`getOriginalUserInfo`、`getUsers`、`getUserConfigList`、`updateUserCacheInfo`、`getWorkspaceStatus`、`logout`。
- **只读/枚举**：`getInfo`、`getInfoList`、`getInfoList2`、`getItemInfoListV5`、`getCloudFileInfo`、`getCloudItemInfoByCachePath`、`getCloudFileInfoByCachePath`、`getCloudFileIdByPath`、`getFileIdByFilePath`、`getCloudItemByPath`、`getFileStateEx`、`getCloudFileCachePath`、`getCloudCacheList`、`getRecentFileInfoList`、`getRecycleBinListV5`、`search`、`cloudDocSearch`。
- **普通文件/文件夹变更**：`createFolder`、`createFile`、`createFileOnMyDevice`、`createShareFolder`、`cancelShareFolder`、`rename`、`remove`、`batchRemove`、`copyTo`、`moveTo`、`batchCopy`、`batchMoveChildTo`、`saveAs`、`cloudItemsCopyTo/MoveTo/SaveAs/Duplicate`、`update`、`batchDestroyRecycleFiles`、`batchRecoverRecycleFiles`、`delayRemoveFile`、`removeCloudFolder`。
- **上传/下载/传输**：`uploadFileToCloud`、`uploadFilesToCloud`、`uploadItems`、`uploadChildren`、`downloadFileFromCloud`、`downloadItems`、`downloadItemsEx`、`downloadCloudFiles`、`downloadDir`、`uploadRightNow`、`folderUpload`、`batchUploadFileListToPath`、`batchUploadFileListToAnyExistedPath`、`getBatchUploadFileListState`、`batchDownloadCloudFilesToPath`、`getBatchDownloadCloudFilesState`、`getTransferInfoList`、`getTransferTaskState`、`cancelTask`、`pauseTask`。
- **同步设置/状态**：`syncFolder`、`cancelSync`、`getSyncFolderInfo`、`getSyncFolderItems`、`getSyncSubFolderInfo`、`getSyncSettingsRevision`、`getSyncSettingsFileList`、`getSyncSettingsLogList`、`pushSyncSettings`、`pullSyncSettings`、`removeSyncSettings`、`turnOnDesktopSync`、`queryDesktopSyncState`、`queryDesktopSyncSwitchState`、`queryDesktopSynchronizedFileCount`、`getWpsDriveSpecialLocation`、`updateWpsDriveInfoList`。
- **标签/收藏/链接/协作**：`getFavoriteList`、`setFavoriteItem`、`cancelFavoriteItem`、`getStarList`、`setStarItem`、`cancelStarItem`、`getTagDocumentList`、`getLinkInfo`、`makeLinkV3`、`changeLinkSetting`、`setLinkChkCode`、`getLinks`、`getLinkInfoList`、`getLinksSharedTo`、`subscribeDocCollaborativeStatus`、`queryDocCollaborativeStatus`、`batchQueryDocCollaborativeStatus`。
- **安全文件夹**：`initSecretFolder`、`lockSecretFolder`、`unlockSecretFolder`、`showSecretFolderUnlockDlg`、`removeSecretFolderCacheFileAfterCloseFile` 等。
- **泛化入口**：`asynCall`、`qingIpcCall`；`qingbangong` 中还有 `KQingIpcCallJsonHandler`/`KQingIpcCallObj`，推断为 JSON 包装过 Thrift，但请求/响应 envelope 未验证。

`getLoginInfo` 返回/缓存字段（服务端字符串 qingbangong RVA `0x153c284–0x153c39c`；qingipc `on_getLoginInfo`）：`loginInfo`、`userId`、`accessID`、`secretKey`、`wpsskey`、`userPicPath`、`userinfo`、`documentRoaming`、`languages`、`thumbnailUrl`、`kdocsUrl`、`work/workUrl`、`driveUrl`、`webwps/webwpsUrl`、`isIntranet`、`loginMode`、`localSyncFolders`、`isPlus`、`originalUserIdInMultiAccount`、`proxyInfo`、公司 `c-*` 字段。调用带 `appName`。**敏感字段是会话派生物，文档不打印实际值。**

### 3.2 qingipc 导出与 `KQingIpcSvr`

`qingipc.dll` 导出 `QingIpcInit`、`QingIpcAsynCall`、`QingIpcAsynCallEx`、`QingIpcCancelCall` 等入口（导出表 23 个符号）。`KQingIpcProxy::updateLoginInfo/updateLoginInfoByAccountSdk/getLoginInfo` 从账户 SDK 取登录信息；`on_accountLogined` 等处理账号变化。代理表约250个 token，包含文件操作、传输、同步、收藏、链接、分享等。完整列表见附录05B。

`qingbangong.dll` 的 `KQingIpcSvr::_Init`（RVA `0xeb500` 附近）在启动时把 170 个方法名与处理函数注册到表；名称示例与 handler：

| IPC 方法 | handler RVA（模块内） | 语义 |
| --- | --- | --- |
| `getLoginInfo` / `getSyncFolderList` | `getSyncFolderList` 约 `0xde5b0` | 读取账户/已绑定同步目录 |
| `newFolder` | `0xe2230` | 新建文件夹 |
| `getFiles` | `0xd6d50` | 列出目录/文件 |
| `uploadFiles` | `0xf2f40` | 启动上传 |
| `callClouddiskFunc` | `0xcad80` | 转发云盘操作 |
| `syncCloudFolderToLocalPath` | `0xf1260` | 将云文件夹映射到本地 |
| `modifyLocalSyncFolderPath` | `0xe1990` | 修改本地同步位置 |
| `removeCloudFolder` | `0xecac0` | 取消/移除云同步文件夹 |
| `getSycingFileProgress`、`getAllUploadingFileProgress`、`getAllDowningFileProgress`、`getTransferStatus` | 注册表可见 | 传输进度/状态 |
| `getFileLock/addFileLock/updateFileLock/removeFileLock`、`getFileShalConflictAndFileLock` | 注册表 | 打开/保存协作锁与版本冲突 |
| `getFileShal`、`getFileShalConflict` | 注册表 | SHA/冲突检查 |

`KQingIpcSvr` 全部 170 名称见附录05A。以上名字来自注册表；原生 `qingipc` 代理表更大，同一能力可能有多个入口或旧版入口。

### 3.3 JS/桥接与 Qt 控件 IPC

`kwpscloudmodule.dll` 的分享/协作文档桥方法：`getShareInfoByIdV5`、`setupLinkPermissionV5`、`closeLinkV5`、`getCompanyPermissionRanges`、`operationShareLinkV5`、`getCollaborators`、`getCollaboratorsOnlineCount`、`getCollaboratorsCount`、`getSecureFileInfo`、`getMetaData`、`getMetaDataAndLinkInfo`、`getShareLinkInfo`、`getFileInfoAndLinkInfoV3`、`getParentDirectoryRanges`、`getCloudFileCreator`、`getGroupInfo`、`getLinkInfoList`、`getFileStateEx`、`getFileStateResult`、`getUserIdentityInfo`、`getMetaDataInfoByFilePath`、`openShareDCM`、`downloadCloudFilesEx`、`downloadDir`、`batchUploadFileListToAnyExistedPath`、`folderUpload`、`cancelTask`。事件/动作：`fetchShareBaseInfo`、`enablesharelink`、`trigger`、`ShareStopCollaboration`、`StartCollaboration`、`EnableShareLink`、`CancelShareLink`、`GetMetadataAndLinkInfo`、`GetCollaboratorsCount`、`GetCollaboratorsOnlineCount`、`CheckCertification`、`FetchShareBaseInfo`、`SetPermission`、`FetchCollaborators`、`FetchSharePermissions`、`DownloadCloudFile`、`SendFile`、`MakeShareUpload`、`DelayOperation`、`RealNameAuthentication`、`TriggerShare`。这些是 Qt IPC/JS bridge 方法，不是 REST。

`kpromewebapp.dll` 暴露 JS API `getUserLoginState/getUserTypes/getClientInfo/creatAppShortcut/closeTab/openUrlOnSameContainer/checkWebAppApiValid/webAppFeedback/addEventListener`，事件 `event.account.login/logout`、`event.prome.pageChange`，策略 `POLICY_AUTO_ADD_RELIABLE_COOKIES`、`webappNeedUpdateCookie/webappCookieValidity`。`KEduWorkBenchApi` 提供 `backupFileToCloud/stopBackupFileToCloud/uploadFileToCloud`（字段 `taskid/progress/fileName/cloudDir/callback/autorename/userId/callFrom`），通过 QingIpc 调原生传输。

### 3.4 CEF/JS bridge、同步状态桥与 SoftBus 补充目录

- `kcefwebview.dll` 只导出 `CreateCEFWebView`、`InitCEFProcess`、`PromeCreateBrowserHandler`；内部有 `OnJSQuery@wpscef`、`GetKSOJSCore`、`GetComponentJsApiClient`、`KxCefSchemeHandlerFactory` 等。浏览器→原生 query 形式观察到 `window.cefQuery`/`window.wpsQuery` 包装 `fromJSAsynCall({"method":"common.util.hideWebLoadingWidget","params":null,"callback":"null"})`；其它 envelope 编码未验证。自定义 scheme 包括 `ksoqing://type=woacommand&params=`、`ksodoccenter:////type=woacommand&params=`；账户桥为 `ksointernalaccountapi`、`getAccountSDK/getAccountUrl/getAuthProvider/KxCefSetCookieCallback`。
- `kpromewebapp.dll` 无 PE 导出，作为插件加载。策略位除 Cookie 外还有 `POLICY_HAS_TOOLBAR/RELIABLE_PROTOCOL/RECORD_HISTORY/OPENSEARCH/CONTEXT_MENU/PROMEBROWSER_SCHEME/FIND_TEXT/SHOW_DEBUGGER/FULL_SCREEN/SHOW_LOGIN_PAGE_WHEN_LOGOUT/ALL_DEFAULT_POLICIES` 等。`event.kpromewepappapi.close`、`common.event.addEventListener/removeEventListener`、`common.plugin.run` 等为本地事件；`KEduWorkBenchApi` 还含 `getUploadFileState/doTransFileActionByCacheItemId` 及 `taskStatus/errMsg/errorString/uploadCode/fileId/groupId`。这些是内嵌页桥，不是 REST。
- `kpromebrowser.dll` 的 `KPromeBrowserQingApiHandler` 暴露同步相关桥：`getSyncFolderBaseInfo`、`addSyncFolder`、`querySyncFolderFreeLimitPrivilege`、`changeRoamingMode`、`openCloudDisk`、`getQingFeatureSupports`、`getCompanyPolicy`；事件 `...qingapihandlergetsyncfolderbaseinfofinished/getfeaturesupports/closebrowser`，字段 `userId,callFrom,forceQuery,extraParam,appName,folderPath,reqeustID,requestId,turnOn,auto,manual,forceLoin,errormsg,groupType,openFrom,showInfo,payInfo,support,type,needCloseBrowser,source,actType`（拼写保持原样）。`KPromeCommonJSAPI` 提供 `getCacheSize/cleanUpCookies/cleanUpCache/cleanBrowserHistory/getDownloadPath/saveDownloadPath/isUseDefaultBrowser/setBrowser` 等浏览器维护方法。
- `kpromebrowser.dll` 的 `KPromeBrowserDocDriveApiHandler` 提供 `openFileWithKDocsDrive/isInstallClient/installClient/launchClient/isDownloadedClient/startDownload/requestGetAgreeOpenWithClient/requestSetAgreeOpenWithClient/updateAgreeOpenWithDocDrive` 及对应 finished 事件；字段 `setAgreeValue,csrfOrigin,requestId,requestResult,url,suffix,fileId,fileName,source`。注册命名空间包括 `feedback.diagnostic,lingxi,qingjsapi,kdocdrive,diagnosetool,companymanager,docs.dockmsg`。
- `ksoftbus.dll`（148 exports）提供近场类 `NearFieldManager/NearfieldHandlerManager/DiscoverController`，方法 `connectToHost(Ex)/startSearch/stopSearch/startService/stopService/sendFile/sendData/setDownloadPath/cancel|pause|resume|recoverTaskByOwnerId`，并通过 UDP multicast `239.255.255.250`/`ssdp:discover` 发现；`ksoftbuscore.dll`（210 exports）有纯C `RegisterChannel/UnregisterChannel/SoftBusSend/SoftBusListenMessage/SoftBusApiCompatibilityCheck`，以及设备信息/网关/OS/端口能力。SoftBus header 使用 AES-CBC（`SoftBus::headerEncrypt/headerDecrypt`），与云同步 HTTPS 分开。
- 其他 deep link：`ksowps/ksoet/ksowpp/ksopdf://type=open&fileid=...&displayname=...` 打开对应类型在线文件，`plugin://pageStartPage?<base64 JSON>` 可打开云回收站（样例 action=`loadCloudFiles`，ids=`0@virtual_item\recyclebin@virtual_item`，path=`我的云文档\回收站`，source=`clouddisk`）；`wpsdocs://open-url?url=`、`wpsweb://`、`weixin://` 为启动/跳转，不是数据 API。

### 3.5 原生同步事件名

`KSyncEngine`/任务信号：`sig_syncEngineReady`、`sig_syncEngineUnbundleFinished`、`slot_scheduleSyncTask`、`slot_syncTaskActionFinished`、`slot_diffListMade`、`slot_subSyncTaskMade`、`slot_upTransTaskMade`、`slot_downTransTaskMade`、`slot_wpsSavedFile`、`slot_itemRenamedOnlyData`、`slot_fileDiffGot`、`slot_folderHasChange`、`slot_browsePath`、`slot_noTransTask`；`KSyncEngineSyncTask`：`sig_subActionFinished`、`sig_syncTaskStateChange`、`sig_subSyncTaskMade`、`sig_upTransTaskMade`、`sig_downTransTaskMade`（带 Priority）；VFS：`sig_diffList`、`sig_vfsBoundFinished`、`sig_vfsUnbundleFinished`、`sig_vfsReady`、`sig_diffMade`；文件监听：`sig_localFileChange`、`sig_localFileRemoved`、`sig_fileAction`、`sig_fileRemoved`；水合：`sig_hydrationError`、`sig_downloadSuccess`、`sig_progressNotify`、`sig_hydrationJobCanRun`；缓存管理器：`signalItemStartUpload`、`signalItemUploaded`、`signalWpsSavedFile`、`signalItemStartDownload`、`signalItemDownloaded`、`signalFolderHasChange`、`signalRenameNotifyMsg`、`signalBrowsePath`、`signalVfsReady`。`qingbangong` 向客户端通知包括 `notifyFileAction/notifyFileBatchAction/notifyFileCreation/notifyFileStateChanged/notifyFilePropertyChanged/notifyCloudEventsChanged/notifySyncFolderAutoCreated/notifyRpcRequestStateChanged`。

## 4. 普通文件/文件夹操作：协议映射与全流程

### 4.1 操作映射总表

“HTTP 证据”列中 `verified` 表示本研究实际调用或 Go 集成测试；`static` 表示只从二进制字符串/名称推断方法。OpenAPI operationId 方便定位机器可读定义。

| 用户操作 | 原生 IPC/内部方法 | 云端 HTTP 或 RPC | 证据与备注 |
| --- | --- | --- | --- |
| 浏览云盘/团队根、列文件夹 | `getFiles/getInfo/getInfoList/getItemInfoListV5/getGroupInfoList/getGroupFolderList/getGroupFileList`；KQingServices `getPersonalSpace/getPersonalGroupInfoList/getCompanyGroupInfoList/getInfoList` | `GET /api/v3/groups`、`GET /api/v5/groups`、`GET /api/v3/groups/{gid}/files`、`GET /api/v5/groups/{gid}/files`、`GET /api/v5/groups/{gid}/files/quick`、`GET /api/v5/groups/special/files` | 团队/私有/文件列表 **verified**；quick/special/web其他 static。offset/next_offset、filter folder/file、orderby/order、linkgroup/include 等参数见 OpenAPI |
| 按路径/ID 取文件元数据 | `getFileInfo/getFileInfoByFileId/getFilePathInfos/getCloudFileInfo/getCloudItemByPath/getFileStateEx`；ksync `clouddocfile.getFileInfoV5` | `GET/POST /api/v5/files/{id}/metadata`、`/api/v5/files/{id}/creator`、`/api/v5/files/path`、`/api/v5/files/fullpath`、`/api/v5/groups/{gid}/files/{fid}/path`、`/api/v5/files/{id}/user_acl` | static；ksync响应字段 `fver,fname,groupid,parent,mtime,fsize,ftype,fsha,user_nickname,userid,user_acl` |
| 新建文件夹 | `KQingIpcSvr.newFolder`、qingipc `createFolder`；ksync RPC `clouddocfolder.createFolder` | `POST /api/v5/files/folder`，JSON `{groupid,parentid,name,...}` | HTTP **verified live**；创建成功返回完整 folder FileInfo/id；ksync返回 `CreateFolderResult{directJson,linkInfoList}` |
| 新建空文件/在线文档 | qingipc `createEmptyCloudFile/createWpsDriveOnlineFile/createFileOnMyDevice`；`syncenter` 创建处理器 | `POST /api/v3/groups/{gid}/files/new_empty` 或 `/newdocs/pub/v1/file/create` | static；文档前端对非 folder 新文档走 `new_empty`，可带 ext/processon模板等字段，例如 pof processon_category |
| 重命名 | `KQingIpcSvr` 注册名、`rename`、ksync `clouddoc.rename`/`KYunkitRenameHandler`、`renameCloudFileBeforeSaveAs/commitRenameOpAfterSaveAs` | `PUT /api/v3/groups/{gid}/files/{fid}` body `{fname}` | **verified live**；RenameArg 结构与冲突处理相关 |
| 移动 | `moveTo/batchMoveChildTo/cloudItemsMoveTo`、ksync `clouddoc.moveTo/clouddoc.batchMoveTo` | `POST /api/v3/groups/{gid}/files/batch/move` body fileids,target_groupid,target_parentid | **verified live**；异步任务可能 `fileTaskDuplicated` |
| 复制 | `copyTo/batchCopy/cloudItemsCopyTo/cloudItemsDuplicate/copyFileToCloudCache`；ksync `clouddoc.batchCopy?` | `POST /api/v3/groups/{gid}/files/batch/copy`，含源 groupid/target/duplicated_name_model | **verified live**；同团队内复制成功。跨组 API 形态由源码/原生同时支持 |
| 另存为 | `saveAs/cloudItemsSaveAs/renameCloudFileBeforeSaveAs` | `POST /api/v5/files/{fid}/save_as` `{target_groupid,target_parentid}` | static |
| 删除（移至回收站） | `remove/batchRemove/cloudItemsRemove/delayRemoveFile`；ksync `clouddoc.batchRemove` | `POST /api/v3/groups/{gid}/files/batch/delete` `{fileids}` | **verified live**；删除测试目录后根恢复原三项；WPS侧可能保留回收站记录 |
| 回收站列表 | `getRecycleBinList/getRecycleBinListV5/getRecycleBinV5` | `GET /api/v5/recycles?corpid&offset&count&withgroup=true`、`GET /api/v3/recycles` | static；字段 corpid/offset/count/withgroup |
| 回收站恢复/永久删除/清空 | `batchRecoverRecycleFiles/batchDestroyRecycleFiles/clearRecycleBin(V5)` | `POST /api/v3/recycles/batch/recover`、`POST /api/v3/recycles/batch/destory`（拼写照原二进制） | static；destory 不是拼写错误 |
| 收藏/星标 | `getFavoriteList/setFavoriteItem/cancelFavoriteItem/getStarList/setStarItem/cancelStarItem` | `/api/v3/favorite`、`/api/v3/favorite/{id}`、星标标签 `/api/v3/tags/1/items`、`/api/v3/tags/1/files` | static；部分方法名 setstar/cancelstar 来自前端 |
| 搜索 | `search/cloudDocSearch/cloudDocContentSearch/getRecentFileInfoList` | `GET /api/v3/search/files`、`GET /api/v5/search/files`，开关/索引状态 | static；参数见 OpenAPI |
| 历史版本查看/回滚 | `getFileHistories/showHistories/downLoadHistoryFile/revertToHistoryVersion/historyDlg*` | `GET /api/v3/files/{id}/histories`、`…/{vid}`、`…/{vid}/download`、`POST …/{vid}/recover` | static；历史回滚可能需要权限 |
| 上传文件 | `uploadFiles/uploadFileToCloud/uploadFilesToCloud/uploadItems/uploadChildren/manulUpload/uploadRightNow`；ksync上任务 | v5上传族，详见第5节 | **driver实测 create_update+PUT+commit** |
| 下载/预览 | `downloadItems(Ex)/downloadCloudFiles(Ex)/downloadFileFromCloud/downloadDir`；`openWebFile/openPreviewLink` | `GET /api/v5/groups/{gid}/files/{fid}/download`、`/preview`、`/api/files/{id}/download`、`/api/v3/files/.../histories/.../download` | 团队下载 **verified live**；其他 static |
| 分享链接/协作 | `makeLinkV3/exitLinkV3/closeLinkV3/changeLinkSetting/setLinkChkCode/getLinkInfo/getLinks/getLinkInfoList/getLinksSharedTo/editLinkMember/cancelLink`；kwpscloudmodule桥 | `/api/v5/links`、`/api/v5/links/mine`、`/api/v5/links/{id}`、`/api/v3/links/...`、`/api/v5/groups/{gid}/files/{fid}/share`、`/api/v5/groups/special/.../share` | static；字段含 group_id/file_id/link_permission/ranges/expire_period/download_perm 等 |
| 权限/ACL检查 | `getFileUserACLByPath/getGroupRootPermission/check...`；ksync `clouddoc.getFileLocalEditCheck` | `/api/v5/files/{id}/user_acl`、`/drive/v1/.../permission/check`、`/drive/v1/.../compound_perm/advanced_setting`、`/drive/v1/.../link/range/permission` | static/live response includes `file_perms_acl` bitmap |
| 加密空间 | `initSecretFolder/lockSecretFolder/unlockSecretFolder`等 | `/api/v3/groups/secret`、`/lock`、`/unlock`、`/api/v5/groups/{gid}/secure`等 | static；secret 与 secure 两个命名空间对应前端/原生不同版本 |
| 设备备份/文件互传 | `getGroupIdList/batchUploadFileListToAnyExistedPath/sendToFileTransfer/getTransferTaskState`；SoftBus/SendTo | `/api/v5/groups/tmp/devices*`、`/api/v1/device*`、`/api/send/*`、`/api/v2/filetransfer`、`/office/v5/message/softbus*` | static；不是普通同步目录主路径 |

### 4.2 原生文件状态与权限字段

- `FileInfo`（ksync `KYunkitGetFileInfoV5` 解析）：版本 `fver`、名称 `fname`、`groupid`、`parent`、`mtime`、`fsize`、类型 `ftype`、哈希 `fsha`、用户昵称/`userid`、`user_acl`；扩展有 `creator/modifier/store/storeid/deleted/linkGroupId/roamingPath` 等。
- HTTP v5 响应直接携带 `file_perms_acl` 位图（`comment/copy/copy_content/delete/download/history/manage_link/manage_perm/move/new_empty/print/read/rename/saveas/secret/share/update/upload`），值为1表示允许。OpenList 下载前使用 `download` 位/个人账号回退。
- 对于 `.pof` ProcessOn 文件，`GET .../download` 实测返回 ProcessOn 的签名导出 URL，服务端导出 PNG，文件条目仍叫 `.pof` 且 `fsize=99227`，而实际下载约1.1MB PNG；这是服务端格式转换，不是驱动协议错误。

## 5. 上传协议全流程

### 5.1 原生上传组件

`qingbangong.dll` 同步/传输栈包含：

- 选路/策略：`KQingAsynRapidUploader::_requestRapidPolicy/_parseRapidPolicy`、`/api/v5/files/upload/rapid/policy`、`/api/v5/files/rapidupload`。
- v5普通上传：`KQingAsyncV5::requestUploadV5Create/requestUploadV5Update/requestUploadV5UpdateByMac`，`/api/v5/files/upload/create`、`/update`、`/create_update`、`/fcsync_update`。
- 分块：`KQingAsyncBlockUploader::{_readBlockAndCalculateMd5,_requestUploadBlock,onAsyncRequestUploadBlockFinished,onGenerateMacFinished}`，`/api/v5/files/upload/block`、`/block/merge`、`/api/v5/developer/generate_mac`；`KPartsAsynUploaderMgr` 管理当前块、删除块更新 `deleteBlockUpdate`。
- 校验/签名：SHA1/SHA256/MD5；`slot_sha1Checked`、`clouddoc.generateMac`；请求头 `X-Content-MD5`；查询/字段 `&md5=%1&sha1=%1&sha256=%1`、`part_size/min_part_size/max_part_size/blockSize/lastBlockSize/uploadedBlockSize`、`s3sha256`。
- 断点/冲突：`_checkFileVersionConflict/onCheckFileVersionConflict/checkConflictBeforeCommit2Server`，日志 `feature=VersionConflict, taskId, filePath, fileId, cloudVer, localVer`，错误 `fileVerConflict/versionConflict2020/VersionConflictUpdate`，配置 `EnableCheckFileVersionConflict/UploadCheckConflictLog`。
- 持久任务：`qingbatchupload.dll` 的 `batchupload.db` 表 `batch_upload_table` 字段 `id,state,parentTaskId,uploadTaskId,type,fileName,fileSize,fsFileId,fileId,groupId,parentFileId,createTime,completeTime,errorCode,errorInfo,extraInfo`；配置 `maxCacheTaskNumber,minRetainTaskNumber,uploadConcurrent,isAutoResume`。

HTTP 方法/字段的进一步静态证据（sync-api 对请求构造器与上传器的反汇编）：

- `PUT /api/v5/files/upload/create`、`/update`、`/create_update`、`/fcsync_update` 为 JSON PUT（原生方法字面量 `put`）。`fcsync_update` 请求 `full_size,need_file_metadata,accept_fcsync_versions,full_checksums,accept_base_metadata_checksum_types` 等，响应 `patch_upload_url,fcsync_version,full_digest,base_digest,patch_max_size` 及 patch 元数据；它是差异/增量对象上传协议，不只是普通上传的别名。
- `GET /api/v5/files/rapidupload`（sync-api 静态推断 GET；另一路仅按请求构造语义推断 POST，动词未动态验证）查询 `size,md5,sha1,sha256,with_rapid`，响应 `store,etag,key`。`POST /api/v5/files/upload/rapid/policy` 为 yukit 策略调用推断；若需生产使用先抓包确认 rapid 两接口动词。
- `/api/v5/files/upload/block` 是同一路径多动词：`POST` 创建分块会话（`group_id,parent_id,tried_store`→`upload_id,min_part_size,max_part_size,part_infos`）；`PUT` 上传分块（`store,key,upload_id,part_number,part_size,part_infos,etag`，带内容 MD5）；`DELETE` 取消（query `store,key,upload_id`）。`POST /upload/block/merge` 合并；另有 `deleteBlockUpdate`。
- `create_update` 票据响应在不同版本/后端可含 `method,url,store,request.headers/request.formData,response.expect_code/args_etag/args_key`（驱动已实现兼容），或 `upload_url,put_auth,authorization,date,store,storekey,upload_id` 等直传/分块字段。对象存储直传由 S3/OSS/OBS/COS 各自签名（`AWS4-HMAC-SHA256`、`x-amz-*`、`x-obs-save-key`、`x-cos-sha1` 等），不可把票据 URL 当作 WPS API 再次加 Cookie 重放。

### 5.2 通用流程（含 OpenList 实测路径）

```text
用户选择/本地监听到新建或修改文件
  → 计算大小、SHA1/SHA256（按政策可能计算 MD5/内容块 MD5）
  → [可选] /rapid/policy 查询策略；/rapidupload 以哈希秒传
      ├─ 命中：直接得到云端文件，结束
      └─ 未命中：
  → /files/upload/create_update 或 create/update/fcsync_update 申请上传票据
  → 按票据 method/url/headers/formData 上传到 KS3/WPS3/OBS/S3/COS 等
      ├─ 小文件/兼容模式：单次 PUT 或 multipart POST
      └─ 分块：每块 X-Content-MD5 → /upload/block → /block/merge → [generate_mac]
  → 解析 ETag、key、store、sha1；/api/v5/files/file commit 元数据
  → 云端生成最终 fileId/fver/fsha；本地同步表/任务DB更新
```

OpenList 当前实现覆盖 create_update 票据、普通单请求 PUT/POST multipart、存储响应 ETag/key/XML解析、commit。**未实现**原生客户端的完整 v5 分块/秒传/fcsync/policy/版本冲突网络栈；这些列在 OpenAPI 供后续扩展，未经过实测。

## 6. 云同步引擎全流程

### 6.1 组件职责

- `qingbangong.dll`：账户/云盘网关、旧/新 sync 上层、Thrift 服务、actually HTTP/对象存储传输、任务数据库、事件与设置。
- `ksyncengine.dll`：本地同步状态机、文件监听、VFS diff、上下行任务调度，通过 `yunkitapi.dll` 的 `YunkitApiInit/Free/Call` 发业务 RPC。
- `qingbatchupload.dll`：上传批任务持久队列/恢复。
- `kdownload.dll` / `ktransferhelper.dll`：下载/传输辅助（已加载或同目录存在）。
- Windows Cloud Files API（`useCfApiSyncFolder` 开启）：`WPSCloudProvider`、CLSID `{BD0EE609-3E41-4DA5-993F-4CA96C0B08F4}`，`CfRegisterSyncRoot/CfConnectSyncRoot`；占位符按需水合/分段下载，不是每文件立即完整落盘。

配置开关在 `qingbangong`：`useCfApiSyncFolder`、`useSyncEngine`、`SyncEngineMode`，说明存在旧同步、VFS、CF API多种模式并按版本/账号灰度。

### 6.2 全量同步/增量同步状态机（静态观察）

`KSyncEngine` 任务类型：`KSyncEngineFullSyncTask`、`FileMonSyncTask`、`NotifySyncTask`、`WpsSaveSyncTask`、`BrowseSyncTask`。上行动作 `UpTaskNew/Modify/NewTrans/Rename/Move/Remove` 及文件/文件夹处理器；下行动作 `Down New/Modify/Rename/Move/Remove/PropChange/CrossMove`。

全量同步方法序列（RVAs约 `0xcfbec..0xcff10`）：

```text
_fetchLocalDiff          读取本地 VFS/文件系统差异
 → _pullMetaData         拉取/合并云端元数据
 → _fetchCloudDiff       计算云端相对同步基线的变化
 → _makeUpTask           将本地新增/修改/重命名/移动/删除生成上传任务
 → _scheduleUpTask       交 UpTaskScheduler / UpFileTaskScheduler
 → _makeDownTask         将云端变化生成下载/改名/移动/删除/属性任务
 → _scheduleDownTask     交 DownTaskScheduler / DownFileTaskScheduler
```

调度器：`KSyncEngineTaskScheduler<Context,Handler>`、`KSyncEngineUpTaskScheduler/UpFileTaskScheduler/DownTaskScheduler/DownFileTaskScheduler`、`KSyncEngineTaskTokenManger`；信号 `sig_upTransTaskMade/sig_downTransTaskMade/sig_subActionFinished/sig_syncTaskStateChange`；Qt metaobject 可见 `Priority`、`getLockFolderId/getCheckFolderId`。**数值优先级与任务状态枚举数值尚未反编译确认；并发/延迟配置见下。**

进一步 IDA/Hex-Rays 静态结果（sync-engine-flow final）：

- `KSyncEngineManager::startSyncFolder` RVA `0xF980` 创建/绑定引擎并转交三个QString参数；`KSyncEngineSyncFolderVfs::initSyncFolderMeta` RVA `0x513C0` 创建根VFS节点，sentinel `FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF`，成功/失败日志含 `fail to create sync folder root node in vfsmetadata`、`get fileInfo of %1 failed`。`startSyncFolder` 三个字符串的确切语义、首次绑定请求体未完全恢复。
- 任务派发映射已由 switch/vtable 写入确认：文件传输 lane `1001→UpTaskNewTransHandler`、`1002→UpTaskModifyHandler`；动作 lane `1001→UpTaskNewHandler`、`1003→UpTaskRemoveHandler`、`1004→UpTaskMoveHandler`、`1005→UpTaskRenameHandler`。优先级存在但数值未恢复。
- `_scheduleSyncTask` RVA `0x119D0` 经 `QTimer::singleShot(0, ...)`/queued Qt invocation 串行排队，忙时延后。`_canScheduleSyncTask` 要求 ready 且活跃任务数 < `syncfolder_scheduler/tmscn`，getter默认3最小1 → 推断默认最多3个并发同步任务。`syncfolder_scheduler/taskscheduler` 默认3；`checktasksecs` getter默认5（推断检查周期秒）。
- `syncfolder_scheduler/delayUploadNotWpsFileTime` 默认 `60000 ms`：延迟队列到期后 `_tryScheduler` 重试；`enableInhibiteUploadTask` 默认 true，`_isInhibiteTask` 对文件任务1001/1002按VFS父容器和在途上传集合去重。`slot_itemUploaded` 结果0成功，-2特殊分支；结果32/36加入延迟上传集合重试，其他失败清理在途状态。结合错误索引32=`SpaceFull`、36=`CorpSpaceFull` 是强推断（非实测枚举）。
- `qingbatchupload` 配置键 `flushDbInterval,maxCacheTaskNumber,minRetainTaskNumber,enableReportToSyncAssistant,uploadConcurrent,dbClearDay,batchUpload,conf_isAutoResume,conf_isUploadHiddenFile,conf_isSupportFindFileByNTFS,conf_isLandingWpsDriver,conf_ksoBizEntSource`。数值除已知服务器Tmscn外未恢复。
- `kdownload.dll` 导入/字符串 `Range,Accept-Ranges,Content-Range`，HEAD元数据 `fileLength,supportRange,eTag,lastModified`，续传状态 `fileSha1,fileSize,fileVersion`，`retry_count/series_retry_count`、`maxDownloadSpeed/downloadTimeout`；`KQingAsyncV5Downloader::resumeDownload` 与 Wps3/7Niu downloader 支持SHA-1校验、CDN重试。原生下载是范围续传+哈希验证，不是简单一次性流。
- CryptoPP MD5/SHA1/SHA256用于同步哈希；`ksyncengine`本身未发现内容加密类。`qingbangong/ksolite`的AES CBC与RSA verify用于部分在线文件/URL协议，是否对同步文件正文端到端加密未证明。

### 6.3 本地变更检测与冲突

- `KSyncEngineWinFileMon` 使用 `ReadDirectoryChangesW`，过滤临时文件（`*.tmp`、`.crdownload`、`.db-journal`、`.wpsonline` 等）和在线 Office 扩展；还有 `FileMonSyncTask` 事件驱动增量。
- `KSyncEngineVfsDiffList/FolderDiffMaker` 比较 modifiedTime、fileSize、fsFileId；日志 `file fsId change`。上传/重命名/移动有重试分支。
- `KSyncEngineCheckFileSameTask`、`slot_sha1Checked`、CryptoPP MD5/SHA1/SHA256 用于判断内容一致/秒传；`CloudHasNewVersion`、`fileNameConflict`、`fileVerConflict` 等冲突状态触发重新拉取/改名/覆盖策略。
- **版本/同名冲突细节（静态，未 live 触发）**：上传错误索引 2=`fileVerConflict`、23=`fileNameConflict`；`KQingAsynUploaderBase::_checkFileVersionConflict` 比较云端 `fver` 与本地版本；`checkConflictBeforeCommit2Server` 是 yunkitapi `clouddoc.*` RPC 名，**未证明是 HTTP 路由**。二进制可见 `.CONFLICTBK`、`.QINGBACKUP`、冲突 UI/RPC 字符串，配置 `versionConflict2020` 默认 true。普通 `create_update`/`commit` 的请求字段列表里未发现 `fver`，也未发现 `baseversion`/`base_version`/`baseVersion` 明文串（负向静态搜索，不证明协议绝无该字段）。因此不能假设普通 HTTP 上传存在一个 `baseversion` 乐观锁参数；`getFileLock/...` 等锁 IPC 更可能用于在线文档协作，不是通用同步互斥（推断）。详见 OpenAPI `x-wps-research.conflict-version`。
- CF placeholder 状态：`UploadFailed/Upload_FileSizeLimit/Upload_SpaceFull/CloudHasNewVersion/OnlineFile/FileAtVirtualFolder/LimitUploadFile`；占位符可返回 `SKIP` 或按范围水合。
- `queryDesktopSyncSwitchConflict/checkDesktopSyncWorkWell` 等 UI/IPC 查询用于同步开关冲突与健康检查。

### 6.4 yunkitapi `clouddoc.*` RPC 目录

请求 envelope 字段：`requestKey,bizSource,timeout,canRetry,extraParam,baseInfo`；结果解析 `result/faillist/fileid/errCode/message`，有 `kNetworkError/qNetworkError/httpStatusCode/message` 等错误状态，并支持 raw JSON handler（`useRawJson/rawJson`）。

| 类别 | RPC 方法（静态字符串） |
| --- | --- |
| 组/空间 | `clouddocgroup.getPersonalSpace`、`getPersonalGroupInfoList`、`getCompanyGroupInfoList`、`getGroupRootPermission`、`clouddocuser.getUserInfo/getUserData/getStorageInfo` |
| 文件元信息/事件 | `clouddocfile.getFileInfoV5/getFileInfo/getFileDownloadUrl/getFileDownloadHistoryUrl`、`clouddoc.getCloudEvents/clouddocfile.getFileEvents/checkFileoplogVersion/getVersionFileoplog/checksumFileoplog`、`queryFileOpProgress`、`getFileLocalEditCheck` |
| 变更 | `clouddocfolder.createFolder`、`clouddoc.rename`、`clouddoc.moveTo/batchMoveTo/batchRemove`、`getSyncFolderTagList/setSyncFolderTag` |
| 上传 | `clouddoc.requestRapidPolicy/requestRapidUpload/requestUploadMetadata/requestUploadBlock/requestUploadBlock2Store/commit2Server/requestUpload/generateMac/uploadPing/deleteBlockUpdate` |
| 下载 | `requestDownload/getFileDownloadUrl/getFileDownloadHistoryUrl` |

对应 handler 名称 `KYunkitGetFileInfoV5Handler/KYunkitRenameHandler/KYunkitBatchMoveHandler/KYunkitBatchRemoveHandler` 等。`ksyncengine.dll` 动态加载 `yunkitapi.dll`，不直接持有登录 Cookie；调用时依赖原生云服务/账户上下文。

### 6.5 事件/游标与本地数据库

- 新接口：`clouddoc.getCloudEvents`、`getFileEvents`、`checkFileoplogVersion/getVersionFileoplog/checksumFileoplog`、`NOTIFY` 任务；HTTP `/api/v3/groups/{gid}/events`、`/api/v3/files/{id}/events`、`/api/v3/events`、`/api/v3/events/status_info`、`/api/v5/developer/fileoplog/*` 提供变更/操作日志。
- **拉取接口形状（2026-12-21 live）**：`/api/v3/groups/{gid}/events?offset=0&count=3` 与 `/api/v3/events?offset=0&count=3` 均 HTTP 200，顶层 `events` 为**新→旧**顺序；`/api/v3/events/status_info` 顶层为 `groups,last_event_operatorid,last_eventid,shared`。组/全局事件已实测的 `type` 仅 `file_create`/`file_delete`/`file_update`，非穷举。`/api/v3/files/{id}/events` 仍是 native-static 候选，本轮未实测；`/api/v1/pull` 是离线回退候选，`pullInterval` 的 query/body/response 位置未验证。完整字段形状与负结果见 [06](06-live-probe-results.md)。
- 旧云操作本地库（qingbangong字符串/RTTI）：SQLite 表列 `opVersion,opType,opTime,groupId,parentId,fileId,userId,fileName,oldFileName,syncTime,deviceId,action`，`opVersion` 唯一；每目录 `lastOpversion,wrongVersion,lastSynctime`；游标 `lastCursor`。旧 `KQingServices.syncFolder` 与 `KSyncFolderTransferFilesHandler` 与新 `ksyncengine` 并存。
- 原生读取/写同步设置 RPC：`getSyncSettingsRevision/fileList/logList`、`pushSyncSettings/pullSyncSettings/removeSyncSettings`；`getSyncFolderInfo/Items/SubFolderInfo` 提供本地根↔云文件夹映射。`getLoginInfo.localSyncFolders` 是映射发现入口。

### 6.6 原生云端推送（cloudpushsdk）与拉取回退

以下为 `cloudpushsdk.dll`（`addons\cloudpushsdk\cloudpushsdk.dll`，458,112 字节，SHA-256 `c4dfcf3a193626370d51bebde21eb73a619cfa2af698a059e137fdf1c27f4ceb`）及调用方证据。**connector/配置 HTTP 已于 2026-12-21 live 验证；没有对持久 TCP/UDP 连接做 live 握手、抓包或解密**，持久连接是否当前可用、帧格式与加密算法均待动态验证。

- **连接实现**：`KCloudNotifyManagerPrivate::_initPushConnection` 管理 `KConnection`；`KConnection::connectToServer`、`onReadyRead`、`reconnect` 与 heartbeat 表明它是长连接（`QAbstractSocket`，TCP/UDP 加密通道；`KAuth`/`KCloudChannelEncrypt`）。不是一次性 HTTP 请求。
- **端点与配置（live 2026-12-21 + 负结果）**：`GET login.psvr.wps.cn/api/v1/connectors` 带 `client-type: wps-pc`、`client-chan: wps-pc`（`client-chan` 仅校验非空）、`client-ver: 12.1.0.20784` 与 Cookie，返回 HTTP 200 JSON：`Connectors[{Weight,Addr,Protocol:"udp"}]`、`Token`（不透明十六进制临时值，32–40 hex 观察值，已脱敏）、`Timeout:150`、`is_mark_chan:0`。`logintcp.wps.cn/api/v1/connectors` 与 `logintcpnv.wps.cn/api/v1/connectors` 必须带小写 `?protocol=tcp|udp`：200 返回 TCP（:11111）或 UDP（:21111）connector 列表；缺 query 或 `Protocol` 大小写错误返回 400 非 JSON（缺 `LoginReq.Protocol`），POST 返回 404。`GET login_params_tcp.json` / `login_params_udp.json` 返回 200 `{"login_retry_rate":100}`；`public_keys.json` 匿名 200 返回 keys。`push.psvr.wps.cn` 仍只有主机字面量；以上均已反映到 OpenAPI（connector/配置为 verified-live，`/api/v1/pull` 回退保持 native-static），完整帧/握手静态分析见 [07](07-cloudpush-protocol.md)。
- **鉴权相关字面量**：Cookie，`wps_sid_auth=%1;wps_sids_auth=%2`，以及 `auth-key`、`client-type`、`client-ver`、`Auth`、`sid`、`authToken`、`KAuth`、`KCloudChannelEncrypt`；具体值/派生公式未恢复。
- **与同步集成**：`qingbangong.dll` 动态加载 `CloudNotifyManagerInstance`，调用 `KCloudPushBizSdkInstance::registerPush`；推送代理 `KDirectPushMsgAgent`/`KCloudFileoplogAgent`/`KCloudDocAgent`。`ksyncengine.dll` 的 `KSyncEngineNotifySyncTask`、`cloudNotify` 任务类型与 `slot_folderHasChange` 把通知接入同步任务。**因此原生同步拥有真实的服务器推送通道，并保留拉取与离线回退，不能概括为“仅轮询”。**
- **不等于本地通知**：`KQingNotifyServices`（77 个 Thrift 通知方法）与 `\\.\pipe\QingBanGong_LocalPush` 只做本机 IPC 通知，不承载云端长连接。
- **拉取/回退**：`/api/v3/events`、`/api/v3/events/status_info`、`/api/v3/groups/{gid}/events` 也被原生调用；`/api/v1/pull` 为离线回退，`pullInterval` 的语义/位置未定。事件响应实测形状与“未测试 cloudpush”边界见 06。

### 6.7 云同步/普通文件操作异常与恢复

| 场景/错误 | 原生痕迹 | OpenList WPS 驱动当前行为 |
| --- | --- | --- |
| API 业务失败 | `result` 非 ok + `msg`；枚举见 OpenAPI `WpsErrorCode` | `checkAPI` 返回 `result: msg` |
| 上传/提交版本冲突 | 错误索引 2=`fileVerConflict`；`_checkFileVersionConflict` 比较云端 `fver` 与本地；`checkConflictBeforeCommit2Server` 是 yunkit RPC（非已证 HTTP）；`versionConflict2020` 默认 true；`.CONFLICTBK`/`.QINGBACKUP` 字面量 | 驱动上传不参与版本条件；未发现普通 create_update/commit 的明文 baseversion 参数（推断）；普通覆盖由 WPS 服务端语义决定，未实测冲突分支 |
| 同名冲突 | `fileNameConflict`, `Exist`, `duplicated_name_model` | 复制传1；上传由票据服务处理 |
| 空间/大小限制 | `SpaceFull`, `CorpSpaceFull`, `FileSizeLimit_OverLimit`, `entSpaceLimitExceeded`, `maxCloudFileNumLimit` | 透传错误，无本地预检查 |
| 路径/名称非法 | `pathTooLong`, `nameLengthExceed`, `illegalName`, `haveKeywords`, `illegalFile`, `fileNameEmpty`, `fileNameError`, `parentNotFolder`, `FolderNotExists` | WPS禁止隐藏文件上传/重命名，驱动对上传名以`.`开头时临时加`_`前缀，并在最终元数据保留原名限制 |
| 权限/策略拒绝 | `permissionDenied`, `apiCallDeny`, `groupDeny`, `SaveFileOn...ForbidByCurrentIP`, `OperationForFilesForbidByCurrentIP`, `roamingSwitchOff` | 透传；下载仅检查位图 |
| 对象不存在/已删/未上传 | `fileNotExists`, `deleted`, `parentNotExists`, `parentWasDeleted`, `NoSuchUpload`, `fileNotUploaded`, `tryLate` | 透传 |
| 账号/套餐状态 | `userNotLogin`, `notGroupMember`, `groupClosed`, `NotGroupMember`, `AccountUpgrading`, `NotSupportFcsyncUpload`, `serviceUnavailable` | 续期错误保留旧 Cookie 并退避；其他透传 |
| 限流/异步重复 | `apiRateLimitExceede`, HTTP403 `fileTaskDuplicated` | 批量 copy/move/delete 每500ms重试直至非重复错误；没有最大重试次数是现有行为 |
| 上传可恢复性 | 原生 `batch_upload_table.state/errorCode/errorInfo/isAutoResume`、`batchUpload`状态迁移、上传配置`flushDbInterval/uploadConcurrent/dbClearDay`；错误索引 2=`fileVerConflict` 时存在 `checkConflictBeforeCommit2Server` RPC 路径（静态） | Go驱动无断点续传/冲突合并；一次 Put失败需上层重试；冲突 RPC 未实测 |
| 同步任务失败 | `slot_itemUploaded` 32/36空间满延迟重试；`retry upload/rename/move`；`reacquireUrl`/CDN重试；下载`Range`续传与`fileSha1`校验；`canresume`/`CheckRetryUploadIntervalSec`/`error_canretry` | 不适用（OpenList 无后台双向同步引擎） |
| 续期暂时失败 | 原生 `onRequestAuthInfoFinished` 失败30s后重试；`onNotifyRertyUpdateAuthInfo` 快重试/计数 | 30s起指数退避最多15m；保留旧 Cookie；`Drop`取消 |
| 续期会话失效 | 403/userNotLogin/TokenExpired/SessionIDNotExist等 | 记录错误并继续重试；用户需更新 Cookie 后重启存储 |

错误字符串来源：`qingbangong.dll` 上传错误枚举（约 RVA `0x1582c68`）、`ksyncengine.dll` RTTI/日志、`kaccountsdk/kqingaccountsdk` 登录状态、`drivers/wps` 实测。**除 HTTP 400 InvalidArgument/403 userNotLogin/fileTaskDuplicated 等观察值外，枚举字符串到 HTTP 数字码/特定端点的映射尚未逐项验证。**

进一步静态推导：`qingbangong.dll` 错误名查找表 `0x10380f80` 对 `0x11582c68` 的逗号分隔列表按零基索引返回，推断映射：`0 ok,1 uploadError,2 fileVerConflict,3 deleted,4 fileNotExists,5 permissionDenied,6 apiCallDeny,7 entSpaceLimitExceeded,8 pathTooLong,9 parentNotExists,10 parentWasDeleted,11 groupClosed,12 NotGroupMember,13 parentNotFolder,14 MaxFileNumLimit,15 Exist,16 GroupNotExist,17 maxCloudFileNumLimit,18 emptyFile,19 fileSizeLimit,20 InvalidArgument,21 groupDeny,22 FolderNotExists,23 fileNameConflict,24 roamingSwitchOff,25 InvalidAccessid,26 tryLate,27 fileNotUploaded,28 nameLengthExceed,29 illegalName,30 haveKeywords,31 illegalFile,32 SpaceFull,33 apiRateLimitExceede,34 IcbcDirtyData,35 fileNameEmpty,36 CorpSpaceFull,37–40 *ForbidByCurrentIP,41 FileSizeLimit_OverLimit,42 NoSuchUpload,43 noStorageAvailable,44 AccountUpgrading,45 NotSupportFcsyncUpload`。底层存储错误枚举 `0 KSS_rpcError,1 ERR_BAD_PARAMS,2 ERR_SERVER_EXCEPTION,3 ERR_STORAGE_REQUEST_ERROR,4 ERR_INVALID_CUSTOMERID,5 ERR_STORAGE_REQUEST_FAILED,6 ERR_INVALID_UPLOAD_ID`。这些是静态派生索引，HTTP JSON 中实际是字符串还是数字未全量实测；OpenAPI 扩展 `x-wps-research.file-upload-error-codes` 已机器记录。

## 7. 登录授权全模式与流程

### 7.1 模式清单（原生枚举与页面字符串）

`kaccountsdk.dll` 与 `kqingaccountsdk.dll` 暴露的登录模式/页面名称：

- 账号/密码：`Password`、`Password Login`、`WpsAccount`、`accountlogin`。
- 手机号/短信验证码：`PhoneCode`、`phonelogin`、`Second Verify`、短信注册/安全注册。
- WPS App/二维码：`QRcode`、`wpsqrcode_login_type`、`qrcodelogin?accessid=…`、`&qrcode=xiutang`/`wps`、微信扫码回调。
- 微信生态：`WeChat`、`WechatOfficial`、`WeChatBind`、`WeChatBind_UploadFile`、微信小程序/公众号二维码、`weixinRegister/Welcome/Bind/BindResult`。
- 第三方 OAuth：QQ、微信、钉钉、微博、小米、华为、Apple、School Mail/Coremail Edu、慧教云（Huijiao）、微信 OAuthBind。模块出现对应提供方域名。
- 企业/组织：`Company`、`SSO Login`、`LoginMode_SSO`、`LoginMode_Approval`、`OtherLogon`、`OemPackageLogin`、`LoginSNAuth`、`ForceIntranet`、`Work`/企业码 `company_code`；自定义企业域名登录/回跳。
- WPS365 教育/个人：`Education Cloud`/`EduCloud`、`WPS365PlusLogin`、`wpspersonal`、`TempLoginAdvance`/临时/预前缀登录。
- 免密/自动/会话：`AutoLogin`、`SilentLogin`、`trySyncLogin`、`LoginFromWebSite`、`LoginFromLoginInfo/UserInfo`、`onLoginHasWps_sid`、会话 info/fork/exchange。
- Passkey：`accountApi_GetPasskey`、`get_passkey`、`/api/v3/passkey` 返回 `pass_key`；未发现 WebAuthn/FIDO 常量，标准兼容性未知。
- 授权码/PKCE：`grant_authorize_code`（`mode/code_challenge/persistent`）与 `grant_token` 的 `authorization_code/code/code_verifier/public_key/code_sign` 分支，回跳 `code/codeverifier/loopbackurl`。
- 原生登录页与 Cookie 路径（静态 + 匿名可达性）：`kqingaccountsdk.dll` 含 `https://account.wps.cn/v1/accountlogin?hidetitle=true`；2026-12-21 匿名 GET 该官方登录页返回 HTTP 200（仅证明 WebView2 页面可达）。`itk` 的 Path 为 `/passport`，`rtk_p`（以及 `rtk`）为 `/passport/secure`；`cookieCheck` 是可选网页/校验参数，不是原生 SDK 字面量。详见 [02](02-auth-renewal.md) §4.1。

### 7.2 登录流程层级

```text
原生登录窗/内嵌WebView
  ├─ 账号密码/手机短信/QR/第三方OAuth/SSO/Approval/Apple/Passkey
  │       ↓ 用户交互、验证码、二次验证/绑定/多账号选择
  ├─ KNewLoginWin / KWebViewControl / KAuthSignHandler / KAutoRetryLoginMgr
  │       ↓ 取得 authorization code / RandCode / third-party authCode
  ├─ /passport/secure/api/grant_authorize_code 或 /v1/signin/code
  │       ↓ code_challenge/code_verifier/PKCE/code_sign
  ├─ /passport/secure/api/grant_token (authorization_code) 或 /api/session/exchange
  │       ↓ 原生 AuthInfo / KQingController / cookie 注入 CEF
  └─ wps_sid/kso_sid/csrf/cv/exp/nexp/_ku 持久或内存状态
          ↓
     正常运行：grant_token(refresh_token) 定时续期
     可选 OAuth-app 分支（isGetToken=1）：/oauthapi/token → /oauthapi/token/refresh
```

关键分支（静态高置信）：

- kaccountsdk `grant_authorize_code` 使用 `mode/code_challenge/persistent`，回调带 `code/codeverifier` 或 loopbackurl；`grant_token` authorization_code 变体带 `grant_type=authorization_code,code,code_verifier,public_key,code_sign`。
- kqing `LoginWithExtParams` 当 `LoginFlags & 0x10000` 时设 `isGetToken=1`；`onLoginHasWps_sid` 读取该标志决定是否通过 OAuth `/oauthapi/token`/refresh 取得 `access_token`/`refresh_token`，普通会话直接使用 `wps_sid`。
- 旧青丘 OAuth 链：`/v1/signin/code?companyid=1&need_aksk=1&code=&code_type=` → `/oauthapi/token`（form `grant_type=authorization_code&appid&appkey&code`，响应 `result=="0"` + `token.access_token/token.refresh_token/token.expires_in`）→ 后续 refresh（form `appid&appkey&refresh_token`）。
- `/api/session/exchange/` 及 `/p/logout` 使用 WPS-2 签名与固定内嵌客户端标识（不在文档中记录私钥值）。

### 7.3 登录相关状态/错误

`NeedSecondVerify`、`CompanyAccountSuspend`、`SecondVerifyFail`、`SessionIDNotExist`、`InvalidWpssid`、`PopTokenInvalid`、`TokenInvalid`、`InvalidAccount`、`ERROR_AUTO_LOGIN_CHECK_FAIL`、`HaveNotVerify`、`OAuthBind`、`AuthAccountAllLoginned`、`RESULT_OAUTHBIND`、`notSupportBindPhone`、`bindPhoneFailedLogin`、`bindWeChatFail`、`verify failed`、`need_register`、`USERNOTEXISTS`、`USERISBANNED`、`Login time out`、`otherAccountLogined`、`accountUpgraded`。OpenAPI `WpsErrorCode`/`GenericCandidateRequest` 收录。具体 HTTP 状态/响应字段大多未逐项动态验证。

### 7.4 签名/通用请求头（静态）

- `WPS-1`/`WPS-2` 请求签名代码在 kaccountsdk `0x1004c830`：对 body MD5、canonical URI、Content-Type、Date 等组合 SHA1，带 AppId/AppKey；常见头 `Date, Content-MD5, Content-Type, Authorization, Device-Id, Device-Name, Device-Platform, x-client-ver, x-wps-region, x-kso-app-name/version/platform-type/platform-version/device-id/device-name, X-Checksum/X-Resp-Check` 等出现在账户/云模块。
- **WPS-2 公式已确认**（`ksolite.dll!0x102f4550` 核心签名器；包装 `rpcGenerateAuthCodeHeaderDataByApp @0x102f38f0`、`…ByKey @0x102f3a70`；等价构造见 kaccountsdk `0x1004c830`）：

```text
Content-Md5 = lowercase_hex(MD5(body))；空 body 时为空串
Date = RFC1123 GMT
canonical = AppKey + Content-Md5 + Content-Type + Date
Authorization = "WPS-2:" + AppId + ":" + lowercase_hex(SHA1(canonical))
```

该方案与公开 WPS WebOffice 回调签名规范一致。`ksolite.dll!0x102f49f0` 的 Cookie 模式只用 `wps_sid`，不设置 `Authorization`；这就是大量 `/api/v3`、`/api/v5` 文件调用仅 Cookie 可用的原因。账户/青丘模块还出现硬编码 app 标识/密钥用于 session fork/exchange/OAuth refresh，但属客户端内嵌标识，文档不复述具体私钥，也不应当作公开通用凭据。
- ksoftbus 的 HMAC 签名材料（静态观察）：`Authorization: WPS:<keyId>:<base64(hex(HMAC(message,key)))>`；默认分支 key-id `8fd170c3fbb4cd61` / key `01e76a7b3edcaa376be21c275d888cc2`，备用分支 `fdf418ceddae4557` / `6dec7bc7898943c29466eb95d2f1aa3f`。构造器 include `Method,Client-Ver,Client-Type,Content-Type,Date,Cookie` 等并转小写拼接，Qt `QMessageAuthenticationCode::hash` 枚举参数2推断 SHA1；canonical 分隔顺序尚未动态验证。
- qingbangong 通过 `ksolite!rpcGenerateAuthCodeHeaderDataByApp/ByKey`、`rpcGenerateTempStoreHeader` 动态产生 AK/SK/临时存储签名。具体公式部分确认由 `WPS-2` 方案派生，但不同接口是否需要签名、参数拼接顺序/密钥角色不能一概而论。
- **实测结论（驱动相关）**：`grant_token` Cookie+JSON 无需上述签名；`/api/v5/groups`、files、download、upload、folder/batch ops 用 Cookie（驱动现行 UA/JSON）实际成功。其他仅静态候选在调用前应先用有效会话抓包/试探确认方法和签名。

## 8. 驱动可复用性与下一步

### 可直接用于 OpenList（已实现/已验证）

- Cookie 会话定时 `grant_token(refresh_token)` 续期与 Set-Cookie 持久化。
- 企业团队列表 `/api/v5/groups` 与私人空间合并。
- 组内文件列表、签名下载、单文件上传、新建目录、重命名、移动、复制、删除。

### 可继续实现（协议候选，需逐项实测）

- 原生完整上传：秒传策略/快速上传、分块/合并、fcsync_update、uploadPing、版本冲突前检查。
- 事件增量拉取：`/api/v3/events`、`/api/v3/groups/{gid}/events` 与 `/api/v3/events/status_info` 已完成 2026-12-21 live 形状验证（组/全局事件支持 `offset`/`count` 且新→旧），可作为驱动的轻量变更感知；实测类型仅 `file_create/file_delete/file_update`，非穷举。原生 `cloudpushsdk` 的 connector/配置 HTTP 已 live 验证，但持久加密 TCP/UDP 通道仍未 live 验证，暂不直接复用。
- 回收站/历史/收藏/搜索/共享权限高级管理。
- 云同步状态只读查询：需要原生 Thrift 或私有 HTTP `/drive/v1/user/sync/...` 实测；不能在 Go 进程直接使用内存 Cookie 更新回调。

### 备选接入

1. **同步根文件系统适配器（Windows 桌面）**：把 WPS 已挂载 `WPS Cloud Files\<uid>`/`WPSDrive\<uid>` 当成普通目录，由 WPS 客户端负责登录、续期、同步、冲突。优点即插即用；缺点依赖本机已登录桌面客户端、非无头、文件可能是占位符需水合，不适合作为服务器通用驱动。
2. **本机 Thrift 桥**：单独 x86 helper 加载/实现 Thrift、调用 `_Thrift_Qing_IPC_<user>` 的 `getLoginInfo/getSyncFolderInfo/getInfoList` 等。需恢复字段 ID、TAsync framing、处理版本差异/ACL；目前探针未完成 RPC 往返，风险高。
3. **kwpsserver HTTPS 4709**：适合原生命令/loopback 登录桥，不是文件传输主接口；`sign/ks_local_token` 算法未知。
4. **OpenList 纯 HTTP 驱动**：最适合当前项目；用提供 Cookie 的后端续期和私有 REST。它是 WPS 客户端/网页实际使用的协议，但属于内部未承诺稳定接口，版本升级须回归。

## 9. 测试与临时影响

- 静态逆向只对临时副本/进程模块只读；未修改 WPS 安装、注册表（除 IDAPython 配置指向已安装的 bundled Python）或运行中客户端数据。
- 同用户打开 named pipe/loopback 只读探测，未发送文件操作；没有成功 RPC 往返，因此未改变同步根。
- 真实 WPS 写入实验仅发生在前面团队文档验证阶段：临时文件夹/文件创建、上传、改名、复制、移动、删除；已清理，根目录恢复原三项，可能留下回收站项。
- 本地临时研究目录、Cookie 副本与下载的 Go 工具链在交付前清理；仓库仅保留驱动代码、测试和脱敏文档。
