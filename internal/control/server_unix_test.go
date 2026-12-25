//go:build unix

package control

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ssh-console-x/internal/config"
)

func TestControlServerReloadAndPermissions(t *testing.T) {
	dir := t.TempDir()
	socketPath := filepath.Join(dir, "control.sock")
	reloadErr := error(nil)
	server, err := NewServer(socketPath, func() (*config.ReloadResult, error) {
		if reloadErr != nil {
			return nil, reloadErr
		}
		return &config.ReloadResult{
			AppliedFiles:    []string{"config.yaml"},
			Users:           2,
			Projects:        1,
			Servers:         3,
			RestartRequired: []string{"server.port"},
		}, nil
	})
	if err != nil {
		t.Fatalf("启动控制服务失败：%v", err)
	}
	defer server.Close()

	info, err := os.Lstat(socketPath)
	if err != nil {
		t.Fatalf("读取控制 Socket 失败：%v", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("控制 Socket 应为 Unix Socket，实际模式：%v", info.Mode())
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("控制 Socket 权限应为 0600，实际：%o", info.Mode().Perm())
	}

	ok, message, err := Reload(socketPath)
	if err != nil {
		t.Fatalf("调用重载失败：%v", err)
	}
	if !ok || !strings.Contains(message, "config.yaml") || !strings.Contains(message, "server.port") {
		t.Fatalf("重载成功响应不正确：ok=%v message=%s", ok, message)
	}

	reloadErr = errors.New("配置校验失败：端口不合法")
	ok, message, err = Reload(socketPath)
	if err != nil {
		t.Fatalf("调用失败重载失败：%v", err)
	}
	if ok || !strings.Contains(message, "端口不合法") {
		t.Fatalf("失败响应应原样返回中文原因：ok=%v message=%s", ok, message)
	}
}

func TestControlServerSerializesConcurrentReloads(t *testing.T) {
	dir := t.TempDir()
	socketPath := filepath.Join(dir, "control.sock")
	var active int32
	var maxActive int32
	server, err := NewServer(socketPath, func() (*config.ReloadResult, error) {
		current := atomic.AddInt32(&active, 1)
		for {
			seen := atomic.LoadInt32(&maxActive)
			if current <= seen || atomic.CompareAndSwapInt32(&maxActive, seen, current) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		atomic.AddInt32(&active, -1)
		return &config.ReloadResult{AppliedFiles: []string{"data.yaml"}}, nil
	})
	if err != nil {
		t.Fatalf("启动控制服务失败：%v", err)
	}
	defer server.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, _, err := Reload(socketPath)
			if err != nil {
				errs <- err
				return
			}
			if !ok {
				errs <- errors.New("重载响应失败")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("并发重载出现错误：%v", err)
	}
	if got := atomic.LoadInt32(&maxActive); got != 1 {
		t.Fatalf("服务端应串行处理并发重载，最大并发数 = %d", got)
	}
}

func TestControlServerCleansStaleSocketAndRejectsActiveListener(t *testing.T) {
	dir := t.TempDir()
	socketPath := filepath.Join(dir, "control.sock")
	stale, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("创建残留 Socket 失败：%v", err)
	}
	if unixListener, ok := stale.(*net.UnixListener); ok {
		unixListener.SetUnlinkOnClose(false)
	}
	_ = stale.Close()
	if _, err := os.Lstat(socketPath); err != nil {
		t.Fatalf("应留下残留 Socket 文件：%v", err)
	}

	server, err := NewServer(socketPath, func() (*config.ReloadResult, error) {
		return &config.ReloadResult{AppliedFiles: []string{"config.yaml"}}, nil
	})
	if err != nil {
		t.Fatalf("清理残留 Socket 后应能启动：%v", err)
	}
	defer server.Close()

	if _, err := NewServer(socketPath, func() (*config.ReloadResult, error) {
		return &config.ReloadResult{}, nil
	}); err == nil || !strings.Contains(err.Error(), "已被其他进程监听") {
		t.Fatalf("已有活跃监听时应拒绝并保留 Socket，实际：%v", err)
	}
	if ok, _, err := Reload(socketPath); err != nil || !ok {
		t.Fatalf("原控制服务仍应可用：ok=%v err=%v", ok, err)
	}
}

func TestControlServerCloseOnlyRemovesOwnSocket(t *testing.T) {
	dir := t.TempDir()
	socketPath := filepath.Join(dir, "control.sock")
	server, err := NewServer(socketPath, func() (*config.ReloadResult, error) {
		return &config.ReloadResult{}, nil
	})
	if err != nil {
		t.Fatalf("启动控制服务失败：%v", err)
	}
	// 模拟 Socket 路径被替换为其他文件，退出时不能误删不属于本进程创建的路径。
	if err := os.Remove(socketPath); err != nil {
		t.Fatalf("删除 Socket 路径失败：%v", err)
	}
	if err := os.WriteFile(socketPath, []byte("replacement"), 0o600); err != nil {
		t.Fatalf("写入替换文件失败：%v", err)
	}
	if err := server.Close(); err != nil {
		t.Fatalf("关闭控制服务失败：%v", err)
	}
	if got, err := os.ReadFile(socketPath); err != nil || string(got) != "replacement" {
		t.Fatalf("退出时不应删除非本进程创建的路径：content=%q err=%v", string(got), err)
	}
}
