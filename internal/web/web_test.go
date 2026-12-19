package web

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"

	"server-manager/internal/config"
)

// ===== 测试用 SSH 服务器 =====

type fakeSSHServer struct {
	listener net.Listener
	signer   ssh.Signer
	addr     string
	wg       sync.WaitGroup
}

// startFakeSSHServer 启动一个仅用于测试的 SSH 服务器，支持密码认证与简单回显 Shell。
func startFakeSSHServer(t *testing.T, password string) *fakeSSHServer {
	t.Helper()
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成测试主机密钥失败：%v", err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatalf("创建测试主机签名器失败：%v", err)
	}
	serverConfig := &ssh.ServerConfig{
		PasswordCallback: func(meta ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if meta.User() == "root" && string(pass) == password {
				return nil, nil
			}
			return nil, errors.New("认证失败")
		},
	}
	serverConfig.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听测试 SSH 端口失败：%v", err)
	}
	fake := &fakeSSHServer{listener: listener, signer: signer, addr: listener.Addr().String()}
	fake.wg.Add(1)
	go func() {
		defer fake.wg.Done()
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go handleFakeSSHConn(conn, serverConfig)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		fake.wg.Wait()
	})
	return fake
}

// handleFakeSSHConn 处理单个测试 SSH 连接。
func handleFakeSSHConn(netConn net.Conn, serverConfig *ssh.ServerConfig) {
	defer netConn.Close()
	sshConn, channels, requests, err := ssh.NewServerConn(netConn, serverConfig)
	if err != nil {
		return
	}
	defer sshConn.Close()
	go ssh.DiscardRequests(requests)

	for newChannel := range channels {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "仅支持会话通道")
			continue
		}
		channel, channelRequests, acceptErr := newChannel.Accept()
		if acceptErr != nil {
			continue
		}
		go func() {
			defer channel.Close()
			for req := range channelRequests {
				switch req.Type {
				case "pty-req", "window-change":
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
				case "shell":
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
					go func() {
						_, _ = channel.Write([]byte("欢迎使用测试 SSH 服务器\r\n"))
						buffer := make([]byte, 4096)
						for {
							n, readErr := channel.Read(buffer)
							if n > 0 {
								_, _ = channel.Write([]byte("echo:"))
								_, _ = channel.Write(buffer[:n])
							}
							if readErr != nil {
								_ = channel.Close()
								return
							}
						}
					}()
				default:
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
				}
			}
		}()
	}
}

// ===== 辅助函数 =====

var csrfPattern = regexp.MustCompile(`name="_csrf" value="([^"]+)"`)

// extractCSRF 从 HTML 响应中提取 CSRF 令牌。
func extractCSRF(t *testing.T, body []byte) string {
	t.Helper()
	matches := csrfPattern.FindSubmatch(body)
	if len(matches) < 2 {
		t.Fatalf("未找到 CSRF 令牌，页面内容：%s", string(body))
	}
	return string(matches[1])
}

// newTestStore 创建已初始化的测试存储。
func newTestStore(t *testing.T, withFakeSSH bool) (*config.Store, *fakeSSHServer, *config.Server) {
	t.Helper()
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("打开测试配置失败：%v", err)
	}
	if err := store.CreateProject("测试项目", "用于自动化测试", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化测试项目失败：%v", err)
	}
	if !withFakeSSH {
		return store, nil, nil
	}
	fake := startFakeSSHServer(t, "ssh-password")
	host, portText, err := net.SplitHostPort(fake.addr)
	if err != nil {
		t.Fatalf("解析测试 SSH 地址失败：%v", err)
	}
	port, _ := net.LookupPort("tcp", portText)
	server, err := store.CreateServer(config.ServerInput{
		Name:     "测试服务器",
		Host:     host,
		Port:     port,
		Username: "root",
		AuthType: config.AuthPassword,
		Password: "ssh-password",
	})
	if err != nil {
		t.Fatalf("创建测试服务器失败：%v", err)
	}
	return store, fake, server
}

// readWSUntilText 读取 WebSocket 消息，直到收到指定类型的文本消息或超时。
func readWSUntilText(t *testing.T, conn *websocket.Conn, wantType string, timeout time.Duration) map[string]string {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		messageType, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("读取 WebSocket 消息失败（等待 %s）：%v", wantType, err)
		}
		if messageType != websocket.TextMessage {
			continue
		}
		var message map[string]string
		if err := json.Unmarshal(data, &message); err != nil {
			t.Fatalf("解析控制消息失败：%v，内容：%s", err, string(data))
		}
		if message["type"] == wantType {
			return message
		}
		if message["type"] == "error" && wantType != "error" {
			t.Fatalf("收到错误消息：%s", message["message"])
		}
	}
}

// readWSOutputUntil 读取二进制输出，直到内容包含指定文本。
func readWSOutputUntil(t *testing.T, conn *websocket.Conn, want string, timeout time.Duration) string {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	var output bytes.Buffer
	for {
		messageType, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("读取终端输出失败（等待 %q）：%v，已收到：%q", want, err, output.String())
		}
		if messageType == websocket.TextMessage {
			var message map[string]string
			_ = json.Unmarshal(data, &message)
			if message["type"] == "error" {
				t.Fatalf("收到错误消息：%s", message["message"])
			}
			continue
		}
		output.Write(data)
		if strings.Contains(output.String(), want) {
			return output.String()
		}
	}
}

// ===== 测试用例 =====

func TestSSHTerminalBridge(t *testing.T) {
	store, fake, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}

	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?server=" + url.QueryEscape(server.ID)
	header := http.Header{}
	header.Set("Cookie", sessionCookieName+"="+session.ID)
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("连接终端 WebSocket 失败（HTTP %d）：%v", status, err)
	}
	defer conn.Close()

	// 等待 SSH 连接建立
	connected := readWSUntilText(t, conn, "connected", 5*time.Second)["type"]
	if connected != "connected" {
		t.Fatal("未收到连接成功消息")
	}

	// 调整窗口大小并发送输入，验证回显
	if err := conn.WriteJSON(map[string]any{"type": "resize", "cols": 120, "rows": 40}); err != nil {
		t.Fatalf("发送窗口大小消息失败：%v", err)
	}
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "ping\r"}); err != nil {
		t.Fatalf("发送输入失败：%v", err)
	}
	output := readWSOutputUntil(t, conn, "echo:ping", 5*time.Second)
	if !strings.Contains(output, "欢迎使用测试 SSH 服务器") {
		t.Fatalf("输出中应包含欢迎信息，实际：%q", output)
	}

	// 首次连接后应持久化主机密钥指纹
	saved, err := store.GetServer(server.ID)
	if err != nil {
		t.Fatalf("读取服务器配置失败：%v", err)
	}
	wantFingerprint := ssh.FingerprintSHA256(fake.signer.PublicKey())
	if saved.HostKeyFingerprint != wantFingerprint {
		t.Fatalf("主机密钥指纹不正确，期望 %s，实际 %s", wantFingerprint, saved.HostKeyFingerprint)
	}

	_ = conn.Close()
}

func TestSSHTerminalFingerprintMismatch(t *testing.T) {
	store, _, server := newTestStore(t, true)
	// 预先写入错误的主机密钥指纹，模拟中间人攻击或主机密钥变化
	if err := store.SetHostKeyFingerprint(server.ID, "SHA256:错误的指纹"); err != nil {
		t.Fatalf("设置错误指纹失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	session, _ := webServer.sessions.Create(user.ID)
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?server=" + url.QueryEscape(server.ID)
	header := http.Header{}
	header.Set("Cookie", sessionCookieName+"="+session.ID)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("连接终端 WebSocket 失败：%v", err)
	}
	defer conn.Close()

	message := readWSUntilText(t, conn, "error", 5*time.Second)
	if !strings.Contains(message["message"], "指纹不匹配") {
		t.Fatalf("错误信息应提示指纹不匹配，实际：%s", message["message"])
	}
	// 错误指纹不应被覆盖
	saved, _ := store.GetServer(server.ID)
	if saved.HostKeyFingerprint != "SHA256:错误的指纹" {
		t.Fatalf("指纹不匹配时不应覆盖已保存指纹，实际：%s", saved.HostKeyFingerprint)
	}
}

func TestSSHTerminalFailedAuthDoesNotTrustHost(t *testing.T) {
	store, _, _ := newTestStore(t, false)
	fake := startFakeSSHServer(t, "正确密码")
	host, portText, err := net.SplitHostPort(fake.addr)
	if err != nil {
		t.Fatalf("解析测试 SSH 地址失败：%v", err)
	}
	port, _ := net.LookupPort("tcp", portText)
	server, err := store.CreateServer(config.ServerInput{
		Name:     "密码错误的服务器",
		Host:     host,
		Port:     port,
		Username: "root",
		AuthType: config.AuthPassword,
		Password: "错误密码",
	})
	if err != nil {
		t.Fatalf("创建测试服务器失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	session, _ := webServer.sessions.Create(user.ID)
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?server=" + url.QueryEscape(server.ID)
	header := http.Header{}
	header.Set("Cookie", sessionCookieName+"="+session.ID)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("连接终端 WebSocket 失败：%v", err)
	}
	defer conn.Close()

	message := readWSUntilText(t, conn, "error", 5*time.Second)
	if !strings.Contains(message["message"], "SSH 握手失败") {
		t.Fatalf("认证失败应提示 SSH 握手失败，实际：%s", message["message"])
	}
	saved, _ := store.GetServer(server.ID)
	if saved.HostKeyFingerprint != "" {
		t.Fatalf("认证失败时不应保存主机密钥指纹，实际：%s", saved.HostKeyFingerprint)
	}
}

func TestTerminalWebSocketRequiresAuth(t *testing.T) {
	store, _, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?server=" + url.QueryEscape(server.ID)
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err == nil {
		conn.Close()
		t.Fatal("未登录时不应允许连接终端")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("未登录时应返回 401，实际：%d", code)
	}
}

func TestSetupLoginAndServerCRUD(t *testing.T) {
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("打开配置失败：%v", err)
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
	post := func(path string, values url.Values) *http.Response {
		t.Helper()
		resp, postErr := client.PostForm(httpServer.URL+path, values)
		if postErr != nil {
			t.Fatalf("POST %s 失败：%v", path, postErr)
		}
		defer resp.Body.Close()
		return resp
	}

	// 未初始化时访问首页会跳转到初始化页面
	resp, _ := get("/")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("未初始化访问首页应跳转登录页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, _ = get("/login")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/setup" {
		t.Fatalf("未初始化访问登录页应跳转初始化页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// 首次初始化
	_, body := get("/setup")
	csrf := extractCSRF(t, []byte(body))
	resp = post("/setup", url.Values{
		"_csrf":            {csrf},
		"project_name":     {"生产项目"},
		"description":      {"自动化测试项目"},
		"username":         {"admin"},
		"password":         {"admin1234"},
		"password_confirm": {"admin1234"},
	})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Fatalf("初始化应成功并跳转登录页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// 重复访问初始化页应跳转登录页
	resp, _ = get("/setup")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("已初始化后访问初始化页应跳转登录页，实际：%d", resp.StatusCode)
	}

	// 登录
	_, body = get("/login")
	loginCSRF := extractCSRF(t, []byte(body))
	// 错误 CSRF 应被拒绝
	resp = post("/login", url.Values{"_csrf": {"错误令牌"}, "username": {"admin"}, "password": {"admin1234"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("错误 CSRF 应返回 403，实际：%d", resp.StatusCode)
	}
	// 错误密码
	resp = post("/login", url.Values{"_csrf": {loginCSRF}, "username": {"admin"}, "password": {"错误密码"}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("错误密码应返回 401，实际：%d", resp.StatusCode)
	}
	resp = post("/login", url.Values{"_csrf": {loginCSRF}, "username": {"admin"}, "password": {"admin1234"}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("登录应成功并跳转首页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// 首页与新增服务器
	_, body = get("/")
	if !strings.Contains(body, "还没有服务器配置") {
		t.Fatal("新项目首页应显示空状态")
	}
	csrf = extractCSRF(t, []byte(body))
	resp = post("/servers", url.Values{
		"_csrf":       {csrf},
		"name":        {"生产节点"},
		"host":        {"192.0.2.10"},
		"port":        {"2222"},
		"username":    {"root"},
		"auth_type":   {"password"},
		"password":    {"server-password"},
		"description": {"核心业务服务器"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("新增服务器应成功，实际：%d", resp.StatusCode)
	}
	_, body = get("/")
	if !strings.Contains(body, "生产节点") || !strings.Contains(body, "root@192.0.2.10:2222") {
		t.Fatal("首页应展示新增的服务器配置")
	}

	// 渲染新增、编辑与终端页面
	serverID := store.ListServers()[0].ID
	for _, page := range []struct {
		path string
		want string
	}{
		{"/servers/new", "新增服务器"},
		{"/servers/" + serverID + "/edit", "编辑服务器"},
		{"/servers/" + serverID + "/terminal", "xterm.js"},
		{"/project", "项目设置"},
	} {
		resp, body = get(page.path)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, page.want) {
			t.Fatalf("访问 %s 失败：状态 %d，期望包含 %q", page.path, resp.StatusCode, page.want)
		}
	}

	// 修改服务器配置（密码留空表示保持原值）
	resp = post("/servers/"+serverID, url.Values{
		"_csrf":     {csrf},
		"name":      {"生产节点（已更新）"},
		"host":      {"192.0.2.10"},
		"port":      {"2223"},
		"username":  {"root"},
		"auth_type": {"password"},
		"password":  {""},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("修改服务器应成功，实际：%d", resp.StatusCode)
	}
	updated, err := store.GetServer(serverID)
	if err != nil {
		t.Fatalf("读取修改后的服务器失败：%v", err)
	}
	if updated.Name != "生产节点（已更新）" || updated.Port != 2223 || updated.Password != "server-password" {
		t.Fatalf("服务器修改结果不正确：%+v", updated)
	}

	// 校验失败时回显错误并保留表单
	resp, body = func() (*http.Response, string) {
		r, postErr := client.PostForm(httpServer.URL+"/servers", url.Values{
			"_csrf":     {csrf},
			"name":      {""},
			"host":      {"192.0.2.11"},
			"port":      {"22"},
			"username":  {"root"},
			"auth_type": {"password"},
			"password":  {"password"},
		})
		if postErr != nil {
			t.Fatalf("提交表单失败：%v", postErr)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r, string(b)
	}()
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "服务器名称不能为空") {
		t.Fatalf("校验失败应返回 422 并显示中文错误，实际：%d", resp.StatusCode)
	}

	// 添加成员
	_, body = get("/users")
	if !strings.Contains(body, "admin") {
		t.Fatal("成员页应显示管理员")
	}
	usersCSRF := extractCSRF(t, []byte(body))
	resp = post("/users", url.Values{
		"_csrf":    {usersCSRF},
		"username": {"member"},
		"password": {"member1234"},
		"role":     {"member"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("添加成员应成功，实际：%d", resp.StatusCode)
	}
	member := store.UserByUsername("member")
	if member == nil {
		t.Fatal("新增成员应已持久化")
	}
	resp, body = get("/users/" + member.ID)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "用户管理") {
		t.Fatalf("访问用户管理页失败：状态 %d", resp.StatusCode)
	}
	// 普通成员不能访问成员管理页面，但可以访问首页
	memberJar, _ := cookiejar.New(nil)
	memberClient := &http.Client{
		Jar: memberJar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err = memberClient.Get(httpServer.URL + "/login")
	if err != nil {
		t.Fatalf("成员访问登录页失败：%v", err)
	}
	memberBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	memberCSRF := extractCSRF(t, memberBody)
	resp, err = memberClient.PostForm(httpServer.URL+"/login", url.Values{
		"_csrf":    {memberCSRF},
		"username": {"member"},
		"password": {"member1234"},
	})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("成员登录失败：%v，状态：%v", err, resp)
	}
	resp.Body.Close()
	resp, err = memberClient.Get(httpServer.URL + "/")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("成员访问首页失败：%v", err)
	}
	resp.Body.Close()
	resp, err = memberClient.Get(httpServer.URL + "/users")
	if err != nil {
		t.Fatalf("成员访问成员页失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("普通成员访问成员管理应返回 403，实际：%d", resp.StatusCode)
	}

	// 管理员修改成员角色与项目信息
	resp = post("/users/"+member.ID+"/role", url.Values{"_csrf": {usersCSRF}, "role": {"admin"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("修改成员角色应成功，实际：%d", resp.StatusCode)
	}
	if got := store.UserByUsername("member"); got == nil || got.Role != config.RoleAdmin {
		t.Fatalf("成员角色应更新为管理员，实际：%+v", got)
	}
	resp = post("/project", url.Values{"_csrf": {csrf}, "name": {"生产项目（新）"}, "description": {"更新描述"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("更新项目信息应成功，实际：%d", resp.StatusCode)
	}
	if project := store.Project(); project.Name != "生产项目（新）" || project.Description != "更新描述" {
		t.Fatalf("项目信息未正确更新：%+v", project)
	}

	// 未知页面返回中文 404
	resp, body = get("/not-exists")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "页面不存在") {
		t.Fatalf("未知页面应返回中文 404，实际：%d", resp.StatusCode)
	}

	// 退出登录
	resp = post("/logout", url.Values{"_csrf": {csrf}})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Fatalf("退出登录应跳转登录页，实际：%d", resp.StatusCode)
	}
	resp, _ = get("/")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("退出后访问首页应跳转登录页，实际：%d", resp.StatusCode)
	}
}
