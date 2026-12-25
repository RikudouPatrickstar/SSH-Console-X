package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// readyReloadStore 创建一个包含项目、服务器与密码账号的测试存储，便于验证数据热加载。
func readyReloadStore(t *testing.T) (*Store, string, *Project, *Server) {
	t.Helper()
	store, dir, project := initializedStore(t)
	server, err := store.CreateServer(project.ID, ServerInput{Name: "测试服务器", Host: "192.0.2.10", Port: 22}, ServerAccountInput{
		Username:    "root",
		AuthType:    AuthPassword,
		Password:    "initial-password",
		Description: "初始账号",
	})
	if err != nil {
		t.Fatalf("创建测试服务器失败：%v", err)
	}
	return store, dir, project, server
}

// writeNewFile 以指定权限写入重载测试用 .new 文件。
func writeNewFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatalf("写入 %s 失败：%v", path, err)
	}
}

func TestReloadNoPendingFiles(t *testing.T) {
	store, _ := tempStore(t)
	if _, err := store.Reload(); err == nil || !strings.Contains(err.Error(), "没有待应用文件") {
		t.Fatalf("没有 .new 文件时应返回没有待应用文件，实际：%v", err)
	}
}

func TestReloadConfigAppliesRuntimeAndListsRestartFields(t *testing.T) {
	store, dir, _ := initializedStore(t)
	configPath := filepath.Join(dir, "config.yaml")
	oldRaw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取原始 config.yaml 失败：%v", err)
	}
	newRaw := []byte(`server:
  port: 3456
  trusted_proxies: ["127.0.0.1"]
  auth:
    login_max_attempts: 3
log:
  dir: custom-logs
  retention_days: 30
terminal:
  max_tabs: 20
project_exchange:
  max_package_mb: 32
`)
	writeNewFile(t, configPath+".new", newRaw, 0o640)

	result, err := store.Reload()
	if err != nil {
		t.Fatalf("配置热加载失败：%v", err)
	}
	if len(result.AppliedFiles) != 1 || result.AppliedFiles[0] != "config.yaml" {
		t.Fatalf("应用文件摘要不正确：%+v", result)
	}
	wantRestart := []string{"server.port", "log.dir", "log.retention_days"}
	if strings.Join(result.RestartRequired, ",") != strings.Join(wantRestart, ",") {
		t.Fatalf("需重启生效项 = %v，期望 %v", result.RestartRequired, wantRestart)
	}
	summary := result.Summary()
	for _, want := range []string{"config.yaml", "需重启生效", "server.port", "log.dir", "log.retention_days"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("摘要缺少 %q：%s", want, summary)
		}
	}

	if got := store.ServerConfig(); got.Port != 3456 || got.Auth.LoginMaxAttempts != 3 || got.Auth.LoginWindowMinutes != DefaultLoginWindowMinutes {
		t.Fatalf("服务配置未按新配置补齐默认值：%+v", got)
	}
	if got := store.LogConfig(); got.Dir != "custom-logs" || got.RetentionDays != 30 {
		t.Fatalf("日志配置未生效：%+v", got)
	}
	if got := store.TerminalConfig(); got.MaxTabs != 20 || got.MaxUploadSizeMB != DefaultTerminalMaxUploadSizeMB {
		t.Fatalf("终端配置未按新配置补齐默认值：%+v", got)
	}
	if got := store.ProjectExchangeConfig(); got.MaxPackageMB != 32 {
		t.Fatalf("项目迁移配置未生效：%+v", got)
	}
	if got := store.ServerConfig().TrustedProxies; len(got) != 1 || got[0] != "127.0.0.1" {
		t.Fatalf("可信代理未生效：%v", got)
	}

	// config.yaml 应保存校验后的 .new 原文，默认值只补到内存不写回。
	formalRaw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取替换后的 config.yaml 失败：%v", err)
	}
	if string(formalRaw) != string(newRaw) {
		t.Fatalf("正式 config.yaml 应等于 .new 原文\n实际：%s", string(formalRaw))
	}
	oldAfter, err := os.ReadFile(configPath + ".old")
	if err != nil {
		t.Fatalf("应生成 config.yaml.old：%v", err)
	}
	if string(oldAfter) != string(oldRaw) {
		t.Fatalf("config.yaml.old 应保存替换前内容")
	}
	if _, err := os.Stat(configPath + ".new"); !os.IsNotExist(err) {
		t.Fatalf("成功应用后应删除 config.yaml.new，实际错误：%v", err)
	}
}

func TestReloadValidationFailureKeepsFilesAndMemory(t *testing.T) {
	store, dir, project, _ := readyReloadStore(t)
	configPath := filepath.Join(dir, "config.yaml")
	dataPath := filepath.Join(dir, "data.yaml")
	oldConfigBefore, _ := os.ReadFile(configPath)
	oldDataBefore, _ := os.ReadFile(dataPath)
	writeNewFile(t, configPath+".old", []byte("sentinel-old-config"), 0o600)
	writeNewFile(t, dataPath+".old", []byte("sentinel-old-data"), 0o600)

	// config.yaml.new 非法，同时准备包含明文凭据的 data.yaml.new，验证不会改动正式文件且提示明文凭据。
	writeNewFile(t, configPath+".new", []byte("server:\n  port: 70000\n"), 0o600)
	writeNewFile(t, dataPath+".new", []byte("users: []\nprojects: []\n"), 0o600)

	_, err := store.Reload()
	if err == nil {
		t.Fatal("非法配置应导致重载失败")
	}
	if !strings.Contains(err.Error(), "服务端口") || !strings.Contains(err.Error(), "明文凭据") {
		t.Fatalf("错误信息应包含具体校验原因和明文凭据提示，实际：%v", err)
	}
	if got, _ := os.ReadFile(configPath); string(got) != string(oldConfigBefore) {
		t.Fatal("校验失败后正式 config.yaml 不应改动")
	}
	if got, _ := os.ReadFile(dataPath); string(got) != string(oldDataBefore) {
		t.Fatal("校验失败后正式 data.yaml 不应改动")
	}
	if got, _ := os.ReadFile(configPath + ".old"); string(got) != "sentinel-old-config" {
		t.Fatal("校验失败后 config.yaml.old 不应改动")
	}
	if got, _ := os.ReadFile(dataPath + ".old"); string(got) != "sentinel-old-data" {
		t.Fatal("校验失败后 data.yaml.old 不应改动")
	}
	if _, err := os.Stat(configPath + ".new"); err != nil {
		t.Fatalf("校验失败后应保留 config.yaml.new：%v", err)
	}
	if _, err := os.Stat(dataPath + ".new"); err != nil {
		t.Fatalf("校验失败后应保留 data.yaml.new：%v", err)
	}
	if got := store.ServerConfig().Port; got != DefaultServerPort {
		t.Fatalf("校验失败后内存配置不应改变，端口 = %d", got)
	}
	if got := store.ListProjects(); len(got) != 1 || got[0].ID != project.ID {
		t.Fatalf("校验失败后项目列表不应改变：%+v", got)
	}
}

func TestReloadDataWithPlaintextCredentialsEncryptsFormalFile(t *testing.T) {
	store, dir, _, _ := readyReloadStore(t)
	if _, err := store.AddUser("member", "abcdef", RoleMember); err != nil {
		t.Fatalf("添加成员失败：%v", err)
	}
	dataPath := filepath.Join(dir, "data.yaml")
	oldDataRaw, err := os.ReadFile(dataPath)
	if err != nil {
		t.Fatalf("读取原始 data.yaml 失败：%v", err)
	}

	var draft dataDraftFile
	if err := yaml.Unmarshal(oldDataRaw, &draft); err != nil {
		t.Fatalf("解析原始数据为草稿失败：%v", err)
	}
	account := draft.Projects[0].Servers[0].Accounts[0]
	account.Password = ""
	account.PasswordPlain = "plaintext-secret-value"
	newDraftRaw, err := yaml.Marshal(&draft)
	if err != nil {
		t.Fatalf("序列化草稿失败：%v", err)
	}
	writeNewFile(t, dataPath+".new", newDraftRaw, 0o600)
	keyBefore, _ := os.ReadFile(filepath.Join(dir, "secret.key"))

	result, err := store.Reload()
	if err != nil {
		t.Fatalf("明文凭据热加载失败：%v", err)
	}
	if result.Users != 2 || result.Projects != 1 || result.Servers != 1 {
		t.Fatalf("摘要数量不正确：%+v", result)
	}
	if len(result.AppliedFiles) != 1 || result.AppliedFiles[0] != "data.yaml" {
		t.Fatalf("应用文件摘要不正确：%+v", result)
	}
	if got := store.TerminalConfig(); got != defaultTerminalConfig() {
		t.Fatalf("只替换 data.yaml 不应改变静态配置：%+v", got)
	}
	project := store.ListProjects()[0]
	server, err := store.GetServer(project.ID, project.Servers[0].ID)
	if err != nil {
		t.Fatalf("读取重载后服务器失败：%v", err)
	}
	if got := server.Accounts[0].Password; got != "plaintext-secret-value" {
		t.Fatalf("重载后内存凭据不正确：%q", got)
	}

	formalRaw, err := os.ReadFile(dataPath)
	if err != nil {
		t.Fatalf("读取正式 data.yaml 失败：%v", err)
	}
	if strings.Contains(string(formalRaw), "plaintext-secret-value") || strings.Contains(string(formalRaw), "password_plain") {
		t.Fatalf("正式 data.yaml 不应写入明文或 _plain 字段：%s", string(formalRaw))
	}
	oldRaw, err := os.ReadFile(dataPath + ".old")
	if err != nil {
		t.Fatalf("应生成 data.yaml.old：%v", err)
	}
	if string(oldRaw) != string(oldDataRaw) {
		t.Fatal("data.yaml.old 应保存替换前内容")
	}
	keyAfter, _ := os.ReadFile(filepath.Join(dir, "secret.key"))
	if string(keyBefore) != string(keyAfter) {
		t.Fatal("热加载不应替换 secret.key")
	}
	if _, err := os.Stat(dataPath + ".new"); !os.IsNotExist(err) {
		t.Fatalf("应用成功后应删除 data.yaml.new，实际错误：%v", err)
	}

	// 手动回滚：把 .old 复制回 .new 后再次重载应恢复原凭据。
	writeNewFile(t, dataPath+".new", oldRaw, 0o600)
	if _, err := store.Reload(); err != nil {
		t.Fatalf("使用 .old 作为 .new 回滚失败：%v", err)
	}
	server, err = store.GetServer(project.ID, project.Servers[0].ID)
	if err != nil {
		t.Fatalf("回滚后读取服务器失败：%v", err)
	}
	if got := server.Accounts[0].Password; got != "initial-password" {
		t.Fatalf("回滚后凭据应为原密码，实际 %q", got)
	}
}

func TestReloadDataValidationRejectsBadInputs(t *testing.T) {
	cases := []struct {
		name     string
		content  string
		mode     os.FileMode
		contains string
	}{
		{
			name:     "data.yaml.new 权限过宽",
			content:  "users: []\nprojects: []\n",
			mode:     0o644,
			contains: "权限过宽",
		},
		{
			name: "明文与密文冲突",
			content: `users:
  - id: u1
    username: admin
    password_hash: not-bcrypt
    role: admin
    created_at: 2026-01-01T00:00:00Z
projects: []
`,
			mode:     0o600,
			contains: "bcrypt",
		},
		{
			name: "缺少管理员",
			content: `users: []
projects: []
`,
			mode:     0o600,
			contains: "至少需要保留一名管理员",
		},
		{
			name: "未知字段",
			content: `users: []
projects: []
unknown_field: 1
`,
			mode:     0o600,
			contains: "解析数据文件失败",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, dir, project, _ := readyReloadStore(t)
			dataPath := filepath.Join(dir, "data.yaml")
			before, _ := os.ReadFile(dataPath)
			writeNewFile(t, dataPath+".new", []byte(tc.content), tc.mode)
			_, err := store.Reload()
			if err == nil || !strings.Contains(err.Error(), tc.contains) {
				t.Fatalf("期望错误包含 %q，实际：%v", tc.contains, err)
			}
			if !strings.Contains(err.Error(), "明文凭据") {
				t.Fatalf("数据校验失败应提示可能含明文凭据：%v", err)
			}
			after, _ := os.ReadFile(dataPath)
			if string(after) != string(before) {
				t.Fatal("校验失败不应改动正式 data.yaml")
			}
			if _, err := os.Stat(dataPath + ".new"); err != nil {
				t.Fatalf("校验失败应保留 data.yaml.new：%v", err)
			}
			if got := store.ListProjects(); len(got) != 1 || got[0].ID != project.ID {
				t.Fatalf("校验失败不应改变内存项目：%+v", got)
			}
		})
	}
}

func TestReloadDataPlainConflictAndCredentialMismatch(t *testing.T) {
	store, dir, _, _ := readyReloadStore(t)
	dataPath := filepath.Join(dir, "data.yaml")
	oldRaw, _ := os.ReadFile(dataPath)
	var draft dataDraftFile
	if err := yaml.Unmarshal(oldRaw, &draft); err != nil {
		t.Fatalf("解析草稿失败：%v", err)
	}
	account := draft.Projects[0].Servers[0].Accounts[0]
	account.PasswordPlain = "both-values"
	raw, _ := yaml.Marshal(&draft)
	writeNewFile(t, dataPath+".new", raw, 0o600)
	if _, err := store.Reload(); err == nil || !strings.Contains(err.Error(), "不能同时提供") {
		t.Fatalf("同时提供密文与明文应报错，实际：%v", err)
	}

	// 认证方式为密码但清空密码时应拒绝。
	draft.Projects[0].Servers[0].Accounts[0].PasswordPlain = ""
	draft.Projects[0].Servers[0].Accounts[0].Password = ""
	raw, _ = yaml.Marshal(&draft)
	writeNewFile(t, dataPath+".new", raw, 0o600)
	if _, err := store.Reload(); err == nil || !strings.Contains(err.Error(), "必须提供密码") {
		t.Fatalf("密码认证缺少密码应报错，实际：%v", err)
	}
}

func TestReloadRejectsSymlinkNewFile(t *testing.T) {
	store, dir := tempStore(t)
	target := filepath.Join(dir, "outside.yaml")
	writeNewFile(t, target, []byte("server:\n  port: 3000\n"), 0o600)
	if err := os.Symlink(target, filepath.Join(dir, "config.yaml.new")); err != nil {
		t.Skipf("当前环境不支持创建符号链接：%v", err)
	}
	if _, err := store.Reload(); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("符号链接 .new 应被拒绝，实际：%v", err)
	}
}

func TestNormalFlowsIgnoreNewAndOldFiles(t *testing.T) {
	dir := t.TempDir()
	// 启动、初始化与常规保存都不应读取或清理 .new，也不应生成 .old。
	if err := os.WriteFile(filepath.Join(dir, "data.yaml.new"), []byte("not: [valid"), 0o600); err != nil {
		t.Fatalf("写入损坏的 data.yaml.new 失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml.old"), []byte("old"), 0o600); err != nil {
		t.Fatalf("写入旧 .old 失败：%v", err)
	}
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("损坏的 .new 不应导致启动失败：%v", err)
	}
	if err := store.Initialize("项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	if err := store.SetServerPort(2334); err != nil {
		t.Fatalf("保存端口失败：%v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "data.yaml.new")); string(got) != "not: [valid" {
		t.Fatal("常规流程不应清理或修改 .new")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "config.yaml.old")); string(got) != "old" {
		t.Fatal("常规保存不应覆盖 .old")
	}
}

func TestFormalDataFileRejectsPlainCredentialFields(t *testing.T) {
	dir := t.TempDir()
	content := `users: []
projects:
  - id: p1
    name: 项目
    created_at: 2026-01-01T00:00:00Z
    servers:
      - id: s1
        name: 服务器
        host: 192.0.2.1
        port: 22
        accounts:
          - id: a1
            username: root
            auth_type: password
            password_plain: plaintext-secret
        default_account_id: a1
`
	if err := os.WriteFile(filepath.Join(dir, "data.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("写入正式 data.yaml 失败：%v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "解析数据文件失败") {
		t.Fatalf("正式 data.yaml 出现 password_plain 应直接报错，实际：%v", err)
	}
}

func TestReloadConfigOnlyDoesNotApplyStricterLegacyDataValidation(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 2333\n"), 0o600); err != nil {
		t.Fatalf("写入配置失败：%v", err)
	}
	// 启动时允许加载的历史数据：包含重复用户 ID 与无效 bcrypt 哈希，但只替换 config.yaml 时不应被重载流程拒绝。
	legacyData := `users:
  - id: dup
    username: admin
    password_hash: not-bcrypt
    role: admin
    created_at: 2026-01-01T00:00:00Z
  - id: dup
    username: admin2
    password_hash: not-bcrypt
    role: admin
    created_at: 2026-01-01T00:00:00Z
projects: []
`
	if err := os.WriteFile(filepath.Join(dir, "data.yaml"), []byte(legacyData), 0o600); err != nil {
		t.Fatalf("写入历史数据失败：%v", err)
	}
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("打开历史数据失败：%v", err)
	}
	configNew := []byte("server:\n  port: 2333\nterminal:\n  max_tabs: 9\n")
	writeNewFile(t, configPath+".new", configNew, 0o600)
	result, err := store.Reload()
	if err != nil {
		t.Fatalf("只替换 config.yaml 时不应因未替换的数据历史问题失败：%v", err)
	}
	if result.Users != 2 || result.Projects != 0 {
		t.Fatalf("重载摘要业务数量不正确：%+v", result)
	}
	if got := store.TerminalConfig().MaxTabs; got != 9 {
		t.Fatalf("终端配置应已更新，实际 %d", got)
	}
}

func TestReloadHookErrorRollsBackFilesAndMemory(t *testing.T) {
	store, dir, _, _ := readyReloadStore(t)
	configPath := filepath.Join(dir, "config.yaml")
	dataPath := filepath.Join(dir, "data.yaml")
	configBefore, _ := os.ReadFile(configPath)
	dataBefore, _ := os.ReadFile(dataPath)

	writeNewFile(t, configPath+".new", []byte("server:\n  port: 4567\n"), 0o600)
	var draft dataDraftFile
	if err := yaml.Unmarshal(dataBefore, &draft); err != nil {
		t.Fatalf("解析原始数据失败：%v", err)
	}
	draftRaw, err := yaml.Marshal(&draft)
	if err != nil {
		t.Fatalf("序列化数据草稿失败：%v", err)
	}
	writeNewFile(t, dataPath+".new", draftRaw, 0o600)

	cleanup := store.SetReloadHook(func(*Config) error {
		return errors.New("模拟运行时刷新失败")
	})
	defer cleanup()

	_, err = store.Reload()
	if err == nil || !strings.Contains(err.Error(), "刷新运行时配置失败") || !strings.Contains(err.Error(), "模拟运行时刷新失败") {
		t.Fatalf("应返回运行时刷新失败原因，实际：%v", err)
	}
	if got, _ := os.ReadFile(configPath); string(got) != string(configBefore) {
		t.Fatal("运行时刷新失败后应恢复正式 config.yaml")
	}
	if got, _ := os.ReadFile(dataPath); string(got) != string(dataBefore) {
		t.Fatal("运行时刷新失败后应恢复正式 data.yaml")
	}
	if got := store.ServerConfig().Port; got == 4567 {
		t.Fatal("运行时刷新失败后不应切换内存快照")
	}
	for _, path := range []string{configPath + ".new", dataPath + ".new"} {
		if _, statErr := os.Stat(path); statErr != nil {
			t.Fatalf("失败后应保留 %s：%v", path, statErr)
		}
	}
}

func TestHookCleanupOnlyClearsOwnRegistration(t *testing.T) {
	store, dir := tempStore(t)
	configPath := filepath.Join(dir, "config.yaml")

	firstReload := 0
	secondReload := 0
	cleanupFirstReload := store.SetReloadHook(func(*Config) error {
		firstReload++
		return nil
	})
	cleanupSecondReload := store.SetReloadHook(func(*Config) error {
		secondReload++
		return nil
	})
	cleanupFirstReload()

	firstChange := 0
	secondChange := 0
	cleanupFirstChange := store.SetChangeHook(func() { firstChange++ })
	cleanupSecondChange := store.SetChangeHook(func() { secondChange++ })
	cleanupFirstChange()

	writeNewFile(t, configPath+".new", []byte("server:\n  port: 2333\nterminal:\n  max_tabs: 7\n"), 0o600)
	if _, err := store.Reload(); err != nil {
		t.Fatalf("重载失败：%v", err)
	}
	if firstReload != 0 || secondReload != 1 {
		t.Fatalf("旧的重载回调取消函数不应清除新回调：first=%d second=%d", firstReload, secondReload)
	}
	if firstChange != 0 || secondChange != 1 {
		t.Fatalf("旧的变更回调取消函数不应清除新回调：first=%d second=%d", firstChange, secondChange)
	}
	cleanupSecondReload()
	cleanupSecondChange()
}

func TestReloadRejectsSymlinkFormalConfig(t *testing.T) {
	store, dir, _ := initializedStore(t)
	configPath := filepath.Join(dir, "config.yaml")
	external := filepath.Join(dir, "external-config.yaml")
	if err := os.WriteFile(external, []byte("server:\n  port: 2333\n"), 0o600); err != nil {
		t.Fatalf("写入外部配置失败：%v", err)
	}
	if err := os.Remove(configPath); err != nil {
		t.Fatalf("删除正式配置失败：%v", err)
	}
	if err := os.Symlink(external, configPath); err != nil {
		t.Skipf("当前环境不支持创建符号链接：%v", err)
	}
	writeNewFile(t, configPath+".new", []byte("server:\n  port: 4567\n"), 0o600)
	if _, err := store.Reload(); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("正式 config.yaml 为符号链接时应拒绝重载，实际：%v", err)
	}
	if got := store.ServerConfig().Port; got == 4567 {
		t.Fatal("拒绝重载后不应切换内存配置")
	}
}
