package config

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func sampleExternalServers() []ImportedServer {
	return []ImportedServer{
		{
			Input: ServerInput{Name: "web-01", Group: "生产", Host: "10.0.0.11", Port: 22, Description: "前端"},
			Accounts: []ServerAccountInput{
				{Username: "deploy", AuthType: AuthPassword, Password: "secret-one"},
				{Username: "root", AuthType: AuthPassword, Password: ExternalServerImportPassword},
			},
			DefaultAccountIndex: 0,
		},
		{
			Input:               ServerInput{Name: "db-01", Host: "10.0.0.12", Port: 2222},
			Accounts:            []ServerAccountInput{{Username: "admin", AuthType: AuthPassword, Password: "secret-two"}},
			DefaultAccountIndex: 0,
		},
	}
}

func TestImportExternalProjectCreatesAdminOnlyProject(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("打开存储失败：%v", err)
	}
	created, err := store.ImportExternalProject(sampleExternalServers())
	if err != nil {
		t.Fatalf("导入外部项目失败：%v", err)
	}
	if !regexp.MustCompile(`^外部导入-[0-9]{8}-[0-9]{6}-[a-z2-9]{6}$`).MatchString(created.Name) {
		t.Fatalf("项目名称格式不正确：%q", created.Name)
	}
	if created.Description != "" || len(created.AllowedUsers) != 0 {
		t.Fatalf("导入项目不应带描述或成员授权：%+v", created)
	}
	if len(created.Servers) != 2 || len(created.Servers[0].Accounts) != 2 {
		t.Fatalf("导入服务器或账号数量不正确：%+v", created.Servers)
	}
	first := created.Servers[0]
	if first.DefaultAccountID != first.Accounts[0].ID || first.Accounts[1].Password != ExternalServerImportPassword {
		t.Fatalf("默认账号或密码不正确：%+v", first)
	}
	if first.HostKeyFingerprint != "" {
		t.Fatalf("外部导入不应带主机指纹")
	}

	// 磁盘上不能出现明文密码，重新读取后应能正常解密使用。
	raw, err := os.ReadFile(filepath.Join(store.DataDir(), "data.yaml"))
	if err != nil {
		t.Fatalf("读取数据文件失败：%v", err)
	}
	if bytes.Contains(raw, []byte("secret-one")) || bytes.Contains(raw, []byte("secret-two")) {
		t.Fatalf("数据文件不应保存明文密码")
	}
	reopened, err := Open(store.DataDir())
	if err != nil {
		t.Fatalf("重新打开存储失败：%v", err)
	}
	project, err := reopened.GetProject(created.ID)
	if err != nil {
		t.Fatalf("读取导入项目失败：%v", err)
	}
	if project.Servers[0].Accounts[0].Password != "secret-one" || project.Servers[1].Accounts[0].Password != "secret-two" {
		t.Fatalf("解密后的账号密码不正确")
	}
	if project.Servers[0].Accounts[0].PrivateKey != "" {
		t.Fatalf("外部导入账号不应包含私钥")
	}

	second, err := store.ImportExternalProject(sampleExternalServers())
	if err != nil {
		t.Fatalf("第二次导入失败：%v", err)
	}
	if second.ID == created.ID || second.Name == created.Name {
		t.Fatalf("每次导入都应生成独立项目和名称：%q %q", created.Name, second.Name)
	}
}

func TestGenerateExternalProjectNameRetriesOnCollision(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 30, 15, 0, time.Local)
	existing := []*Project{{Name: "外部导入-20261221-093015-aaaaaa"}}
	// 全部字节为 0 时首轮得到 aaaaaa，因冲突应继续生成，下一轮字节 1 得到 bbbbbb。
	random := bytes.NewReader([]byte{0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1})
	name, err := generateExternalProjectName(existing, now, random)
	if err != nil {
		t.Fatalf("生成名称失败：%v", err)
	}
	if name != "外部导入-20261221-093015-bbbbbb" {
		t.Fatalf("名称冲突后应重新生成，实际 %q", name)
	}
}

func TestInitializeWithImportedProjectIsAtomic(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("打开存储失败：%v", err)
	}
	// 管理员密码不合规时不能创建管理员、项目或服务器。
	if _, err := store.InitializeWithImportedProject(sampleExternalServers(), "admin", "123"); err == nil {
		t.Fatalf("非法管理员密码应初始化失败")
	}
	if store.Initialized() {
		t.Fatalf("初始化失败后不应留下已初始化状态")
	}

	created, err := store.InitializeWithImportedProject(sampleExternalServers(), "admin", "admin-pass-123")
	if err != nil {
		t.Fatalf("带导入初始化失败：%v", err)
	}
	if !store.Initialized() {
		t.Fatalf("初始化后应标记为已初始化")
	}
	admin := store.UserByUsername("admin")
	if admin == nil || !admin.IsAdmin() {
		t.Fatalf("应创建管理员账号：%+v", admin)
	}
	reloaded, err := store.GetProject(created.ID)
	if err != nil || len(reloaded.Servers) != 2 {
		t.Fatalf("应同时创建导入服务器：%v %+v", err, reloaded)
	}
	if strings.TrimSpace(reloaded.Name) == "" || !strings.HasPrefix(reloaded.Name, "外部导入-") {
		t.Fatalf("项目名称不正确：%q", reloaded.Name)
	}
	if _, err := store.InitializeWithImportedProject(sampleExternalServers(), "admin2", "admin-pass-456"); err == nil {
		t.Fatalf("重复初始化应失败")
	}
}
