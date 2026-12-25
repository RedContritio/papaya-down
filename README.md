<p align="center">
  <img src="./docs/icon.png" alt="木瓜下载器（papaya-down）" width="96" height="96" />
</p>

<h1 align="center">木瓜下载器（papaya-down）</h1>

<p align="center">简体中文 · <a href="README.en.md">English</a></p>

在电脑或 NAS 上运行木瓜下载器，用电脑、手机或平板的浏览器搜索、预览和批量下载 HLS 视频。视频保存在运行服务的设备上，可按目录归档，并生成封面和 NFO 文件供媒体库读取。

[下载发行版](https://github.com/redcontritio/papaya-down/releases) · [入门指南](docs/getting-started.md) · [局域网访问](docs/deployment.md) · [常见问题](docs/troubleshooting.md)

## 第一次下载

**1. 启动服务。** 从发行页选择适合系统和处理器的预编译包。Windows 解压后双击 `papaya-down.exe`，macOS 或 Linux 在解压目录运行 `./papaya-down`。默认会打开 [本机页面](http://127.0.0.1:7272/)。下载期间请保持服务运行。

**2. 根据手头的内容选择入口。**

| 你有…… | 从哪里开始 |
| --- | --- |
| 一条 `.m3u8` 链接 | 粘贴到「搜索」框，按回车打开详情。无需站点包。 |
| 视频网页链接 | 同样粘贴到「搜索」框。程序会尝试从网页中提取播放地址，能否成功取决于页面结构。 |
| 多条链接 | 打开「搜索 → 批量链接」。想先检查列表，可开启「仅入队」，稍后手动开始。 |
| 关键词 | 先在「站点」页导入并启用支持搜索的规则包，再选择分类搜索。多个来源的结果可分标签查看。 |

> 应用不内置或推荐第三方内容来源。站点包支持 `.yaml`、`.yml` 和 `.zip`。[示例规则](packs/example.yaml) 使用虚构域名，仅供学习。导入时同 ID 的站点会被覆盖。

**3. 预览和保存。** 在详情页选择清晰度，预览或加入下载。在「任务」页查看进度、置顶、暂停和继续。在「设置 → 诊断信息」中查看实际下载目录及 FFmpeg 状态。

直链下载支持 HLS 播放列表（`.m3u8`）。普通 `.mp4`、`.ts` 文件直链不在支持范围内。独立发行包不附带 FFmpeg。需要将 TS 封装成 MP4 或转码时，请在运行服务的设备上[安装 FFmpeg](docs/troubleshooting.md#4-ffmpeg-未安装与产物为-ts)。

## 界面预览

| 桌面端任务管理 | 手机端任务管理 |
| :---: | :---: |
| <img src="./docs/screenshots/tasks-desktop.png" alt="任务列表、下载进度和已完成作品" width="620" /> | <img src="./docs/screenshots/mobile-tasks.png" alt="手机浏览器中的任务页" width="180" /> |

截图使用演示数据。[查看搜索界面](docs/screenshots/search-desktop.png) · [查看设置界面](docs/screenshots/settings-desktop.png)

## 按需查阅

| 想做什么 | 对应文档 |
| --- | --- |
| 选集、切换线路、批量下载或接入媒体库 | [入门指南](docs/getting-started.md) |
| 用手机访问、配置反向代理或 systemd 服务 | [部署与局域网访问](docs/deployment.md) |
| 迁移到新设备、恢复配置或重建任务 | [备份与迁移](docs/backup.md) |
| 排查搜索失败、播放卡顿、下载中断 | [故障排查](docs/troubleshooting.md) |
| 编写和调试站点包 | [编写教程](docs/site-packs.md) · [字段参考](docs/site-reference.md) |
| 对接 HTTP API、桌面或 NAS 宿主 | [架构与接口](docs/architecture.md) · [配置与数据模型](docs/data-model.md) |

## 从源码构建

准备 Go 1.27 和 Node.js 24，在源码根目录执行以下命令。构建 Windows 版本时将输出名改为 `papaya-down.exe`。

```bash
cd web
npm ci
npm run build
cd ..
go build -tags embedweb -trimpath -o papaya-down ./cmd/papaya-down
```

[贡献指南](CONTRIBUTING.md) · [变更日志](CHANGELOG.md) · [安全策略](SECURITY.md)

## 许可与声明

- 本项目采用 **MITNC-1.1（MIT + No Capture License，Source-Available License）** 许可，具体条款与适用范围以 [LICENSE](LICENSE) 与 [NOTICE](NOTICE) 原文为准。
- 预编译发行包附带 `THIRD_PARTY_LICENSES.txt`，所含第三方开源组件各自遵循其独立许可证。
- 本软件为通用流媒体工具，不内置或提供任何第三方内容来源；使用者须自行确保所导入的站点规则、访问方式及下载内容符合适用法律并具备相应授权。
