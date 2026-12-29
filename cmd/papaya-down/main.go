// Command papaya-down 是流媒体下载器的服务端与命令行入口。
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/redcontritio/papaya-down/internal/app"
	"github.com/redcontritio/papaya-down/internal/buildinfo"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/diag"
	"github.com/redcontritio/papaya-down/internal/ffmpeg"
	"github.com/redcontritio/papaya-down/internal/httpapi"
	"github.com/redcontritio/papaya-down/internal/platform"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/transport"
)

func main() {
	if len(os.Args) < 2 {
		serve(nil, true)
		return
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2:], false)
	case "version", "-v", "--version":
		info := buildinfo.Get()
		fmt.Printf("papaya-down %s (commit %s, built %s, %s/%s)\n", info.Version, info.Commit, info.Date, runtime.GOOS, runtime.GOARCH)
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
}

func fatalStartup(pauseOnWindows bool, format string, args ...any) {
	log.Printf(format, args...)
	if pauseOnWindows && runtime.GOOS == "windows" {
		fmt.Fprint(os.Stderr, "\n启动失败，按回车键关闭窗口...")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
	os.Exit(1)
}

func usage() {
	fmt.Fprintf(os.Stderr, `papaya-down —— 木瓜下载器（跨平台流媒体下载器）

用法:
  papaya-down                  直接启动 Web 服务（等价于 papaya-down serve）
  papaya-down serve [选项]     启动 Web 服务
  papaya-down version          打印版本
  papaya-down help             显示帮助

基本选项:
  --config PATH          配置文件（默认 $PAPAYA_DOWN_CONFIG / ./config.yaml）
  --outdir PATH          下载目录
  --limit-rate KB        限速（KB/s，支持小数，0 = 不限；1 KB = 1024 B）
  --no-open              不自动打开浏览器
  --verbose              打印访问日志

网络与口令:
  --host HOST            TCP 监听地址（默认 127.0.0.1；0.0.0.0 开放局域网直连）
  --port PORT            TCP 监听端口（默认 7272；传 0 自动分配空闲端口）
  --token VALUE          固定 TCP 通道访问口令（也可在 config.yaml 的 server.token 配置）
  --no-auth              强制关闭 TCP 通道访问口令
  --no-random-token      未配置口令时不生成随机口令（若 config.yaml 配了 server.token 仍生效）

外壳与进阶:
  --socket PATH          Unix socket（反向代理 / 宿主网关模式；免应用口令）
  --socket-mode MODE     Unix socket 权限模式（八进制，默认 0600；也可设 PAPAYA_DOWN_SOCKET_MODE）
  --base-path PREFIX     反向代理前缀，例如 /app/papaya-down
  --host-script PATH     外部宿主适配 JS（挂载到 /host.js，同目录 .js/.mjs 挂载到 /host/{name}）
  --ffmpeg PATH          显式指定 ffmpeg 可执行文件路径（也可设 PAPAYA_DOWN_FFMPEG）
  --no-port              只监听 Unix socket，关闭 TCP 端口
  --probe-hw             探测硬件编码档位后退出

环境变量:
  PAPAYA_DOWN_CONFIG       配置文件路径
  PAPAYA_DOWN_STATE_DIR    状态目录（任务、收藏、站点、缓存等）
  PAPAYA_DOWN_SITES        站点包目录（默认 <state>/sites）
  PAPAYA_DOWN_FFMPEG       显式指定 ffmpeg 可执行文件路径
  PAPAYA_DOWN_SOCKET_MODE  Unix socket 权限模式（默认 0600）

示例:
  # 仅本机使用
  papaya-down serve

  # 开放局域网（自动生成随机访问口令）
  papaya-down serve --host 0.0.0.0 --port 7272 --no-open

  # 开放局域网并设置固定口令
  papaya-down serve --host 0.0.0.0 --port 7272 --token mypass --no-open

  # 由桌面外壳托管（自动分配空闲端口）
  papaya-down serve --host 127.0.0.1 --port 0 --no-open
`)
}

func serve(args []string, pauseOnWindows bool) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	configPath := fs.String("config", "", "配置文件路径")
	host := fs.String("host", "", "监听地址")
	port := fs.Int("port", 0, "监听端口")
	socket := fs.String("socket", "", "Unix socket 路径")
	socketModeFlag := fs.String("socket-mode", "0600", "Unix socket 权限模式（八进制，默认 0600）")
	basePath := fs.String("base-path", "", "反向代理前缀")
	hostScript := fs.String("host-script", "", "外部宿主适配 JS 文件路径")
	ffmpegPath := fs.String("ffmpeg", "", "显式指定 ffmpeg 可执行文件路径")
	noPort := fs.Bool("no-port", false, "只监听 Unix socket")
	outdir := fs.String("outdir", "", "下载目录")
	limitRate := fs.Float64("limit-rate", -1, "限速 KB/s（支持小数）")
	noOpen := fs.Bool("no-open", false, "不自动打开浏览器")
	noAuth := fs.Bool("no-auth", false, "强制关闭 TCP 访问口令")
	noRandomToken := fs.Bool("no-random-token", false, "未配置口令时不自动生成随机口令")
	token := fs.String("token", "", "固定 TCP 访问口令")
	probeHW := fs.Bool("probe-hw", false, "探测硬件编码后退出")
	verbose := fs.Bool("verbose", false, "打印访问日志")
	_ = fs.Parse(args)

	cfgPath := platform.DefaultConfigPath(*configPath)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fatalStartup(pauseOnWindows, "加载配置失败: %v", err)
	}
	explicitPort := false
	explicitSocketMode := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "port":
			explicitPort = true
		case "socket-mode":
			explicitSocketMode = true
		}
	})
	socketMode, err := resolveSocketMode(*socketModeFlag, explicitSocketMode)
	if err != nil {
		fatalStartup(pauseOnWindows, "无效的 --socket-mode: %v", err)
	}
	if *host != "" {
		cfg.Server.Host = *host
	}
	if explicitPort {
		cfg.Server.Port = *port
	}
	if *socket != "" {
		cfg.Server.Socket = *socket
	}
	if *basePath != "" {
		cfg.Server.BasePath = *basePath
	}
	if *outdir != "" {
		cfg.Download.OutDir = *outdir
	}
	if *limitRate >= 0 {
		cfg.Download.SpeedLimitKB = *limitRate
	}
	if *noOpen {
		cfg.Server.NoOpen = true
	}
	if *verbose {
		cfg.Server.Verbose = true
	}
	cfg.Normalize()
	listenPort := cfg.Server.Port
	if explicitPort && *port == 0 {
		listenPort = 0
	}

	stateDir := platform.DefaultStateDir(cfgPath)
	ffmpeg.SetOverridePath(*ffmpegPath)
	var exeDir string
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	}
	ffmpeg.SetSearchDirs(filepath.Join(stateDir, "bin"), exeDir)

	if *probeHW {
		runProbe()
		return
	}

	sitesDir := config.SitesDir(stateDir)
	store, err := profile.NewStore(sitesDir)
	if err != nil {
		fatalStartup(pauseOnWindows, "加载站点目录失败: %v", err)
	}

	client, err := transport.New(transport.DefaultTimeout)
	if err != nil {
		fatalStartup(pauseOnWindows, "初始化传输层失败: %v", err)
	}
	if strings.TrimSpace(cfg.Download.Proxy) != "" {
		if err := client.SetProxy(cfg.Download.Proxy); err != nil {
			log.Printf("警告：设置下载代理失败: %v", err)
		}
	}
	client.SetRateLimit(cfg.Download.SpeedLimitBytesPerSec())

	diagLog := diag.New(filepath.Join(stateDir, "client-diag.jsonl"), int64(cfg.Diag.MaxBytes))

	var core *app.App
	tasks := task.New(func() int {
		if core != nil {
			return core.MaxTasks()
		}
		return cfg.Download.MaxTasks
	})
	tasks.SetRunner(app.TaskRunner(client, tasks, func() string {
		if core != nil {
			return core.OutDirAbs()
		}
		return cfg.OutDirAbs()
	}))
	if err := tasks.StartPersister(filepath.Join(stateDir, "tasks.json")); err != nil {
		log.Printf("加载任务失败: %v", err)
	}

	// TCP 通道口令策略：Unix socket 走宿主网关鉴权始终免口令；
	// TCP 通道按 --no-auth > --token > config.yaml server.token > 非回环随机口令（可用 --no-random-token 关闭）决定。
	tokenValue := resolveTCPToken(*noAuth, *noRandomToken, *token, cfg.Server.Token, cfg.Server.Host, *noPort)

	if !cfg.Server.NoOpen && cfg.Server.Socket == "" {
		cfg.Download.OutDir = config.ExpandPath(cfg.Download.OutDir)
	}

	core = app.New(app.Options{
		Config:     cfg,
		ConfigPath: cfgPath,
		StateDir:   stateDir,
		SitesDir:   sitesDir,
		Sites:      store,
		Client:     client,
		Tasks:      tasks,
		Diag:       diagLog,
		TokenSet:   tokenValue != "",
		Started:    time.Now(),
	})
	tasks.SetRunner(core.TaskRunner())

	apiSrv := httpapi.New(httpapi.Options{
		App:        core,
		BasePath:   cfg.Server.BasePath,
		Token:      tokenValue,
		Verbose:    cfg.Server.Verbose,
		HostScript: *hostScript,
	})

	var servers []*http.Server
	var socketPath string

	if cfg.Server.Socket != "" {
		ln, err := listenUnix(cfg.Server.Socket, socketMode)
		if err != nil {
			fatalStartup(pauseOnWindows, "监听 Unix socket 失败: %v", err)
		}
		socketPath = cfg.Server.Socket
		// Unix socket 通道由反向代理 / 宿主网关负责鉴权，应用层免口令。
		srv := newHTTPServer(apiSrv.HandlerWithChannel(false, httpapi.ChannelGateway))
		servers = append(servers, srv)
		go func() {
			if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
				log.Printf("socket 服务退出: %v", err)
			}
		}()
	}

	tcpListening := false
	if !*noPort {
		addr := net.JoinHostPort(cfg.Server.Host, strconv.Itoa(listenPort))
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			if socketPath != "" {
				log.Printf("警告：监听 TCP %s 失败（%v），仅保留 Unix socket 通道", addr, err)
			} else {
				fatalStartup(pauseOnWindows, "监听 %s 失败: %v", addr, err)
			}
		} else {
			if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
				cfg.Server.Port = tcpAddr.Port
			}
			tcpListening = true
			core.SetLANURLs(lanURLs(cfg.Server.Host, cfg.Server.Port, lanIPs()))
			fmt.Printf("PAPAYA_DOWN_ADDR=%s\n", strings.TrimSuffix(localURL(cfg, ""), "/"))
			srv := newHTTPServer(apiSrv.HandlerWithChannel(tokenValue != "", httpapi.ChannelDirect))
			servers = append(servers, srv)
			go func() {
				if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
					log.Printf("TCP 服务退出: %v", err)
				}
			}()
		}
	}

	if len(servers) == 0 {
		fatalStartup(pauseOnWindows, "没有可用的监听方式：请给 --port 或 --socket")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	core.Start(ctx)
	printBanner(cfg, cfgPath, store, tokenValue, socketPath, tcpListening)

	if !cfg.Server.NoOpen && tcpListening && cfg.Server.Socket == "" {
		openURL := localURL(cfg, tokenValue)
		go func() {
			time.Sleep(600 * time.Millisecond)
			_ = platform.OpenBrowser(openURL)
		}()
	}

	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var shutWG sync.WaitGroup
	for _, srv := range servers {
		shutWG.Add(1)
		go func(s *http.Server) {
			defer shutWG.Done()
			if err := s.Shutdown(shutdownCtx); err != nil {
				_ = s.Close()
			}
		}(srv)
	}
	shutWG.Wait()
	tasks.Stop()
	core.Close()
	fmt.Println("已退出")
}

func resolveTCPToken(noAuth, noRandom bool, flagToken, cfgToken, host string, noPort bool) string {
	if noPort || noAuth {
		return ""
	}
	if v := strings.TrimSpace(flagToken); v != "" {
		return v
	}
	if v := strings.TrimSpace(cfgToken); v != "" {
		return v
	}
	if !noRandom && !isLoopback(host) {
		return randomToken()
	}
	return ""
}

func newHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

const defaultSocketMode os.FileMode = 0o600

func parseSocketMode(raw string) (os.FileMode, error) {
	s := strings.TrimSpace(raw)
	if len(s) < 3 || len(s) > 4 {
		return 0, fmt.Errorf("权限模式 %q 必须是 3~4 位八进制数（0000~0777）", raw)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '7' {
			return 0, fmt.Errorf("权限模式 %q 包含非法八进制字符", raw)
		}
	}
	v, err := strconv.ParseUint(s, 8, 16)
	if err != nil || v > 0o777 {
		return 0, fmt.Errorf("权限模式 %q 超出 0000~0777 范围", raw)
	}
	return os.FileMode(v), nil
}

func resolveSocketMode(flagValue string, explicitFlag bool) (os.FileMode, error) {
	if !explicitFlag {
		if envMode := strings.TrimSpace(os.Getenv("PAPAYA_DOWN_SOCKET_MODE")); envMode != "" {
			return parseSocketMode(envMode)
		}
		if strings.TrimSpace(flagValue) == "" {
			return defaultSocketMode, nil
		}
	}
	return parseSocketMode(flagValue)
}

func listenUnix(path string, mode os.FileMode) (net.Listener, error) {
	if mode&^os.FileMode(0o777) != 0 {
		return nil, fmt.Errorf("非法 Unix socket 权限模式: %#o", mode)
	}
	path = config.ExpandPath(path)
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("路径已存在且不是 Unix socket: %s", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, mode); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func printBanner(cfg *config.Config, cfgPath string, store *profile.Store, token, socketPath string, tcpListening bool) {
	cat := store.Catalog()
	info := buildinfo.Get()
	fmt.Printf("papaya-down %s (%s)\n", info.Version, info.Commit)
	if socketPath != "" {
		fmt.Printf("  Unix socket  %s  (前缀 %s，免口令)\n", socketPath, orSlash(cfg.Server.BasePath))
	}
	if tcpListening {
		var bannerToken string
		if st, err := os.Stdout.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			bannerToken = token
		}
		fmt.Printf("  本地地址     %s\n", localURL(cfg, bannerToken))
		if !isLoopback(cfg.Server.Host) {
			for _, ip := range lanIPs() {
				fmt.Printf("  局域网       http://%s:%d/%s\n", ip, cfg.Server.Port, tokenQuery(bannerToken))
			}
		}
	}
	fmt.Printf("  配置         %s\n", cfgPath)
	fmt.Printf("  下载目录     %s\n", cfg.OutDirAbs())
	fmt.Printf("  站点目录     %s（%d 个站点）\n", store.Dir(), len(cat.Sites))
	if p, ok := ffmpeg.Path(); ok {
		fmt.Printf("  ffmpeg       %s\n", p)
	} else {
		fmt.Printf("  ffmpeg       未找到（将保留 .ts）\n")
	}
	fmt.Printf("  并发         %d 线程 / %d 任务 / %s\n", cfg.Download.Jobs, cfg.Download.MaxTasks, cfg.Download.Quality)
}

func localURL(cfg *config.Config, token string) string {
	host := cfg.Server.Host
	if host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(cfg.Server.Port)) + "/" + tokenQuery(token)
}

func tokenQuery(token string) string {
	if token == "" {
		return ""
	}
	return "?token=" + url.QueryEscape(token)
}

func orSlash(base string) string {
	if base == "" {
		return "/"
	}
	if !strings.HasSuffix(base, "/") {
		return base + "/"
	}
	return base
}

func isLoopback(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func randomToken() string {
	var b [9]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

type ifaceIP struct {
	ifaceName string
	ip        net.IP
}

func isVirtualIface(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, prefix := range []string{"docker", "br-", "veth", "virbr", "cni", "flannel", "kube", "podman"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func lanIPPriority(ip net.IP) int {
	v4 := ip.To4()
	if v4 == nil {
		return 4
	}
	switch {
	case v4[0] == 192 && v4[1] == 168:
		return 0
	case v4[0] == 10:
		return 1
	case v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31:
		return 2
	default:
		return 3
	}
}

func filterAndSortLANIPs(entries []ifaceIP) []string {
	type item struct {
		addr     string
		priority int
	}
	seen := make(map[string]struct{}, len(entries))
	items := make([]item, 0, len(entries))
	for _, e := range entries {
		if isVirtualIface(e.ifaceName) {
			continue
		}
		if e.ip == nil || e.ip.IsLoopback() || e.ip.IsLinkLocalUnicast() {
			continue
		}
		v4 := e.ip.To4()
		if v4 == nil {
			continue
		}
		s := v4.String()
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		items = append(items, item{addr: s, priority: lanIPPriority(v4)})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].priority != items[j].priority {
			return items[i].priority < items[j].priority
		}
		return items[i].addr < items[j].addr
	})
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.addr
	}
	return out
}

func lanURLs(host string, port int, ips []string) []string {
	if port <= 0 || isLoopback(host) || len(ips) == 0 {
		return nil
	}
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, "http://"+net.JoinHostPort(ip, strconv.Itoa(port))+"/")
	}
	return out
}

func lanIPs() []string {
	var entries []ifaceIP
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			entries = append(entries, ifaceIP{ifaceName: iface.Name, ip: ip})
		}
	}
	return filterAndSortLANIPs(entries)
}

func runProbe() {
	p, ok := ffmpeg.Path()
	if !ok {
		fmt.Println("ffmpeg: 未找到")
		return
	}
	fmt.Printf("ffmpeg: %s\n", p)
	results := ffmpeg.ProbeAll(context.Background(), 3.0)
	for _, m := range ffmpeg.Modes {
		if m.ID == ffmpeg.ModeOff {
			continue
		}
		r := results[m.ID]
		if r.OK {
			fmt.Printf("  %-10s 可用   %.1f fps  %.2fx 实时\n", m.ID, r.FPS, r.Speed)
		} else {
			fmt.Printf("  %-10s 不可用 %s\n", m.ID, r.Error)
		}
	}
}
