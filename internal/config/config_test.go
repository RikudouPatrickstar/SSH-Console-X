package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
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
		Host:        "192.0.2.10",
		Port:        2222,
		Username:    "root",
		AuthType:    AuthPassword,
		Password:    "super-secret-password",
		Description: "示例服务器",
	})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	keyServer, err := store.CreateServer(project.ID, ServerInput{
		Name:       "密钥服务器",
		Host:       "192.0.2.11",
		Port:       22,
		Username:   "deploy",
		AuthType:   AuthPrivateKey,
		PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nsecret-key-material\n-----END OPENSSH PRIVATE KEY-----",
		Passphrase: "key-passphrase",
	})
	if err != nil {
		t.Fatalf("创建密钥服务器失败：%v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("读取配置文件失败：%v", err)
	}
	text := string(raw)
	for _, plaintext := range []string{"super-secret-password", "secret-key-material", "key-passphrase"} {
		if strings.Contains(text, plaintext) {
			t.Fatalf("配置文件中不应出现明文敏感信息：%s", plaintext)
		}
	}
	if !strings.Contains(text, secretPrefix) {
		t.Fatal("配置文件中应包含加密标记")
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("配置文件应为合法 YAML：%v", err)
	}
	if _, ok := doc["log"]; !ok {
		t.Fatalf("配置文件应包含 log 配置段：%s", text)
	}

	info, err := os.Stat(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("获取配置文件信息失败：%v", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("配置文件权限过宽：%o", info.Mode().Perm())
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
	if server.Password != "super-secret-password" || server.Port != 2222 {
		t.Fatalf("服务器配置还原不正确：%+v", server)
	}
	restoredKeyServer, err := reopened.GetServer(project.ID, keyServer.ID)
	if err != nil {
		t.Fatalf("读取密钥服务器失败：%v", err)
	}
	if !strings.Contains(restoredKeyServer.PrivateKey, "secret-key-material") || restoredKeyServer.Passphrase != "key-passphrase" {
		t.Fatalf("私钥配置还原不正确：%+v", restoredKeyServer)
	}
}

func TestLegacySingleProjectMigration(t *testing.T) {
	store, dir := tempStore(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("admin1234"), bcryptCost)
	if err != nil {
		t.Fatalf("生成密码哈希失败：%v", err)
	}
	encryptedPassword, err := encryptSecret(store.key, "legacy-password")
	if err != nil {
		t.Fatalf("加密测试密码失败：%v", err)
	}
	legacy := map[string]any{
		"version": 1,
		"project": map[string]any{
			"id":          "legacy-project",
			"name":        "旧版项目",
			"description": "单项目版本",
			"created_at":  time.Now().UTC().Format(time.RFC3339Nano),
			"users": []map[string]any{{
				"id":            "legacy-user",
				"username":      "admin",
				"password_hash": string(hash),
				"role":          "admin",
				"created_at":    time.Now().UTC().Format(time.RFC3339Nano),
			}},
			"servers": []map[string]any{{
				"id":         "legacy-server",
				"name":       "旧版服务器",
				"host":       "192.0.2.1",
				"port":       22,
				"username":   "root",
				"auth_type":  "password",
				"password":   encryptedPassword,
				"created_at": time.Now().UTC().Format(time.RFC3339Nano),
				"updated_at": time.Now().UTC().Format(time.RFC3339Nano),
			}},
		},
	}
	data, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatalf("序列化旧版配置失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o600); err != nil {
		t.Fatalf("写入旧版配置失败：%v", err)
	}

	migrated, err := Open(dir)
	if err != nil {
		t.Fatalf("迁移旧版配置失败：%v", err)
	}
	if !migrated.Initialized() {
		t.Fatal("迁移后应保留用户")
	}
	if _, err := migrated.Authenticate("admin", "admin1234"); err != nil {
		t.Fatalf("迁移后应能使用原账号登录：%v", err)
	}
	project, err := migrated.GetProject("legacy-project")
	if err != nil || project.Name != "旧版项目" {
		t.Fatalf("迁移后项目信息不正确：%+v，错误：%v", project, err)
	}
	server, err := migrated.GetServer("legacy-project", "legacy-server")
	if err != nil || server.Password != "legacy-password" {
		t.Fatalf("迁移后服务器密码未正确解密：%+v，错误：%v", server, err)
	}

	// 写回的配置文件应为 YAML 版本 2 结构，不再包含旧版 project 字段。
	raw, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("读取迁移后的配置文件失败：%v", err)
	}
	var disk map[string]any
	if err := yaml.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("解析迁移后的配置文件失败：%v", err)
	}
	if disk["version"].(int) != configVersion {
		t.Fatalf("迁移后版本号应为 %d，实际：%v", configVersion, disk["version"])
	}
	if _, exists := disk["project"]; exists {
		t.Fatal("迁移后不应再写回旧版 project 字段")
	}
	if _, exists := disk["projects"]; !exists {
		t.Fatal("迁移后应包含 projects 字段")
	}
	if _, exists := disk["log"]; !exists {
		t.Fatal("迁移后应补充默认 log 配置段")
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
		t.Fatalf("迁移完成后应移除旧版 config.json，实际错误：%v", err)
	}
}

func TestLegacyJSONConfigMigration(t *testing.T) {
	store, dir, project := initializedStore(t)
	created, err := store.CreateServer(project.ID, ServerInput{
		Name:     "迁移服务器",
		Host:     "192.0.2.20",
		Port:     22,
		Username: "root",
		AuthType: AuthPassword,
		Password: "migrated-password",
	})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}

	// 将当前版本 2 配置改写成 JSON 并删除 YAML，模拟升级前的旧版配置。
	raw, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("读取 YAML 配置失败：%v", err)
	}
	var disk diskConfig
	if err := yaml.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("解析 YAML 配置失败：%v", err)
	}
	jsonData, err := json.MarshalIndent(&disk, "", "  ")
	if err != nil {
		t.Fatalf("序列化旧版 JSON 配置失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), jsonData, 0o600); err != nil {
		t.Fatalf("写入旧版 JSON 配置失败：%v", err)
	}
	if err := os.Remove(filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatalf("删除 YAML 配置失败：%v", err)
	}

	migrated, err := Open(dir)
	if err != nil {
		t.Fatalf("迁移旧版 JSON 配置失败：%v", err)
	}
	if migrated.LogConfig() != defaultLogConfig() {
		t.Fatalf("迁移后日志配置应为默认值，实际：%+v", migrated.LogConfig())
	}
	server, err := migrated.GetServer(project.ID, created.ID)
	if err != nil {
		t.Fatalf("迁移后读取服务器失败：%v", err)
	}
	if server.Password != "migrated-password" {
		t.Fatalf("迁移后服务器密码解密不正确：%q", server.Password)
	}
	if _, err := migrated.Authenticate("admin", "admin1234"); err != nil {
		t.Fatalf("迁移后管理员应能登录：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatalf("迁移后应生成 config.yaml：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
		t.Fatalf("迁移完成后应移除旧版 config.json，实际错误：%v", err)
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

func TestServerCRUDAndProjectIsolation(t *testing.T) {
	store, _, project := initializedStore(t)
	otherProject, err := store.AddProject("另一个项目", "")
	if err != nil {
		t.Fatalf("新增项目失败：%v", err)
	}

	created, err := store.CreateServer(project.ID, ServerInput{
		Name:     "节点一",
		Host:     "192.0.2.1",
		Port:     22,
		Username: "root",
		AuthType: AuthPassword,
		Password: "password-1",
	})
	if err != nil {
		t.Fatalf("创建失败：%v", err)
	}
	if created.Port != 22 || created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("创建结果不正确：%+v", created)
	}
	if _, err := store.GetServer(otherProject.ID, created.ID); err != ErrServerNotFound {
		t.Fatalf("不应能跨项目读取服务器，实际错误：%v", err)
	}
	if _, err := store.CreateServer("不存在的项目", ServerInput{
		Name:     "节点",
		Host:     "192.0.2.1",
		Port:     22,
		Username: "root",
		AuthType: AuthPassword,
		Password: "password",
	}); err != ErrProjectNotFound {
		t.Fatalf("为不存在的项目创建服务器应返回 ErrProjectNotFound，实际：%v", err)
	}

	updated, err := store.UpdateServer(project.ID, created.ID, ServerInput{
		Name:        "节点一（已修改）",
		Host:        "192.0.2.2",
		Port:        2200,
		Username:    "ops",
		AuthType:    AuthPrivateKey,
		PrivateKey:  "PRIVATE-KEY",
		Description: "修改后的备注",
	})
	if err != nil {
		t.Fatalf("修改失败：%v", err)
	}
	if updated.Name != "节点一（已修改）" || updated.Host != "192.0.2.2" || updated.Password != "" || updated.PrivateKey != "PRIVATE-KEY" {
		t.Fatalf("修改结果不正确：%+v", updated)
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
		Name:     "保留检查",
		Host:     "192.0.2.9",
		Port:     22,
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
	base := ServerInput{Name: "节点", Host: "192.0.2.1", Port: 22, Username: "root", AuthType: AuthPassword, Password: "password"}
	cases := []struct {
		name   string
		modify func(*ServerInput)
	}{
		{"空名称", func(in *ServerInput) { in.Name = " " }},
		{"空主机", func(in *ServerInput) { in.Host = "" }},
		{"主机含空格", func(in *ServerInput) { in.Host = "192.0.2.1 x" }},
		{"端口过小", func(in *ServerInput) { in.Port = -1 }},
		{"端口过大", func(in *ServerInput) { in.Port = 70000 }},
		{"空用户名", func(in *ServerInput) { in.Username = "" }},
		{"非法认证方式", func(in *ServerInput) { in.AuthType = "unknown" }},
		{"缺少密码", func(in *ServerInput) { in.Password = "" }},
		{"缺少私钥", func(in *ServerInput) { in.AuthType = AuthPrivateKey; in.Password = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := base
			tc.modify(&input)
			if _, err := store.CreateServer(project.ID, input); err == nil {
				t.Fatal("期望校验失败，但创建成功")
			}
		})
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

func TestConcurrentUpdates(t *testing.T) {
	store, _, project := initializedStore(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = store.CreateServer(project.ID, ServerInput{
				Name:     "并发节点",
				Host:     "192.0.2.1",
				Port:     22,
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
