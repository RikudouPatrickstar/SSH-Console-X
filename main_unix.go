//go:build unix

package main

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"ssh-console-x/internal/config"
	"ssh-console-x/internal/control"
)

// startControlListener 在 Unix 平台启动数据目录下的本地控制 Socket。
func startControlListener(dataDir string, reload func() (*config.ReloadResult, error)) (io.Closer, error) {
	return control.NewServer(filepath.Join(dataDir, "control.sock"), reload)
}

// notifyReloadSignal 注册 SIGHUP 监听，返回接收重载信号的通道。
func notifyReloadSignal() <-chan os.Signal {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP)
	return ch
}

// runReloadClient 连接控制 Socket 并同步输出中文重载结果，返回进程退出码。
func runReloadClient(dataDir string) int {
	socketPath := filepath.Join(dataDir, "control.sock")
	ok, message, err := control.Reload(socketPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "连接控制 Socket 失败（%s）：%v。请确认服务已启动，并检查 -data 是否与服务使用的数据目录一致。\n", socketPath, err)
		return 1
	}
	if !ok {
		fmt.Fprintln(os.Stderr, message)
		return 1
	}
	fmt.Println(message)
	return 0
}
