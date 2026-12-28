package web

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"ssh-console-x/internal/config"
	"ssh-console-x/internal/projectexchange"
)

// doExchangeFormRequest 发送带会话 Cookie 的表单请求，并禁止自动跟随重定向。
func doExchangeFormRequest(t *testing.T, client *http.Client, baseURL, sessionID, method, requestPath string, form url.Values) (*http.Response, []byte) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, baseURL+requestPath, body)
	if err != nil {
		t.Fatalf("创建请求 %s %s 失败：%v", method, requestPath, err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if sessionID != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionID})
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("发送请求 %s %s 失败：%v", method, requestPath, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取响应 %s %s 失败：%v", method, requestPath, err)
	}
	return resp, data
}

// doExchangeMultipartRequest 发送带文件与服务端字段的 multipart 请求。
func doExchangeMultipartRequest(t *testing.T, client *http.Client, baseURL, sessionID, requestPath string, fields map[string]string, fileName string, fileData []byte) (*http.Response, []byte) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatalf("写入 multipart 字段失败：%v", err)
		}
	}
	if fileName != "" {
		part, err := writer.CreateFormFile("file", fileName)
		if err != nil {
			t.Fatalf("创建 multipart 文件字段失败：%v", err)
		}
		if _, err := part.Write(fileData); err != nil {
			t.Fatalf("写入 multipart 文件内容失败：%v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("结束 multipart 请求失败：%v", err)
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+requestPath, &buf)
	if err != nil {
		t.Fatalf("创建导入请求失败：%v", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if sessionID != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionID})
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("发送导入请求失败：%v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取导入响应失败：%v", err)
	}
	return resp, data
}

func TestProjectExportImportWeb(t *testing.T) {
	sourceStore, _, sourceProject, _ := newTestStore(t, false)
	sourceMember, err := sourceStore.AddUser("source-member", "member1234", config.RoleMember)
	if err != nil {
		t.Fatalf("新增源服务成员失败：%v", err)
	}
	if err := sourceStore.UpdateProjectWithAccessAndGroup(sourceProject.ID, sourceProject.Name, sourceProject.Description, "生产项目", []string{sourceMember.ID}); err != nil {
		t.Fatalf("设置源项目授权与分组失败：%v", err)
	}
	passwordServer, err := sourceStore.CreateServer(sourceProject.ID, config.ServerInput{
		Name:        "导出密码节点",
		Group:       "生产环境",
		Host:        "192.0.2.10",
		Port:        2222,
		Description: "用于导出测试",
	}, config.ServerAccountInput{
		Username: "root",
		AuthType: config.AuthPassword,
		Password: "web-export-password",
	})
	if err != nil {
		t.Fatalf("创建密码服务器失败：%v", err)
	}
	secondAccount, err := sourceStore.CreateServerAccount(sourceProject.ID, passwordServer.ID, config.ServerAccountInput{
		Username: "deploy", AuthType: config.AuthPassword, Password: "web-export-deploy-password",
	})
	if err != nil {
		t.Fatalf("创建第二个登录账号失败：%v", err)
	}
	monitorDisabled := false
	if _, err := sourceStore.UpdateServer(sourceProject.ID, passwordServer.ID, config.ServerInput{
		Name: "导出密码节点", Group: "生产环境", Host: "192.0.2.10", Port: 2222, Description: "用于导出测试",
		MonitorEnabled: &monitorDisabled, DiskMounts: []string{"/data/"},
	}, secondAccount.ID); err != nil {
		t.Fatalf("切换默认账号并设置监控配置失败：%v", err)
	}
	if err := sourceStore.SetHostKeyFingerprint(sourceProject.ID, passwordServer.ID, "SHA256:web-password-node"); err != nil {
		t.Fatalf("设置主机指纹失败：%v", err)
	}
	keyServer, err := sourceStore.CreateServer(sourceProject.ID, config.ServerInput{
		Name:       "导出私钥节点",
		Group:      "数据库",
		Host:       "192.0.2.11",
		Port:       22,
		DiskMounts: []string{"/var/"},
	}, config.ServerAccountInput{
		Username:   "deploy",
		AuthType:   config.AuthPrivateKey,
		PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nweb-export-key-material\n-----END OPENSSH PRIVATE KEY-----",
		Passphrase: "web-export-passphrase",
	})
	if err != nil {
		t.Fatalf("创建私钥服务器失败：%v", err)
	}
	if err := sourceStore.SetHostKeyFingerprint(sourceProject.ID, keyServer.ID, "SHA256:web-key-node"); err != nil {
		t.Fatalf("设置主机指纹失败：%v", err)
	}

	sourceWeb, err := New(sourceStore)
	if err != nil {
		t.Fatalf("创建源服务 Web 实例失败：%v", err)
	}
	defer sourceWeb.Close()
	sourceHTTP := httptest.NewServer(sourceWeb.Handler())
	defer sourceHTTP.Close()
	sourceAdmin := sourceStore.UserByUsername("admin")
	sourceAdminSession, err := sourceWeb.sessions.Create(sourceAdmin.ID)
	if err != nil {
		t.Fatalf("创建源服务管理员会话失败：%v", err)
	}
	sourceMemberSession, err := sourceWeb.sessions.Create(sourceMember.ID)
	if err != nil {
		t.Fatalf("创建源服务成员会话失败：%v", err)
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	// 管理员项目页应展示导入入口与每个项目的导出按钮；普通成员不展示且越权调用会被拒绝。
	resp, body := doExchangeFormRequest(t, noRedirect, sourceHTTP.URL, sourceAdminSession.ID, http.MethodGet, "/projects", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("导入项目")) ||
		!bytes.Contains(body, []byte("project-import-dialog")) ||
		!bytes.Contains(body, []byte("data-file-dropzone")) ||
		!bytes.Contains(body, []byte("file-dropzone-filename")) ||
		!bytes.Contains(body, []byte("最大 16 MiB")) ||
		!bytes.Contains(body, []byte("data-export-project")) {
		t.Fatalf("管理员项目页应展示项目导入导出入口：状态 %d，内容：%s", resp.StatusCode, string(body))
	}
	resp, body = doExchangeFormRequest(t, noRedirect, sourceHTTP.URL, sourceMemberSession.ID, http.MethodGet, "/projects", nil)
	if resp.StatusCode != http.StatusOK || bytes.Contains(body, []byte("导入项目")) ||
		bytes.Contains(body, []byte("project-import-dialog")) || bytes.Contains(body, []byte("data-export-project")) {
		t.Fatalf("普通成员项目页不应展示导入导出入口：状态 %d，内容：%s", resp.StatusCode, string(body))
	}
	resp, body = doExchangeFormRequest(t, noRedirect, sourceHTTP.URL, sourceMemberSession.ID, http.MethodPost, "/projects/"+sourceProject.ID+"/export", url.Values{
		"_csrf": {sourceMemberSession.CSRF}, "password": {"export-pass-1234"}, "password_confirm": {"export-pass-1234"},
	})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "无权操作") {
		t.Fatalf("普通成员导出项目应返回 403：%d %s", resp.StatusCode, string(body))
	}
	resp, _ = doExchangeMultipartRequest(t, noRedirect, sourceHTTP.URL, sourceMemberSession.ID, "/projects/import",
		map[string]string{"_csrf": sourceMemberSession.CSRF, "password": "export-pass-1234"}, "project.scx-proj", []byte("dummy"))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("普通成员导入项目应返回 403：%d", resp.StatusCode)
	}

	// 缺少 CSRF 的导出请求应被拒绝。
	resp, _ = doExchangeFormRequest(t, noRedirect, sourceHTTP.URL, sourceAdminSession.ID, http.MethodPost, "/projects/"+sourceProject.ID+"/export", url.Values{})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 的导出请求应返回 403：%d", resp.StatusCode)
	}

	// 管理员导出项目迁移包：密码由服务端自动生成 6 位随机字母数字。
	resp, exported := doExchangeFormRequest(t, noRedirect, sourceHTTP.URL, sourceAdminSession.ID, http.MethodPost, "/projects/"+sourceProject.ID+"/export", url.Values{
		"_csrf": {sourceAdminSession.CSRF},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("导出项目失败：%d %s", resp.StatusCode, string(exported))
	}
	if got := resp.Header.Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("导出响应类型不正确：%q", got)
	}
	if disposition := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(disposition, "attachment;") || !strings.Contains(disposition, ".scx-proj") {
		t.Fatalf("导出响应缺少 .scx-proj 下载文件名：%q", disposition)
	}
	if !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatalf("导出响应应禁止缓存：%q", resp.Header.Get("Cache-Control"))
	}
	exportPassword := resp.Header.Get("X-Export-Password")
	if !regexp.MustCompile(`^[A-Za-z0-9]{6}$`).MatchString(exportPassword) {
		t.Fatalf("导出响应应返回 6 位随机字母数字密码，实际：%q", exportPassword)
	}
	exportedText := string(exported)
	if !strings.HasPrefix(exportedText, "# SSH控制台-X 项目迁移包") || !strings.Contains(exportedText, "format: ssh-console-x-project") {
		t.Fatalf("导出内容不是 YAML 项目迁移包：%s", exportedText)
	}
	for _, plaintext := range []string{"web-export-password", "web-export-key-material", "web-export-passphrase", "192.0.2.10"} {
		if strings.Contains(exportedText, plaintext) {
			t.Fatalf("导出文件外层不应出现明文 %q：%s", plaintext, exportedText)
		}
	}

	// 目标服务使用独立密钥与独立项目，导入后应自动处理重名并重新加密保存。
	targetStore, _, targetProject, _ := newTestStore(t, false)
	targetWeb, err := New(targetStore)
	if err != nil {
		t.Fatalf("创建目标服务 Web 实例失败：%v", err)
	}
	defer targetWeb.Close()
	targetHTTP := httptest.NewServer(targetWeb.Handler())
	defer targetHTTP.Close()
	targetAdmin := targetStore.UserByUsername("admin")
	targetAdminSession, err := targetWeb.sessions.Create(targetAdmin.ID)
	if err != nil {
		t.Fatalf("创建目标服务管理员会话失败：%v", err)
	}

	// 缺少 CSRF、缺少文件与错误密码均应失败且不改动目标项目数据。
	resp, body = doExchangeMultipartRequest(t, noRedirect, targetHTTP.URL, targetAdminSession.ID, "/projects/import",
		map[string]string{"password": exportPassword}, "project.scx-proj", exported)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "请求已失效") {
		t.Fatalf("缺少 CSRF 的导入请求应返回 403：%d %s", resp.StatusCode, string(body))
	}
	resp, body = doExchangeMultipartRequest(t, noRedirect, targetHTTP.URL, targetAdminSession.ID, "/projects/import",
		map[string]string{"_csrf": targetAdminSession.CSRF, "password": exportPassword}, "", nil)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "请选择有效的 .scx-proj 项目迁移包文件") {
		t.Fatalf("缺少迁移包文件应返回 422：%d %s", resp.StatusCode, string(body))
	}
	resp, body = doExchangeMultipartRequest(t, noRedirect, targetHTTP.URL, targetAdminSession.ID, "/projects/import",
		map[string]string{"_csrf": targetAdminSession.CSRF, "password": "wrong-password"}, "project.scx-proj", exported)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "导入密码错误") {
		t.Fatalf("错误导出密码应返回 422 中文提示：%d %s", resp.StatusCode, string(body))
	}
	if got := len(targetStore.ListProjects()); got != 1 {
		t.Fatalf("导入失败不应新增项目，实际项目数：%d", got)
	}

	resp, body = doExchangeMultipartRequest(t, noRedirect, targetHTTP.URL, targetAdminSession.ID, "/projects/import",
		map[string]string{"_csrf": targetAdminSession.CSRF, "password": exportPassword}, "project.scx-proj", exported)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("导入项目应成功并跳转：%d %s", resp.StatusCode, string(body))
	}
	location := resp.Header.Get("Location")
	if !strings.HasPrefix(location, "/projects/") {
		t.Fatalf("导入成功应跳转到导入后的项目：%q", location)
	}
	parsedLocation, err := url.Parse(location)
	if err != nil {
		t.Fatalf("解析跳转地址失败：%v", err)
	}
	message := parsedLocation.Query().Get("msg")
	if !strings.Contains(message, "已导入") || !strings.Contains(message, "默认仅管理员可访问") {
		t.Fatalf("导入成功提示不正确：%q", message)
	}

	projects := targetStore.ListProjects()
	if len(projects) != 2 {
		t.Fatalf("导入后目标服务应有 2 个项目，实际：%d", len(projects))
	}
	var imported *config.Project
	for _, project := range projects {
		if project.ID == targetProject.ID {
			continue
		}
		imported = project
	}
	if imported == nil || imported.Name != "测试项目（导入）" {
		t.Fatalf("导入项目名称重名处理不正确：%+v", imported)
	}
	if parsedLocation.Path != "/projects/"+imported.ID {
		t.Fatalf("导入跳转地址应指向新项目，实际：%q", parsedLocation.Path)
	}
	if len(imported.AllowedUsers) != 0 {
		t.Fatalf("导入项目不应继承源服务用户授权：%+v", imported.AllowedUsers)
	}
	if imported.Group != "生产项目" {
		t.Fatalf("导入项目应携带原分组，实际：%q", imported.Group)
	}
	if len(imported.Servers) != 2 {
		t.Fatalf("导入项目应包含 2 台服务器，实际：%d", len(imported.Servers))
	}
	importedByName := make(map[string]*config.Server, 2)
	for _, server := range imported.Servers {
		importedByName[server.Name] = server
	}
	importedPassword := importedByName["导出密码节点"]
	if importedPassword == nil || importedPassword.DefaultAccount() == nil ||
		importedPassword.DefaultAccount().Username != "deploy" ||
		importedPassword.DefaultAccount().Password != "web-export-deploy-password" ||
		len(importedPassword.Accounts) != 2 ||
		importedPassword.Group != "生产环境" || importedPassword.Port != 2222 ||
		importedPassword.HostKeyFingerprint != "SHA256:web-password-node" ||
		importedPassword.MonitoringEnabled() || !reflect.DeepEqual(importedPassword.DiskMounts, []string{"/data"}) ||
		importedPassword.ID == passwordServer.ID {
		t.Fatalf("导入的密码服务器不正确：%+v", importedPassword)
	}
	var importedRoot *config.ServerAccount
	for _, account := range importedPassword.Accounts {
		if account.Username == "root" {
			importedRoot = account
		}
	}
	if importedRoot == nil || importedRoot.Password != "web-export-password" {
		t.Fatalf("导入服务器应保留全部登录账号及凭据：%+v", importedPassword.Accounts)
	}
	importedKey := importedByName["导出私钥节点"]
	if importedKey == nil || importedKey.DefaultAccount() == nil ||
		!strings.Contains(importedKey.DefaultAccount().PrivateKey, "web-export-key-material") ||
		importedKey.DefaultAccount().Passphrase != "web-export-passphrase" ||
		importedKey.HostKeyFingerprint != "SHA256:web-key-node" ||
		!importedKey.MonitoringEnabled() || !reflect.DeepEqual(importedKey.DiskMounts, []string{"/var"}) ||
		importedKey.ID == keyServer.ID {
		t.Fatalf("导入的私钥服务器不正确：%+v", importedKey)
	}

	sourceKey, err := os.ReadFile(filepath.Join(sourceStore.DataDir(), "secret.key"))
	if err != nil {
		t.Fatalf("读取源服务密钥失败：%v", err)
	}
	targetKey, err := os.ReadFile(filepath.Join(targetStore.DataDir(), "secret.key"))
	if err != nil {
		t.Fatalf("读取目标服务密钥失败：%v", err)
	}
	if string(sourceKey) == string(targetKey) {
		t.Fatal("源服务与目标服务应使用不同的加密密钥")
	}
	targetData, err := os.ReadFile(targetStore.DataPath())
	if err != nil {
		t.Fatalf("读取目标服务 data.yaml 失败：%v", err)
	}
	for _, plaintext := range []string{"web-export-password", "web-export-deploy-password", "web-export-key-material", "web-export-passphrase"} {
		if strings.Contains(string(targetData), plaintext) {
			t.Fatalf("目标 data.yaml 不应保存明文凭据 %q：%s", plaintext, string(targetData))
		}
	}
	reopened, err := config.Open(targetStore.DataDir())
	if err != nil {
		t.Fatalf("重新打开目标服务失败：%v", err)
	}
	reopenedServer, err := reopened.GetServer(imported.ID, importedPassword.ID)
	if err != nil || reopenedServer.DefaultAccount() == nil || reopenedServer.DefaultAccount().Password != "web-export-deploy-password" {
		t.Fatalf("目标服务重新打开后无法还原服务器密码：%+v，错误：%v", reopenedServer, err)
	}

	// 再次导入同名项目时应自动生成递增后缀名称。
	resp, body = doExchangeMultipartRequest(t, noRedirect, targetHTTP.URL, targetAdminSession.ID, "/projects/import",
		map[string]string{"_csrf": targetAdminSession.CSRF, "password": exportPassword}, "project.scx-proj", exported)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("重复导入项目应成功：%d %s", resp.StatusCode, string(body))
	}
	names := make([]string, 0, 3)
	for _, project := range targetStore.ListProjects() {
		names = append(names, project.Name)
	}
	joined := strings.Join(names, "|")
	if !strings.Contains(joined, "测试项目（导入 2）") {
		t.Fatalf("重复导入应生成递增后缀项目名，实际项目：%s", joined)
	}
}

func TestProjectImportUsesConfiguredPackageLimit(t *testing.T) {
	dir := t.TempDir()
	configYAML := `project_exchange:
  max_package_mb: 1
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(configYAML), 0o600); err != nil {
		t.Fatalf("写入测试配置失败：%v", err)
	}
	store, err := config.Open(dir)
	if err != nil {
		t.Fatalf("打开测试配置失败：%v", err)
	}
	if err := store.Initialize("限额测试项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	if got := store.ProjectExchangeConfig().MaxPackageMB; got != 1 {
		t.Fatalf("项目迁移包大小配置未生效：%d", got)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	admin := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建管理员会话失败：%v", err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	_, body := doExchangeFormRequest(t, client, httpServer.URL, session.ID, http.MethodGet, "/projects", nil)
	if !strings.Contains(string(body), "最大 1 MiB") {
		t.Fatalf("项目页应展示配置后的迁移包大小限制：%s", string(body))
	}

	// 超过 1 MiB 的文件应被拒绝，且在服务端校验阶段返回配置后的限制提示。
	oversized := bytes.Repeat([]byte("x"), 1<<20+1)
	resp, body := doExchangeMultipartRequest(t, client, httpServer.URL, session.ID, "/projects/import",
		map[string]string{"_csrf": session.CSRF, "password": "export-pass-1234"}, "oversized"+projectexchange.FileExtension, oversized)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(body), "项目迁移包超过 1 MiB 的大小限制") {
		t.Fatalf("超过配置限制的迁移包应返回 413 提示：%d %s", resp.StatusCode, string(body))
	}

	// 请求体明显超过配置限额加 multipart 预留空间时，也应由外层请求限制拦截。
	huge := bytes.Repeat([]byte("y"), 3<<20)
	resp, body = doExchangeMultipartRequest(t, client, httpServer.URL, session.ID, "/projects/import",
		map[string]string{"_csrf": session.CSRF, "password": "export-pass-1234"}, "huge"+projectexchange.FileExtension, huge)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(body), "上传的项目迁移包超过 1 MiB 的大小限制") {
		t.Fatalf("超过请求体限制的迁移包应返回 413 提示：%d %s", resp.StatusCode, string(body))
	}
}
