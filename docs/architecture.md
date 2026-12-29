# 架构分层与宿主集成

`papaya-down` 采用四层解耦设计，核心仓库保持平台与垂直领域无关，可独立以 CLI/Web 模式运行，也可嵌入桌面外壳或 NAS 套件网关。

---

## 1. 核心原则

1. **零内置站点**：内核只提供通用抓取、解析、下载与封装能力，站点规则均通过外部站点包（`.yaml` / `.yml` / `.zip`）在运行时注入。
2. **核心与外壳分离**：`papaya-down` 独立可运行，外部 NAS / 桌面外壳仅消费 CLI、HTTP API 与前端宿主协议 `window.__PAPAYA_HOST__`。
3. **中转与投递解耦**：通过 `internal/storage.Sink` 将「本地分片下载与封装」和「最终输出目标」解耦。
4. **安全与可恢复**：默认启用公网目标校验（防 SSRF）；配置与 `tasks.json` 以原子方式写入并支持重启续传；删除本地文件受 `allow_delete_files` 显式保护；目录检查为非破坏性探测。

---

## 2. 模块分层

```text
cmd/papaya-down        CLI 与 HTTP/Unix Socket 服务入口（--port 0 / --socket / --host-script / --ffmpeg）
internal/httpapi       薄 HTTP 传输层（分通道鉴权、multipart/Range、HLS 代理、/host.js 与 /host/{name}、SPA 托管）
internal/app           纯 Go 应用内核（任务、站点、S3-FIFO 磁盘缓存、解析快照、配置备份、任务重建、收藏/书签/历史）
internal/storage       成品投递接口，默认使用 LocalSink。自定义执行器见第 6 节。
internal/download      HLS 并发分片下载、续传、20s 无数据超时、<=1% 确认空分片跳过、ffmpeg 封装/转码
internal/media         标准媒体库 sidecar 文件生成（poster.jpg / fanart.jpg / thumb.jpg / .nfo / metadata.json）
internal/hls           HLS playlist 解析、清晰度探测与 AES-128 解密
internal/profile       YAML/ZIP 站点包严格校验加载、内置语言表、全局/站点流策略合并与热重载
internal/strategy      通用搜索与解析策略（搜索：html / maccms；解析：page / maccms / direct）
internal/scrape        HTML 提取、Packer 解码与详情页多语标签解析（支持站点覆写 labels）
internal/search        并行搜索源注册表、本地 RE2 预打标与结果模型
internal/resolve       解析器注册表与一等 Stream / Media 模型
internal/task          5 态任务调度器（queued / running / paused / done / error + auto_resume + priority 抢占）
internal/platform      跨平台路径展开、磁盘余量、目录浏览、文件管理器定位与浏览器打开
internal/config        config.yaml 模型、默认值、归一化与原子写入（0600）
internal/transport     HTTP 客户端（代理、令牌桶限速、SSRF 公网校验）
internal/urltool       URL、语言前缀与语义编号归一化工具
internal/diag          有界 JSONL 客户端诊断日志
internal/apperr        统一错误码与 HTTP 状态码映射
internal/buildinfo     版本、Commit 与构建时间元信息
web/                   Vue 3 + Vant 4 + Artplayer + hls.js 前端与宿主适配层（web/src/host/）
```

完整配置项默认值、环境变量与持久化结构见 [配置与数据模型](data-model.md)。

---

## 3. 启动模式、通道鉴权与 FFmpeg 发现

### 关键启动参数（`papaya-down serve`）

- `--host` / `--port`：TCP 监听地址与端口（默认 `127.0.0.1:7272`；传 `--port 0` 自动分配空闲端口）。TCP 启动成功后会在 stdout 打印一行 `PAPAYA_DOWN_ADDR=http://<host>:<port>` 供桌面外壳读取。
- `--socket` / `--socket-mode` / `--no-port` / `--base-path`：启用 Unix socket 监听（默认自动建目录 `0700`、socket 权限 `0600`，多用户宿主网关需共享访问时可通过 `--socket-mode` 或 `PAPAYA_DOWN_SOCKET_MODE` 显式指定如 `0660`）；可配合 `--no-port` 关闭 TCP 监听；`--base-path` 配置反向代理前缀（如 `/app/papaya-down`）。
- `--host-script`：指定外部宿主适配脚本，挂载到 `GET /host.js`，同级单层 `.js` / `.mjs` 依赖模块挂载到 `GET /host/{name}`（通过 `os.OpenRoot` 限制在同目录，拒绝路径穿越、符号链接与非脚本扩展名）。
- `--ffmpeg`：显式覆盖 FFmpeg 路径。
- `--token` / `--no-auth` / `--no-random-token`：控制 TCP 通道访问口令。

### 分通道鉴权

- **`gateway` 通道（Unix socket）**：由反向代理或宿主网关负责认证，应用层免口令。
- **`direct` 通道（TCP 端口）**：按 `--no-auth` > `--token` > `config.yaml` 的 `server.token` > 非回环地址自动随机口令（`--no-random-token` 可关闭）生效。
- TCP 通道设置口令时，除 `POST /api/v1/auth/login` 外的 `/api/*` 接口都需要认证。可通过以下四种方式提供凭据。
  1. 查询参数 `?token=<token>`（验证通过自动种下 `HttpOnly`、`SameSite=Lax` 的 `papaya_down_token` 会话 Cookie）；
  2. 请求头 `Authorization: Bearer <token>`；
  3. 请求头 `X-Papaya-Down-Token: <token>`；
  4. Cookie `papaya_down_token`（HMAC-SHA256 签名会话值）。

### FFmpeg 查找优先级

`--ffmpeg` > 环境变量 `PAPAYA_DOWN_FFMPEG` > `<state>/bin/ffmpeg(.exe)` > `<可执行文件目录>/ffmpeg(.exe)` > 系统 `PATH` 与常见安装路径。

---

## 4. 完整 HTTP API 清单

请求级错误通常返回 `{"error":{"code":"...","message":"...","hint":"..."}}`。HTTP 200 表示请求已处理，仍需检查业务结果。代理测试和流探测要读 `ok` 和 `error`，批量建任务要读 `failed`、`skipped` 和 `need_streams`。

### 4.1 服务状态、鉴权与宿主脚本

| 方法与路径 | 说明 |
| --- | --- |
| `GET /healthz` | 健康检查（返回 `ok`、`version`、`uptime`），免鉴权。 |
| `GET /host.js` | 读取 `--host-script` 指定的宿主适配入口脚本。 |
| `GET /host/{name}` | 读取 `--host-script` 同目录下的 `.js` / `.mjs` 模块文件。 |
| `POST /api/v1/auth/login` | 提交 `{"token": "..."}` 校验口令并写入 `papaya_down_token` Cookie。 |
| `GET /api/v1/bootstrap` | 获取完整初始化快照（版本、连接通道 `channel`、`host_script`、`lan_urls`、设置、硬件推荐、分组、站点、错误、内置策略、语言、收藏/书签/历史、FFmpeg 状态与运行时路径）。 |

### 4.2 设置、代理与配置备份

| 方法与路径 | 说明 |
| --- | --- |
| `GET /api/v1/settings` | 返回当前完整设置与初始化视图（同 `bootstrap`）。 |
| `PUT /api/v1/settings` | 按顶层字段更新。支持 `download`、`media`、`groups`、`sites`、`languages`、`selftest_minutes`、`resume_on_start`、`diag`、`cache`。对象和列表按整段替换，保留原 `cache.dir`。 |
| `POST /api/v1/proxy/test` | 测试代理连通性（可选 `{"proxy": "..."}`，空则测当前配置代理）。 |
| `GET /api/v1/backup` | 导出全量配置备份 ZIP（`papaya-down-backup-YYYYMMDD-HHMMSS.zip`），含 `backup.json`、`config.yaml`（剔除 `server.token`）、`sites/*.yaml`、`tasks.json`、`favorites.json`、`bookmarks.json`、`search_history.json`，不含缓存与日志。 |
| `POST /api/v1/backup/save` | 将备份 ZIP 直接写入服务端指定目录（JSON `{"dir": "..."}`，空则默认当前下载目录），返回 `{ok, path, name, size}`。 |
| `POST /api/v1/backup/restore` | 恢复配置备份（支持 `multipart/form-data` 上传字段 `file`，上限 **16 MiB**；或 JSON `{"path": "..."}` 读取服务端本机路径）。存在运行中任务时返回 `409`；恢复时保留宿主进程的 `server` 与 `cache.dir`。 |

> **只改一个设置时**，先 GET 读取返回值的 `settings`，修改目标字段，再 PUT 回完整的对应配置段。例如，要改目录布局，请保留整个 `settings.media` 对象的其他属性。仅提交 `{"media":{"layout":"flat"}}` 会把未传入的 `remux`、`metadata`、`nfo` 一并置为 `false`。
### 4.3 站点包管理与自检

| 方法与路径 | 说明 |
| --- | --- |
| `GET /api/v1/sites` | 返回已加载站点列表、分组、`site_errors` 与站点目录路径。 |
| `POST /api/v1/sites/import` | 支持上传 `file`，也可提交 `{"path":"/srv/packs/example.yaml","overwrite":false}`。默认按 ID 覆盖。上限 8 MiB。ZIP 逐项处理，检查 `results[].error`。 |
| `GET /api/v1/sites/export` | 将当前站点目录全部 YAML 打包为 `papaya-down-sites.zip` 导出。 |
| `PUT /api/v1/sites/{id}` | 更新单个站点的 `enabled` 与 `priority` 覆盖配置。 |
| `DELETE /api/v1/sites/{id}` | 删除站点包文件并清理其配置覆盖。 |
| `GET /api/v1/selftest` | 获取最近一次站点自检结果与运行状态。 |
| `POST /api/v1/selftest` | 触发异步站点自检（请求体 `{"action": "run"}`）。 |

### 4.4 搜索、解析与清晰度探测

| 方法与路径 | 说明 |
| --- | --- |
| `POST /api/v1/search` | 按 `group`（必填）并行查询已启用搜索源；支持 `q`、`kind`、`page`、`sort`、`filter`、`lang`、`provider`，整体超时 25s。 |
| `POST /api/v1/resolve` | 解析链接（`{url, provider?, bypass_cache?}`），签发不可变解析快照 `resolve_id`（上限 **128** 条，TTL **15 分钟**），返回 `media`、`variants`、`stream_probes`、`outdir`。 |
| `POST /api/v1/probe` | 基于不可变快照对指定流执行单次轻量探测（`{resolve_id, stream_id}`，禁止传任意 URL/Header，并发上限 4，快照过期返回 `409`）。 |

### 4.5 任务管理、批量创建、重建与本地播放

| 方法与路径 | 说明 |
| --- | --- |
| `GET /api/v1/tasks` | 获取任务列表、状态统计（`running/queued/paused/done/error/total`）、`max_tasks` 与当前 `outdir`。 |
| `POST /api/v1/tasks` | 创建下载任务，支持三种**互斥**模式（详见下方参数说明）。 |
| `POST /api/v1/quick-add` | 快捷直加文本或链接（`{text?, url?, quality?}`），自动提取链接并创建任务。 |
| `POST /api/v1/tasks/retry-failed` | 一键重试全部 `error` 状态任务，返回 `{"count": N}`。 |
| `POST /api/v1/tasks/clear-done` | 清空全部 `done` 状态任务记录（不删磁盘文件），返回 `{"count": N}`。 |
| `POST /api/v1/tasks/rebuild` | 扫描当前下载目录（最深 4 层，跳过隐藏目录与符号链接）中的 `metadata.json` / `*.metadata.json` 与对应成品视频，重建缺失的已完成任务记录，返回 `{scanned, added, skipped}`。 |
| `POST /api/v1/tasks/batch` | 批量任务操作（`{action: "cancel" \| "retry" \| "delete", ids: [...], delete_files?: bool}`）；`delete_files: true` 需开启 `allow_delete_files`。 |
| `POST /api/v1/tasks/{id}/cancel` | 请求暂停排队中或运行中的任务。运行中的任务异步停止，请等状态变为 `paused` 后再备份或退出。 |
| `POST /api/v1/tasks/{id}/retry` | 将暂停/失败/已结束任务重新排队。 |
| `POST /api/v1/tasks/{id}/prioritize` | 置顶任务至最高 `priority`；并发满时无损抢占优先级最低的下载中任务回队列（保护封装/转码/元数据阶段）。 |
| `DELETE /api/v1/tasks/{id}` | 删除任务；附带 `?delete_files=1`（或 `true`）时同步清理本地视频与独占 sidecar（需 `allow_delete_files: true`，否则 `403`）。 |
| `GET /api/v1/tasks/{id}/stream` | 已下载成品的 HTTP Range 流式播放。 |
| `GET /api/v1/tasks/{id}/cover` | 读取任务目录内的本地海报图片（按 `poster.jpg` > `thumb.jpg` > `fanart.jpg` 顺序）。 |
| `GET /api/v1/tasks/{id}/live.m3u8` | 为已完成且文件存在的 `.ts` 成品生成单段、已结束的 HLS 播放列表。下载中的任务不提供此列表。 |

#### `POST /api/v1/tasks` 三种互斥创建模式与批量参数

1. **快照模式（`resolve_id` + `streams`）**：详情页单片（单流或多流）统一走此模式，提交 `streams: [{id, quality?}]`，绑定不可变快照防换流；快照过期返回 `409` 不降级重解析（若带 `client_request_id` 且此前已成功创建，优先幂等重放不误报 `409`）。不可与 `url`/`urls` 或 `episodes` 混用。
2. **剧集模式（`episodes` + `url` 或 `resolve_id`）**：从剧集链接或剧集快照中批量创建指定分集任务。
3. **批量或快捷直加**（`url` / `urls`）。单次最多 50 条去重后的 URL。去重键忽略常见追踪参数，实际解析保留首条原始链接。批量请求支持同主机节流和限流保护。

常用批量与任务覆写参数：
- `client_request_id`（字符串，最多 256 个 UTF-8 字节）用于请求幂等，服务端最多保留 256 条记录，保留时间为 30 分钟。重用同一键但请求内容不同会返回 `409`。
- `multi_stream`：`""` \| `"ask"`（默认，多流页返回 `need_streams` 快照待选流）\| `"first"`（自动取首流）\| `"all"`（全部候选流一并建任务）。
- `all_episodes`（`bool`）：遇到剧集且未传 `episodes` 时自动展开全部分集。
- `force`（布尔值）可跳过已完成记录及磁盘成品等查重。重复的排队中或运行中任务仍会被拦截。
- `paused`（`bool`）：以 `paused`（`auto_resume: false`）状态入队，不立即开始下载。
- `referer`（`string`）：直链批量添加时覆写默认 Referer（需合法 `http(s)` URL）。
- `check_disk`（`*bool`，默认 `true`）：建任务前是否检查磁盘下载目录已有成品以防重复下载。
- 任务级覆盖项：`quality`、`jobs`（1..64；独立调用生效，服务端运行时由全局 `download.jobs` 统一调度）、`limit`、`metadata`、`nfo`、`remux`、`transcode`、`keep_parts`。

### 4.6 在线媒体代理与缓存

| 方法与路径 | 说明 |
| --- | --- |
| `GET /api/v1/hls/playlist` | 无状态 SSRF 公网校验 HLS 播放列表代理（`?url=&referer=`），自动重写子播放列表、分片、密钥（`#EXT-X-KEY`）与 `#EXT-X-MAP` 为相对代理路径。 |
| `GET /api/v1/hls/segment` | 无状态 SSRF 公网校验 HLS 分片/密钥透传代理（`?url=&referer=`，支持 `Range`，强制 `X-Content-Type-Options: nosniff` 与 `Content-Security-Policy: default-src 'none'; sandbox`）。 |
| `GET /api/v1/cover` | 封面缓存代理（`?url=&page=`，S3-FIFO 上限 128 MiB，默认 60 分钟固定 TTL）。 |
| `GET /api/v1/preview` | 试看片缓存代理（`?url=&slug=&page=`，支持 `Range`/`If-Range`，S3-FIFO 上限 512 MiB，默认 30 天固定 TTL）。 |
| `GET /api/v1/cache` | 查询封面与试看片磁盘缓存占用（`preview_bytes`、`cover_bytes`、`total_bytes`、`files`）。 |
| `DELETE /api/v1/cache` | 清空封面/试看片磁盘缓存及进程内页面 HTML 缓存。 |

### 4.7 个人数据、诊断与文件系统

| 方法与路径 | 说明 |
| --- | --- |
| `GET / POST /api/v1/bookmarks`、`DELETE /api/v1/bookmarks/{id}` | 搜索标签书签（上限 200 条）。 |
| `GET / POST /api/v1/favorites`、`DELETE /api/v1/favorites/{id}` | 媒体卡片收藏（上限 500 条）。 |
| `GET / DELETE /api/v1/history`、`DELETE /api/v1/history/{id}` | 搜索历史查询、单删与清空（上限 30 条）。 |
| `GET /api/v1/hwtest` | 硬件编码能力探测（`?force=1` 强制重测）。 |
| `GET / POST /api/v1/diag` | 查询（`?n=200`）与追加客户端 JSONL 诊断记录。 |
| `POST /api/v1/path/check` | 非破坏性检查目标目录存在性、可写性与磁盘余量。 |
| `POST /api/v1/path/list` | 列出服务端目录内容（用于无原生目录选择器的 Web/NAS 浏览）。 |
| `POST /api/v1/path/mkdir` | 在服务端创建子目录（`{parent, name}`）。 |
| `POST /api/v1/path/reveal` | 调用本机系统文件管理器定位并高亮目标路径（`{path}`）。 |

---

## 5. 前端宿主能力协议（`window.__PAPAYA_HOST__`）

前端宿主适配层位于 `web/src/host/index.js`，优先读取全局注入对象 `window.__PAPAYA_HOST__`；若未预注入且服务端启用了 `--host-script`，则动态导入 `GET /host.js` 并调用其导出的 `createHost({ url, api, channel })`（或读取脚本挂载的 `window.__PAPAYA_HOST__`）。

外部桌面壳（Electron / Tauri / PyWebView）或 NAS 宿主只需按需实现以下对象方法：

| 宿主对象属性 / 方法 | 说明与返回值约定 | 前端适配层（`web/src/host/index.js`）回退行为 |
| --- | --- | --- |
| `name` | 宿主显示名（如 `"Electron"`、`"NAS"`）。 | 未提供时显示 `"Web"`。 |
| `setServerChannel(channel)` | 可选；服务端初始化返回连接通道（`"direct"` / `"gateway"`）时通知宿主。 | 无。 |
| `pickDirectory(title)` | 唤起原生目录选择器，返回 `{ status: 'path', path }` \| `{ status: 'cancel' }` \| `{ status: 'error', msg }`。 | `pickDownloadDir()` 未实现时返回 `{ status: 'browse' }`，前端切换服务端目录浏览（`/api/v1/path/list`）。 |
| `pickFile(accept, title)` | 唤起原生文件选择器（`accept` 为扩展名数组，如 `['.yaml', '.yml', '.zip']` 或 `['.zip']`），返回 `{ status: 'path', path }` \| `{ status: 'file', file }` \| `{ status: 'cancel' }` \| `{ status: 'error', msg }` \| `{ status: 'fallback' }`。 | `pickSitePackFile()` / `pickBackupFile()` 未实现或返回 `fallback` 时回退浏览器 `<input type="file">`。 |
| `canOpenFolder()` | 可选；返回布尔值指示是否支持打开本地文件夹。 | 未实现时仅对 `localhost` / `127.0.0.1` / `[::1]` 返回 `true`。 |
| `openFolder(path)` | 可选；原生打开或定位文件夹，返回真值表示宿主已处理。 | `openFolder()` 失败或未实现时依次回退 `POST /api/v1/path/reveal` 与剪贴板复制路径。 |
| `openFile(path)` | 可选；由宿主原生播放器打开本地媒体文件，返回真值表示宿主已接管。 | `openMediaFile(path)` 返回 `false` 时，前端自动回退内置播放器（`/api/v1/tasks/{id}/stream`）。 |
| `installFFmpeg({ os, arch, installDir, onProgress })` | 可选；按需下载安装 FFmpeg 到 `installDir`（默认 `<state>/bin`），返回 `{ status: 'ok' \| 'cancel' \| 'error', msg? }`。 | `canInstallFFmpeg()` 为 `false` 时隐藏安装入口，调用返回 `{ status: 'unsupported' }`。 |
| `handleAuthCallback()` | 可选；处理宿主侧认证回调。 | 未实现时返回 `null`。 |

---

## 6. 成品投递管线（`internal/storage.Sink`）

下载和可选的封装、转码及元数据处理完成后，任务执行器将成品信息作为 `storage.Bundle` 交给投递实现。

```go
type Bundle struct {
	OutDir    string   // 配置的下载根目录
	Folder    string   // 成品所在目录
	File      string   // 主视频成品文件路径
  MetaFiles []string // 关联的元数据文件，可能包含复用文件
	Size      int64    // 主视频字节大小
}

type DeliverResult struct {
	Location string
	Folder   string
	File     string
	Size     int64
	Local    bool
}

type ProgressFunc func(done, total int64, speed float64)

type Sink interface {
	Name() string
	Deliver(ctx context.Context, b Bundle, onProgress ProgressFunc) (DeliverResult, error)
}
```

- 默认内置 `storage.LocalSink{}`（`Name() == "local"`），零拷贝直通本地目录并返回 `Local: true`。
- 自定义投递需要在项目源码树内编译接入。默认 CLI 注册的包级 `app.TaskRunner` 使用 `LocalSink`。若在 `app.Options.Sink` 中指定了自定义实现，构造应用后还需通过 `tasks.SetRunner(core.TaskRunner())` 注册实例执行器，或直接注册 `app.TaskRunnerWithSink`。独立宿主脚本不能直接注入 Go 接口。只有投递实现调用进度回调时才会上报 `upload` 阶段。
