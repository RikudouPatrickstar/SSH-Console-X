package web

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"ssh-console-x/internal/config"
)

func TestAuthPagesUseUnifiedToastMarkup(t *testing.T) {
	authLayoutRaw, err := fs.ReadFile(templateFiles, "templates/auth_layout.html")
	if err != nil {
		t.Fatalf("读取登录布局模板失败：%v", err)
	}
	authLayout := string(authLayoutRaw)
	for _, snippet := range []string{
		`class="page-toast-region"`,
		`class="page-toast page-toast-success"`,
		`data-toast-dismiss-ms="5000"`,
		`data-page-toast`,
		`data-dismiss-toast`,
		`{{if and .Error .ErrorAsToast}}`,
		`class="page-toast page-toast-error"`,
	} {
		if !strings.Contains(authLayout, snippet) {
			t.Fatalf("登录布局缺少悬浮提示结构：%s", snippet)
		}
	}
	if strings.Contains(authLayout, "auth-alert") || strings.Contains(authLayout, `class="alert alert-success"`) {
		t.Fatalf("登录布局不应继续使用正文内联提示")
	}

	for _, name := range []string{"templates/login.html", "templates/setup.html"} {
		raw, err := fs.ReadFile(templateFiles, name)
		if err != nil {
			t.Fatalf("读取模板失败 %s：%v", name, err)
		}
		content := string(raw)
		if strings.Contains(content, `class="alert alert-error"`) || strings.Contains(content, "{{if .Error}}") {
			t.Fatalf("模板 %s 不应继续在卡片内渲染错误提示", name)
		}
	}

	errorPageRaw, err := fs.ReadFile(templateFiles, "templates/error.html")
	if err != nil {
		t.Fatalf("读取错误页模板失败：%v", err)
	}
	if !strings.Contains(string(errorPageRaw), `class="error-message">{{.Error}}`) {
		t.Fatalf("独立错误页应继续在卡片内展示错误正文")
	}

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"function clearSavedScrollPositions()",
		"clearSavedScrollPositions();",
		"  removeFlashMessageQueryParam();",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("登录页适配缺少脚本逻辑：%s", snippet)
		}
	}

	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		".auth-body .page-toast-region {",
		"top: max(24px, env(safe-area-inset-top, 0px));",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("登录页悬浮提示样式缺少规则：%s", snippet)
		}
	}
	for _, obsolete := range []string{".auth-alert {", ".auth-card .alert {"} {
		if strings.Contains(css, obsolete) {
			t.Fatalf("登录页内联提示样式应已清理：%s", obsolete)
		}
	}
}

func TestAuthErrorsRenderAsToastAndErrorPageStaysInline(t *testing.T) {
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("打开测试配置失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	get := func(path string) (*http.Response, string) {
		t.Helper()
		resp, getErr := client.Get(httpServer.URL + path)
		if getErr != nil {
			t.Fatalf("GET %s 失败：%v", path, getErr)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	post := func(path string, values url.Values) (*http.Response, string) {
		t.Helper()
		resp, postErr := client.PostForm(httpServer.URL+path, values)
		if postErr != nil {
			t.Fatalf("POST %s 失败：%v", path, postErr)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}

	// 初始化页面错误应通过悬浮提示展示，且表单字段继续回填。
	_, setupPage := get("/setup")
	setupCSRF := extractCSRF(t, []byte(setupPage))
	resp, setupErrorBody := post("/setup", url.Values{
		"_csrf":            {setupCSRF},
		"setup_token":      {"错误的令牌"},
		"project_name":     {"生产项目"},
		"username":         {"admin"},
		"password":         {"admin1234"},
		"password_confirm": {"admin1234"},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("错误初始化令牌应返回 403，实际：%d", resp.StatusCode)
	}
	if !strings.Contains(setupErrorBody, `class="page-toast page-toast-error"`) ||
		!strings.Contains(setupErrorBody, "初始化令牌无效") ||
		strings.Contains(setupErrorBody, `class="alert alert-error"`) {
		t.Fatalf("初始化错误应渲染为悬浮提示：%s", setupErrorBody)
	}

	if err := store.Initialize("测试项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化测试配置失败：%v", err)
	}
	// 登录失败应通过悬浮提示展示，不改变登录卡片布局。
	_, loginPage := get("/login")
	if !strings.Contains(inputTagByID(t, loginPage, "login-username"), " autofocus") {
		t.Fatalf("首次打开登录页时用户名输入框应自动聚焦：%s", loginPage)
	}
	if strings.Contains(inputTagByID(t, loginPage, "login-password"), " autofocus") {
		t.Fatalf("首次打开登录页时密码输入框不应自动聚焦：%s", loginPage)
	}
	loginCSRF := extractCSRF(t, []byte(loginPage))
	resp, loginErrorBody := post("/login", url.Values{
		"_csrf":    {loginCSRF},
		"username": {"admin"},
		"password": {"错误密码"},
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("错误密码应返回 401，实际：%d", resp.StatusCode)
	}
	if !strings.Contains(loginErrorBody, `class="page-toast page-toast-error"`) ||
		!strings.Contains(loginErrorBody, "用户名或密码错误") ||
		strings.Contains(loginErrorBody, `class="alert alert-error"`) {
		t.Fatalf("登录错误应渲染为悬浮提示：%s", loginErrorBody)
	}
	if strings.Contains(inputTagByID(t, loginErrorBody, "login-username"), " autofocus") {
		t.Fatalf("登录失败回填用户名后，用户名输入框不应抢占焦点：%s", loginErrorBody)
	}
	if !strings.Contains(inputTagByID(t, loginErrorBody, "login-password"), " autofocus") {
		t.Fatalf("登录失败回填用户名后，密码输入框应自动聚焦：%s", loginErrorBody)
	}

	// 独立错误页仍将错误正文渲染在页面卡片中，不额外弹出 toast。
	resp, notFoundBody := get("/not-exist-page")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("未知路径应返回 404，实际：%d", resp.StatusCode)
	}
	if !strings.Contains(notFoundBody, `class="error-message"`) ||
		strings.Contains(notFoundBody, `class="page-toast page-toast-error"`) {
		t.Fatalf("独立错误页应保持卡片内错误正文且不弹出 toast：%s", notFoundBody)
	}
}

// inputTagByID 返回页面中指定 ID 的 input 标签源码，用于校验属性渲染结果。
func inputTagByID(t *testing.T, body, id string) string {
	t.Helper()
	marker := `id="` + id + `"`
	markerIndex := strings.Index(body, marker)
	if markerIndex < 0 {
		t.Fatalf("页面缺少 ID 为 %s 的输入框：%s", id, body)
	}
	start := strings.LastIndex(body[:markerIndex], "<input")
	if start < 0 {
		t.Fatalf("ID 为 %s 的输入框标签不完整：%s", id, body)
	}
	endOffset := strings.Index(body[start:], ">")
	if endOffset < 0 {
		t.Fatalf("ID 为 %s 的输入框缺少结束符：%s", id, body)
	}
	return body[start : start+endOffset+1]
}
