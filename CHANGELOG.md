# Changelog

本项目变更记录遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 规范，版本号遵循 [Semantic Versioning](https://semver.org/lang/zh-CN/)。

## [Unreleased]

### Added

- **任务一键暂停全部 / 继续全部**：新增 `POST /api/v1/tasks/pause-all` 与 `POST /api/v1/tasks/resume-all` 原子接口及任务页工具栏操作按钮（暂停全部在锁内同步冻结运行中与排队中任务避免队列误拉起；继续全部仅恢复已暂停任务，不干扰失败任务）。
- **快捷收藏 Frecency 排序与搜索历史标签联动**：快捷收藏改为基于 7 天半衰期 Frecency 算法排序（按使用频率与近期时间衰减动态浮升，新搜索命中已收藏词时自动累计热度，兼容旧 `bookmarks.json`）；搜索历史命中已收藏标签时直接以对应彩色标签样式展示并保留标签维度点击搜索。
- **搜索翻页邻页预取**：根据当前搜索页码自动在后台串行预取前后邻页并复用内存缓存（点击正在预取中的页码时直接复用在途请求避免重复请求），默认前后各预取 1 页；在「设置 → 高级选项」新增 `search.prefetch_pages`（范围 `0–3`，`0` 为关闭）。

### Changed

- **站点列表域名展示优化**：去除站点卡片下冗余的圆角边框标签堆叠，将分组标签收纳至标题行并将域名改为对齐主轴的等宽紧凑行（含 `base` 兜底及多镜像折叠展开）。
- **任务卡片快捷菜单与统一确认弹窗**：为进行中与已完成任务卡片均补充 `⋯` 更多菜单（支持直接删除单条任务）；统一删除任务、删除站点与恢复配置的确认弹窗样式（开启「允许删除本地文件」时以勾选框呈现，布局保持一致）。
- **轻提示降噪**：移除按钮/列表已有即时反馈的居中提示（任务暂停/继续/重试/置顶/删除、收藏、清历史等），其余回执与校验提示统一收敛为底部轻提示。
- **播放器交互优化**：桌面端单击视频延迟 220ms 切换播放/暂停，为双击全屏预留识别窗口；进度条透明可点热区扩大至 22px（移动端 28px），悬停或拖动时轨道顺滑放大至 8px 并强化手柄反馈。
- **搜索翻页动效修正**：为搜索结果网格绑定 `provider:page` 键，避免上游站点分页边界存在重叠条目时出现末尾卡片跨页飞移至首位的动画错觉。

### Fixed

- **反向代理与宿主网关 CSRF 兼容**：遵循 W3C Fetch Metadata / Go `net/http.CrossOriginProtection` 语义，浏览器携带 `Sec-Fetch-Site: same-origin`（或 `none`）时不再因反代剥离端口（如 Nginx `proxy_set_header Host $host`、fnOS 桌面网关）或改写 `Host` 头而误报 `403 拒绝跨站请求`，同时保留 `Origin: null`、`cross-site`/`same-site` 及表单 `Content-Type` 拦截；旧版无 `Sec-Fetch-Site` 浏览器在宿主网关通道下同样兼容无端口 `Host` 同主机名匹配。
- **搜索排序与筛选展示顺序**：解析站点包 YAML 时保留 `search.sorts` 与 `search.filters` 的声明顺序，修复搜索页排序下拉框与筛选标签按英文字母排序导致展示乱序的问题。

## [1.0.0] - 2026-12-26

首个面向公开分发的正式版本，完成零内置站点插件架构、声明式多流解析、多任务 HLS 下载与媒体库 sidecar 整理闭环。

### Added

- **插件化站点包系统**
  - 支持运行时导入 `.yaml` / `.yml` / `.zip` 站点规则包（附虚构示例 `packs/example.yaml`），导入后重新加载站点配置。
  - 支持多镜像域名故障转移、多语言顺序回退、服务端分页与排序参数，以及动态分组、搜索维度和筛选按钮（含 Go 原生 RE2 预打标本地筛选）。
  - 内置周期性及手动站点连通性自检，支持代理连通性测试。
- **多流声明式解析与在线预览**
  - 站点包可选择 `page` 或 `maccms` 解析策略。内置 `direct` 处理 `.m3u8` 直链。支持按顺序提取、过滤、排序和选择候选流。
  - 引入不可变 `resolve_id` 解析快照（带 TTL 与缓存绕过），探测与建任务绑定同一快照防止换流。
  - 内置 Artplayer + hls.js 在线播放，提供带默认公网 SSRF 校验的无状态 HLS 代理接口（`/api/v1/hls/playlist`、`/api/v1/hls/segment`）。
- **多任务 HLS 并发下载与封装**
  - 统一 5 态任务调度（`queued` / `running` / `paused` / `done` / `error`），通过 `auto_resume` 区分系统中断续传与用户手动暂停，支持置顶优先调度（并发满时保护封装阶段并无损让位）。
  - 支持多协程并发分片下载、AES-128 解密、断点续传、20 秒无数据停滞超时、≤1% 确认上游空分片自动跳过、实时速率与全局限速控制。
  - 自动探测 FFmpeg，可将 TS 封装为 MP4 或按需转码。支持成品文件的 Range 播放，并为已完成的 TS 视频提供单段 HLS 播放列表。
- **批量 URL 导入**
  - 批量导入按规范化后的链接去重。比较时忽略常见追踪参数，实际解析使用首条原始链接。
  - 提供实时导入进度与随时取消能力，内置单站点请求节流与连续触发限流/校验时的同站熔断保护。
- **Emby / Jellyfin 媒体库归档与 sidecar 生成**
  - 支持 `flat`、`emby_code`、`emby_cast` 三种归档目录布局。
  - 自动下载海报/封面/缩略图，生成标准媒体库 NFO sidecar 与 `metadata.json`，并与可插拔 `internal/storage.Sink` 投递接口解耦。
- **S3-FIFO 磁盘缓存与存储保护**
  - 封面（默认 60 分钟 / 128 MiB）与预览视频（默认 30 天 / 512 MiB）使用带容量上限与固定 TTL 的 S3-FIFO 磁盘缓存，支持前端查看与清理。
  - 支持磁盘最小剩余空间保护（`download.min_free_gb`）与显式开关保护本地文件删除（`download.allow_delete_files`）。
- **配置备份恢复与磁盘任务重建**
  - 可下载配置备份 ZIP 或直接保存至服务端目录。备份含配置、规则、任务、收藏、书签与搜索历史，排除服务口令、缓存、日志及媒体文件。
  - 支持扫描下载目录中的 `metadata.json` 一键重建已完成任务记录（`POST /api/v1/tasks/rebuild`）。
- **局域网鉴权与宿主桥接**
  - 支持 TCP 独立端口口令鉴权（含非回环地址自动随机口令与 HMAC-SHA256 会话 Cookie）及 Unix socket 免密宿主网关双通道。
  - 提供 `--port 0`、`--base-path`、`--host-script`（挂载 `/host.js` 与同级模块）与 `--ffmpeg` 参数，支持外部桌面或 NAS 外壳零侵入集成。
- **界面主题、多语言与工程发布**
  - 基于 Vue 3 + Vite 6 + Vant 4 构建全新木瓜橙视觉主题与配套矢量图标（`docs/icon.svg` / `docs/icon.png`），支持**简体中文（默认）与英文**界面实时切换（含双语 `README.md` / `README.en.md`），适配桌面与移动端视口，附带无头 Chrome 多视口 UI 巡检脚本（`tools/ui_audit.mjs`）。
  - 提供 `embedweb` 单文件构建、自动第三方许可归集（`tools/collect_licenses.py`）以及涵盖 Windows（`x64` / `arm64`）、macOS（`universal` / `arm64`）与 Linux（`x64` / `arm64`）的自动化 Release 流水线与完整文档集。
