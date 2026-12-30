package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"ssh-console-x/internal/config"
)

// newServerAccountJSONTestEnv 创建带一台服务器与登录会话的测试环境，用于验证账号与指纹 JSON 接口。
func newServerAccountJSONTestEnv(t *testing.T) (*config.Store, *Server, *httptest.Server, *config.Project, *config.Server, string) {
	t.Helper()
	store, _, project, _ := newTestStore(t, false)
	server, err := store.CreateServer(project.ID, config.ServerInput{
		Name: "JSON 节点",
		Host: "192.0.2.10",
		Port: 22,
	}, config.ServerAccountInput{
		Username: "root",
		AuthType: config.AuthPassword,
		Password: "root-password",
	})
	if err != nil {
		t.Fatalf("创建测试服务器失败：%v", err)
	}
	if err := store.SetHostKeyFingerprint(project.ID, server.ID, "SHA256:json-test"); err != nil {
		t.Fatalf("设置测试主机密钥指纹失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	t.Cleanup(httpServer.Close)
	admin := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	return store, webServer, httpServer, project, server, session.ID
}

// parseJSONBody 解析响应 JSON 断言字段。
func parseJSONBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("解析 JSON 响应失败：%v，内容：%s", err, string(body))
	}
	return payload
}

// TestServerAccountJSONResponses 验证账号与清除指纹接口在 Accept 为 JSON 时返回完整字段并保留非 JSON 行为。
func TestServerAccountJSONResponses(t *testing.T) {
	store, _, httpServer, project, server, sessionID := newServerAccountJSONTestEnv(t)
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	do := func(method, requestPath string, form url.Values, acceptJSON bool, withSession bool) (*http.Response, []byte) {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequest(method, httpServer.URL+requestPath, body)
		if err != nil {
			t.Fatalf("创建请求失败：%v", err)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if acceptJSON {
			req.Header.Set("Accept", "application/json")
		}
		if withSession {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionID})
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("发送请求失败：%v", err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp, data
	}
	doForm := func(method, requestPath string, form url.Values, acceptJSON bool) (*http.Response, []byte) {
		t.Helper()
		return do(method, requestPath, form, acceptJSON, true)
	}
	assertJSONError := func(resp *http.Response, body []byte, wantStatus int, wantErrorPart string) {
		t.Helper()
		if resp.StatusCode != wantStatus {
			t.Fatalf("期望状态 %d，实际 %d，内容：%s", wantStatus, resp.StatusCode, string(body))
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("期望 JSON Content-Type，实际：%s", ct)
		}
		payload := parseJSONBody(t, body)
		if payload["ok"] != false {
			t.Fatalf("错误响应 ok 应为 false：%s", string(body))
		}
		message, _ := payload["error"].(string)
		if message == "" || (wantErrorPart != "" && !strings.Contains(message, wantErrorPart)) {
			t.Fatalf("错误提示不符合预期，期望包含 %q，实际：%q", wantErrorPart, message)
		}
	}

	editPath := "/projects/" + project.ID + "/servers/" + server.ID + "/edit"
	resp, body := doForm(http.MethodGet, editPath, nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("访问编辑页失败：%d", resp.StatusCode)
	}
	csrf := extractCSRF(t, body)

	// 未登录 JSON 请求返回 401，未登录普通请求仍跳转登录页。
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/servers/"+server.ID+"/accounts", url.Values{
		"_csrf": {"x"}, "username": {"nobody"}, "auth_type": {"password"}, "password": {"p"},
	}, true, false)
	assertJSONError(resp, body, http.StatusUnauthorized, "登录")
	resp, _ = do(http.MethodPost, "/projects/"+project.ID+"/servers/"+server.ID+"/accounts", url.Values{
		"_csrf": {"x"}, "username": {"nobody"}, "auth_type": {"password"}, "password": {"p"},
	}, false, false)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("未登录非 JSON 请求应跳转登录页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// CSRF 失败 JSON 请求返回 403。
	resp, body = doForm(http.MethodPost, "/projects/"+project.ID+"/servers/"+server.ID+"/accounts", url.Values{
		"_csrf": {"bad"}, "username": {"deploy"}, "auth_type": {"password"}, "password": {"p"},
	}, true)
	assertJSONError(resp, body, http.StatusForbidden, "表单校验失败")

	// 表单解析失败 JSON 请求返回 400。
	parseReq, _ := http.NewRequest(http.MethodPost, httpServer.URL+"/projects/"+project.ID+"/servers/"+server.ID+"/accounts", strings.NewReader("%zz"))
	parseReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	parseReq.Header.Set("Accept", "application/json")
	parseReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionID})
	parseResp, err := client.Do(parseReq)
	if err != nil {
		t.Fatalf("发送解析失败请求失败：%v", err)
	}
	parseBody, _ := io.ReadAll(parseResp.Body)
	_ = parseResp.Body.Close()
	assertJSONError(parseResp, parseBody, http.StatusBadRequest, "表单数据无法解析")

	// 新增账号返回最新账号行与默认账号 ID。
	accountsPath := "/projects/" + project.ID + "/servers/" + server.ID + "/accounts"
	resp, body = doForm(http.MethodPost, accountsPath, url.Values{
		"_csrf": {csrf}, "username": {"deploy"}, "auth_type": {"password"},
		"password": {"deploy-password"}, "description": {"发布专用"},
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("JSON 新增账号应成功：%d %s", resp.StatusCode, string(body))
	}
	createdPayload := parseJSONBody(t, body)
	if createdPayload["ok"] != true || createdPayload["message"] != "登录账号已创建" ||
		createdPayload["default_account_id"] != server.DefaultAccountID {
		t.Fatalf("新增账号 JSON 字段不正确：%s", string(body))
	}
	createdHTML, _ := createdPayload["accounts_html"].(string)
	if !strings.Contains(createdHTML, "deploy") || !strings.Contains(createdHTML, "root") ||
		!strings.Contains(createdHTML, `data-account-edit`) || !strings.Contains(createdHTML, `data-account-delete`) {
		t.Fatalf("新增账号返回的表格行 HTML 不完整：%s", createdHTML)
	}

	// 重名校验失败返回 422。
	resp, body = doForm(http.MethodPost, accountsPath, url.Values{
		"_csrf": {csrf}, "username": {"root"}, "auth_type": {"password"}, "password": {"p"},
	}, true)
	assertJSONError(resp, body, http.StatusUnprocessableEntity, "已存在相同 SSH 用户名")

	current, err := store.GetServer(project.ID, server.ID)
	if err != nil {
		t.Fatalf("重新读取服务器失败：%v", err)
	}
	var deployAccount *config.ServerAccount
	for _, account := range current.Accounts {
		if account.Username == "deploy" {
			deployAccount = account
		}
	}
	if deployAccount == nil {
		t.Fatalf("未找到新增的 deploy 账号：%+v", current.Accounts)
	}

	// 更新账号成功并保留原密码。
	resp, body = doForm(http.MethodPost, accountsPath+"/"+deployAccount.ID, url.Values{
		"_csrf": {csrf}, "username": {"deploy2"}, "auth_type": {"password"},
		"password": {""}, "description": {"发布说明已更新"},
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("JSON 更新账号应成功：%d %s", resp.StatusCode, string(body))
	}
	updatedPayload := parseJSONBody(t, body)
	if updatedPayload["ok"] != true || updatedPayload["message"] != "登录账号已更新" ||
		updatedPayload["default_account_id"] != server.DefaultAccountID {
		t.Fatalf("更新账号 JSON 字段不正确：%s", string(body))
	}
	updatedHTML, _ := updatedPayload["accounts_html"].(string)
	if !strings.Contains(updatedHTML, "deploy2") || !strings.Contains(updatedHTML, "发布说明已更新") ||
		strings.Contains(updatedHTML, "deploy&nbsp;") {
		t.Fatalf("更新账号返回的表格行 HTML 不正确：%s", updatedHTML)
	}
	updatedServer, _ := store.GetServer(project.ID, server.ID)
	if got := updatedServer.AccountByID(deployAccount.ID); got == nil || got.Password != "deploy-password" {
		t.Fatalf("编辑账号留空密码时应保留原密码：%+v", got)
	}

	// 删除默认账号返回 422。
	resp, body = doForm(http.MethodPost, accountsPath+"/"+server.DefaultAccountID+"/delete", url.Values{
		"_csrf": {csrf},
	}, true)
	assertJSONError(resp, body, http.StatusUnprocessableEntity, "请先切换默认账号")

	// 删除不存在的账号返回 404。
	resp, body = doForm(http.MethodPost, accountsPath+"/missing/delete", url.Values{
		"_csrf": {csrf},
	}, true)
	assertJSONError(resp, body, http.StatusNotFound, "登录账号不存在")

	// 删除非默认账号返回最新表格行。
	resp, body = doForm(http.MethodPost, accountsPath+"/"+deployAccount.ID+"/delete", url.Values{
		"_csrf": {csrf},
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("JSON 删除账号应成功：%d %s", resp.StatusCode, string(body))
	}
	deletedPayload := parseJSONBody(t, body)
	deletedHTML, _ := deletedPayload["accounts_html"].(string)
	if deletedPayload["ok"] != true || deletedPayload["message"] != "登录账号已删除" ||
		deletedPayload["default_account_id"] != server.DefaultAccountID ||
		strings.Contains(deletedHTML, "deploy2") || !strings.Contains(deletedHTML, "root") {
		t.Fatalf("删除账号 JSON 字段不正确：%s", string(body))
	}

	// 清除指纹返回 JSON 并清空存储值。
	resetPath := "/projects/" + project.ID + "/servers/" + server.ID + "/reset-hostkey"
	resp, body = doForm(http.MethodPost, resetPath, url.Values{"_csrf": {csrf}}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("JSON 清除指纹应成功：%d %s", resp.StatusCode, string(body))
	}
	resetPayload := parseJSONBody(t, body)
	if resetPayload["ok"] != true ||
		resetPayload["message"] != "已清除主机密钥指纹，下次连接时将重新信任新的主机密钥" ||
		resetPayload["has_fingerprint"] != false {
		t.Fatalf("清除指纹 JSON 字段不正确：%s", string(body))
	}
	afterReset, _ := store.GetServer(project.ID, server.ID)
	if afterReset.HostKeyFingerprint != "" {
		t.Fatalf("清除指纹后存储值应为空，实际：%q", afterReset.HostKeyFingerprint)
	}

	// 非 JSON 请求保持原有重定向与独立页面行为。
	resp, body = doForm(http.MethodPost, accountsPath, url.Values{
		"_csrf": {csrf}, "username": {"plain"}, "auth_type": {"password"}, "password": {"plain-password"},
	}, false)
	if resp.StatusCode != http.StatusSeeOther ||
		!strings.Contains(resp.Header.Get("Location"), "/edit?msg=") ||
		!strings.Contains(resp.Header.Get("Location"), url.QueryEscape("登录账号已创建")) {
		t.Fatalf("非 JSON 新增账号应保持重定向：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	current, _ = store.GetServer(project.ID, server.ID)
	var plainAccount *config.ServerAccount
	for _, account := range current.Accounts {
		if account.Username == "plain" {
			plainAccount = account
		}
	}
	if plainAccount == nil {
		t.Fatalf("未找到新增的 plain 账号：%+v", current.Accounts)
	}
	resp, body = doForm(http.MethodPost, accountsPath+"/"+plainAccount.ID, url.Values{
		"_csrf": {csrf}, "username": {"plain2"}, "auth_type": {"password"},
		"password": {""}, "description": {"普通表单"},
	}, false)
	if resp.StatusCode != http.StatusSeeOther ||
		!strings.Contains(resp.Header.Get("Location"), url.QueryEscape("登录账号已更新")) {
		t.Fatalf("非 JSON 更新账号应保持重定向：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, body = doForm(http.MethodPost, accountsPath+"/"+server.DefaultAccountID+"/delete", url.Values{
		"_csrf": {csrf},
	}, false)
	if resp.StatusCode != http.StatusSeeOther ||
		!strings.Contains(resp.Header.Get("Location"), "msg=") {
		t.Fatalf("非 JSON 删除默认账号应保持重定向：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if err := store.SetHostKeyFingerprint(project.ID, server.ID, "SHA256:plain-test"); err != nil {
		t.Fatalf("重新设置测试指纹失败：%v", err)
	}
	resp, body = doForm(http.MethodPost, resetPath, url.Values{"_csrf": {csrf}}, false)
	if resp.StatusCode != http.StatusSeeOther ||
		!strings.Contains(resp.Header.Get("Location"), "/edit?msg=") ||
		!strings.Contains(resp.Header.Get("Location"), url.QueryEscape("清除主机密钥指纹")) {
		t.Fatalf("非 JSON 清除指纹应保持重定向：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// 独立账号页面继续可访问。
	resp, body = doForm(http.MethodGet, accountsPath+"/new", nil, false)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `id="account-username"`) {
		t.Fatalf("独立新增账号页应继续可用：%d %s", resp.StatusCode, string(body))
	}
	resp, body = doForm(http.MethodGet, accountsPath+"/"+plainAccount.ID+"/edit", nil, false)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "编辑登录账号") {
		t.Fatalf("独立编辑账号页应继续可用：%d %s", resp.StatusCode, string(body))
	}
}
