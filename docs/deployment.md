# 部署与局域网访问

本文档覆盖 `papaya-down` 的本机模式、局域网服务与鉴权策略、完整 CLI 参数与环境变量、Nginx / Caddy 反向代理配置、systemd 常驻服务，以及外部宿主集成模式。

---

## 1. 本机模式

默认监听本机回环地址。下文命令假定可执行文件已加入 PATH。在解压目录直接运行时，请将命令开头的 `papaya-down` 换成 `./papaya-down`（macOS / Linux）或 `.\papaya-down.exe`（Windows PowerShell）。带选项启动时必须写 `serve`。

```bash
papaya-down serve --host 127.0.0.1 --port 7272
```

- 默认地址为 `http://127.0.0.1:7272/`，回环监听默认无需访问口令，启动后自动打开浏览器。
- 传入 `--port 0` 时由系统自动分配空闲端口，并在标准输出打印一行便于外壳/脚本解析的地址：
  ```text
  PAPAYA_DOWN_ADDR=http://127.0.0.1:54321
  ```

---

## 2. 局域网服务与访问口令

### 开启局域网监听

将 `--host` 设为 `0.0.0.0`（或指定网卡 IP）即可供局域网内的手机、平板及其他电脑访问：

```bash
# 交互式终端：自动生成随机口令并随访问地址打印在终端
papaya-down serve --host 0.0.0.0 --port 7272 --no-open

# 固定口令（命令行或 config.yaml）
papaya-down serve --host 0.0.0.0 --port 7272 --token my-secret-pass --no-open
```

上面的命令关闭了自动打开浏览器功能。先在运行服务的电脑上打开终端显示的本机地址，再到「设置 → 局域网访问」复制不含口令的地址，供同一局域网内的设备使用。手机上的 `127.0.0.1` 指向手机自己。

**恢复仅本机访问。** 保存设置或导入新站点后，本次启动使用的监听地址和 `--no-open` 可能已写入配置文件。先确认「设置 → 诊断信息」中的配置路径，停止服务，将 `server.host` 设为 `127.0.0.1`、`server.no_open` 设为 `false`，再无参数启动。`--token` 只为当前进程指定口令。

### TCP 通道口令策略与优先级

当启用 TCP 监听（未传 `--no-port`）时，口令按以下顺序决定：

1. `--no-auth`：强制关闭口令；
2. `--token <VALUE>`：命令行传入的固定口令；
3. `config.yaml` 中的 `server.token`；
4. 非回环地址（如 `0.0.0.0`、`::`、局域网 IP）且未指定 `--no-random-token` 时，自动生成供本次服务运行期间使用的随机口令。

> **交互终端 vs 后台服务**：只有当标准输出连接到交互式终端（TTY）时，启动横幅才会附带 `?token=...` 打印口令；在 systemd、nohup、Docker 或日志重定向等**非交互后台环境**下，横幅不会输出随机口令。后台部署请务必使用 `config.yaml` 的 `server.token`（推荐，文件权限 `0600`，避免在进程列表暴露）或 `--token` 固定口令。

- **`--no-random-token`**：未配置固定口令时禁用自动随机口令生成；若 `config.yaml` 已设置 `server.token`，该固定口令依然生效。
- **`--no-auth` 安全警示**：强制关闭 TCP 通道的全部访问口令校验。**切勿在公网或不可信局域网中直接暴露无口令的 TCP 端口**——未鉴权访问者可浏览服务端目录、修改配置与下载目录、导入/恢复备份、触发出站网络请求，甚至在启用 `allow_delete_files` 时删除本地文件。仅在完全受控的隔离内网，或前端已有强认证网关且后端仅监听本机回环时考虑使用。

### 客户端鉴权方式

- **浏览器访问**：打开页面后在口令弹窗输入口令，通过 `POST /api/v1/auth/login` 签发 `HttpOnly`、`SameSite=Lax` 的 `papaya_down_token` Cookie（有效期 365 天）；也可首次访问 `http://<IP>:7272/?token=<口令>`，登录成功后前端会自动从地址栏移除 `token` 参数。
- **API / 自动化调用**：可通过以下任一方式携带口令：
  - `Authorization: Bearer <口令>`
  - `X-Papaya-Down-Token: <口令>`
  - 查询参数 `?token=<口令>`
- `GET /healthz` 始终免鉴权，返回 `{"ok":true,"version":"...","uptime":...}`，可用于探活检查。

---

## 3. CLI 子命令、参数与环境变量

### 子命令

| 命令 | 说明 |
| --- | --- |
| `papaya-down` | 无参数时等价于 `papaya-down serve`（Windows 下启动失败会暂停等待回车） |
| `papaya-down serve [选项]` | 启动 Web 与下载服务 |
| `papaya-down version` / `-v` / `--version` | 打印版本号、提交哈希、构建时间与运行平台 |
| `papaya-down help` / `-h` / `--help` | 打印命令行帮助 |

### `serve` 全部选项

| 选项 | 默认值 | 说明 |
| --- | --- | --- |
| `--config PATH` | `$PAPAYA_DOWN_CONFIG` 或 `./config.yaml` | 指定配置文件路径 |
| `--host HOST` | `127.0.0.1` | TCP 监听地址（`0.0.0.0` 开放局域网） |
| `--port PORT` | `7272` | TCP 监听端口；传 `0` 自动分配空闲端口 |
| `--token VALUE` | 空 | 固定 TCP 通道访问口令 |
| `--no-auth` | `false` | 强制关闭 TCP 通道访问口令 |
| `--no-random-token` | `false` | 未配置口令时不自动生成随机口令（`server.token` 仍生效） |
| `--outdir PATH` | `downloads` | 覆盖配置中的下载目录 |
| `--limit-rate KB` | `0`（不限） | 全局下载限速，单位 KB/s（`1 KB = 1024 B`，支持小数） |
| `--no-open` | `false` | 启动时不自动打开浏览器 |
| `--verbose` | `false` | 打印每条 HTTP 请求访问日志与耗时 |
| `--socket PATH` | 空 | 监听 Unix socket（反向代理 / 宿主网关模式，免应用口令） |
| `--no-port` | `false` | 关闭 TCP 监听，仅监听 Unix socket |
| `--base-path PREFIX` | 空 | 反向代理挂载子路径前缀，如 `/app/papaya-down` |
| `--host-script PATH` | 空 | 外部宿主适配 JS 入口路径（挂载到 `/host.js`） |
| `--ffmpeg PATH` | 自动查找 | 显式指定 `ffmpeg` 可执行文件路径（最高优先级） |
| `--probe-hw` | `false` | 探测 FFmpeg 各编码档位可用性、fps 与实时倍率后退出 |

### 环境变量

| 环境变量 | 说明 |
| --- | --- |
| `PAPAYA_DOWN_CONFIG` | 配置文件路径；优先级低于 `--config`，高于默认 `./config.yaml` |
| `PAPAYA_DOWN_STATE_DIR` | 运行时状态目录，存放 `tasks.json`、`favorites.json`、`bookmarks.json`、`search_history.json`、`selftest.json`、`client-diag.jsonl`、`sites/`、`cache/`、`bin/` 等；默认取配置文件所在目录 |
| `PAPAYA_DOWN_SITES` | 站点包目录；默认 `<state>/sites` |
| `PAPAYA_DOWN_FFMPEG` | 显式指定 `ffmpeg` 可执行文件路径；优先级次于 `--ffmpeg`，高于 `<state>/bin`、程序同目录与 `PATH` |
| `PAPAYA_DOWN_ALLOW_PRIVATE_URLS` | 设为 `1` 时放宽 SSRF 公网目标限制，允许抓取、解析、代理与下载指向回环或内网/私网地址的 URL；默认未开启（强制仅公网目标），仅在信任的局域网自建媒体源或本地调试场景谨慎开启 |

---

## 4. 反向代理配置示例

反向代理时需特别注意以下四点：

1. **子路径前缀（`--base-path`）**：若挂载到子路径（例如 `/papaya`），启动时传入 `--base-path /papaya`（或在 `config.yaml` 设置 `server.base_path: /papaya`），反向代理应**保留原始路径前缀**转发，由 `papaya-down` 自行处理前缀与重定向。
2. **关闭响应缓冲**：在线播放（`/api/v1/hls/segment`）、试看（`/api/v1/preview`）与本地成品流式播放（`/api/v1/tasks/{id}/stream`）依赖边收边发与 `Range` 字节区间请求，务必关闭反代缓冲以防起播延迟或拖拽异常。
3. **放宽上传体积**：配置备份上传上限为 `16 MiB`，站点包上传上限为 `8 MiB`，建议将反代最大请求体设为至少 `20m`。
4. **延长上游读取超时**：硬件编码探测（`/api/v1/hwtest` 上限 90 秒）、站点搜索/解析及长时间流式播放需要较长读取超时，建议 `120s`–`300s`。

### Nginx（子路径 `--base-path /papaya`）

启动服务：

```bash
papaya-down serve --host 127.0.0.1 --port 7272 --base-path /papaya --token your-token --no-open
```

Nginx 配置片段：

```nginx
location = /papaya {
    return 301 /papaya/;
}

location /papaya/ {
    proxy_pass http://127.0.0.1:7272; # 注意末尾不加斜杠，保留 /papaya/ 前缀
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header Connection "";

    client_max_body_size 20m;
    proxy_buffering off;
    proxy_request_buffering off;
    proxy_read_timeout 300s;
    proxy_send_timeout 300s;
}
```

> 若后端使用 `--socket /run/papaya-down/app.sock --no-port`，可将 `proxy_pass` 改为 `http://unix:/run/papaya-down/app.sock;`（注意此时 socket 通道免应用口令，务必在 Nginx 层配置访问控制或身份认证）。

### Caddy（子路径 `--base-path /papaya`）

```caddyfile
media.example.com {
    @papaya path /papaya /papaya/*
    handle @papaya {
        request_body {
            max_size 20MB
        }
        reverse_proxy 127.0.0.1:7272 {
            flush_interval -1
            transport http {
                response_header_timeout 120s
            }
        }
    }
}
```

> 若挂载在域名根路径，去掉启动参数 `--base-path` 并将代理规则匹配 `/` 即可；使用 Caddy `handle`（不要用会剥离前缀的 `handle_path`）即可与 `--base-path` 保持一致。

---

## 5. systemd 服务示例（Linux）

1. 创建运行用户与数据目录：
   ```bash
   sudo useradd --system --home /var/lib/papaya-down --shell /usr/sbin/nologin papaya
   sudo mkdir -p /etc/papaya-down /var/lib/papaya-down /srv/media/downloads
   sudo chown -R papaya:papaya /etc/papaya-down /var/lib/papaya-down /srv/media/downloads
   ```
2. 创建 `/etc/papaya-down/config.yaml`（设置固定口令并收紧权限为 `0600`）：
   ```yaml
   version: 1
   server:
     host: 0.0.0.0
     port: 7272
     token: "replace-with-strong-token"
     no_open: true
   download:
     outdir: /srv/media/downloads
   ```
   ```bash
   sudo chown papaya:papaya /etc/papaya-down/config.yaml
   sudo chmod 600 /etc/papaya-down/config.yaml
   ```
3. 创建 `/etc/systemd/system/papaya-down.service`：
   ```ini
   [Unit]
   Description=Papaya Down Streaming Media Downloader
   After=network-online.target
   Wants=network-online.target

   [Service]
   Type=simple
   User=papaya
   Group=papaya
   Environment=PAPAYA_DOWN_CONFIG=/etc/papaya-down/config.yaml
   Environment=PAPAYA_DOWN_STATE_DIR=/var/lib/papaya-down
   ExecStart=/usr/local/bin/papaya-down serve --no-open
   Restart=on-failure
   RestartSec=5
   TimeoutStopSec=15

   [Install]
   WantedBy=multi-user.target
   ```
4. 启用并查看状态：
   ```bash
   sudo systemctl daemon-reload
   sudo systemctl enable --now papaya-down
   sudo systemctl status papaya-down
   journalctl -u papaya-down -f
   ```

> `papaya-down` 收到 `SIGTERM` 或 `SIGINT` 后会请求停止下载并尝试保存任务。需要保持手动暂停时，先确认界面已显示「已暂停」，再停止服务。

---

## 6. 宿主集成模式（`--socket` + `--host-script`）

桌面外壳或 NAS 套件可通过 Unix socket 与宿主脚本深度集成：

```bash
papaya-down serve \
  --socket /run/papaya-down/app.sock \
  --no-port \
  --base-path /app/papaya-down \
  --host-script /opt/papaya-host/host.js \
  --ffmpeg /opt/papaya-host/bin/ffmpeg \
  --no-open
```

- **双通道分离**：
  - Unix socket 通道以 `gateway` 通道运行，由外部宿主/网关负责认证，应用层免口令；启动时自动清理残留旧 socket 文件，默认自动建目录权限 `0700`、socket 权限 `0600`（如跨进程网关以其他用户组访问，可通过 `--socket-mode` 或 `PAPAYA_DOWN_SOCKET_MODE` 显式指定八进制权限如 `0660`）。
  - 若省略 `--no-port` 同时开启 `--host 0.0.0.0 --port 7272`，则形成「宿主网关免密访问 + 局域网 TCP 口令直连」双通道。
- **宿主脚本挂载**：
  - `--host-script` 指定的入口文件挂载到 `GET /host.js`；
  - 同级目录内的单层 `.js` / `.mjs` 模块自动挂载到 `GET /host/{name}`（禁止目录穿越、符号链接及非脚本后缀）；
  - 前端加载宿主脚本，用于原生文件选择、打开文件夹和按需安装 FFmpeg。详见[架构与宿主集成](architecture.md)第 5 节。
