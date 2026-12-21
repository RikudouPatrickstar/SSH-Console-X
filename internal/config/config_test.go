package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// 创建临时数据目录。
func tempStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("打开数据目录失败：%v", err)
	}
	return store, dir
}

// initializedStore 创建并完成初始化的测试存储。
func initializedStore(t *testing.T) (*Store, string, *Project) {
	t.Helper()
	store, dir := tempStore(t)
	if err := store.Initialize("测试项目", "项目描述", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	projects := store.ListProjects()
	if len(projects) != 1 {
		t.Fatalf("初始化后应有 1 个项目，实际 %d 个", len(projects))
	}
	return store, dir, projects[0]
}

func TestInitializeAndAuthenticate(t *testing.T) {
	store, _ := tempStore(t)
	if store.Initialized() {
		t.Fatal("首次打开不应处于已初始化状态")
	}
	if err := store.Initialize("测试项目", "项目描述", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	if !store.Initialized() {
		t.Fatal("初始化后应处于已初始化状态")
	}
	if err := store.Initialize("重复项目", "", "other", "other1234"); err != ErrAlreadyInitialized {
		t.Fatalf("重复初始化应返回 ErrAlreadyInitialized，实际：%v", err)
	}

	user, err := store.Authenticate("admin", "admin1234")
	if err != nil {
		t.Fatalf("登录失败：%v", err)
	}
	if user.Username != "admin" || user.Role != RoleAdmin {
		t.Fatalf("登录用户信息不正确：%+v", user)
	}
	if user.PasswordHash != "" {
		t.Fatal("返回用户不应包含密码哈希")
	}
	if _, err := store.Authenticate("admin", "错误密码"); err != ErrInvalidCredentials {
		t.Fatalf("错误密码应返回 ErrInvalidCredentials，实际：%v", err)
	}
	if _, err := store.Authenticate("不存在", "admin1234"); err != ErrInvalidCredentials {
		t.Fatalf("不存在的用户应返回 ErrInvalidCredentials，实际：%v", err)
	}
}

func TestInitializeValidation(t *testing.T) {
	store, _ := tempStore(t)
	cases := []struct {
		name     string
		project  string
		username string
		password string
	}{
		{"空项目名", "  ", "admin", "admin1234"},
		{"用户名过短", "项目", "ab", "admin1234"},
		{"用户名以点开头", "项目", ".admin", "admin1234"},
		{"用户名包含空格", "项目", "ad min", "admin1234"},
		{"密码过短", "项目", "admin", "12345"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := store.Initialize(tc.project, "", tc.username, tc.password); err == nil {
				t.Fatal("期望校验失败，但初始化成功")
			}
		})
	}
	if store.Initialized() {
		t.Fatal("校验失败后不应完成初始化")
	}
}

func TestPasswordMinimumLength(t *testing.T) {
	store, _ := tempStore(t)
	if err := store.Initialize("项目", "", "admin", "12345"); err == nil {
		t.Fatal("5 位密码不应通过校验")
	}
	if err := store.Initialize("项目", "", "admin", "123456"); err != nil {
		t.Fatalf("6 位密码应允许使用：%v", err)
	}
	admin, err := store.Authenticate("admin", "123456")
	if err != nil {
		t.Fatalf("使用 6 位密码初始化后应能登录：%v", err)
	}
	member, err := store.AddUser("member", "abcdef", RoleMember)
	if err != nil {
		t.Fatalf("添加用户应允许使用 6 位密码：%v", err)
	}
	if err := store.ResetPassword(member.ID, "12345"); err == nil {
		t.Fatal("重置为 5 位密码不应通过校验")
	}
	if err := store.ResetPassword(member.ID, "654321"); err != nil {
		t.Fatalf("重置为 6 位密码应成功：%v", err)
	}
	if err := store.ResetPassword(admin.ID, "12345"); err == nil {
		t.Fatal("重置管理员为 5 位密码不应通过校验")
	}
}

func TestProjectCRUD(t *testing.T) {
	store, dir, first := initializedStore(t)

	second, err := store.AddProject("测试项目二", "第二个项目")
	if err != nil {
		t.Fatalf("新增项目失败：%v", err)
	}
	if _, err := store.AddProject(" 测试项目二 ", "重名"); err != ErrProjectNameExists {
		t.Fatalf("重复项目名应返回 ErrProjectNameExists，实际：%v", err)
	}
	if _, err := store.AddProject("", ""); err == nil {
		t.Fatal("空项目名应校验失败")
	}
	projects := store.ListProjects()
	if len(projects) != 2 {
		t.Fatalf("应有 2 个项目，实际 %d 个", len(projects))
	}

	if err := store.UpdateProject(second.ID, "测试项目二（新）", "新描述"); err != nil {
		t.Fatalf("修改项目失败：%v", err)
	}
	if err := store.UpdateProject(second.ID, first.Name, ""); err != ErrProjectNameExists {
		t.Fatalf("修改为已有项目名应失败，实际：%v", err)
	}
	updated, err := store.GetProject(second.ID)
	if err != nil {
		t.Fatalf("读取项目失败：%v", err)
	}
	if updated.Name != "测试项目二（新）" || updated.Description != "新描述" {
		t.Fatalf("项目修改结果不正确：%+v", updated)
	}

	// 重新打开验证持久化
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开失败：%v", err)
	}
	if got := reopened.ListProjects(); len(got) != 2 || got[1].Name != "测试项目二（新）" {
		t.Fatalf("项目修改未持久化：%+v", got)
	}

	if err := reopened.DeleteProject(second.ID); err != nil {
		t.Fatalf("删除项目失败：%v", err)
	}
	if _, err := reopened.GetProject(second.ID); err != ErrProjectNotFound {
		t.Fatalf("删除后应返回 ErrProjectNotFound，实际：%v", err)
	}
	if err := reopened.DeleteProject(second.ID); err != ErrProjectNotFound {
		t.Fatalf("重复删除应返回 ErrProjectNotFound，实际：%v", err)
	}

	// 删除全部项目后系统仍保持已初始化状态，管理员可以继续登录并创建项目。
	if err := reopened.DeleteProject(first.ID); err != nil {
		t.Fatalf("删除最后一个项目失败：%v", err)
	}
	if len(reopened.ListProjects()) != 0 {
		t.Fatal("项目应已全部删除")
	}
	if !reopened.Initialized() {
		t.Fatal("删除全部项目后系统仍应处于已初始化状态")
	}
	if _, err := reopened.Authenticate("admin", "admin1234"); err != nil {
		t.Fatalf("删除项目后管理员仍应能登录：%v", err)
	}
}

func TestPersistenceAndSecretEncryption(t *testing.T) {
	store, dir, project := initializedStore(t)
	created, err := store.CreateServer(project.ID, ServerInput{
		Name:        "Web 服务器",
		Group:       " 生产环境 ",
		Host:        "192.0.2.10",
		Port:        2222,
		Description: "示例服务器",
	}, ServerAccountInput{
		Username: "root",
		AuthType: AuthPassword,
		Password: "super-secret-password",
	})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	keyServer, err := store.CreateServer(project.ID, ServerInput{
		Name: "密钥服务器",
		Host: "192.0.2.11",
		Port: 22,
	}, ServerAccountInput{
		Username:   "deploy",
		AuthType:   AuthPrivateKey,
		PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nsecret-key-material\n-----END OPENSSH PRIVATE KEY-----",
		Passphrase: "key-passphrase",
	})
	if err != nil {
		t.Fatalf("创建密钥服务器失败：%v", err)
	}

	rawData, err := os.ReadFile(filepath.Join(dir, "data.yaml"))
	if err != nil {
		t.Fatalf("读取业务数据文件失败：%v", err)
	}
	text := string(rawData)
	for _, plaintext := range []string{"super-secret-password", "secret-key-material", "key-passphrase"} {
		if strings.Contains(text, plaintext) {
			t.Fatalf("业务数据文件中不应出现明文敏感信息：%s", plaintext)
		}
	}
	if !strings.Contains(text, "group: 生产环境") {
		t.Fatalf("业务数据文件中应保存服务器的分组信息：%s", text)
	}
	var dataDoc map[string]any
	if err := yaml.Unmarshal(rawData, &dataDoc); err != nil {
		t.Fatalf("业务数据文件应为合法 YAML：%v", err)
	}
	if _, ok := dataDoc["users"]; !ok {
		t.Fatalf("业务数据文件应包含 users 配置段：%s", text)
	}
	if _, ok := dataDoc["projects"]; !ok {
		t.Fatalf("业务数据文件应包含 projects 配置段：%s", text)
	}
	for _, key := range []string{"server", "log", "terminal"} {
		if _, ok := dataDoc[key]; ok {
			t.Fatalf("业务数据文件不应包含 %s 配置段：%s", key, text)
		}
	}

	rawConfig, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("读取配置文件失败：%v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(rawConfig, &doc); err != nil {
		t.Fatalf("配置文件应为合法 YAML：%v", err)
	}
	if _, ok := doc["log"]; !ok {
		t.Fatalf("配置文件应包含 log 配置段：%s", string(rawConfig))
	}
	for _, key := range []string{"users", "projects"} {
		if _, ok := doc[key]; ok {
			t.Fatalf("配置文件不应包含业务数据 %s 配置段：%s", key, string(rawConfig))
		}
	}

	for _, name := range []string{"config.yaml", "data.yaml"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("获取 %s 文件信息失败：%v", name, err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s 文件权限过宽：%o", name, info.Mode().Perm())
		}
	}

	// 重新打开，验证能够正确解密并还原配置。
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开配置失败：%v", err)
	}
	reopenedProject, err := reopened.GetProject(project.ID)
	if err != nil || reopenedProject.Name != "测试项目" {
		t.Fatalf("项目信息不正确：%+v，错误：%v", reopenedProject, err)
	}
	server, err := reopened.GetServer(project.ID, created.ID)
	if err != nil {
		t.Fatalf("读取服务器失败：%v", err)
	}
	account := server.DefaultAccount()
	if account == nil || account.Password != "super-secret-password" || server.Port != 2222 || server.Group != "生产环境" {
		t.Fatalf("服务器配置还原不正确：%+v", server)
	}
	restoredKeyServer, err := reopened.GetServer(project.ID, keyServer.ID)
	if err != nil {
		t.Fatalf("读取密钥服务器失败：%v", err)
	}
	restoredKeyAccount := restoredKeyServer.DefaultAccount()
	if restoredKeyAccount == nil || !strings.Contains(restoredKeyAccount.PrivateKey, "secret-key-material") || restoredKeyAccount.Passphrase != "key-passphrase" {
		t.Fatalf("私钥配置还原不正确：%+v", restoredKeyServer)
	}
}

func TestServerConfigDefaultsAndPersistence(t *testing.T) {
	store, dir := tempStore(t)
	if got := store.ServerConfig(); !reflect.DeepEqual(got, defaultServerConfig()) {
		t.Fatalf("默认服务配置不正确：%+v", got)
	}
	if err := store.Initialize("端口测试项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	configPath := filepath.Join(dir, "config.yaml")
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取配置文件失败：%v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析配置文件失败：%v", err)
	}
	serverSection, ok := doc["server"].(map[string]any)
	if !ok {
		t.Fatalf("配置文件缺少 server 段：%s", string(raw))
	}
	if serverSection["port"] != DefaultServerPort {
		t.Fatalf("默认服务端口写入不正确：%+v", serverSection)
	}
	authSection, ok := serverSection["auth"].(map[string]any)
	if !ok {
		t.Fatalf("配置文件缺少 server.auth 段：%s", string(raw))
	}
	if authSection["login_window_minutes"] != DefaultLoginWindowMinutes ||
		authSection["login_lock_minutes"] != DefaultLoginLockMinutes ||
		authSection["login_max_attempts"] != DefaultLoginMaxAttempts ||
		authSection["login_max_ip_attempts"] != DefaultLoginMaxIPAttempts {
		t.Fatalf("默认登录限流配置写入不正确：%+v", authSection)
	}
	if _, exists := doc["version"]; exists {
		t.Fatalf("配置文件不应再写入 version 字段：%s", string(raw))
	}

	// 手动修改服务端口、可信代理与登录限流配置后重新打开应生效
	serverSection["port"] = 9090
	serverSection["trusted_proxies"] = []string{"127.0.0.1", "10.0.0.0/8"}
	authSection["login_window_minutes"] = 8
	authSection["login_lock_minutes"] = 20
	authSection["login_max_attempts"] = 6
	authSection["login_max_ip_attempts"] = 12
	updated, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化测试配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入测试配置失败：%v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开配置失败：%v", err)
	}
	want := ServerConfig{
		Port:           9090,
		TrustedProxies: []string{"127.0.0.1", "10.0.0.0/8"},
		Auth: AuthConfig{
			LoginWindowMinutes: 8,
			LoginLockMinutes:   20,
			LoginMaxAttempts:   6,
			LoginMaxIPAttempts: 12,
		},
	}
	if got := reopened.ServerConfig(); !reflect.DeepEqual(got, want) {
		t.Fatalf("自定义服务配置未生效，期望 %+v，实际 %+v", want, got)
	}

	// 之后的其他配置修改不应覆盖手动设置的端口、可信代理与限流配置
	if _, err := reopened.AddProject("另一个项目", ""); err != nil {
		t.Fatalf("新增项目失败：%v", err)
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatalf("再次打开配置失败：%v", err)
	}
	if got := again.ServerConfig(); !reflect.DeepEqual(got, want) {
		t.Fatalf("保存业务配置后服务配置被覆盖，期望 %+v，实际 %+v", want, got)
	}

	// 缺少 server 段时应补齐默认配置并写回
	delete(doc, "server")
	updated, err = yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化无服务配置的配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入无服务配置的配置失败：%v", err)
	}
	normalized, err := Open(dir)
	if err != nil {
		t.Fatalf("打开无服务配置的配置失败：%v", err)
	}
	if got := normalized.ServerConfig(); !reflect.DeepEqual(got, defaultServerConfig()) {
		t.Fatalf("缺少 server 段时应使用默认配置，实际 %+v", got)
	}
	raw, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取补齐后的配置失败：%v", err)
	}
	if !strings.Contains(string(raw), "port: 8080") ||
		!strings.Contains(string(raw), "login_max_attempts: 10") ||
		!strings.Contains(string(raw), "login_max_ip_attempts: 15") ||
		!strings.Contains(string(raw), "login_lock_minutes: 10") {
		t.Fatalf("补齐后的配置文件应包含默认服务与登录限流配置：%s", string(raw))
	}

	// 非法端口应报错
	for _, port := range []int{-1, 65536} {
		doc["server"] = map[string]any{"port": port}
		updated, err = yaml.Marshal(doc)
		if err != nil {
			t.Fatalf("序列化非法服务配置失败：%v", err)
		}
		if err := os.WriteFile(configPath, updated, 0o600); err != nil {
			t.Fatalf("写入非法服务配置失败：%v", err)
		}
		if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "服务端口") {
			t.Fatalf("端口 %d 应返回校验错误，实际：%v", port, err)
		}
	}

	// 非法可信代理应报错
	doc["server"] = map[string]any{"port": 8080, "trusted_proxies": []string{"not-an-ip"}}
	updated, err = yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化非法代理配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入非法代理配置失败：%v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "可信代理地址无效") {
		t.Fatalf("非法可信代理应返回校验错误，实际：%v", err)
	}

	// 负数登录限流配置应报错
	doc["server"] = map[string]any{"port": 8080, "auth": map[string]any{"login_max_attempts": -1}}
	updated, err = yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化非法限流配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入非法限流配置失败：%v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "登录限流") {
		t.Fatalf("负数限流参数应返回校验错误，实际：%v", err)
	}
}

func TestLogConfigDefaultsAndPersistence(t *testing.T) {
	store, dir := tempStore(t)
	if got := store.LogConfig(); got != defaultLogConfig() {
		t.Fatalf("默认日志配置不正确：%+v", got)
	}
	if err := store.Initialize("日志测试项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	configPath := filepath.Join(dir, "config.yaml")
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取配置文件失败：%v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析配置文件失败：%v", err)
	}
	logSection, ok := doc["log"].(map[string]any)
	if !ok {
		t.Fatalf("配置文件缺少 log 段：%s", string(raw))
	}
	if logSection["dir"] != DefaultLogDir || logSection["retention_days"] != DefaultLogRetentionDays {
		t.Fatalf("默认日志配置写入不正确：%+v", logSection)
	}

	// 手动修改日志配置后重新打开应生效
	logSection["dir"] = "custom-logs"
	logSection["retention_days"] = 30
	updated, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化测试配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入测试配置失败：%v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开配置失败：%v", err)
	}
	want := LogConfig{Dir: "custom-logs", RetentionDays: 30}
	if got := reopened.LogConfig(); got != want {
		t.Fatalf("自定义日志配置未生效，期望 %+v，实际 %+v", want, got)
	}

	// 之后的其他配置修改不应覆盖手动设置的日志配置
	if _, err := reopened.AddProject("另一个项目", ""); err != nil {
		t.Fatalf("新增项目失败：%v", err)
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatalf("再次打开配置失败：%v", err)
	}
	if got := again.LogConfig(); got != want {
		t.Fatalf("保存业务配置后日志配置被覆盖，期望 %+v，实际 %+v", want, got)
	}

	// 缺少 log 段的旧 YAML 配置应自动补齐默认值并写回
	delete(doc, "log")
	updated, err = yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化无日志段的配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入无日志段的配置失败：%v", err)
	}
	normalized, err := Open(dir)
	if err != nil {
		t.Fatalf("打开无日志段的配置失败：%v", err)
	}
	if got := normalized.LogConfig(); got != defaultLogConfig() {
		t.Fatalf("缺少 log 段时应使用默认配置，实际 %+v", got)
	}
	raw, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取补齐后的配置失败：%v", err)
	}
	if !strings.Contains(string(raw), "retention_days: 90") {
		t.Fatalf("补齐后的配置文件应包含默认日志配置：%s", string(raw))
	}

	// 负数保留天数应报错
	logSection["retention_days"] = -1
	logSection["dir"] = "logs"
	doc["log"] = logSection
	updated, err = yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化非法日志配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入非法日志配置失败：%v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "日志保留天数") {
		t.Fatalf("负数日志保留天数应返回校验错误，实际：%v", err)
	}
}

func TestTerminalConfigDefaultsAndPersistence(t *testing.T) {
	store, dir := tempStore(t)
	if got := store.TerminalConfig(); got != defaultTerminalConfig() {
		t.Fatalf("默认终端配置不正确：%+v", got)
	}
	if got := store.TerminalConfig().MaxTabs; got != DefaultTerminalMaxTabs {
		t.Fatalf("默认最大终端标签数应为 %d，实际 %d", DefaultTerminalMaxTabs, got)
	}
	if got := store.TerminalConfig().MaxUploadSizeMB; got != DefaultTerminalMaxUploadSizeMB {
		t.Fatalf("默认单文件上传大小限制应为 %d MB，实际 %d MB", DefaultTerminalMaxUploadSizeMB, got)
	}
	if err := store.Initialize("终端配置测试项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	configPath := filepath.Join(dir, "config.yaml")
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取配置文件失败：%v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析配置文件失败：%v", err)
	}
	terminalSection, ok := doc["terminal"].(map[string]any)
	if !ok {
		t.Fatalf("配置文件缺少 terminal 段：%s", string(raw))
	}
	if terminalSection["max_tabs"] != DefaultTerminalMaxTabs {
		t.Fatalf("默认终端最大标签数写入不正确：%+v", terminalSection)
	}
	if terminalSection["max_upload_size_mb"] != DefaultTerminalMaxUploadSizeMB {
		t.Fatalf("默认终端单文件上传大小限制写入不正确：%+v", terminalSection)
	}

	// 手动修改终端最大标签数与上传大小上限后重新打开应生效
	terminalSection["max_tabs"] = MaxTerminalMaxTabs
	terminalSection["max_upload_size_mb"] = 1024
	updated, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化测试配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入测试配置失败：%v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开配置失败：%v", err)
	}
	want := TerminalConfig{MaxTabs: MaxTerminalMaxTabs, MaxUploadSizeMB: 1024}
	if got := reopened.TerminalConfig(); got != want {
		t.Fatalf("自定义终端配置未生效，期望 %+v，实际 %+v", want, got)
	}

	// 之后的其他配置修改不应覆盖手动设置的终端配置
	if _, err := reopened.AddProject("另一个项目", ""); err != nil {
		t.Fatalf("新增项目失败：%v", err)
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatalf("再次打开配置失败：%v", err)
	}
	if got := again.TerminalConfig(); got != want {
		t.Fatalf("保存业务配置后终端配置被覆盖，期望 %+v，实际 %+v", want, got)
	}

	// 缺少 terminal 段的旧 YAML 配置应自动补齐默认值并写回
	delete(doc, "terminal")
	updated, err = yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化无终端配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入无终端配置失败：%v", err)
	}
	normalized, err := Open(dir)
	if err != nil {
		t.Fatalf("打开无终端配置失败：%v", err)
	}
	if got := normalized.TerminalConfig(); got != defaultTerminalConfig() {
		t.Fatalf("缺少 terminal 段时应使用默认配置，实际 %+v", got)
	}
	raw, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取补齐后的配置失败：%v", err)
	}
	if !strings.Contains(string(raw), "max_tabs: 12") || !strings.Contains(string(raw), "max_upload_size_mb: 500") {
		t.Fatalf("补齐后的配置文件应包含默认终端配置：%s", string(raw))
	}

	// 超出范围的终端最大标签数应报错
	for _, maxTabs := range []int{-1, MaxTerminalMaxTabs + 1} {
		doc["terminal"] = map[string]any{"max_tabs": maxTabs}
		updated, err = yaml.Marshal(doc)
		if err != nil {
			t.Fatalf("序列化非法终端配置失败：%v", err)
		}
		if err := os.WriteFile(configPath, updated, 0o600); err != nil {
			t.Fatalf("写入非法终端配置失败：%v", err)
		}
		if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "终端最大标签数") {
			t.Fatalf("最大标签数 %d 应返回校验错误，实际：%v", maxTabs, err)
		}
	}

	// 负数的上传大小限制应报错
	doc["terminal"] = map[string]any{"max_tabs": 12, "max_upload_size_mb": -1}
	updated, err = yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化非法上传限制配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入非法上传限制配置失败：%v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "上传大小限制") {
		t.Fatalf("负数上传大小限制应返回校验错误，实际：%v", err)
	}
}

func TestProjectExchangeConfigDefaultsAndPersistence(t *testing.T) {
	store, dir := tempStore(t)
	if got := store.ProjectExchangeConfig(); got != defaultProjectExchangeConfig() {
		t.Fatalf("默认项目迁移包配置不正确：%+v", got)
	}
	if got := store.ProjectExchangeConfig().MaxPackageMB; got != 16 {
		t.Fatalf("默认项目迁移包大小限制应为 16 MB，实际：%d", got)
	}
	if err := store.Initialize("迁移配置测试项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	configPath := filepath.Join(dir, "config.yaml")
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取配置文件失败：%v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析配置文件失败：%v", err)
	}
	exchangeSection, ok := doc["project_exchange"].(map[string]any)
	if !ok {
		t.Fatalf("配置文件缺少 project_exchange 段：%s", string(raw))
	}
	if exchangeSection["max_package_mb"] != DefaultProjectExchangeMaxPackageMB {
		t.Fatalf("默认项目迁移包大小限制写入不正确：%+v", exchangeSection)
	}

	// 手动修改项目迁移包大小限制后重新打开应生效。
	exchangeSection["max_package_mb"] = 64
	updated, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化测试配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入测试配置失败：%v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开配置失败：%v", err)
	}
	want := ProjectExchangeConfig{MaxPackageMB: 64}
	if got := reopened.ProjectExchangeConfig(); got != want {
		t.Fatalf("自定义项目迁移包配置未生效，期望 %+v，实际 %+v", want, got)
	}

	// 保存业务数据不应覆盖手动设置的项目迁移包配置。
	if _, err := reopened.AddProject("另一个项目", ""); err != nil {
		t.Fatalf("新增项目失败：%v", err)
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatalf("再次打开配置失败：%v", err)
	}
	if got := again.ProjectExchangeConfig(); got != want {
		t.Fatalf("保存业务数据后项目迁移包配置被覆盖，期望 %+v，实际 %+v", want, got)
	}

	// 缺少 project_exchange 段的配置应自动补齐默认值并写回。
	delete(doc, "project_exchange")
	updated, err = yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化无项目迁移包配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入无项目迁移包配置失败：%v", err)
	}
	normalized, err := Open(dir)
	if err != nil {
		t.Fatalf("打开无项目迁移包配置失败：%v", err)
	}
	if got := normalized.ProjectExchangeConfig(); got != defaultProjectExchangeConfig() {
		t.Fatalf("缺少 project_exchange 段时应使用默认配置，实际 %+v", got)
	}
	raw, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取补齐后的配置失败：%v", err)
	}
	if !strings.Contains(string(raw), "max_package_mb: 16") {
		t.Fatalf("补齐后的配置文件应包含默认项目迁移包配置：%s", string(raw))
	}

	// 负数大小限制应报错。
	doc["project_exchange"] = map[string]any{"max_package_mb": -1}
	updated, err = yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化非法项目迁移包配置失败：%v", err)
	}
	if err := os.WriteFile(configPath, updated, 0o600); err != nil {
		t.Fatalf("写入非法项目迁移包配置失败：%v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "项目迁移包大小限制") {
		t.Fatalf("负数项目迁移包大小限制应返回校验错误，实际：%v", err)
	}
}

func TestServerCRUDAndProjectIsolation(t *testing.T) {
	store, _, project := initializedStore(t)
	otherProject, err := store.AddProject("另一个项目", "")
	if err != nil {
		t.Fatalf("新增项目失败：%v", err)
	}

	created, err := store.CreateServer(project.ID, ServerInput{
		Name:  "节点一",
		Group: " 数据库 ",
		Host:  "192.0.2.1",
		Port:  22,
	}, ServerAccountInput{
		Username: "root",
		AuthType: AuthPassword,
		Password: "password-1",
	})
	if err != nil {
		t.Fatalf("创建失败：%v", err)
	}
	if created.Port != 22 || created.Group != "数据库" || created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("创建结果不正确：%+v", created)
	}
	if _, err := store.GetServer(otherProject.ID, created.ID); err != ErrServerNotFound {
		t.Fatalf("不应能跨项目读取服务器，实际错误：%v", err)
	}
	if _, err := store.CreateServer("不存在的项目", ServerInput{
		Name: "节点",
		Host: "192.0.2.1",
		Port: 22,
	}, ServerAccountInput{
		Username: "root",
		AuthType: AuthPassword,
		Password: "password",
	}); err != ErrProjectNotFound {
		t.Fatalf("为不存在的项目创建服务器应返回 ErrProjectNotFound，实际：%v", err)
	}

	updated, err := store.UpdateServer(project.ID, created.ID, ServerInput{
		Name:        "节点一（已修改）",
		Group:       " 核心服务 ",
		Host:        "192.0.2.2",
		Port:        2200,
		Description: "修改后的备注",
	}, created.DefaultAccountID)
	if err != nil {
		t.Fatalf("修改失败：%v", err)
	}
	if updated.Name != "节点一（已修改）" || updated.Group != "核心服务" || updated.Host != "192.0.2.2" || updated.Description != "修改后的备注" {
		t.Fatalf("修改结果不正确：%+v", updated)
	}
	updatedAccount, err := store.UpdateServerAccount(project.ID, created.ID, created.DefaultAccountID, ServerAccountInput{
		Username:   "ops",
		AuthType:   AuthPrivateKey,
		PrivateKey: "PRIVATE-KEY",
	})
	if err != nil {
		t.Fatalf("修改账号失败：%v", err)
	}
	if updatedAccount.Username != "ops" || updatedAccount.Password != "" || updatedAccount.PrivateKey != "PRIVATE-KEY" {
		t.Fatalf("账号修改结果不正确：%+v", updatedAccount)
	}

	if err := store.SetHostKeyFingerprint(project.ID, created.ID, "SHA256:abc"); err != nil {
		t.Fatalf("记录主机指纹失败：%v", err)
	}
	server, _ := store.GetServer(project.ID, created.ID)
	if server.HostKeyFingerprint != "SHA256:abc" {
		t.Fatalf("主机指纹未保存：%+v", server)
	}
	if err := store.ClearHostKeyFingerprint(project.ID, created.ID); err != nil {
		t.Fatalf("清除主机指纹失败：%v", err)
	}
	server, _ = store.GetServer(project.ID, created.ID)
	if server.HostKeyFingerprint != "" {
		t.Fatal("主机指纹应已清除")
	}

	if err := store.DeleteServer(project.ID, created.ID); err != nil {
		t.Fatalf("删除失败：%v", err)
	}
	if _, err := store.GetServer(project.ID, created.ID); err != ErrServerNotFound {
		t.Fatalf("删除后应返回 ErrServerNotFound，实际：%v", err)
	}
	if err := store.DeleteServer(project.ID, created.ID); err != ErrServerNotFound {
		t.Fatalf("重复删除应返回 ErrServerNotFound，实际：%v", err)
	}

	// 删除项目时应一并删除其服务器配置。
	keep, err := store.CreateServer(otherProject.ID, ServerInput{
		Name: "保留检查",
		Host: "192.0.2.9",
		Port: 22,
	}, ServerAccountInput{
		Username: "root",
		AuthType: AuthPassword,
		Password: "password",
	})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	if err := store.DeleteProject(otherProject.ID); err != nil {
		t.Fatalf("删除项目失败：%v", err)
	}
	if _, err := store.GetServer(otherProject.ID, keep.ID); err != ErrProjectNotFound {
		t.Fatalf("删除项目后其服务器应不可访问，实际错误：%v", err)
	}
}

func TestServerValidation(t *testing.T) {
	store, _, project := initializedStore(t)
	base := ServerInput{Name: "节点", Host: "192.0.2.1", Port: 22}
	baseAccount := ServerAccountInput{Username: "root", AuthType: AuthPassword, Password: "password"}
	cases := []struct {
		name      string
		modify    func(*ServerInput)
		modifyAcc func(*ServerAccountInput)
	}{
		{"空名称", func(in *ServerInput) { in.Name = " " }, nil},
		{"空主机", func(in *ServerInput) { in.Host = "" }, nil},
		{"主机含空格", func(in *ServerInput) { in.Host = "192.0.2.1 x" }, nil},
		{"端口过小", func(in *ServerInput) { in.Port = -1 }, nil},
		{"端口过大", func(in *ServerInput) { in.Port = 70000 }, nil},
		{"空用户名", nil, func(in *ServerAccountInput) { in.Username = "" }},
		{"非法认证方式", nil, func(in *ServerAccountInput) { in.AuthType = "unknown" }},
		{"缺少密码", nil, func(in *ServerAccountInput) { in.Password = "" }},
		{"缺少私钥", nil, func(in *ServerAccountInput) {
			in.AuthType = AuthPrivateKey
			in.Password = ""
		}},
		{"分组过长", func(in *ServerInput) { in.Group = strings.Repeat("组", 65) }, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := base
			account := baseAccount
			if tc.modify != nil {
				tc.modify(&input)
			}
			if tc.modifyAcc != nil {
				tc.modifyAcc(&account)
			}
			if _, err := store.CreateServer(project.ID, input, account); err == nil {
				t.Fatal("期望校验失败，但创建成功")
			}
		})
	}
	if _, err := store.CreateServer(project.ID, ServerInput{
		Name:  "分组过长节点",
		Group: strings.Repeat("组", 65),
		Host:  "192.0.2.1",
		Port:  22,
	}, baseAccount); err == nil || !strings.Contains(err.Error(), "分组名称不能超过 64 个字符") {
		t.Fatalf("分组过长应提示中文校验错误，实际：%v", err)
	}
}

func TestUserManagementAndLastAdmin(t *testing.T) {
	store, _, _ := initializedStore(t)
	admin, _ := store.Authenticate("admin", "admin1234")

	member, err := store.AddUser("member", "member1234", RoleMember)
	if err != nil {
		t.Fatalf("添加成员失败：%v", err)
	}
	if _, err := store.AddUser("member", "another1234", RoleMember); err != ErrUsernameExists {
		t.Fatalf("重复用户名应返回 ErrUsernameExists，实际：%v", err)
	}
	if _, err := store.Authenticate("member", "member1234"); err != nil {
		t.Fatalf("成员登录失败：%v", err)
	}
	if err := store.ResetPassword(member.ID, "newpass1234"); err != nil {
		t.Fatalf("重置密码失败：%v", err)
	}
	if _, err := store.Authenticate("member", "newpass1234"); err != nil {
		t.Fatalf("重置密码后登录失败：%v", err)
	}
	if err := store.SetUserRole(member.ID, RoleAdmin); err != nil {
		t.Fatalf("设置管理员失败：%v", err)
	}
	users := store.ListUsers()
	if len(users) != 2 {
		t.Fatalf("用户数量不正确：%d", len(users))
	}
	for _, user := range users {
		if user.PasswordHash != "" {
			t.Fatal("用户列表不应暴露密码哈希")
		}
	}
	if err := store.SetUserRole(admin.ID, RoleMember); err != nil {
		t.Fatalf("降级管理员失败：%v", err)
	}
	// 此时 member 是唯一管理员，不能再降级或删除。
	if err := store.SetUserRole(member.ID, RoleMember); err != ErrLastAdmin {
		t.Fatalf("降级最后一名管理员应失败，实际：%v", err)
	}
	if err := store.DeleteUser(member.ID); err != ErrLastAdmin {
		t.Fatalf("删除最后一名管理员应失败，实际：%v", err)
	}
	if err := store.DeleteUser(admin.ID); err != nil {
		t.Fatalf("删除普通用户失败：%v", err)
	}
	if err := store.DeleteUser("不存在的用户"); err != ErrUserNotFound {
		t.Fatalf("删除不存在用户应返回 ErrUserNotFound，实际：%v", err)
	}
}

func TestProjectAccessControl(t *testing.T) {
	store, dir, first := initializedStore(t)
	admin, err := store.Authenticate("admin", "admin1234")
	if err != nil {
		t.Fatalf("管理员登录失败：%v", err)
	}
	member1, err := store.AddUser("member1", "member1234", RoleMember)
	if err != nil {
		t.Fatalf("添加成员 1 失败：%v", err)
	}
	member2, err := store.AddUser("member2", "member1234", RoleMember)
	if err != nil {
		t.Fatalf("添加成员 2 失败：%v", err)
	}
	admin2, err := store.AddUser("admin2", "admin1234", RoleAdmin)
	if err != nil {
		t.Fatalf("添加管理员 2 失败：%v", err)
	}

	// 初始化生成的第一个项目默认不授权普通成员。
	if len(first.AllowedUsers) != 0 {
		t.Fatalf("初始项目不应包含允许访问用户：%+v", first.AllowedUsers)
	}
	if store.CanAccessProject(admin, first.ID) != true {
		t.Fatal("管理员应始终可以访问项目")
	}
	if store.CanAccessProject(member1, first.ID) {
		t.Fatal("未授权成员不应访问初始项目")
	}

	second, err := store.AddProjectWithAccess("第二项目", "带访问授权", []string{member1.ID, " " + member1.ID + " ", ""})
	if err != nil {
		t.Fatalf("新增带授权项目失败：%v", err)
	}
	if got := second.AllowedUsers; len(got) != 1 || got[0] != member1.ID {
		t.Fatalf("授权用户应去重并去除空白，实际：%+v", got)
	}
	// 不存在或非普通成员的用户 ID 不能写入授权列表。
	if _, err := store.AddProjectWithAccess("无效授权项目", "", []string{"不存在的用户"}); err == nil || !strings.Contains(err.Error(), "普通成员") {
		t.Fatalf("不存在的授权用户应校验失败，实际：%v", err)
	}
	if _, err := store.AddProjectWithAccess("管理员授权项目", "", []string{admin2.ID}); err == nil || !strings.Contains(err.Error(), "普通成员") {
		t.Fatalf("管理员不应被加入允许用户列表，实际：%v", err)
	}
	if got := len(store.ListProjects()); got != 2 {
		t.Fatalf("校验失败的创建不应写入项目，实际项目数：%d", got)
	}

	if err := store.UpdateProjectWithAccess(first.ID, first.Name, first.Description, []string{member1.ID, member2.ID, member1.ID}); err != nil {
		t.Fatalf("更新项目授权失败：%v", err)
	}
	updatedFirst, err := store.GetProject(first.ID)
	if err != nil {
		t.Fatalf("读取更新后的项目失败：%v", err)
	}
	if got := updatedFirst.AllowedUsers; len(got) != 2 || got[0] != member1.ID || got[1] != member2.ID {
		t.Fatalf("项目授权更新结果不正确：%+v", got)
	}

	// 管理员始终访问全部项目；普通成员仅访问授权列表包含自己的项目。
	for _, user := range []*User{admin, admin2} {
		if !store.CanAccessProject(user, first.ID) || !store.CanAccessProject(user, second.ID) {
			t.Fatalf("管理员 %s 应能访问全部项目", user.Username)
		}
		if got := store.ListProjectsForUser(user); len(got) != 2 {
			t.Fatalf("管理员 %s 应看到全部 2 个项目，实际 %d 个", user.Username, len(got))
		}
	}
	if !store.CanAccessProject(member1, first.ID) || !store.CanAccessProject(member1, second.ID) {
		t.Fatal("成员 1 应能访问被授权的两个项目")
	}
	if !store.CanAccessProject(member2, first.ID) || store.CanAccessProject(member2, second.ID) {
		t.Fatal("成员 2 应只能访问第一个项目")
	}
	if got := store.ListProjectsForUser(member1); len(got) != 2 {
		t.Fatalf("成员 1 应看到 2 个项目，实际 %d 个", len(got))
	}
	if got := store.ListProjectsForUser(member2); len(got) != 1 || got[0].ID != first.ID {
		t.Fatalf("成员 2 应只看到第一个项目，实际：%+v", got)
	}
	member3, err := store.AddUser("member3", "member1234", RoleMember)
	if err != nil {
		t.Fatalf("添加成员 3 失败：%v", err)
	}
	if store.CanAccessProject(member3, first.ID) || len(store.ListProjectsForUser(member3)) != 0 {
		t.Fatal("未授权的新成员不应看到或访问任何项目")
	}
	if store.CanAccessProject(member1, "不存在的项目") {
		t.Fatal("不存在的项目不应判定为可访问")
	}
	if store.CanAccessProject(nil, first.ID) {
		t.Fatal("空用户不应判定为可访问")
	}

	// 授权信息应随项目持久化到 YAML。
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开配置失败：%v", err)
	}
	reopenedFirst, _ := reopened.GetProject(first.ID)
	reopenedSecond, _ := reopened.GetProject(second.ID)
	if len(reopenedFirst.AllowedUsers) != 2 || len(reopenedSecond.AllowedUsers) != 1 || reopenedSecond.AllowedUsers[0] != member1.ID {
		t.Fatalf("项目授权未正确持久化：first=%+v second=%+v", reopenedFirst.AllowedUsers, reopenedSecond.AllowedUsers)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "data.yaml"))
	if err != nil {
		t.Fatalf("读取业务数据文件失败：%v", err)
	}
	if !strings.Contains(string(raw), "allowed_users:") {
		t.Fatalf("业务数据文件应包含 allowed_users 字段：%s", string(raw))
	}

	// 更新名称与描述但未传授权时，兼容方法应保留原授权。
	if err := store.UpdateProject(second.ID, "第二项目（新）", "新描述"); err != nil {
		t.Fatalf("兼容更新项目失败：%v", err)
	}
	kept, _ := store.GetProject(second.ID)
	if len(kept.AllowedUsers) != 1 || kept.AllowedUsers[0] != member1.ID {
		t.Fatalf("UpdateProject 应保留原访问授权，实际：%+v", kept.AllowedUsers)
	}

	// 成员升级为管理员后应清理其在项目中的授权，降级后不会意外恢复旧权限。
	if err := store.SetUserRole(member1.ID, RoleAdmin); err != nil {
		t.Fatalf("升级成员 1 为管理员失败：%v", err)
	}
	afterPromote, _ := store.GetProject(second.ID)
	if len(afterPromote.AllowedUsers) != 0 {
		t.Fatalf("升级为管理员后应清理项目授权记录，实际：%+v", afterPromote.AllowedUsers)
	}
	if err := store.SetUserRole(member1.ID, RoleMember); err != nil {
		t.Fatalf("降级成员 1 为成员失败：%v", err)
	}
	if store.CanAccessProject(member1, second.ID) {
		t.Fatal("降级后的成员不应意外恢复升级前的项目授权")
	}

	// 删除用户时应同步清理各项目中的授权记录。
	if err := store.UpdateProjectWithAccess(second.ID, kept.Name, kept.Description, []string{member1.ID, member2.ID}); err != nil {
		t.Fatalf("重新授权失败：%v", err)
	}
	if err := store.DeleteUser(member1.ID); err != nil {
		t.Fatalf("删除成员 1 失败：%v", err)
	}
	afterDelete, _ := store.GetProject(second.ID)
	if len(afterDelete.AllowedUsers) != 1 || afterDelete.AllowedUsers[0] != member2.ID {
		t.Fatalf("删除用户后应清理其项目授权，实际：%+v", afterDelete.AllowedUsers)
	}
	if got := store.ListProjectsForUser(member1); len(got) != 0 {
		t.Fatalf("已删除用户不应再看到任何项目，实际：%+v", got)
	}
}

func TestConcurrentUpdates(t *testing.T) {
	store, _, project := initializedStore(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = store.CreateServer(project.ID, ServerInput{
				Name: "并发节点",
				Host: "192.0.2.1",
				Port: 22,
			}, ServerAccountInput{
				Username: "root",
				AuthType: AuthPassword,
				Password: "password",
			})
		}()
	}
	wg.Wait()
	servers, err := store.ListServers(project.ID)
	if err != nil {
		t.Fatalf("读取服务器列表失败：%v", err)
	}
	if got := len(servers); got != 8 {
		t.Fatalf("并发创建后服务器数量应为 8，实际：%d", got)
	}
}

func TestUpdateServerClearsFingerprintAtomically(t *testing.T) {
	store, _, project := initializedStore(t)
	created, err := store.CreateServer(project.ID, ServerInput{
		Name: "业务节点",
		Host: "192.0.2.10",
		Port: 22,
	}, ServerAccountInput{
		Username: "root",
		AuthType: AuthPassword,
		Password: "secret",
	})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	const fingerprint = "SHA256:testfingerprint"
	if err := store.SetHostKeyFingerprint(project.ID, created.ID, fingerprint); err != nil {
		t.Fatalf("记录指纹失败：%v", err)
	}

	// 仅修改名称与备注时应保留原有主机密钥指纹。
	updated, err := store.UpdateServer(project.ID, created.ID, ServerInput{
		Name:        "业务节点（重命名）",
		Host:        "192.0.2.10",
		Port:        22,
		Description: "仅修改备注",
	}, created.DefaultAccountID)
	if err != nil {
		t.Fatalf("更新服务器失败：%v", err)
	}
	if updated.HostKeyFingerprint != fingerprint {
		t.Fatalf("主机与端口未变化时应保留指纹，实际：%q", updated.HostKeyFingerprint)
	}

	// 修改端口时应在同一事务内自动清除指纹并持久化。
	updated, err = store.UpdateServer(project.ID, created.ID, ServerInput{
		Name: "业务节点（改端口）",
		Host: "192.0.2.10",
		Port: 2222,
	}, created.DefaultAccountID)
	if err != nil {
		t.Fatalf("更新端口失败：%v", err)
	}
	if updated.HostKeyFingerprint != "" {
		t.Fatalf("端口变更后应自动清除指纹，实际：%q", updated.HostKeyFingerprint)
	}
	reloaded, err := store.GetServer(project.ID, created.ID)
	if err != nil {
		t.Fatalf("重新读取服务器失败：%v", err)
	}
	if reloaded.HostKeyFingerprint != "" {
		t.Fatalf("重新读取后指纹应为空，实际：%q", reloaded.HostKeyFingerprint)
	}

	// 重新记录指纹后仅修改主机地址也应自动清除指纹。
	if err := store.SetHostKeyFingerprint(project.ID, created.ID, fingerprint); err != nil {
		t.Fatalf("重新记录指纹失败：%v", err)
	}
	updated, err = store.UpdateServer(project.ID, created.ID, ServerInput{
		Name: "业务节点（改地址）",
		Host: "192.0.2.11",
		Port: 2222,
	}, created.DefaultAccountID)
	if err != nil {
		t.Fatalf("更新主机地址失败：%v", err)
	}
	if updated.HostKeyFingerprint != "" {
		t.Fatalf("主机地址变更后应自动清除指纹，实际：%q", updated.HostKeyFingerprint)
	}
}

func TestCloneConfigIsolation(t *testing.T) {
	original := &Config{
		Server:   ServerConfig{Port: 9090},
		Log:      LogConfig{Dir: "logs", RetentionDays: 30},
		Terminal: TerminalConfig{MaxTabs: 6},
		Users: []*User{
			{ID: "u1", Username: "admin", PasswordHash: "hash", Role: RoleAdmin},
		},
		Projects: []*Project{
			{
				ID:           "p1",
				Name:         "默认项目",
				AllowedUsers: []string{"m1"},
				Servers: []*Server{
					{ID: "s1", Name: "节点1", Host: "127.0.0.1", Port: 22},
				},
			},
		},
	}

	copied := clone(original)
	copied.Users[0].Username = "changed"
	copied.Projects[0].AllowedUsers[0] = "m2"
	copied.Projects[0].Servers[0].Name = "节点已修改"

	if original.Users[0].Username != "admin" {
		t.Fatalf("修改拷贝的用户不应影响原对象，实际：%q", original.Users[0].Username)
	}
	if original.Projects[0].AllowedUsers[0] != "m1" {
		t.Fatalf("修改拷贝的项目授权不应影响原对象，实际：%q", original.Projects[0].AllowedUsers[0])
	}
	if original.Projects[0].Servers[0].Name != "节点1" {
		t.Fatalf("修改拷贝的服务器不应影响原对象，实际：%q", original.Projects[0].Servers[0].Name)
	}
}

func TestSplitFilesCreatedAndMutationsOnlyWriteData(t *testing.T) {
	store, dir := tempStore(t)
	for _, name := range []string{"config.yaml", "data.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("仅打开空数据目录时不应生成 %s，实际错误：%v", name, err)
		}
	}
	if store.ConfigPath() != filepath.Join(dir, "config.yaml") {
		t.Fatalf("配置文件路径不正确：%s", store.ConfigPath())
	}
	if store.DataPath() != filepath.Join(dir, "data.yaml") {
		t.Fatalf("数据文件路径不正确：%s", store.DataPath())
	}

	if err := store.Initialize("拆分测试项目", "项目描述", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	for _, name := range []string{"config.yaml", "data.yaml", "secret.key"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("初始化后应生成 %s：%v", name, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s 权限应为 0600，实际：%o", name, info.Mode().Perm())
		}
	}

	configBefore, err := os.ReadFile(store.ConfigPath())
	if err != nil {
		t.Fatalf("读取配置文件失败：%v", err)
	}
	dataBefore, err := os.ReadFile(store.DataPath())
	if err != nil {
		t.Fatalf("读取数据文件失败：%v", err)
	}
	var configDoc map[string]any
	if err := yaml.Unmarshal(configBefore, &configDoc); err != nil {
		t.Fatalf("配置文件应为合法 YAML：%v", err)
	}
	for _, key := range []string{"server", "log", "terminal"} {
		if _, ok := configDoc[key]; !ok {
			t.Fatalf("配置文件缺少 %s 配置段：%s", key, string(configBefore))
		}
	}
	for _, key := range []string{"users", "projects"} {
		if _, ok := configDoc[key]; ok {
			t.Fatalf("配置文件不应包含业务数据 %s 配置段：%s", key, string(configBefore))
		}
	}
	var dataDoc map[string]any
	if err := yaml.Unmarshal(dataBefore, &dataDoc); err != nil {
		t.Fatalf("数据文件应为合法 YAML：%v", err)
	}
	for _, key := range []string{"users", "projects"} {
		if _, ok := dataDoc[key]; !ok {
			t.Fatalf("数据文件缺少 %s 配置段：%s", key, string(dataBefore))
		}
	}
	for _, key := range []string{"server", "log", "terminal"} {
		if _, ok := dataDoc[key]; ok {
			t.Fatalf("数据文件不应包含静态配置 %s 配置段：%s", key, string(dataBefore))
		}
	}

	member, err := store.AddUser("member", "member1234", RoleMember)
	if err != nil {
		t.Fatalf("新增成员失败：%v", err)
	}
	project, err := store.AddProjectWithAccess("带服务器项目", "", []string{member.ID})
	if err != nil {
		t.Fatalf("新增项目失败：%v", err)
	}
	if _, err := store.CreateServer(project.ID, ServerInput{
		Name: "业务节点",
		Host: "192.0.2.20",
		Port: 22,
	}, ServerAccountInput{
		Username: "root",
		AuthType: AuthPassword,
		Password: "secret-password",
	}); err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}

	configAfter, err := os.ReadFile(store.ConfigPath())
	if err != nil {
		t.Fatalf("读取修改后的配置文件失败：%v", err)
	}
	if string(configAfter) != string(configBefore) {
		t.Fatalf("修改业务数据不应改写 config.yaml\n修改前：%s\n修改后：%s", string(configBefore), string(configAfter))
	}
	dataAfter, err := os.ReadFile(store.DataPath())
	if err != nil {
		t.Fatalf("读取修改后的数据文件失败：%v", err)
	}
	if string(dataAfter) == string(dataBefore) {
		t.Fatal("修改业务数据后 data.yaml 应更新")
	}
	if strings.Contains(string(dataAfter), "secret-password") {
		t.Fatalf("data.yaml 中不应出现明文密码：%s", string(dataAfter))
	}

	// 手动修改 config.yaml 后重新打开应立即生效，且后续修改业务数据不会覆盖静态配置。
	manualConfig := strings.Replace(string(configBefore), "port: 8080", "port: 9123", 1)
	if manualConfig == string(configBefore) {
		t.Fatalf("未找到默认服务端口配置：%s", string(configBefore))
	}
	if err := os.WriteFile(store.ConfigPath(), []byte(manualConfig), 0o600); err != nil {
		t.Fatalf("写入手动配置失败：%v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开配置失败：%v", err)
	}
	if got := reopened.ServerConfig().Port; got != 9123 {
		t.Fatalf("手动修改的服务端口未生效：%d", got)
	}
	if _, err := reopened.AddProject("再次写入项目", ""); err != nil {
		t.Fatalf("新增项目失败：%v", err)
	}
	afterUpdateConfig, err := os.ReadFile(reopened.ConfigPath())
	if err != nil {
		t.Fatalf("读取配置文件失败：%v", err)
	}
	if string(afterUpdateConfig) != manualConfig {
		t.Fatalf("修改业务数据覆盖了手动修改的 config.yaml\n期望：%s\n实际：%s", manualConfig, string(afterUpdateConfig))
	}
}

func TestOldMergedConfigNotSupported(t *testing.T) {
	dir := t.TempDir()
	oldConfig := `server:
  port: 8181
users:
  - id: old-user
    username: admin
    password_hash: old-hash
    role: admin
projects: []
`
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(oldConfig), 0o600); err != nil {
		t.Fatalf("写入旧版合并配置失败：%v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "解析配置文件失败") {
		t.Fatalf("旧版合并配置应被拒绝解析，实际：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "data.yaml")); !os.IsNotExist(err) {
		t.Fatalf("不应再自动生成 data.yaml，实际错误：%v", err)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取原配置文件失败：%v", err)
	}
	if string(raw) != oldConfig {
		t.Fatal("解析失败时不应改写原 config.yaml")
	}
	backups, err := filepath.Glob(filepath.Join(dir, "config.yaml.legacy-*.bak"))
	if err != nil {
		t.Fatalf("查找旧配置备份失败：%v", err)
	}
	if len(backups) != 0 {
		t.Fatalf("不应再生成旧配置备份，实际：%v", backups)
	}
}

func TestInvalidOrEmptyDataFileRejected(t *testing.T) {
	_, dir, _ := initializedStore(t)
	dataPath := filepath.Join(dir, "data.yaml")
	if err := os.WriteFile(dataPath, nil, 0o600); err != nil {
		t.Fatalf("写入空数据文件失败：%v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "数据文件为空") {
		t.Fatalf("空 data.yaml 应返回明确错误，实际：%v", err)
	}
	if err := os.WriteFile(dataPath, []byte("users: [broken\n"), 0o600); err != nil {
		t.Fatalf("写入损坏的数据文件失败：%v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "解析数据文件失败") {
		t.Fatalf("损坏的 data.yaml 应返回解析错误，实际：%v", err)
	}
}

func TestMissingConfigFileRestoredWhenDataExists(t *testing.T) {
	_, dir, project := initializedStore(t)
	if err := os.Remove(filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatalf("删除 config.yaml 失败：%v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("缺少 config.yaml 时打开失败：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatalf("data.yaml 存在时应自动补回 config.yaml：%v", err)
	}
	if got := reopened.ServerConfig(); !reflect.DeepEqual(got, defaultServerConfig()) {
		t.Fatalf("补回的 config.yaml 应使用默认服务配置，实际：%+v", got)
	}
	found, err := reopened.GetProject(project.ID)
	if err != nil || found.Name != "测试项目" {
		t.Fatalf("补回配置文件后业务数据不应丢失：%+v，错误：%v", found, err)
	}
}

func TestUsernameCaseInsensitiveUniquenessAndLogin(t *testing.T) {
	store, _, _ := initializedStore(t)
	if _, err := store.AddUser("Member", "member1234", RoleMember); err != nil {
		t.Fatalf("添加成员失败：%v", err)
	}
	// 大小写不同的同名用户应被视为重复。
	if _, err := store.AddUser("member", "other1234", RoleMember); err != ErrUsernameExists {
		t.Fatalf("大小写不同的重复用户名应返回 ErrUsernameExists，实际：%v", err)
	}
	// 登录应不区分大小写。
	user, err := store.Authenticate("MEMBER", "member1234")
	if err != nil || user == nil || user.Username != "Member" {
		t.Fatalf("大小写不同的用户名应能登录，实际 user=%+v err=%v", user, err)
	}
}

func TestServerFieldValidationExtends(t *testing.T) {
	store, _, project := initializedStore(t)
	base := ServerInput{Name: "节点", Host: "192.0.2.1", Port: 22}
	baseAccount := ServerAccountInput{Username: "root", AuthType: AuthPassword, Password: "password"}
	cases := []struct {
		name      string
		modify    func(*ServerInput)
		modifyAcc func(*ServerAccountInput)
	}{
		{"用户名过长", nil, func(in *ServerAccountInput) { in.Username = strings.Repeat("u", 129) }},
		{"密码过长", nil, func(in *ServerAccountInput) { in.Password = strings.Repeat("p", 257) }},
		{"私钥过大", nil, func(in *ServerAccountInput) {
			in.AuthType = AuthPrivateKey
			in.Password = ""
			in.PrivateKey = strings.Repeat("k", maxPrivateKeyBytes+1)
		}},
		{"口令过长", nil, func(in *ServerAccountInput) {
			in.AuthType = AuthPrivateKey
			in.Password = ""
			in.PrivateKey = "key"
			in.Passphrase = strings.Repeat("x", 257)
		}},
		{"名称含控制字符", func(in *ServerInput) { in.Name = "节点\n伪造" }, nil},
		{"名称含行分隔符", func(in *ServerInput) { in.Name = "节点\u2028伪造" }, nil},
		{"主机含控制字符", func(in *ServerInput) { in.Host = "192.0.2.1\x1b" }, nil},
		{"备注含控制字符", func(in *ServerInput) { in.Description = "备注\r伪造" }, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := base
			account := baseAccount
			if tc.modify != nil {
				tc.modify(&input)
			}
			if tc.modifyAcc != nil {
				tc.modifyAcc(&account)
			}
			if _, err := store.CreateServer(project.ID, input, account); err == nil {
				t.Fatal("期望校验失败，但创建成功")
			}
		})
	}
	if _, err := store.AddProject("项目\n注入", ""); err == nil {
		t.Fatal("项目名称包含控制字符应被拒绝")
	}
	// 密码认证时应清理表单附带的无关私钥与口令，避免无用凭据入库。
	created, err := store.CreateServer(project.ID, ServerInput{
		Name: "清理无关字段", Host: "192.0.2.60", Port: 22,
	}, ServerAccountInput{
		Username: "root", AuthType: AuthPassword, Password: "password",
		PrivateKey: "unused-key", Passphrase: "unused-passphrase",
	})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	account := created.DefaultAccount()
	if account == nil || account.PrivateKey != "" || account.Passphrase != "" {
		t.Fatalf("密码认证不应保存私钥与口令：%+v", account)
	}
}

func TestRecordHostKeyFingerprintOnlyWritesWhenEmpty(t *testing.T) {
	store, _, project := initializedStore(t)
	server, err := store.CreateServer(project.ID, ServerInput{
		Name: "节点", Host: "192.0.2.1", Port: 22,
	}, ServerAccountInput{
		Username: "root", AuthType: AuthPassword, Password: "password",
	})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	current, recorded, err := store.RecordHostKeyFingerprint(project.ID, server.ID, "SHA256:first")
	if err != nil || !recorded || current != "SHA256:first" {
		t.Fatalf("首次记录指纹应成功：current=%q recorded=%v err=%v", current, recorded, err)
	}
	current, recorded, err = store.RecordHostKeyFingerprint(project.ID, server.ID, "SHA256:second")
	if err != nil || recorded || current != "SHA256:first" {
		t.Fatalf("已有指纹时不应覆盖：current=%q recorded=%v err=%v", current, recorded, err)
	}
}

func TestValidatePasswordByteLimit(t *testing.T) {
	if err := validatePassword(strings.Repeat("a", 72)); err != nil {
		t.Fatalf("72 字节密码应被允许，实际：%v", err)
	}
	if err := validatePassword(strings.Repeat("a", 73)); err == nil {
		t.Fatal("73 字节密码应被拒绝")
	}
	if err := validatePassword(strings.Repeat("密", 24)); err != nil {
		t.Fatalf("72 字节中文密码应被允许，实际：%v", err)
	}
	if err := validatePassword(strings.Repeat("密", 25)); err == nil {
		t.Fatal("75 字节中文密码应被拒绝")
	}
	if err := validatePassword("12345"); err == nil {
		t.Fatal("少于 6 个字符的密码应被拒绝")
	}
}

func TestDataFileStrictParsingAndNullEntries(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "data.yaml"), []byte("users: []\nprojects: []\nunknown: 1\n"), 0o600); err != nil {
		t.Fatalf("写入数据文件失败：%v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "解析数据文件失败") {
		t.Fatalf("data.yaml 未知字段应被拒绝，实际：%v", err)
	}

	dir2 := t.TempDir()
	content := "users:\n  - \nprojects:\n  - \n  - name: 保留项目\n    servers:\n      - \n"
	if err := os.WriteFile(filepath.Join(dir2, "data.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("写入含空项数据文件失败：%v", err)
	}
	store, err := Open(dir2)
	if err != nil {
		t.Fatalf("含空项的数据文件不应导致崩溃：%v", err)
	}
	projects := store.ListProjects()
	if len(projects) != 1 || projects[0].Name != "保留项目" || len(projects[0].Servers) != 0 {
		t.Fatalf("空项过滤结果不正确：%+v", projects)
	}
}

func TestSecretKeyPermissionsTightenedOnLoad(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "secret.key")
	if err := os.WriteFile(keyPath, []byte(strings.Repeat("k", 32)), 0o644); err != nil {
		t.Fatalf("写入测试密钥失败：%v", err)
	}
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatalf("放宽测试密钥权限失败：%v", err)
	}
	if _, err := Open(dir); err != nil {
		t.Fatalf("打开数据目录失败：%v", err)
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("读取密钥文件状态失败：%v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secret.key 权限应被收紧为 0600，实际：%o", info.Mode().Perm())
	}
}

func TestServerAccountsAndDefaultSelection(t *testing.T) {
	store, dir, project := initializedStore(t)
	server, err := store.CreateServer(project.ID, ServerInput{
		Name: "多账号节点", Host: "192.0.2.30", Port: 22,
	}, ServerAccountInput{
		Username: "root", AuthType: AuthPassword, Password: "root-password",
	})
	if err != nil {
		t.Fatalf("创建多账号服务器失败：%v", err)
	}
	if len(server.Accounts) != 1 || server.DefaultAccountID != server.Accounts[0].ID {
		t.Fatalf("首个账号应自动成为默认账号：%+v", server)
	}

	second, err := store.CreateServerAccount(project.ID, server.ID, ServerAccountInput{
		Username: "Deploy", AuthType: AuthPrivateKey,
		PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\ndeploy-key\n-----END OPENSSH PRIVATE KEY-----",
	})
	if err != nil {
		t.Fatalf("新增第二个账号失败：%v", err)
	}
	if _, err := store.CreateServerAccount(project.ID, server.ID, ServerAccountInput{
		Username: "deploy", AuthType: AuthPassword, Password: "x",
	}); err != ErrAccountUsernameExists {
		t.Fatalf("同一服务器下重复 SSH 用户名应被拒绝，实际：%v", err)
	}

	// 通过服务器编辑同一次提交切换默认账号。
	updated, err := store.UpdateServer(project.ID, server.ID, ServerInput{
		Name: "多账号节点", Host: "192.0.2.30", Port: 22,
	}, second.ID)
	if err != nil {
		t.Fatalf("切换默认账号失败：%v", err)
	}
	if updated.DefaultAccountID != second.ID {
		t.Fatalf("默认账号切换未生效：%+v", updated)
	}
	if got := updated.DefaultAccount(); got == nil || got.Username != "Deploy" {
		t.Fatalf("默认账号查询结果不正确：%+v", got)
	}
	if _, err := store.UpdateServer(project.ID, server.ID, ServerInput{
		Name: "多账号节点", Host: "192.0.2.30", Port: 22,
	}, "not-exists"); err != ErrAccountNotFound {
		t.Fatalf("默认账号不属于该服务器时应拒绝保存，实际：%v", err)
	}
	if _, err := store.UpdateServer(project.ID, server.ID, ServerInput{
		Name: "多账号节点", Host: "192.0.2.30", Port: 22,
	}, ""); err == nil {
		t.Fatal("未选择默认账号时应拒绝保存")
	}

	// 默认账号不能直接删除，需先切换默认账号并保存。
	if err := store.DeleteServerAccount(project.ID, server.ID, second.ID); err != ErrDeleteDefaultAccount {
		t.Fatalf("删除默认账号应返回明确错误，实际：%v", err)
	}
	if err := store.DeleteServerAccount(project.ID, server.ID, server.DefaultAccountID); err != nil {
		t.Fatalf("删除非默认账号失败：%v", err)
	}
	if err := store.DeleteServerAccount(project.ID, server.ID, second.ID); err != ErrLastAccount {
		t.Fatalf("删除最后一个账号应被拒绝，实际：%v", err)
	}

	// 重新新增一个账号并验证持久化后凭据加密与默认账号保持一致。
	extra, err := store.CreateServerAccount(project.ID, server.ID, ServerAccountInput{
		Username: "ops", AuthType: AuthPassword, Password: "ops-secret-password",
	})
	if err != nil {
		t.Fatalf("新增账号失败：%v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "data.yaml"))
	if err != nil {
		t.Fatalf("读取数据文件失败：%v", err)
	}
	if strings.Contains(string(raw), "ops-secret-password") {
		t.Fatal("账号密码不应以明文写入数据文件")
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开存储失败：%v", err)
	}
	reloaded, err := reopened.GetServer(project.ID, server.ID)
	if err != nil {
		t.Fatalf("重新读取服务器失败：%v", err)
	}
	if reloaded.DefaultAccountID != second.ID || len(reloaded.Accounts) != 2 {
		t.Fatalf("账号列表或默认账号未正确持久化：%+v", reloaded)
	}
	if got := reloaded.AccountByID(extra.ID); got == nil || got.Password != "ops-secret-password" {
		t.Fatalf("新增账号凭据未正确还原：%+v", got)
	}
}

func TestCloneServerCopiesAccountsWithinGroup(t *testing.T) {
	store, dir, project := initializedStore(t)
	otherProject, err := store.AddProject("另一个项目", "")
	if err != nil {
		t.Fatalf("新增项目失败：%v", err)
	}
	server, err := store.CreateServer(project.ID, ServerInput{
		Name: "业务节点", Group: "生产环境", Host: "192.0.2.40", Port: 22, Description: "主节点",
	}, ServerAccountInput{
		Username: "root", AuthType: AuthPassword, Password: "root-password", Description: "运维",
	})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	second, err := store.CreateServerAccount(project.ID, server.ID, ServerAccountInput{
		Username: "deploy", AuthType: AuthPrivateKey, PrivateKey: "PRIVATE-KEY", Description: "部署",
	})
	if err != nil {
		t.Fatalf("新增账号失败：%v", err)
	}
	if _, err := store.UpdateServer(project.ID, server.ID, ServerInput{
		Name: "业务节点", Group: "生产环境", Host: "192.0.2.40", Port: 22, Description: "主节点",
	}, second.ID); err != nil {
		t.Fatalf("设置默认账号失败：%v", err)
	}
	if err := store.SetHostKeyFingerprint(project.ID, server.ID, "SHA256:clone-fp"); err != nil {
		t.Fatalf("设置指纹失败：%v", err)
	}

	firstClone, err := store.CloneServer(project.ID, server.ID)
	if err != nil {
		t.Fatalf("克隆服务器失败：%v", err)
	}
	if firstClone.ID == server.ID || firstClone.Name != "业务节点（副本）" || firstClone.Group != "生产环境" ||
		firstClone.Description != "主节点" || firstClone.HostKeyFingerprint != "SHA256:clone-fp" {
		t.Fatalf("克隆服务器基本信息不正确：%+v", firstClone)
	}
	if len(firstClone.Accounts) != 2 || firstClone.DefaultAccount() == nil || firstClone.DefaultAccount().Username != "deploy" {
		t.Fatalf("克隆账号列表或默认账号不正确：%+v", firstClone.Accounts)
	}
	for _, account := range firstClone.Accounts {
		source := server.AccountByID(account.ID)
		if source != nil || account.ID == second.ID || account.ID == server.DefaultAccountID {
			t.Fatalf("克隆账号应生成全新 ID：%+v", account)
		}
		if account.Username == "root" && (account.Password != "root-password" || account.Description != "运维") {
			t.Fatalf("克隆的密码账号凭据不正确：%+v", account)
		}
		if account.Username == "deploy" && (account.PrivateKey != "PRIVATE-KEY" || account.Description != "部署") {
			t.Fatalf("克隆的私钥账号凭据不正确：%+v", account)
		}
	}
	// 原服务器不受克隆影响。
	original, _ := store.GetServer(project.ID, server.ID)
	if original == nil || len(original.Accounts) != 2 || original.DefaultAccountID != second.ID {
		t.Fatalf("原服务器不应被克隆修改：%+v", original)
	}

	// 再次克隆应生成递增副本名称，且克隆结果持久化后可解密还原。
	secondClone, err := store.CloneServer(project.ID, server.ID)
	if err != nil {
		t.Fatalf("再次克隆失败：%v", err)
	}
	if secondClone.Name != "业务节点（副本 2）" || secondClone.ID == firstClone.ID {
		t.Fatalf("重复克隆名称或 ID 不正确：%+v", secondClone)
	}
	if _, err := store.CloneServer(otherProject.ID, server.ID); err != ErrServerNotFound {
		t.Fatalf("不应跨项目克隆服务器，实际：%v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开存储失败：%v", err)
	}
	reloaded, err := reopened.GetServer(project.ID, firstClone.ID)
	if err != nil || len(reloaded.Accounts) != 2 || reloaded.DefaultAccount() == nil || reloaded.DefaultAccount().Username != "deploy" {
		t.Fatalf("克隆结果持久化还原失败：%+v，错误：%v", reloaded, err)
	}
	if got := reloaded.AccountByID(reloaded.Accounts[0].ID); got == nil || got.Username != "root" || got.Password != "root-password" {
		t.Fatalf("克隆账号凭据未正确持久化：%+v", got)
	}
}

func TestCloneProjectCopiesServersAccountsAndAccess(t *testing.T) {
	store, dir, project := initializedStore(t)
	member, err := store.AddUser("member", "member1234", RoleMember)
	if err != nil {
		t.Fatalf("新增成员失败：%v", err)
	}
	if err := store.UpdateProjectWithAccess(project.ID, "源项目", "源项目描述", []string{member.ID}); err != nil {
		t.Fatalf("更新项目失败：%v", err)
	}
	server, err := store.CreateServer(project.ID, ServerInput{
		Name: "业务节点", Group: "生产环境", Host: "192.0.2.50", Port: 22, Description: "主节点",
	}, ServerAccountInput{
		Username: "root", AuthType: AuthPassword, Password: "root-password", Description: "运维",
	})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	if _, err := store.CreateServerAccount(project.ID, server.ID, ServerAccountInput{
		Username: "deploy", AuthType: AuthPassword, Password: "deploy-password",
	}); err != nil {
		t.Fatalf("新增账号失败：%v", err)
	}
	if err := store.SetHostKeyFingerprint(project.ID, server.ID, "SHA256:project-clone"); err != nil {
		t.Fatalf("设置指纹失败：%v", err)
	}

	clone, err := store.CloneProject(project.ID)
	if err != nil {
		t.Fatalf("克隆项目失败：%v", err)
	}
	if clone.ID == project.ID || clone.Name != "源项目（副本）" || clone.Description != "源项目描述" {
		t.Fatalf("克隆项目基本信息不正确：%+v", clone)
	}
	if len(clone.AllowedUsers) != 1 || clone.AllowedUsers[0] != member.ID {
		t.Fatalf("克隆项目应保留成员授权：%+v", clone.AllowedUsers)
	}
	if len(clone.Servers) != 1 {
		t.Fatalf("克隆项目应包含全部服务器：%+v", clone.Servers)
	}
	clonedServer := clone.Servers[0]
	if clonedServer.ID == server.ID || clonedServer.Name != "业务节点" || clonedServer.Group != "生产环境" ||
		clonedServer.HostKeyFingerprint != "SHA256:project-clone" || len(clonedServer.Accounts) != 2 ||
		clonedServer.DefaultAccount() == nil || clonedServer.DefaultAccount().Username != "root" ||
		clonedServer.DefaultAccount().Password != "root-password" {
		t.Fatalf("克隆项目中的服务器配置不正确：%+v", clonedServer)
	}
	original, _ := store.GetProject(project.ID)
	if original == nil || original.Name != "源项目" || len(original.Servers) != 1 {
		t.Fatalf("原项目不应被克隆修改：%+v", original)
	}
	for _, account := range clonedServer.Accounts {
		for _, sourceAccount := range original.Servers[0].Accounts {
			if account.ID == sourceAccount.ID {
				t.Fatalf("克隆项目应生成新的账号 ID：%+v", account)
			}
		}
	}

	secondClone, err := store.CloneProject(project.ID)
	if err != nil || secondClone.Name != "源项目（副本 2）" || secondClone.ID == clone.ID {
		t.Fatalf("重复克隆项目名称或 ID 不正确：%+v，错误：%v", secondClone, err)
	}
	if _, err := store.CloneProject("not-exists"); err != ErrProjectNotFound {
		t.Fatalf("克隆不存在项目应返回 ErrProjectNotFound，实际：%v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开存储失败：%v", err)
	}
	reloaded, err := reopened.GetProject(clone.ID)
	if err != nil || len(reloaded.Servers) != 1 || len(reloaded.Servers[0].Accounts) != 2 ||
		reloaded.Servers[0].DefaultAccount() == nil || reloaded.Servers[0].DefaultAccount().Password != "root-password" {
		t.Fatalf("克隆项目持久化还原失败：%+v，错误：%v", reloaded, err)
	}
}

func TestExportServersToProjectGroupsAndCopies(t *testing.T) {
	store, dir, source := initializedStore(t)
	target, err := store.AddProject("目标项目", "接收导出的服务器")
	if err != nil {
		t.Fatalf("新增目标项目失败：%v", err)
	}
	grouped, err := store.CreateServer(source.ID, ServerInput{
		Name: "生产节点", Group: "生产环境", Host: "192.0.2.70", Port: 22, Description: "源服务器",
	}, ServerAccountInput{
		Username: "root", AuthType: AuthPassword, Password: "root-password",
	})
	if err != nil {
		t.Fatalf("创建分组服务器失败：%v", err)
	}
	if _, err := store.CreateServerAccount(source.ID, grouped.ID, ServerAccountInput{
		Username: "deploy", AuthType: AuthPassword, Password: "deploy-password", Description: "部署",
	}); err != nil {
		t.Fatalf("新增账号失败：%v", err)
	}
	if err := store.SetHostKeyFingerprint(source.ID, grouped.ID, "SHA256:export-fp"); err != nil {
		t.Fatalf("设置指纹失败：%v", err)
	}
	ungrouped, err := store.CreateServer(source.ID, ServerInput{
		Name: "无分组节点", Host: "192.0.2.71", Port: 22,
	}, ServerAccountInput{
		Username: "ops", AuthType: AuthPassword, Password: "ops-password",
	})
	if err != nil {
		t.Fatalf("创建未分组服务器失败：%v", err)
	}
	exportedAt := time.Date(2026, 12, 20, 19, 30, 45, 0, time.Local)
	exported, err := store.ExportServersToProject(source.ID, []string{grouped.ID, ungrouped.ID, grouped.ID}, target.ID, exportedAt)
	if err != nil {
		t.Fatalf("批量导出服务器失败：%v", err)
	}
	if len(exported) != 2 {
		t.Fatalf("重复服务器 ID 应去重，期望导出 2 台，实际 %d 台", len(exported))
	}
	wantGroupedGroup := "生产环境-测试项目-2026-12-20 19:30:45"
	wantUngroupedGroup := "未分组-测试项目-2026-12-20 19:30:45"
	if exported[0].Group != wantGroupedGroup || exported[1].Group != wantUngroupedGroup {
		t.Fatalf("导出后的分组名不正确：%q / %q", exported[0].Group, exported[1].Group)
	}
	if exported[0].ID == grouped.ID || exported[1].ID == ungrouped.ID || exported[0].Name != "生产节点" ||
		exported[0].HostKeyFingerprint != "SHA256:export-fp" || len(exported[0].Accounts) != 2 ||
		exported[0].DefaultAccount() == nil || exported[0].DefaultAccount().Password != "root-password" {
		t.Fatalf("导出服务器配置不正确：%+v", exported[0])
	}
	for _, account := range exported[0].Accounts {
		for _, sourceAccount := range grouped.Accounts {
			if account.ID == sourceAccount.ID {
				t.Fatalf("导出服务器应生成新的账号 ID：%+v", account)
			}
		}
	}
	storedTarget, err := store.GetProject(target.ID)
	if err != nil || len(storedTarget.Servers) != 2 {
		t.Fatalf("目标项目应包含导出的 2 台服务器：%+v，错误：%v", storedTarget, err)
	}
	originalSource, _ := store.GetProject(source.ID)
	if len(originalSource.Servers) != 2 || originalSource.Servers[0].Group != "生产环境" {
		t.Fatalf("源项目不应被导出操作修改：%+v", originalSource)
	}

	// 各种非法目标与空选择应被拒绝且不产生部分写入。
	if _, err := store.ExportServersToProject(source.ID, []string{grouped.ID}, source.ID, exportedAt); err == nil {
		t.Fatal("不应允许导出到当前项目")
	}
	if _, err := store.ExportServersToProject(source.ID, nil, target.ID, exportedAt); err == nil {
		t.Fatal("未选择服务器时不应允许导出")
	}
	if _, err := store.ExportServersToProject(source.ID, []string{"not-exists"}, target.ID, exportedAt); err != ErrServerNotFound {
		t.Fatalf("导出不存在的服务器应返回 ErrServerNotFound，实际：%v", err)
	}
	if _, err := store.ExportServersToProject(source.ID, []string{grouped.ID}, "", exportedAt); err == nil {
		t.Fatal("未选择目标项目时不应允许导出")
	}
	if _, err := store.ExportServersToProject(source.ID, []string{grouped.ID}, "not-exists", exportedAt); err != ErrProjectNotFound {
		t.Fatalf("导出到不存在的项目应返回 ErrProjectNotFound，实际：%v", err)
	}

	// 超长分组与项目名生成的分组名仍需限制在 64 字符以内并保留时间后缀。
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开存储失败：%v", err)
	}
	reloaded, err := reopened.GetProject(target.ID)
	if err != nil || len(reloaded.Servers) != 2 || reloaded.Servers[0].DefaultAccount() == nil ||
		reloaded.Servers[0].DefaultAccount().Password != "root-password" {
		t.Fatalf("导出结果持久化还原失败：%+v，错误：%v", reloaded, err)
	}
	longGroup := exportedServerGroupName(strings.Repeat("组", 64), strings.Repeat("项", 64), exportedAt)
	if len([]rune(longGroup)) > 64 || !strings.HasSuffix(longGroup, "-2026-12-20 19:30:45") {
		t.Fatalf("超长导出分组名应截断并保留时间后缀：%q（%d 字符）", longGroup, len([]rune(longGroup)))
	}
}

func TestRenameServerGroupUpdatesAllServers(t *testing.T) {
	store, dir, project := initializedStore(t)
	otherProject, err := store.AddProject("其他项目", "")
	if err != nil {
		t.Fatalf("新增其他项目失败：%v", err)
	}
	create := func(projectID, name, group string) *Server {
		server, err := store.CreateServer(projectID, ServerInput{
			Name: name, Group: group, Host: "192.0.2.90", Port: 22,
		}, ServerAccountInput{
			Username: "root", AuthType: AuthPassword, Password: "password",
		})
		if err != nil {
			t.Fatalf("创建服务器 %s 失败：%v", name, err)
		}
		return server
	}
	prod1 := create(project.ID, "prod1", "生产环境")
	prod2 := create(project.ID, "prod2", "生产环境")
	ungrouped := create(project.ID, "ungrouped", "")
	explicitUngrouped := create(project.ID, "explicit", "未分组")
	other := create(otherProject.ID, "other", "生产环境")

	updated, err := store.RenameServerGroup(project.ID, "未分组", "测试组")
	if err != nil || updated != 2 {
		t.Fatalf("重命名未分组应更新 2 台服务器，实际 updated=%d err=%v", updated, err)
	}
	for _, id := range []string{ungrouped.ID, explicitUngrouped.ID} {
		server, _ := store.GetServer(project.ID, id)
		if server.Group != "测试组" {
			t.Fatalf("未分组服务器 %s 分组未更新：%q", id, server.Group)
		}
	}

	updated, err = store.RenameServerGroup(project.ID, "生产环境", "核心服务")
	if err != nil || updated != 2 {
		t.Fatalf("重命名生产环境应更新 2 台服务器，实际 updated=%d err=%v", updated, err)
	}
	for _, id := range []string{prod1.ID, prod2.ID} {
		server, _ := store.GetServer(project.ID, id)
		if server.Group != "核心服务" || len(server.Accounts) != 1 || server.DefaultAccount() == nil {
			t.Fatalf("重命名分组不应影响服务器账号：%+v", server)
		}
	}
	if got, _ := store.GetServer(otherProject.ID, other.ID); got.Group != "生产环境" {
		t.Fatalf("不应修改其他项目的分组：%q", got.Group)
	}

	// 清空分组名称可将服务器移入未分组。
	if updated, err := store.RenameServerGroup(project.ID, "核心服务", ""); err != nil || updated != 2 {
		t.Fatalf("移入未分组失败：updated=%d err=%v", updated, err)
	}
	if got, _ := store.GetServer(project.ID, prod1.ID); got.Group != "" {
		t.Fatalf("移入未分组后 Group 应为空：%q", got.Group)
	}

	if _, err := store.RenameServerGroup(project.ID, "不存在的分组", "新名字"); err != ErrServerGroupNotFound {
		t.Fatalf("重命名不存在分回应返回 ErrServerGroupNotFound，实际：%v", err)
	}
	if _, err := store.RenameServerGroup(project.ID, "测试组", "测试组"); err == nil {
		t.Fatal("原分组与新分组相同时应拒绝")
	}
	if _, err := store.RenameServerGroup(project.ID, "测试组", strings.Repeat("组", 65)); err == nil {
		t.Fatal("过长分组名称应被拒绝")
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开存储失败：%v", err)
	}
	if got, _ := reopened.GetServer(project.ID, ungrouped.ID); got.Group != "测试组" {
		t.Fatalf("分组重命名未持久化：%q", got.Group)
	}
}

func TestSetServerPortPersistsConfig(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("打开存储失败：%v", err)
	}
	if store.ConfigExistedAtOpen() {
		t.Fatalf("首次打开时 config.yaml 应不存在")
	}
	if err := store.SetServerPort(18080); err != nil {
		t.Fatalf("保存端口失败：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatalf("保存端口后应生成 config.yaml：%v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开存储失败：%v", err)
	}
	if !reopened.ConfigExistedAtOpen() || reopened.ServerConfig().Port != 18080 {
		t.Fatalf("重新打开后配置应存在且端口为 18080：%v %d", reopened.ConfigExistedAtOpen(), reopened.ServerConfig().Port)
	}
	if err := reopened.SetServerPort(0); err == nil {
		t.Fatalf("非法端口应被拒绝")
	}
	if reopened.ServerConfig().Port != 18080 {
		t.Fatalf("非法端口不应修改当前配置")
	}
}
