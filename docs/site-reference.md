# 站点规则字段参考

本页用于查阅站点包字段、默认值及校验限制。初次编写规则请先看[站点包教程](site-packs.md)中的搜索卡片示例。

---

## 1. 顶层字段

| 字段 | 类型 | 必填 / 默认值 | 说明与约束 |
| --- | --- | --- | --- |
| `id` | `string` | **必填** | 站点唯一标识；归一化为小写，必须匹配 `^[a-z0-9][a-z0-9_-]{0,63}$`（1–64 字符）。 |
| `name` | `string` | 可选，默认 `id` | 站点展示名。 |
| `group` | `string` | 可选，默认 `"default"` | 分组 ID；归一化为小写，必须匹配 `^[a-z0-9][a-z0-9_-]{0,63}$`。 |
| `group_name` | `string` | 可选，默认 `""` | 分组展示名；当 `config.yaml` 未显式设置该分组名时采用此值。 |
| `extract_code` | `bool` | 可选，见说明 | 是否提取并展示语义编号。省略时：`search.strategy` 或 `resolve.strategy` 为 `maccms` 默认 `false`，其余默认 `true`。 |
| `search` | `SearchSpec` | 可选（不可为 `null`） | 搜索配置；默认 `strategy: none`。 |
| `resolve` | `ResolveSpec` | 可选（不可为 `null`） | 页面解析配置；默认 `strategy: page`。 |
| `selftest` | `Selftest` | 可选 | 站点自检配置。 |

> 顶层解码启用 `yaml.Decoder.KnownFields(true)`，**任何未列出的字段或将 `search` / `resolve` 写为 `null` 都会导致解析失败**。

---

## 2. `search` 字段参考

| 字段 | 类型 | 必填 / 默认值 | 说明与约束 |
| --- | --- | --- | --- |
| `strategy` | `string` | 可选，默认 `"none"` | 枚举：`none` \| `html` \| `maccms`。 |
| `hosts` | `[]string` | `strategy != none` 时与 `base` 至少填其一 | 镜像域名列表（不含协议），自动转小写去重；若设置了 `base`，其 host 会自动补入 `hosts`。 |
| `base` | `string` | `strategy == maccms` 时必填 | 首选源站根地址（自动去除末尾 `/`），如 `https://media.example`。 |
| `path` | `string` | `html` 时与 `query_param` 至少填其一 | 搜索路径模板（可含 `?` 查询串），支持占位符 `{host}`、`{prefix}`、`{query}`。 |
| `paths` | `map[string]string` | 可选 | 扩展搜索维度路径模板。前端标准识别键：`cast`、`genre`、`studio`、`director`。命中维度时替代 `path`，且不再追加 `query_param`。 |
| `query_param` | `string` | `html` 时与 `path` 至少填其一 | 将原始搜索词作为该查询参数写入 URL；`maccms` 省略时默认 `"wd"`。 |
| `sort_param` | `string` | 可选，默认 `"sort"` | 排序查询参数名。 |
| `sorts` | `map[string]string` | 可选 | 排序映射：键为前端排序 ID，值为实际下发给源站的查询参数值（空值项会被忽略）。 |
| `filter_param` | `string` | 可选，默认 `"filters"` | 筛选查询参数名。 |
| `filters` | `map[string]FilterSpec` | 可选 | 筛选映射；支持标量简写 `id: query-value` 或完整对象写法（见下表）。 |
| `languages` | `[]string` | 可选 | 站点支持的语言代码列表（如 `[zh-Hans, zh-Hant, ja, en]`）；`maccms` 搜索忽略语言前缀。 |
| `page_marker` | `string` | 可选 | 搜索结果页必须包含的特征子串；缺失时视为该镜像不可用并尝试下一个镜像。 |
| `card` | `Card` | `html` 时需 `split` 与 `link` | 结果卡片切分与正则提取配置（见下表）。 |

### `search.filters`（`FilterSpec`）

| 字段 | 类型 | 必填 / 默认值 | 说明 |
| --- | --- | --- | --- |
| `label` | `string` | 可选，默认取筛选键名 | 前端筛选按钮展示文案。 |
| `value` | `string` | 可选 | 服务端筛选查询参数值；非空时随 `filter_param` 发往源站，并标记 `server_filtered: true`。 |
| `match` | `string` | 可选 | Go RE2 正则（自动包裹 `(?i:...)` 默认忽略大小写）；后端对结果 `version / slug / title / url` 预打 `matched_filters` 标签。 |

注：`value` 与 `match` 均为空的条目不会出现在 `available_filters` 中；若仅提供标量 `hd: hd-only`，等价于 `{ label: "hd", value: "hd-only" }`。

### `search.card`（`Card`）

| 字段 | 类型 | `maccms` 默认值 | 说明 |
| --- | --- | --- | --- |
| `split` | `string` | `"<li>"` | `html` 必填。形如 `class="a b"` 时按 DOM 节点匹配全部 class 切分；否则按文本子串分割（丢弃首段）。 |
| `link` | `string` | `href=["']([^"']+)["']` | `html` 必填。提取详情页链接的 RE2 正则（优先取捕获组 1，无捕获组取整串）。 |
| `title` | `string` | `title=["']([^"']+)["']` | 可选；提取标题正则，未命中时回退取卡片清洗后纯文本（> 300 字符或含模板占位符的卡片会被丢弃）。 |
| `cover` | `string` | `(?:data-original\|src)=["'](/cover[^"']+)["']` | 可选；提取封面链接正则（自动相对转绝对）。 |
| `preview` | `string` | `""` | 可选；提取试看片链接正则；未命中且配置了 `resolve.assets.preview` 时用 `{slug}`/`{host}` 渲染回退。 |
| `duration` | `string` | `""` | 可选；提取时长文本正则。 |

### 搜索路径占位符

| 占位符 | 含义 | 编码规则 |
| --- | --- | --- |
| `{host}` | 当前尝试镜像的域名 | 原样填充 |
| `{prefix}` | 当前语言 URL 前缀；非空时自动附带末尾 `/`（如 `cn/`），空前缀（如 `zh-Hant`）为空串 `""` | 原样填充 |
| `{query}` | 搜索关键词 | 位于路径段中走 `url.PathEscape`；位于 `?` 后的查询模板中走 `url.QueryEscape` |

---

## 3. `resolve` 字段参考

`resolve` 采用严格 `yaml.Node` 校验，拒绝未知字段、重复键、`null` 值与类型不匹配（例如将浮点数写给整数字段）。

| 字段 | 类型 | 必填 / 默认值 | 说明与约束 |
| --- | --- | --- | --- |
| `strategy` | `string` | 可选，默认 `"page"` | 枚举：`page` \| `maccms`。**禁止填写 `direct`**（直链为内置解析器）。 |
| `page_marker` | `string` | 可选，默认 `""` | 页面归属特征子串；非空时页面正文必须包含该串，否则返回 `ErrNotMine`。 |
| `referer` | `string` | 默认 `"https://{host}/"`，若 `search.base` 使用 HTTP 则默认使用 HTTP | 页面解析和媒体请求使用的 Referer 模板。网页封面代理会根据页面地址推导来源。站点包不支持自定义 `headers` 映射。 |
| `asset_id_patterns` | `[]string` | 可选 | 从解码块及页面 HTML 提取 `{asset_id}` 的 RE2 正则列表。最多 **16** 条，每条 ≤ **512** 字节，且**每条必须含至少 1 个捕获组**。命中值若含 `\|` 会按倒序拆段并以 `-` 拼接；优先返回有效 UUID，否则取首个长度 ≥ 4 的命中。未配置时自动回退匹配页面内首个 UUID。 |
| `extract` | `[]ExtractStep` | 可选（仅 `strategy: page`） | 提取管线步骤列表。**禁止写为空列表 `[]`**；`strategy: maccms` 禁止声明。最多 **8** 步；省略时默认执行 `[html(when: always), scripts(limit: 4, when: empty)]`。 |
| `streams` | `StreamPolicy` | 可选 | 候选流匹配、过滤、排序、去重与选择策略（`page` 与 `maccms` 共用）。 |
| `assets` | `Assets` | 可选 | 详情页封面/缩略图/试看片模板。 |
| `labels` | `map[string]map[string]string` | 可选 | 按语言覆写或补充详情页元数据标签表（合并到内置语言标签表上）。 |

### `resolve.extract` 步骤类型与允许字段

每个步骤必须是非空映射对象，**严格禁止跨类型混用字段**（如在 `html` 步骤里写 `limit` 或 `marker` 会被拒绝）：

| `type` | 允许的额外字段 | `when` 默认值 | 运行时限制与行为 |
| --- | --- | --- | --- |
| `packer` | `marker`（`string`，可选，允许空串） | `always` | 解码 JS Packer（`return p}('...',base,count,'...'.split('\|'))`）块；最多解码 **16** 块、累计输出上限 **2 MiB**。设置 `marker` 时仅解码词表含该子串的块，命中后标记站点认领页面；不设 `marker` 时仅解码含 `://` 的块。 |
| `html` | 无 | `always` | 使用 `streams.match` 扫描页面完整 HTML 正文。 |
| `scripts` | `limit`（`int`，`1..16`，默认 `4`） | `empty` | 提取页面 `<script>` / `<link>` 等 `src`/`href` 中的 `.js`/`.json` 外链并按序抓取扫描；单脚本上限 **2 MiB**、超时 **15s**、`Tries: 1`。 |
| `template` | `url`（`string`，**必填非空**） | `empty` | 用 `{host}` / `{slug}` / `{asset_id}` 渲染兜底流 URL 并加入候选；若模板含 `{asset_id}` 但未提取到则跳过。 |

- **`when` 取值**：`always`（始终执行）或 `empty`（仅当此前已入队且通过 `include`/`exclude` 过滤的有效候选流数为 0 时执行）。
- **匹配预算**：单次 `page` 解析共享总计 **256** 次正则匹配预算（`pageMatchBudget = 256`），防止异常页面触发过量扫描。

### `resolve.streams`（`StreamPolicy`）

`page` 与 `maccms` 策略共用同一套流筛选、去重、排序与选择规则。

| 字段 | 类型 | 合并默认值 | 限制与说明 |
| --- | --- | --- | --- |
| `match` | `[]string` | `[]`（使用内置 5 条默认 m3u8 规则） | 最多 **16** 条 RE2 正则，每条 ≤ **512** 字节。仅 `page` 策略使用（`maccms` 直接消费 `/_get_plays/`）。 |
| `include` | `[]string` | `[]` | 白名单 RE2 正则（最多 **16** 条，每条 ≤ **512** 字节）；非空时候选 URL 必须至少命中其一。 |
| `exclude` | `[]string` | `[]` | 黑名单 RE2 正则（最多 **16** 条，每条 ≤ **512** 字节）；命中即丢弃，**在每步 `extract` 提取后立即执行**。 |
| `prefer` | `[]string` | `['(?i)master\.m3u8', '(?i)playlist\.m3u8']` | 排序权重 RE2 正则（最多 **16** 条，每条 ≤ **512** 字节）；按首次命中的规则索引升序稳定排序（未命中排在最后）。 |
| `ignore_query_params` | `[]string` | `[]` | 计算 `stream_key` 时忽略的 query 参数名（最多 **16** 项，每项非空且 ≤ **128** 字节）。默认空表示保留完整 query。 |
| `select` | `string` | `"first"` | 枚举：`first`（取排序后首条有效流）\| `all`（保留全部有效候选至 `max_candidates`）。 |
| `max_candidates` | `int` | `32` | 候选流保留上限，硬范围 **`1..64`**；先按 `prefer` 稳定排序再截断。 |

#### 全局与站点合并优先级

按字段独立合并，优先级严格为：**站点包显式声明 > `config.yaml` 中 `resolve.streams` > 内置默认（`DefaultStreamPolicy`）**：
- 站点包中**省略某字段**（指针为 `nil`）：继承 `config.yaml` 全局配置。
- 站点包中**显式写 `[]`**（空列表指针）：清空并覆盖全局配置（例如全局设置了 `exclude`，站点写 `exclude: []` 可关闭全局排除；写 `match: []` 则退回内置 5 条默认 m3u8 规则）。

#### `streams.match` 捕获组契约与内置 5 条默认规则

每条 `match` 正则按以下顺序提取 URL 与展示名：
1. 若声明命名捕获组 `(?P<url>...)`：仅使用该组（未匹配到则丢弃本条命中）；
2. 否则若有至少 1 个普通捕获组：取第 1 捕获组；否则取完整匹配串；
3. 若声明命名捕获组 `(?P<label>...)`：将其作为流展示名 `stream.label`（未提供时由文件名自动推导，重名则回退为 `流 1`、`流 2`...）。

`match` 为空时使用的内置 5 条默认 RE2 规则（`internal/scrape/scrape.go`）：
1. ``["'](https?://[^"'\s]+?\.m3u8[^"'\s]*)["']``
2. ``["'](//[^"'\s]+?\.m3u8[^"'\s]*)["']``
3. ``["'](/[^"'\s]+?\.m3u8[^"'\s]*)["']``
4. ``(?:source|src|file|url|hls|playlist)\s*[:=]\s*["']([^"']+\.m3u8[^"']*)["']``
5. ``(https?://[^\s"'\\<>]+?\.m3u8[^\s"'\\<>]*)``

#### `stream_key` 稳定去重键计算规则（`resolve.ComputeStreamKey`）

- 规范化 `scheme` 与 `hostname` 为小写，去除默认端口（`http:80` / `https:443`）与 `#fragment`；
- 对 query 参数按参数名升序重排并剔除 `ignore_query_params` 中列出的键，同时**保留同名多值的原始顺序**（若 query 无法解析则原样保留 `RawQuery`）；
- 对规范化 URL 计算 SHA-256 并取前 8 字节十六进制（16 字符）作为 `stream.key`。

### `resolve.assets`（`Assets`）

严格映射校验，仅允许以下 5 个字符串字段（均不可为 `null`）：

| 字段 | 说明 |
| --- | --- |
| `cover` | 封面模板（仅在页面无 `og:image` 时兜底使用）；支持 `{host}` / `{slug}` / `{asset_id}`。 |
| `thumb` | 缩略图模板；支持 `{host}` / `{slug}` / `{asset_id}`。若页面存在动态 CDN 的 `og:image`（文件名以 `cover` 开头且父目录名与模板一致），自动改写为同动态 CDN 目录下的兄弟文件。 |
| `preview` | 详情模板支持 `{host}`、`{slug}`、`{asset_id}`。搜索卡片缺少预览地址时，回退模板只提供 `{host}` 和 `{slug}`。 |
| `card_thumb_pattern` / `card_preview_pattern` | 当前可读取配置，但搜索卡片提取未使用这两项。请使用 `search.card.cover` 和 `search.card.preview`。 |

### `resolve.labels`

结构为 `map[语言代码]map[字段名]展示标签`，合并到内置多语标签表后，按内置语言顺序加站点自定义语言（字典序）依次解析页面元数据信息块，取命中字段数最多的一组（命中 ≥ 6 项提前停止）。标准字段键为：

`release_date`、`code`、`title`、`cast`、`genres`、`studio`、`director`。

---

## 4. `selftest` 字段参考

| 字段 | 类型 | 必填 / 默认值 | 说明 |
| --- | --- | --- | --- |
| `query` | `string` | 可选 | 自检时用于搜索的测试关键词。 |
| `expect` | `string` | 可选 | 区分大小写，匹配至少一条搜索结果的 slug 或 URL 中的子串。省略时只要求有结果。 |

已停用、未设置 `query` 或 `search.strategy: none` 的站点不参与检测。该操作不会检查详情页或媒体播放地址。
---

## 5. 内置语言表参考（`languages.yaml`）

语言表内嵌于二进制，供 `search.languages`、`{prefix}` 与详情标签解析共用：

- **默认优先顺序（`default_order`）**：`zh-Hans` > `zh-Hant` > `ja` > `en`
- **语言前缀（`prefixes`）**：`zh-Hant: ""`、`zh-Hans: "cn"`、`ja: "ja"`、`en: "en"`、`ko: "ko"`、`th: "th"`、`vi: "vi"`、`ms: "ms"`、`de: "de"`、`fr: "fr"`（未收录但匹配 `^[a-z]{2}(?:-[A-Za-z]{2,4})?$` 的语言代码原样作为前缀）。
- **内置详情标签语种（`labels`）**：`zh-Hans`、`zh-Hant`、`en`、`ja`。

---

## 6. 严格校验约束与硬上限汇总

| 校验维度 | 规则 / 硬上限 |
| --- | --- |
| 未知字段 | 站点包按已知字段读取。`resolve`、`extract`、`streams` 和 `assets` 有单独的结构校验。 |
| 空值 | `search` 和 `resolve` 不能显式写为 `null`。不需要的可选字段建议直接省略。 |
| `id` / `group` | 必须匹配 `^[a-z0-9][a-z0-9_-]{0,63}$`；站点目录内 `id` 不可重复。 |
| `search` 策略约束 | `strategy != none` 需 `hosts` 或 `base`；`html` 需 (`path` 或 `query_param`) 且需 `card.split` 与 `card.link`；`maccms` 需 `base`。 |
| `resolve` 策略约束 | 仅允许 `page` \| `maccms`（禁止 `direct`）；`maccms` 禁止 `extract` 且需 `search.base` 或 `search.hosts`。 |
| `resolve.extract` | 禁止空列表 `[]`；最多 **8** 步；禁止跨类型字段；`template` 必须提供非空 `url`；`scripts.limit` 必须为 `1..16` 严格整数（拒绝浮点/字符串）。 |
| 正则规则上限 | `asset_id_patterns` / `match` / `include` / `exclude` / `prefer` 每项最多 **16** 条，单条 ≤ **512** 字节，必须是合法 Go RE2 正则（`asset_id_patterns` 每条至少 1 个捕获组）。 |
| `streams` 数量上限 | `ignore_query_params` 最多 **16** 项（单项 ≤ **128** 字节）；`max_candidates` 严格整数 `1..64`。 |
| ZIP / 文件导入上限 | 单次导入 ≤ **8 MiB**；ZIP 内最多 **64** 个 YAML、单条解压 ≤ **2 MiB**、累计解压 ≤ **16 MiB**。 |

**搜索正则需要另测。** 非法 `card.link` 正则可能导致没有搜索结果，非法 `filters.*.match` 可能导致全部结果都被标记为匹配。导入成功后请分别用应命中和不应命中的卡片验证。
---

## 7. 解析器调度优先级与终止错误契约

1. **排序优先级**：`provider` hint 完全匹配 > `Score(rawURL)` 降序 > 注册顺序（站点按 `priority` 升序、`id` 升序；内置 `direct` 在最前，通用嗅探 `page-sniff` 在最后）。
   - `direct`：`.m3u8` 链接返回 `100`，否则 `0`；
   - `maccms`：路径含 `/vod/` 或 `/vod-play/` 返回 `60`，否则 `0`；
   - `page`（站点包）：命中站点 `hosts`/`base` 返回 `60`；声明了 `page_marker` 或含 `marker` 的 `packer` 步骤返回 `20`；其余 HTTP(S) 链接返回 `1`（通用嗅探 `page-sniff` 恒为 `1`）。
2. **尝试上限与抓取去重**：单次 `Registry.Resolve` 最多记录 **3** 次非 `ErrNotMine` 失败尝试（`MaxAttempts = 3`）；同一次解析内对相同 URL 的页面抓取由 `pageCache` 自动去重。
3. **终止错误**：当站点认领页面后未找到有效流（`ErrTerminal`）或候选流全部被站点规则过滤归零（`ErrFilteredEmpty`），注册表**立即终止**，禁止穿透到后续站点或通用嗅探器；其中 `ErrFilteredEmpty` 同时阻止外层镜像故障转移重试。
