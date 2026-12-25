package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMonitorConfigDefaultsFromEmptyStore(t *testing.T) {
	store, _ := tempStore(t)
	cfg := store.MonitorConfig()
	if !cfg.Enabled {
		t.Fatal("默认应启用资源监控")
	}
	if cfg.IntervalSeconds != DefaultMonitorIntervalSeconds ||
		cfg.TimeoutSeconds != DefaultMonitorTimeoutSeconds ||
		cfg.DiskTimeoutSeconds != DefaultMonitorDiskTimeoutSeconds ||
		cfg.Concurrency != DefaultMonitorConcurrency ||
		cfg.IdleCloseSeconds != DefaultMonitorIdleCloseSeconds ||
		cfg.UnsupportedRecheckSeconds != DefaultMonitorUnsupportedRecheckSeconds {
		t.Fatalf("默认监控配置不正确：%+v", cfg)
	}
}

func TestMonitorConfigLoadAndValidation(t *testing.T) {
	dir := t.TempDir()
	raw := `server:
  port: 2333
monitor:
  enabled: false
  interval_seconds: 7
  timeout_seconds: 12
  disk_timeout_seconds: 4
  concurrency: 3
  idle_close_seconds: 30
  unsupported_recheck_seconds: 0
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(raw), 0o600); err != nil {
		t.Fatalf("写入配置失败：%v", err)
	}
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("加载配置失败：%v", err)
	}
	cfg := store.MonitorConfig()
	if cfg.Enabled || cfg.IntervalSeconds != 7 || cfg.TimeoutSeconds != 12 || cfg.DiskTimeoutSeconds != 4 ||
		cfg.Concurrency != 3 || cfg.IdleCloseSeconds != 30 || cfg.UnsupportedRecheckSeconds != 0 {
		t.Fatalf("加载的监控配置不正确：%+v", cfg)
	}

	// 未填写的 monitor 段应全部取默认值（默认启用）。
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "config.yaml"), []byte("server:\n  port: 2333\n"), 0o600); err != nil {
		t.Fatalf("写入配置失败：%v", err)
	}
	store2, err := Open(dir2)
	if err != nil {
		t.Fatalf("加载缺省 monitor 配置失败：%v", err)
	}
	if !reflect.DeepEqual(store2.MonitorConfig(), defaultMonitorConfig()) {
		t.Fatalf("缺省 monitor 应为默认配置，实际 %+v", store2.MonitorConfig())
	}

	// 各字段越界应报错。
	cases := []string{
		"interval_seconds: 1",
		"interval_seconds: 301",
		"timeout_seconds: 0",
		"timeout_seconds: 61",
		"disk_timeout_seconds: 0",
		"disk_timeout_seconds: 31",
		"concurrency: 0",
		"concurrency: 65",
		"idle_close_seconds: 9",
		"idle_close_seconds: 3601",
		"unsupported_recheck_seconds: 59",
		"unsupported_recheck_seconds: 604801",
	}
	for _, line := range cases {
		dir := t.TempDir()
		content := "server:\n  port: 2333\nmonitor:\n  " + line + "\n"
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(content), 0o600); err != nil {
			t.Fatalf("写入配置失败：%v", err)
		}
		if _, err := Open(dir); err == nil {
			t.Fatalf("越界配置应失败：%s", line)
		}
	}
}

func TestMonitorConfigHotReload(t *testing.T) {
	store, dir := tempStore(t)
	changed := 0
	store.SetChangeHook(func() { changed++ })
	raw := `server:
  port: 2333
monitor:
  enabled: false
  interval_seconds: 15
  concurrency: 4
  unsupported_recheck_seconds: 120
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml.new"), []byte(raw), 0o600); err != nil {
		t.Fatalf("写入重载配置失败：%v", err)
	}
	if _, err := store.Reload(); err != nil {
		t.Fatalf("热加载失败：%v", err)
	}
	cfg := store.MonitorConfig()
	if cfg.Enabled || cfg.IntervalSeconds != 15 || cfg.Concurrency != 4 || cfg.UnsupportedRecheckSeconds != 120 {
		t.Fatalf("热加载后的监控配置不正确：%+v", cfg)
	}
	if cfg.TimeoutSeconds != DefaultMonitorTimeoutSeconds {
		t.Fatalf("未填写的字段应保留默认值，实际 %+v", cfg)
	}
	if changed != 1 {
		t.Fatalf("热加载应触发变更回调，实际 %d 次", changed)
	}

	// 非法取值应保留原配置。
	bad := "server:\n  port: 2333\nmonitor:\n  interval_seconds: 1\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml.new"), []byte(bad), 0o600); err != nil {
		t.Fatalf("写入非法重载配置失败：%v", err)
	}
	if _, err := store.Reload(); err == nil {
		t.Fatal("非法监控配置热加载应失败")
	}
	if store.MonitorConfig().IntervalSeconds != 15 {
		t.Fatalf("热加载失败后应保留原配置，实际 %+v", store.MonitorConfig())
	}
}

func TestMonitorConfigBackfilledOnOpen(t *testing.T) {
	// 缺少 monitor 段的旧配置应补齐默认值并写回完整 monitor 段。
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 2333\n"), 0o600); err != nil {
		t.Fatalf("写入配置失败：%v", err)
	}
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("加载旧配置失败：%v", err)
	}
	if !reflect.DeepEqual(store.MonitorConfig(), defaultMonitorConfig()) {
		t.Fatalf("缺少 monitor 段时应使用默认配置，实际 %+v", store.MonitorConfig())
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取补齐后的配置失败：%v", err)
	}
	for _, want := range []string{
		"monitor:",
		"enabled: true",
		"interval_seconds: 5",
		"timeout_seconds: 10",
		"disk_timeout_seconds: 3",
		"concurrency: 10",
		"idle_close_seconds: 60",
		"unsupported_recheck_seconds: 86400",
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("补齐后的配置文件缺少 %q：%s", want, string(raw))
		}
	}

	// 只有部分字段时应补齐缺失字段，并保留显式填写的 false 与 0。
	dir2 := t.TempDir()
	configPath2 := filepath.Join(dir2, "config.yaml")
	partial := `server:
  port: 2333
monitor:
  enabled: false
  unsupported_recheck_seconds: 0
`
	if err := os.WriteFile(configPath2, []byte(partial), 0o600); err != nil {
		t.Fatalf("写入部分 monitor 配置失败：%v", err)
	}
	store2, err := Open(dir2)
	if err != nil {
		t.Fatalf("加载部分 monitor 配置失败：%v", err)
	}
	cfg := store2.MonitorConfig()
	if cfg.Enabled || cfg.UnsupportedRecheckSeconds != 0 ||
		cfg.IntervalSeconds != DefaultMonitorIntervalSeconds ||
		cfg.TimeoutSeconds != DefaultMonitorTimeoutSeconds ||
		cfg.DiskTimeoutSeconds != DefaultMonitorDiskTimeoutSeconds ||
		cfg.Concurrency != DefaultMonitorConcurrency ||
		cfg.IdleCloseSeconds != DefaultMonitorIdleCloseSeconds {
		t.Fatalf("部分 monitor 配置补齐结果不正确：%+v", cfg)
	}
	raw2, err := os.ReadFile(configPath2)
	if err != nil {
		t.Fatalf("读取补齐后的部分 monitor 配置失败：%v", err)
	}
	for _, want := range []string{
		"enabled: false",
		"unsupported_recheck_seconds: 0",
		"interval_seconds: 5",
		"idle_close_seconds: 60",
	} {
		if !strings.Contains(string(raw2), want) {
			t.Fatalf("补齐后的部分 monitor 配置缺少 %q：%s", want, string(raw2))
		}
	}

	// 字段完整时不应改写文件内容（包括用户自己的注释）。
	dir3 := t.TempDir()
	configPath3 := filepath.Join(dir3, "config.yaml")
	full := `# 用户注释应保留
server:
  port: 2333
  auth:
    login_window_minutes: 5
    login_lock_minutes: 10
    login_max_attempts: 10
    login_max_ip_attempts: 15
monitor:
  enabled: false
  interval_seconds: 8
  timeout_seconds: 12
  disk_timeout_seconds: 4
  concurrency: 3
  idle_close_seconds: 30
  unsupported_recheck_seconds: 0
log:
  dir: logs
  retention_days: 90
terminal:
  max_tabs: 12
  max_upload_size_mb: 500
project_exchange:
  max_package_mb: 16
`
	if err := os.WriteFile(configPath3, []byte(full), 0o600); err != nil {
		t.Fatalf("写入完整配置失败：%v", err)
	}
	if _, err := Open(dir3); err != nil {
		t.Fatalf("加载完整配置失败：%v", err)
	}
	raw3, err := os.ReadFile(configPath3)
	if err != nil {
		t.Fatalf("读取完整配置失败：%v", err)
	}
	if string(raw3) != full {
		t.Fatalf("完整配置不应被改写\n期望：%s\n实际：%s", full, string(raw3))
	}
}

func TestDiskMountParsingAndNormalization(t *testing.T) {
	mounts, err := ParseDiskMountsInput(" /data/ \n /data ,, /mnt//nfs/// \n / \n /data")
	if err != nil {
		t.Fatalf("解析挂载点失败：%v", err)
	}
	want := []string{"/data", "/mnt//nfs", "/"}
	if !reflect.DeepEqual(mounts, want) {
		t.Fatalf("规范化结果错误：want %v got %v", want, mounts)
	}
	if mounts, err := ParseDiskMountsInput("  \n , "); err != nil || mounts != nil {
		t.Fatalf("空输入应返回 nil，实际 %v，错误：%v", mounts, err)
	}
	if _, err := ParseDiskMountsInput("data"); err == nil || !strings.Contains(err.Error(), "绝对路径") {
		t.Fatalf("相对路径应报错，实际：%v", err)
	}
	if _, err := ParseDiskMountsInput("/data\x00x"); err == nil {
		t.Fatal("包含控制字符应报错")
	}
	if _, err := ParseDiskMountsInput("/" + strings.Repeat("a", 512)); err == nil {
		t.Fatal("超长挂载点应报错")
	}
	many := []string{}
	for i := 0; i < MaxDiskMounts; i++ {
		many = append(many, "/mnt/disk"+string(rune('a'+i)))
	}
	if normalized, err := NormalizeDiskMounts(many); err != nil || len(normalized) != MaxDiskMounts {
		t.Fatalf("最多 %d 个挂载点应允许，实际 %d，错误：%v", MaxDiskMounts, len(normalized), err)
	}
	many = append(many, "/mnt/extra")
	if _, err := NormalizeDiskMounts(many); err == nil || !strings.Contains(err.Error(), "最多") {
		t.Fatalf("超过数量上限应报错，实际：%v", err)
	}
	if mounts, err := ParseDiskMountsInput("/data/,"); err != nil || !reflect.DeepEqual(mounts, []string{"/data"}) {
		t.Fatalf("逗号分隔带尾部斜杠应规范化，实际 %v 错误 %v", mounts, err)
	}
}

func TestServerMonitorFieldsCreateUpdateCloneExport(t *testing.T) {
	store, _, project := initializedStore(t)
	disabled := false
	created, err := store.CreateServer(project.ID, ServerInput{
		Name: "monitored", Host: "10.0.0.1", Port: 22,
		MonitorEnabled: &disabled, DiskMounts: []string{"/data/", "/data", "/"},
	}, ServerAccountInput{Username: "root", AuthType: AuthPassword, Password: "pw"})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	if created.MonitoringEnabled() {
		t.Fatal("创建时关闭监控应被保留")
	}
	if !reflect.DeepEqual(created.DiskMounts, []string{"/data", "/"}) {
		t.Fatalf("挂载点应规范化并去重，实际 %v", created.DiskMounts)
	}
	if created.MonitorEnabled == nil || *created.MonitorEnabled {
		t.Fatal("MonitorEnabled 应保存为 false 指针")
	}

	// 返回副本的指针与切片不得修改内部状态。
	*created.MonitorEnabled = true
	created.DiskMounts[0] = "/changed"
	reloaded, err := store.GetServer(project.ID, created.ID)
	if err != nil {
		t.Fatalf("读取服务器失败：%v", err)
	}
	if reloaded.MonitoringEnabled() || !reflect.DeepEqual(reloaded.DiskMounts, []string{"/data", "/"}) {
		t.Fatalf("修改返回值不应影响存储：%+v", reloaded)
	}

	// 默认值：nil 指针表示开启，空挂载点等价于 "/"。
	defaultServer, err := store.CreateServer(project.ID, ServerInput{Name: "default", Host: "10.0.0.2", Port: 22}, ServerAccountInput{Username: "root", AuthType: AuthPassword, Password: "pw"})
	if err != nil {
		t.Fatalf("创建默认服务器失败：%v", err)
	}
	if !defaultServer.MonitoringEnabled() || !reflect.DeepEqual(defaultServer.EffectiveDiskMounts(), []string{"/"}) {
		t.Fatalf("默认监控配置错误：%+v", defaultServer)
	}

	// 更新：修改开关与挂载点。
	enabled := true
	updated, err := store.UpdateServer(project.ID, created.ID, ServerInput{
		Name: "monitored", Host: "10.0.0.1", Port: 22,
		MonitorEnabled: &enabled, DiskMounts: []string{"/var/"},
	}, created.DefaultAccountID)
	if err != nil {
		t.Fatalf("更新服务器失败：%v", err)
	}
	if !updated.MonitoringEnabled() || !reflect.DeepEqual(updated.DiskMounts, []string{"/var"}) {
		t.Fatalf("更新监控配置失败：%+v", updated)
	}

	// 克隆应深拷贝监控字段。
	cloned, err := store.CloneServer(project.ID, created.ID)
	if err != nil {
		t.Fatalf("克隆服务器失败：%v", err)
	}
	if cloned.MonitorEnabled == updated.MonitorEnabled {
		t.Fatal("克隆服务器不应共享 MonitorEnabled 指针")
	}
	if !cloned.MonitoringEnabled() || !reflect.DeepEqual(cloned.DiskMounts, []string{"/var"}) {
		t.Fatalf("克隆的监控配置错误：%+v", cloned)
	}
	*cloned.MonitorEnabled = false
	cloned.DiskMounts[0] = "/changed"
	if refreshed, _ := store.GetServer(project.ID, updated.ID); !refreshed.MonitoringEnabled() || refreshed.DiskMounts[0] != "/var" {
		t.Fatal("修改克隆结果不应影响原服务器")
	}

	// 导出到其他项目应携带监控字段。
	target, err := store.AddProject("目标项目", "")
	if err != nil {
		t.Fatalf("创建目标项目失败：%v", err)
	}
	exported, err := store.ExportServersToProject(project.ID, []string{updated.ID}, target.ID, time.Now())
	if err != nil || len(exported) != 1 {
		t.Fatalf("导出服务器失败：%v", err)
	}
	if !exported[0].MonitoringEnabled() || !reflect.DeepEqual(exported[0].DiskMounts, []string{"/var"}) {
		t.Fatalf("导出服务器应携带监控配置：%+v", exported[0])
	}
}

func TestImportProjectCarriesAndValidatesMonitorFields(t *testing.T) {
	store, _, _ := initializedStore(t)
	disabled := false
	imported, err := store.ImportProject(ImportedProject{
		Name: "导入项目",
		Servers: []ImportedServer{{
			Input: ServerInput{
				Name: "s1", Host: "10.0.0.3", Port: 22,
				MonitorEnabled: &disabled, DiskMounts: []string{"/data/"},
			},
			Accounts: []ServerAccountInput{{Username: "root", AuthType: AuthPassword, Password: "pw"}},
		}},
	})
	if err != nil {
		t.Fatalf("导入项目失败：%v", err)
	}
	server := imported.Servers[0]
	if server.MonitoringEnabled() || !reflect.DeepEqual(server.DiskMounts, []string{"/data"}) {
		t.Fatalf("导入应携带并规范化监控配置：%+v", server)
	}

	_, err = store.ImportProject(ImportedProject{
		Name: "非法导入",
		Servers: []ImportedServer{{
			Input:    ServerInput{Name: "s2", Host: "10.0.0.4", Port: 22, DiskMounts: []string{"relative"}},
			Accounts: []ServerAccountInput{{Username: "root", AuthType: AuthPassword, Password: "pw"}},
		}},
	})
	if err == nil {
		t.Fatal("导入非法挂载点应报错")
	}
}

func TestValidateReloadServerFieldsRejectsInvalidMounts(t *testing.T) {
	server := &Server{Name: "s1", Host: "10.0.0.1", Port: 22, DiskMounts: []string{"relative"}}
	if err := validateReloadServerFields(server); err == nil {
		t.Fatal("热加载校验应拒绝非绝对路径挂载点")
	}
	server.DiskMounts = []string{"/data"}
	if err := validateReloadServerFields(server); err != nil {
		t.Fatalf("合法挂载点不应报错：%v", err)
	}
}

func TestCloneProjectCarriesAndDeepCopiesMonitorFields(t *testing.T) {
	store, dir, project := initializedStore(t)
	disabled := false
	server, err := store.CreateServer(project.ID, ServerInput{
		Name: "monitored", Host: "10.0.0.9", Port: 22,
		MonitorEnabled: &disabled, DiskMounts: []string{"/data/"},
	}, ServerAccountInput{Username: "root", AuthType: AuthPassword, Password: "pw"})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	cloned, err := store.CloneProject(project.ID)
	if err != nil {
		t.Fatalf("克隆项目失败：%v", err)
	}
	if len(cloned.Servers) != 1 {
		t.Fatalf("克隆项目应包含 1 台服务器：%+v", cloned.Servers)
	}
	clonedServer := cloned.Servers[0]
	if clonedServer.MonitoringEnabled() || !reflect.DeepEqual(clonedServer.DiskMounts, []string{"/data"}) {
		t.Fatalf("克隆项目应保留监控开关与挂载点：%+v", clonedServer)
	}
	if clonedServer.MonitorEnabled == nil {
		t.Fatal("克隆项目的 MonitorEnabled 应保留显式 false 指针")
	}
	// 修改返回的克隆结果不应影响原服务器或已保存的克隆快照。
	*clonedServer.MonitorEnabled = true
	clonedServer.DiskMounts[0] = "/changed"
	original, err := store.GetServer(project.ID, server.ID)
	if err != nil || original.MonitoringEnabled() || !reflect.DeepEqual(original.DiskMounts, []string{"/data"}) {
		t.Fatalf("修改克隆结果不应影响原服务器：%+v，错误：%v", original, err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开存储失败：%v", err)
	}
	reloadedClone, err := reopened.GetProject(cloned.ID)
	if err != nil || len(reloadedClone.Servers) != 1 {
		t.Fatalf("读取持久化克隆项目失败：%+v，错误：%v", reloadedClone, err)
	}
	reloadedServer := reloadedClone.Servers[0]
	if reloadedServer.MonitoringEnabled() || !reflect.DeepEqual(reloadedServer.DiskMounts, []string{"/data"}) {
		t.Fatalf("持久化克隆项目应保留监控字段：%+v", reloadedServer)
	}
}
