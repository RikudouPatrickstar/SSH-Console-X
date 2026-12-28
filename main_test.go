package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveLogDir(t *testing.T) {
	cases := []struct {
		name       string
		dataDir    string
		configured string
		want       string
	}{
		{"默认数据目录与默认日志目录同级", "./data", "logs", "logs"},
		{"绝对数据目录的日志目录同级", "/opt/sm/data", "logs", "/opt/sm/logs"},
		{"数据目录带结尾斜杠", "./data/", "logs", "logs"},
		{"自定义相对日志目录", "/opt/sm/data", "custom-logs", "/opt/sm/custom-logs"},
		{"绝对日志目录保持不变", "/opt/sm/data", "/var/log/ssh-console-x", "/var/log/ssh-console-x"},
		{"空配置使用默认日志目录", "/opt/sm/data", "  ", "/opt/sm/logs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveLogDir(tc.dataDir, tc.configured); got != tc.want {
				t.Fatalf("resolveLogDir(%q, %q) = %q，期望 %q", tc.dataDir, tc.configured, got, tc.want)
			}
		})
	}
	// 相对数据目录解析结果与数据目录处于同一级
	parent := filepath.Dir(filepath.Clean("./data"))
	if got := resolveLogDir("./data", "logs"); filepath.Dir(got) != parent {
		t.Fatalf("日志目录 %q 应与数据目录 %q 同级（上级目录 %q）", got, "./data", parent)
	}
}

func TestResolveListenAddr(t *testing.T) {
	cases := []struct {
		name     string
		override string
		port     int
		want     string
	}{
		{"未指定时使用配置端口", "", 9090, ":9090"},
		{"空白覆盖值也使用配置端口", "  ", 2333, ":2333"},
		{"命令行地址覆盖配置端口", "127.0.0.1:9000", 9090, "127.0.0.1:9000"},
		{"覆盖值去除首尾空白", " :7000 ", 9090, ":7000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveListenAddr(tc.override, tc.port); got != tc.want {
				t.Fatalf("resolveListenAddr(%q, %d) = %q，期望 %q", tc.override, tc.port, got, tc.want)
			}
		})
	}
}

func TestStartupAccess(t *testing.T) {
	cases := []struct {
		name           string
		addr           string
		wantURL        string
		wantListenPort string
	}{
		{"仅端口时只返回监听端口", ":2335", "", "2335"},
		{"IPv4 通配地址只返回监听端口", "0.0.0.0:2335", "", "2335"},
		{"IPv6 通配地址只返回监听端口", "[::]:2335", "", "2335"},
		{"展开的 IPv6 通配地址只返回监听端口", "[0:0:0:0:0:0:0:0]:2335", "", "2335"},
		{"显式 IPv4 地址返回完整 URL", "127.0.0.1:2335", "http://127.0.0.1:2335", "2335"},
		{"显式局域网地址返回完整 URL", "192.168.1.23:2335", "http://192.168.1.23:2335", "2335"},
		{"显式 IPv6 回环地址返回完整 URL", "[::1]:2335", "http://[::1]:2335", "2335"},
		{"显式主机名返回完整 URL", "localhost:2335", "http://localhost:2335", "2335"},
		{"裸 IPv6 回环地址补方括号", "::1", "http://[::1]", ""},
		{"展开的裸 IPv6 地址规范化并补方括号", "0:0:0:0:0:0:0:1", "http://[::1]", ""},
		{"裸 IPv4-mapped IPv6 地址按 IPv4 输出", "::ffff:127.0.0.1", "http://127.0.0.1", ""},
		{"裸十六进制 IPv4-mapped IPv6 地址按 IPv4 输出", "::ffff:7f00:1", "http://127.0.0.1", ""},
		{"带端口的 IPv4-mapped IPv6 地址按 IPv4 输出", "[::ffff:127.0.0.1]:2335", "http://127.0.0.1:2335", "2335"},
		{"带端口的十六进制 IPv4-mapped IPv6 地址按 IPv4 输出", "[::ffff:7f00:1]:2335", "http://127.0.0.1:2335", "2335"},
		{"裸 IPv6 带 zone 地址补方括号并转义 zone", "fe80::1%eth0", "http://[fe80::1%25eth0]", ""},
		{"带端口的 IPv6 带 zone 地址转义 zone", "[fe80::1%eth0]:2335", "http://[fe80::1%25eth0]:2335", "2335"},
		{"裸 IPv4 地址生成访问地址", "127.0.0.1", "http://127.0.0.1", ""},
		{"非法地址不生成访问地址", "not a valid address", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotURL, gotPort := startupAccess(tc.addr)
			if gotURL != tc.wantURL || gotPort != tc.wantListenPort {
				t.Fatalf("startupAccess(%q) = (%q, %q)，期望 (%q, %q)", tc.addr, gotURL, gotPort, tc.wantURL, tc.wantListenPort)
			}
		})
	}
}

func TestListenerPortFallback(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("获取测试监听器失败：%v", err)
	}
	defer listener.Close()
	want := fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port)
	if got := listenerPort(listener); got != want {
		t.Fatalf("listenerPort = %q，期望 %q", got, want)
	}
	if got := listenerPort(nil); got != "" {
		t.Fatalf("空监听器端口应为空，实际 %q", got)
	}
}

func TestBindFirstRunPortSkipsOccupiedPort(t *testing.T) {
	probe, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatalf("获取测试端口失败：%v", err)
	}
	occupiedPort := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	occupied, err := net.Listen("tcp", fmt.Sprintf(":%d", occupiedPort))
	if err != nil {
		t.Skipf("测试端口已被占用，跳过：%v", err)
	}
	defer occupied.Close()

	listener, addr, chosenPort, err := bindFirstRunPort(occupiedPort)
	if err != nil {
		t.Fatalf("首次启动选择端口失败：%v", err)
	}
	defer listener.Close()
	if chosenPort == occupiedPort || addr != fmt.Sprintf(":%d", chosenPort) {
		t.Fatalf("应跳过被占用端口 %d，实际监听 %s", occupiedPort, addr)
	}
}

func TestDefaultDataDirBesideExecutable(t *testing.T) {
	got := defaultDataDir()
	if !filepath.IsAbs(got) || filepath.Base(got) != "data" {
		t.Fatalf("默认数据目录应为可执行文件同级的绝对 data 路径，实际 %q", got)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("获取测试可执行文件路径失败：%v", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(exe); resolveErr == nil {
		exe = resolved
	}
	want := filepath.Join(filepath.Dir(exe), "data")
	if got != want {
		t.Fatalf("默认数据目录 = %q，期望 %q", got, want)
	}
}
