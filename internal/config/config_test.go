package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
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

func TestCreateProjectAndAuthenticate(t *testing.T) {
	store, _ := tempStore(t)
	if store.HasProject() {
		t.Fatal("首次打开不应存在项目")
	}
	if err := store.CreateProject("测试项目", "项目描述", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化项目失败：%v", err)
	}
	if !store.HasProject() {
		t.Fatal("初始化后项目应存在")
	}
	if err := store.CreateProject("重复项目", "", "other", "other1234"); err != ErrAlreadyInitialized {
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

func TestProjectValidation(t *testing.T) {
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
		{"密码过短", "项目", "admin", "1234"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := store.CreateProject(tc.project, "", tc.username, tc.password); err == nil {
				t.Fatal("期望校验失败，但创建成功")
			}
		})
	}
	if store.HasProject() {
		t.Fatal("校验失败后不应创建项目")
	}
}

func TestPersistenceAndSecretEncryption(t *testing.T) {
	store, dir := tempStore(t)
	if err := store.CreateProject("生产项目", "用于测试持久化", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化项目失败：%v", err)
	}
	created, err := store.CreateServer(ServerInput{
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
	if _, err := store.CreateServer(ServerInput{
		Name:       "密钥服务器",
		Host:       "192.0.2.11",
		Port:       22,
		Username:   "deploy",
		AuthType:   AuthPrivateKey,
		PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nsecret-key-material\n-----END OPENSSH PRIVATE KEY-----",
		Passphrase: "key-passphrase",
	}); err != nil {
		t.Fatalf("创建密钥服务器失败：%v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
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

	info, err := os.Stat(filepath.Join(dir, "config.json"))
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
	project := reopened.Project()
	if project == nil || project.Name != "生产项目" {
		t.Fatalf("项目信息不正确：%+v", project)
	}
	server, err := reopened.GetServer(created.ID)
	if err != nil {
		t.Fatalf("读取服务器失败：%v", err)
	}
	if server.Password != "super-secret-password" || server.Port != 2222 {
		t.Fatalf("服务器配置还原不正确：%+v", server)
	}
	keyServerID := ""
	for _, srv := range project.Servers {
		if srv.Name == "密钥服务器" {
			keyServerID = srv.ID
			break
		}
	}
	keyServer, err := reopened.GetServer(keyServerID)
	if err != nil {
		t.Fatalf("读取密钥服务器失败：%v", err)
	}
	if !strings.Contains(keyServer.PrivateKey, "secret-key-material") || keyServer.Passphrase != "key-passphrase" {
		t.Fatalf("私钥配置还原不正确：%+v", keyServer)
	}
}

func TestServerCRUD(t *testing.T) {
	store, _ := tempStore(t)
	if err := store.CreateProject("项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	created, err := store.CreateServer(ServerInput{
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

	updated, err := store.UpdateServer(created.ID, ServerInput{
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

	if err := store.SetHostKeyFingerprint(created.ID, "SHA256:abc"); err != nil {
		t.Fatalf("记录主机指纹失败：%v", err)
	}
	server, _ := store.GetServer(created.ID)
	if server.HostKeyFingerprint != "SHA256:abc" {
		t.Fatalf("主机指纹未保存：%+v", server)
	}
	if err := store.ClearHostKeyFingerprint(created.ID); err != nil {
		t.Fatalf("清除主机指纹失败：%v", err)
	}
	server, _ = store.GetServer(created.ID)
	if server.HostKeyFingerprint != "" {
		t.Fatal("主机指纹应已清除")
	}

	if err := store.DeleteServer(created.ID); err != nil {
		t.Fatalf("删除失败：%v", err)
	}
	if _, err := store.GetServer(created.ID); err != ErrServerNotFound {
		t.Fatalf("删除后应返回 ErrServerNotFound，实际：%v", err)
	}
	if err := store.DeleteServer(created.ID); err != ErrServerNotFound {
		t.Fatalf("重复删除应返回 ErrServerNotFound，实际：%v", err)
	}
}

func TestServerValidation(t *testing.T) {
	store, _ := tempStore(t)
	_ = store.CreateProject("项目", "", "admin", "admin1234")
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
			if _, err := store.CreateServer(input); err == nil {
				t.Fatal("期望校验失败，但创建成功")
			}
		})
	}
}

func TestUserManagementAndLastAdmin(t *testing.T) {
	store, _ := tempStore(t)
	if err := store.CreateProject("项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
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

func TestUpdateProject(t *testing.T) {
	store, dir := tempStore(t)
	if err := store.UpdateProject("新项目", "描述"); err != ErrNotInitialized {
		t.Fatalf("未初始化时应返回 ErrNotInitialized，实际：%v", err)
	}
	_ = store.CreateProject("项目", "原描述", "admin", "admin1234")
	if err := store.UpdateProject("新名称", "新描述"); err != nil {
		t.Fatalf("更新项目失败：%v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("重新打开失败：%v", err)
	}
	project := reopened.Project()
	if project.Name != "新名称" || project.Description != "新描述" {
		t.Fatalf("项目更新未持久化：%+v", project)
	}
}

func TestConcurrentUpdates(t *testing.T) {
	store, _ := tempStore(t)
	if err := store.CreateProject("项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = store.CreateServer(ServerInput{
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
	if got := len(store.ListServers()); got != 8 {
		t.Fatalf("并发创建后服务器数量应为 8，实际：%d", got)
	}
}
