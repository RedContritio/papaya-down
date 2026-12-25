# 贡献指南

感谢你对 **木瓜下载器（papaya-down）** 的关注与贡献。提交 Issue 或 Pull Request 前，请先阅读以下开发环境要求与协作规范。

## 开发环境要求

- **Go** 1.27，模块路径为 `github.com/redcontritio/papaya-down`。版本以源码根目录的 `go.mod` 为准。
- **Node.js**：`24`（配合 `npm`，前端基于 Vue 3 + Vite 6 + Vant 4 + Artplayer + hls.js）
- **FFmpeg**（可选）：用于本地验证 MP4 无损封装与转码链路
- **Python 3**（可选）：用于运行第三方许可归集脚本 `tools/collect_licenses.py`
- **Google Chrome / Chromium**（可选）：用于运行多视口无头 UI 巡检脚本 `tools/ui_audit.mjs`

## 本地开发与构建

### 1. 安装依赖

```bash
cd web && npm ci && cd ..
go mod download
```

### 2. 前后端联调

从源码根目录构建前端，使用 Go 服务同时提供页面和 API。完成上面的依赖安装后运行以下命令。

```bash
cd web
npm run build
cd ..
go run ./cmd/papaya-down serve --no-open --verbose
```

访问 `http://127.0.0.1:7272/`。前端修改后在 `web` 目录重新运行 `npm run build` 并刷新页面。后端修改后重启 Go 服务。

如果需要 Vite 热更新，先为 `web/vite.config.js` 增加开发代理或提供同源反向代理。API 使用页面所在地址，单独运行 `npm run dev` 不会自动转发到 Go 端口。

### 3. 单文件内嵌构建

将前端构建产物打包进单个 Go 二进制：

```bash
cd web && npm ci && npm run build && cd ..
go build -tags embedweb -trimpath -o papaya-down ./cmd/papaya-down
./papaya-down version
```

## 测试与验证套件

提交变更前，请在本地运行以下检查：

```bash
# Go 静态检查与竞态测试
go vet ./...
go test -race ./...

# 构建前端并验证内嵌资源与 CLI 测试
cd web && npm ci && npm run build && cd ..
go test -tags embedweb ./web/... ./cmd/papaya-down/...

# 多视口无头 Chrome UI 布局与文本溢出检查（需先完成 web 构建）
node tools/ui_audit.mjs

# 校验第三方开源许可证清单收集（新增 Go 或 npm 生产依赖时必跑）
python3 tools/collect_licenses.py --out /tmp/THIRD_PARTY_LICENSES.txt
```

> 若系统 Chrome/Chromium 不在默认路径，可通过 `CHROME_BIN=/path/to/chrome node tools/ui_audit.mjs` 指定。

## 代码与设计规范

- **分层边界**：所有业务逻辑收敛在 `internal/app` 及各领域包中；`internal/httpapi` 仅作为薄 HTTP 传输与鉴权层。保持核心仓库与特定 NAS/桌面外壳及具体站点解耦（详见 [`docs/architecture.md`](docs/architecture.md)）。
- **代码风格**：Go 代码遵循 `gofmt` / `go vet` 规范并补充对应单元测试（竞态敏感模块需在 `go test -race` 下通过）；前端保持 Vue 3 Composition API 与简洁克制的界面文案。
- **术语一致**：文档与代码注释中保留通用技术术语原文（如 `sidecar`、`HLS`、`faststart`、`S3-FIFO`）。
- **禁止提交第三方站点包**：**任何 Pull Request 均不得包含第三方站点规则包、私有站点配置或特定内容来源引用。** `packs/` 目录仅允许保留通用脱敏示例 [`packs/example.yaml`](packs/example.yaml)，其余规则文件已在 `.gitignore` 中忽略。

## Pull Request 检查清单

- [ ] 变更聚焦单一主题，提交说明清晰交代动机与验证方式。
- [ ] `go vet ./...`、`go test -race ./...` 与 `go test -tags embedweb ./web/... ./cmd/papaya-down/...` 全部通过。
- [ ] 涉及前端样式或布局改动时，已运行 `node tools/ui_audit.mjs` 确认无溢出或裁切。
- [ ] 涉及新增/升级依赖时，已确认 `python3 tools/collect_licenses.py` 正常生成许可文本。
- [ ] 涉及配置项、API、站点包协议或安全行为改动时，已同步更新 `docs/` 与 `CHANGELOG.md`。
- [ ] 确认未提交任何第三方站点包、个人运行状态文件、密钥或敏感信息。

## 许可说明

本项目采用 **MITNC-1.1（MIT + No Capture License，Source-Available License）** 许可，详见 [`LICENSE`](LICENSE) 与 [`NOTICE`](NOTICE)。向本仓库提交 Pull Request 即表示你同意所提交的原创贡献按同一许可证发布。
