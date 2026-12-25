//go:build windows

package main

import (
	"fmt"
	"io"
	"os"

	"ssh-console-x/internal/config"
)

// noopCloser 是 Windows 平台控制通道占位实现，不创建 Socket。
type noopCloser struct{}

func (noopCloser) Close() error { return nil }

// startControlListener 在 Windows 平台不创建控制 Socket，保留接口用于跨平台编译。
func startControlListener(string, func() (*config.ReloadResult, error)) (io.Closer, error) {
	return noopCloser{}, nil
}

// notifyReloadSignal 在 Windows 平台不处理 SIGHUP，返回 nil 通道。
func notifyReloadSignal() <-chan os.Signal {
	return nil
}

// runReloadClient 在 Windows 平台提示不支持热加载并以非 0 退出码结束。
func runReloadClient(string) int {
	fmt.Fprintln(os.Stderr, "Windows 平台不支持配置热加载，修改配置或数据后请重启服务生效。")
	return 1
}
