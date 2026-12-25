# 站点包编写教程

`papaya-down` 二进制不内置任何站点，所有搜索源与页面解析规则均通过外部站点包在运行时注入。本教程带你循序渐进完成一个站点包的编写、调试与导入；完整字段规范与严格校验规则请参阅 [规则字段参考](site-reference.md)。

---

## 1. 站点包结构与导入方式

### 目录与文件形态

- **站点目录优先级**：`$PAPAYA_DOWN_SITES` > `<state>/sites`（独立加载时也会检查当前目录 `./sites`）。
- **支持的文件格式**：
  - 单站点文件：`.yaml` 或 `.yml`，每个文件定义一个站点，导入后按 `<id>.yaml` 原子落盘（权限 `0644`）。
  - 批量归档包：`.zip`，可同时打包多个 `.yaml` / `.yml` 文件（自动跳过目录项与 `__MACOSX/`）。
- **导入限额**：单次上传或路径导入最大 **8 MiB**；ZIP 归档内最多 **64** 个 YAML 文件、单条解压上限 **2 MiB**、累计解压上限 **16 MiB**。

### 三种导入方式

1. **网页导入**。进入「站点 → 导入」。默认会覆盖相同 `id` 的站点，即使文件名不同。批量更新前建议先导出规则。ZIP 会逐个导入，一个文件失败后其他规则仍可能已更新。
2. **HTTP API 导入**：
   - 浏览器/客户端上传：`POST /api/v1/sites/import`（`multipart/form-data`，字段 `file`，可选 `overwrite=true|false`）。
   - 服务端本机路径导入：`POST /api/v1/sites/import`（JSON：`{"path": "/abs/path/to/pack.zip", "overwrite": true}`）。
3. **直接落盘**：将 `.yaml` 文件复制到站点目录后重启服务即可加载；如果某文件校验失败，错误会汇总在 `GET /api/v1/sites` 返回的 `site_errors` 数组中，不影响其他站点加载。

---

## 2. 从 `packs/example.yaml` 起步

[示例规则](../packs/example.yaml) 使用虚构域名，展示了搜索和解析的完整结构，无法直接联网试搜。先为新规则设置唯一的 `id`。如果只想解析已有网页，可先写一个不提供搜索的站点包。

```yaml
id: demo_site
name: 示例影音站
group: video
group_name: 影片
extract_code: false

search:
  strategy: none
  hosts:
    - media.example

resolve:
  strategy: page
  referer: "https://{host}/"
  extract:
    - type: html
    - type: scripts
      limit: 4
      when: empty
```

核心顶层字段说明：
- `id`：全站唯一标识，匹配 `^[a-z0-9][a-z0-9_-]{0,63}$`（加载时会转小写）。
- `group` 决定一起搜索哪些站点，`group_name` 是分组展示名。不同来源的结果按站点分标签显示，同一作品可能在多个标签中出现。`config.yaml` 的自定义分组名优先。
- `search.hosts`：即使 `search.strategy: none`，填写 `hosts` 仍可让解析器通过域名快速认领页面（URL 特征分 `Score = 60`）。

---

## 3. 编写 HTML 搜索规则（`search.strategy: html`）

把上例中的整个 `search` 段替换为下面的内容。后面的 `resolve` 段保留，避免同一个文件出现两个 `search` 键。

```yaml
search:
  strategy: html
  hosts:
    - media.example
    - mirror.media.example
  base: https://media.example
  path: "{prefix}search/{query}"
  paths:
    cast: "{prefix}people/{query}"
    genre: "{prefix}genres/{query}"
    studio: "{prefix}studios/{query}"
    director: "{prefix}directors/{query}"
  languages: [zh-Hans, en]
  sort_param: sort
  sorts:
    released_at: released_at
    views: views
  filter_param: filters
  filters:
    hd:
      label: 高清
      value: hd-only
      match: '(?i)\b(1080p|4k|uhd)\b'
    sub:
      label: 字幕
      match: '(?i)(中字|sub)'
  card:
    split: 'class="video-item"'
    link: 'href="([^"]+)"'
    title: '(?s)class="title"[^>]*>\s*(.*?)\s*</a>'
    cover: 'data-src="([^"]+)"'
    preview: 'data-preview="([^"]+)"'
    duration: 'class="duration"[^>]*>\s*([0-9:]+)\s*</span>'
```

### 用一张卡片验证规则

假设用示例规则搜索 `demo`，当前语言为简体中文，`https://media.example/cn/search/demo` 返回以下 HTML。这里和详情页均使用虚构数据，可在本地对照输入、规则和预期结果。

```html
<article class="video-item">
  <a class="title" href="/watch/ocean-101">潮汐观察</a>
  <img data-src="/images/ocean-101.jpg">
  <span class="duration">05:30</span>
</article>
```

`card.split` 先选中整个 `article`。`card.link` 取出 `href` 的值，结合搜索页所在的域名补全地址。预期得到以下字段。

| 字段 | 预期结果 |
| --- | --- |
| `title` | 潮汐观察 |
| `url` | `https://media.example/watch/ocean-101` |
| `slug` | `ocean-101` |
| `cover` | `https://media.example/images/ocean-101.jpg` |
| `duration` | `05:30` |

接着看详情页。若页面中只有下面这一条视频地址，第 2 节的 `html` 步骤即可提取 `https://cdn.example/uploads/master.m3u8`。能否播放还取决于地址是否可访问、内容是否为有效播放列表。

```html
<video src="https://cdn.example/uploads/master.m3u8"></video>
```

**命中卡片但结果少了？** 普通 HTML 搜索取路径最后一段，去掉末尾的 `.html` 后得到 slug。它须匹配 `^[A-Za-z0-9._~%-]{3,120}$`。例如 `/watch/12.html` 的末段过短。`/watch?id=1` 和 `/watch?id=2` 都得到 `watch`，在同一页只能留下一个。MacCMS 使用单独的编号规则。

### 调整搜索选项

1. **搜索路径与查询参数**：
   - 关键词放在 URL 路径中时使用 `path: "{prefix}search/{query}"`；
   - 关键词放在 query 参数中时配置 `path: "/search"` 与 `query_param: q`（亦可直接在 `path` 中写 `"?q={query}"`）；
   - 翻页由引擎自动追加 `page=<n>` 参数，并通过解析页面同路径 `<a href>` / `<link href>` 自动识别 `has_more` 与 `total_pages`。
2. **扩展搜索维度（`paths`）**：
   - 支持声明 `cast`、`genre`、`studio`、`director` 四个维度；
   - 前端仅展示当前分组下已启用站点实际声明的维度，未声明时自动隐藏维度下拉框。
3. **排序与筛选（`sorts` / `filters`）**：
   - `filters` 支持简写 `id: query-value` 或完整对象 `{ label, value, match }`；
   - 有 `value` 时由服务端随查询参数 `filter_param` 下发给源站筛选；
   - 只有 `match` 时，后端用忽略大小写的正则检查 `version / slug / title / url`，将命中结果写入 `matched_filters`。切换筛选仍可能重新发起搜索，源站不会收到该项的筛选值。
4. **卡片切分（`card.split`）**：
   - 若写成 `class="video-item"`（或空格分隔的多 class，如 `class="card grid-item"`），引擎会用标准 HTML 解析器按 DOM 节点提取每个完整卡片子树，避免嵌套标签截断；
   - 写成其他字符串（如 `<li>`）时按子串切分文本块。
   - `card.link` 必填，且引擎会自动过滤同站搜索页、分类索引路径（如 `/search`、`/genres`）及非法 `javascript:` 链接。

---

## 4. 编写 MacCMS 搜索与剧集解析规则

先核对站点是否使用下文的详情、剧集和取流接口路径。只有页面结构与这些约定相符时，才适合使用内置的 `maccms` 策略。

```yaml
id: vod_demo
name: 示例点播站
group: anime
group_name: 番剧
extract_code: false

search:
  strategy: maccms
  base: https://vod.example
  hosts:
    - vod.example

resolve:
  strategy: maccms
  referer: "https://{host}/"
  streams:
    exclude:
      - '(?i)/(ads?|preview)/'
    select: first

selftest:
  query: demo
  # 若要核对指定作品，可用 expect: '/vod/123.html'，替换成测试结果中稳定的路径。
```

工作机制：
- **搜索默认补全**：`maccms` 搜索省略 `path` / `query_param` / `card` 时，自动填充 `path: /search`、`query_param: wd`、`card.split: <li>`、`card.link: href=["']([^"']+)["']`、`card.title: title=["']([^"']+)["']`、`card.cover: (?:data-original|src)=["'](/cover[^"']+)["']`，并仅保留包含 `/vod/` 的结果链接。
- **两阶段解析**：
  1. 详情页 `/vod/{id}.html`：提取页面中的 `/vod-play/{id}/ep{n}.html` 选集列表并返回 `kind: "series"`；若无选集，自动回退按单片请求 `ep1`。
  2. 单集页 `/vod-play/{id}/ep{n}.html`：请求 `/_get_plays/{vod}/ep{ep}` JSON 接口读取 `video_plays[].play_data`，交由 `resolve.streams` 过滤排序。在 `select: first` 下按序校验 `#EXTM3U`（单次尝试 `Tries: 1`、15s 超时）取首条可用流；在 `select: all` 下保留全部候选流供用户选择。
- 注意：`resolve.strategy: maccms` **不支持**配置 `resolve.extract`，否则校验报错。

---

## 5. 编写页面流媒体提取管线（`resolve.strategy: page`）

`page` 策略是统一的声明式页面流提取管线，支持按顺序组合多种提取步骤，并在每一步提取后**立即执行白/黑名单过滤与去重**。

### 管线步骤类型

`resolve.extract` 仅支持以下 **4** 种步骤类型（正则匹配规则统一写在 `resolve.streams.match`，不作为独立步骤类型；如需从特定结构中捕获资源 ID 拼装流地址，使用 `asset_id_patterns` + `template`）：

| `type` | 用途 | 专属参数 | 默认 `when` |
| --- | --- | --- | --- |
| `packer` | 解码页面中的 JS Packer 压缩脚本并扫描流地址 | `marker`（可选词表特征串） | `always` |
| `html` | 直接扫描详情页 HTML 正文 | 无 | `always` |
| `scripts` | 抓取页面引用的 `.js` / `.json` 外链并扫描 | `limit`（`1..16`，默认 `4`） | `empty` |
| `template` | 用 `{host}` / `{slug}` / `{asset_id}` 渲染兜底流模板 | `url`（必填模板地址） | `empty` |

> 省略 `resolve.extract` 时，默认等价于 `[ { type: html, when: always }, { type: scripts, limit: 4, when: empty } ]`。**注意不能显式写为空列表 `extract: []`**。

### 常见组合范式

#### 场景 A：常规页面 + 外链脚本兜底（最常见）

```yaml
resolve:
  strategy: page
  referer: "https://{host}/"
  extract:
    - type: html
    - type: scripts
      limit: 4
      when: empty
```

#### 场景 B：JS Packer 混淆 + `asset_id` 模板兜底

当播放地址隐藏在 `eval(function(p,a,c,k,e,d){...})` 中，或只能拿到 UUID / 资源 ID 再拼 CDN 地址时：

```yaml
resolve:
  strategy: page
  page_marker: "player-container"
  referer: "https://{host}/"
  asset_id_patterns:
    - 'video_id["'']?\s*[:=]\s*["'']([a-zA-Z0-9_-]{6,})["'']'
  extract:
    - type: packer
      marker: "m3u8"
      when: always
    - type: html
      when: empty
    - type: template
      url: "https://cdn.example/hls/{asset_id}/playlist.m3u8"
      when: empty
  assets:
    cover: "https://cdn.example/{asset_id}/cover.jpg"
    thumb: "https://cdn.example/{asset_id}/thumb.jpg"
    preview: "https://cdn.example/{asset_id}/preview.mp4"
```

#### 场景 C：使用自定义 RE2 正则提取带名称的多条流

若页面中的流地址不是标准 `.m3u8` 形态，或希望同时捕获线路展示名，可通过 `streams.match` 配合命名捕获组 `(?P<url>...)` 与 `(?P<label>...)`：

```yaml
resolve:
  strategy: page
  extract:
    - type: html
  streams:
    match:
      - 'name:\s*"(?P<label>[^"]+)"[^}]+src:\s*"(?P<url>https?://[^"]+\.m3u8[^"]*)"'
    select: all
```

---

## 6. 配置多流筛选与去重（`resolve.streams`）

`resolve.streams` 同时作用于 `page` 与 `maccms` 解析策略：

```yaml
resolve:
  streams:
    include:
      - '(?i)cdn\.example/'
    exclude:
      - '(?i)/(preview|trailer|ads?)/'
    prefer:
      - '(?i)master\.m3u8'
      - '(?i)playlist\.m3u8'
    ignore_query_params:
      - token
      - expires
      - sig
    select: all          # first（默认，单流自动选优）| all（保留全部候选供手选/多选）
    max_candidates: 16   # 1..64（默认 32）
```

关键行为说明：
- **即时过滤再判空**：每一步 `extract` 提取出的原始 URL 会立即经过 `include`（非空时至少命中其一）与 `exclude`（命中即丢弃）并按 `stream_key` 去重；只有**过滤后仍为空**时，后续 `when: empty` 步骤才会触发。
- **`select: first` vs `select: all`**：
  - `first`（默认）：全部步骤结束后按 `prefer` 稳定排序，仅保留排第一的有效流。
  - `all`：保留排序后前 `max_candidates` 条有效流，详情页支持逐条按需探测清晰度（`POST /api/v1/probe`）与多选创建任务；批量建任务可通过 `multi_stream: ask | first | all` 控制处理方式。
- **`ignore_query_params`**：计算稳定去重键 `stream_key` 时忽略这些临时签名参数（默认保留完整 query），防止同一条流因不同签名参数被当成两条流，或重下时无法识别重复任务。
- **继承与覆盖**：站点包省略某个 `streams.*` 字段时，自动继承 `config.yaml` 的 `resolve.streams` 全局默认；若要清空全局规则，只需显式写空列表 `[]`（其中 `match: []` 表示退回内置默认 5 条 m3u8 规则）。

---

## 7. 语义编号开关（`extract_code`）

顶层 `extract_code` 控制是否提取并展示语义编号。常规页面的编号主要取自 URL 的 slug。

- 未配置时：`maccms` 站点默认 `false`，其余策略默认 `true`。
- 对于无固定编号体系的综合视频站或番剧站，建议显式设置 `extract_code: false`，避免标题或文件名被误拆。

---

## 8. 多镜像故障转移、语言前缀与详情标签

- **镜像**。`search.hosts` 表示同一站点的镜像域名。页面解析先尝试原始 URL，再优先尝试记住的备用镜像。候选流全部被规则过滤时，`ErrFilteredEmpty` 会终止后续尝试。
- **语言**。HTML 搜索通常按用户偏好和站点支持的语言取交集。当前语言下会尝试各个镜像。如果至少一个镜像正常返回但没有结果，搜索可能到此结束。所有镜像均报错时才继续尝试下一种语言。`{prefix}` 包含非空前缀后的斜杠，如简体中文为 `cn/`，繁体中文为空。
- **详情标签**。`resolve.labels` 可覆写或补充标签词典。页面标题优先从 `og:title` 或 `title` 取得，修改标签词典不保证改变作品标题。

---

## 9. 本地校验、导入与联调流程

推荐按以下步骤验证新编写的站点包：

1. **导入。** 网页和 API 默认按 ID 覆盖。通过 API 导入 ZIP 时，检查 `results` 中每项的 `error` 字段。HTTP 200 或空的 `site_errors` 不代表整包都已导入。
2. **检查是否加载。** 在「站点」页或 `GET /api/v1/sites` 核对目标 ID、启用状态和分组。导入校验覆盖解析规则，但搜索卡片和筛选项的正则还需用真实输入检查。
3. **验证搜索。** 仅搜索站点需要这一步。配置 `selftest.query`，然后点击「检测」。如设置 `expect`，它必须是某条结果 URL 或 slug 中大小写一致的子串。标题匹配不算通过。`POST /api/v1/selftest` 只触发检测，随后查询 `GET /api/v1/selftest`，等 `running` 为 `false` 再看 `sites` 下对应 ID 的 `ok`。
4. **验证解析和播放。** 用有权访问的详情页打开预览。调试接口可将 `bypass_cache: true` 传给 `POST /api/v1/resolve`，检查 `media.streams`、`media.stream_mode` 和 `variants`。搜索自检不覆盖这一步。
