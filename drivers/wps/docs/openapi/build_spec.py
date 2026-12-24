#!/usr/bin/env python3
"""Build the evidence-annotated WPS protocol OpenAPI document.

Only Python's standard library plus PyYAML are required. The output is
OpenAPI 3.0.3 so it can be loaded by Swagger UI, Redoc, Postman, or
openapi-spec-validator.
"""
from __future__ import annotations

import sys
from pathlib import Path

import yaml

OUT = Path(__file__).with_name("wps-native-openapi.yaml")


def schema_ref(name: str) -> dict:
    return {"$ref": "#/components/schemas/" + name}


def response_ref(name: str) -> dict:
    return {"$ref": "#/components/responses/" + name}


def json_body(schema: dict) -> dict:
    return {"application/json": {"schema": schema}}


def form_body(schema: dict) -> dict:
    return {"application/x-www-form-urlencoded": {"schema": schema}}


def query(name: str, description: str, required: bool = False, schema: str = "string") -> dict:
    return {
        "name": name,
        "in": "query",
        "required": required,
        "description": description,
        "schema": {"type": schema},
    }


def path_param(name: str, description: str) -> dict:
    return {
        "name": name,
        "in": "path",
        "required": True,
        "description": description,
        "schema": {"type": "string"},
    }


def header_param(name: str, description: str, required: bool = False) -> dict:
    return {
        "name": name,
        "in": "header",
        "required": required,
        "description": description,
        "schema": {"type": "string"},
    }


def consent_cookie(name: str, description: str) -> dict:
    return {"type": "apiKey", "in": "cookie", "name": name, "description": description}


SERVERS = {
    "drive": {"url": "https://drive.wps.cn", "description": "WPS personal drive / legacy client API host"},
    "v365": {"url": "https://365.kdocs.cn/3rd/drive", "description": "WPS365 enterprise drive prefix (observed live)"},
    "root365": {"url": "https://365.kdocs.cn", "description": "WPS365 enterprise root / 3rd-party plus APIs"},
    "account_kdocs": {"url": "https://account.kdocs.cn", "description": "Account service for kdocs.cn sessions (observed live)"},
    "account_wps": {"url": "https://account.wps.cn", "description": "Account service for wps.cn sessions"},
    "qr": {"url": "https://qr.wps.cn", "description": "QR-code authorization host (static string in kqingaccountsdk.dll)"},
    "qing": {"url": "https://qing.wps.cn", "description": "Qing / cloud sync service host"},
    "roaming": {"url": "https://roaming.wps.cn", "description": "Roaming document host"},
    "com": {"url": "https://drive.wps.com", "description": "International-domain variant observed in cfgs/domain_qing.cfg"},
    "plussvr": {"url": "https://plussvr.wps.cn", "description": "WPS Plus service host (observed in native account SDK string tables)."},
    "httpdns1": {"url": "http://120.92.33.171", "description": "Hard-coded WPS HTTPDNS endpoint (plain HTTP, signed form POST)."},
    "httpdns2": {"url": "http://159.138.83.72", "description": "Backup WPS HTTPDNS endpoint (plain HTTP, signed form POST)."},
    "telemetry_dyn": {"url": "http://dyn.wps.cn", "description": "wpscloudsvrimp dynamic telemetry/config host."},
    "telemetry_ic": {"url": "http://ic.wps.cn", "description": "wpscloudsvrimp info/ads/config host."},
    "push_login_psvr": {"url": "https://login.psvr.wps.cn", "description": "cloudpushsdk connector host; GET /api/v1/connectors live-verified HTTP200 JSON on 2026-12-21."},
    "push_logintcp": {"url": "https://logintcp.wps.cn", "description": "cloudpushsdk TCP connector host; live GET /api/v1/connectors?protocol=tcp|udp returned HTTP200 on 2026-12-21. Missing lowercase protocol query returns 400 non-JSON missing LoginReq.Protocol."},
    "push_logintcpnv": {"url": "https://logintcpnv.wps.cn", "description": "cloudpushsdk TCP connector host variant; live GET /api/v1/connectors?protocol=tcp|udp returned HTTP200 on 2026-12-21. Missing lowercase protocol query returns 400 non-JSON missing LoginReq.Protocol."},
    "push": {"url": "https://push.psvr.wps.cn", "description": "Push service host literal from cloudpushsdk; no path recovered and no live connection attempted."},
    "login_cdn": {"url": "https://login.wpscdn.cn", "description": "Host for cloudpushsdk configs; login_params_tcp/udp returned 200 {login_retry_rate:100} and public_keys returned 200 keys (anonymous) on 2026-12-21."},
}

SPEC = {
    "openapi": "3.0.3",
    "info": {
        "title": "WPS 365 native client protocol (reverse-engineered)",
        "version": "12.1.0.20784-research.4",
        "description": (
            "Evidence-annotated catalogue of WPS account, drive, team-document and synchronization HTTP interfaces. "
            "It is intended for protocol research and OpenList driver development, not as a claim that every route is a supported public API. "
            "Each operation carries x-evidence, x-confidence and x-runtime-validation. "
            "Operations tagged 'verified-live' were exercised against the tenant using the user's session; other routes are static candidates "
            "extracted from installed binaries. For static-only operations HTTP verbs and schemas may be inferred; treat them as hypotheses to verify."
        ),
        "license": {"name": "Research documentation for this repository"},
    },
    "servers": [SERVERS["drive"], SERVERS["v365"], SERVERS["account_kdocs"], SERVERS["account_wps"]],
    "security": [{"wpsCookies": []}],
    "tags": [
        {"name": "Auth & Token", "description": "Account SDK login, logout, session and token renewal."},
        {"name": "OAuth & Login Methods", "description": "WPS365/Qing OAuth, QR, passkey and third-party authorization endpoints."},
        {"name": "Groups & Teams", "description": "Personal spaces, enterprise/team groups and membership."},
        {"name": "Files & Folders", "description": "Browse, stat, create, rename, copy, move, remove and recover files/folders."},
        {"name": "Upload", "description": "Upload tickets, rapid upload, block upload, metadata/commit and progress."},
        {"name": "Download & Preview", "description": "Download URL issuance, preview, thumbnails and history download."},
        {"name": "Links & Permissions", "description": "Share links, collaborator/permission and ACL operations."},
        {"name": "Favorites Tags Search", "description": "Star/favorite, labels and search."},
        {"name": "Sync & Roaming", "description": "Sync-folder binding, desktop sync, roaming and change events."},
        {"name": "Devices & Transfer", "description": "Device registration, local transfer, SoftBus relay and file-transfer tasks."},
        {"name": "Spaces & Account Info", "description": "Storage usage, licenses, company/user information."},
        {"name": "Auxiliary Network & Telemetry", "description": "HTTPDNS, telemetry and other auxiliary native-client services."},
        {"name": "Native Push", "description": "cloudpushsdk connector/config HTTP endpoints live-verified 2026-12-21; persistent encrypted TCP/UDP push channel itself was not live-tested."},
    ],
    "paths": {},
    "components": {},
    "x-wps-research": {
        "target": {"product": "WPS Office 12.1.0.20784", "edition": "wps365_edu"},
        "confidence-levels": {
            "verified-live": "Exercised against the real service; response schemas from observed payloads or driver code.",
            "driver-verified": "Implemented in OpenList WPS driver and exercised live or by unit tests.",
            "driver-code": "Present in existing OpenList WPS driver source; not independently exercised during this research round.",
            "native-static": "Literal path present in installed native binary(s); HTTP verb/schema inferred when not explicitly verified.",
            "web-static": "Present in kdocs frontend JavaScript.",
            "inferred-path": "Route itself is assembled or inferred from naming evidence rather than a confirmed literal; verify before use.",
            "hypothesis": "Working hypothesis/candidate not confirmed as a literal or live route.",
        },
        "native-ipc": {
            "transport": [
                r"\\.\pipe\_Thrift_Qing_IPC_", r"\\.\pipe\_Thrift_Qing_IPC_2_",
                r"\\.\pipe\_#_QingBanGong_Server_#_", "loopback TCP 127.0.0.1:4709 (kwpsserver bridge)",
            ],
            "kwpsserver": {"tls": "TLS 1.3 successful", "unauthenticated_response": {"http_status": 400, "json": {"api_ver": "1.0", "call_status": "error", "error_code": 5, "error_msg": "sign lost", "result": {}}}},
            "thrift_services": {"KQingServices_pargs_records": 322, "KQingServices_distinct_named_results": 246, "KQingNotifyServices_methods": 77, "KQingServices2_methods": 23, "KQingClientReverseServices_methods": 10},
            "qingbangong_registered_ipc_methods": 170,
            "qingipc_proxy_distinct_tokens": 250,
            "note": "Local IPC/Thrift is not HTTP and is documented in ../03-file-ops-and-sync.md plus ../05-ipc-method-catalogue.md; this OpenAPI file models HTTP-family operations only, including loopback-independent auxiliary HTTP services.",
        },
    },
}
USED_IDS: set[str] = set()

SPEC["x-wps-research"]["file-upload-error-codes"] = {
    "mapping_basis": "Zero-based index returned by qingbangong.dll error-name lookup at RVA 0x10380f80 over comma list at RVA 0x11582c68; derived statically, numeric HTTP wire representation not live-verified.",
    "codes": {
        0: "ok", 1: "uploadError", 2: "fileVerConflict", 3: "deleted", 4: "fileNotExists", 5: "permissionDenied", 6: "apiCallDeny",
        7: "entSpaceLimitExceeded", 8: "pathTooLong", 9: "parentNotExists", 10: "parentWasDeleted", 11: "groupClosed", 12: "NotGroupMember",
        13: "parentNotFolder", 14: "MaxFileNumLimit", 15: "Exist", 16: "GroupNotExist", 17: "maxCloudFileNumLimit", 18: "emptyFile",
        19: "fileSizeLimit", 20: "InvalidArgument", 21: "groupDeny", 22: "FolderNotExists", 23: "fileNameConflict", 24: "roamingSwitchOff",
        25: "InvalidAccessid", 26: "tryLate", 27: "fileNotUploaded", 28: "nameLengthExceed", 29: "illegalName", 30: "haveKeywords",
        31: "illegalFile", 32: "SpaceFull", 33: "apiRateLimitExceede", 34: "IcbcDirtyData", 35: "fileNameEmpty", 36: "CorpSpaceFull",
        37: "SaveFileOnCorpForbidByCurrentIP", 38: "SaveFileOnGroupForbidByCurrentIP", 39: "SaveFileOnSpecifiedCorpOnlyByCurrentIP",
        40: "OperationForFilesForbidByCurrentIP", 41: "FileSizeLimit_OverLimit", 42: "NoSuchUpload", 43: "noStorageAvailable",
        44: "AccountUpgrading", 45: "NotSupportFcsyncUpload",
    },
    "storage-layer-codes": {"0": "KSS_rpcError", "1": "ERR_BAD_PARAMS", "2": "ERR_SERVER_EXCEPTION", "3": "ERR_STORAGE_REQUEST_ERROR", "4": "ERR_INVALID_CUSTOMERID", "5": "ERR_STORAGE_REQUEST_FAILED", "6": "ERR_INVALID_UPLOAD_ID"},
}
SPEC["x-wps-research"]["signing"] = {
    "WPS-2": {"formula": "Authorization = 'WPS-2:' + AppId + ':' + lowercase_hex(SHA1(AppKey + Content-Md5 + Content-Type + Date)); Content-Md5 = lowercase_hex(MD5(body)), empty for empty body; Date = RFC1123 GMT", "native": ["kaccountsdk.dll 0x1004C830", "ksolite.dll 0x102F4550, wrappers 0x102F38F0/0x102F3A70"], "usage": "Native account/app-signed requests; Cookie-mode drive calls observed from OpenList do not require WPS-2."},
    "softbus": {"format": "Authorization: WPS:<key-id>:<base64(hex(HMAC(message, static-key)))>", "key_ids": ["8fd170c3fbb4cd61", "fdf418ceddae4557"], "status": "Hard-coded native signer material recovered from ksoftbus.dll; canonical message ordering and hash enum2=SHA1 still need runtime confirmation.", "keys_note": "Static app-level identifiers, not user credentials; see 03-file-ops-and-sync.md."},
    "grant_token": {"signing_required": False, "observed": "Cookie + JSON application/json succeeded live; native builder attaches no WPS-2 header."},
}
SPEC["x-wps-research"]["native-push"] = {
    "status": "connector and config HTTP endpoints live-verified 2026-12-21; persistent TCP/UDP channel handshake, packet capture and channel decryption were NOT performed",
    "module": {
        "path": "addons\\cloudpushsdk\\cloudpushsdk.dll",
        "size_bytes": 458112,
        "sha256": "c4dfcf3a193626370d51bebde21eb73a619cfa2af698a059e137fdf1c27f4ceb",
    },
    "transport": "Persistent encrypted TCP/UDP channel built on QAbstractSocket. KCloudNotifyManagerPrivate::_initPushConnection manages KConnection; connectToServer/onReadyRead/reconnect and heartbeat handling show a long-lived connection rather than one-shot HTTP polling. KAuth/KCloudChannelEncrypt are the channel encryption/auth symbols; exact wire format and crypto algorithm are not recovered.",
    "symbols": [
        "KCloudNotifyManagerPrivate::_initPushConnection", "KConnection::connectToServer", "KConnection::onReadyRead",
        "KConnection::reconnect", "heartbeat", "KAuth", "KCloudChannelEncrypt",
        "KCloudPushBizSdkInstance::registerPush", "CloudNotifyManagerInstance",
        "KDirectPushMsgAgent", "KCloudFileoplogAgent", "KCloudDocAgent",
        "KSyncEngineNotifySyncTask", "cloudNotify", "slot_folderHasChange",
    ],
    "connector_endpoints": [
        "https://login.psvr.wps.cn/api/v1/connectors (default/legacy; returns UDP connectors)",
        "https://logintcp.wps.cn/api/v1/connectors?protocol=tcp|udp (lowercase protocol query required)",
        "https://logintcpnv.wps.cn/api/v1/connectors?protocol=tcp|udp (lowercase protocol query required)",
    ],
    "push_host": "push.psvr.wps.cn",
    "config_urls": [
        "https://login.wpscdn.cn/params/login_params_tcp.json",
        "https://login.wpscdn.cn/params/login_params_udp.json",
        "https://login.wpscdn.cn/params/public_keys.json",
    ],
    "auth_material_names": ["Cookie", "wps_sid_auth=%1;wps_sids_auth=%2", "auth-key", "client-type", "client-ver", "Auth", "sid", "authToken"],
    "qingbangong_integration": [
        "qingbangong.dll dynamically resolves CloudNotifyManagerInstance and calls KCloudPushBizSdkInstance::registerPush.",
        "Push agents KDirectPushMsgAgent, KCloudFileoplogAgent and KCloudDocAgent bridge push messages into cloud-doc/file-oplog handling.",
    ],
    "ksyncengine_integration": ["KSyncEngineNotifySyncTask", "cloudNotify task type", "slot_folderHasChange"],
    "pull_and_fallback": {
        "pull_apis_also_called_by_native": ["/api/v3/events", "/api/v3/events/status_info", "/api/v3/groups/{group_id}/events"],
        "offline_fallback": "/api/v1/pull",
        "literal": "pullInterval",
        "note": "Native sync therefore uses a real server push channel plus pull APIs and an offline fallback; it is not polling-only.",
    },
    "local_ipc_distinction": "KQingNotifyServices (77 methods) and the QingBanGong_LocalPush named pipe are local IPC only and are not the cloudpushsdk network transport.",
    "live_probe_2026_12_21": {
        "login_psvr_connectors": {"status": 200, "url": "https://login.psvr.wps.cn/api/v1/connectors", "method": "GET", "request_headers": {"client-type": "wps-pc", "client-chan": "wps-pc", "client-ver": "12.1.0.20784", "Cookie": "<session cookie, redacted>"}, "response_shape": {"Connectors": [{"Weight": "integer", "Addr": "string", "Protocol": "udp"}], "Token": "opaque hex token (32-40 hex observed across hosts); redacted", "Timeout": 150, "is_mark_chan": 0}, "notes": "client-chan only checks non-empty; login.psvr ignores protocol query and returns UDP connectors. Token is ephemeral and must not be logged."},
        "logintcp_connectors": {"status": 200, "urls": ["https://logintcp.wps.cn/api/v1/connectors?protocol=tcp", "https://logintcp.wps.cn/api/v1/connectors?protocol=udp"], "notes": "Lowercase protocol query required; returns three tcp (:11111) or udp (:21111) connectors with opaque token, Timeout 150, is_mark_chan 0. Missing/wrong-case query or POST returns 400/404 non-JSON/404."},
        "logintcpnv_connectors": {"status": 200, "urls": ["https://logintcpnv.wps.cn/api/v1/connectors?protocol=tcp", "https://logintcpnv.wps.cn/api/v1/connectors?protocol=udp"], "notes": "Same shape as logintcp in live probe; current DNS/gateway results identical."},
        "login_params_tcp": {"status": 200, "url": "https://login.wpscdn.cn/params/login_params_tcp.json", "body": {"login_retry_rate": 100}},
        "login_params_udp": {"status": 200, "url": "https://login.wpscdn.cn/params/login_params_udp.json", "body": {"login_retry_rate": 100}},
        "public_keys": {"status": 200, "url": "https://login.wpscdn.cn/params/public_keys.json", "notes": "Anonymous GET returned 200 with keys; key names/values not reproduced."},
        "negative_connector_requests": {"logintcp/logintcpnv without lowercase protocol query": "HTTP400 non-JSON missing LoginReq.Protocol (x-kso-auth-status: notLogin); protocol=Protocol uppercase also 400", "POST logintcp/api/v1/connectors JSON Protocol": "HTTP404 404 page not found", "missing headers": "400 client-type/client-ver/client-chan required in order; missing wps_sid Cookie returns 401"},
        "persistent_channel": "Not live-tested: no socket handshake, heartbeat capture or KCloudChannelEncrypt decryption. Live connector response had no EncryptInfo.",
    },
    "open_questions": [
        "login.psvr and logintcp/logintcpnv connector GETs are live-verified (logintcp* need lowercase ?protocol=tcp|udp); host selection/fallback policy remains unverified.",
        "No path was recovered for push.psvr.wps.cn.",
        "Encrypted channel framing, KAuth/KCloudChannelEncrypt algorithms, heartbeat interval and reconnect/backoff values were not live-tested; static protocol analysis is in ../07-cloudpush-protocol.md.",
        "Timeout:150 units, is_mark_chan semantics, EncryptInfo/AlgorithmType handling and actual TCP/UDP session establishment remain unverified; live connector responses contained no EncryptInfo.",
    ],
    "detailed_report": "../07-cloudpush-protocol.md",
}
SPEC["x-wps-research"]["native-login"] = {
    "login_url": "https://account.wps.cn/v1/accountlogin?hidetitle=true",
    "login_url_source": "kqingaccountsdk.dll literal (native-static).",
    "webview2_anonymous_probe": "Anonymous read-only GET of the official login URL returned HTTP200 on 2026-12-21; this proves the WebView2 login page is reachable, not that a login was completed.",
    "refresh_host_live": "account.wps.cn was the only host that refreshed a complete native .wps.cn session; account.kdocs.cn remains usable for islogin.",
    "cookie_paths": {
        "root": ["wps_sid", "kso_sid", "csrf", "cv", "exp", "nexp", "_ku"],
        "/passport": ["itk"],
        "/passport/secure": ["rtk", "rtk_p"],
    },
    "cookieCheck": "Optional web/validation parameter; not a native kaccountsdk/kqingaccountsdk literal and not required by the observed native login/refresh contract.",
}
SPEC["x-wps-research"]["conflict-version"] = {
    "status": "native-static/derived; conflict handling was not dynamically exercised. Keep static facts separate from inferences.",
    "error-code-index": {"2": "fileVerConflict", "23": "fileNameConflict", "index_basis": "Zero-based lookup over qingbangong.dll upload error-name string list; mapping is derived statically."},
    "static-observations": [
        "KQingAsynUploaderBase::_checkFileVersionConflict exists and compares cloud fver with the local version.",
        "checkConflictBeforeCommit2Server is a yunkitapi clouddoc.* RPC name; it is not verified as an HTTP route or payload.",
        "Binary strings include .CONFLICTBK, .QINGBACKUP, conflict UI/RPC strings, and versionConflict2020 (default true).",
        "No plain baseversion/base_version/baseVersion literal was found in the inspected binaries.",
        "fver was not found in the ordinary create_update/commit payload field lists; those payload lists already contain other fields such as fname/parentid/groupid.",
        "File-lock IPC names getFileLock/addFileLock/updateFileLock/removeFileLock/getFileShalConflictAndFileLock are present in qingbangong.",
    ],
    "inferences": [
        "Ordinary create_update/commit likely do not carry a plain base-version optimistic-lock parameter; a version conflict may be detected by a separate pre-commit RPC/feature.",
        "The file-lock IPC surface is more likely for online-document collaboration than a generic sync-folder mutex.",
        "versionConflict2020 defaulting true suggests the feature is enabled by default, but trigger conditions and server semantics are not tested.",
    ],
    "not-verified": [
        "No live upload was forced into fileVerConflict/fileNameConflict and no conflict UI/RPC flow was exercised.",
        "Whether any HTTP create_update/commit request accepts an undocumented version field remains unknown.",
        "The .CONFLICTBK and .QINGBACKUP suffixes are observed literals; their creation/rename/cleanup behavior is not dynamically verified.",
    ],
}


def add(path: str, method: str, op_id: str, tag: str, summary: str, *, description: str = "",
        servers: list[str] | None = None, params: list[dict] | None = None, body: dict | None = None,
        body_required: bool = True, response_schema: str | None = None, response_desc: str = "Observed success response",
        responses: dict | None = None, confidence: str = "native-static", evidence: list[str] | None = None,
        runtime: str = "not exercised by this research", extensions: dict | None = None, security=None):
    if op_id in USED_IDS:
        raise ValueError("duplicate operationId " + op_id)
    USED_IDS.add(op_id)
    op = {"tags": [tag], "summary": summary, "operationId": op_id}
    if description:
        op["description"] = description
    if servers:
        op["servers"] = [SERVERS[s] for s in servers]
    if security is not None:
        op["security"] = security
    if params:
        op["parameters"] = params
    if body is not None:
        op["requestBody"] = {"required": body_required, "content": body}
    if responses is None:
        schema_name = response_schema or "NativeFreeformResponse"
        responses = {"200": {"description": response_desc, "content": json_body(schema_ref(schema_name))}}
    # All business operations can fail with the common WPS JSON error envelope.
    responses = dict(responses)
    responses.setdefault("default", response_ref("WpsErrorResponse"))
    op["responses"] = responses
    op["x-confidence"] = confidence
    op["x-evidence"] = evidence or []
    op["x-runtime-validation"] = runtime
    if extensions:
        op.update(extensions)
    SPEC["paths"].setdefault(path, {})[method.lower()] = op


def generic_response_summary() -> dict:
    return {"description": "Static candidate; response body was not runtime-validated. Expect WPS JSON envelope result/msg/data or operation-specific fields."}


def candidate(path: str, method: str, op_id: str, tag: str, summary: str, evidence: str, *,
              servers: list[str] | None = None, params: list[dict] | None = None, form: dict | None = None,
              json_schema: dict | None = None, response_schema: str | None = None, description: str = "",
              confidence: str = "native-static", runtime: str = "not exercised by this research"):
    # Correct confidence labels for routes whose provenance differs from the default.
    if op_id in {"archivesNameList", "archivesExtract", "permissionsAdminSettingGet", "permissionsAdvancedGet", "permissionsAdvancedPut", "uploadPreCheck"}:
        confidence = "web-static"
    elif op_id in {"groupsMembers"}:
        confidence = "inferred-path"
    elif op_id in {"uploadProgressByFile", "spacesUserLicenseV5", "filesPathFullpathV5"}:
        confidence = "hypothesis"
    if op_id == "authCheck":
        runtime = "probe POST without matching CSRF returned HTTP403 result=csrfRequire; a fully successful authenticated call was not exercised"
    add(path, method, op_id, tag, summary, description=description, servers=servers or ["drive", "v365"], params=params,
        body=form_body(form) if form is not None else (json_body(json_schema) if json_schema is not None else None),
        response_schema=response_schema, confidence=confidence, runtime=runtime,
        evidence=[evidence], extensions={"x-http-method-confidence": "inferred unless stated in evidence"})


SCHEMAS = {
    "FreeformObject": {"type": "object", "additionalProperties": True},
    "NativeFreeformResponse": {
        "type": "object", "additionalProperties": True,
        "description": "WPS replies are JSON objects, often {result:'ok',...}. Only fields proven by static evidence are named in specific schemas; unknown fields remain permitted.",
    },
    "ApiResult": {
        "type": "object",
        "properties": {"result": {"type": "string", "examples": ["ok"]}, "msg": {"type": "string"}},
        "additionalProperties": True,
    },
    "ErrorResponse": {
        "type": "object",
        "required": ["result"],
        "properties": {"result": {"type": "string", "description": "Machine-readable error key.", "examples": ["userNotLogin", "InvalidArgument", "fileVerConflict"]}, "msg": {"type": "string", "description": "Human-readable or localized message."}},
        "additionalProperties": True,
    },
    "RefreshTokenRequest": {
        "type": "object", "required": ["grant_type"], "additionalProperties": False,
        "properties": {"grant_type": {"type": "string", "enum": ["refresh_token"], "description": "The native client serializes exactly {\"grant_type\":\"refresh_token\"} without whitespace."}},
    },
    "GrantTokenCodeRequest": {
        "type": "object", "required": ["grant_type", "code"], "additionalProperties": True,
        "description": "Second native grant_token variant built by kaccountsdk at VA 0x1004E880 for authorization_code secure-login exchange; JSON keys include grant_type, code, code_verifier, public_key and code_sign.",
        "properties": {"grant_type": {"type": "string", "enum": ["authorization_code"]}, "code": {"type": "string"}, "code_verifier": {"type": "string"}, "public_key": {"type": "string"}, "code_sign": {"type": "string"}},
    },
    "GrantTokenResponse": {
        "type": "object", "required": ["result"], "properties": {"result": {"type": "string", "enum": ["ok"]}, "data": {"type": "object", "description": "Older mixed/root-only cookie shape is {}. Fresh complete password-login session returns jwk (a JWT-like 168-char value in live observation); data.hints='upgraded' selects native switch-account flow. Driver currently ignores jwk and continues cookie rotation successfully.", "properties": {"jwk": {"type": "string"}, "hints": {"type": "string"}}, "additionalProperties": True}},
        "additionalProperties": True,
    },
    "LoginState": {
        "type": "object",
        "description": "GET /api/v3/islogin observed fields (plus result).",
        "properties": {
            "result": {"type": "string"}, "account_num": {"type": "integer"}, "companyid": {"type": "integer", "format": "int64"},
            "current_companyid": {"type": "integer", "format": "int64"}, "is_company_account": {"type": "boolean"}, "is_plus": {"type": "boolean"},
            "loginmode": {"type": "string"}, "userid": {"type": "integer", "format": "int64"},
        },
        "additionalProperties": True,
    },
    "WpsAuthCookie": {
        "type": "string", "description": "Cookie names observed for a logged-in session include wps_sid, kso_sid, csrf, cv, uid, cid, _ku, exp, nexp, wpsua and env. Cookie values are never included in this document."
    },
    "WpsErrorCode": {
        "type": "string",
        "description": "Error result strings statically extracted from qingbangong.dll adjacent to upload/file logic. Numeric index mapping for file/upload codes is recorded in x-wps-research.file-upload-error-codes (derived statically); exact HTTP wire representation per endpoint is not fully established.",
        "enum": ["ok", "uploadError", "fileVerConflict", "deleted", "fileNotExists", "permissionDenied", "apiCallDeny", "ApiAccessDenied", "LicenseNotFound", "illegalFname", "entSpaceLimitExceeded", "pathTooLong", "parentNotExists", "parentWasDeleted", "groupClosed", "NotGroupMember", "parentNotFolder", "MaxFileNumLimit", "Exist", "GroupNotExist", "maxCloudFileNumLimit", "emptyFile", "fileSizeLimit", "InvalidArgument", "groupDeny", "FolderNotExists", "fileNameConflict", "roamingSwitchOff", "InvalidAccessid", "tryLate", "fileNotUploaded", "nameLengthExceed", "illegalName", "haveKeywords", "illegalFile", "SpaceFull", "apiRateLimitExceede", "IcbcDirtyData", "fileNameEmpty", "CorpSpaceFull", "SaveFileOnCorpForbidByCurrentIP", "SaveFileOnGroupForbidByCurrentIP", "SaveFileOnSpecifiedCorpOnlyByCurrentIP", "OperationForFilesForbidByCurrentIP", "FileSizeLimit_OverLimit", "NoSuchUpload", "noStorageAvailable", "AccountUpgrading", "NotSupportFcsyncUpload", "notGroupMember", "userNotLogin", "serviceUnavailable", "fileTaskDuplicated", "InvalidGrant", "TokenExpired", "InvalidWpssid", "PopTokenInvalid", "TokenInvalid", "SessionIDNotExist", "NeedSecondVerify", "CompanyAccountSuspend", "SecondVerifyFail", "InvalidAccount", "ERROR_AUTO_LOGIN_CHECK_FAIL", "HaveNotVerify", "OAuthBind", "AuthAccountAllLoginned", "notSupportBindPhone", "bindPhoneFailedLogin", "bindWeChatFail", "verify failed", "need_register", "RESULT_OAUTHBIND", "USERNOTEXISTS", "USERISBANNED", "Login time out", "csrfRequire"],
    },
    "Group": {
        "type": "object", "required": ["group_id", "name"],
        "properties": {"company_id": {"type": "integer", "format": "int64"}, "group_id": {"type": "integer", "format": "int64"}, "name": {"type": "string"}, "type": {"type": "string", "examples": ["corpspecial", "corptmp", "corpnormal"]}},
        "additionalProperties": True,
    },
    "TeamGroup": {
        "type": "object", "required": ["id", "name"],
        "properties": {
            "id": {"type": "integer", "format": "int64"}, "applyid": {"type": "integer", "format": "int64"}, "corpid": {"type": "integer", "format": "int64"},
            "name": {"type": "string"}, "type": {"type": "string", "examples": ["normal"]}, "ctime": {"type": "integer", "format": "int64"}, "mtime": {"type": "integer", "format": "int64"},
            "user_role": {"type": "string", "examples": ["creator"]}, "secure": {"type": "boolean"}, "group_type": {"type": "string", "examples": ["corpnormal"]},
            "admin_file_perm": {"type": "boolean"}, "forbid_flag": {"type": "boolean"}, "external_type": {"type": "integer"}, "allotee_id": {"type": "integer", "format": "int64"}, "allotee_type": {"type": "string"},
        },
        "additionalProperties": True,
    },
    "AllGroupEntry": {"type": "object", "description": "GET /api/v3/groups mixes private and team entries using id/group_type fields; enterprise private endpoint instead uses group_id/company_id.", "properties": {"id": {"type": "integer", "format": "int64"}, "group_id": {"type": "integer", "format": "int64"}, "name": {"type": "string"}, "type": {"type": "string"}, "group_type": {"type": "string"}, "corpid": {"type": "integer", "format": "int64"}, "company_id": {"type": "integer", "format": "int64"}, "user_role": {"type": "string"}, "member_count": {"type": "integer"}}, "additionalProperties": True},
    "GroupsEnvelope": {"type": "object", "properties": {"groups": {"type": "array", "items": schema_ref("Group")}, "result": {"type": "string"}}, "additionalProperties": True},
    "AllGroupsEnvelope": {"type": "object", "properties": {"groups": {"type": "array", "items": schema_ref("AllGroupEntry")}, "has_next": {"type": "boolean"}, "result": {"type": "string"}}, "additionalProperties": True},
    "TeamGroupsEnvelope": {"type": "object", "properties": {"groups": {"type": "array", "items": schema_ref("TeamGroup")}, "result": {"type": "string"}}, "additionalProperties": True},
    "FilePermissions": {
        "type": "object", "description": "Live ACL bitset fields; 0/1 values observed.",
        "properties": {k: {"type": "integer"} for k in ["comment", "copy", "copy_content", "delete", "download", "history", "manage_link", "manage_perm", "move", "new_empty", "print", "read", "rename", "saveas", "secret", "share", "update", "upload"]},
        "additionalProperties": True,
    },
    "FileInfo": {
        "type": "object", "required": ["id", "fname", "ftype"],
        "properties": {
            "id": {"type": "integer", "format": "int64"}, "groupid": {"type": "integer", "format": "int64"}, "parentid": {"type": "integer", "format": "int64"},
            "fname": {"type": "string"}, "fsize": {"type": "integer", "format": "int64"}, "ftype": {"type": "string", "examples": ["file", "folder", "sharefile"]},
            "ctime": {"type": "integer", "format": "int64", "description": "Unix seconds"}, "mtime": {"type": "integer", "format": "int64", "description": "Unix seconds"},
            "store": {"type": "integer"}, "storeid": {"type": "string"}, "fver": {"type": "integer", "format": "int64"}, "fsha": {"type": "string"}, "deleted": {"type": "boolean"},
            "creator": {"$ref": "#/components/schemas/UserBrief"}, "modifier": {"$ref": "#/components/schemas/UserBrief"}, "admin_file_perm": {"type": "boolean"},
            "file_perms_acl": schema_ref("FilePermissions"), "self_perm_flag": {"type": "boolean"},
        },
        "additionalProperties": True,
    },
    "UserBrief": {"type": "object", "properties": {"id": {"type": "integer", "format": "int64"}, "name": {"type": "string"}, "avatar": {"type": "string"}, "corpid": {"type": "integer", "format": "int64"}}, "additionalProperties": True},
    "FilesEnvelope": {
        "type": "object", "required": ["files"],
        "properties": {"files": {"type": "array", "items": schema_ref("FileInfo")}, "next_filter": {"type": "string", "examples": ["file"]}, "next_offset": {"type": "integer", "description": "-1 terminates pagination."}, "result": {"type": "string"}},
        "additionalProperties": True,
    },
    "RenameRequest": {"type": "object", "required": ["fname"], "properties": {"fname": {"type": "string"}}, "additionalProperties": True},
    "CreateFolderRequest": {"type": "object", "required": ["groupid", "parentid", "name"], "properties": {"groupid": {"type": "integer", "format": "int64"}, "parentid": {"type": "integer", "format": "int64"}, "name": {"type": "string"}}, "additionalProperties": True},
    "BatchIDsRequest": {"type": "object", "required": ["fileids"], "properties": {"fileids": {"type": "array", "items": {"type": "integer", "format": "int64"}}}, "additionalProperties": True},
    "BatchMoveRequest": {"type": "object", "required": ["fileids", "target_groupid", "target_parentid"], "properties": {"fileids": {"type": "array", "items": {"type": "integer", "format": "int64"}}, "target_groupid": {"type": "integer", "format": "int64"}, "target_parentid": {"type": "integer", "format": "int64"}}, "additionalProperties": True},
    "BatchCopyRequest": {"type": "object", "required": ["fileids", "groupid", "target_groupid", "target_parentid"], "properties": {"fileids": {"type": "array", "items": {"type": "integer", "format": "int64"}}, "groupid": {"type": "integer", "format": "int64"}, "target_groupid": {"type": "integer", "format": "int64"}, "target_parentid": {"type": "integer", "format": "int64"}, "duplicated_name_model": {"type": "integer", "examples": [1]}}, "additionalProperties": True},
    "DownloadTicket": {
        "type": "object", "properties": {"result": {"type": "string"}, "url": {"type": "string", "description": "Short-lived signed download URL; do not log entire URL."}, "fsize": {"type": "integer", "format": "int64"}, "fver": {"type": "integer", "format": "int64"}, "physical_size": {"type": "integer", "format": "int64"}, "store": {"type": "string", "examples": ["ks3", "bigks3", "obscn"]}, "checksums": {"type": "object", "additionalProperties": {"type": "string"}}},
        "additionalProperties": True,
    },
    "SpacesEnvelope": {"type": "object", "properties": {"result": {"type": "string"}, "id": {"type": "integer", "format": "int64"}, "name": {"type": "string"}, "total": {"type": "integer", "format": "int64"}, "used": {"type": "integer", "format": "int64"}, "used_parts": {"type": "array", "items": {"type": "object", "additionalProperties": True}}}, "additionalProperties": True},
    "Operator": {
        "type": "object",
        "description": "Event operator object observed inside live 2026-12-21 event payloads (id,name,avatar,corpid). Values are tenant data and are not reproduced here.",
        "properties": {
            "id": {"type": "integer", "format": "int64"}, "name": {"type": "string"},
            "avatar": {"type": "string", "description": "Avatar URL; may contain sensitive query parameters."},
            "corpid": {"type": "integer", "format": "int64"},
        },
        "additionalProperties": True,
    },
    "EventData": {
        "type": "object",
        "description": "Nested event data observed in live group/global events. Field presence may vary by event type; not an exhaustive schema.",
        "properties": {
            "fname": {"type": "string"}, "fver": {"type": "integer", "format": "int64"}, "fsize": {"type": "integer", "format": "int64"},
            "ext": {"type": "string"}, "parentid": {"type": "integer", "format": "int64"}, "parent_name": {"type": "string"},
        },
        "additionalProperties": True,
    },
    "WpsEvent": {
        "type": "object",
        "description": "One event from GET /api/v3/events or /api/v3/groups/{group_id}/events, observed live on 2026-12-21. Observed event.type values are only file_create, file_delete and file_update; this is not an exhaustive enum.",
        "properties": {
            "id": {"type": "integer", "format": "int64"}, "groupid": {"type": "integer", "format": "int64"},
            "group_name": {"type": "string"}, "fileid": {"type": "integer", "format": "int64"},
            "commentid": {"description": "Comment id; scalar type was not asserted from the live sample.", "oneOf": [{"type": "integer", "format": "int64"}, {"type": "string"}]},
            "type": {"type": "string", "description": "Event type. Observed values only: file_create, file_delete, file_update; other values may exist.", "example": "file_update"},
            "data_version": {"description": "Event data version; exact scalar type not asserted from the live sample.", "oneOf": [{"type": "integer", "format": "int64"}, {"type": "string"}]},
            "data": {"$ref": "#/components/schemas/EventData"},
            "hidden": {"type": "boolean"},
            "ctime": {"type": "integer", "format": "int64", "description": "Unix seconds (inferred from field naming; not independently confirmed)."},
            "mtime": {"type": "integer", "format": "int64", "description": "Unix seconds (inferred from field naming; not independently confirmed)."},
            "operator": {"$ref": "#/components/schemas/Operator"},
            "unread": {"description": "Unread flag/counter; exact type not asserted from the live sample.", "oneOf": [{"type": "boolean"}, {"type": "integer"}]},
        },
        "additionalProperties": True,
    },
    "EventsEnvelope": {
        "type": "object", "required": ["events"],
        "properties": {"events": {"type": "array", "items": {"$ref": "#/components/schemas/WpsEvent"}, "description": "Observed newest-first in the live offset=0&count=3 responses."}, "result": {"type": "string"}},
        "additionalProperties": True,
    },
    "EventStatus": {
        "type": "object",
        "description": "GET /api/v3/events/status_info live top-level fields (2026-12-21): groups, last_event_operatorid, last_eventid, shared. The inner shapes of groups and shared were not asserted.",
        "properties": {
            "groups": {"description": "Per-group event status collection; concrete inner shape not asserted by this schema."},
            "last_event_operatorid": {"type": "integer", "format": "int64"},
            "last_eventid": {"type": "integer", "format": "int64"},
            "shared": {"description": "Shared-event status; exact type not asserted from the live sample."},
        },
        "additionalProperties": True,
    },
    "PushConnector": {
        "type": "object",
        "description": "One cloudpush connector returned by live GET https://login.psvr.wps.cn/api/v1/connectors (2026-12-21). Addr is an ephemeral push endpoint; do not log it with query tokens if any.",
        "properties": {
            "Weight": {"type": "integer", "description": "Connector weight; integer inferred from live JSON."},
            "Addr": {"type": "string", "description": "Connector address (host:port form observed); exact transport framing not tested."},
            "Protocol": {"type": "string", "example": "udp", "description": "Observed values 'udp' and 'tcp'; login.psvr defaults to udp, logintcp/logintcpnv select via lowercase ?protocol=tcp|udp."},
        },
        "additionalProperties": True,
    },
    "PushConnectorsResponse": {
        "type": "object",
        "description": "Live 2026-12-21 response from GET https://login.psvr.wps.cn/api/v1/connectors and logintcp/logintcpnv ?protocol=tcp|udp with client-type/client-chan/client-ver headers and session Cookie: top-level Connectors, Token, Timeout, is_mark_chan. Token is an opaque ephemeral hex value (32-40 hex observed across hosts) and is redacted in documentation.",
        "properties": {
            "Connectors": {"type": "array", "items": {"$ref": "#/components/schemas/PushConnector"}, "description": "Connector list; observed entries included Weight, Addr and Protocol:'udp'."},
            "Token": {"type": "string", "description": "Ephemeral opaque hex token (32-40 hex observed); redacted from all reports and examples."},
            "Timeout": {"type": "integer", "example": 150},
            "is_mark_chan": {"type": "integer", "example": 0, "description": "Observed value 0; boolean/int semantics not further verified."},
        },
        "additionalProperties": True,
    },
    "PushLoginParams": {
        "type": "object",
        "description": "Live 2026-12-21 response from login.wpscdn.cn/params/login_params_tcp.json and login_params_udp.json: {\"login_retry_rate\":100}.",
        "properties": {"login_retry_rate": {"type": "integer", "example": 100}},
        "additionalProperties": True,
    },
    "ServiceSpaceEnvelope": {"type": "object", "properties": {"info": {"type": "array", "items": {"type": "object", "properties": {"id": {"type": "integer", "format": "int64"}, "space_total": {"type": "integer", "format": "int64"}, "space_used": {"type": "integer", "format": "int64"}}, "additionalProperties": True}}}, "additionalProperties": True},
    "UploadTicketRequest": {"type": "object", "properties": {"group_id": {"type": "string"}, "parent_id": {"type": "string"}, "name": {"type": "string"}, "sha1": {"type": "string"}, "sha256": {"type": "string"}, "size": {"type": "string"}}, "additionalProperties": True},
    "UploadTicket": {
        "type": "object",
        "properties": {"result": {"type": "string"}, "msg": {"type": "string"}, "method": {"type": "string", "examples": ["PUT", "POST"]}, "url": {"type": "string"}, "store": {"type": "string"}, "request": {"type": "object", "properties": {"headers": {"type": "object", "additionalProperties": {"type": "string"}}, "formData": {"type": "object", "additionalProperties": {"type": "string"}}}, "additionalProperties": True}, "response": {"type": "object", "properties": {"expect_code": {"type": "array", "items": {"type": "integer"}}, "args_etag": {"type": "string"}, "args_key": {"type": "string"}}, "additionalProperties": True}},
        "additionalProperties": True,
    },
    "CommitUploadRequest": {"type": "object", "properties": {"etag": {"type": "string"}, "groupid": {"type": "integer", "format": "int64"}, "key": {"type": "string"}, "name": {"type": "string"}, "parentid": {"type": "integer", "format": "int64"}, "sha1": {"type": "string"}, "size": {"type": "integer", "format": "int64"}, "store": {"type": "string"}, "storekey": {"type": "string"}}, "additionalProperties": True},
    "NativeLoginRequest": {"type": "object", "description": "Native login payload varies by loginMode/loginPage (password, SMS, QR, SSO/approval, third-party). Exact union is not fully recovered; see 03-file-ops-and-sync.md.", "additionalProperties": True},
    "NativeSessionResponse": {"type": "object", "description": "Native account reply may contain user/company/session fields and Set-Cookie values. Static candidate schema.", "properties": {"result": {"type": "string"}, "msg": {"type": "string"}, "data": {}}, "additionalProperties": True},
    "OAuthTokenRequest": {"type": "object", "required": ["grant_type", "appid", "appkey", "code"], "properties": {"grant_type": {"type": "string", "enum": ["authorization_code"]}, "appid": {"type": "string"}, "appkey": {"type": "string"}, "code": {"type": "string"}}, "additionalProperties": False, "description": "application/x-www-form-urlencoded body; native kqingaccountsdk sub_10031410."},
    "OAuthRefreshRequest": {"type": "object", "required": ["appid", "appkey", "refresh_token"], "properties": {"appid": {"type": "string"}, "appkey": {"type": "string"}, "refresh_token": {"type": "string"}}, "additionalProperties": False, "description": "application/x-www-form-urlencoded body built by kqingaccountsdk sub_10059F30/sub_10034960. This app-bound OAuth refresh is separate from grant_token Cookie renewal."},
    "OAuthTokenResponse": {"type": "object", "required": ["result"], "properties": {"result": {"type": "string", "description": "Native code compares result == \"0\" for success.", "example": "0"}, "msg": {"type": "string"}, "token": {"type": "object", "properties": {"access_token": {"type": "string"}, "refresh_token": {"type": "string"}, "expires_in": {"type": "integer"}}, "additionalProperties": True}}, "additionalProperties": True},
    "GenericCandidateRequest": {"type": "object", "description": "Candidate request body: fields are only partly known from native string tables; additionalProperties allowed while reverse engineering.", "additionalProperties": True},
}

SPEC["components"]["schemas"] = SCHEMAS
SPEC["components"]["securitySchemes"] = {
    "wpsCookies": {
        "type": "apiKey", "in": "cookie", "name": "wps_sid",
        "description": "WPS web/client session cookies. Native clients also use kso_sid, csrf, cv, exp, nexp, _ku and related cookies. OpenList sends the entire configured Cookie header; the cookie names here document the contract, not separate authentication.",
    },
    "wpsKsoSid": consent_cookie("kso_sid", "Stronger WPS session cookie used by native AuthInfo alongside wps_sid."),
    "csrfCookie": consent_cookie("csrf", "CSRF cookie value; some web calls (for example account.wps.cn/p/auth/check) reject requests without it or matching headers."),
}
SPEC["components"]["responses"] = {
    "WpsErrorResponse": {
        "description": "WPS business error or authentication failure. HTTP status may be 200/400/401/403/429/5xx; always inspect JSON result/msg. Error responses may also carry Set-Cookie that must not be applied on failed renewal.",
        "content": json_body(schema_ref("ErrorResponse")),
    }
}

# ---------------------------------------------------------------------------
# Core operations verified against the live tenant or exercised in Go tests.
# ---------------------------------------------------------------------------

add("/api/v3/islogin", "get", "authIslogin", "Auth & Token", "Check WPS login and account type",
    description="OpenList calls this during Init before deciding personal vs business endpoints. A non-2xx response with expired TTL metadata can still be recoverable through grant_token.",
    servers=["account_kdocs"], responses={
        "200": {"description": "Logged-in account state (observed live for WPS365 EDU company account).", "content": json_body(schema_ref("LoginState"))},
        "401": response_ref("WpsErrorResponse"), "403": response_ref("WpsErrorResponse"),
    }, confidence="verified-live", evidence=["Live probe returned result=ok, is_company_account=true, companyid/current_companyid/userid present.", "drivers/wps/driver.go Init."], runtime="live HTTP 200 with provided session")

add("/passport/secure/api/grant_token", "post", "authGrantTokenRefresh", "Auth & Token", "Renew WPS cookie session using refresh_token grant",
    description="Native kaccountsdk timer refresh and kdocs Web SDK fallback both use this endpoint. Credentials come from Cookie, not from a JSON refresh_token field. On success apply every Set-Cookie value/deletion and schedule next refresh from the nexp value in seconds, minimum 30s. On error do not apply cookies. The native account host account.wps.cn is the production choice for both personal and company sessions; account.kdocs.cn accepted the older mixed desktop cookie but rejected a fresh password-login .wps.cn session with 401 TokenInvalid: authorization unsupported.",
    servers=["account_wps", "account_kdocs"], body=json_body({"oneOf": [schema_ref("RefreshTokenRequest"), schema_ref("GrantTokenCodeRequest")], "discriminator": {"propertyName": "grant_type"}}), responses={
        "200": {"description": "Refresh accepted with result=ok. Two live shapes: (A) older mixed session returns data:{} and only Set-Cookie exp/nexp=64800 Max-Age64800; (B) fresh password-login native session returns data.jwk and rotates kso_sid/cv/rtk, adds itk/rtk_p, deletes rtk_s while exp/nexp remain259200/129600. Apply generic cookie jar semantics.", "headers": {"Set-Cookie": {"description": "May contain multiple cookies with HttpOnly/path/domain/Max-Age and deletions (empty value Max-Age=0). Never log values; merge all into the configured jar.", "schema": {"type": "array", "items": {"type": "string"}}}}, "content": json_body(schema_ref("GrantTokenResponse"))},
        "400": response_ref("WpsErrorResponse"), "403": response_ref("WpsErrorResponse"),
    }, confidence="verified-live", evidence=["kaccountsdk.dll!AccountRequestBuilder::buildUpdateDataRequest VA 0x100509F0, refresh branch 0x10050B25-0x10050BF8.", "kaccountsdk.dll!KAccountData::update VA 0x10046750 timeout 15000ms for type 0x1e source timer.", "kaccountsdk.dll!KUpdateAuthInfoController::restartCheckTimer/onRequestAuthInfoFinished/0x10047630/0x10046CA0.", "kaccountsdk.dll 0x1004E880 authorization_code grant variant.", "kdocs init.dwmj.npm.ede226ec.js checkKsoSid/grant_token.", "Live refresh_token probes: old mixed cookie on account.kdocs.cn/account.wps.cn; fresh native password-login cookie only account.wps.cn."], runtime="refresh_token variant live HTTP200 (both shapes), HTTP401 TokenInvalid on wrong host for native session,400/403 errors; Go Init + two consecutive real rotations persisted via hook and List(root) succeeded; authorization_code variant static only")

add("/api/v3/groups", "get", "authListPersonalGroups", "Groups & Teams", "List all groups visible to a personal-style WPS session",
    description="Existing driver Personal branch uses this API. For a company account it may include teams and private spaces, but the prior WPS fix notes this API cannot enumerate all business private spaces; Business mode should combine the private endpoint with /api/v5/groups.",
    servers=["drive", "v365"], responses={"200": {"description": "Groups plus has_next marker; observed with 4 entries for this company session when Mode=Personal.", "content": json_body(schema_ref("AllGroupsEnvelope"))}},
    confidence="verified-live", evidence=["drivers/wps/util.go Personal branch.", "Live probe returned MoeTeam, 数据集, 自动备份, 我的企业文档."], runtime="live GET 200")

add("/3rd/plus/groups/v1/companies/{company_id}/users/self/groups/private", "get", "authListBusinessPrivateGroups", "Groups & Teams", "List company private spaces (Business mode)",
    description="Returns only private company spaces such as 我的企业文档 and 自动备份, omitting team documents.",
    servers=["root365"], params=[path_param("company_id", "Enterprise company id, e.g. from islogin.companyid")], responses={"200": {"description": "Private groups envelope.", "content": json_body(schema_ref("GroupsEnvelope"))}},
    confidence="verified-live", evidence=["drivers/wps/util.go Business branch and PR #2415 rationale.", "Live probe returned only corpspecial 我的企业文档 and corptmp 自动备份."], runtime="live GET 200")

add("/api/v5/groups", "get", "teamsList", "Groups & Teams", "List enterprise team documents (团队文档) with pagination",
    description="Returns corporate teams accessible to the current user. OpenList filters none, deduplicates by group id across pages and combines with private groups. Native kaccountsdk/qingbangong strings also list this route.",
    servers=["drive", "v365"], params=[query("companyid", "Company id from islogin", True), query("with_external_type", "Pass true to include external type metadata", False, "boolean"), query("offset", "Zero-based pagination offset", False, "integer"), query("count", "Page size; 100 used by driver", False, "integer")],
    responses={"200": {"description": "Team list; empty groups array terminates pagination.", "content": json_body(schema_ref("TeamGroupsEnvelope"))}},
    confidence="verified-live", evidence=["drivers/wps/teams.go", "qdocs SSR API cache + kaccountsdk/kso bundle", "qingbangong.dll RVA 0x1682598 literal /api/v5/groups"], runtime="live GET offset/count probes and Go tests; driver List returned MoeTeam and 数据集")

add("/api/v5/groups/{group_id}/files", "get", "filesListInGroup", "Files & Folders", "List files/folders under a team/group folder",
    description="Common drive listing for personal, business private, and team groups. Offset pagination uses next_offset=-1 as terminal marker. folder entries have ftype=folder; files include file and sharefile. Existing driver caps at 50 pages.",
    servers=["drive", "v365"], params=[path_param("group_id", "Group/team id"), query("parentid", "Parent folder id, 0 for group root", True), query("offset", "Pagination offset", False, "integer"), query("count", "Requested page size", False, "integer"), query("orderby", "Sort key, e.g. mtime", False), query("order", "ASC or DESC", False)], responses={"200": {"description": "Observed files, next_filter and next_offset=-1.", "content": json_body(schema_ref("FilesEnvelope"))}},
    confidence="verified-live", evidence=["drivers/wps/util.go getFiles.", "Live GET for MoeTeam returned 苏武.pptx (file), ProcessOn .pof (file), PDF (sharefile).", "Live GET for 数据集 returned folder 羊只品种数据集; empty nested listing returned files=[]."], runtime="live GET 200; Go driver List tests")

add("/api/v5/groups/{group_id}/files/{file_id}/download", "get", "filesGetDownloadTicket", "Download & Preview", "Issue a short-lived download URL for a file",
    description="Returns signed URL to KS3/OBS/ProcessOn or another backend. Existing driver only checks file permission via file_perms_acl.download. ProcessOn .pof observed to be exported as PNG by remote service.",
    servers=["drive", "v365"], params=[path_param("group_id", "Group/team id"), path_param("file_id", "File id"), query("support_checksums", "Checksum types to include, e.g. sha1")], responses={"200": {"description": "Download ticket observed for three MoeTeam files.", "content": json_body(schema_ref("DownloadTicket"))}},
    confidence="verified-live", evidence=["drivers/wps/driver.go Link", "Live responses fsize 80567611 store bigks3; 99227 store ks3 ProcessOn; 4510618 store obscn; signed URLs returned 206/200 bytes."], runtime="live GET 200 and ranged fetch confirmed real PPTX/PDF content")

add("/api/v5/files/folder", "post", "filesCreateFolder", "Files & Folders", "Create a folder in a group/team",
    description="Body is JSON with numeric groupid and parentid. Response returns the new folder FileInfo with result=ok. Requires upload/new_empty permission.",
    servers=["drive", "v365"], body=json_body(schema_ref("CreateFolderRequest")), response_schema="FileInfo", response_desc="Created folder metadata (observed id 602283561580 for probe folder).",
    confidence="verified-live", evidence=["drivers/wps/driver.go MakeDir.", "qingbangong.dll string 0x168264c /api/v5/files/folder adjacent createFolderV5.", "Live created nested folders in MoeTeam, root listing showed id/fname=__openlist_team_probe..., ftype=folder."], runtime="live POST 200; Go driver integration test")

add("/api/v3/groups/{group_id}/files/{file_id}", "put", "filesRename", "Files & Folders", "Rename a file or folder",
    description="JSON body uses legacy field fname. Driver checks only result envelope.",
    servers=["drive", "v365"], params=[path_param("group_id", "Group id"), path_param("file_id", "File/folder id")], body=json_body(schema_ref("RenameRequest")), response_schema="ApiResult",
    confidence="verified-live", evidence=["drivers/wps/driver.go Rename.", "qingbangong.dll RVA 0x1580438/0x16826?? equivalents plus native KQingIpcSvr rename.", "Live renamed team folder and uploaded file."], runtime="live PUT succeeded; Go integration test")

add("/api/v3/groups/{group_id}/files/batch/move", "post", "filesBatchMove", "Files & Folders", "Move files/folders to another group or folder",
    description="May return 403 result=fileTaskDuplicated while asynchronous batch operation is pending; existing driver retries every 500ms without bound until accepted.",
    servers=["drive", "v365"], params=[path_param("group_id", "Source group id")], body=json_body(schema_ref("BatchMoveRequest")), response_schema="ApiResult",
    confidence="verified-live", evidence=["drivers/wps/driver.go Move.", "qingbangong.dll RVA 0x1682730 and native Thrift operation moveTo/batchMoveTo.", "Live moved uploaded probe file between team folders."], runtime="live POST and Go integration test")

add("/api/v3/groups/{group_id}/files/batch/copy", "post", "filesBatchCopy", "Files & Folders", "Copy files/folders to a target group/folder",
    description="Body includes duplicated_name_model=1 in driver. Same asynchronous retry contract as move.",
    servers=["drive", "v365"], params=[path_param("group_id", "Source group id")], body=json_body(schema_ref("BatchCopyRequest")), response_schema="ApiResult",
    confidence="verified-live", evidence=["drivers/wps/driver.go Copy.", "qingbangong.dll RVA 0x168270c.", "Live copied probe file to team root."], runtime="live POST and Go integration test")

add("/api/v3/groups/{group_id}/files/batch/delete", "post", "filesBatchDelete", "Files & Folders", "Move files/folders to recycle bin",
    description="Asynchronous task may return fileTaskDuplicated; existing driver retries every 500ms. Deleting a folder removes its subtree from normal listing.",
    servers=["drive", "v365"], params=[path_param("group_id", "Group id")], body=json_body(schema_ref("BatchIDsRequest")), response_schema="ApiResult",
    confidence="verified-live", evidence=["drivers/wps/driver.go Remove.", "qingbangong.dll RVA 0x1682754.", "Live cleanup removed nested probe folder, destination folder and copied file; MoeTeam root restored to original 3 entries."], runtime="live POST and Go integration test")

add("/api/v5/files/upload/create_update", "put", "uploadCreateUpdate", "Upload", "Create upload session or update an existing upload",
    description="Creates cloud upload ticket using group_id,parent_id,name,sha1,sha256,size (driver sends decimal strings). Response method/url/request headers/form fields dictate actual storage upload; expect_code/args_etag/args_key parse storage reply. Existing driver supports PUT and POST multipart modes.",
    servers=["drive", "v365"], body=json_body(schema_ref("UploadTicketRequest")), response_schema="UploadTicket",
    confidence="verified-live", evidence=["drivers/wps/put.go createUpload.", "qingbangong.dll RVA 0x157e468, 0x1581d50/0x1581d84/0x1581d84 variants.", "Go live Put of 37-byte probe.txt in MoeTeam returned object id 602298236080."], runtime="live through Go driver integration test")

add("/api/v5/files/file", "post", "uploadCommitFile", "Upload", "Commit uploaded storage object as cloud file",
    description="Driver takes normalized ETag and optional storage key from storage PUT response and posts etag/groupid/key/name/parentid/sha1/size/store/storekey.",
    servers=["drive", "v365"], body=json_body(schema_ref("CommitUploadRequest")), response_schema="ApiResult",
    confidence="verified-live", evidence=["drivers/wps/put.go commitUpload.", "qingbangong.dll RVA 0x1579478 /api/v5/files/file.", "Live uploaded probe was listed with correct size and download content matched."], runtime="live through Go driver integration test")

add("/api/v3/spaces", "get", "spacesGetPersonal", "Spaces & Account Info", "Get personal drive storage usage",
    description="Used by WPS driver GetDetails only in personal mode. Response contains total and used byte counts.",
    servers=["drive"], response_schema="SpacesEnvelope", confidence="driver-code", evidence=["drivers/wps/driver.go GetDetails."], runtime="existing driver code; not live-probed in this round")

add("/3rd/plussvr/compose/v1/u/companies/batch/service-space", "get", "spacesGetBusiness", "Spaces & Account Info", "Get enterprise service storage usage",
    description="Driver Business GetDetails sends comp_ids=<company id> and matches resp.info[].id to login company.",
    servers=["root365"], params=[query("comp_ids", "Company id", True)], response_schema="ServiceSpaceEnvelope", confidence="driver-code", evidence=["drivers/wps/driver.go GetDetails."], runtime="existing driver code; not live-probed in this round")

# Candidate operations are appended below.

# ---- Auth/session candidates (native kaccountsdk.dll / kqingaccountsdk.dll) ----
ACCOUNT = ["account_kdocs", "account_wps"]
ACCT = "kaccountsdk.dll / kqingaccountsdk.dll static strings"
candidate("/p/auth/check", "post", "authCheck", "Auth & Token", "Check authenticated account (cookie/CSRF protected)", "kaccountsdk.dll raw 0x19a6dc; kdocs page __API_CACHED__ uses POST account.wps.cn/p/auth/check. A bare POST without matching CSRF got HTTP403 csrfRequire.", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"), response_schema="LoginState")
candidate("/api/company", "get", "authCompany", "Auth & Token", "Get company information for current account", "kaccountsdk.dll raw 0x19a6ec", servers=ACCOUNT)
candidate("/p/device/me", "get", "authDeviceMe", "Auth & Token", "Get current device binding information", "kaccountsdk.dll raw 0x19a820", servers=ACCOUNT)
candidate("/passport/secure/api/logout", "post", "authLogout", "Auth & Token", "Log out current native account", "kaccountsdk.dll raw 0x19a8ac", servers=ACCOUNT)
candidate("/passport/secure/api/switch_user", "post", "authSwitchUser", "Auth & Token", "Switch active account; native builder adds X-Pop-Token", "kaccountsdk.dll raw 0x19a8c8; builder around VA 0x10050533 sets X-Pop-Token obtained from signer vtable+0x34.", servers=ACCOUNT, params=[header_param("X-Pop-Token", "Optional proof-of-possession token; native switch_user builder explicitly attaches it.")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/passport/api/switch_users", "get", "authSwitchUsersList", "Auth & Token", "List/switch among accounts", "kaccountsdk.dll raw0x19a8ec; kdocs web also GET /passport/api/switch_users", servers=ACCOUNT)
candidate("/passport/secure/api/grant_authorize_code", "post", "authGrantAuthorizeCode", "Auth & Token", "Grant authorization code for native app/session exchange", "kaccountsdk.dll raw 0x19a908 and AccountRequestBuilder; response fields/code_verifier/PKCE fields nearby.", servers=ACCOUNT, json_schema=schema_ref("GenericCandidateRequest"))
candidate("/passport/secure/api/login", "post", "authNativeLogin", "Auth & Token", "Native account login endpoint", "kaccountsdk.dll raw 0x19a934; supported login modes include password/SMS/QR/SSO/approval/WeChat etc selected by UI/SDK; payload schema not fully recovered.", servers=ACCOUNT, json_schema=schema_ref("GenericCandidateRequest"), response_schema="NativeSessionResponse")
candidate("/passport/secure/api/upgrade", "post", "authUpgradeSession", "Auth & Token", "Upgrade/rotate session authorization (e.g. kso_sid)", "kaccountsdk.dll raw 0x19a974", servers=ACCOUNT, json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/mine/app_users", "get", "authAppUsers", "Auth & Token", "List app-login user associations", "kaccountsdk.dll raw 0x19a6fc query separating_person_account=true seen", servers=ACCOUNT, params=[query("separating_person_account", "Static query value true", False, "boolean")])
candidate("/api/v3/login/app_change_login", "post", "authAppChangeLogin", "Auth & Token", "Change app login identity", "kaccountsdk.dll raw 0x19a734", servers=ACCOUNT, json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/mine/app_del_login", "post", "authAppDeleteLogin", "Auth & Token", "Remove an app-login association", "kaccountsdk.dll raw 0x19a754", servers=ACCOUNT, json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/mine/app_logout", "post", "authAppLogout", "Auth & Token", "Log out an app-login session", "kaccountsdk.dll raw 0x19a770", servers=ACCOUNT, json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/mine/app_add_login", "post", "authAppAddLogin", "Auth & Token", "Add an app-login association", "kaccountsdk.dll raw 0x19a7a0", servers=ACCOUNT, json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/session/app_exchange", "post", "authSessionAppExchange", "Auth & Token", "Exchange authorization code/session for native app", "kaccountsdk.dll raw 0x19a9cc; nearby code authorization, code_verifier, code_sign fields.", servers=ACCOUNT, json_schema=schema_ref("GenericCandidateRequest"), response_schema="NativeSessionResponse")
candidate("/p/session/correlate", "post", "authSessionCorrelate", "Auth & Token", "Correlate sessions across clients", "kaccountsdk.dll raw 0x19a9b4", servers=ACCOUNT, json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/session/logout/reason", "get", "authLogoutReason", "Auth & Token", "Query session logout reasons/status", "kaccountsdk.dll raw 0x19a994; qingbangong.dll RVA 0x1683f20", servers=ACCOUNT)
candidate("/api/v3/user/app_compatible_info", "get", "authAppCompatibleInfo", "Auth & Token", "Query app/account compatibility info", "kaccountsdk.dll raw 0x19a950", servers=ACCOUNT)
candidate("/api/v3/userinfo", "get", "authUserInfo", "Auth & Token", "Get current user information", "qingbangong.dll RVA 0x15804a4; kaccountsdk.dll raw0x19a? /drive/api3/userinfo cached web", servers=["drive", "v365"])
candidate("/api/v3/mine/vips", "get", "authUserVips", "Spaces & Account Info", "List current user's VIP entitlements", "qingbangong.dll RVA 0x15805e8", servers=ACCOUNT)
candidate("/api/v3/device/trust", "post", "authDeviceTrust", "Devices & Transfer", "Register/trust a device for login", "kaccountsdk.dll raw 0x19ab08; qingbangong.dll RVA 0x1683228", servers=ACCOUNT, json_schema=schema_ref("GenericCandidateRequest"))
candidate("/cmgr/v1/devices-code/compute", "post", "authDeviceCodeCompute", "Devices & Transfer", "Compute device-code proof", "kaccountsdk.dll raw 0x19aae8", servers=["plussvr"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/svr/api/v1/pubkey", "get", "authSvrPublicKey", "Auth & Token", "Fetch server public key for request encryption/signature", "kaccountsdk.dll raw 0x19aad4", servers=ACCOUNT)
candidate("/query/api/v1/obtain_publickey", "get", "authObtainPublicKey", "Auth & Token", "Obtain query-service public key", "kaccountsdk.dll raw 0x19a9ec", servers=ACCOUNT)
candidate("/api/v3/dev/company/account", "get", "authDevCompanyAccount", "Spaces & Account Info", "Get development/company account info", "kaccountsdk.dll raw 0x19a830", servers=ACCOUNT)
candidate("/api/mix/user/license", "get", "authUserLicense", "Spaces & Account Info", "Get mixed user license info", "kaccountsdk.dll raw 0x19a894", servers=ACCOUNT)
candidate("/api/v3/session/authcode/url", "get", "authSessionAuthCodeURL", "Auth & Token", "Get authorization-code URL/session", "qingbangong.dll RVA 0x1685a04", servers=ACCOUNT)

# ---- OAuth / Qing session candidates ----
candidate("/oauthapi/token", "post", "oauthTokenByCode", "OAuth & Login Methods", "OAuth authorization_code grant (thirdOAuth app login)", "kqingaccountsdk.dll sub_10031410: body grant_type=authorization_code&appid=...&appkey=...&code=...; requires result==\"0\"; reads token.access_token, token.refresh_token, token.expires_in. Caller stores accessToken/refreshToken.", servers=["account_wps"], form=schema_ref("OAuthTokenRequest"), response_schema="OAuthTokenResponse", description="Form-encoded app-bound OAuth token exchange, used only in thirdOAuth app-login flow. It is not the ordinary wps_sid browser Cookie refresh. Exact host inferred account.wps.cn.")
candidate("/oauthapi/token/refresh", "post", "oauthRefreshToken", "OAuth & Login Methods", "OAuth app-bound refresh_token grant", "kqingaccountsdk.dll sub_10034960 via sub_10059F30: POST form appid&appkey&refresh_token; requires result==\"0\"; new token.access_token/token.refresh_token stored in account keys. Invoked only if account has isGetToken=\"1\" (LoginFlags & 0x10000).", servers=["account_wps"], form=schema_ref("OAuthRefreshRequest"), response_schema="OAuthTokenResponse", description="Distinct from grant_token: only accounts with native OAuth app login flag isGetToken=1 use this access/refresh token lifecycle. Ordinary Cookie sessions use /passport/secure/api/grant_token instead.")
candidate("/api/session/exchange/{code}", "post", "qingSessionExchange", "OAuth & Login Methods", "Exchange one-time code for Qing session", "kqingaccountsdk.dll raw 0x24509c '/api/session/exchange/'; native kaccountsdk also contains /api/v3/session/app_exchange.", servers=["account_wps"], params=[path_param("code", "Authorization/session code appended to endpoint")], json_schema=schema_ref("GenericCandidateRequest"), response_schema="NativeSessionResponse")
candidate("/v1/signin/code", "post", "qingSigninCode", "OAuth & Login Methods", "Exchange sign-in code for session/access keys", "kqingaccountsdk.dll raw 0x2450cc '/v1/signin/code', query fields companyid=1&need_aksk=1&code= observed.", servers=["account_wps"], params=[query("companyid", "Company context"), query("need_aksk", "Request AK/SK"), query("code", "One-time sign-in code")], json_schema=schema_ref("GenericCandidateRequest"), response_schema="NativeSessionResponse")
candidate("/api/v3/session/info", "get", "qingSessionInfo", "OAuth & Login Methods", "Inspect current WPS365/青丘 session", "kqingaccountsdk.dll raw 0x2451b0", servers=["account_wps"], response_schema="NativeSessionResponse")
candidate("/api/v3/session/fork", "post", "qingSessionFork", "OAuth & Login Methods", "Fork session for another client context", "kqingaccountsdk.dll raw 0x245208; request query reason=pc observed.", servers=["account_wps"], params=[query("reason", "Reason, static example pc")], response_schema="NativeSessionResponse")
candidate("/api/v3/session/app_exchange/", "post", "qingSessionAppExchange", "OAuth & Login Methods", "Exchange app authorization/session", "kqingaccountsdk.dll raw 0x24ff50", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"), response_schema="NativeSessionResponse")
candidate("/p/logout", "post", "qingLogout", "OAuth & Login Methods", "Log out Qing account session", "kqingaccountsdk.dll raw 0x24522c", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/login/users", "get", "qingLoginUsers", "OAuth & Login Methods", "List saved/loginable users for an SSID", "kqingaccountsdk.dll raw 0x250408 /api/v3/login/users?ssid=%1", servers=["account_wps"], params=[query("ssid", "Session/device identifier")])
candidate("/api/v3/passkey", "get", "qingPasskey", "OAuth & Login Methods", "Get WPS passkey-named credential/options", "kqingaccountsdk.dll raw 0x250480 /api/v3/passkey?ssid=%1, handlers accountApi_GetPasskey/get_passkey, returned field pass_key. No WebAuthn/FIDO/publicKeyCredential constants were found, so standard WebAuthn compatibility is unknown.", servers=["account_wps"], params=[query("ssid", "Session/device identifier")], response_schema="NativeSessionResponse")
candidate("/v1/qrcodelogin", "get", "qingQRCodeLogin", "OAuth & Login Methods", "QR-code login flow entry", "kqingaccountsdk.dll raw 0x24cbdc https://account.wps.cn/v1/qrcodelogin?accessid=%1; hosts also include qr.wps.cn.", servers=["account_wps", "qr"], params=[query("accessid", "Application access id")], response_schema="NativeSessionResponse")
candidate("/v1/signupbindthird", "post", "qingSignupBindThird", "OAuth & Login Methods", "Sign up/bind third-party identity", "kqingaccountsdk.dll raw 0x24cc10", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/v1/othercompanylogin", "get", "qingOtherCompanyLogin", "OAuth & Login Methods", "Enterprise/private-domain login entry", "kqingaccountsdk.dll raw 0x24b424 https://%1/v1/othercompanylogin; server host is tenant/custom domain.", servers=["account_wps"], response_schema="NativeSessionResponse")
candidate("/v1/saveverify", "post", "qingSaveVerify", "OAuth & Login Methods", "Save completed verification state", "kqingaccountsdk.dll raw 0x267bd4 https://account.wps.cn/v1/saveverify", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/v1/changeaccount", "post", "qingChangeAccount", "OAuth & Login Methods", "Change bound account identity", "kqingaccountsdk.dll raw 0x266cf0", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"))

# Interactive login entry points recovered by IDA call-site/string analysis of kqingaccountsdk.dll.
LM = "kqingaccountsdk.dll static login URL templates/call sites; payload mostly unknown"
candidate("/v1/accountlogin", "post", "loginAccountPassword", "OAuth & Login Methods", "Account/password login page endpoint", "kqingaccountsdk.dll login-mode template %1/v1/accountlogin; account/password webview flow.", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"), response_schema="NativeSessionResponse")
candidate("/v1/phonelogin", "post", "loginPhoneSMS", "OAuth & Login Methods", "Phone/SMS verification-code login page endpoint", "kqingaccountsdk.dll %1/v1/phonelogin?from=%2. SMS send/verify steps occur in login webview; exact JSON fields unknown.", servers=["account_wps"], params=[query("from", "Login entry source")], json_schema=schema_ref("GenericCandidateRequest"), response_schema="NativeSessionResponse")
candidate("/client/v1/weixinqrcode", "get", "loginWeixinQRClient", "OAuth & Login Methods", "Client WeChat QR login", "kqingaccountsdk.dll login-mode template %1/client/v1/weixinqrcode?...; QQuery params not fully recovered.", servers=["account_wps"])
candidate("/v1/weixinqrcode", "post", "loginWeixinQRVerify", "OAuth & Login Methods", "WeChat QR login verification/action", "kqingaccountsdk.dll %1/v1/weixinqrcode?action=verify...", servers=["account_wps"], params=[query("action", "Static value verify")], json_schema=schema_ref("GenericCandidateRequest"), response_schema="NativeSessionResponse")
candidate("/v1/miniprogramcode", "get", "loginWeixinMiniprogramCode", "OAuth & Login Methods", "WeChat mini-program QR login code", "kqingaccountsdk.dll %1/v1/miniprogramcode...", servers=["account_wps"])
candidate("/p/oauth/url", "get", "loginThirdPartyOAuthURL", "OAuth & Login Methods", "Build third-party OAuth authorization URL", "kqingaccountsdk.dll %1/p/oauth/url?...; provider hosts in same module: graph.qq.com, account.xiaomi.com, oauth-login.cloud.huawei.com, api.weibo.com, oapi.dingtalk.com, oauth.huijiaoyun.com, appleid.apple.com.", servers=["account_wps"], params=[query("provider", "Third-party provider/type; exact key name not yet verified")])
candidate("/wps365pluslogin", "get", "loginWPS365Plus", "OAuth & Login Methods", "WPS365 plus/enterprise login entry", "kqingaccountsdk.dll %1/wps365pluslogin", servers=["account_wps"])
candidate("/wpspersonallogin", "get", "loginWPSPersonal", "OAuth & Login Methods", "WPS personal account login entry", "kqingaccountsdk.dll %1/wpspersonallogin", servers=["account_wps"])
candidate("/wpspersonalprefixtemplogin", "get", "loginWPSPersonalPrefixTemp", "OAuth & Login Methods", "Personal-prefix temporary login entry", "kqingaccountsdk.dll %1/wpspersonalprefixtemplogin; native enum has temporary login/upgrade states.", servers=["account_wps"])
candidate("/permit/afterLogin.html", "get", "loginTenantAfterLoginPermit", "OAuth & Login Methods", "Enterprise SSO post-login authorization page", "kqingaccountsdk.dll https://%1/permit/afterLogin.html; custom enterprise domain.", servers=["account_wps"])
candidate("/api/v3/login/app_login", "post", "loginAppLogin", "OAuth & Login Methods", "App-specific account login", "kqingaccountsdk.dll raw 0x10250c28", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"), response_schema="NativeSessionResponse")
candidate("/api/v3/account/verify", "post", "loginAccountVerify", "OAuth & Login Methods", "Account ownership verification step", "kqingaccountsdk.dll raw 0x10250bbc", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/dev/apple/verify", "post", "loginAppleVerify", "OAuth & Login Methods", "Verify Apple identity/authorization", "kqingaccountsdk.dll raw 0x10250bd8; native links appleid.apple.com.", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/binding", "post", "loginBinding", "OAuth & Login Methods", "Query or create identity binding", "kqingaccountsdk.dll raw 0x10250bf4", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/authed/select_user", "post", "loginSelectAuthorizedUser", "OAuth & Login Methods", "Select user after an already-authorized login", "kqingaccountsdk.dll raw 0x10250c08", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"), response_schema="NativeSessionResponse")
candidate("/api/v3/app/oauth/register", "post", "loginAppOAuthRegister", "OAuth & Login Methods", "Register OAuth app-login association", "kqingaccountsdk.dll raw 0x10250c44", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/app/sms/register", "post", "loginAppSMSRegister", "OAuth & Login Methods", "Register app login using SMS verification", "kqingaccountsdk.dll raw 0x10250c64", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/app/sms/safe_register", "post", "loginAppSMSSafeRegister", "OAuth & Login Methods", "Safer SMS registration/device-binding variant", "kqingaccountsdk.dll raw 0x10250c80", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/agreement/latest", "get", "authAgreementLatest", "OAuth & Login Methods", "Fetch latest user agreements", "kaccountsdk/kqing raw /api/agreement/latest?names=", servers=ACCOUNT, params=[query("names", "Agreement names")])
candidate("/api/user/agreement/accepted", "get", "authAgreementAccepted", "OAuth & Login Methods", "Check accepted agreements", "kaccountsdk/kqing raw /api/user/agreement/accepted?agreementids=", servers=ACCOUNT, params=[query("agreementids", "Agreement ids")])
candidate("/v1/signup.html", "get", "loginSignupPage", "OAuth & Login Methods", "Web sign-up page for app login", "kqingaccountsdk.dll raw 0x24b210: %1/v1/signup.html?from=pclogin&logintype=applogin&appversion=%2&deviceid=%3&devicename=%4&platform=%5&hide=back", servers=["account_wps"], params=[query("from", "Static pclogin"), query("logintype", "Static applogin")])
candidate("/v1/verifycallbackapp", "get", "loginVerifyCallback", "OAuth & Login Methods", "Callback used after third-party/QR/SMS verification", "kqingaccountsdk.dll raw 0x24b1a0 and callback URLs for weixin QR; page callback.", servers=["account_wps"], params=[query("isclientiframe", "Optional embedded iframe flag", schema="boolean"), query("size", "Iframe size", schema="integer")])
candidate("/v1/mergeaccountresult", "get", "loginMergeAccountResult", "OAuth & Login Methods", "Third-party/WeChat account merge or bind result page", "kqingaccountsdk.dll raw 0x251fc8: %1/v1/mergeaccountresult?needbind=true&bind=%2&ssid=%3&from=%4", servers=["account_wps"], params=[query("needbind", "Whether binding is required", schema="boolean"), query("bind", "Bind state"), query("ssid", "Session id"), query("from", "Login source")])
candidate("/v1/accountlogin", "get", "loginAccountPasswordPage", "OAuth & Login Methods", "Account/password login page (GET page variant)", "kqingaccountsdk.dll raw 0x24b280 %1/v1/accountlogin?hidetitle=true; previous POST entry is API hypothesis, this is observed page URL.", servers=["account_wps"], params=[query("hidetitle", "Hide title", schema="boolean")])
candidate("/v1/signupbindthird", "get", "loginSignupBindThirdPage", "OAuth & Login Methods", "Third-party sign-up/bind entry (page GET variant)", "kaccountsdk raw https://account.wps.cn/v1/signupbindthird observed as URL literal.", servers=["account_wps"])

# ---- Groups, members, spaces ----
Q = "qingbangong.dll string table (RVAs relative to image base 0x10000000; raw file offsets approximately RVA-0xc00 for .rdata)"
candidate("/api/v3/groups/{group_id}", "get", "groupsGetTeamDetail", "Groups & Teams", "Get team/group detail", "qingbangong.dll raw 0x16825f4 /api/v3/groups/%1; kdocs web also GET /api/v3/groups/{id}.", params=[path_param("group_id", "Group id")])
candidate("/api/v3/groups/special", "get", "groupsGetSpecial", "Groups & Teams", "Resolve user's special (my cloud) group", "qingbangong.dll raw 0x16824f8; kdocs web GET /api/v3/groups/special returns id/name/type/corpid. Live predecessor /api/v3/groups verified during team probing.")
candidate("/api/v3/groups", "get", "groupsV3Legacy", "Groups & Teams", "Legacy list of all accessible groups", "Same path as verified core GET /api/v3/groups; this entry intentionally omitted to avoid duplicate.", servers=["drive", "v365"]) if False else None
candidate("/api/v5/groups/{group_id}/files/quick", "get", "filesQuickList", "Files & Folders", "Quick/latest folder listing", "qingbangong.dll raw 0x1682490 and native list params linkgroup=true&offset=%1&count=%2", params=[path_param("group_id", "Group id"), query("linkgroup", "Include linked groups", schema="boolean"), query("offset", "", schema="integer"), query("count", "", schema="integer")])
candidate("/api/v5/groups/special/files", "get", "filesSpecialList", "Files & Folders", "List personal/special-space files", "qingbangong.dll raw 0x1682510; web API cache uses filter/tag modes; response next_offset/next_filter.", params=[query("offset", "Pagination offset", schema="integer"), query("count", "Page size", schema="integer"), query("filter", "Optional filter")])
candidate("/api/v5/groups/{group_id}/files/{file_id}/path", "get", "filesGroupPath", "Files & Folders", "Get cloud path for a group file", "qingbangong.dll raw 0x15808f4, 0x168? /api/v5/groups/%1/files/%2/path", params=[path_param("group_id", "Group id"), path_param("file_id", "File id")])
candidate("/api/v5/files/{file_id}/metadata", "get", "filesMetadata", "Files & Folders", "Get rich file metadata", "qingbangong.dll raw 0x1682ea0, 0x1680758 variant include=group%2, 0x16844a0 review=true&from=%1&with_link=true", params=[path_param("file_id", "File id"), query("include", "Relations to include, e.g. group,acl"), query("review", "Review mode", schema="boolean"), query("with_link", "Include link info", schema="boolean")])
candidate("/api/v5/files/{file_id}/user_acl", "get", "filesUserACL", "Links & Permissions", "Get effective file permission for a (guest) user", "qingbangong.dll raw 0x1685f28, 0x1684928; param guest_userid=%1", params=[path_param("file_id", "File id"), query("guest_userid", "Guest user id to evaluate")])
candidate("/api/v5/files/{file_id}/save_as", "post", "filesSaveAs", "Files & Folders", "Save a file as a new cloud file", "qingbangong.dll raw 0x16826d0/0x1683cd0; fields target_parentid,target_groupid.", params=[path_param("file_id", "Source file id")], json_schema={"type": "object", "properties": {"target_groupid": {"type": "integer", "format": "int64"}, "target_parentid": {"type": "integer", "format": "int64"}}, "additionalProperties": True})
candidate("/api/v5/files/fullpath", "post", "filesFullPath", "Files & Folders", "Resolve full paths for file ids", "qingbangong.dll raw 0x1682f04/0x1684504; query serialnum=%1&fileids=%2", json_schema={"type": "object", "properties": {"serialnum": {"type": "string"}, "fileids": {"type": "array", "items": {"type": "integer", "format": "int64"}}}, "additionalProperties": True})
candidate("/api/v5/files/path", "get", "filesPath", "Files & Folders", "Resolve file or folder by group, parent and path", "qingbangong.dll raw 0x1683fa8. Fresh live probe: GET /api/v5/files/path?groupid=2438412517&parentid=0&path=羊只品种数据集 returned HTTP200 result=ok and full FileInfo (id401509158112, type folder). Nonmatching relative path returned403 fileNotExists; traversal/slash-containing path returned403 illegalFname.", params=[query("groupid", "Group id"), query("parentid", "Parent folder id, 0 for root"), query("path", "Relative path/name")])
candidate("/api/v3/groups/{group_id}/files/new_empty", "post", "filesNewEmpty", "Files & Folders", "Create new empty/online document in group", "qingbangong.dll raw 0x16843cc; docManager uses /api/v3/groups/{gid}/files/new_empty for non-folder new docs, with name/ext/template fields.", params=[path_param("group_id", "Group id")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/groups/secret/files", "get", "filesSecretList", "Files & Folders", "List secret-space files", "qingbangong.dll raw 0x1683984; web references /api/v5/groups/secret/files; kaccountsdk/kdocs web checks secret lock.", params=[query("offset", "Pagination offset", schema="integer"), query("count", "Page size", schema="integer")])
candidate("/api/v5/groups/tmp/devices/{device_id}/files", "get", "filesDeviceGroupList", "Devices & Transfer", "List files backed up from a device", "qingbangong.dll raw 0x1683afc /0x1580940; web kdocs theme uses group tmp devices.", params=[path_param("device_id", "Device id"), query("offset", "Pagination offset", schema="integer"), query("count", "Page size", schema="integer")])
candidate("/api/v5/groups/tmp/devices", "get", "devicesTmpGroups", "Devices & Transfer", "List device backup groups", "qingbangong.dll raw 0x16838e8")
candidate("/api/v5/groups/tmp/corp/{company_id}/devices", "get", "devicesCorpTmpGroups", "Devices & Transfer", "List enterprise device backup groups", "qingbangong.dll raw 0x1683934", params=[path_param("company_id", "Company id")])
candidate("/api/v5/groups/{group_id}/members", "get", "groupsMembers", "Groups & Teams", "List team members", "Assembly route from /api/v3/groups/{id}/members in qingbangong raw 0x1682a28; v5 form is less certain and method/params candidate.", params=[path_param("group_id", "Group id")])
candidate("/api/v3/groups/{group_id}/members", "get", "groupsMembersV3", "Groups & Teams", "List team members (v3)", "qingbangong.dll raw 0x1682a28; web kdocs GET /api/v3/groups/{id}/members?with_relation=true.", params=[path_param("group_id", "Group id")])
candidate("/api/v3/groups/{group_id}/members/{user_id}", "post", "groupsModifyMember", "Groups & Teams", "Add/update/remove team member", "qingbangong.dll raw 0x1682a44; method inferred.", params=[path_param("group_id", "Group id"), path_param("user_id", "User id")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/groups/{group_id}/invite_info", "get", "groupsInviteInfo", "Groups & Teams", "Get team invitation settings/info", "qingbangong.dll raw 0x1682a8c; kdocs web GET /api/v3/groups/{id}/invite_info", params=[path_param("group_id", "Group id")])
candidate("/api/v5/groups_usage", "get", "groupsUsage", "Groups & Teams", "Get storage usage for groups", "qingbangong.dll raw 0x1682614 /api/v5/groups_usage?groupids=%1", params=[query("groupids", "Group ids")])
candidate("/api/v3/groups/members_info", "post", "groupsMembersInfo", "Groups & Teams", "Resolve member details in batch", "qingbangong.dll raw 0x16841b0", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/companies", "get", "companiesList", "Spaces & Account Info", "List companies visible to account", "qingbangong.dll raw 0x1682584")
candidate("/api/v5/companies/spaces", "get", "companiesSpaces", "Spaces & Account Info", "List company spaces/usage", "qingbangong.dll raw 0x1580da8")
candidate("/spaces/v1/companies/{company_id}/space", "get", "companiesSpace", "Spaces & Account Info", "Get company storage space", "qingbangong.dll raw 0x1580de8; fresh live probe GET https://plussvr.wps.cn/spaces/v1/companies/619603640/space200 top-level comp_id,total,usage.", servers=["plussvr"], params=[path_param("company_id", "Company id")])

# ---- Additional file lifecycle operations ----
candidate("/api/v5/files/{file_id}/creator", "get", "filesCreator", "Files & Folders", "Get file creator information", "qingbangong.dll raw 0x1684f78", params=[path_param("file_id", "File id")])
candidate("/api/v5/files/pic/thumbnail", "get", "filesPicThumbnail", "Download & Preview", "Get image thumbnail", "qingbangong.dll raw 0x16830d4", params=[query("file_id", "File id"), query("width", "Width", schema="integer"), query("height", "Height", schema="integer")])
candidate("/api/v3/groups/{group_id}/files/{file_id}/thumbnail", "get", "filesGroupThumbnail", "Download & Preview", "Get thumbnail for a group file", "qingbangong.dll raw 0x168308c", params=[path_param("group_id", "Group id"), path_param("file_id", "File id")])
candidate("/api/v5/groups/{group_id}/files/{file_id}/preview", "get", "filesPreview", "Download & Preview", "Get preview URL/content for group file", "qingbangong.dll raw 0x157b880 /0x157ce80", params=[path_param("group_id", "Group id"), path_param("file_id", "File id")])
candidate("/api/v5/groups/{group_id}/files/{file_id}/share", "post", "filesShare", "Links & Permissions", "Create/manage share for a group file", "qingbangong.dll raw 0x16829d8/0x1683fd8; name=%1 query/form observed", params=[path_param("group_id", "Group id"), path_param("file_id", "File id"), query("name", "Share name")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/groups/{group_id}/files/{file_id}/secure", "get", "filesSecure", "Links & Permissions", "Get file security/secure-space state", "qingbangong.dll raw 0x1684c1c/0x16855bc", params=[path_param("group_id", "Group id"), path_param("file_id", "File id")])
candidate("/api/v5/groups/{group_id}/secure", "get", "groupsSecure", "Files & Folders", "Get secret-space state for a group", "qingbangong.dll raw 0x1684c1c", params=[path_param("group_id", "Group id")])
candidate("/api/v5/groups/secret", "get", "groupsSecretSpace", "Files & Folders", "Get secret-space group metadata", "kaccountsdk/qingbangong secret group strings; driver sibling paths under groups/secret.")
candidate("/api/v3/groups/secret", "get", "groupsSecretSpaceV3", "Files & Folders", "Get secret-space state/lock metadata", "qingbangong.dll raw 0x168484c; kaccountsdk /api/v3/groups/secret")
candidate("/api/v3/groups/secret/lock", "post", "groupsSecretLock", "Files & Folders", "Lock secret space", "qingbangong.dll raw 0x168487c", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/groups/secret/unlock", "post", "groupsSecretUnlock", "Files & Folders", "Unlock secret space with verification", "qingbangong.dll raw 0x1684898", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/groups/{group_id}/archives/{file_id}/namelist", "get", "archivesNameList", "Files & Folders", "List archive contents", "kdocs web docManager bundle GET /api/v3/groups/{gid}/archives/{id}/namelist.", params=[path_param("group_id", "Group id"), path_param("file_id", "Archive file id")])
candidate("/api/v3/groups/{group_id}/archives/{file_id}/extract", "put", "archivesExtract", "Files & Folders", "Extract archive into target folder", "kdocs web docManager bundle PUT /api/v3/groups/{gid}/archives/{id}/extract with query fileid,groupid,target_parentid,target_groupid. Native archive listing also has v5 archives strings in frontend.", params=[path_param("group_id", "Group id"), path_param("file_id", "Archive file id"), query("target_parentid", "Destination folder id"), query("target_groupid", "Destination group id")])
candidate("/api/v3/files/{file_id}/events", "get", "eventsFile", "Sync & Roaming", "Poll file change events", "qingbangong.dll raw 0x1682ffc", params=[path_param("file_id", "File id")])
candidate("/api/v1/pull", "get", "eventsPullOffline", "Sync & Roaming", "Native offline event pull fallback (candidate)", "Native push/event subsystem static literals /api/v1/pull and pullInterval (exact source module not re-isolated in this summary); exact host, verb, and whether pullInterval is a query/body/response field were not live-verified.", params=[query("pullInterval", "Native literal pullInterval; placement and type are unconfirmed candidates.", schema="integer")], servers=["drive", "v365"])

# ---- Upload stack: tickets, rapid upload, block upload, commit and progress ----
UP = "qingbangong.dll native upload stack strings/RTTI (see 03-file-ops-and-sync.md); method inferred unless stated"
candidate("/api/v5/files/upload/create", "put", "uploadV5Create", "Upload", "Create new v5 upload task", "qingbangong.dll raw 0x1581d50; KQingAsyncV5 requestUploadV5Create. Method inferred from sibling create_update which driver uses with PUT.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/files/upload/update", "put", "uploadV5Update", "Upload", "Update/resume v5 upload task", "qingbangong.dll raw 0x1581d84; KQingAsyncV5 requestUploadV5Update/UpdateByMac.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/files/upload/fcsync_update", "put", "uploadFcSyncUpdate", "Upload", "Create/update fcsync-style upload (incremental patches)", "qingbangong.dll raw 0x157db10/0x157f110; native method literal put. Request fields full_size,need_file_metadata,accept_fcsync_versions,full_checksums,accept_base_metadata_checksum_types,full_digest,base_digest. Response patch_upload_url,fcsync_version,full_digest,base_digest,patch_max_size,metadata URL/key/checksums.", json_schema={"type": "object", "properties": {"full_size": {"type": "integer", "format": "int64"}, "need_file_metadata": {"type": "boolean"}, "accept_fcsync_versions": {"type": "array", "items": {"type": "string"}}, "full_checksums": {"type": "object", "additionalProperties": True}, "accept_base_metadata_checksum_types": {"type": "array", "items": {"type": "string"}}, "full_digest": {"type": "string"}, "base_digest": {"type": "string"}}, "additionalProperties": True})
candidate("/api/v5/files/rapidupload", "get", "uploadRapid", "Upload", "Attempt rapid upload using hashes", "qingbangong.dll raw 0x157e580; native GET* inferred by sync-api. Query size,md5,sha1,sha256,with_rapid; response store,etag,key. KQingAsynRapidUploader.", params=[query("size", "File size"), query("md5", "MD5 hex"), query("sha1", "SHA1 hex"), query("sha256", "SHA256 hex"), query("with_rapid", "Request rapid result")])
candidate("/api/v5/files/upload/rapid/policy", "post", "uploadRapidPolicy", "Upload", "Query rapid-upload policy (allowed sizes/hash rules)", "qingbangong.dll raw 0x157e97c; KQingAsynRapidUploader::_requestRapidPolicy/_parseRapidPolicy; yunkitapi maps clouddoc.requestRapidPolicy to this route. POST is static inference; query/body may carry strMd5/strSha1/strSha256/size.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/files/upload/block", "post", "uploadBlockCreate", "Upload", "Create a block upload session", "qingbangong.dll raw 0x157c478/0x157da78; sync-api native analysis maps POST /upload/block to create session with group_id,parent_id,tried_store,file metadata; response upload_id,min_part_size,max_part_size,part_infos.", json_schema={"type": "object", "properties": {"group_id": {"type": "integer", "format": "int64"}, "parent_id": {"type": "integer", "format": "int64"}, "tried_store": {"type": "string"}}, "additionalProperties": True})
candidate("/api/v5/files/upload/block", "put", "uploadBlockPart", "Upload", "Upload one content block (PUT part)", "qingbangong.dll KQingAsyncBlockUploader; sync-api maps PUT /upload/block to part upload; fields store,key,upload_id,part_number,part_size,part_infos,etag; computes MD5/X-Content-MD5.", params=[header_param("X-Content-MD5", "Content MD5 header used by native block uploader")], json_schema={"type": "object", "properties": {"store": {"type": "string"}, "key": {"type": "string"}, "upload_id": {"type": "string"}, "part_number": {"type": "integer"}, "part_size": {"type": "integer", "format": "int64"}, "part_infos": {"type": "array", "items": {"type": "object", "additionalProperties": True}}, "etag": {"type": "string"}}, "additionalProperties": True})
candidate("/api/v5/files/upload/block", "delete", "uploadBlockCancel", "Upload", "Cancel an unfinished block upload", "qingbangong.dll native deleteBlockUpdate/block uploader; sync-api maps DELETE /upload/block with query store,key,upload_id.", params=[query("store", "Storage backend"), query("key", "Object key"), query("upload_id", "Upload session id")])
candidate("/api/v5/files/upload/block/merge", "post", "uploadBlockMerge", "Upload", "Merge uploaded blocks into an object", "qingbangong.dll raw 0x157c610/0x157dc10; fields upload_id,part_number,infos likely.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/files/upload/metadata/{upload_id}", "post", "uploadMetadata", "Upload", "Upload or attach file metadata to an upload session", "qingbangong.dll raw 0x1682e20 /api/v5/files/upload/metadata/%1; method inferred.", params=[path_param("upload_id", "Upload task id")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/files/upload/pre_check", "get", "uploadPreCheck", "Upload", "Pre-check filename/upload preconditions", "Web bundles and qingbangong native: GET /api/v5/files/upload/pre_check with file_name,group_id,parent_id.", params=[query("file_name", "Target file name"), query("group_id", "Target group"), query("parent_id", "Target folder")])
candidate("/api/v5/files/upload/pre_check", "post", "uploadPreCheckYunkit", "Upload", "Pre-check upload filename via yunkit RPC", "yunkitapi.dll RPC clouddocfile.preCheckUploadFileName maps to /api/v5/files/upload/pre_check; PreCheckUploadFileNameArg. Native yunkit helper uses POST-style object while web frontend uses GET query; server may accept both, not live verified.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/files/upload/permission", "get", "uploadPermissionCheck", "Upload", "Check upload permission for target folder", "qingbangong.dll native upload stack; also legacy /api/files/upload/permission. Params candidate groupid,parentid.", params=[query("groupid", "Target group"), query("parentid", "Target folder")])
candidate("/api/v5/developer/generate_mac", "post", "uploadGenerateMac", "Upload", "Generate MAC for upload request signing", "qingbangong.dll raw 0x1682e5c; native commit flow requestUploadV5UpdateByMac/generateMac; api_path field.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/files/{group_id}/upload/univ_request", "post", "uploadLegacyUniv", "Upload", "Legacy unified upload request", "qingbangong.dll raw 0x1581c0c, 0x1587060; method inferred.", params=[path_param("group_id", "Group id")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v1/upload", "post", "uploadLegacyV1", "Upload", "Legacy v1 upload entry", "qingbangong.dll raw 0x1584ba0; method inferred.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v1/putupload", "post", "uploadLegacyPut", "Upload", "Legacy direct PUT upload entry", "qingbangong.dll raw 0x1584f38; method inferred.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/statistics/client/upload", "post", "uploadStatistics", "Upload", "Report client upload telemetry", "qingbangong.dll raw 0x16849d0", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/files/{file_id}/upload_progress", "get", "uploadProgressByFile", "Upload", "Candidate progress lookup by file id", "Coarse candidate; qingbangong native exposes queryBatchFileOpTask and batch upload task DB rather than a confirmed literal path. Verify before use.", params=[path_param("file_id", "File id")])
candidate("/api/v3/groups/{group_id}/files/batch/progress", "get", "filesBatchProgress", "Upload", "Query asynchronous group file operation progress", "qingbangong.dll raw 0x1682f90 and web docs path. Likely takes task ids or op tokens as query.", params=[path_param("group_id", "Group id")])

# ---- Download and history ----
candidate("/api/files/{file_id}/download", "get", "downloadLegacyFile", "Download & Preview", "Legacy download URL issuance", "qingbangong.dll raw 0x15832e8/0x15848e8", params=[path_param("file_id", "File id")], response_schema="DownloadTicket")
candidate("/api/v1/download/{file_id}", "get", "downloadV1", "Download & Preview", "Legacy v1 download", "qingbangong.dll raw 0x15850d4", params=[path_param("file_id", "File id")], response_schema="DownloadTicket")
candidate("/api/v1/thumbnail/{file_id}", "get", "thumbnailV1", "Download & Preview", "Legacy v1 thumbnail", "qingbangong.dll raw 0x1585124", params=[path_param("file_id", "File id")])
candidate("/api/v3/files/{file_id}/histories", "get", "fileHistoriesList", "Files & Folders", "List historical versions (newest first; current version has id 0)", "qingbangong.dll raw 0x1580ce0,0x1580f50,0x1682d??; params offset,count,groupid.", params=[path_param("file_id", "File id"), query("groupid", "Group context", required=True), query("offset", "Pagination offset", schema="integer"), query("count", "Page size", schema="integer")], confidence="verified-live", runtime="live-verified 2026-12-21: GET histories?groupid=<gid>&offset=0&count=20 returned HTTP200 histories[] newest-first: current fver3 id0 plus old fver2 id452917389721 and fver1 id452913551111; each has fileid,fver,fsize,mtime,fsha,store,devicename,reason,creator/modifier,tag_info. Response schema in docs/09-file-history-protocol.md.")
candidate("/api/v3/files/{file_id}/histories/{version_id}", "get", "fileHistoryDetail", "Files & Folders", "Get one historical version metadata (version_id is opaque history id, not fver)", "qingbangong.dll raw 0x1682db8", params=[path_param("file_id", "File id"), path_param("version_id", "History version id (opaque nonzero id from histories list; 0/fver returns 403 InvalidArgument)"), query("groupid", "Group context", required=True)], confidence="verified-live", runtime="live-verified 2026-12-21: HTTP200 {history:{Id,UserId,GroupId,Name,Size,CTime,MTime,StoreType,Version,BinFSha,HexSha1},devicename,creator,modifier,tag_info}; missing groupid returned 403 InvalidArgument; using fver or id0 as path returned 403/404.")
candidate("/api/v3/files/{file_id}/histories/{version_id}/download", "get", "fileHistoryDownload", "Download & Preview", "Get signed URL for historic version", "qingbangong.dll raw 0x157b834 /0x157ce34", params=[path_param("file_id", "File id"), path_param("version_id", "History version id"), query("groupid", "Group context", required=True)], response_schema="DownloadTicket", confidence="verified-live", runtime="live-verified 2026-12-21: HTTP200 {fileinfo:{url,signed query,sha1,md5(observed equal to sha1 in this response),store,real_store,...},result:ok}; signed URL needs no WPS Cookie. GET blob returned HTTP200, 19 bytes, SHA1 matched history; missing groupid returned 403 InvalidArgument.")
candidate("/api/v3/files/{file_id}/histories/{version_id}/recover", "post", "fileHistoryRecover", "Files & Folders", "Restore a historical version as a new/current revision", "qingbangong.dll raw 0x15803d0", params=[path_param("file_id", "File id"), path_param("version_id", "History version id"), query("groupid", "Group context", required=True)], json_schema=schema_ref("GenericCandidateRequest"), confidence="verified-live", runtime="live-verified 2026-12-21: POST .../recover?groupid=<gid> JSON {} returned HTTP200 top-level fileinfo-like object with id0,fileid,fver4 (previous current fver3),fsize19/fsha=old fver2 content; subsequent v5 listing showed fver4 with restored SHA1. Restoring content identical to current did not bump observed fver. Old versions require opaque history id, not fver.")
candidate("/api/v5/statistics/client/download", "post", "downloadStatistics", "Download & Preview", "Report client download telemetry", "qingbangong.dll raw 0x1684a10", json_schema=schema_ref("GenericCandidateRequest"))

# ---- Recycle bin ----
candidate("/api/v5/recycles", "get", "recyclesListV5", "Files & Folders", "List recycle bin entries", "qingbangong.dll raw 0x16840c0 and web `/api/v5/recycles`; params corpid,offset,count,withgroup=true. Also GET /api/v5/recycles listed for kdocs web sync.", params=[query("corpid", "Company id"), query("offset", "Offset", schema="integer"), query("count", "Count", schema="integer"), query("withgroup", "Include group info", schema="boolean")])
candidate("/api/v3/recycles", "get", "recyclesListV3", "Files & Folders", "List recycle entries (legacy)", "qingbangong.dll raw 0x1682aac/0x16840ac")
candidate("/api/v3/recycles/batch/destory", "post", "recyclesBatchDestroy", "Files & Folders", "Permanently delete recycle entries", "qingbangong.dll raw 0x1682b40/0x1684140; path spelling destory is as shipped. Native command batchDestroyRecycleFiles.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/recycles/batch/recover", "post", "recyclesBatchRecover", "Files & Folders", "Recover files/folders from recycle bin", "qingbangong.dll raw 0x1682b60/0x1684160; native batchRecoverRecycleFiles.", json_schema=schema_ref("GenericCandidateRequest"))

# ---- Sharing, links, ACL, permissions ----
candidate("/api/v5/links", "get", "linksListV5", "Links & Permissions", "List/create-scope share links (GET list)", "qingbangong.dll raw 0x16827b8,0x1683db8; kdocs web uses GET /api/v5/links?filter=link&with_link=true.", params=[query("filter", "Link filter"), query("with_link", "Include link details", schema="boolean")])
candidate("/api/v5/links", "post", "linksCreateV5", "Links & Permissions", "Create a share link (method inferred)", "qingbangong.dll KQingIpcSvr makeLinkV3/changeLinkSetting and /api/v5/links string; HTTP verb inferred.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/links/{link_id}", "get", "linksGetV5", "Links & Permissions", "Get link details", "qingbangong.dll raw 0x16827e8; method inferred.", params=[path_param("link_id", "Share link id")])
candidate("/api/v5/links/{link_id}", "put", "linksUpdateV5", "Links & Permissions", "Update link permission/settings", "qingbangong.dll raw 0x16827e8; native changeLinkSetting; PUT inferred.", params=[path_param("link_id", "Share link id")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/links/{link_id}", "delete", "linksDeleteV5", "Links & Permissions", "Delete/cancel a share link", "qingbangong.dll raw 0x16827e8; native cancelLink; DELETE inferred.", params=[path_param("link_id", "Share link id")])
candidate("/api/v5/links/applications", "get", "linksApplications", "Links & Permissions", "List link permission applications", "qingbangong.dll raw 0x168280c/0x1683e0c; is_applying_perm,applyForLinkPermission_V5,download_perm,ext_perm_list fields.", params=[query("is_applying_perm", "Filter pending applications", schema="boolean")])
candidate("/api/v5/links/mine", "get", "linksMineV5", "Links & Permissions", "List links created by current user", "qingbangong.dll raw 0x1682878/0x1683e78; include=link_members,with_corp_file_flag=true,check_collaboration=false; kaccountsdk web also /api/v6/links/mine.", params=[query("include", "Related objects to include"), query("with_corp_file_flag", "Include company file flag", schema="boolean"), query("check_collaboration", "Check collaboration", schema="boolean")])
candidate("/api/v5/links/softlink/{link_id}", "get", "linksSoftLinkResolve", "Links & Permissions", "Resolve soft link target", "qingbangong.dll raw 0x1685474", params=[path_param("link_id", "Soft link id")])
candidate("/api/v5/links/team_collaborators", "get", "linksTeamCollaborators", "Links & Permissions", "Get collaborators for team context", "qingbangong.dll raw 0x16854b8")
candidate("/api/v5/links/{link_id}/collaborators", "get", "linksCollaborators", "Links & Permissions", "Get collaborators of a share link", "qingbangong.dll raw 0x1685504", params=[path_param("link_id", "Link id")])
candidate("/api/v3/links", "get", "linksLegacyListV3", "Links & Permissions", "Legacy v3 link list", "qingbangong.dll raw 0x1682794/0x1683d94")
candidate("/api/v3/links", "post", "linksLegacyCreateV3", "Links & Permissions", "Legacy v3 create link (method inferred)", "qingbangong.dll raw0x1682794; native makeLinkV3.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/links/{link_id}", "get", "linksLegacyGetV3", "Links & Permissions", "Legacy v3 link detail", "qingbangong.dll raw 0x157f670", params=[path_param("link_id", "Link id")])
candidate("/api/v3/links/{link_id}", "delete", "linksLegacyDeleteV3", "Links & Permissions", "Legacy v3 cancel/exit link (method inferred)", "qingbangong.dll raw 0x157f670; native cancelLink/exitLinkV3.", params=[path_param("link_id", "Link id")])
candidate("/api/v3/links/{link_id}/chkcode", "get", "linksCheckExtractCode", "Links & Permissions", "Verify/check link extraction code", "qingbangong.dll raw 0x168294c/0x1683f4c; clink=true.", params=[path_param("link_id", "Link id"), query("clink", "Static true")])
candidate("/api/v3/links/notupload", "get", "linksNotUploaded", "Links & Permissions", "Check local/cloud match for not-yet-uploaded files", "qingbangong.dll raw 0x1682974/0x1683f74; parent_path field.", params=[query("parent_path", "Parent path")])
candidate("/api/v3/links/{link_id}/members", "get", "linksMembersGet", "Links & Permissions", "List link members", "qingbangong.dll raw 0x1682998/0x1683f98; userids param.", params=[path_param("link_id", "Link id"), query("userids", "User ids")])
candidate("/api/v3/links/{link_id}/members", "post", "linksMembersModify", "Links & Permissions", "Add/update link members (method inferred)", "qingbangong.dll raw 0x1682998; native editLinkMember.", params=[path_param("link_id", "Link id")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/links/{link_id}/members/{member_id}", "delete", "linksMemberRemove", "Links & Permissions", "Remove a member from link (method inferred)", "qingbangong.dll raw 0x16829bc; native editLinkMember.", params=[path_param("link_id", "Link id"), path_param("member_id", "Member id")])
candidate("/api/v5/group_notices", "get", "groupsNotices", "Links & Permissions", "List team/group notices", "qingbangong.dll raw 0x1682a04/0x1683fdc")
candidate("/api/v5/groups/special/share/folders", "post", "shareFoldersCreate", "Links & Permissions", "Create a share folder", "qingbangong.dll raw 0x1683ca4; native createShareFolder.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v5/groups/special/folders/{folder_id}/share", "get", "shareFolderGet", "Links & Permissions", "Get share-folder share info/task", "qingbangong.dll raw 0x1683ccc and web GET /api/v5/groups/special/folders/{id}/share; driver-bundle references taskid.", params=[path_param("folder_id", "Share folder id")])
candidate("/api/v5/groups/special/folders/{folder_id}/share", "delete", "shareFolderRemove", "Links & Permissions", "Delete/cancel share folder", "qingbangong.dll raw0x1683ccc; web also DELETE sharing cancel.", params=[path_param("folder_id", "Share folder id")])
candidate("/api/v5/groups/special/linkgroups", "get", "shareLinkGroups", "Links & Permissions", "List link groups for special share folders", "qingbangong.dll raw 0x168458c/0x1683ca4 vicinity")
candidate("/api/v5/groups/linkfolders", "get", "shareLinkedFolders", "Links & Permissions", "List linked folders", "qingbangong.dll raw 0x168442c")
candidate("/drive/v1/admin/groups/{group_id}/compound/permissions", "get", "permissionsCompoundAdmin", "Links & Permissions", "Get compound/admin permissions for group", "qingbangong.dll raw 0x1683d00/0x1685300")
candidate("/drive/v1/admin/groups/{group_id}/perm/setting", "get", "permissionsAdminSettingGet", "Links & Permissions", "Get group admin permission setting", "kdocs web bundle explicitly GET /drive/v1/admin/groups/{id}/perm/setting with query setting_type=FileOwnerManageFile. qing strings also /drive/v1/admin/groups/%1/compound/permissions.", params=[path_param("group_id", "Group id"), query("setting_type", "Static example FileOwnerManageFile")])
candidate("/drive/v1/groups/{group_id}/links/ranges/sum", "get", "permissionsLinkRangesSum", "Links & Permissions", "Get share link permission range summary", "qingbangong.dll raw 0x1683d3c/0x168533c; fields max_member,max_user,is_lock,is_acl,is_creator.", params=[path_param("group_id", "Group id")])
candidate("/drive/v2/groups/{group_id}/links/ranges/sum", "get", "permissionsLinkRangesSumV2", "Links & Permissions", "v2 link permission range summary", "qingbangong.dll raw 0x1685584", params=[path_param("group_id", "Group id")])
candidate("/drive/v1/user/groups/{group_id}/files/{file_id}/permission/check", "post", "permissionsCheckUserFile", "Links & Permissions", "Check user's permission on a file", "qingbangong.dll raw 0x1684c48; native may POST permission/check.", params=[path_param("group_id", "Group id"), path_param("file_id", "File id")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/drive/v1/user/group/file/permission/check", "post", "permissionsCheckUserGroupFile", "Links & Permissions", "Check permission without group in path", "qingbangong.dll raw 0x1684e2c", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/drive/v1/user/groups/{group_id}/files/{file_id}/link", "get", "permissionsFileLinkInfo", "Links & Permissions", "Get link metadata for file", "qingbangong.dll raw 0x16858ec", params=[path_param("group_id", "Group id"), path_param("file_id", "File id")])
candidate("/drive/v1/user/groups/{group_id}/files/{file_id}/link/range/permission", "get", "permissionsFileLinkRange", "Links & Permissions", "Get link permission ranges for file", "qingbangong.dll raw 0x16859ac; kdocs web docManager calls this.", params=[path_param("group_id", "Group id"), path_param("file_id", "File id")])
candidate("/drive/v2/admin/groups/{group_id}/files/{file_id}/permission", "get", "permissionsAdminFileV2", "Links & Permissions", "Get file permission as admin (v2)", "qingbangong.dll raw 0x1685950", params=[path_param("group_id", "Group id"), path_param("file_id", "File id")])
candidate("/drive/v1/user/groups/{group_id}/files/{file_id}/compound_perm/advanced_setting", "get", "permissionsAdvancedGet", "Links & Permissions", "Get advanced compound permissions", "kdocs web bundle; qingbangong /drive/... compound endpoints nearby.", params=[path_param("group_id", "Group id"), path_param("file_id", "File id; use 0 for root")])
candidate("/drive/v1/user/groups/{group_id}/files/{file_id}/compound_perm/advanced_setting", "put", "permissionsAdvancedPut", "Links & Permissions", "Update advanced compound permissions", "kdocs web bundle; method PUT explicit in frontend.", params=[path_param("group_id", "Group id"), path_param("file_id", "File id")], json_schema=schema_ref("GenericCandidateRequest"))

# ---- Favorites, tags, search ----
candidate("/api/v3/favorite", "get", "favoritesList", "Favorites Tags Search", "List favorites", "qingbangong.dll raw 0x158027c/0x168187c; kdocs web GET /api/v3/favorite?with_link=true&with_sharefolder_type=true", params=[query("with_link", "Include link", schema="boolean"), query("with_sharefolder_type", "Include share folder type", schema="boolean")])
candidate("/api/v3/favorite", "post", "favoritesSet", "Favorites Tags Search", "Set/add favorite (method inferred from native setFavoriteItem)", "qingbangong.dll raw0x158027c; qingipc setFavoriteItem/dragDropFavoriteItem.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/favorite/{file_id}", "delete", "favoritesCancel", "Favorites Tags Search", "Cancel favorite item (method inferred)", "qingbangong.dll raw 0x15802bc; native cancelFavoriteItem.", params=[path_param("file_id", "File id")])
candidate("/api/v3/tags/1/items", "get", "tagsStarItems", "Favorites Tags Search", "List items in star tag (tag id 1)", "qingbangong.dll raw 0x1683b40; kaccountsdk/kdocs web GET /api/v3/tags/1/items; offset/count/source/orderby/order/with_corp.", params=[query("offset", "Offset", schema="integer"), query("count", "Count", schema="integer"), query("with_corp", "Include corporate items", schema="boolean")])
candidate("/api/v3/tags/1/files", "get", "tagsStarFiles", "Favorites Tags Search", "List star-tagged files", "qingbangong.dll raw 0x16839c4")
candidate("/api/v3/tags/1", "get", "tagsStarInfo", "Favorites Tags Search", "Get tag metadata/count", "qingbangong.dll raw 0x1683bb0", params=[query("tagid", "Tag id, e.g. 1 stars or 2 latest")])
candidate("/api/v5/tags/4/items", "get", "tagsSyncFolderItems", "Sync & Roaming", "List sync-folder tagged items", "qingbangong.dll raw 0x1683be4/0x16851e4; params profile_key=syncfolder; native getSyncFolderTagList.", params=[query("profile_key", "Static example syncfolder")])
candidate("/api/v5/tags/4/files/{file_id}", "get", "tagsSyncFolderFile", "Sync & Roaming", "Inspect sync-folder tag for a file", "qingbangong.dll raw 0x1683c5c", params=[path_param("file_id", "File id")])
candidate("/api/v3/search/files", "get", "searchFilesV3", "Favorites Tags Search", "Search files (v3)", "qingbangong.dll raw 0x1682c30/0x1684230; observed query params include keyword/searchname (live), offset,count,search_file_name,search_file_content,include_exts,sort_by,order,include_folder,search_group_info,filter_user_id,time_range_field,start_time,end_time.", params=[query("keyword", "Keyword"), query("searchname", "Legacy alias for keyword"), query("offset", "Offset", schema="integer"), query("count", "Count", schema="integer"), query("search_file_name", "Search name", schema="boolean"), query("search_file_content", "Search content", schema="boolean"), query("include_folder", "Include folders", schema="boolean"), query("sort_by", "Sort field"), query("order", "Sort order")])
candidate("/api/v5/search/files", "get", "searchFilesV5", "Favorites Tags Search", "Search files (v5)", "qingbangong.dll raw 0x1682d20/0x1684320. Static request-builder pass suggested POST, but fresh live probe: GET200 result=ok with files/groups/status/total/result; POST same path404. Query keyword/searchname/offset/count/search_file_name/search_file_content/include_folder.", params=[query("keyword", "Keyword"), query("searchname", "Legacy alias for keyword"), query("offset", "Offset", schema="integer"), query("count", "Count", schema="integer"), query("search_file_name", "Search name", schema="boolean"), query("search_file_content", "Search content", schema="boolean"), query("include_folder", "Include folders", schema="boolean")])
candidate("/api/v3/search/files/switch", "get", "searchFilesSwitch", "Favorites Tags Search", "Get/set search feature switch", "qingbangong.dll raw 0x1682d80")
candidate("/api/v3/search/index/status", "get", "searchIndexStatus", "Favorites Tags Search", "Get search index status", "qingbangong.dll raw 0x1682d9c")

# ---- Sync, roaming, devices, local transfer ----
candidate("/drive/v1/user/groups/{group_id}/folders/{folder_id}/sync", "post", "syncFolder", "Sync & Roaming", "Bind/register a cloud folder for desktop sync", "qingbangong.dll raw 0x1684cac /drive/v1/user/groups/%1/folders/%2/sync. ksyncengine and qingbangong native also expose syncFolder/cancelSync/queryDesktopSyncState/turnOnDesktopSync RPC. HTTP verb/body inferred.", params=[path_param("group_id", "Group id"), path_param("folder_id", "Folder id")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/drive/v1/user/sync/folder/list", "get", "syncFolderList", "Sync & Roaming", "List sync-bound folders/settings", "qingbangong.dll raw 0x1684d74. Native qingipc getSyncFolderList/getSyncSettingsRevision/getSyncSettingsLogList.", servers=["drive"])
candidate("/api/v5/roaming", "get", "roamingRecentV5", "Sync & Roaming", "List recent roaming documents", "kaccountsdk/kdocs web GET /api/v5/roaming?count=20&include=group_type observed; qingbangong raw 0x16831e8.", params=[query("count", "Count", schema="integer"), query("include", "Include fields, e.g. group_type")])
candidate("/api/v5/roaming/{document_id}/path", "get", "roamingFilePath", "Sync & Roaming", "Resolve roaming document path", "qingbangong.dll raw 0x168277c", params=[path_param("document_id", "Roaming document id")])
candidate("/api/v5/roaming/switch", "post", "roamingSwitch", "Sync & Roaming", "Update roaming switch/settings", "qingbangong.dll raw 0x1580a28; method inferred.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v3/roaming", "get", "roamingLegacy", "Sync & Roaming", "Legacy roaming documents endpoint", "qingbangong.dll raw 0x1682ee0")
candidate("/api/roaminginfos", "get", "roamingInfos", "Sync & Roaming", "List roaming infos", "qingbangong.dll raw 0x157fd88/0x157fc58 variants")
candidate("/api/roaminginfos/{roaming_id}", "get", "roamingInfoDetail", "Sync & Roaming", "Get roaming info details", "qingbangong.dll raw 0x157fc58 /api/roaminginfos/%1")
candidate("/api/roaminginfos/collection", "get", "roamingCollection", "Sync & Roaming", "Roaming collection/list variant", "qingbangong.dll raw 0x157fba8")
candidate("/api/roaminginfos/period", "get", "roamingPeriod", "Sync & Roaming", "Roaming period/list variant", "qingbangong.dll raw 0x157fb34")
candidate("/api/roaminginfos/max_opversion", "get", "roamingMaxOpVersion", "Sync & Roaming", "Get max roaming operation version/cursor", "qingbangong.dll raw 0x16833b4")
candidate("/api/v2/roaminginfos/{roaming_id}", "get", "roamingInfoV2", "Sync & Roaming", "v2 roaming info detail", "qingbangong.dll raw 0x157fed8")
candidate("/api/roaminginfo", "get", "roamingInfoSingular", "Sync & Roaming", "Singular roaming info resource", "qingbangong.dll raw 0x157fbfc")
candidate("/api/roamingfiles/blocked", "get", "roamingFilesBlocked", "Sync & Roaming", "List blocked roaming files", "qingbangong.dll raw 0x157948c")
candidate("/p/filetransfer/notify_devices", "post", "transferNotifyDevices", "Devices & Transfer", "Notify target devices for file transfer", "qingbangong.dll raw 0x1683a54", servers=["account_wps"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/p/user/me/devices", "get", "devicesMe", "Devices & Transfer", "List current user's devices", "qingbangong.dll raw 0x1580c00/0x1683268", servers=["account_wps"])
candidate("/api/v2/devicemgr/mine/devices", "get", "devicesMgrMine", "Devices & Transfer", "Device manager: own devices", "qingbangong.dll raw 0x1683a00")
candidate("/api/v2/devicemgr/startpage/devices", "get", "devicesMgrStartpage", "Devices & Transfer", "Device manager: devices shown on start page", "qingbangong.dll raw 0x1683a30")
candidate("/api/v3/device/limit", "get", "devicesLimit", "Devices & Transfer", "Get device count/session limits", "qingbangong.dll raw 0x1683340")
candidate("/api/v1/device/list", "get", "devicesListV1", "Devices & Transfer", "List devices (v1)", "qingbangong.dll raw 0x16845e8")
candidate("/api/v2/device/list", "get", "devicesListV2", "Devices & Transfer", "List devices (v2)", "qingbangong.dll raw 0x16845fc")
candidate("/api/v1/device/register", "post", "devicesRegisterV1", "Devices & Transfer", "Register current device", "qingbangong.dll raw 0x168467c; native kaccountsdk /api/v3/device/trust and /cmgr/v1/devices-code/compute also participate.", json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v1/device", "get", "devicesInfoV1", "Devices & Transfer", "Get/default device resource", "qingbangong.dll raw 0x16846a0; method inferred.")
candidate("/api/v1/device/{device_id}/apps/{app_id}/users/{user_id}", "post", "devicesAppUser", "Devices & Transfer", "Device/app/user association operation", "qingbangong.dll raw 0x1684658; method inferred.", params=[path_param("device_id", "Device id"), path_param("app_id", "App id"), path_param("user_id", "User id")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/send/devices", "get", "sendDevices", "Devices & Transfer", "List send-to-device targets", "qingbangong.dll raw 0x1684774 /api/send/devices?devicetype=android", params=[query("devicetype", "Device type filter")])
candidate("/api/send/files", "get", "sendFiles", "Devices & Transfer", "List files offered for device-to-device send", "qingbangong.dll raw 0x168479c/0x16847d0; params deviceId,source_device_id,offset,count.", params=[query("deviceId", "Target device id"), query("source_device_id", "Source device id"), query("offset", "Offset", schema="integer"), query("count", "Count", schema="integer")])
candidate("/api/v2/filetransfer", "get", "fileTransferRecords", "Devices & Transfer", "List/manage cross-device file transfer records", "qingbangong.dll raw 0x1615304; qing strings also p/filetransfer. Method inferred.", params=[query("offset", "Offset", schema="integer"), query("count", "Count", schema="integer")])
candidate("/api/v2/filetransfer", "post", "fileTransferCreate", "Devices & Transfer", "Create/continue cross-device transfer", "qingbangong.dll raw 0x1615304; method inferred.", json_schema=schema_ref("GenericCandidateRequest"))

# SoftBus nearby transfer and cloud temp relay (ksoftbus.dll / ksoftbuscore.dll / protocol-catalog interim).
SB = "ksoftbus.dll / ksoftbuscore.dll static strings; requires live WPS session and nearby peer or temp relay; host is configuration-dependent."
candidate("/office/v5/message/softbus_device", "post", "softbusDeviceRegister", "Devices & Transfer", "Register/query SoftBus device endpoint", SB, servers=["qing"], json_schema={"type": "object", "properties": {"type": {"type": "string"}, "device_id": {"type": "string"}, "app_id": {"type": "string"}, "token": {"type": "string"}, "secret_key": {"type": "string"}, "expire": {"type": "integer"}, "timestamp": {"type": "integer"}, "result": {"type": "string"}}, "additionalProperties": True})
candidate("/api/v1/near/token", "post", "softbusNearToken", "Devices & Transfer", "Obtain near-field transfer auth token", SB, servers=["qing"], params=[header_param("Method", "Native generic signing header Method"), header_param("Client-Ver", "Native client version"), header_param("Client-Type", "wps-pc"), header_param("Date", "Signing date"), header_param("Authorization", "WPS signature")], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v1/near/secret", "post", "softbusNearSecret", "Devices & Transfer", "Obtain/derive near-field transfer secret", SB, servers=["qing"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/office/v5/message/softbus_transferhelper", "post", "softbusTransferHelper", "Devices & Transfer", "Cloud relay transfer-helper request", SB, servers=["qing"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/api/v1/streams/progress", "post", "softbusStreamProgress", "Devices & Transfer", "Report relay stream progress", SB, servers=["qing"], json_schema={"type": "object", "properties": {"stream_state": {"type": "integer"}, "push_offset": {"type": "integer", "format": "int64"}}, "additionalProperties": True})
candidate("/api/v1/streams/finish", "post", "softbusStreamFinish", "Devices & Transfer", "Finish/finalize relay stream", SB, servers=["qing"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/office/v5/message/softbus_transferhelper/v1/temp_store/request_upload", "post", "softbusTempRequestUpload", "Devices & Transfer", "Request temporary relay upload slot", "ksoftbuscore.dll temp_store/request_upload plus qingbangong.dll raw 0x1591788", servers=["qing"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/office/v5/message/softbus_transferhelper/v1/temp_store/s3_block", "post", "softbusTempS3Block", "Devices & Transfer", "Upload relay block to S3 temp store", "ksoftbuscore.dll temp_store/s3_block plus qingbangong.dll raw0x15917d0", servers=["qing"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/office/v5/message/softbus_transferhelper/v1/temp_store/download", "get", "softbusTempDownload", "Devices & Transfer", "Download temporary relay object", "ksoftbuscore.dll plus qingbangong.dll raw 0x1591060", servers=["qing"])
candidate("/office/v5/message/softbus_transferhelper/v1/temp_store/clear", "post", "softbusTempClear", "Devices & Transfer", "Clear temporary relay store", "qingbangong.dll raw 0x167bdc4", servers=["qing"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/office/v5/message/softbus_transferhelper/v1/temp_store/thumb", "get", "softbusTempThumb", "Devices & Transfer", "Get relay object thumbnail", "qingbangong.dll raw 0x167bf20", servers=["qing"])
candidate("/office/v5/message/softbus_msg", "post", "softbusMessage", "Devices & Transfer", "SoftBus message exchange", "qingbangong.dll raw 0x16927c0", servers=["qing"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/office/v5/message/softbus_device", "get", "softbusDeviceLookup", "Devices & Transfer", "Lookup SoftBus device metadata (GET variant)", "ksoftbus.dll route string; method variant inferred; qingbangong lists same path.", servers=["qing"], params=[query("device_id", "Optional device id")])

# Auxiliary HTTPDNS / info / telemetry services discovered by protocol-catalog.
candidate("/httpdns/v1", "post", "knetworkHttpDnsV1", "Auxiliary Network & Telemetry", "WPS HTTPDNS fallback query (v1)", "knetwork.dll RVA 0x6d3d8; POST at 0x68e6; form body domain=; Content-MD5, Date, Authorization headers.", servers=["httpdns1"], form={"type": "object", "properties": {"domain": {"type": "string"}}, "additionalProperties": True}, params=[header_param("Content-MD5", "Body MD5 (signature recipe not fully recovered)"), header_param("Date", "Signing date"), header_param("Authorization", "HTTPDNS authorization")])
candidate("/httpdns/v2", "post", "knetworkHttpDnsV2", "Auxiliary Network & Telemetry", "WPS HTTPDNS fallback query (v2)", "knetwork.dll RVA 0x6d3f8; same signed form request. Response keys include result,data,list,sign,rawHost,bestIp,bestIpv6,version,lookpath,checkelapse,ttlLastUpdate.", servers=["httpdns1", "httpdns2"], form={"type": "object", "properties": {"domain": {"type": "string"}}, "additionalProperties": True})
candidate("/wpsv6internet/cloudsvrdyn", "post", "wpscloudsvrDynReport", "Auxiliary Network & Telemetry", "Cloud service dynamic telemetry/config", "wpscloudsvrimp.dll UTF16 URL 0x5be40; kDynSdk report fields appid/source/isNeedReport/operation/result/timestamp/timeconsumption/issuccess.", servers=["telemetry_dyn"], json_schema=schema_ref("GenericCandidateRequest"))
candidate("/wpsv6internet/infos.ads", "get", "wpscloudsvrInfoAds", "Auxiliary Network & Telemetry", "Legacy info/ads config or telemetry companion", "wpscloudsvrimp.dll UTF16 URL 0x5def0; purpose unresolved.", servers=["telemetry_ic"])
candidate("/api/v5/tags/qc/item/app", "get", "tagsQcAppGet", "Favorites Tags Search", "Get quick-access/app tag metadata", "kpromewebapp.dll path builder RVA 0x500e8, app_id&type=app; headers Origin and Cookie wps_sid; runtime base host likely kdocs/drive, shown as drive here.", params=[query("app_id", "Application id"), query("type", "Static example app")])

# Sync-engine/yunkitapi final static routing evidence.
candidate("/drive/v1/user/group/files/{file_id}/localedit/check", "get", "syncLocalEditCheck", "Sync & Roaming", "Check whether a cloud file is being edited/has a newer cloud version before local edit/commit", "yunkitapi.dll RPC clouddoc.getFileLocalEditCheck maps to this route, RVA 0x1EAE60; ksyncengine RPC name 0xDBC44; GetFileLocalEditCheckArg. Exact call site/response schema unresolved.", servers=["drive"], params=[path_param("file_id", "File id")])
candidate("/api/v5/developer/fileoplog/query", "get", "syncFileOpLogQuery", "Sync & Roaming", "Pull file operation log/delta after version cursor", "yunkitapi.dll clouddoc.queryFileoplogList RVA 0x1E9648; query groupid,pullflag,minversion,maxversion,count,parentid,deviceid.", servers=["drive"], params=[query("groupid", "Group id"), query("pullflag", "Pull flag"), query("minversion", "Minimum op version"), query("maxversion", "Maximum op version"), query("count", "Count", schema="integer"), query("parentid", "Parent folder id"), query("deviceid", "Device id")])
candidate("/api/v5/developer/fileoplog/batchcheck", "post", "syncFileOpLogBatchCheck", "Sync & Roaming", "Check operation-log versions in batch", "yunkitapi.dll clouddoc.checkFileoplogVersion RVA 0x1E986C; body checkList. ksyncengine RPC name 0xDBB88.", json_schema={"type": "object", "properties": {"checkList": {"type": "array", "items": {"type": "object", "additionalProperties": True}}}, "additionalProperties": True})
candidate("/api/v5/developer/fileoplog/checksum", "post", "syncFileOpLogChecksum", "Sync & Roaming", "Verify operation-log checksum/integrity", "yunkitapi.dll clouddoc.checksumFileoplog RVA 0x1E9B58; body verifyList; ksync RPC 0xDBBA8.", json_schema={"type": "object", "properties": {"verifyList": {"type": "array", "items": {"type": "object", "additionalProperties": True}}}, "additionalProperties": True})
candidate("/api/v5/developer/fileoplog/getversion", "post", "syncFileOpLogGetVersion", "Sync & Roaming", "Resolve/get authoritative version for operation logs", "yunkitapi.dll clouddoc.getVersionFileoplog RVA 0x1E9F8C; body versionList; ksync RPC 0xDBBC4.", json_schema={"type": "object", "properties": {"versionList": {"type": "array", "items": {"type": "object", "additionalProperties": True}}}, "additionalProperties": True})
candidate("/api/ping", "get", "syncUploadPing", "Auxiliary Network & Telemetry", "Health/upload ping endpoint", "yunkitapi.dll RVA 0x1EB568 adjacent to uploadPing RPC name 0x1EB548; exact relation not proven.", servers=["drive"])

# 2026-12-21: cloudpushsdk candidates and live event-shape probes. The existing GET /v1/accountlogin
# candidate (loginAccountPasswordPage) is upgraded below after live anonymous page probing.
add("/api/v1/connectors", "get", "pushConnectors", "Native Push", "Fetch push connector endpoints/credentials",
    description="Live-verified 2026-12-21 on all three hosts: login.psvr.wps.cn (default/legacy; returns UDP connectors) and logintcp.wps.cn / logintcpnv.wps.cn with required lowercase query protocol=tcp|udp return HTTP200 JSON {Connectors:[{Weight,Addr,Protocol}], Token:<opaque hex, redacted>, Timeout:150, is_mark_chan:0}. Requests need Cookie and headers client-type, client-ver, client-chan (client-chan only checks non-empty; observed wps-pc). Missing headers give 400; missing wps_sid gives 401. For logintcp/logintcpnv, missing or wrong-case protocol query returns 400 non-JSON missing LoginReq.Protocol; POST returns 404. The native push transport is a persistent encrypted TCP/UDP QAbstractSocket channel, not this HTTP request; that channel itself was not live-tested.",
    servers=["push_login_psvr", "push_logintcp", "push_logintcpnv"], params=[header_param("client-type", "Observed value wps-pc; required"), header_param("client-chan", "Observed value wps-pc; only non-empty is checked"), header_param("client-ver", "Observed value 12.1.0.20784; required"), query("protocol", "Lowercase protocol selector tcp|udp; required by logintcp/logintcpnv and ignored/default-UDP by login.psvr. Uppercase Protocol= is rejected (400).")],
    response_schema="PushConnectorsResponse",
    confidence="verified-live",
    evidence=["cloudpushsdk.dll literal endpoints: login.psvr.wps.cn/api/v1/connectors, logintcp.wps.cn/api/v1/connectors, logintcpnv.wps.cn/api/v1/connectors.", "Live 2026-12-21 GET login.psvr.wps.cn/api/v1/connectors with Cookie + client-type/client-chan/client-ver returned HTTP200 JSON (Connectors, Token, Timeout, is_mark_chan; Token redacted).", "Live 2026-12-21 GET logintcp/logintcpnv with ?protocol=tcp|udp returned HTTP200 connector lists (:11111 TCP, :21111 UDP); missing lowercase protocol query returned 400 missing LoginReq.Protocol; POST returned 404."],
    runtime="Live 2026-12-21: login.psvr HTTP200 JSON (returns UDP connectors); logintcp/logintcpnv with lowercase protocol=tcp|udp HTTP200; missing query 400; POST 404. Token redacted. Persistent TCP/UDP channel not live-tested; static protocol details in ../07-cloudpush-protocol.md.", extensions={"x-http-method-confidence": "GET confirmed live on all three hosts; protocol query required on logintcp/logintcpnv"})
add("/params/login_params_tcp.json", "get", "pushConfigLoginTcp", "Native Push", "cloudpushsdk TCP login parameter config",
    description="cloudpushsdk config URL on login.wpscdn.cn. Live GET on 2026-12-21 returned HTTP200 {\"login_retry_rate\":100}.",
    servers=["login_cdn"], response_schema="PushLoginParams", confidence="verified-live",
    evidence=["cloudpushsdk.dll literal login.wpscdn.cn/params/login_params_tcp.json.", "Live 2026-12-21 GET returned HTTP200 {login_retry_rate:100}."],
    runtime="Live 2026-12-21: GET HTTP200 {login_retry_rate:100}.")
add("/params/login_params_udp.json", "get", "pushConfigLoginUdp", "Native Push", "cloudpushsdk UDP login parameter config",
    description="cloudpushsdk config URL on login.wpscdn.cn. Live GET on 2026-12-21 returned HTTP200 {\"login_retry_rate\":100}.",
    servers=["login_cdn"], response_schema="PushLoginParams", confidence="verified-live",
    evidence=["cloudpushsdk.dll literal login.wpscdn.cn/params/login_params_udp.json.", "Live 2026-12-21 GET returned HTTP200 {login_retry_rate:100}."],
    runtime="Live 2026-12-21: GET HTTP200 {login_retry_rate:100}.")
add("/params/public_keys.json", "get", "pushConfigPublicKeys", "Native Push", "cloudpushsdk public keys for channel auth/encryption",
    description="Config URL literal on login.wpscdn.cn found in cloudpushsdk.dll; likely public-key material for KAuth/KCloudChannelEncrypt but key type/usage is unverified. Anonymous GET on 2026-12-21 returned HTTP200 with keys.",
    servers=["login_cdn"], response_schema="NativeFreeformResponse", confidence="verified-live",
    evidence=["cloudpushsdk.dll literal login.wpscdn.cn/params/public_keys.json; KAuth/KCloudChannelEncrypt symbols.", "Anonymous live GET 2026-12-21 returned HTTP200 with keys (not reproduced)."],
    runtime="Live 2026-12-21: anonymous GET HTTP200 with keys; key format and usage not asserted.")
add("/api/v3/groups/{group_id}/events", "get", "eventsGroup", "Sync & Roaming", "Pull group changes/events (newest-first)",
    description="Group event pull API; also called by the native client. Live probe with offset=0&count=3 returned top-level events newest-first. Event.type values observed only file_create, file_delete, file_update; not exhaustive. Cloud push via cloudpushsdk is a separate persistent native channel (connector HTTP live-verified; persistent channel not live-tested).",
    servers=["drive", "v365"], params=[path_param("group_id", "Group id, e.g. 2438391622"), query("offset", "Pagination offset (0 observed)", schema="integer"), query("count", "Page size (3 observed; larger page sizes not asserted)", schema="integer")],
    response_schema="EventsEnvelope", confidence="verified-live",
    evidence=["Live read-only GET https://drive.wps.cn/api/v3/groups/2438391622/events?offset=0&count=3 returned HTTP200 on 2026-12-21; top-level events newest-first.", "qingbangong.dll raw 0x1682fc4 /api/v3/groups/%1/events."],
    runtime="Live read-only GET 2026-12-21: HTTP200, top-level events, newest-first, offset/count supported. Event-type list non-exhaustive.")
add("/api/v3/events", "get", "eventsGlobal", "Sync & Roaming", "Pull account/cloud change events (newest-first)",
    description="Global event pull API; also called by the native client. Live probe with offset=0&count=3 returned top-level events newest-first. Event.type values observed only file_create, file_delete, file_update; not exhaustive.",
    servers=["drive", "v365"], params=[query("offset", "Pagination offset (0 observed)", schema="integer"), query("count", "Page size (3 observed)", schema="integer")],
    response_schema="EventsEnvelope", confidence="verified-live",
    evidence=["Live read-only GET https://drive.wps.cn/api/v3/events?offset=0&count=3 returned HTTP200 on 2026-12-21; top-level events newest-first.", "qingbangong.dll raw 0x1682fe0 /api/v3/events."],
    runtime="Live read-only GET 2026-12-21: HTTP200, top-level events, newest-first, offset/count supported. Event-type list non-exhaustive.")
add("/api/v3/events/status_info", "get", "eventsStatus", "Sync & Roaming", "Get event channel status",
    description="Live 2026-12-21 top-level fields: groups, last_event_operatorid, last_eventid, shared. Inner shapes of groups/shared were not asserted. Native-static origin: qingbangong.dll raw 0x1683054.",
    servers=["drive", "v365"], response_schema="EventStatus", confidence="verified-live",
    evidence=["Live read-only GET https://drive.wps.cn/api/v3/events/status_info returned HTTP200 on 2026-12-21 with top-level groups,last_event_operatorid,last_eventid,shared.", "qingbangong.dll raw 0x1683054 /api/v3/events/status_info."],
    runtime="Live read-only GET 2026-12-21: HTTP200; top-level status fields recorded. Inner group/shared shapes not asserted.")

# Fresh-session read-only live probes (live-drive, after password login). These paths/methods returned result=ok on drive.wps.cn and 365.kdocs.cn/3rd/drive unless noted.
add("/api/v6/files/fullpath", "get", "filesFullPathV6", "Files & Folders", "Resolve full paths for multiple file ids (v6 current web client)",
    servers=["drive", "v365"], params=[query("fileids", "Comma-separated file ids, e.g. 410587359817,396684638777,396485263338")],
    confidence="verified-live", evidence=["Live read-only GET with three existing MoeTeam file ids on drive and 365 prefix."],
    runtime="GET200 result=ok on both hosts; body top-level keys failed,paths,result. GET /api/v5/files/fullpath with analogous query returned403 ApiAccessDenied; use v6 for current clients.")
add("/api/v6/search/files", "get", "searchFilesV6", "Favorites Tags Search", "Search files (v6 current web client)",
    servers=["drive", "v365"], params=[query("keyword", "Keyword"), query("searchname", "Legacy alias"), query("offset", "Offset", schema="integer"), query("count", "Count", schema="integer"), query("search_file_name", "Search name", schema="boolean"), query("search_file_content", "Search content", schema="boolean"), query("include_folder", "Include folders", schema="boolean"), query("sort_by", "Sort field"), query("order", "Sort order")],
    confidence="verified-live", evidence=["Live GET query for keyword/searchname 苏武, offset0 count10 on v365 and drive."],
    runtime="GET200 on both hosts; top-level keys include status,switch,total,files,cloud_policy,recall_rule,extra,nlp_result,extended_recall_keywords. GET /api/v3/search/files also200 with matching files; v5 GET200 with its own shape.")
add("/spaces/v2/user/spaces/usage/companies/{company_id}", "get", "spacesCompanyUsageV2", "Spaces & Account Info", "Get company space quota/usage (plussvr)",
    servers=["plussvr"], params=[path_param("company_id", "Company id, e.g. 619603640")],
    confidence="verified-live", evidence=["Live GET https://plussvr.wps.cn/spaces/v2/user/spaces/usage/companies/619603640."],
    runtime="GET200 top-level quota and usage.")
add("/spaces/v1/u/companies/{company_id}/groups/{group_id}/spaces", "get", "spacesGroupUsageV1", "Spaces & Account Info", "Get team/group space usage (plussvr)",
    servers=["plussvr"], params=[path_param("company_id", "Company id"), path_param("group_id", "Group id")],
    confidence="verified-live", evidence=["Live GET https://plussvr.wps.cn/spaces/v1/u/companies/619603640/groups/2438391622/spaces."],
    runtime="GET200 with group_usage and result=ok.")
candidate("/api/v5/spaces/userinfo/license", "get", "spacesUserLicenseV5", "Spaces & Account Info", "Query spaces user license", "Fresh live method matrix on both drive/v365: GET405, POST with empty JSON405, OPTIONS200 result=ok. Method/path candidate requires further verb/context discovery; route did not accept tested GET/POST.", servers=["drive", "v365"])
candidate("/api/v5/files/path/fullpath", "get", "filesPathFullpathV5", "Files & Folders", "Resolve full path (candidate observed only in live route probing)", "Fresh probes on both hosts: GET and POST returned HTTP404 result=ok. Candidate route may be obsolete; verified replacement is GET /api/v6/files/fullpath.", servers=["drive", "v365"], params=[query("fileids", "Comma-separated file ids")])


def mark_live(ids: set[str], runtime_note: str) -> None:
    """Promote existing candidate operations only after a matching live success was observed."""
    found = set()
    for path_item in SPEC["paths"].values():
        for op in path_item.values():
            if isinstance(op, dict) and op.get("operationId") in ids:
                op["x-confidence"] = "verified-live"
                op["x-runtime-validation"] = runtime_note
                found.add(op["operationId"])
    missing = ids - found
    if missing:
        raise KeyError(f"mark_live missing operationIds: {sorted(missing)}")


def note_runtime(ids: set[str], runtime_note: str) -> None:
    found = set()
    for path_item in SPEC["paths"].values():
        for op in path_item.values():
            if isinstance(op, dict) and op.get("operationId") in ids:
                op["x-runtime-validation"] = runtime_note
                found.add(op["operationId"])
    if found != ids:
        raise KeyError(f"note_runtime missing operationIds: {sorted(ids - found)}")


mark_live({
    "authUserInfo", "filesQuickList", "filesGroupPath", "filesMetadata", "recyclesListV5",
    "recyclesListV3", "favoritesList", "tagsSyncFolderItems",
    "searchFilesV3", "searchFilesV5", "filesPath", "companiesSpace",
}, "Fresh native password-login session live read-only probe on drive.wps.cn and 365.kdocs.cn/3rd/drive: expected GET returned HTTP200; response top-level keys and sanitized collections recorded in 06-live-probe-results.md.")
note_runtime({"eventsFile"}, "Not re-probed with the 2026-12-21 event-shape probes; remains native-static. Only status_info, group events and global events were live-verified that day.")
note_runtime({"eventsPullOffline"}, "Native-static offline fallback candidate; not live-tested. Whether pullInterval is a query, body or response field is unresolved.")
note_runtime({"filesFullPath"}, "Fresh probes: GET /api/v5/files/fullpath returned403 ApiAccessDenied on both hosts; POST with minimal/serialnum body returned404 result=ok. The current web client uses verified GET /api/v6/files/fullpath; keep this v5 POST only as legacy static candidate.")
note_runtime({"syncFolderList"}, "Fresh-session GET /drive/v1/user/sync/folder/list returned HTTP404 (empty/fault filter abort) on both hosts; alternate /3rd/drive/... and /v1/user/... prefixes also404. Route literal is native-static but unavailable as tested; may require runtime host/feature/context.")
note_runtime({"syncLocalEditCheck"}, "Fresh-session GET and POST /drive/v1/user/group/files/{id}/localedit/check returned HTTP404 on v365/drive; alternate prefixes also404. Native path remains static candidate and may require another runtime host/feature.")
note_runtime({"syncFileOpLogQuery"}, "Fresh-session GET and POST /api/v5/developer/fileoplog/query returned HTTP404 on v365/drive; trailing slash GET returned503. Alternate host also404. May require different host/runtime feature/params. Other fileoplog POST paths were not probed.")
note_runtime({"authUserLicense"}, "Fresh-session GET /api/mix/user/license on account.kdocs.cn and account.wps.cn returned HTTP404 result=LicenseNotFound; endpoint exists but needs valid license context or different host.")

# 2026-12-21: the existing GET /v1/accountlogin candidate was exercised anonymously as the official
# WebView2 login page. Upgrade it in place so its native evidence and operationId are preserved.
mark_live({"loginAccountPasswordPage"}, "Anonymous read-only GET of the official login URL https://account.wps.cn/v1/accountlogin?hidetitle=true returned HTTP200 on 2026-12-21 (WebView2 login page reachable; login completion not exercised).")
for _path_item in SPEC["paths"].values():
    _op = _path_item.get("get")
    if isinstance(_op, dict) and _op.get("operationId") == "loginAccountPasswordPage":
        _op["summary"] = "Official WebView2 account login page"
        _op["description"] = (
            "Native login URL literal found in kqingaccountsdk.dll at raw 0x24b280. Anonymous GET returned HTTP200 on 2026-12-21, "
            "proving the official WebView2 login page is reachable only. cookieCheck is an optional web/validation parameter, "
            "not a kaccountsdk/kqingaccountsdk native literal."
        )
        _op["responses"]["200"] = {
            "description": "Official login page (HTML) rendered by WebView2; anonymous HTTP200 observed 2026-12-21.",
            "content": {"text/html": {"schema": {"type": "string"}}},
        }
        _op["x-evidence"] = list(_op.get("x-evidence", [])) + [
            "Anonymous read-only GET of the official login URL returned HTTP200 on 2026-12-21.",
            "WebView2 is the native login host; page reachability only, no credential submission.",
        ]
        break
else:
    raise KeyError("loginAccountPasswordPage operation not found for 2026-12-21 upgrade")


# ---------------------------------------------------------------------------
# NWAFU campus SSO, CAS captcha and WPS native email/password login
# (2026-12-22; evidence: ../11-nwafu-direct-login-and-sdks.md and
# ../13-wps-email-password-login.md). These operations were implemented and
# live-verified after the original native-client extraction pass. The campus
# CAS host is separate from WPS; never forward CASTGC/JSESSIONID to WPS.
# ---------------------------------------------------------------------------
SERVERS["nwafu_cas"] = {
    "url": "https://authserver.nwafu.edu.cn",
    "description": "NWAFU campus CAS/identity provider for WPS exclusive account (company_code=nwafu) direct SSO login. Campus cookies stay on this host.",
}
SPEC["servers"].append(SERVERS["nwafu_cas"])
SPEC["tags"].extend([
    {"name": "NWAFU SSO & Captcha", "description": "Campus CAS direct login for WPS exclusive accounts (company_code=nwafu): AES password form, TOTP MFA, slider captcha (captchaSwitch=2) and YOLO image captcha (captchaSwitch=1)."},
    {"name": "WPS Email/Password Login", "description": "Native WPS account email/password sign-in at account.wps.cn/v1/accountlogin. The GeeTest v4 slider and its obfuscated w value run in a real browser; OpenList uses the distributed Playwright helper for that step and handles verification/auto re-login around it."},
])
SPEC["components"]["securitySchemes"]["nwafuCasCookies"] = {
    "type": "apiKey", "in": "cookie", "name": "JSESSIONID",
    "description": "NWAFU CAS session cookie jar (JSESSIONID/CASTGC etc.; exact names depend on the CAS node). Used only against authserver.nwafu.edu.cn and never forwarded to WPS. Renewed per login; treat as a secret.",
}
SPEC["components"]["securitySchemes"]["wpsLoginCsrf"] = {
    "type": "apiKey", "in": "cookie", "name": "csrf",
    "description": "Client-generated 32-character csrf value for the NWAFU SSO hand-off. It is stored as a .wps.cn cookie and mirrored in the X-CSRFToken header plus the csrfmiddlewaretoken form field for verify_active and passport login.",
}
SCHEMAS.update({
    "NwafuOAuthURLResponse": {
        "type": "object", "required": ["result", "url"],
        "properties": {"result": {"type": "string", "example": "ok"}, "msg": {"type": "string"}, "url": {"type": "string", "description": "Campus CAS login URL returned by WPS for company_code=nwafu."}},
        "additionalProperties": True,
    },
    "NwafuCasPasswordForm": {
        "type": "object", "required": ["username", "password", "execution", "lt"],
        "properties": {
            "_eventId": {"type": "string", "enum": ["submit"]},
            "username": {"type": "string", "description": "Campus student/staff number."},
            "password": {"type": "string", "description": "AES-128-CBC/PKCS#7 encrypted password, Base64: key is the first 16 UTF-8 bytes of pwdEncryptSalt from form#pwdFromId, IV is fresh 16 random characters, plaintext is 64 random characters followed by the password."},
            "captcha": {"type": "string", "description": "4-character getCaptcha.htl answer when captchaSwitch=1; empty/omitted for the slider flow (captchaSwitch=2)."},
            "cllt": {"type": "string", "description": "Login type extracted from form#pwdFromId (normally userNameLogin)."},
            "dllt": {"type": "string", "description": "Device/login type extracted from form#pwdFromId (normally generalLogin)."},
            "lt": {"type": "string", "description": "CAS login ticket from form#pwdFromId."},
            "execution": {"type": "string", "description": "CAS execution token from form#pwdFromId; rotate by re-fetching the form after a captcha rejection."},
        },
        "additionalProperties": True,
    },
    "NwafuCasReAuthSwitchForm": {
        "type": "object", "required": ["isMultifactor", "reAuthType", "service"],
        "properties": {"isMultifactor": {"type": "string", "example": "true"}, "reAuthType": {"type": "string", "description": "Factor selector; 10 is the campus TOTP/security-token OTP factor.", "example": "10"}, "service": {"type": "string", "description": "CAS service value from var reAuthParams."}},
        "additionalProperties": True,
    },
    "NwafuCasReAuthSubmitForm": {
        "type": "object", "required": ["service", "reAuthType", "isMultifactor", "otpCode"],
        "properties": {
            "service": {"type": "string"}, "reAuthType": {"type": "string", "example": "10"}, "isMultifactor": {"type": "string"},
            "password": {"type": "string", "example": ""}, "dynamicCode": {"type": "string", "example": ""}, "uuid": {"type": "string", "example": ""},
            "answer1": {"type": "string", "example": ""}, "answer2": {"type": "string", "example": ""},
            "otpCode": {"type": "string", "description": "RFC 6238 TOTP: SHA-1, 30-second period, 6 digits. A code is single-use per 30s window; after a rejected/late attempt wait for a new window."},
            "skipTmpReAuth": {"type": "string", "enum": ["false"]},
        },
        "additionalProperties": True,
    },
    "NwafuCheckCaptchaResponse": {
        "type": "object",
        "properties": {"isNeed": {"type": "boolean"}, "isNeeded": {"type": "boolean", "description": "Accepted alias seen in the CAS response shape."}},
        "additionalProperties": True,
        "description": "Best-effort hint. A malformed/non-2xx precheck is treated as unknown and the password POST response decides whether a captcha is required.",
    },
    "NwafuCasSliderChallenge": {
        "type": "object", "required": ["bigImage", "smallImage"],
        "properties": {"bigImage": {"type": "string", "description": "Base64 JPEG background with the jigsaw hole."}, "smallImage": {"type": "string", "description": "Base64 PNG puzzle piece including alpha outline and trailing safeSecure characters."}, "tagWidth": {"type": "integer"}, "yHeight": {"type": "integer"}},
        "additionalProperties": True,
    },
    "NwafuCasSliderVerifyForm": {
        "type": "object", "required": ["sign"],
        "properties": {"sign": {"type": "string", "description": "AES-128-CBC/PKCS#7(Base64) over random 64-char blind + JSON slider payload; key is derived from the last 16 atob characters of smallImage. Go/Rust/Java solvers generate it without a browser."}},
        "additionalProperties": True,
    },
    "NwafuCasSliderVerifyResponse": {
        "type": "object", "properties": {"errorCode": {"type": "integer", "example": 1}, "errorMsg": {"type": "string", "example": "success"}},
        "additionalProperties": True,
    },
    "NwafuVerifyActiveForm": {
        "type": "object", "required": ["csrfmiddlewaretoken"],
        "properties": {"csrfmiddlewaretoken": {"type": "string", "description": "Same client-generated 32-char csrf value stored in the .wps.cn cookie and X-CSRFToken header."}},
        "additionalProperties": {"type": "string"},
        "description": "Copy every query parameter (code, state, from, logintype, ...) from the WPS /permit/ssoafterlogin.html callback into the form and add csrfmiddlewaretoken.",
    },
    "NwafuVerifyActiveResponse": {
        "type": "object", "required": ["result", "ssid"],
        "properties": {"result": {"type": "string", "example": "ok"}, "ssid": {"type": "string", "description": "One-time hand-off id used by login/users and passport login."}, "msg": {"type": "string"}},
        "additionalProperties": True,
    },
    "NwafuLoginUsersResponse": {
        "type": "object", "required": ["result", "users"],
        "properties": {"result": {"type": "string", "example": "ok"}, "users": {"type": "array", "items": {"type": "object", "additionalProperties": True, "properties": {"userid": {"oneOf": [{"type": "string"}, {"type": "integer"}]}, "default_select": {"type": "boolean"}, "name": {"type": "string"}}}}, "msg": {"type": "string"}},
        "additionalProperties": True,
    },
    "NwafuPassportLoginRequest": {
        "type": "object", "required": ["user_ids", "ssid", "slv"],
        "properties": {
            "user_ids": {"type": "array", "items": {"oneOf": [{"type": "string"}, {"type": "integer"}]}, "description": "Selected userid(s) from /api/v3/login/users; a single-element array is used for the typical campus account."},
            "ssid": {"type": "string"}, "from": {"type": "string", "example": ""}, "page": {"type": "string", "description": "logintype from callback query/state; normally applogin.", "example": "applogin"},
            "append_only": {"type": "boolean", "example": False}, "slv": {"type": "string", "example": "none", "description": "For the NWAFU web SSO flow slv=none is accepted; no native-device ECDSA signature is needed."},
        },
        "additionalProperties": True,
    },
    "NwafuPassportLoginResponse": {
        "type": "object", "required": ["result"],
        "properties": {"result": {"type": "string", "example": "ok"}, "msg": {"type": "string"}, "error": {"type": "string"}},
        "additionalProperties": True,
        "description": "On success the response Set-Cookie headers issue the WPS session (wps_sid, kso_sid, rtk, itk, exp, nexp, ...). Verify with /api/v3/islogin before publishing the Cookie header.",
    },
})

add("/authserver/login", "get", "nwafuCasLoginPage", "NWAFU SSO & Captcha", "Fetch NWAFU CAS login form (execution/lt/pwdEncryptSalt/captchaSwitch)",
    description="GET the campus CAS login URL returned by /p/oauth/url. Parse only inside form#pwdFromId for execution, lt, pwdEncryptSalt and input names; read var captchaSwitch = \"1\"|\"2\" from the page. With ?service=<CAS service URL> after authentication this endpoint issues a 302 to account.wps.cn/permit/ssoafterlogin.html with code/state/from/logintype query values. CAS session cookies (CASTGC/JSESSIONID) must never be forwarded to WPS.",
    servers=["nwafu_cas"], params=[query("service", "CAS service URL; required for the post-TOTP ticket issuing GET, not for the initial form fetch.")],
    responses={"200": {"description": "CAS login HTML form or MFA page; contains form#pwdFromId, execution, lt, pwdEncryptSalt and captchaSwitch.", "content": {"text/html": {"schema": {"type": "string"}}}}, "302": {"description": "After authenticated login with service: Location redirects to the WPS SSO bootstrap callback.", "headers": {"Location": {"schema": {"type": "string"}}}}, "default": {"description": "CAS error HTML or redirect."}},
    confidence="verified-live", evidence=["drivers/wps/nwafu_login.go (edges 1-2, 6, 8); CloudSync sdk/rust/src/auth/nwafu.rs; docs/11-nwafu-direct-login-and-sdks.md."], runtime="Live NWAFU direct logins succeeded in OpenList Go (+Rust/Java SDK) on 2026-12-22; Go live test forced a refreshed slider challenge then completed password+TOTP.", security=[{"nwafuCasCookies": []}])

add("/authserver/login", "post", "nwafuCasPasswordLogin", "NWAFU SSO & Captcha", "Submit AES-encrypted campus password (expect 302 reAuthLoginView)",
    description="AES-128-CBC/PKCS#7 password field: key = first 16 bytes of pwdEncryptSalt, random 16-char IV, plaintext = 64 random chars + password, Base64. Send form fields from the refreshed page plus optional captcha. A 302 whose Location contains reAuthLoginView means the password was accepted and MFA is next. Captcha-worded or ambiguous failures may retry on a refreshed form with a new captcha; clear wrong-password responses are non-retryable.",
    servers=["nwafu_cas"], body=form_body(schema_ref("NwafuCasPasswordForm")),
    responses={"302": {"description": "Password accepted; Location points to the CAS reAuthLoginView MFA page containing var reAuthParams.", "headers": {"Location": {"schema": {"type": "string"}}}}, "200": {"description": "Rejected form or captcha/credential error page; re-fetch the form for a rotated execution token and pwdEncryptSalt.", "content": {"text/html": {"schema": {"type": "string"}}}}, "default": {"description": "CAS error/redirect."}},
    confidence="verified-live", evidence=["drivers/wps/nwafu_login.go passwordForm; docs/11-nwafu-direct-login-and-sdks.md step 3."], runtime="Live NWAFU login: encrypted password POST 302 reAuthLoginView; verified by Go driver and Rust/Java SDK on 2026-12-22.", security=[{"nwafuCasCookies": []}])

add("/authserver/reAuthCheck/changeReAuthType.do", "post", "nwafuCasChangeReAuthType", "NWAFU SSO & Captcha", "Switch MFA factor to TOTP (reAuthType=10)",
    description="Parse var reAuthParams from the MFA page; default factor may be another method. POST AJAX form with isMultifactor, reAuthType=10 and service. Response JSON has code/message; success code 0 is expected before submitting the OTP. Headers: X-Requested-With, Origin, Referer, JSON accept.",
    servers=["nwafu_cas"], body=form_body(schema_ref("NwafuCasReAuthSwitchForm")), params=[header_param("X-Requested-With", "XMLHttpRequest"), header_param("Origin", "https://authserver.nwafu.edu.cn")],
    responses={"200": {"description": "JSON code/message acknowledging the factor switch (code 0 expected).", "content": json_body(schema_ref("NativeFreeformResponse"))}, "default": {"description": "CAS/JSON error; retry may require re-fetching MFA page."}},
    confidence="verified-live", evidence=["drivers/wps/nwafu_login.go mfa-switch-otp; docs/11-nwafu-direct-login-and-sdks.md step 4."], runtime="Live NWAFU direct login switched to OTP and proceeded to TOTP submission (2026-12-22).", security=[{"nwafuCasCookies": []}])

add("/authserver/reAuthCheck/reAuthSubmit.do", "post", "nwafuCasSubmitTOTP", "NWAFU SSO & Captcha", "Submit RFC 6238 TOTP OTP for campus MFA",
    description="POST AJAX form carrying service, reAuthType=10, isMultifactor, otpCode and skipTmpReAuth=false (other answer fields empty). TOTP is SHA-1/30s/6 digits; the campus rejects reuse in the same 30s window, so failed attempts must wait for the next window / next code. OpenList tries the current step and adjacent skew steps, and marks the used window globally per process. A 200 body containing reAuth_success means MFA passed; then GET /authserver/login?service=... issues the ticket.",
    servers=["nwafu_cas"], body=form_body(schema_ref("NwafuCasReAuthSubmitForm")), params=[header_param("X-Requested-With", "XMLHttpRequest")],
    responses={"200": {"description": "reAuth_success (or JSON/HTML indicating a rejected/reused OTP).", "content": {"text/html": {"schema": {"type": "string"}}}}, "default": {"description": "CAS error/rejection."}},
    confidence="verified-live", evidence=["drivers/wps/nwafu_login.go totp-submit; docs/11-nwafu-direct-login-and-sdks.md step 5."], runtime="Live NWAFU login TOTP accepted; docs record same-window code reuse rejection and next-window retry.", security=[{"nwafuCasCookies": []}])

add("/authserver/checkNeedCaptcha.htl", "get", "nwafuCasCheckNeedCaptcha", "NWAFU SSO & Captcha", "Best-effort precheck: does the next password POST need a captcha?",
    description="AJAX hint; query username and millisecond cache-buster _. Response is {isNeed:boolean} (alternative isNeeded). A malformed or failing precheck is deliberately treated as unknown, not fatal: the password POST response still forces a captcha retry when needed.",
    servers=["nwafu_cas"], params=[query("username", "Campus username", True), query("_", "Millisecond timestamp cache buster")],
    responses={"200": {"description": "JSON with isNeed / isNeeded boolean.", "content": json_body(schema_ref("NwafuCheckCaptchaResponse"))}, "default": {"description": "Precheck unavailable; caller defers to password response."}},
    confidence="verified-live", evidence=["drivers/wps/nwafu_captcha_login.go nwafuCheckNeedCaptcha; docs/11-nwafu-direct-login-and-sdks.md."], runtime="Called before every NWAFU password POST in live Go/Rust/Java logins; malformed responses are explicitly tolerated.", security=[{"nwafuCasCookies": []}])

add("/authserver/getCaptcha.htl", "get", "nwafuCasGetImageCaptcha", "NWAFU SSO & Captcha", "Fetch the 4-character image captcha (captchaSwitch=1)",
    description="Only used when the CAS login page declares captchaSwitch=1. Returns a JPEG (magic FFD8, >100 bytes) holding a 4-character ASCII alphanumeric code; submit it as the password form's captcha field. OpenList writes the JPEG to a private temp file, runs the native ONNX Runtime YOLO helper once, and deletes the file; helper configuration: nwafu_captcha_yolo_cmd > NWAFU_CAPTCHA_YOLO_CMD/OPENLIST_NWAFU_YOLO > tools/captcha-yolo/bin beside the binary/cwd; NWAFU_CAPTCHA_YOLO_PROVIDER=auto|cpu|dml|cuda|winml; NWAFU_CAPTCHA_IMAGE=off disables solving. Current production CAS declares captchaSwitch=2 (slider), so this image path is covered by mock/fixture tests only.",
    servers=["nwafu_cas"], params=[header_param("X-Requested-With", "XMLHttpRequest"), header_param("Accept", "image/*")],
    responses={"200": {"description": "JPEG image captcha.", "content": {"image/jpeg": {"schema": {"type": "string", "format": "binary"}}}}, "default": {"description": "HTML/error page (rejected because it lacks JPEG magic)."}},
    confidence="driver-code", evidence=["drivers/wps/nwafu_captcha_image.go nwafuFetchImageCaptcha/nwafuSolveImageCaptcha; drivers/wps/nwafu_captcha_image_test.go; docs/11-nwafu-direct-login-and-sdks.md (captchaSwitch=1 section)."], runtime="Image helper verified on real NWAFU captcha fixtures; switch=1 live login not triggered because production CAS currently returns captchaSwitch=2. NWAFU_CAPTCHA_IMAGE=off disables.", security=[{"nwafuCasCookies": []}])

add("/authserver/common/toSliderCaptcha.htl", "get", "nwafuCasSliderPage", "NWAFU SSO & Captcha", "Load the slider captcha page (captchaSwitch=2)",
    description="AJAX request (X-Requested-With: XMLHttpRequest, Referer = CAS login page). Success returns HTML containing sliderDiv; the page is 280x155 CSS pixels. Follow with openSliderCaptcha.htl. Production CAS currently advertises captchaSwitch=2. The pure-Go solver needs no browser/API/model.",
    servers=["nwafu_cas"], responses={"200": {"description": "Slider captcha HTML containing sliderDiv.", "content": {"text/html": {"schema": {"type": "string"}}}}, "default": {"description": "CAS error/unavailable."}},
    confidence="verified-live", evidence=["drivers/wps/nwafu_captcha_login.go nwafuVerifySliderOnce; docs/11-nwafu-direct-login-and-sdks.md (slider flow)."], runtime="Live forced-slider NWAFU login passed on 2026-12-22 after bounded retries; production login page also uses captchaSwitch=2.", security=[{"nwafuCasCookies": []}])

add("/authserver/common/openSliderCaptcha.htl", "get", "nwafuCasOpenSliderCaptcha", "NWAFU SSO & Captcha", "Fetch a fresh slider challenge (bigImage/smallImage/tagWidth/yHeight)",
    description="Returns JSON base64 images. smallImage alpha>128 gives the jigsaw outline; bigImage min(R,G,B) white-hole outline gives a correlation peak; moveLength = x*280/bigImageNaturalWidth. Trailing 16 Base64-decoded chars of smallImage form safeSecure, used to derive the AES sign key. The Go solver drags 19-22 humanized points with total duration sum(tracks[].c) before POSTing verifySliderCaptcha.",
    servers=["nwafu_cas"], responses={"200": {"description": "Fresh slider challenge JSON.", "content": json_body(schema_ref("NwafuCasSliderChallenge"))}, "default": {"description": "CAS error/unavailable."}},
    confidence="verified-live", evidence=["drivers/wps/nwafu_captcha.go; drivers/wps/nwafu_captcha_login.go; docs/11-nwafu-direct-login-and-sdks.md."], runtime="Exercised by live NWAFU slider login (captchaSwitch=2), including a weak-score rejection followed by a fresh challenge and success.", security=[{"nwafuCasCookies": []}])

add("/authserver/common/verifySliderCaptcha.htl", "post", "nwafuCasVerifySliderCaptcha", "NWAFU SSO & Captcha", "Verify the slider drag (form sign=AES(JSON payload))",
    description="POST form sign=<AES-128-CBC/PKCS#7 Base64>. Plaintext is 64 random chars + JSON payload (target x, tracks with a/b/c timing); key is derived from the challenge's safeSecure. Wait sum(tracks[].c) before sending. A response {\"errorCode\":1,\"errorMsg\":\"success\"} (or errorMsg=success) means the captcha is solved; otherwise retry with a fresh challenge within a bounded count.",
    servers=["nwafu_cas"], body=form_body(schema_ref("NwafuCasSliderVerifyForm")),
    responses={"200": {"description": "JSON errorCode/errorMsg; errorCode=1 and errorMsg=success is accepted.", "content": json_body(schema_ref("NwafuCasSliderVerifyResponse"))}, "default": {"description": "CAS rejection/error; caller may fetch a fresh challenge."}},
    confidence="verified-live", evidence=["drivers/wps/nwafu_captcha.go; drivers/wps/nwafu_captcha_login.go; docs/11-nwafu-direct-login-and-sdks.md."], runtime="Live verifySliderCaptcha returned {errorCode:1,errorMsg:success} for forced and automatic production slide flow (2026-12-22).", security=[{"nwafuCasCookies": []}])

add("/api/v4/oauth/plus/verify_active", "post", "nwafuWpsVerifyActive", "NWAFU SSO & Captcha", "Exchange CAS ticket callback for a WPS SSO hand-off ssid",
    description="After following the callback to account.wps.cn/permit/ssoafterlogin.html, copy all callback query values into a form, add csrfmiddlewaretoken and send with the client-generated 32-char csrf cookie and X-CSRFToken header plus Referer of the callback. Success is {result:'ok', ssid:'...'}. The csrf value is generated client-side (common.js alphabet), stored on .wps.cn, and reused for the final passport login.",
    servers=["account_wps"], body=form_body(schema_ref("NwafuVerifyActiveForm")), params=[header_param("X-CSRFToken", "Same 32-char csrf value as the cookie/form field", True), header_param("X-Requested-With", "XMLHttpRequest")],
    responses={"200": {"description": "JSON with result=ok and ssid.", "content": json_body(schema_ref("NwafuVerifyActiveResponse"))}, "default": {"description": "WPS error envelope or HTML error."}},
    confidence="verified-live", evidence=["drivers/wps/nwafu_login.go step 9 verify_active; docs/11-nwafu-direct-login-and-sdks.md steps 7-8."], runtime="Live NWAFU direct login exchanged callback for ssid and switched WPS session; Go + Rust/Java SDK verified 2026-12-22.", security=[])

add("/permit/ssoafterlogin.html", "get", "nwafuWpsSsoBootstrap", "NWAFU SSO & Captcha", "WPS SSO bootstrap page reached after campus CAS ticket issuance",
    description="GET with the CAS callback query (code/state/from/logintype etc.) after the CAS service-ticket redirect. The response page and cookies seed the WPS hand-off; copy its callback query into verify_active. Do not forward campus CAS cookies to WPS.",
    servers=["account_wps"], params=[query("code", "CAS callback code (also may be present as one-time callback query)."), query("state", "Opaque state; contains logintype metadata."), query("from", "Callback source; passed to passport login."), query("logintype", "Login type, normally applogin.")],
    responses={"200": {"description": "WPS SSO bootstrap HTML (possibly redirect/interstitial).", "content": {"text/html": {"schema": {"type": "string"}}}}, "302": {"description": "Bootstrap redirect; follow while retaining WPS cookies.", "headers": {"Location": {"schema": {"type": "string"}}}}},
    confidence="verified-live", evidence=["drivers/wps/nwafu_login.go steps 8-9; docs/11-nwafu-direct-login-and-sdks.md steps 6-7."], runtime="Live NWAFU direct login followed CAS redirect to this callback and completed WPS session exchange (2026-12-22).", security=[])

# Upgrade pre-existing candidate operations in place with the newer, live-verified
# login flows. OperationIds are kept so existing links remain valid.
def _login_op(op_id):
    for _path_item in SPEC["paths"].values():
        for _op in _path_item.values():
            if isinstance(_op, dict) and _op.get("operationId") == op_id:
                return _op
    raise KeyError("login op not found: " + op_id)

def _append_tag(op, tag):
    if tag not in op.setdefault("tags", []):
        op["tags"].append(tag)

_p = _login_op("loginAccountPasswordPage")
_append_tag(_p, "WPS Email/Password Login")
_p["summary"] = "WPS account email/password login page (GeeTest v4 browser flow)"
_p["description"] = ("Official WPS email/password login page. The native WebView2 login URL literal was found in kqingaccountsdk.dll (raw 0x24b280); anonymous HTTP200 was observed on 2026-12-21. OpenList's distributed Playwright helper loads this page with ?keeponline=true&loginpageiframe=true, fills #email/#password, clicks #login and solves the GeeTest v4 slider in the page. The server-required w parameter is generated by the page's obfuscated JavaScript, so plain HTTP POST is not reliable; the helper exposes only the resulting session cookies. DOM observations: .geetest_btn, .geetest_bg, .geetest_slice_bg, .geetest_slice (2026-12-22). Headless is tried first; a visible headed retry is automatic on challenge/failure; wps_email_headed=true forces headed. Helpers and credentials stay local; passwords are supplied via env, never argv.")
_p.setdefault("parameters", []).extend([
    query("keeponline", "Keep session alive; helper sends true."),
    query("loginpageiframe", "Render login page for iframe; helper sends true."),
])
_p["security"] = []
_p["x-confidence"] = "verified-live"
_p["x-runtime-validation"] = ("HTTP200 reachability on 2026-12-21; 2026-12-22 15:08-15:09: real helper + WPS service completed Go email login, islogin on both domains, grant_token renewal, drive group read, and a forced runtime 401 -> helper re-login -> retry. Headless success remains sensitive to WPS/GeeTest risk control; headed mode is available.")
_ev = list(_p.get("x-evidence", []))
_ev += ["drivers/wps/docs/13-wps-email-password-login.md; tools/wps-email-login/wps-email-login.mjs; drivers/wps/wps_email_live_test.go.", "GeeTest v4 slider is solved by pure-JS canvas analysis inside the browser helper; no Python or cloud CAPTCHA service."]
_p["x-evidence"] = _ev

_p = _login_op("loginAccountPassword")
_append_tag(_p, "WPS Email/Password Login")
_p["description"] = ("Native POST candidate for the account/password login page endpoint. OpenList's email/password flow does NOT call this as a direct JSON API: the official page submits in-browser after a GeeTest v4 slider whose w parameter is produced by obfuscated page JavaScript. The helper drives GET /v1/accountlogin with real browser automation instead. Keep this POST only as a static candidate; exact GeeTest v4 POST fields/w/signature remain unverified.")
_p["x-runtime-validation"] = "Not called directly by the OpenList WPS email helper; GeeTest v4 w parameter is JS-generated. Browser page flow was live-verified (see loginAccountPasswordPage)."

_p = _login_op("authNativeLogin")
_append_tag(_p, "NWAFU SSO & Captcha")
_p["summary"] = "Issue WPS web session from a native account / NWAFU SSO hand-off"
_p["description"] = ("Final session-issuing call for the NWAFU direct SSO flow: JSON {user_ids:[userid], ssid, from:\"\", page:\"applogin\", append_only:false, slv:\"none\"}. The single userid comes from GET /api/v3/login/users?ssid=...; from/page come from the WPS SSO callback query; X-CSRFToken and a .wps.cn csrf cookie are sent. slv=none is accepted for this web flow (no device ECDSA). Response Set-Cookie issues wps_sid/kso_sid/rtk/itk/exp/nexp/etc.; verify via /api/v3/islogin and never publish the new Cookie header until verification succeeds. Also observed as a native account login candidate, hence account.kdocs.cn remains listed as a secondary server; the NWAFU flow uses account.wps.cn.")
_p["requestBody"] = {"required": True, "content": json_body(schema_ref("NwafuPassportLoginRequest"))}
_p["responses"]["200"] = {"description": "result=ok; Set-Cookie carries the WPS session cookies to capture. Verify islogin before persisting.", "headers": {"Set-Cookie": {"description": "Session cookie issuance/rotation (wps_sid, kso_sid, rtk, itk, exp, nexp, ...); never log values.", "schema": {"type": "array", "items": {"type": "string"}}}}, "content": json_body(schema_ref("NwafuPassportLoginResponse"))}
_p["security"] = []
_ev = list(_p.get("x-evidence", []))
_ev += ["drivers/wps/nwafu_login.go step 11; docs/11-nwafu-direct-login-and-sdks.md step 9; live user session capture 2026-12-22 (userid 1662033382, companyid 619603640)."]
_p["x-evidence"] = _ev
_p["x-confidence"] = "verified-live"
_p["x-runtime-validation"] = "Live NWAFU direct login POST returned result=ok and issued WPS session cookies (Go driver and Rust/Java SDK, 2026-12-22); /api/v3/islogin then returned ok."

_p = _login_op("qingLoginUsers")
_append_tag(_p, "NWAFU SSO & Captcha")
_p["summary"] = "List WPS accounts bound to an SSO/verification ssid"
_p["description"] = ("After verify_active returns ssid, GET with ssid, filter_rule=normal and check_rule=second_phone to enumerate accounts. The typical NWAFU campus identity has one account; select default_select or the only entry. Referer is account.wps.cn/v1/chooseaccount?ssid=<ssid>; this chooseaccount page itself is not fetched by the Go driver (it only supplies the referer).")
_p.setdefault("parameters", []).extend([
    query("filter_rule", "Account filter; NWAFU flow sends normal."),
    query("check_rule", "Secondary-phone check rule; NWAFU flow sends second_phone."),
])
_p["responses"]["200"] = {"description": "result=ok with users[]; each has userid (string or integer), default_select and display fields.", "content": json_body(schema_ref("NwafuLoginUsersResponse"))}
_p["security"] = []
_ev = list(_p.get("x-evidence", []))
_ev += ["drivers/wps/nwafu_login.go step 10; docs/11-nwafu-direct-login-and-sdks.md step 8; live account enumeration returned the single campus account."]
_p["x-evidence"] = _ev
_p["x-confidence"] = "verified-live"
_p["x-runtime-validation"] = "Live NWAFU direct login enumerated one user and selected it for passport login (2026-12-22)."

_p = _login_op("loginThirdPartyOAuthURL")
_append_tag(_p, "NWAFU SSO & Captcha")
_p["summary"] = "Get the CAS SSO login URL for a WPS exclusive account (company_code=nwafu)"
_p["description"] = ("GET https://account.wps.cn/ first to seed .wps.cn guest cookies, then GET /p/oauth/url?action=verify&utype=plus&lt=applogin&keeponline=1&company_code=nwafu&cb=https://account.wps.cn/v1/verifycallbackapp?lt=applogin&cb=. Response {result:'ok', url} is the authserver.nwafu.edu.cn CAS login URL; follow it in a campus-only cookie jar, not mixing CASTGC/JSESSIONID into WPS requests. The earlier generic provider parameter belongs to the static native-client candidate; the verified NWAFU query profile is listed here.")
_p.setdefault("parameters", []).extend([
    query("action", "NWAFU flow sends verify."), query("utype", "NWAFU flow sends plus."), query("lt", "NWAFU flow sends applogin."),
    query("keeponline", "NWAFU flow sends 1."), query("company_code", "Exclusive-account SSO code; NWAFU flow sends nwafu."),
    query("cb", "URL-encoded WPS callback: https://account.wps.cn/v1/verifycallbackapp?lt=applogin&cb=."),
])
_p["responses"]["200"] = {"description": "JSON {result:'ok', url:'https://authserver.nwafu.edu.cn/...'} (or generic third-party OAuth URL).", "content": json_body(schema_ref("NwafuOAuthURLResponse"))}
_p["security"] = []
_ev = list(_p.get("x-evidence", []))
_ev += ["drivers/wps/nwafu_login.go step 1-2; docs/11-nwafu-direct-login-and-sdks.md step 1; live Go/Rust/Java NWAFU direct logins 2026-12-22."]
_p["x-evidence"] = _ev
_p["x-confidence"] = "verified-live"
_p["x-runtime-validation"] = "Live NWAFU flow returned result=ok and a campus CAS login URL; callback was account.wps.cn/v1/verifycallbackapp?lt=applogin&cb=."

_p = _login_op("loginVerifyCallback")
_append_tag(_p, "NWAFU SSO & Captcha")
_p["description"] = ("Callback used after third-party/QR/SMS verification. The NWAFU SSO flow reuses this URL as cb in /p/oauth/url (?lt=applogin&cb=) and follows the CAS ticket redirect into /permit/ssoafterlogin.html; its query (code/state/from/logintype) must be preserved for verify_active.")
_p.setdefault("parameters", []).extend([query("lt", "Login type; applogin for NWAFU flow."), query("cb", "Nested callback marker observed as empty in the NWAFU OAuth URL.")])
_p["x-confidence"] = "verified-live"
_p["x-runtime-validation"] = "Reached as callback target during live NWAFU direct login; CAS redirect handed off to WPS SSO bootstrap (2026-12-22)."

_p = _login_op("authIslogin")
_ev = list(_p.get("x-evidence", []))
_ev += ["Live WPS email/password helper login verified islogin result=ok on account.kdocs.cn and account.wps.cn (2026-12-22 15:08).", "NWAFU direct SSO login also ends by verifying islogin result=ok; userid=1662033382 companyid=619603640."]
_p["x-evidence"] = _ev
_p["x-runtime-validation"] = ("Live HTTP 200 with provided session (WPS365 EDU company account); additionally used as the final verification step for both the NWAFU direct SSO flow and WPS native email/password helper login, including forced 401 re-login (2026-12-22).")

_p = _login_op("authGrantTokenRefresh")
_ev = list(_p.get("x-evidence", []))
_ev += ["WPS native email/password helper login followed by islogin on both domains and grant_token renewal succeeded live (2026-12-22 15:08-15:09); a forced runtime 401 triggered helper re-login and retry."]
_p["x-evidence"] = _ev
_p["x-runtime-validation"] = _p.get("x-runtime-validation", "") + " Email/password helper login and forced 401 re-login also renewed and persisted the session live on 2026-12-22."

SPEC["x-wps-research"]["login-flows-2026-12-22"] = {
    "version": "2026-12-22",
    "nwafu-direct-sso": {
        "report": "../11-nwafu-direct-login-and-sdks.md",
        "implementation": ["drivers/wps/nwafu_login.go", "drivers/wps/nwafu_captcha.go", "drivers/wps/nwafu_captcha_image.go", "drivers/wps/nwafu_captcha_login.go", "drivers/wps/nwafu_relogin.go"],
        "trigger": "nwafu_username + nwafu_password + nwafu_totp_secret configured, and no usable Cookie/WPS email credentials. Cookie > WPS email/password > NWAFU SSO precedence.",
        "steps": [
            "GET https://account.wps.cn/ (seed guest cookies)",
            "GET /p/oauth/url?action=verify&utype=plus&lt=applogin&keeponline=1&company_code=nwafu&cb=... -> {result,url}",
            "GET <CAS url> -> form#pwdFromId execution/lt/pwdEncryptSalt + captchaSwitch",
            "GET /authserver/checkNeedCaptcha.htl?username=...&_=millis (best effort)",
            "If captchaSwitch=1: GET /authserver/getCaptcha.htl -> 4-char JPEG -> native YOLO helper; else solve slider via toSlider/openSlider/verifySlider",
            "POST /authserver/login (AES password form) -> 302 reAuthLoginView",
            "GET reAuthLoginView -> var reAuthParams; POST changeReAuthType.do (reAuthType=10); POST reAuthSubmit.do with RFC6238 TOTP",
            "GET /authserver/login?service=<service> -> 302 account.wps.cn/permit/ssoafterlogin.html; follow with callback query preserved",
            "Client-generate 32-char csrf as .wps.cn cookie; POST /api/v4/oauth/plus/verify_active (callback query + csrfmiddlewaretoken) -> ssid",
            "GET /api/v3/login/users?ssid=...&filter_rule=normal&check_rule=second_phone -> userid",
            "POST /passport/secure/api/login {user_ids:[userid],ssid,from,page,append_only:false,slv:'none'} -> Set-Cookie session",
            "GET /api/v3/islogin result=ok; capture only .wps.cn cookies (never CAS cookies)",
        ],
        "captcha": {
            "policy": "CAS login page var captchaSwitch: production 2026-12-22 = 2 (slider); switch=1 is 4-character image captcha.",
            "slider": {"solver": "pure Go standard library (drivers/wps/nwafu_captcha.go); alpha-outline/luminance correlation, humanized 19-22-point trajectory; sign=AES-CBC over random64+JSON with key from safeSecure", "endpoints": ["/authserver/common/toSliderCaptcha.htl", "/authserver/common/openSliderCaptcha.htl", "/authserver/common/verifySliderCaptcha.htl"], "env": ["NWAFU_CAPTCHA_SLIDER=off disables", "NWAFU_CAPTCHA_FORCE=1 forced self-test", "NWAFU_CAPTCHA_MAX_ATTEMPTS", "NWAFU_CAPTCHA_TRACE=1"]},
            "image": {"solver": "native ONNX Runtime YOLO helper one-shot process; no Python", "endpoint": "/authserver/getCaptcha.htl", "config": ["nwafu_captcha_yolo_cmd", "NWAFU_CAPTCHA_YOLO_CMD", "OPENLIST_NWAFU_YOLO", "NWAFU_CAPTCHA_YOLO_PROVIDER=auto|cpu|dml|cuda|winml", "NWAFU_CAPTCHA_IMAGE=off"], "production_live": "not triggered: current production CAS uses switch=2; mock and fixture/helper tests cover switch=1"},
        },
        "totp": {"algorithm": "RFC6238 HMAC-SHA1, 30s, 6 digits", "notes": "single-use per 30s window; retry must wait for a fresh window"},
        "auto_relogin": "Missing/expired Cookie, failed grant_token renewal, and runtime 401/userNotLogin/TokenInvalid trigger a bounded full NWAFU login; one retry per request; renewal loop backs off 30s..15min.",
        "live": "Go driver, Rust SDK and Java SDK direct logins all succeeded on 2026-12-22 (userid 1662033382, companyid 619603640); automatic re-login after an invalid Cookie succeeded; forced slider live pass.",
    },
    "wps-email-password": {
        "report": "../13-wps-email-password-login.md",
        "implementation": ["drivers/wps/wps_email_login.go", "tools/wps-email-login/wps-email-login.mjs"],
        "trigger": "wps_email + wps_password configured (or WPS_EMAIL/WPS_PASSWORD env); takes precedence over NWAFU when both configured.",
        "browser_step": "GET https://account.wps.cn/v1/accountlogin?keeponline=true&loginpageiframe=true; fill #email/#password, click #login; GeeTest v4 slider appears (.geetest_btn/.geetest_bg/.geetest_slice); pure-JS canvas solver computes drag offset and Playwright performs humanized mouse drag; the in-page obfuscated JS produces the GeeTest w parameter and submits the login.",
        "helper": "Node.js >= 20 + system Chrome/Edge via playwright-core; headless then automatic headed retry once; wps_email_headed=true forces headed; password only via env WPS_PASSWORD; cookies returned via a private temp file and deleted after reading.",
        "after_helper": ["validate stdout JSON and Cookie file (wps_sid required)", "islogin result=ok on account.kdocs.cn", "persist cookie and start grant_token renewal", "auto relogin on missing/invalid Cookie, renewal failure, and runtime 401/userNotLogin/TokenInvalid (bounded; helper called at most once per trigger)"],
        "browser_only_reason": "Server-required Geetest v4 w value is generated by the login page's obfuscated JavaScript; no stable plain-HTTP reproduction is implemented or claimed.",
        "live": "2026-12-22 15:08-15:09 +08: Go driver through real helper completed native email login, islogin on both domains, grant_token renewal, drive group listing, and a forced 401 -> helper re-login -> retry. Headless remains risk-controlled; headed mode available.",
    },
    "yolo-image-captcha": {
        "report": "../11-nwafu-direct-login-and-sdks.md",
        "runtime": "Native helper nwafu-captcha-yolo.exe (ONNX Runtime, CPU/DirectML/CUDA provider selection) called once per CAPTCHA; no Python; model memory released on process exit.",
        "status": "Implemented for captchaSwitch=1; production CAS currently captchaSwitch=2, so full live switch=1 login not triggered.",
    },
}
SPEC["info"]["version"] = "12.1.0.20784-research.5"
SPEC["info"]["description"] += " Rev.5 (2026-12-22): adds the live-verified NWAFU campus SSO/direct-login flow (AES password, TOTP MFA, slider and image captcha) and the WPS native email/password browser/GeeTest v4 flow, including all new CAS/WPS hand-off operations and flow metadata."


def build() -> None:
    # Merge the upload-protocol corrections overlay (fcsync/rapid/block/commit)
    # produced from direct qingbangong.dll QJson builder/parser disassembly.
    # Older candidate operations in this generator were intentionally superseded.
    _overlay_path = OUT.parent / "wps-upload-protocol-extra.yaml"
    if _overlay_path.exists():
        _overlay = yaml.safe_load(_overlay_path.read_text(encoding="utf-8"))
        for _path, _item in _overlay.get("paths", {}).items():
            if _path in SPEC["paths"] and isinstance(SPEC["paths"][_path], dict):
                SPEC["paths"][_path].update(_item)
            else:
                SPEC["paths"][_path] = _item
        SPEC.setdefault("components", {}).setdefault("schemas", {}).update(
            _overlay.get("components", {}).get("schemas", {})
        )
        SPEC.setdefault("x-wps-research", {})["upload-protocol-corrections"] = {
            "overlay": "wps-upload-protocol-extra.yaml",
            "report": "../08-upload-resume-conflict-protocol.md",
            "status": _overlay.get("info", {}).get("description", "").strip(),
        }
    SPEC.setdefault("x-wps-research", {})["implementation-status-2026-12-22"] = {
        "implemented_live": [
            "rapid upload", "native multipart block upload with conservative part cache",
            "file history list/download/recover CLI", "optimistic fver/fsize/fsha recheck",
            "CloudPush connector + use_encrypt=1 EncryptInfo + unencrypted Auth handshake",
        ],
        "skipped_documented_non_blocking": {
            "fcsync_update": "HTTP403 NotSupportFcsyncUpload for PDF, uploaded DOCX, native PPTX and campus account; no patch ticket, not enabled.",
            "checkConflictBeforeCommit2Server": "internal Yunkit RPC arguments/atomicity not captured; client uses pre-upload and pre-commit metadata recheck.",
            "cloudpush_subscription": "outer AES-256-CBC frame8/frame10 decrypted; 336B SoftBus register.body remains a separate encrypted layer; HTTP events cursor remains the active trigger.",
            "zero_retransmit_cache": "best-effort state/wps-block-cache.json + stale-session clear and fresh retry.",
            "history_gui": "CLI/library only.",
        },
    }

    def normalize_schema_examples(value):
        # OpenAPI 3.0 Schema Objects use singular `example`, not JSON Schema `examples`.
        if isinstance(value, dict):
            if "examples" in value and isinstance(value["examples"], list):
                value["example"] = value.pop("examples")[0]
            for child in value.values():
                normalize_schema_examples(child)
        elif isinstance(value, list):
            for child in value:
                normalize_schema_examples(child)

    normalize_schema_examples(SPEC)
    # OpenAPI requires every templated path parameter to be declared on each operation.
    import re
    for path, path_item in SPEC["paths"].items():
        placeholders = re.findall(r"\{([^{}]+)\}", path)
        for method, operation in path_item.items():
            if method not in {"get", "post", "put", "delete", "patch", "head", "options", "trace"}:
                continue
            params = operation.setdefault("parameters", [])
            declared = {p.get("name") for p in params if p.get("in") == "path"}
            for name in placeholders:
                if name not in declared:
                    params.append(path_param(name, "Path parameter " + name + "; type string in this evidence catalogue, numeric where service requires it."))
    # Keep swagger UI usable: paths appear in insertion order (verified core first).
    OUT.write_text("# Generated by build_spec.py; edit that file, not this YAML.\n" + yaml.safe_dump(SPEC, allow_unicode=True, sort_keys=False, width=120), encoding="utf-8")
    print(f"wrote {OUT} with {len(SPEC['paths'])} paths and {len(USED_IDS)} operations")


if __name__ == "__main__":
    build()
