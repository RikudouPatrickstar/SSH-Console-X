package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
)

// ===== 终端文件传输测试辅助 =====

// helperShell 是一个保持运行的本地 Shell 子进程，用于模拟终端 Shell 的当前目录。
type helperShell struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	pid   int
}

// startHelperShell 在指定目录启动辅助 Shell 进程。
func startHelperShell(t *testing.T, dir string) *helperShell {
	t.Helper()
	cmd := exec.Command("/bin/sh")
	cmd.Dir = dir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("创建辅助 Shell 输入管道失败：%v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动辅助 Shell 失败：%v", err)
	}
	shell := &helperShell{cmd: cmd, stdin: stdin, pid: cmd.Process.Pid}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	return shell
}

// changeDir 让辅助 Shell 执行 cd，并等待其进程当前目录更新。
func (h *helperShell) changeDir(t *testing.T, dir string) {
	t.Helper()
	if _, err := io.WriteString(h.stdin, "cd '"+strings.ReplaceAll(dir, "'", `'\''`)+"'\n"); err != nil {
		t.Fatalf("写入 cd 命令失败：%v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		target, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", h.pid))
		if err == nil && target == dir {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待辅助 Shell 切换目录超时，当前 %q，期望 %q", target, dir)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fileTestEnv 提供文件接口集成测试所需的服务器、会话与终端连接。
type fileTestEnv struct {
	t          *testing.T
	store      *config.Store
	project    *config.Project
	server     *config.Server
	webServer  *Server
	httpServer *httptest.Server
	session    *auth.Session
	token      string
	csrf       string
	dir        string
	shell      *helperShell
	ws         *websocket.Conn
}

// newTempDir 创建并解析测试临时目录的真实路径，避免符号链接造成路径比较差异。
func newTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("解析测试临时目录失败：%v", err)
	}
	return dir
}

// newFileTestEnv 建立带 SFTP 与目录追踪的测试环境，并通过 WebSocket 连接终端。
func newFileTestEnv(t *testing.T) *fileTestEnv {
	t.Helper()
	dir := newTempDir(t)
	store, fake, project, server := newTestStore(t, true)
	shell := startHelperShell(t, dir)
	fake.setShellPID(shell.pid)

	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	t.Cleanup(httpServer.Close)

	user := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	token, err := auth.RandomToken(18)
	if err != nil {
		t.Fatalf("生成终端会话令牌失败：%v", err)
	}
	csrfToken, err := auth.RandomToken(18)
	if err != nil {
		t.Fatalf("生成终端校验令牌失败：%v", err)
	}

	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") +
		"/ws/terminal?project=" + url.QueryEscape(project.ID) +
		"&server=" + url.QueryEscape(server.ID) +
		"&account=" + url.QueryEscape(server.DefaultAccountID) +
		"&session=" + url.QueryEscape(token) +
		"&csrf=" + url.QueryEscape(csrfToken)
	header := http.Header{}
	header.Set("Origin", httpServer.URL)
	header.Set("Cookie", sessionCookieName+"="+session.ID)
	ws, resp, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("连接测试终端失败（HTTP %d）：%v", status, err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	readWSUntilText(t, ws, "connected", 5*time.Second)
	cwdMessage := readWSUntilText(t, ws, "cwd", 5*time.Second)
	if cwdMessage["path"] != dir {
		t.Fatalf("终端初始目录应为 %q，实际 %q", dir, cwdMessage["path"])
	}

	return &fileTestEnv{
		t:          t,
		store:      store,
		project:    project,
		server:     server,
		webServer:  webServer,
		httpServer: httpServer,
		session:    session,
		token:      token,
		csrf:       csrfToken,
		dir:        dir,
		shell:      shell,
		ws:         ws,
	}
}

// apiURL 构造文件接口 URL，自动附带终端会话令牌。
func (e *fileTestEnv) apiURL(action string, params map[string]string) string {
	query := url.Values{}
	query.Set("session", e.token)
	for key, value := range params {
		query.Set(key, value)
	}
	return e.httpServer.URL + "/api/projects/" + url.PathEscape(e.project.ID) +
		"/servers/" + url.PathEscape(e.server.ID) + "/files/" + action + "?" + query.Encode()
}

// doRequest 发送携带登录 Cookie 的文件接口请求并读取完整响应。
func (e *fileTestEnv) doRequest(method, rawURL string, body []byte, headers map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	return e.doRequestWithSessionCookie(e.session.ID, method, rawURL, body, headers)
}

// doRequestWithoutCookie 发送不携带登录 Cookie 的文件接口请求并读取完整响应。
func (e *fileTestEnv) doRequestWithoutCookie(method, rawURL string, body []byte, headers map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	return e.doRequestWithSessionCookie("", method, rawURL, body, headers)
}

// doRequestWithSessionCookie 发送携带指定登录 Cookie 的文件接口请求，sessionID 为空时不携带 Cookie。
func (e *fileTestEnv) doRequestWithSessionCookie(sessionID, method, rawURL string, body []byte, headers map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, reader)
	if err != nil {
		e.t.Fatalf("创建请求失败：%v", err)
	}
	if sessionID != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionID})
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("发送请求失败：%v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("读取响应失败：%v", err)
	}
	return resp, data
}

// upload 调用上传接口。
func (e *fileTestEnv) upload(name string, content []byte, params map[string]string, withCSRF bool) (*http.Response, []byte) {
	e.t.Helper()
	allParams := map[string]string{"name": name}
	for key, value := range params {
		allParams[key] = value
	}
	headers := map[string]string{"Content-Type": "application/octet-stream"}
	if withCSRF {
		headers["X-CSRF-Token"] = e.csrf
	}
	return e.doRequest(http.MethodPost, e.apiURL("upload", allParams), content, headers)
}

// decodeJSONError 断言响应为指定状态码的 JSON 错误并返回错误内容。
func decodeJSONError(t *testing.T, resp *http.Response, body []byte, wantStatus int, wantCode string) map[string]string {
	t.Helper()
	if resp.StatusCode != wantStatus {
		t.Fatalf("期望状态码 %d，实际 %d，响应：%s", wantStatus, resp.StatusCode, string(body))
	}
	var payload map[string]string
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("解析错误响应失败：%v，内容：%s", err, string(body))
	}
	if payload["error"] == "" {
		t.Fatalf("错误响应应包含中文提示：%s", string(body))
	}
	if wantCode != "" && payload["code"] != wantCode {
		t.Fatalf("期望错误代码 %q，实际 %q，响应：%s", wantCode, payload["code"], string(body))
	}
	return payload
}

// findEntry 在目录列表中按名称查找条目。
func findEntry(entries []remoteFileEntry, name string) (remoteFileEntry, bool) {
	for _, entry := range entries {
		if entry.Name == name {
			return entry, true
		}
	}
	return remoteFileEntry{}, false
}

// listTempFiles 返回目录中遗留的上传临时文件。
func listTempFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".sm-upload-*.part"))
	if err != nil {
		t.Fatalf("查找临时文件失败：%v", err)
	}
	return matches
}

// ===== 测试用例 =====

func TestTerminalFileRequiresProjectAccess(t *testing.T) {
	env := newFileTestEnv(t)
	member, err := env.store.AddUser("filemember", "member1234", config.RoleMember)
	if err != nil {
		t.Fatalf("添加成员失败：%v", err)
	}
	if err := env.store.UpdateProjectWithAccess(env.project.ID, env.project.Name, env.project.Description, []string{member.ID}); err != nil {
		t.Fatalf("授予项目访问权限失败：%v", err)
	}
	memberSession, err := env.webServer.sessions.Create(member.ID)
	if err != nil {
		t.Fatalf("创建成员会话失败：%v", err)
	}
	memberCookie := &http.Cookie{Name: sessionCookieName, Value: memberSession.ID}
	memberToken, err := auth.RandomToken(18)
	if err != nil {
		t.Fatalf("生成成员终端会话令牌失败：%v", err)
	}
	memberCSRF, err := auth.RandomToken(18)
	if err != nil {
		t.Fatalf("生成成员终端校验令牌失败：%v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(env.httpServer.URL, "http") +
		"/ws/terminal?project=" + url.QueryEscape(env.project.ID) +
		"&server=" + url.QueryEscape(env.server.ID) +
		"&account=" + url.QueryEscape(env.server.DefaultAccountID) +
		"&session=" + url.QueryEscape(memberToken) +
		"&csrf=" + url.QueryEscape(memberCSRF)
	header := http.Header{}
	header.Set("Origin", env.httpServer.URL)
	header.Set("Cookie", memberCookie.String())
	memberConn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("已授权成员连接终端失败：%v", err)
	}
	t.Cleanup(func() { _ = memberConn.Close() })
	readWSUntilText(t, memberConn, "connected", 5*time.Second)

	memberURL := func(action string, params map[string]string) string {
		query := url.Values{"session": {memberToken}}
		for key, value := range params {
			query.Set(key, value)
		}
		return env.httpServer.URL + "/api/projects/" + url.PathEscape(env.project.ID) +
			"/servers/" + url.PathEscape(env.server.ID) + "/files/" + action + "?" + query.Encode()
	}

	// 撤销项目授权后，已有终端的全部文件接口都应立即被拒绝。
	if err := env.store.UpdateProjectWithAccess(env.project.ID, env.project.Name, env.project.Description, nil); err != nil {
		t.Fatalf("撤销项目访问权限失败：%v", err)
	}
	cases := []struct {
		name   string
		method string
		url    string
		body   []byte
		header map[string]string
	}{
		{"查询当前目录", http.MethodGet, memberURL("cwd", nil), nil, nil},
		{"列出目录", http.MethodGet, memberURL("list", nil), nil, nil},
		{"下载文件", http.MethodGet, memberURL("download", map[string]string{"path": "missing.txt"}), nil, nil},
		{"上传文件", http.MethodPost, memberURL("upload", map[string]string{"name": "denied.txt"}), []byte("data"), map[string]string{
			"Content-Type": "application/octet-stream",
			"X-CSRF-Token": memberCSRF,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, tc.url, bytes.NewReader(tc.body))
			if err != nil {
				t.Fatalf("创建请求失败：%v", err)
			}
			req.AddCookie(memberCookie)
			for key, value := range tc.header {
				req.Header.Set(key, value)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("发送请求失败：%v", err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("读取响应失败：%v", err)
			}
			payload := decodeJSONError(t, resp, body, http.StatusForbidden, "forbidden")
			if !strings.Contains(payload["error"], "没有权限访问该项目") {
				t.Fatalf("未授权文件请求应提示项目无权访问，实际：%s", payload["error"])
			}
		})
	}

	// 重新授权后同一终端可继续访问文件接口，且不需要登录 Cookie。
	if err := env.store.UpdateProjectWithAccess(env.project.ID, env.project.Name, env.project.Description, []string{member.ID}); err != nil {
		t.Fatalf("重新授予项目访问权限失败：%v", err)
	}
	req, err := http.NewRequest(http.MethodGet, memberURL("cwd", nil), nil)
	if err != nil {
		t.Fatalf("创建请求失败：%v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("发送请求失败：%v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取响应失败：%v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("重新授权后查询当前目录应成功：%d %s", resp.StatusCode, string(body))
	}
}

func TestTerminalFileOperationsWithoutLoginSession(t *testing.T) {
	env := newFileTestEnv(t)
	if err := os.WriteFile(filepath.Join(env.dir, "alpha.txt"), []byte("alpha-content"), 0o644); err != nil {
		t.Fatalf("创建测试文件失败：%v", err)
	}

	// 登录会话被静默删除后，仍可仅凭终端令牌调用全部文件接口。
	env.webServer.sessions.Destroy(env.session.ID)
	if _, ok := env.webServer.sessions.Get(env.session.ID); ok {
		t.Fatal("测试会话应已被静默删除")
	}

	resp, body := env.doRequestWithoutCookie(http.MethodGet, env.apiURL("cwd", nil), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("无登录 Cookie 查询当前目录失败：%d %s", resp.StatusCode, string(body))
	}
	var cwdResp map[string]string
	if err := json.Unmarshal(body, &cwdResp); err != nil || cwdResp["cwd"] != env.dir {
		t.Fatalf("无登录 Cookie 返回的当前目录不正确：%s %v", string(body), err)
	}

	resp, body = env.doRequestWithoutCookie(http.MethodGet, env.apiURL("list", nil), nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "alpha.txt") {
		t.Fatalf("无登录 Cookie 列出目录失败：%d %s", resp.StatusCode, string(body))
	}

	resp, body = env.doRequestWithoutCookie(http.MethodGet, env.apiURL("stat", map[string]string{"path": "alpha.txt"}), nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"size":13`) {
		t.Fatalf("无登录 Cookie 查询文件状态失败：%d %s", resp.StatusCode, string(body))
	}

	resp, body = env.doRequestWithoutCookie(http.MethodGet, env.apiURL("download", map[string]string{"path": "alpha.txt"}), nil, nil)
	if resp.StatusCode != http.StatusOK || string(body) != "alpha-content" {
		t.Fatalf("无登录 Cookie 下载文件失败：%d %s", resp.StatusCode, string(body))
	}

	resp, body = env.doRequestWithoutCookie(http.MethodPost, env.apiURL("upload", map[string]string{"name": "no-cookie.txt"}), []byte("uploaded"), map[string]string{
		"Content-Type": "application/octet-stream",
		"X-CSRF-Token": env.csrf,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("无登录 Cookie 使用终端 CSRF 上传失败：%d %s", resp.StatusCode, string(body))
	}
	if got, err := os.ReadFile(filepath.Join(env.dir, "no-cookie.txt")); err != nil || string(got) != "uploaded" {
		t.Fatalf("无登录 Cookie 上传文件内容不正确：err=%v content=%q", err, string(got))
	}
}

func TestTerminalFileAuthFailures(t *testing.T) {
	env := newFileTestEnv(t)
	buildURL := func(token, action string, params map[string]string) string {
		query := url.Values{}
		if token != "" {
			query.Set("session", token)
		}
		for key, value := range params {
			query.Set(key, value)
		}
		return env.httpServer.URL + "/api/projects/" + url.PathEscape(env.project.ID) +
			"/servers/" + url.PathEscape(env.server.ID) + "/files/" + action + "?" + query.Encode()
	}

	resp, body := env.doRequestWithoutCookie(http.MethodGet, buildURL("", "cwd", nil), nil, nil)
	decodeJSONError(t, resp, body, http.StatusBadRequest, "missing_session")

	resp, body = env.doRequestWithoutCookie(http.MethodGet, buildURL("wrong-token", "cwd", nil), nil, nil)
	decodeJSONError(t, resp, body, http.StatusConflict, "terminal_disconnected")

	wrongProjectURL := strings.Replace(env.apiURL("cwd", nil), "/projects/"+env.project.ID+"/", "/projects/other-project/", 1)
	resp, body = env.doRequestWithoutCookie(http.MethodGet, wrongProjectURL, nil, nil)
	decodeJSONError(t, resp, body, http.StatusConflict, "terminal_disconnected")

	wrongServerURL := strings.Replace(env.apiURL("cwd", nil), "/servers/"+env.server.ID+"/", "/servers/other-server/", 1)
	resp, body = env.doRequestWithoutCookie(http.MethodGet, wrongServerURL, nil, nil)
	decodeJSONError(t, resp, body, http.StatusConflict, "terminal_disconnected")

	// 终端上下文对应的用户已被删除时返回 401。
	missingUserCtx := &terminalContext{
		token:     "missing-user-token",
		csrfToken: "missing-user-csrf",
		userID:    "missing-user",
		projectID: env.project.ID,
		serverID:  env.server.ID,
	}
	if err := env.webServer.terminals.register(missingUserCtx); err != nil {
		t.Fatalf("注册缺失用户终端上下文失败：%v", err)
	}
	t.Cleanup(func() {
		env.webServer.terminals.unregister(missingUserCtx)
		missingUserCtx.shutdown()
	})
	resp, body = env.doRequestWithoutCookie(http.MethodGet, buildURL("missing-user-token", "cwd", nil), nil, nil)
	payload := decodeJSONError(t, resp, body, http.StatusUnauthorized, "unauthorized")
	if !strings.Contains(payload["error"], "当前账号已失效") {
		t.Fatalf("用户不存在时应提示账号失效，实际：%s", payload["error"])
	}

	// 终端上下文已关闭时返回 409。
	ctx := env.webServer.terminals.get(env.token)
	if ctx == nil {
		t.Fatal("测试终端上下文应已注册")
	}
	ctx.shutdown()
	resp, body = env.doRequestWithoutCookie(http.MethodGet, env.apiURL("cwd", nil), nil, nil)
	decodeJSONError(t, resp, body, http.StatusConflict, "terminal_disconnected")
}

func TestTerminalUploadCSRFValidation(t *testing.T) {
	env := newFileTestEnv(t)
	if env.session.CSRF == env.csrf {
		t.Fatal("测试登录会话 CSRF 与终端 CSRF 应不同")
	}
	cases := []struct {
		name   string
		header string
	}{
		{name: "缺少令牌", header: ""},
		{name: "错误令牌", header: "wrong-csrf-token"},
		{name: "旧登录会话令牌", header: env.session.CSRF},
	}
	for index, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fileName := fmt.Sprintf("reject-%d.txt", index)
			headers := map[string]string{"Content-Type": "application/octet-stream"}
			if tc.header != "" {
				headers["X-CSRF-Token"] = tc.header
			}
			resp, body := env.doRequestWithoutCookie(http.MethodPost, env.apiURL("upload", map[string]string{"name": fileName}), []byte("x"), headers)
			decodeJSONError(t, resp, body, http.StatusForbidden, "csrf_failed")
			if _, err := os.Stat(filepath.Join(env.dir, fileName)); !os.IsNotExist(err) {
				t.Fatalf("CSRF 校验失败时不应创建文件，stat err=%v", err)
			}
		})
	}

	// 终端上下文未携带 CSRF 令牌时同样拒绝上传。
	emptyCSRFCtx := &terminalContext{
		token:     "empty-csrf-token",
		userID:    env.session.UserID,
		projectID: env.project.ID,
		serverID:  env.server.ID,
	}
	if err := env.webServer.terminals.register(emptyCSRFCtx); err != nil {
		t.Fatalf("注册空 CSRF 终端上下文失败：%v", err)
	}
	t.Cleanup(func() {
		env.webServer.terminals.unregister(emptyCSRFCtx)
		emptyCSRFCtx.shutdown()
	})
	query := url.Values{"session": {"empty-csrf-token"}, "name": {"empty-csrf.txt"}}
	emptyCSRFURL := env.httpServer.URL + "/api/projects/" + url.PathEscape(env.project.ID) +
		"/servers/" + url.PathEscape(env.server.ID) + "/files/upload?" + query.Encode()
	resp, body := env.doRequestWithoutCookie(http.MethodPost, emptyCSRFURL, []byte("x"), map[string]string{
		"Content-Type": "application/octet-stream",
		"X-CSRF-Token": "any-token",
	})
	decodeJSONError(t, resp, body, http.StatusForbidden, "csrf_failed")
	if _, err := os.Stat(filepath.Join(env.dir, "empty-csrf.txt")); !os.IsNotExist(err) {
		t.Fatalf("终端 CSRF 为空时不应创建文件，stat err=%v", err)
	}
}

func TestTerminalOutputFilter(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		want    string
		wantPID []int
	}{
		{
			name:  "普通文本与颜色序列原样输出",
			input: "hello\x1b[31mred\x1b[0m",
			want:  "hello\x1b[31mred\x1b[0m",
		},
		{
			name:    "BEL 终止的 PID 序列被过滤",
			input:   "a\x1b]7777;pid=123\x07b",
			want:    "ab",
			wantPID: []int{123},
		},
		{
			name:    "ST 终止的 PID 序列被过滤",
			input:   "x\x1b]7777;pid=45\x1b\\y",
			want:    "xy",
			wantPID: []int{45},
		},
		{
			name:  "其他 OSC 序列原样保留",
			input: "\x1b]0;窗口标题\x07done",
			want:  "\x1b]0;窗口标题\x07done",
		},
		{
			name:    "连续转义与后续 PID 序列",
			input:   "\x1b\x1b]7777;pid=7\x07Z",
			want:    "\x1bZ",
			wantPID: []int{7},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 整段处理与逐字节拆分处理应得到一致结果，验证跨块缓存逻辑。
			for _, chunkSize := range []int{len(tc.input), 1, 2, 3} {
				if chunkSize <= 0 {
					continue
				}
				var gotPID []int
				filter := &terminalOutputFilter{
					onPID: func(pid int) { gotPID = append(gotPID, pid) },
				}
				var output bytes.Buffer
				data := []byte(tc.input)
				for start := 0; start < len(data); start += chunkSize {
					end := start + chunkSize
					if end > len(data) {
						end = len(data)
					}
					output.Write(filter.Process(data[start:end]))
				}
				output.Write(filter.Flush())
				if output.String() != tc.want {
					t.Fatalf("chunk=%d：期望输出 %q，实际 %q", chunkSize, tc.want, output.String())
				}
				if fmt.Sprint(gotPID) != fmt.Sprint(tc.wantPID) {
					t.Fatalf("chunk=%d：期望解析到进程号 %v，实际 %v", chunkSize, tc.wantPID, gotPID)
				}
			}
		})
	}
}

func TestTerminalFileCwdAndListing(t *testing.T) {
	env := newFileTestEnv(t)
	if err := os.MkdirAll(filepath.Join(env.dir, "sub"), 0o755); err != nil {
		t.Fatalf("创建测试子目录失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(env.dir, "alpha.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatalf("创建测试文件失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(env.dir, "Beta.txt"), []byte("beta-content"), 0o644); err != nil {
		t.Fatalf("创建测试文件失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(env.dir, "sub", "inner.txt"), []byte("inner"), 0o644); err != nil {
		t.Fatalf("创建子目录文件失败：%v", err)
	}
	symlinkCreated := os.Symlink("sub", filepath.Join(env.dir, "link-sub")) == nil
	defer func() {
		if symlinkCreated {
			_ = os.Remove(filepath.Join(env.dir, "link-sub"))
		}
	}()

	// 查询当前目录
	resp, body := env.doRequest(http.MethodGet, env.apiURL("cwd", nil), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("查询当前目录失败：%d %s", resp.StatusCode, string(body))
	}
	var cwdResp map[string]string
	if err := json.Unmarshal(body, &cwdResp); err != nil {
		t.Fatalf("解析当前目录响应失败：%v", err)
	}
	if cwdResp["cwd"] != env.dir {
		t.Fatalf("当前目录应为 %q，实际 %q", env.dir, cwdResp["cwd"])
	}

	// 不传 path 时列出终端当前目录
	resp, body = env.doRequest(http.MethodGet, env.apiURL("list", nil), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("列出当前目录失败：%d %s", resp.StatusCode, string(body))
	}
	var list remoteFileList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("解析目录列表失败：%v", err)
	}
	if list.Cwd != env.dir || list.Path != env.dir {
		t.Fatalf("列表路径不正确：cwd=%q path=%q", list.Cwd, list.Path)
	}
	if list.Parent != filepath.Dir(env.dir) {
		t.Fatalf("上级目录应为 %q，实际 %q", filepath.Dir(env.dir), list.Parent)
	}
	expectedOrder := []string{"sub", "alpha.txt", "Beta.txt"}
	if symlinkCreated {
		expectedOrder = []string{"link-sub", "sub", "alpha.txt", "Beta.txt"}
	}
	if len(list.Entries) != len(expectedOrder) {
		t.Fatalf("条目数量应为 %d，实际 %d，响应：%s", len(expectedOrder), len(list.Entries), string(body))
	}
	for index, wantName := range expectedOrder {
		if list.Entries[index].Name != wantName {
			t.Fatalf("第 %d 个条目应为 %q（目录优先、忽略大小写排序），实际 %q", index, wantName, list.Entries[index].Name)
		}
	}
	alpha, ok := findEntry(list.Entries, "alpha.txt")
	if !ok {
		t.Fatal("列表中应包含 alpha.txt")
	}
	if alpha.IsDir || alpha.Size != 5 || alpha.ModTime <= 0 || !strings.Contains(alpha.Mode, "rw") {
		t.Fatalf("alpha.txt 条目信息不正确：%+v", alpha)
	}
	if symlinkCreated {
		linkEntry, ok := findEntry(list.Entries, "link-sub")
		if !ok {
			t.Fatal("列表中应包含 link-sub")
		}
		if !linkEntry.IsDir || !linkEntry.IsSymlink {
			t.Fatalf("指向目录的符号链接应识别为目录：%+v", linkEntry)
		}
	}

	// 相对路径列出子目录
	resp, body = env.doRequest(http.MethodGet, env.apiURL("list", map[string]string{"path": "sub"}), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("列出子目录失败：%d %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("解析子目录列表失败：%v", err)
	}
	wantSub := filepath.Join(env.dir, "sub")
	if list.Path != wantSub || list.Parent != env.dir {
		t.Fatalf("子目录列表路径不正确：path=%q parent=%q", list.Path, list.Parent)
	}
	if _, ok := findEntry(list.Entries, "inner.txt"); !ok {
		t.Fatalf("子目录列表应包含 inner.txt：%s", string(body))
	}

	// 下载前校验：区分文件、目录与已删除路径
	resp, body = env.doRequest(http.MethodGet, env.apiURL("stat", map[string]string{"path": "alpha.txt"}), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("查询文件状态失败：%d %s", resp.StatusCode, string(body))
	}
	var statResp struct {
		IsDir bool  `json:"is_dir"`
		Size  int64 `json:"size"`
	}
	if err := json.Unmarshal(body, &statResp); err != nil || statResp.IsDir || statResp.Size != 5 {
		t.Fatalf("文件状态不正确：%s %v", string(body), err)
	}
	resp, body = env.doRequest(http.MethodGet, env.apiURL("stat", map[string]string{"path": "sub"}), nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"is_dir":true`) {
		t.Fatalf("目录状态不正确：%d %s", resp.StatusCode, string(body))
	}
	resp, body = env.doRequest(http.MethodGet, env.apiURL("stat", map[string]string{"path": "deleted.txt"}), nil, nil)
	decodeJSONError(t, resp, body, http.StatusNotFound, "not_found")

	// 错误场景
	resp, body = env.doRequest(http.MethodGet, env.apiURL("list", map[string]string{"path": "missing-dir"}), nil, nil)
	decodeJSONError(t, resp, body, http.StatusNotFound, "not_found")
	resp, body = env.doRequest(http.MethodGet, env.apiURL("list", map[string]string{"path": "alpha.txt"}), nil, nil)
	decodeJSONError(t, resp, body, http.StatusBadRequest, "not_directory")

	// 缺少令牌与错误令牌
	resp, body = env.doRequest(http.MethodGet, env.apiURL("cwd", map[string]string{"session": ""}), nil, nil)
	decodeJSONError(t, resp, body, http.StatusBadRequest, "missing_session")
	resp, body = env.doRequest(http.MethodGet, env.apiURL("cwd", map[string]string{"session": "wrong-token"}), nil, nil)
	decodeJSONError(t, resp, body, http.StatusConflict, "terminal_disconnected")
	wrongServerURL := strings.Replace(env.apiURL("cwd", nil), "/servers/"+env.server.ID+"/", "/servers/other-server/", 1)
	resp, body = env.doRequest(http.MethodGet, wrongServerURL, nil, nil)
	decodeJSONError(t, resp, body, http.StatusConflict, "terminal_disconnected")
}

func findSessionCookie(resp *http.Response) *http.Cookie {
	for _, cookie := range resp.Cookies() {
		if cookie.Name == sessionCookieName {
			return cookie
		}
	}
	return nil
}

func TestTerminalFileRefreshesSessionCookie(t *testing.T) {
	env := newFileTestEnv(t)

	// 有效终端上下文且携带同一有效登录 Cookie 时，文件请求应刷新该会话 Cookie。
	resp, body := env.doRequest(http.MethodGet, env.apiURL("cwd", nil), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("查询当前目录失败：%d %s", resp.StatusCode, string(body))
	}
	cookie := findSessionCookie(resp)
	if cookie == nil {
		t.Fatal("有效的文件请求应刷新登录会话 Cookie")
	}
	if cookie.Value != env.session.ID {
		t.Fatalf("刷新后的会话 Cookie 应保持同一会话 ID，实际 %q", cookie.Value)
	}
	if cookie.MaxAge <= 0 {
		t.Fatalf("刷新后的会话 Cookie MaxAge 应为正数，实际 %d", cookie.MaxAge)
	}

	// 不携带登录 Cookie 时，文件请求应成功且不再为终端绑定的会话补发 Cookie。
	resp, body = env.doRequestWithoutCookie(http.MethodGet, env.apiURL("cwd", nil), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("无登录 Cookie 的文件请求仍应成功：%d %s", resp.StatusCode, string(body))
	}
	if cookie := findSessionCookie(resp); cookie != nil {
		t.Fatalf("无登录 Cookie 时不应补发会话 Cookie，实际 Value=%q MaxAge=%d", cookie.Value, cookie.MaxAge)
	}

	// 登录会话被静默删除后，携带失效 Cookie 的文件请求仍应成功且不下发新的会话 Cookie。
	env.webServer.sessions.Destroy(env.session.ID)
	resp, body = env.doRequest(http.MethodGet, env.apiURL("cwd", nil), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("会话静默删除后文件请求仍应成功：%d %s", resp.StatusCode, string(body))
	}
	if cookie := findSessionCookie(resp); cookie != nil {
		t.Fatalf("会话静默删除后不应下发会话 Cookie，实际 Value=%q MaxAge=%d", cookie.Value, cookie.MaxAge)
	}

	// 终端关联的会话记录不存在时，文件请求同样应成功且不下发新的会话 Cookie。
	ctx := env.webServer.terminals.get(env.token)
	if ctx == nil {
		t.Fatal("测试终端上下文应已注册")
	}
	ctx.sessionID = "missing-session"
	resp, body = env.doRequestWithoutCookie(http.MethodGet, env.apiURL("cwd", nil), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("会话不存在时文件请求仍应成功：%d %s", resp.StatusCode, string(body))
	}
	if cookie := findSessionCookie(resp); cookie != nil {
		t.Fatalf("会话不存在时不应下发会话 Cookie，实际 Value=%q MaxAge=%d", cookie.Value, cookie.MaxAge)
	}
}

func TestTerminalFileRefreshesOnlyCurrentCookieSession(t *testing.T) {
	env := newFileTestEnv(t)
	admin := env.store.UserByUsername("admin")
	if admin == nil {
		t.Fatal("测试管理员账号不存在")
	}

	// 重新登录产生新会话后，浏览器携带新会话 Cookie，旧终端上下文仍绑定旧会话。
	newSession, err := env.webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建新登录会话失败：%v", err)
	}
	resp, body := env.doRequestWithSessionCookie(newSession.ID, http.MethodGet, env.apiURL("cwd", nil), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("重新登录后文件请求失败：%d %s", resp.StatusCode, string(body))
	}
	cookie := findSessionCookie(resp)
	if cookie == nil {
		t.Fatal("重新登录后的文件请求应刷新当前会话 Cookie")
	}
	if cookie.Value != newSession.ID {
		t.Fatalf("文件请求应刷新新会话 Cookie，实际 %q，旧会话 %q", cookie.Value, env.session.ID)
	}
	if cookie.MaxAge <= 0 {
		t.Fatalf("刷新后的新会话 Cookie MaxAge 应为正数，实际 %d", cookie.MaxAge)
	}
	if ctx := env.webServer.terminals.get(env.token); ctx == nil || ctx.sessionID != env.session.ID {
		t.Fatalf("终端上下文应仍绑定旧会话，实际上下文：%+v", ctx)
	}

	// Cookie 属于其他用户时，文件操作仍按终端令牌成功，且不会把 Cookie 写成终端用户的会话。
	other, err := env.store.AddUser("other-user", "other1234", config.RoleMember)
	if err != nil {
		t.Fatalf("创建其他用户失败：%v", err)
	}
	otherSession, err := env.webServer.sessions.Create(other.ID)
	if err != nil {
		t.Fatalf("创建其他用户会话失败：%v", err)
	}
	resp, body = env.doRequestWithSessionCookie(otherSession.ID, http.MethodGet, env.apiURL("cwd", nil), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("携带其他用户 Cookie 的文件请求仍应成功：%d %s", resp.StatusCode, string(body))
	}
	cookie = findSessionCookie(resp)
	if cookie != nil && cookie.Value != otherSession.ID {
		t.Fatalf("不应将会话 Cookie 写成终端用户会话，实际 %q，终端会话 %q", cookie.Value, env.session.ID)
	}
}

func TestTerminalFileRequestLogsUsername(t *testing.T) {
	env := newFileTestEnv(t)
	var logs syncLogBuffer
	originalWriter := log.Writer()
	originalFlags := log.Flags()
	log.SetOutput(&logs)
	defer func() {
		log.SetOutput(originalWriter)
		log.SetFlags(originalFlags)
	}()

	requestPath := "/api/projects/" + url.PathEscape(env.project.ID) +
		"/servers/" + url.PathEscape(env.server.ID) + "/files/cwd"
	want := "用户 admin 请求 GET " + requestPath + " 200"

	// 无登录 Cookie 时，文件请求访问日志应记录终端令牌对应的真实用户名。
	logs.Reset()
	resp, body := env.doRequestWithoutCookie(http.MethodGet, env.apiURL("cwd", nil), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("无登录 Cookie 的文件请求失败：%d %s", resp.StatusCode, string(body))
	}
	waitForLog(t, &logs, want)
	if strings.Contains(logs.String(), "用户 未登录 请求 GET "+requestPath) {
		t.Fatalf("无登录 Cookie 的文件请求不应记录为未登录：%s", logs.String())
	}

	// 登录会话已销毁但终端令牌仍有效时，访问日志同样应记录真实用户名。
	env.webServer.sessions.Destroy(env.session.ID)
	logs.Reset()
	resp, body = env.doRequest(http.MethodGet, env.apiURL("cwd", nil), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("会话销毁后的文件请求失败：%d %s", resp.StatusCode, string(body))
	}
	waitForLog(t, &logs, want)
	if strings.Contains(logs.String(), "用户 未登录 请求 GET "+requestPath) {
		t.Fatalf("会话销毁后的文件请求不应记录为未登录：%s", logs.String())
	}
}

func TestTerminalFileUpload(t *testing.T) {
	env := newFileTestEnv(t)
	if err := os.MkdirAll(filepath.Join(env.dir, "sub"), 0o755); err != nil {
		t.Fatalf("创建测试子目录失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(env.dir, "existing.txt"), []byte("old-content"), 0o644); err != nil {
		t.Fatalf("创建已有文件失败：%v", err)
	}

	// 上传到终端当前目录
	content := bytes.Repeat([]byte("0123456789abcdef"), 8192) // 128 KiB
	resp, body := env.upload("new.bin", content, nil, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("上传文件失败：%d %s", resp.StatusCode, string(body))
	}
	var uploadResp map[string]any
	if err := json.Unmarshal(body, &uploadResp); err != nil {
		t.Fatalf("解析上传响应失败：%v", err)
	}
	wantPath := filepath.Join(env.dir, "new.bin")
	if uploadResp["path"] != wantPath || uploadResp["name"] != "new.bin" || uploadResp["size"] != float64(len(content)) {
		t.Fatalf("上传响应不正确：%v", uploadResp)
	}
	got, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("读取上传文件失败：%v", err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("上传文件内容不一致，长度 %d，期望 %d", len(got), len(content))
	}
	if leftovers := listTempFiles(t, env.dir); len(leftovers) != 0 {
		t.Fatalf("上传完成后不应遗留临时文件：%v", leftovers)
	}

	// 同名文件未确认覆盖时返回冲突且保留原文件
	resp, body = env.upload("existing.txt", []byte("new-content"), nil, true)
	decodeJSONError(t, resp, body, http.StatusConflict, "exists")
	got, _ = os.ReadFile(filepath.Join(env.dir, "existing.txt"))
	if string(got) != "old-content" {
		t.Fatalf("未确认覆盖时不应修改原文件，实际内容：%q", string(got))
	}
	if leftovers := listTempFiles(t, env.dir); len(leftovers) != 0 {
		t.Fatalf("上传冲突后不应遗留临时文件：%v", leftovers)
	}

	// 确认覆盖后替换内容
	resp, body = env.upload("existing.txt", []byte("new-content"), map[string]string{"overwrite": "1"}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("覆盖上传失败：%d %s", resp.StatusCode, string(body))
	}
	got, _ = os.ReadFile(filepath.Join(env.dir, "existing.txt"))
	if string(got) != "new-content" {
		t.Fatalf("覆盖上传后内容不正确：%q", string(got))
	}

	// 上传到指定子目录
	subContent := []byte("sub-content")
	resp, body = env.upload("inside.txt", subContent, map[string]string{"path": filepath.Join(env.dir, "sub")}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("上传到子目录失败：%d %s", resp.StatusCode, string(body))
	}
	got, err = os.ReadFile(filepath.Join(env.dir, "sub", "inside.txt"))
	if err != nil || !bytes.Equal(got, subContent) {
		t.Fatalf("子目录上传文件不正确：err=%v content=%q", err, string(got))
	}
	if _, err := os.Stat(filepath.Join(env.dir, "inside.txt")); !os.IsNotExist(err) {
		t.Fatalf("指定子目录上传不应写入终端当前目录，stat err=%v", err)
	}

	// 空文件上传
	resp, body = env.upload("empty.txt", []byte{}, nil, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("上传空文件失败：%d %s", resp.StatusCode, string(body))
	}
	if info, err := os.Stat(filepath.Join(env.dir, "empty.txt")); err != nil || info.Size() != 0 {
		t.Fatalf("空文件上传结果不正确：err=%v info=%v", err, info)
	}

	// 缺少 CSRF、非法文件名、目标不存在、同名目录
	resp, body = env.upload("no-csrf.txt", []byte("x"), nil, false)
	decodeJSONError(t, resp, body, http.StatusForbidden, "csrf_failed")
	if _, err := os.Stat(filepath.Join(env.dir, "no-csrf.txt")); !os.IsNotExist(err) {
		t.Fatalf("CSRF 校验失败时不应创建文件，stat err=%v", err)
	}
	for _, badName := range []string{"../evil.txt", "sub/evil.txt", "", "bad\nname.txt"} {
		resp, body = env.upload(badName, []byte("x"), nil, true)
		decodeJSONError(t, resp, body, http.StatusBadRequest, "invalid_name")
	}
	resp, body = env.upload("x.txt", []byte("x"), map[string]string{"path": filepath.Join(env.dir, "missing")}, true)
	decodeJSONError(t, resp, body, http.StatusNotFound, "not_found")
	resp, body = env.upload("sub", []byte("x"), nil, true)
	decodeJSONError(t, resp, body, http.StatusConflict, "is_directory")

	// 未知长度（分块）上传
	chunkedContent := []byte("chunked-upload-content")
	chunkedReq, err := http.NewRequest(http.MethodPost, env.apiURL("upload", map[string]string{"name": "chunked.txt"}), io.NopCloser(bytes.NewReader(chunkedContent)))
	if err != nil {
		t.Fatalf("创建分块上传请求失败：%v", err)
	}
	chunkedReq.ContentLength = -1
	chunkedReq.Header.Set("X-CSRF-Token", env.csrf)
	chunkedResp, err := http.DefaultClient.Do(chunkedReq)
	if err != nil {
		t.Fatalf("发送分块上传请求失败：%v", err)
	}
	chunkedBody, _ := io.ReadAll(chunkedResp.Body)
	chunkedResp.Body.Close()
	if chunkedResp.StatusCode != http.StatusOK {
		t.Fatalf("分块上传失败：%d %s", chunkedResp.StatusCode, string(chunkedBody))
	}
	got, _ = os.ReadFile(filepath.Join(env.dir, "chunked.txt"))
	if !bytes.Equal(got, chunkedContent) {
		t.Fatalf("分块上传内容不正确：%q", string(got))
	}

	// 终端切换目录后，默认上传目标应跟随新的当前目录
	env.shell.changeDir(t, filepath.Join(env.dir, "sub"))
	afterCdContent := []byte("after-cd")
	resp, body = env.upload("after-cd.txt", afterCdContent, nil, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("切换目录后上传失败：%d %s", resp.StatusCode, string(body))
	}
	got, err = os.ReadFile(filepath.Join(env.dir, "sub", "after-cd.txt"))
	if err != nil || !bytes.Equal(got, afterCdContent) {
		t.Fatalf("切换目录后上传目标不正确：err=%v content=%q", err, string(got))
	}
	if _, err := os.Stat(filepath.Join(env.dir, "after-cd.txt")); !os.IsNotExist(err) {
		t.Fatalf("切换目录后不应再上传到旧目录，stat err=%v", err)
	}
	if leftovers := listTempFiles(t, filepath.Join(env.dir, "sub")); len(leftovers) != 0 {
		t.Fatalf("子目录上传完成后不应遗留临时文件：%v", leftovers)
	}
}

func TestTerminalFileDownload(t *testing.T) {
	env := newFileTestEnv(t)
	largeContent := make([]byte, 256*1024)
	for index := range largeContent {
		largeContent[index] = byte(index * 31)
	}
	if err := os.WriteFile(filepath.Join(env.dir, "large.bin"), largeContent, 0o644); err != nil {
		t.Fatalf("创建下载测试文件失败：%v", err)
	}
	if err := os.MkdirAll(filepath.Join(env.dir, "sub"), 0o755); err != nil {
		t.Fatalf("创建下载子目录失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(env.dir, "sub", "inner.txt"), []byte("inner-content"), 0o644); err != nil {
		t.Fatalf("创建子目录文件失败：%v", err)
	}
	unicodeName := "中文 文件.txt"
	if err := os.WriteFile(filepath.Join(env.dir, unicodeName), []byte("unicode-content"), 0o644); err != nil {
		t.Fatalf("创建中文名文件失败：%v", err)
	}

	// 下载绝对路径文件并检查流式内容与响应头
	resp, body := env.doRequest(http.MethodGet, env.apiURL("download", map[string]string{"path": filepath.Join(env.dir, "large.bin")}), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("下载文件失败：%d %s", resp.StatusCode, string(body))
	}
	if !bytes.Equal(body, largeContent) {
		t.Fatalf("下载内容不一致，长度 %d，期望 %d", len(body), len(largeContent))
	}
	if resp.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("下载 Content-Type 不正确：%q", resp.Header.Get("Content-Type"))
	}
	// 下载不预设 Content-Length，改用分块传输，避免文件在下载期间变化导致长度不一致。
	if got := resp.Header.Get("Content-Length"); got != "" {
		t.Fatalf("下载响应不应设置 Content-Length，实际：%q", got)
	}
	mediaType, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || mediaType != "attachment" || params["filename"] != "large.bin" {
		t.Fatalf("下载 Content-Disposition 不正确：%q，err=%v", resp.Header.Get("Content-Disposition"), err)
	}

	// 中文文件名
	resp, body = env.doRequest(http.MethodGet, env.apiURL("download", map[string]string{"path": filepath.Join(env.dir, unicodeName)}), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("下载中文名文件失败：%d %s", resp.StatusCode, string(body))
	}
	if string(body) != "unicode-content" {
		t.Fatalf("中文名文件内容不正确：%q", string(body))
	}
	mediaType, params, err = mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || mediaType != "attachment" || params["filename"] != unicodeName {
		t.Fatalf("中文文件名 Content-Disposition 不正确：%q，err=%v", resp.Header.Get("Content-Disposition"), err)
	}

	// 相对路径基于终端当前目录解析
	resp, body = env.doRequest(http.MethodGet, env.apiURL("download", map[string]string{"path": "sub/inner.txt"}), nil, nil)
	if resp.StatusCode != http.StatusOK || string(body) != "inner-content" {
		t.Fatalf("按终端当前目录下载失败：%d %s", resp.StatusCode, string(body))
	}

	// 终端切换目录后相对路径应基于新目录
	env.shell.changeDir(t, filepath.Join(env.dir, "sub"))
	resp, body = env.doRequest(http.MethodGet, env.apiURL("download", map[string]string{"path": "inner.txt"}), nil, nil)
	if resp.StatusCode != http.StatusOK || string(body) != "inner-content" {
		t.Fatalf("切换目录后下载失败：%d %s", resp.StatusCode, string(body))
	}

	// 错误场景
	resp, body = env.doRequest(http.MethodGet, env.apiURL("download", map[string]string{"path": "missing.txt"}), nil, nil)
	decodeJSONError(t, resp, body, http.StatusNotFound, "not_found")
	resp, body = env.doRequest(http.MethodGet, env.apiURL("download", map[string]string{"path": filepath.Join(env.dir, "sub")}), nil, nil)
	decodeJSONError(t, resp, body, http.StatusBadRequest, "is_directory")
	resp, body = env.doRequest(http.MethodGet, env.apiURL("download", map[string]string{"path": ""}), nil, nil)
	decodeJSONError(t, resp, body, http.StatusBadRequest, "missing_path")
}

func TestUploadPermissionReaderAbortsOnRevocation(t *testing.T) {
	allowed := true
	source := io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("a"), 2*1024*1024)))
	checked := newUploadPermissionReader(source, func() bool {
		return allowed
	})

	buf := make([]byte, 512*1024)
	if _, err := checked.Read(buf); err != nil {
		t.Fatalf("首次读取不应失败：%v", err)
	}
	// 读取超过 1 MiB 后会触发一次权限复检。
	if _, err := checked.Read(buf); err != nil {
		t.Fatalf("累计 1 MiB 读取不应失败：%v", err)
	}
	if _, err := checked.Read(buf); err != nil {
		t.Fatalf("权限仍有效时不应失败：%v", err)
	}

	// 撤销权限后，再次触发复检应立即返回中止错误。
	allowed = false
	if _, err := checked.Read(buf); err != nil {
		t.Fatalf("尚未达到复检阈值时可继续读取，实际：%v", err)
	}
	if _, err := checked.Read(buf); !errors.Is(err, errUploadAccessRevoked) {
		t.Fatalf("权限撤销后应返回 errUploadAccessRevoked，实际：%v", err)
	}
}

func TestTerminalFileUploadRespectsSizeLimit(t *testing.T) {
	env := newFileTestEnv(t)
	raw, err := os.ReadFile(env.store.ConfigPath())
	if err != nil {
		t.Fatalf("读取测试配置失败：%v", err)
	}
	updated := strings.Replace(string(raw), "max_upload_size_mb: 500", "max_upload_size_mb: 1", 1)
	if updated == string(raw) {
		updated = "terminal:\n  max_tabs: 12\n  max_upload_size_mb: 1\n" + string(raw)
	}
	if err := os.WriteFile(env.store.ConfigPath(), []byte(updated), 0o600); err != nil {
		t.Fatalf("写入测试配置失败：%v", err)
	}
	limitedStore, err := config.Open(env.store.DataDir())
	if err != nil {
		t.Fatalf("重新打开测试配置失败：%v", err)
	}
	env.webServer.store = limitedStore

	// 已知 Content-Length 超限应直接返回 413。
	tooLarge := bytes.Repeat([]byte("x"), 1024*1024+1)
	resp, body := env.upload("too-large.bin", tooLarge, nil, true)
	decodeJSONError(t, resp, body, http.StatusRequestEntityTooLarge, "file_too_large")
	if leftovers := listTempFiles(t, env.dir); len(leftovers) != 0 {
		t.Fatalf("超限上传失败后不应遗留临时文件：%v", leftovers)
	}

	// 未知长度（chunked）流式超限也应被 MaxBytesReader 拦截并返回 413，且不遗留临时文件。
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(tooLarge)
		_ = pw.Close()
	}()
	req, err := http.NewRequest(http.MethodPost, env.apiURL("upload", map[string]string{"name": "too-large-stream.bin"}), pr)
	if err != nil {
		t.Fatalf("创建流式上传请求失败：%v", err)
	}
	req.ContentLength = -1
	req.Header.Set("X-CSRF-Token", env.csrf)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("发送流式超限上传请求失败：%v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	decodeJSONError(t, resp, body, http.StatusRequestEntityTooLarge, "file_too_large")
	if leftovers := listTempFiles(t, env.dir); len(leftovers) != 0 {
		t.Fatalf("流式超限上传失败后不应遗留临时文件：%v", leftovers)
	}
}

func TestLimitRemoteFileList(t *testing.T) {
	entries := make([]remoteFileEntry, maxRemoteFileListEntries+1)
	for i := range entries {
		entries[i].Name = fmt.Sprintf("file-%04d", i)
	}
	limited, truncated := limitRemoteFileList(entries)
	if !truncated || len(limited) != maxRemoteFileListEntries {
		t.Fatalf("超大目录应截断为 %d 项：truncated=%v len=%d", maxRemoteFileListEntries, truncated, len(limited))
	}
	if limited[0].Name != "file-0000" || limited[len(limited)-1].Name != "file-0499" {
		t.Fatalf("截断应保留排序后的前 %d 项", maxRemoteFileListEntries)
	}
	limited[0].Name = "changed"
	if entries[0].Name != "file-0000" {
		t.Fatalf("截断结果应复制新切片，避免继续引用完整大数组")
	}
	small := []remoteFileEntry{{Name: "a"}}
	limited, truncated = limitRemoteFileList(small)
	if truncated || len(limited) != 1 || limited[0].Name != "a" {
		t.Fatalf("小目录不应截断：%v %+v", truncated, limited)
	}
}
