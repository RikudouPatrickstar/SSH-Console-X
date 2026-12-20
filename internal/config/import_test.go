package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportProjectAtomicAndReencrypt(t *testing.T) {
	sourceStore, sourceDir, sourceProject := initializedStore(t)
	member, err := sourceStore.AddUser("member", "member1234", RoleMember)
	if err != nil {
		t.Fatalf("新增源服务成员失败：%v", err)
	}
	if err := sourceStore.UpdateProjectWithAccess(sourceProject.ID, sourceProject.Name, sourceProject.Description, []string{member.ID}); err != nil {
		t.Fatalf("设置源项目授权失败：%v", err)
	}
	passwordServer, err := sourceStore.CreateServer(sourceProject.ID, ServerInput{
		Name:        "密码节点",
		Group:       "生产环境",
		Host:        "192.0.2.10",
		Port:        2222,
		Description: "密码认证服务器",
	}, ServerAccountInput{
		Username: "root",
		AuthType: AuthPassword,
		Password: "import-source-password",
	})
	if err != nil {
		t.Fatalf("创建密码服务器失败：%v", err)
	}
	keyServer, err := sourceStore.CreateServer(sourceProject.ID, ServerInput{
		Name:  "私钥节点",
		Group: "数据库",
		Host:  "192.0.2.11",
		Port:  22,
	}, ServerAccountInput{
		Username:   "deploy",
		AuthType:   AuthPrivateKey,
		PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nimport-key-material\n-----END OPENSSH PRIVATE KEY-----",
		Passphrase: "import-key-passphrase",
	})
	if err != nil {
		t.Fatalf("创建私钥服务器失败：%v", err)
	}
	if err := sourceStore.SetHostKeyFingerprint(sourceProject.ID, passwordServer.ID, "SHA256:import-password-node"); err != nil {
		t.Fatalf("设置源服务器主机指纹失败：%v", err)
	}
	if err := sourceStore.SetHostKeyFingerprint(sourceProject.ID, keyServer.ID, "SHA256:import-key-node"); err != nil {
		t.Fatalf("设置源服务器主机指纹失败：%v", err)
	}
	exportedProject, err := sourceStore.GetProject(sourceProject.ID)
	if err != nil {
		t.Fatalf("读取待导出项目失败：%v", err)
	}

	targetStore, targetDir, targetProject := initializedStore(t)
	if err := targetStore.UpdateProject(targetProject.ID, "目标服务现有项目", "保留原有项目"); err != nil {
		t.Fatalf("修改目标服务现有项目失败：%v", err)
	}
	targetConfigBefore, err := os.ReadFile(targetStore.ConfigPath())
	if err != nil {
		t.Fatalf("读取目标服务 config.yaml 失败：%v", err)
	}

	importInput := ImportedProject{
		Name:        exportedProject.Name,
		Description: exportedProject.Description,
		Servers:     make([]ImportedServer, 0, len(exportedProject.Servers)),
	}
	for _, server := range exportedProject.Servers {
		accounts := make([]ServerAccountInput, 0, len(server.Accounts))
		defaultIndex := 0
		for i, account := range server.Accounts {
			if account.ID == server.DefaultAccountID {
				defaultIndex = i
			}
			accounts = append(accounts, ServerAccountInput{
				Label:       account.Label,
				Username:    account.Username,
				AuthType:    account.AuthType,
				Password:    account.Password,
				PrivateKey:  account.PrivateKey,
				Passphrase:  account.Passphrase,
				Description: account.Description,
			})
		}
		importInput.Servers = append(importInput.Servers, ImportedServer{
			Input: ServerInput{
				Name:        server.Name,
				Group:       server.Group,
				Host:        server.Host,
				Port:        server.Port,
				Description: server.Description,
			},
			Accounts:            accounts,
			DefaultAccountIndex: defaultIndex,
			HostKeyFingerprint:  server.HostKeyFingerprint,
		})
	}
	imported, err := targetStore.ImportProject(importInput)
	if err != nil {
		t.Fatalf("导入项目失败：%v", err)
	}
	if imported.ID == sourceProject.ID {
		t.Fatal("导入项目应生成新的本地项目 ID")
	}
	if imported.Name != "测试项目" {
		t.Fatalf("不重名时导入项目名称应保持不变，实际：%q", imported.Name)
	}
	if len(imported.AllowedUsers) != 0 {
		t.Fatalf("导入项目不应继承源服务用户授权，实际：%+v", imported.AllowedUsers)
	}
	if imported.CreatedAt.IsZero() || len(imported.Servers) != 2 {
		t.Fatalf("导入项目基础信息不正确：%+v", imported)
	}

	importedByName := make(map[string]*Server, len(imported.Servers))
	for _, server := range imported.Servers {
		importedByName[server.Name] = server
	}
	importedPassword := importedByName["密码节点"]
	importedPasswordAccount := (*ServerAccount)(nil)
	if importedPassword != nil {
		importedPasswordAccount = importedPassword.DefaultAccount()
	}
	if importedPassword == nil || importedPasswordAccount == nil || importedPasswordAccount.Password != "import-source-password" ||
		importedPassword.Group != "生产环境" || importedPassword.Port != 2222 ||
		importedPassword.HostKeyFingerprint != "SHA256:import-password-node" {
		t.Fatalf("导入的密码服务器配置不正确：%+v", importedPassword)
	}
	if importedPassword.ID == passwordServer.ID {
		t.Fatal("导入服务器应生成新的本地服务器 ID")
	}
	importedKey := importedByName["私钥节点"]
	importedKeyAccount := (*ServerAccount)(nil)
	if importedKey != nil {
		importedKeyAccount = importedKey.DefaultAccount()
	}
	if importedKey == nil || importedKeyAccount == nil || !strings.Contains(importedKeyAccount.PrivateKey, "import-key-material") ||
		importedKeyAccount.Passphrase != "import-key-passphrase" ||
		importedKey.HostKeyFingerprint != "SHA256:import-key-node" {
		t.Fatalf("导入的私钥服务器配置不正确：%+v", importedKey)
	}

	// 目标服务应使用自己的 secret.key 重新加密凭据并原子写入 data.yaml。
	sourceKey, err := os.ReadFile(filepath.Join(sourceDir, "secret.key"))
	if err != nil {
		t.Fatalf("读取源服务密钥失败：%v", err)
	}
	targetKey, err := os.ReadFile(filepath.Join(targetDir, "secret.key"))
	if err != nil {
		t.Fatalf("读取目标服务密钥失败：%v", err)
	}
	if string(sourceKey) == string(targetKey) {
		t.Fatal("两个独立测试实例的加密密钥不应相同")
	}
	targetData, err := os.ReadFile(targetStore.DataPath())
	if err != nil {
		t.Fatalf("读取目标服务 data.yaml 失败：%v", err)
	}
	dataText := string(targetData)
	for _, plaintext := range []string{"import-source-password", "import-key-material", "import-key-passphrase"} {
		if strings.Contains(dataText, plaintext) {
			t.Fatalf("目标 data.yaml 不应保存明文凭据 %q：%s", plaintext, dataText)
		}
	}
	if !strings.Contains(dataText, secretPrefix) {
		t.Fatal("目标 data.yaml 应包含重新加密的凭据密文")
	}
	targetConfigAfter, err := os.ReadFile(targetStore.ConfigPath())
	if err != nil {
		t.Fatalf("读取导入后的目标 config.yaml 失败：%v", err)
	}
	if string(targetConfigAfter) != string(targetConfigBefore) {
		t.Fatal("导入项目不应改写目标服务的 config.yaml")
	}

	// 重新打开目标服务后应能使用目标密钥解密并还原服务器配置。
	reopened, err := Open(targetDir)
	if err != nil {
		t.Fatalf("重新打开目标服务失败：%v", err)
	}
	if got := len(reopened.ListProjects()); got != 2 {
		t.Fatalf("目标服务重新打开后应有 2 个项目，实际 %d 个", got)
	}
	reopenedPassword, err := reopened.GetServer(imported.ID, importedPassword.ID)
	if err != nil || reopenedPassword.DefaultAccount() == nil || reopenedPassword.DefaultAccount().Password != "import-source-password" {
		t.Fatalf("重新打开后密码服务器还原失败：%+v，错误：%v", reopenedPassword, err)
	}
	reopenedKey, err := reopened.GetServer(imported.ID, importedKey.ID)
	if err != nil || reopenedKey.DefaultAccount() == nil || !strings.Contains(reopenedKey.DefaultAccount().PrivateKey, "import-key-material") || reopenedKey.DefaultAccount().Passphrase != "import-key-passphrase" {
		t.Fatalf("重新打开后私钥服务器还原失败：%+v，错误：%v", reopenedKey, err)
	}
}

func TestImportProjectNameConflictAndLength(t *testing.T) {
	store, _ := tempStore(t)
	if err := store.Initialize("生产环境", "现有项目", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	first, err := store.ImportProject(ImportedProject{Name: "生产环境"})
	if err != nil {
		t.Fatalf("首次导入重名项目失败：%v", err)
	}
	if first.Name != "生产环境（导入）" {
		t.Fatalf("首次重名导入名称不正确：%q", first.Name)
	}
	second, err := store.ImportProject(ImportedProject{Name: " 生产环境 "})
	if err != nil {
		t.Fatalf("二次导入重名项目失败：%v", err)
	}
	if second.Name != "生产环境（导入 2）" {
		t.Fatalf("二次重名导入名称不正确：%q", second.Name)
	}
	// 不区分大小写判断重名。
	if _, err := store.AddProject("Case Project", ""); err != nil {
		t.Fatalf("新增英文项目失败：%v", err)
	}
	caseImported, err := store.ImportProject(ImportedProject{Name: "case project"})
	if err != nil {
		t.Fatalf("导入英文重名项目失败：%v", err)
	}
	if caseImported.Name != "case project（导入）" {
		t.Fatalf("英文项目重名时名称不正确：%q", caseImported.Name)
	}

	// 项目名称达到 64 字符时应截断原名并保留导入后缀，且不超过长度限制。
	longName := strings.Repeat("项", maxImportedProjectNameRunes)
	if _, err := store.AddProject(longName, ""); err != nil {
		t.Fatalf("新增最长名称项目失败：%v", err)
	}
	longImported, err := store.ImportProject(ImportedProject{Name: longName})
	if err != nil {
		t.Fatalf("导入最长名称重名项目失败：%v", err)
	}
	if len([]rune(longImported.Name)) > maxImportedProjectNameRunes {
		t.Fatalf("导入项目名称超过长度限制：%d", len([]rune(longImported.Name)))
	}
	if !strings.HasSuffix(longImported.Name, "（导入）") {
		t.Fatalf("导入项目应保留导入后缀，实际：%q", longImported.Name)
	}
}

func TestImportProjectValidationAtomic(t *testing.T) {
	store, _, project := initializedStore(t)
	dataBefore, err := os.ReadFile(store.DataPath())
	if err != nil {
		t.Fatalf("读取 data.yaml 失败：%v", err)
	}
	// 第二台服务器缺少密码，整个导入必须失败且不写入部分数据。
	_, err = store.ImportProject(ImportedProject{
		Name: "校验失败项目",
		Servers: []ImportedServer{
			{
				Input: ServerInput{Name: "合法节点", Host: "192.0.2.20", Port: 22},
				Accounts: []ServerAccountInput{{
					Username: "root",
					AuthType: AuthPassword,
					Password: "password",
				}},
			},
			{
				Input: ServerInput{Name: "非法节点", Host: "192.0.2.21", Port: 22},
				Accounts: []ServerAccountInput{{
					Username: "root",
					AuthType: AuthPassword,
					Password: "",
				}},
			},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "第 2 台服务器") {
		t.Fatalf("第二台服务器非法时应返回明确错误，实际：%v", err)
	}
	if got := len(store.ListProjects()); got != 1 {
		t.Fatalf("导入校验失败后不应新增项目，实际项目数：%d", got)
	}
	dataAfter, err := os.ReadFile(store.DataPath())
	if err != nil {
		t.Fatalf("读取校验失败后的 data.yaml 失败：%v", err)
	}
	if string(dataAfter) != string(dataBefore) {
		t.Fatal("导入校验失败后不应改写 data.yaml")
	}
	if _, err := store.ImportProject(ImportedProject{Name: "   "}); err == nil || !strings.Contains(err.Error(), "项目名称不能为空") {
		t.Fatalf("空项目名称应校验失败，实际：%v", err)
	}
	if _, err := store.ImportProject(ImportedProject{
		Name: "指纹过长项目",
		Servers: []ImportedServer{{
			Input: ServerInput{Name: "节点", Host: "192.0.2.22", Port: 22},
			Accounts: []ServerAccountInput{{
				Username: "root",
				AuthType: AuthPassword,
				Password: "password",
			}},
			HostKeyFingerprint: strings.Repeat("x", 257),
		}},
	}); err == nil || !strings.Contains(err.Error(), "主机密钥指纹不能超过 256 个字符") {
		t.Fatalf("过长主机指纹应校验失败，实际：%v", err)
	}
	if got := len(store.ListProjects()); got != 1 {
		t.Fatalf("空名称导入失败后项目数应保持不变，实际：%d", got)
	}

	// 不包含服务器的项目允许导入。
	empty, err := store.ImportProject(ImportedProject{Name: "空服务器项目", Description: "仅项目信息"})
	if err != nil {
		t.Fatalf("导入无服务器项目失败：%v", err)
	}
	if len(empty.Servers) != 0 || empty.Name != "空服务器项目" {
		t.Fatalf("无服务器导入结果不正确：%+v", empty)
	}
	if got, err := store.GetProject(project.ID); err != nil || got.Name != "测试项目" {
		t.Fatalf("导入操作不应影响原有项目：%+v，错误：%v", got, err)
	}
}
