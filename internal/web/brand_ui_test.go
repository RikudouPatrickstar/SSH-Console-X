package web

import (
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ssh-console-x/internal/config"
)

// TestBrandMarkIsUnifiedMonochromeSVG 校验顶部导航与认证页共用同一套黑白灰 SVG 品牌标识。
func TestBrandMarkIsUnifiedMonochromeSVG(t *testing.T) {
	for _, name := range []string{"templates/layout.html", "templates/auth_layout.html"} {
		raw, err := fs.ReadFile(templateFiles, name)
		if err != nil {
			t.Fatalf("读取模板失败 %s：%v", name, err)
		}
		content := string(raw)
		if !strings.Contains(content, `{{template "brand_mark" .}}`) {
			t.Fatalf("模板 %s 应引用统一品牌标识片段", name)
		}
		if strings.Contains(content, `<span class="brand-mark`) {
			t.Fatalf("模板 %s 不应继续使用文本品牌标识", name)
		}
	}

	brandRaw, err := fs.ReadFile(templateFiles, "templates/brand.html")
	if err != nil {
		t.Fatalf("读取品牌标识模板失败：%v", err)
	}
	brand := string(brandRaw)
	for _, snippet := range []string{
		`{{define "brand_mark"}}`,
		`<svg class="brand-mark"`,
		`class="brand-mark-bg"`,
		`class="brand-mark-fg"`,
		`d="M10.5 10.5 16 16l-5.5 5.5M18.5 22H24"`,
		`aria-hidden="true"`,
	} {
		if !strings.Contains(brand, snippet) {
			t.Fatalf("品牌标识片段缺少预期内容：%s", snippet)
		}
	}

	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		"--brand-mark-bg: #f1f5f9;",
		"--brand-mark-fg: #0b1220;",
		".auth-brand .brand-mark {",
		"--brand-mark-bg: #111827;",
		"--brand-mark-fg: #f8fafc;",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("品牌图标样式缺少预期规则：%s", snippet)
		}
	}
	if strings.Contains(css, "box-shadow: 0 6px 18px -8px rgba(56, 189, 248, 0.8)") {
		t.Fatal("品牌图标不应保留蓝色光晕样式")
	}
}

// TestUserMenuHasNoAvatar 校验顶部导航账号按钮不再显示头像，同时保留用户名与下拉菜单。
func TestUserMenuHasNoAvatar(t *testing.T) {
	raw, err := fs.ReadFile(templateFiles, "templates/layout.html")
	if err != nil {
		t.Fatalf("读取布局模板失败：%v", err)
	}
	layout := string(raw)

	// 顶部导航中不应再出现头像元素
	headerStart := strings.Index(layout, `<header class="app-header">`)
	headerEnd := strings.Index(layout, `</header>`)
	if headerStart < 0 || headerEnd < 0 || headerEnd <= headerStart {
		t.Fatal("布局模板缺少顶部导航区域")
	}
	header := layout[headerStart:headerEnd]
	if strings.Contains(header, `class="avatar`) {
		t.Fatal("顶部导航账号按钮不应再显示用户头像")
	}
	for _, snippet := range []string{
		`id="user-menu-button"`,
		`class="user-name"`,
		`class="user-chevron"`,
		`id="user-menu-panel"`,
		`href="/account/password" role="menuitem">修改密码</a>`,
	} {
		if !strings.Contains(header, snippet) {
			t.Fatalf("顶部导航账号按钮缺少预期内容：%s", snippet)
		}
	}

	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	if strings.Contains(css, ".user-name,\n  .role-tag {") {
		t.Fatal("窄屏下不应同时隐藏用户名与角色标签")
	}
	// 窄屏只隐藏角色标签，保留用户名以便账号按钮仍可识别
	if !strings.Contains(css, ".user-trigger {\n    min-height: 38px;\n    padding: 6px 11px;\n  }") {
		t.Fatal("窄屏下应为账号按钮设置合适的点击高度与内边距")
	}
	if !strings.Contains(css, ".role-tag {\n    display: none;\n  }") {
		t.Fatal("窄屏下应保留隐藏角色标签的样式")
	}
}

// TestFaviconLinksAndAssets 校验三类页面布局均声明浏览器标签图标，且图标静态资源可正常访问。
func TestFaviconLinksAndAssets(t *testing.T) {
	for _, name := range []string{
		"templates/layout.html",
		"templates/auth_layout.html",
		"templates/terminal.html",
	} {
		raw, err := fs.ReadFile(templateFiles, name)
		if err != nil {
			t.Fatalf("读取模板失败 %s：%v", name, err)
		}
		content := string(raw)
		for _, snippet := range []string{
			`<link rel="icon" href="{{asset "/static/img/favicon.svg"}}" type="image/svg+xml">`,
			`<link rel="icon" href="{{asset "/static/img/favicon-16x16.png"}}" sizes="16x16" type="image/png">`,
			`<link rel="icon" href="{{asset "/static/img/favicon-32x32.png"}}" sizes="32x32" type="image/png">`,
			`<link rel="icon" href="{{asset "/static/img/favicon-48x48.png"}}" sizes="48x48" type="image/png">`,
			`<link rel="icon" href="{{asset "/static/img/icon-192.png"}}" sizes="192x192" type="image/png">`,
			`<link rel="icon" href="{{asset "/static/img/icon-512.png"}}" sizes="512x512" type="image/png">`,
			`<link rel="apple-touch-icon" href="{{asset "/static/img/apple-touch-icon.png"}}" sizes="180x180">`,
			`<link rel="manifest" href="{{asset "/static/img/site.webmanifest"}}">`,
		} {
			if !strings.Contains(content, snippet) {
				t.Fatalf("模板 %s 缺少图标声明：%s", name, snippet)
			}
		}
	}

	faviconRaw, err := fs.ReadFile(staticFiles, "static/img/favicon.svg")
	if err != nil {
		t.Fatalf("读取 favicon.svg 失败：%v", err)
	}
	favicon := string(faviconRaw)
	for _, snippet := range []string{
		`fill="#111827"`,
		`stroke="#f8fafc"`,
		`d="M10.5 10.5 16 16l-5.5 5.5M18.5 22H24"`,
	} {
		if !strings.Contains(favicon, snippet) {
			t.Fatalf("favicon.svg 缺少预期内容：%s", snippet)
		}
	}

	manifestRaw, err := fs.ReadFile(staticFiles, "static/img/site.webmanifest")
	if err != nil {
		t.Fatalf("读取 site.webmanifest 失败：%v", err)
	}
	var manifest struct {
		Name  string `json:"name"`
		Icons []struct {
			Src   string `json:"src"`
			Sizes string `json:"sizes"`
			Type  string `json:"type"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatalf("解析 site.webmanifest 失败：%v", err)
	}
	manifestSizes := make(map[string]string, len(manifest.Icons))
	for _, icon := range manifest.Icons {
		manifestSizes[icon.Sizes] = icon.Src
	}
	for _, size := range []string{"192x192", "512x512"} {
		if manifestSizes[size] == "" {
			t.Fatalf("Web App Manifest 缺少 %s 图标", size)
		}
	}

	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("打开测试配置失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	assetCases := []struct {
		path        string
		contentType string
	}{
		{"/static/img/favicon.svg", "image/svg+xml"},
		{"/static/img/favicon-16x16.png", "image/png"},
		{"/static/img/favicon-32x32.png", "image/png"},
		{"/static/img/favicon-48x48.png", "image/png"},
		{"/static/img/icon-192.png", "image/png"},
		{"/static/img/icon-512.png", "image/png"},
		{"/static/img/apple-touch-icon.png", "image/png"},
		{"/static/img/site.webmanifest", "application/manifest+json"},
		{"/favicon.ico", "image/vnd.microsoft.icon"},
	}
	for _, icon := range manifest.Icons {
		assetCases = append(assetCases, struct {
			path        string
			contentType string
		}{icon.Src, icon.Type})
	}
	for _, tc := range assetCases {
		resp, getErr := http.Get(httpServer.URL + tc.path)
		if getErr != nil {
			t.Fatalf("GET %s 失败：%v", tc.path, getErr)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("图标资源 %s 应返回 200，实际：%d", tc.path, resp.StatusCode)
		}
		if got := resp.Header.Get("Content-Type"); got != tc.contentType {
			t.Fatalf("图标资源 %s 的 Content-Type 应为 %s，实际：%s", tc.path, tc.contentType, got)
		}
		if len(body) == 0 {
			t.Fatalf("图标资源 %s 不应为空", tc.path)
		}
	}

	loginResp, err := http.Get(httpServer.URL + "/login")
	if err != nil {
		t.Fatalf("GET /login 失败：%v", err)
	}
	loginBody, _ := io.ReadAll(loginResp.Body)
	_ = loginResp.Body.Close()
	loginHTML := string(loginBody)
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("登录页应返回 200，实际：%d", loginResp.StatusCode)
	}
	for _, snippet := range []string{
		`<svg class="brand-mark"`,
		`rel="icon" href="/static/img/favicon.svg?v=`,
		`rel="icon" href="/static/img/icon-512.png?v=`,
		`rel="manifest" href="/static/img/site.webmanifest?v=`,
	} {
		if !strings.Contains(loginHTML, snippet) {
			t.Fatalf("登录页缺少品牌图标或 favicon 声明：%s", snippet)
		}
	}
}
