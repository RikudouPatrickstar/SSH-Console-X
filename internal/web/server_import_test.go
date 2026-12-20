package web

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"ssh-console-x/internal/config"
)

func TestExternalServerCSVImportWeb(t *testing.T) {
	store, _, _, _ := newTestStore(t, false)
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
	before := len(store.ListProjects())

	// “导入项目”弹窗内同时提供项目迁移包与 SSH 服务器清单两种类型。
	_, page := doExchangeFormRequest(t, client, httpServer.URL, session.ID, http.MethodGet, "/projects", nil)
	pageText := string(page)
	if !strings.Contains(pageText, `data-import-tab="servers"`) || !strings.Contains(pageText, `data-import-tab="package"`) ||
		!strings.Contains(pageText, `action="/projects/import"`) || strings.Contains(pageText, `id="server-import-dialog"`) {
		t.Fatalf("项目管理页应通过单一导入项目弹窗兼容服务器清单导入：%s", pageText)
	}

	csv := "名称,主机,用户名,密码\nweb-01,10.0.0.11,root,very-secret\nweb-01,10.0.0.11,root,very-secret\nweb-01,10.0.0.11,deploy,\n"
	resp, body := doExchangeMultipartRequest(t, client, httpServer.URL, session.ID,
		"/projects/import?import_type=servers", map[string]string{"_csrf": session.CSRF}, "servers.csv", []byte(csv))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("导入应重定向到新项目，实际 %d：%s", resp.StatusCode, string(body))
	}
	if !strings.Contains(resp.Header.Get("Location"), "/projects/") || !strings.Contains(resp.Header.Get("Location"), "123456") {
		t.Fatalf("成功提示应跳转项目页并说明默认密码，实际：%s", resp.Header.Get("Location"))
	}
	if len(store.ListProjects()) != before+1 {
		t.Fatalf("导入应只新增一个项目")
	}

	// 错误文件不能创建项目，错误提示包含行号且不回显密码。
	invalid := "名称,主机,用户名,密码\nweb-02,10.0.0.12,root,do-not-echo\nweb-02,10.0.0.13,root,do-not-echo\n"
	resp, body = doExchangeMultipartRequest(t, client, httpServer.URL, session.ID,
		"/projects/import?import_type=servers", map[string]string{"_csrf": session.CSRF}, "bad.csv", []byte(invalid))
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("错误文件应返回 422，实际 %d", resp.StatusCode)
	}
	if !strings.Contains(string(body), "第 3 行") || strings.Contains(string(body), "do-not-echo") {
		t.Fatalf("错误提示应定位行号且不泄露密码：%s", string(body))
	}
	if len(store.ListProjects()) != before+1 {
		t.Fatalf("校验失败不应创建项目")
	}
}

func TestSetupWithImportedServerCSV(t *testing.T) {
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("打开存储失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Get(httpServer.URL + "/setup")
	if err != nil {
		t.Fatalf("访问初始化页失败：%v", err)
	}
	resp.Body.Close()
	csrf := ""
	for _, cookie := range resp.Cookies() {
		if cookie.Name == csrfCookieName {
			csrf = cookie.Value
		}
	}
	if csrf == "" {
		t.Fatalf("初始化页应签发 CSRF Cookie")
	}
	postSetup := func(csv string) (*http.Response, string) {
		t.Helper()
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		fields := map[string]string{
			"_csrf": csrf, "setup_token": webServer.setupToken, "project_mode": "import",
			"username": "admin", "password": "admin-pass-123", "password_confirm": "admin-pass-123",
		}
		for key, value := range fields {
			_ = writer.WriteField(key, value)
		}
		part, _ := writer.CreateFormFile("file", "servers.csv")
		_, _ = part.Write([]byte(csv))
		_ = writer.Close()
		req, reqErr := http.NewRequest(http.MethodPost, httpServer.URL+"/setup", &buf)
		if reqErr != nil {
			t.Fatalf("创建初始化请求失败：%v", reqErr)
		}
		req.Header.Set("Content-Type", writer.FormDataContentType())
		response, doErr := client.Do(req)
		if doErr != nil {
			t.Fatalf("提交初始化失败：%v", doErr)
		}
		defer response.Body.Close()
		data, _ := io.ReadAll(response.Body)
		return response, string(data)
	}

	// 非法 CSV 不应创建管理员或项目，以便用户重新提交。
	resp, body := postSetup("名称,主机\nweb,10.0.0.11\n")
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "缺少必需列") {
		t.Fatalf("非法清单应返回可读错误，实际 %d：%s", resp.StatusCode, string(body))
	}
	if store.Initialized() {
		t.Fatalf("初始化导入失败后不应留下管理员或项目")
	}

	valid := "名称,主机,用户名,密码\nweb-01,10.0.0.11,root,setup-secret\n"
	resp, body = postSetup(valid)
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login?msg=") {
		t.Fatalf("初始化导入成功应跳转登录页，实际 %d：%s", resp.StatusCode, string(body))
	}
	if !store.Initialized() || store.UserByUsername("admin") == nil {
		t.Fatalf("应创建管理员并完成初始化")
	}
	projects := store.ListProjects()
	if len(projects) != 1 || !strings.HasPrefix(projects[0].Name, "外部导入-") {
		t.Fatalf("应自动创建外部导入项目：%+v", projects)
	}
	if len(projects[0].Servers) != 1 || projects[0].Servers[0].Accounts[0].Password != "setup-secret" {
		t.Fatalf("导入服务器配置不正确：%+v", projects[0].Servers)
	}
}
