# 安全策略

## 支持的版本

仅对当前主版本的最新发行版提供安全更新与漏洞修复：

| 版本 | 安全支持 |
| --- | --- |
| `1.x`（最新发行版） | 支持 |

## 漏洞报告渠道

如果你在 `papaya-down` 中发现了潜在安全漏洞，请**勿**在公开 Issue、Pull Request 或讨论区中披露细节。

请通过 GitHub Security Advisories 私密提交报告：

- 入口：<https://github.com/redcontritio/papaya-down/security/advisories/new>

为便于快速复现与定位，建议在报告中包含：

- 受影响的版本号（可通过 `papaya-down version` 获取）及操作系统/部署方式；
- 漏洞类型、触发条件与最小复现步骤（或概念验证请求）；
- 预期影响范围以及（如有）建议的缓解或修复方案。

维护者会在确认报告后尽快评估影响、准备修复补丁并协调披露时间。

## 安全模型说明

`papaya-down` 默认按本地工具与受控局域网服务场景设计，内置以下安全边界与防护机制：

### 1. 默认 SSRF 公网目标校验

- 外部站点抓取、站点连通性检测、封面/预览代理以及无状态 HLS 代理（`/api/v1/hls/playlist`、`/api/v1/hls/segment`）默认启用公网目标校验（`internal/transport`）。
- 仅允许 `http` / `https` 协议，拒绝 `localhost`、回环地址、私有网段（RFC 1918 / ULA）、链路本地地址、CGNAT（`100.64.0.0/10`）以及其他非公网保留网段，并在底层网络连接拨号回调（`net.Dialer.ControlContext`）中对实际连接 IP 二次校验，以缓解 DNS Rebinding 风险。
- 若启用了上游 HTTP/SOCKS 代理，访问边界由代理服务端策略与本地校验共同决定，请勿将本程序无鉴权暴露于不可信公网。

### 2. 分通道鉴权（TCP 口令 vs Unix socket 宿主网关）

- **独立 TCP 通道**：当通过 `--token`、`config.yaml`（`server.token`）配置口令，或监听非回环地址（如 `--host 0.0.0.0`，交互终端下默认自动生成随机口令）时，所有受保护的 `/api/*` 接口均强制鉴权。口令校验使用常量时间比对，登录后签发基于 HMAC-SHA256 的会话 Cookie（`papaya_down_token`）。
- **Unix socket 宿主网关通道**：通过 `--socket` 监听时，默认由外部宿主网关或反向代理完成身份认证，应用层免除重复口令校验；默认自动建目录权限 `0700`、socket 文件权限 `0600`（跨进程网关需共享访问时可通过 `--socket-mode` / `PAPAYA_DOWN_SOCKET_MODE` 显式指定）。
- **跨站写入（CSRF）防护**：所有写操作（`POST` / `PUT` / `PATCH` / `DELETE`）均校验 `Sec-Fetch-Site`、`Origin` 与 `Host` 同源，并拒绝浏览器跨站表单 `Content-Type`，防止外部网页在用户访问本机服务时发起跨站写请求。
- 若通过 `--no-auth` 或 `--no-random-token` 显式关闭鉴权，仅限受信任的本机或隔离网络环境使用。

### 3. 配置备份的恢复限制

- 配置备份恢复（`POST /api/v1/backup/restore`）会在存在运行中下载任务时拒绝执行，避免写入竞争。
- 解压与校验过程强制执行以下限制：
  - 条目数上限受 `backup.max_entries` 控制（默认 `65536`）；
  - 单条目解压上限 `8 MiB`，整包总解压预算上限 `32 MiB`；
  - 拒绝绝对路径、路径穿越（`..`）、符号链接以及白名单之外的未知文件路径；
  - 恢复前强制校验 `backup.json` 版本、配置、站点规则及任务唯一 ID；保留目标端的 `server`、`cache.dir` 与 `allow_delete_files` 安全上限，消毒越界/符号链接任务路径；写入过程支持失败全量回滚，详见[备份与迁移](docs/backup.md)。

### 4. 本地文件删除显式保护

- `download.allow_delete_files` 默认关闭，用于防止误删。备份恢复无法将目标端已关闭的 `allow_delete_files` 静默改为开启；应用使用共享访问口令，具备设置页访问权限的使用者可以手动修改此开关，请只向可信人员开放访问。

### 5. 文件权限分层

- 在 Unix 系统上，请将配置、任务、备份和诊断日志按敏感文件管理，核对文件及父目录权限。Windows 请检查实际访问控制列表。
- **媒体产物文件（`0644`）**：已下载的视频、封面海报、`metadata.json` 与 NFO sidecar 文件使用 `0644` 权限写入，便于同机或 NAS 上的 Emby / Jellyfin 等媒体服务以只读身份刮削播放。

### 6. 备份文件中的敏感信息与代理凭据

- 导出配置备份时会自动清空 `server.token`（访问口令不会进入备份包）。
- 备份保留代理设置、规则、任务中的媒体链接和本地路径，以及收藏和搜索历史，其中可能包含代理凭据或带访问参数的 URL。请妥善保管，避免公开分享。
