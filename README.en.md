<p align="center">
  <img src="./docs/icon.png" alt="Papaya Down" width="96" height="96" />
</p>

<h1 align="center">Papaya Down</h1>

<p align="center"><a href="README.md">简体中文</a> · English</p>

Run Papaya Down (`papaya-down`) on your computer or NAS to search, preview, and batch-download HLS videos from a browser on desktop, mobile, or tablet. Videos are saved on the device running the server, organized into folders, with cover artwork and NFO sidecar files generated for media libraries. The Web UI supports switching between Simplified Chinese (default) and English in **Settings**.

[Releases](https://github.com/redcontritio/papaya-down/releases) · [Getting Started (ZH)](docs/getting-started.md) · [LAN Access (ZH)](docs/deployment.md) · [Troubleshooting (ZH)](docs/troubleshooting.md)

## First Download

**1. Start the server.** Download the prebuilt archive for your operating system and architecture from the Releases page. On Windows, extract the archive and double-click `papaya-down.exe`; on macOS or Linux, run `./papaya-down` inside the extracted directory. Your browser will open the [local page](http://127.0.0.1:7272/) automatically. Keep the server running while downloads are in progress.

**2. Choose an entry point based on what you have.**

| If you have... | Where to start |
| --- | --- |
| An `.m3u8` URL | Paste it into the **Search** box and press Enter to open the detail view. No site pack required. |
| A video webpage URL | Paste it into the **Search** box as well. Papaya Down will attempt to extract the stream URL from the page; success depends on the page structure. |
| Multiple URLs | Open **Search → Batch URLs**. To review the list first, enable **Queue only** and start tasks manually later. |
| Keywords | Import and enable a search-capable site pack on the **Sites** page, then search by category. Results from multiple sources can be browsed in separate tabs. |

> No third-party content sources are built in or recommended. Site packs support `.yaml`, `.yml`, and `.zip`. The [example rule](packs/example.yaml) uses fictional domains for learning purposes only. Importing a site pack overwrites any existing site with the same ID.

**3. Preview and save.** Select a resolution on the detail page to preview or add a download. Monitor progress, pin to top, pause, and resume on the **Tasks** page. Check the actual download directory and FFmpeg status under **Settings → Diagnostics**.

Direct URL downloads support HLS playlists (`.m3u8`). Direct `.mp4` or `.ts` file URLs are not supported. Standalone release archives do not bundle FFmpeg; if you need to remux TS segments into MP4 or transcode, [install FFmpeg (ZH)](docs/troubleshooting.md#4-ffmpeg-未安装与产物为-ts) on the device running the server.

## Interface Preview

| Desktop Task Management | Mobile Task Management |
| :---: | :---: |
| <img src="./docs/screenshots/tasks-desktop.png" alt="Task list, download progress, and completed items" width="620" /> | <img src="./docs/screenshots/mobile-tasks.png" alt="Tasks page in a mobile browser" width="180" /> |

Screenshots use demo data. [View Search UI](docs/screenshots/search-desktop.png) · [View Settings UI](docs/screenshots/settings-desktop.png)

## Documentation

> Note: The linked documentation pages under `docs/` are currently written in Chinese (`ZH`).

| What you want to do | Document |
| --- | --- |
| Episode selection, source switching, batch downloads, or media library integration | [Getting Started (ZH)](docs/getting-started.md) |
| Access from mobile devices, configure a reverse proxy, or run as a systemd service | [Deployment & LAN Access (ZH)](docs/deployment.md) |
| Migrate to a new device, restore configuration, or rebuild tasks | [Backup & Migration (ZH)](docs/backup.md) |
| Troubleshoot search failures, playback stuttering, or interrupted downloads | [Troubleshooting (ZH)](docs/troubleshooting.md) |
| Write and debug site packs | [Site Pack Guide (ZH)](docs/site-packs.md) · [Field Reference (ZH)](docs/site-reference.md) |
| Integrate with the HTTP API, desktop host, or NAS host | [Architecture & API (ZH)](docs/architecture.md) · [Config & Data Model (ZH)](docs/data-model.md) |

## Build from Source

Requires Go 1.27 and Node.js 24. Run the following commands from the repository root (on Windows, change the output filename to `papaya-down.exe`):

```bash
cd web
npm ci
npm run build
cd ..
go build -tags embedweb -trimpath -o papaya-down ./cmd/papaya-down
```

[Contributing (ZH)](CONTRIBUTING.md) · [Changelog (ZH)](CHANGELOG.md) · [Security Policy (ZH)](SECURITY.md)

## License & Disclaimer

- This project is licensed under **MITNC-1.1 (MIT + No Capture License, Source-Available License)**. Refer to [LICENSE](LICENSE) and [NOTICE](NOTICE) for the authoritative terms and scope.
- Prebuilt release archives include `THIRD_PARTY_LICENSES.txt`; bundled third-party open-source components remain subject to their respective licenses.
- This software is a general-purpose streaming utility and neither bundles nor provides any third-party content sources. Users are solely responsible for ensuring that imported site rules, access methods, and downloaded content comply with applicable laws and carry proper authorization.
