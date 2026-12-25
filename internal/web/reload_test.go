package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReloadRefreshesTrustedProxiesAndLoginLimiter(t *testing.T) {
	store, _, _, _ := newTestStore(t, false)
	server, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer server.Close()

	// 先在旧限流器上触发锁定，热加载后应使用全新限流器，旧锁定记录不再保留。
	oldLimiter := server.currentLoginLimiter()
	locked := false
	for i := 0; i < 30 && !locked; i++ {
		locked, _ = oldLimiter.RecordFailure("198.51.100.1", "admin")
	}
	if !locked {
		t.Fatal("旧限流器应能触发锁定")
	}
	if ok, _ := oldLimiter.Allow("198.51.100.1", "admin"); ok {
		t.Fatal("旧限流器锁定后不应允许继续尝试")
	}

	configPath := filepath.Join(store.DataDir(), "config.yaml")
	configNew := []byte(`server:
  trusted_proxies: ["127.0.0.1", "::1"]
  auth:
    login_max_attempts: 1
    login_max_ip_attempts: 1
terminal:
  max_tabs: 5
  max_upload_size_mb: 64
project_exchange:
  max_package_mb: 8
`)
	if err := os.WriteFile(configPath+".new", configNew, 0o600); err != nil {
		t.Fatalf("写入 config.yaml.new 失败：%v", err)
	}
	result, err := store.Reload()
	if err != nil {
		t.Fatalf("配置热加载失败：%v", err)
	}
	if len(result.RestartRequired) != 0 {
		t.Fatalf("未修改需重启项时不应列出重启项：%v", result.RestartRequired)
	}

	if got := server.currentTrustedProxies(); len(got) != 2 || got[0].String() != "127.0.0.1/32" || got[1].String() != "::1/128" {
		t.Fatalf("可信代理未刷新：%v", got)
	}
	newLimiter := server.currentLoginLimiter()
	if newLimiter == oldLimiter {
		t.Fatal("热加载应重建新的登录限流器")
	}
	if ok, _ := newLimiter.Allow("198.51.100.1", "admin"); !ok {
		t.Fatal("重建后的限流器不应保留旧锁定记录")
	}
	if locked, _ := newLimiter.RecordFailure("203.0.113.1", "someone"); !locked {
		t.Fatal("重建后的限流器应使用新的最大失败次数参数")
	}
	if got := store.TerminalConfig(); got.MaxTabs != 5 || got.MaxUploadSizeMB != 64 {
		t.Fatalf("终端配置未刷新：%+v", got)
	}
	if got := store.ProjectExchangeConfig().MaxPackageMB; got != 8 {
		t.Fatalf("项目迁移配置未刷新：%d", got)
	}
	summary := result.Summary()
	if !strings.Contains(summary, "config.yaml") || !strings.Contains(summary, "需重启生效：无") {
		t.Fatalf("摘要不正确：%s", summary)
	}
}
