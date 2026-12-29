# 配置与数据模型

本文档详细说明 `papaya-down` 的全局配置 `config.yaml`、磁盘缓存、5 态任务模型 `tasks.json`、媒体与 sidecar 元数据模型、个人数据文件、备份归档格式及文件权限规范。

---

## 1. 全局配置（`config.yaml`）

`config.yaml` 仅保存全局设置与站点覆盖开关，不含任何站点规则定义（站点规则位于 `sites/*.yaml`）。缺失字段加载时自动回退默认值，写盘走同目录临时文件 + `rename` 原子替换。

### 完整默认配置

```yaml
version: 1
server:
  host: 127.0.0.1
  port: 7272
  socket: ""
  base_path: ""
  token: ""
  no_open: false
  verbose: false
download:
  proxy: ""
  min_free_gb: 0
  allow_delete_files: false
  outdir: downloads
  jobs: 16
  max_tasks: 2
  quality: 1080p
  speed_limit_kb: 0
  limit: 0
media:
  layout: flat          # flat | emby_code | emby_cast
  remux: true
  metadata: true
  nfo: true
  transcode: "off"      # off | hevc_qsv | h264_qsv | hevc_sw | h264_sw
  keep_parts: false
search:
  prefetch_pages: 1     # 0..3，按当前页码前后各预取的页数（0 = 关闭）
resolve:
  streams:
    match: []           # 空 = 使用内置默认 5 条 m3u8 规则
    include: []
    exclude: []
    prefer:
      - '(?i)master\.m3u8'
      - '(?i)playlist\.m3u8'
    ignore_query_params: []
    select: first       # first | all
    max_candidates: 32  # 1..64
groups: []
sites: {}
languages: [zh-Hans, zh-Hant, ja, en]
selftest_minutes: 1440
resume_on_start: true
diag:
  enabled: true
  max_bytes: 4194304    # 4 MiB
cache:
  dir: ""
  page_ttl_minutes: 360
  cover_ttl_minutes: 60
  preview_ttl_days: 30  # 0 = 仅按容量淘汰
  hls_max_gb: 10        # 0..200，纯在线播放 HLS 分片缓存上限（GB，0 = 关闭）
  hls_ttl_days: 3       # 0 = 仅按容量淘汰
backup:
  max_entries: 65536    # 任意正整数，默认 65536
```

### 关键配置项约束与归一化

| 配置段 | 字段 | 类型 | 默认值 | 有效范围与说明 |
| --- | --- | --- | --- | --- |
| 顶层 | `version` | `int` | `1` | 配置 schema 版本号。 |
| `server` | `host` / `port` | `string` / `int` | `127.0.0.1` / `7272` | `port` 越界（`<=0` 或 `>65535`）归一化为 `7272`；CLI 传 `--port 0` 可自动分配空闲端口。 |
| `server` | `socket` / `base_path` | `string` | `""` | Unix socket 路径与反向代理路径前缀（自动去除末尾 `/`）。 |
| `server` | `token` | `string` | `""` | 固定 TCP 通道访问口令；导出配置备份时自动剔除。 |
| `download` | `outdir` | `string` | `"downloads"` | 下载根目录；支持 `~/` 展开。 |
| `download` | `jobs` | `int` | `16` | 全局分片下载总并发线程数，收敛到 `1..64`（多任务公平共享，修改设置后实时生效）。 |
| `download` | `max_tasks` | `int` | `2` | 最大同时下载任务数，收敛到 `1..8`（进入封装/转码/元数据阶段后立即释放名额给下一项）。 |
| `download` | `quality` | `string` | `"1080p"` | 枚举：`2160p` \| `1080p` \| `720p` \| `480p` \| `360p` \| `auto`。 |
| `download` | `speed_limit_kb` | `float64` | `0` | 全局下载限速（KB/s，1 KB = 1024 B，支持小数；`<=0` 表示不限速）。 |
| `download` | `min_free_gb` | `int` | `0` | 磁盘余量保护阈值（GB），收敛到 `0..10000`；`0` 表示不限制。 |
| `download` | `proxy` | `string` | `""` | 全局代理地址（支持 `http://`、`https://`、`socks5://`、`socks5h://`）。 |
| `download` | `allow_delete_files` | `bool` | `false` | 是否允许删除任务时同步删除本地文件（显式安全开关，关闭时返回 `403 forbidden`）。 |
| `download` | `limit` | `int` | `0` | 单任务下载分片上限（`>=0`，`0` 表示不限制，主要用于调试/试下）。 |
| `media` | `layout` | `string` | `"flat"` | 目录布局：`flat` \| `emby_code` \| `emby_cast`。 |
| `media` | `remux` / `metadata` / `nfo` / `keep_parts` | `bool` | `true` / `true` / `true` / `false` | 是否单遍封装标准 MP4、写封面与 `metadata.json`、写标准 `.nfo`、保留分片临时目录。 |
| `media` | `transcode` | `string` | `"off"` | 视频编码档位：`off` \| `hevc_qsv` \| `h264_qsv` \| `hevc_sw` \| `h264_sw`（音频一律 copy）。 |
| `search` | `prefetch_pages` | `int` | `1` | 搜索翻页前后各预取的页数，收敛到 `0..3`；`0` 表示关闭预取。 |
| `resolve` | `streams` | `StreamPolicy` | 见上 | 全局默认流策略；严格校验拒绝未知字段与 `null`，详见 [规则字段参考](site-reference.md)。 |
| 顶层 | `groups` | `[]Group` | `[]` | 分组顺序与展示名，每项含 `id`、`name`。 |
| 顶层 | `sites` | `map[string]SiteOverride` | `{}` | 按站点 ID 设置 `enabled` 和 `priority`。默认启用，优先级 50，数值越小越靠前。 |
| 顶层 | `languages` | `[]string` | `[zh-Hans, zh-Hant, ja, en]` | 语言偏好顺序。 |
| 顶层 | `selftest_minutes` | `int` | `1440` | 自动搜索自检间隔，单位为分钟，0 表示关闭。 |
| 顶层 | `resume_on_start` | `bool` | `true` | 启动时尝试恢复带媒体快照且标为 `paused + auto_resume: true` 的任务。 |
| `diag` | `enabled` / `max_bytes` | `bool` / `int` | `true` / `4194304` | 客户端诊断日志开关与文件大小上限（默认 4 MiB）。 |
| `cache` | `dir` / `page_ttl_minutes` / `cover_ttl_minutes` / `preview_ttl_days` / `hls_max_gb` / `hls_ttl_days` | `string` / `int` | `""` / `360` / `60` / `30` / `10` / `3` | 目录留空使用 `<state>/cache`。`hls_max_gb` 收敛到 `0..200`（`0` 关闭在线播放 HLS 分片缓存）；试看片与 HLS 缓存的 TTL 为 `0` 时仅按容量淘汰。 |
| `backup` | `max_entries` | `int` | `65536` | 配置备份 ZIP 允许的最大条目数（`<=0` 时归一化为 `65536`）。 |

### 环境变量与路径解析

- `PAPAYA_DOWN_CONFIG`：配置文件路径（优先级：`--config` > `$PAPAYA_DOWN_CONFIG` > `./config.yaml`）。
- `PAPAYA_DOWN_STATE_DIR`：运行时状态目录（存放 `tasks.json`、收藏、书签、搜索历史、自检、诊断与默认 `sites/`、`cache/`；未设置时取配置文件所在目录）。
- `PAPAYA_DOWN_SITES`：站点包目录（未设置时为 `<state>/sites`）。
- `PAPAYA_DOWN_FFMPEG`：显式指定 `ffmpeg` 可执行文件路径（优先级次于 `--ffmpeg`）。
- **TCP 通道口令优先级**：`--no-auth` > `--token` > `config.yaml` 的 `server.token` > 非回环地址自动生成随机口令（`--no-random-token` 可禁用）；Unix socket 通道免应用口令。

---

## 2. 缓存模型（内存页面缓存 + S3-FIFO 磁盘缓存）

| 缓存层 | 位置 | 容量上限 | TTL 配置与默认值 | 淘汰与索引机制 |
| --- | --- | --- | --- | --- |
| 详情页 HTML | 进程内存 | 128 条 | `cache.page_ttl_minutes`（默认 **360 分钟**） | TTL 过期清理 + 最早过期项淘汰；`POST /api/v1/resolve` 传 `bypass_cache: true` 可绕过。 |
| 封面代理 | `<cache>/cover` | **128 MiB** | `cache.cover_ttl_minutes`（默认 **60 分钟**） | S3-FIFO 字节限额 + 固定 TTL；目录内隐藏索引 `.s3fifo.json`。 |
| 试看片代理 | `<cache>/preview` | **512 MiB**（单文件缓存上限 **64 MiB**，Range spool 上限 **256 MiB**） | `cache.preview_ttl_days`（默认 **30 天**，`0` = 仅按容量淘汰） | S3-FIFO 字节限额 + 固定 TTL；目录内隐藏索引 `.s3fifo.json`。 |
| HLS 播放分片 | `<cache>/hls` | `cache.hls_max_gb`（默认 **10 GB**，`0..200`；单分片上限 **32 MiB**） | `cache.hls_ttl_days`（默认 **3 天**，`0` = 仅按容量淘汰） | S3-FIFO 字节限额 + 固定 TTL；供纯在线回拖与后续新建下载任务复用（已建任务边下边播直接共享 `parts/`，零双写）。 |

S3-FIFO 磁盘缓存实现要点（`internal/app/disk_cache.go`）：
- 采用 **Small（10% 预算）+ Main（90% 预算）+ Ghost（最多 2048 个历史键）** 三队列结构，单条目频次上限 `3`。
- 新条目默认入 Small；若命中 Ghost 说明曾被淘汰后再次访问，直接晋升 Main；Small 淘汰时频次 `> 0` 晋升 Main，频次为 `0` 则删除磁盘文件并记入 Ghost。
- 条目创建时间 `CreatedAt` 记录在 `.s3fifo.json` 中，与文件 `ModTime` 解耦；服务启动或异常重启时自动扫描目录与磁盘文件全量对账，并按固定 TTL 与容量上限清理过期及超限文件。

---

## 3. 任务模型（`tasks.json`）

任务状态持久化在 `<state>/tasks.json`（每 2 秒检查 revision 差异并原子落盘，退出时强制刷盘；格式为 `{"version": 1, "tasks": [...]}`）。

### 5 态生命周期

| 状态（`status`） | 说明 |
| --- | --- |
| `queued` | 已排队，等待 `max_tasks` 并发槽位。 |
| `running` | 执行中。按任务需要经过下载、封装或转码、元数据写入等阶段。自定义投递实现还可能报告 `upload`。 |
| `paused` | 已暂停；通过 `auto_resume` 严格区分手动暂停与系统中断。 |
| `done` | 已完成，成品路径记录在 `out`。 |
| `error` | 执行失败，截断后的错误信息记录在 `error`（最多 300 字符）。 |

### 关键持久化字段

- **基础与调度字段**：`id`（12 字符随机 hex）、`parts_key`（分片临时目录标识）、`url`、`title`、`code`、`slug`、`provider`、`kind`、`cover`、`layout`、`quality`、`strict_quality`、`stream_key`、`stream_label`、`jobs`、`limit`、`metadata`、`nfo`、`remux`、`transcode`、`keep_parts`、`created`、`finished`。
- **进度与产物字段**：`status`、`phase`、`message`、`done`、`total`、`bytes`、`speed`、`eta`、`cached`、`outdir`、`out`、`target_out`、`folder`、`size`、`error`、`meta_files`（本任务新建的 sidecar，删除本地文件时可清理）、`ref_meta_files`（共享/复用的 sidecar，受其他任务引用保护）、`media`（解析结果 `resolve.Media` 的 JSON 快照，续传/重试无需重新抓网页）。
- **`auto_resume`（`bool`，JSON 显式持久化不带 `omitempty`）**：
  - 始终序列化 `true` 或 `false`，**绝不省略 `false`**；
  - `paused + auto_resume: false` 表示已完成手动暂停或建任务时指定 `paused: true`。该状态写入后重启保持暂停。收到暂停请求至实际停止期间，任务仍可能显示为 `running`。
  - `paused + auto_resume: true`：分片未下完或服务退出中断，当 `resume_on_start: true` 时启动自动重新排队续传。
- **`priority`（`int64`）**：置顶调度优先级（数值越大越优先，同优先级按 `created` 与 `id` 升序）。调用置顶且并发已满时，会无损取消优先级最低的运行中下载任务让位回队列（`status: queued`），但**保护处于 `finalize` / `remux` / `transcode` / `meta` 阶段的任务不被中断**。

### 历史兼容迁移与损坏隔离

加载 `tasks.json`（含配置备份恢复校验）时自动执行归一化：
1. 历史 `"canceled"` 状态自动迁移为 `status: "paused", auto_resume: false`；
2. 上次进程异常退出残留的 `"running"` / `"queued"` 自动转为 `status: "paused", auto_resume: true`；
3. 缺少 `auto_resume` 字段的历史 `"paused"` 记录默认补 `auto_resume: true`；
4. 旧版 `media.meta["sources"]["master"]` / `stream_id` / `referer` 自动迁移至一等字段并补算 `stream_key`；
5. 若 `tasks.json` 损坏无法解析，自动重命名为 `tasks.json.corrupt.<unix_ns>` 隔离，避免阻塞启动。

---

## 4. 媒体与 sidecar 元数据模型

### 4.1 在线解析结果（`resolve.Media`）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `provider` / `kind` | `string` | 解析器 ID；`kind` 为 `"single"` 或 `"series"`。 |
| `url` / `slug` / `title` / `code` | `string` | 源页地址、路径 slug、标题与可选语义编号。 |
| `cover` / `thumb` / `preview` / `site` | `string` | 封面、缩略图、试看片 URL 与源站域名。 |
| `release_date` / `cast` / `genres` / `studio` / `director` | `string` / `[]string` | 详情页提取的元数据字段。 |
| `referer` / `asset_id` | `string` | 有效 `Referer` 与提取到的资源 ID。 |
| `stream_mode` | `string` | `"first"` 或 `"all"`。 |
| `streams` / `selected` | `[]Stream` / `*Stream` | 一等流对象 `Stream{id, key, url, label, referer, source}`（`source` 为 `packer` \| `html` \| `scripts` \| `template` \| `maccms` \| `direct`）。 |
| `episodes` | `[]Episode` | 剧集列表 `Episode{index, num, name, url}`（仅 `kind == "series"`）。 |

### 4.2 落盘 sidecar：`metadata.json`

开启 `media.metadata` 后写入成品目录。同目录已有其他视频的 `metadata.json` 时，写为 `<视频主名>.metadata.json`。其中 `stream_id` 是资源标识，可能为空，不能用来代替探测请求中的快照流 ID（如 `s1`）。图片字段取本地文件名，未取得对应图片时可能省略。示例如下。

```json
{
  "code": "DEMO-001",
  "title": "示例标题",
  "cast": ["演员甲"],
  "genres": ["剧情"],
  "release_date": "2025-01-01",
  "studio": "示例片商",
  "director": "示例导演",
  "url": "https://media.example/demo-001",
  "slug": "demo-001",
  "stream_id": "asset-uuid-or-id",
  "video": "DEMO-001.mp4",
  "quality": "1080p",
  "resolution": "1920x1080",
  "duration": 3600.5,
  "size_bytes": 1073741824,
  "downloaded_at": "2025-01-02T08:00:00Z",
  "provider": "example",
  "site": "media.example",
  "cover": "poster.jpg",
  "fanart": "fanart.jpg",
  "thumb": "thumb.jpg"
}
```

- 封面与缩略图 sidecar：`poster.jpg`、`fanart.jpg`（复用封面图）与 `thumb.jpg`（可选），写入前均校验响应 MIME 为 `image/*`。
- `POST /api/v1/tasks/rebuild` 扫描下载目录中的 `metadata.json` / `*.metadata.json` 重建已完成任务记录。

### 4.3 标准媒体库 sidecar：NFO（`<stem>.nfo` / `movie.nfo`）

当 `media.nfo: true` 时生成标准媒体库 XML（`<movie>` 根节点），包含：`<title>`、`<originaltitle>`、`<sorttitle>`、`<id>`、`<num>`、`<uniqueid type="papaya-down" default="true">`、`<year>`、`<premiered>`、`<releasedate>`、`<studio>`（空则回退 `site`）、`<director>`、`<genre>`、`<tag>`、`<actor><name>`、`<poster>`、`<thumb aspect="poster">`、`<fanart><thumb>`、`<plot>`、`<source>`。

---

## 5. 个人数据与配置备份归档

- **`bookmarks.json`**：搜索标签书签，最多 **200** 条，词长 1–120 字符；`kind` 归一化为 `cast` \| `genre` \| `studio` \| `director` \| `series` \| `keyword`。
- **`favorites.json`**：媒体卡片收藏，最多 **500** 条（按去 `#fragment` 后的规范 URL 去重）。
- **`search_history.json`**：搜索历史，最多 **30** 条（自动忽略 HTTP(S) 链接与超 120 字符查询）。
- **`selftest.json` / `client-diag.jsonl`**：站点自检快照与有界 JSONL 客户端诊断日志（默认上限 4 MiB）。
- **配置备份 ZIP 归档**（`/api/v1/backup*`）：
  - 包含：`backup.json`（`version: 1`、`created_at`）、`config.yaml`（**自动清空 `server.token`**）、`sites/*.yaml`、`tasks.json`、`favorites.json`、`bookmarks.json`、`search_history.json`；不包含缓存与日志。
  - 安全上限：单条目解压 ≤ **8 MiB**、总解压 ≤ **32 MiB**、HTTP 上传 ≤ **16 MiB**、总条目数受 `backup.max_entries`（默认 **65536**）限制；拒绝符号链接、路径穿越与未识别文件。
  - 恢复约束：有任务运行时拒绝恢复（`409`）；恢复 `config.yaml` 时保留当前宿主进程的 `server` 与 `cache.dir`。

---

## 6. 文件权限与原子写入规范

配置和任务记录通过同目录临时文件写入后替换目标文件，备份恢复全程支持失败回滚（详见[备份与迁移](backup.md)）。Unix socket 默认自动建目录权限 `0700`、socket 文件默认权限 `0600`（需要跨用户网关访问时可通过 `--socket-mode` / `PAPAYA_DOWN_SOCKET_MODE` 显式配置）。

配置、任务、日志、个人记录和备份可能包含敏感信息。请检查运行用户、父目录、实际文件权限与共享范围。Windows 需检查访问控制列表。给媒体库授权时，优先只共享成品目录。
