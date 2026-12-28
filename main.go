package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"ssh-console-x/internal/config"
	"ssh-console-x/internal/logging"
	"ssh-console-x/internal/web"
)

// main 启动基于 Web 的 SSH 工具服务。
func main() {
	addr := flag.String("addr", "", "HTTP 监听地址，留空时使用 config.yaml 中的 server.port，例如 -addr 127.0.0.1:2333")
	dataDir := flag.String("data", defaultDataDir(), "数据目录，默认位于可执行文件同级 data 目录，日志默认保存在其同级 logs 目录")
	reload := flag.Bool("reload", false, "通过数据目录中的 control.sock 触发配置热加载（仅 Unix 平台支持，与 -addr 互斥）")
	flag.Parse()

	log.SetFlags(log.LstdFlags)
	log.SetPrefix("- ")

	if *reload {
		// -reload 只连接控制 Socket，不初始化数据目录，也不启动 HTTP 服务。
		if strings.TrimSpace(*addr) != "" {
			fmt.Fprintln(os.Stderr, "-reload 与 -addr 不能同时使用")
			os.Exit(2)
		}
		os.Exit(runReloadClient(*dataDir))
	}

	store, err := config.Open(*dataDir)
	if err != nil {
		log.Fatalf("初始化配置存储失败：%v", err)
	}
	// 按配置文件中的日志设置启用本地持久化：日志同时输出到控制台与日志目录。
	logCfg := store.LogConfig()
	logDir := resolveLogDir(store.DataDir(), logCfg.Dir)
	logWriter, err := logging.New(logDir, logCfg.RetentionDays)
	if err != nil {
		log.Fatalf("初始化日志存储失败：%v", err)
	}
	log.SetOutput(io.MultiWriter(os.Stderr, logWriter))

	// 先完成端口绑定再输出启动信息；首次生成配置且端口被占用时自动选择后续可用端口。
	overrideAddr := strings.TrimSpace(*addr)
	listenAddr := ""
	chosenPort := store.ServerConfig().Port
	var listener net.Listener
	var listenErr error
	if overrideAddr == "" && !store.ConfigExistedAtOpen() {
		listener, listenAddr, chosenPort, listenErr = bindFirstRunPort(store.ServerConfig().Port)
	} else {
		listenAddr = resolveListenAddr(overrideAddr, store.ServerConfig().Port)
		listener, listenErr = net.Listen("tcp", listenAddr)
	}
	if listenErr != nil {
		candidatePort := store.ServerConfig().Port
		if overrideAddr == "" {
			log.Printf("端口 %d 已被占用或无法监听，请修改 %s 的 server.port 或使用 -addr 指定其他地址：%v", candidatePort, store.ConfigPath(), listenErr)
		} else {
			log.Printf("无法监听 %s：%v", listenAddr, listenErr)
		}
		_ = logWriter.Close()
		os.Exit(1)
	}

	handler, err := web.New(store)
	if err != nil {
		_ = listener.Close()
		_ = logWriter.Close()
		log.Fatalf("初始化 Web 服务失败：%v", err)
	}
	defer handler.Close()

	if overrideAddr == "" && !store.ConfigExistedAtOpen() {
		if err := store.SetServerPort(chosenPort); err != nil {
			_ = listener.Close()
			_ = logWriter.Close()
			log.Printf("保存首次启动端口失败：%v", err)
			os.Exit(1)
		}
	}

	reloadFn := func() (*config.ReloadResult, error) {
		result, err := store.Reload()
		if err != nil {
			log.Printf("配置热加载失败：%v", err)
			return nil, err
		}
		log.Printf("配置热加载成功：%s", result.Summary())
		return result, nil
	}
	controlServer, err := startControlListener(store.DataDir(), reloadFn)
	if err != nil {
		_ = listener.Close()
		handler.Close()
		_ = logWriter.Close()
		log.Printf("初始化控制通道失败：%v", err)
		os.Exit(1)
	}

	httpServer := &http.Server{
		Addr:              listenAddr,
		Handler:           handler.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	sighupCh := notifyReloadSignal()

	accessURL, listenPort := startupAccess(listenAddr)
	if listenPort == "" {
		// 无法从展示监听地址解析出端口时，回退为监听器实际绑定的端口，避免日志打印空端口。
		listenPort = listenerPort(listener)
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("配置文件：%s", store.ConfigPath())
		log.Printf("业务数据文件：%s", store.DataPath())
		log.Printf("当前日志文件：%s（按天生成，保留最近 %d 天）", logWriter.FilePath(), logCfg.RetentionDays)
		if store.Initialized() {
			projects := store.ListProjects()
			users := store.ListUsers()
			totalServers := 0
			for _, project := range projects {
				totalServers += len(project.Servers)
			}
			log.Printf("已加载 %d 个项目，成员 %d 人，服务器 %d 台", len(projects), len(users), totalServers)
			if accessURL != "" {
				log.Printf("服务已启动，请访问：%s", accessURL)
			} else {
				log.Printf("服务已启动，监听端口：%s", listenPort)
			}
		} else {
			if accessURL != "" {
				log.Printf("尚未初始化系统，请访问 %s/setup 完成初始化", accessURL)
			} else {
				log.Printf("尚未初始化系统，请访问 /setup 完成初始化，监听端口：%s", listenPort)
			}
			if token := handler.SetupToken(); token != "" {
				log.Printf("初始化令牌：%s（请在初始化页面填写，系统初始化完成后自动失效）", token)
			}
		}
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	for {
		select {
		case <-ctx.Done():
			log.Printf("收到退出信号，正在关闭服务…")
			if err := controlServer.Close(); err != nil {
				log.Printf("关闭控制通道失败：%v", err)
			}
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := httpServer.Shutdown(shutdownCtx); err != nil {
				log.Printf("关闭服务时出错：%v", err)
			}
			_ = httpServer.Close()
			// 主动断开活跃终端并等待其收尾，再关闭日志文件，确保终端结束日志可以写入。
			handler.Close()
			log.Printf("服务已退出")
			if err := logWriter.Close(); err != nil {
				fmt.Fprintf(os.Stderr, "关闭日志文件失败：%v\n", err)
			}
			return
		case <-sighupCh:
			// SIGHUP 触发与 -reload 相同的重载流程，结果写入日志且不退出服务。
			_, _ = reloadFn()
		case err := <-errCh:
			log.Printf("服务运行失败：%v", err)
			if closeErr := controlServer.Close(); closeErr != nil {
				log.Printf("关闭控制通道失败：%v", closeErr)
			}
			handler.Close()
			_ = logWriter.Close()
			os.Exit(1)
		}
	}
}

// defaultDataDir 返回可执行文件同级的 data 目录，避免从其他工作目录启动时把数据和日志生成到当前目录。
func defaultDataDir() string {
	executable, err := os.Executable()
	if err != nil {
		return "./data"
	}
	if resolved, resolveErr := filepath.EvalSymlinks(executable); resolveErr == nil {
		executable = resolved
	}
	return filepath.Join(filepath.Dir(executable), "data")
}

// firstRunPortAttempts 是首次启动端口被占用时依次尝试的端口数量。
const firstRunPortAttempts = 10

// bindFirstRunPort 在首次启动时从配置端口开始尝试绑定，全部占用后由系统分配可用端口。
// 返回实际监听器、用于展示的监听地址和最终端口号。
func bindFirstRunPort(startPort int) (net.Listener, string, int, error) {
	for offset := 0; offset < firstRunPortAttempts; offset++ {
		port := startPort + offset
		if port > 65535 {
			break
		}
		addr := fmt.Sprintf(":%d", port)
		listener, err := net.Listen("tcp", addr)
		if err == nil {
			return listener, addr, port, nil
		}
	}
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		return nil, "", 0, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	return listener, fmt.Sprintf(":%d", port), port, nil
}

// resolveListenAddr 解析 HTTP 监听地址：优先使用命令行 -addr 覆盖值，
// 未指定时使用配置文件中的 server.port 监听全部网卡的对应端口。
func resolveListenAddr(override string, port int) string {
	if addr := strings.TrimSpace(override); addr != "" {
		return addr
	}
	return fmt.Sprintf(":%d", port)
}

// resolveLogDir 解析日志目录：绝对路径直接使用；相对路径基于数据目录的上一级目录解析，
// 使默认日志目录 logs 与数据目录 data 保持同级。
func resolveLogDir(dataDir, configured string) string {
	dir := strings.TrimSpace(configured)
	if dir == "" {
		dir = config.DefaultLogDir
	}
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	parent := filepath.Dir(filepath.Clean(dataDir))
	return filepath.Join(parent, dir)
}

// normalizeAccessHost 解析主机地址并归一化 IPv4-mapped IPv6 为 IPv4。
// 支持带 zone 的 IPv6 地址，无法解析时返回 false。
func normalizeAccessHost(host string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	return ip, true
}

// buildAccessURL 根据规范化主机与端口拼接访问 URL。
// IPv4 与主机名不加方括号，IPv6 使用方括号，带 zone 的主机由 url.URL 转义百分号。
func buildAccessURL(host, port string) string {
	hostPart := host
	if port != "" {
		hostPart = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		hostPart = "[" + host + "]"
	}
	return (&url.URL{Scheme: "http", Host: hostPart}).String()
}

// startupAccess 解析启动日志使用的访问地址与监听端口。
// 显式绑定主机时返回可直接访问的 URL；监听通配地址时不生成 URL，仅返回端口供日志提示。
// 无法识别的输入不生成 URL 也不返回端口，由调用方回退为监听器实际绑定的端口。
func startupAccess(addr string) (accessURL, port string) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		// 无法按 host:port 拆分时，只识别合法的裸 IP 地址生成访问地址：
		// IPv4 与 IPv4-mapped IPv6 按 IPv4 输出，其余 IPv6 补方括号，避免拼出非法 URL。
		if ip, ok := normalizeAccessHost(addr); ok {
			return buildAccessURL(ip.String(), ""), ""
		}
		return "", ""
	}
	if host == "" {
		return "", port
	}
	if ip, ok := normalizeAccessHost(host); ok {
		if ip.IsUnspecified() {
			return "", port
		}
		return buildAccessURL(ip.String(), port), port
	}
	return buildAccessURL(host, port), port
}

// listenerPort 返回监听器实际绑定的端口号，供启动日志在地址解析失败时兜底展示。
func listenerPort(listener net.Listener) string {
	if listener == nil {
		return ""
	}
	if tcpAddr, ok := listener.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 {
		return strconv.Itoa(tcpAddr.Port)
	}
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return ""
	}
	return port
}
