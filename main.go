package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"server-manager/internal/config"
	"server-manager/internal/web"
)

// main 启动基于 Web 的 SSH 工具服务。
func main() {
	addr := flag.String("addr", ":8080", "HTTP 监听地址，例如 :8080 或 127.0.0.1:8080")
	dataDir := flag.String("data", "./data", "数据目录，保存 config.json 与 secret.key")
	flag.Parse()

	log.SetFlags(log.LstdFlags)
	log.SetPrefix("[SSH 控制台] ")

	store, err := config.Open(*dataDir)
	if err != nil {
		log.Fatalf("初始化配置存储失败：%v", err)
	}
	handler, err := web.New(store)
	if err != nil {
		log.Fatalf("初始化 Web 服务失败：%v", err)
	}

	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           handler.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	url := startupURL(*addr)
	errCh := make(chan error, 1)
	go func() {
		log.Printf("配置文件：%s", store.ConfigPath())
		if store.Initialized() {
			projects := store.ListProjects()
			users := store.ListUsers()
			totalServers := 0
			for _, project := range projects {
				totalServers += len(project.Servers)
			}
			log.Printf("已加载 %d 个项目，成员 %d 人，服务器 %d 台", len(projects), len(users), totalServers)
			log.Printf("服务已启动，请访问：%s", url)
		} else {
			log.Printf("尚未初始化系统，请访问 %s/setup 完成初始化", url)
		}
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Printf("收到退出信号，正在关闭服务…")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("关闭服务时出错：%v", err)
		}
		_ = httpServer.Close()
		log.Printf("服务已退出")
	case err := <-errCh:
		log.Fatalf("服务运行失败：%v", err)
	}
}

// startupURL 将监听地址转换为可直接访问的地址。
func startupURL(addr string) string {
	switch {
	case strings.HasPrefix(addr, ":"):
		return "http://localhost" + addr
	case strings.HasPrefix(addr, "0.0.0.0:"):
		return "http://localhost:" + strings.TrimPrefix(addr, "0.0.0.0:")
	default:
		return "http://" + addr
	}
}
