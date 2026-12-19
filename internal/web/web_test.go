package web

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"server-manager/internal/config"
)

// ===== 测试用 SSH 服务器 =====

type fakeSSHServer struct {
	listener net.Listener
	signer   ssh.Signer
	addr     string
	wg       sync.WaitGroup
	mu       sync.RWMutex
	shellPID int
}

// setShellPID 设置测试 Shell 上报的进程号，用于模拟终端当前目录追踪。
func (f *fakeSSHServer) setShellPID(pid int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shellPID = pid
}

// getShellPID 获取测试 Shell 上报的进程号。
func (f *fakeSSHServer) getShellPID() int {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.shellPID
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
			go handleFakeSSHConn(conn, serverConfig, fake)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		fake.wg.Wait()
	})
	return fake
}

// handleFakeSSHConn 处理单个测试 SSH 连接。
func handleFakeSSHConn(netConn net.Conn, serverConfig *ssh.ServerConfig, fake *fakeSSHServer) {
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
				case "shell", "exec":
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
					go fakeShellLoop(channel, fake)
				case "subsystem":
					var payload struct {
						Name string
					}
					if err := ssh.Unmarshal(req.Payload, &payload); err == nil && payload.Name == "sftp" {
						if req.WantReply {
							_ = req.Reply(true, nil)
						}
						go func(ch ssh.Channel) {
							defer ch.Close()
							svr, serverErr := sftp.NewServer(ch)
							if serverErr != nil {
								return
							}
							_ = svr.Serve()
						}(channel)
					} else if req.WantReply {
						_ = req.Reply(false, nil)
					}
				default:
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
				}
			}
		}()
	}
}

// fakeShellLoop 模拟交互式 Shell：输出欢迎信息、进程号报告并回显输入。
func fakeShellLoop(channel ssh.Channel, fake *fakeSSHServer) {
	_, _ = channel.Write([]byte("欢迎使用测试 SSH 服务器\r\n"))
	if pid := fake.getShellPID(); pid > 0 {
		_, _ = channel.Write([]byte(fmt.Sprintf("\x1b]7777;pid=%d\x07", pid)))
	}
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
func newTestStore(t *testing.T, withFakeSSH bool) (*config.Store, *fakeSSHServer, *config.Project, *config.Server) {
	t.Helper()
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("打开测试配置失败：%v", err)
	}
	if err := store.Initialize("测试项目", "用于自动化测试", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化测试项目失败：%v", err)
	}
	project := store.ListProjects()[0]
	if !withFakeSSH {
		return store, nil, project, nil
	}
	fake := startFakeSSHServer(t, "ssh-password")
	host, portText, err := net.SplitHostPort(fake.addr)
	if err != nil {
		t.Fatalf("解析测试 SSH 地址失败：%v", err)
	}
	port, _ := net.LookupPort("tcp", portText)
	server, err := store.CreateServer(project.ID, config.ServerInput{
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
	return store, fake, project, server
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
	store, fake, project, server := newTestStore(t, true)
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

	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?project=" + url.QueryEscape(project.ID) + "&server=" + url.QueryEscape(server.ID)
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
	saved, err := store.GetServer(project.ID, server.ID)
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
	store, _, project, server := newTestStore(t, true)
	// 预先写入错误的主机密钥指纹，模拟中间人攻击或主机密钥变化
	if err := store.SetHostKeyFingerprint(project.ID, server.ID, "SHA256:错误的指纹"); err != nil {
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
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?project=" + url.QueryEscape(project.ID) + "&server=" + url.QueryEscape(server.ID)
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
	saved, _ := store.GetServer(project.ID, server.ID)
	if saved.HostKeyFingerprint != "SHA256:错误的指纹" {
		t.Fatalf("指纹不匹配时不应覆盖已保存指纹，实际：%s", saved.HostKeyFingerprint)
	}
}

func TestSSHTerminalFailedAuthDoesNotTrustHost(t *testing.T) {
	store, _, project, _ := newTestStore(t, false)
	fake := startFakeSSHServer(t, "正确密码")
	host, portText, err := net.SplitHostPort(fake.addr)
	if err != nil {
		t.Fatalf("解析测试 SSH 地址失败：%v", err)
	}
	port, _ := net.LookupPort("tcp", portText)
	server, err := store.CreateServer(project.ID, config.ServerInput{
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
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?project=" + url.QueryEscape(project.ID) + "&server=" + url.QueryEscape(server.ID)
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
	saved, _ := store.GetServer(project.ID, server.ID)
	if saved.HostKeyFingerprint != "" {
		t.Fatalf("认证失败时不应保存主机密钥指纹，实际：%s", saved.HostKeyFingerprint)
	}
}

func TestTerminalWebSocketRequiresAuth(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?project=" + url.QueryEscape(project.ID) + "&server=" + url.QueryEscape(server.ID)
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

// formControlTag 从 HTML 中提取包含指定标记的单个标签文本。
func formControlTag(t *testing.T, body, marker string) string {
	t.Helper()
	index := strings.Index(body, marker)
	if index < 0 {
		t.Fatalf("页面中未找到标记 %s", marker)
	}
	start := strings.LastIndex(body[:index], "<")
	end := strings.Index(body[index:], ">")
	if start < 0 || end < 0 {
		t.Fatalf("无法解析标记 %s 所在的标签", marker)
	}
	return body[start : index+end+1]
}

func TestRequestLogIncludesUser(t *testing.T) {
	store, _, _, _ := newTestStore(t, false)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	var buf bytes.Buffer
	originalWriter := log.Writer()
	originalFlags := log.Flags()
	log.SetOutput(&buf)
	defer func() {
		log.SetOutput(originalWriter)
		log.SetFlags(originalFlags)
	}()

	resp, err := http.Get(httpServer.URL + "/login")
	if err != nil {
		t.Fatalf("访问登录页失败：%v", err)
	}
	resp.Body.Close()
	if !strings.Contains(buf.String(), "用户 未登录 请求 GET /login 200") {
		t.Fatalf("未登录请求日志应标注未登录：%s", buf.String())
	}

	admin, err := store.Authenticate("admin", "admin1234")
	if err != nil {
		t.Fatalf("登录测试失败：%v", err)
	}
	sess, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	buf.Reset()
	req, err := http.NewRequest(http.MethodGet, httpServer.URL+"/projects", nil)
	if err != nil {
		t.Fatalf("创建请求失败：%v", err)
	}
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess.ID})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("访问项目列表失败：%v", err)
	}
	resp.Body.Close()
	if !strings.Contains(buf.String(), "用户 admin 请求 GET /projects 200") {
		t.Fatalf("已登录请求日志应标注用户名：%s", buf.String())
	}
}

func TestCacheHeadersAndVersionedAssets(t *testing.T) {
	store, _, _, _ := newTestStore(t, false)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	// 登录页禁止缓存，并引用带内容版本参数的静态资源
	resp, err := http.Get(httpServer.URL + "/login")
	if err != nil {
		t.Fatalf("访问登录页失败：%v", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("读取登录页失败：%v", err)
	}
	cacheControl := resp.Header.Get("Cache-Control")
	if !strings.Contains(cacheControl, "no-store") {
		t.Fatalf("登录页应禁止缓存，实际 Cache-Control：%q", cacheControl)
	}
	if resp.Header.Get("Pragma") != "no-cache" || resp.Header.Get("Expires") != "0" {
		t.Fatalf("登录页缓存响应头不完整：Pragma=%q Expires=%q", resp.Header.Get("Pragma"), resp.Header.Get("Expires"))
	}
	versionPattern := regexp.MustCompile(`/static/css/app\.css\?v=([0-9a-f]{12})`)
	matches := versionPattern.FindSubmatch(body)
	if len(matches) < 2 {
		t.Fatalf("登录页静态资源缺少版本参数：%s", string(body))
	}
	version := string(matches[1])
	if version != webServer.assetVersion {
		t.Fatalf("页面资源版本 %q 应与服务端计算值 %q 一致", version, webServer.assetVersion)
	}
	if !bytes.Contains(body, []byte(`/static/js/app.js?v=`+version+`"`)) {
		t.Fatalf("登录页脚本未使用相同的资源版本：%s", string(body))
	}

	// 带当前版本参数的静态资源可长期缓存
	resp, err = http.Get(httpServer.URL + "/static/css/app.css?v=" + version)
	if err != nil {
		t.Fatalf("请求版本化静态资源失败：%v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("版本化静态资源状态码应为 200，实际 %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "immutable") || !strings.Contains(got, "max-age=31536000") {
		t.Fatalf("版本化静态资源缓存头不正确：%q", got)
	}

	// 未带版本或版本不匹配时必须禁止缓存，避免旧页面继续使用缓存内容
	for _, resourcePath := range []string{"/static/css/app.css", "/static/css/app.css?v=oldversion"} {
		resp, err = http.Get(httpServer.URL + resourcePath)
		if err != nil {
			t.Fatalf("请求未版本化静态资源失败：%v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "no-store") {
			t.Fatalf("未版本化静态资源 %s 应禁止缓存，实际 Cache-Control：%q", resourcePath, got)
		}
	}

	// 登录态跳转响应同样禁止缓存
	noRedirectClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err = noRedirectClient.Get(httpServer.URL + "/projects")
	if err != nil {
		t.Fatalf("请求未登录跳转失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("未登录访问项目页应 303 跳转，实际 %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("跳转响应应禁止缓存，实际 Cache-Control：%q", got)
	}

	// 已登录页面与终端页面同样禁止缓存，终端页面资源也带版本参数
	admin, err := store.Authenticate("admin", "admin1234")
	if err != nil {
		t.Fatalf("登录测试失败：%v", err)
	}
	sess, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	req, err := http.NewRequest(http.MethodGet, httpServer.URL+"/projects", nil)
	if err != nil {
		t.Fatalf("创建请求失败：%v", err)
	}
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess.ID})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("访问项目列表失败：%v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("访问项目列表状态码应为 200，实际 %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("系统页面应禁止缓存，实际 Cache-Control：%q", got)
	}
	if !bytes.Contains(body, []byte(`/static/css/app.css?v=`+version)) {
		t.Fatalf("系统页面应引用当前版本静态资源：%s", string(body))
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
	postBody := func(path string, values url.Values) (*http.Response, string) {
		t.Helper()
		resp, postErr := client.PostForm(httpServer.URL+path, values)
		if postErr != nil {
			t.Fatalf("POST %s 失败：%v", path, postErr)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	post := func(path string, values url.Values) *http.Response {
		t.Helper()
		resp, _ := postBody(path, values)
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
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/projects" {
		t.Fatalf("登录应成功并跳转项目列表首页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	project := store.ListProjects()[0]
	projectID := project.ID

	// 项目列表就是首页，顶部只保留品牌与账号下拉菜单
	resp, body = get("/")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "项目管理") {
		t.Fatalf("访问首页应直接展示项目列表，实际：%d", resp.StatusCode)
	}
	if !strings.Contains(body, `class="brand" href="/projects"`) {
		t.Fatal("点击左上角品牌应返回项目列表首页")
	}
	if strings.Contains(body, `class="main-nav"`) || strings.Contains(body, `class="project-chip"`) {
		t.Fatal("顶部导航栏不应再显示项目名称、项目、服务器与成员管理菜单")
	}
	if !strings.Contains(body, `id="user-menu-button"`) || !strings.Contains(body, "修改密码") || !strings.Contains(body, "用户管理") {
		t.Fatal("管理员账号下拉菜单应包含修改密码与用户管理入口")
	}

	// 项目列表页
	resp, body = get("/projects")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "项目管理") || !strings.Contains(body, "生产项目") || !strings.Contains(body, "新增项目") {
		t.Fatalf("项目列表页显示不正确：状态 %d", resp.StatusCode)
	}

	// 项目下的服务器列表与新增页面
	resp, body = get("/projects/" + projectID)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "还没有服务器配置") {
		t.Fatalf("新项目首页应显示空状态：状态 %d", resp.StatusCode)
	}
	csrf = extractCSRF(t, []byte(body))
	resp, body = get("/projects/" + projectID + "/servers/new")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "新增服务器") {
		t.Fatalf("新增服务器页面显示不正确：状态 %d", resp.StatusCode)
	}
	// 未激活的认证面板控件应被禁用，避免隐藏的必填字段阻止浏览器提交表单
	keyTag := formControlTag(t, body, `id="server-private-key"`)
	if !strings.Contains(keyTag, "disabled") {
		t.Fatalf("密码认证模式下私钥输入框应处于禁用状态：%s", keyTag)
	}
	passwordTag := formControlTag(t, body, `id="server-password"`)
	if strings.Contains(passwordTag, "disabled") {
		t.Fatalf("密码认证模式下登录密码输入框不应被禁用：%s", passwordTag)
	}

	// 在项目下新增服务器
	resp = post("/projects/"+projectID+"/servers", url.Values{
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
	_, body = get("/projects/" + projectID)
	if !strings.Contains(body, "生产节点") || !strings.Contains(body, "root@192.0.2.10:2222") {
		t.Fatal("项目页应展示新增的服务器配置")
	}

	// 渲染服务器编辑、终端与项目编辑页面
	projectServers, err := store.ListServers(projectID)
	if err != nil || len(projectServers) == 0 {
		t.Fatalf("读取项目服务器列表失败：%v", err)
	}
	serverID := projectServers[0].ID
	for _, page := range []struct {
		path string
		want string
	}{
		{"/projects/" + projectID + "/servers/" + serverID + "/edit", "编辑服务器"},
		{"/projects/" + projectID + "/servers/" + serverID + "/terminal", "xterm.js"},
		{"/projects/" + projectID + "/edit", "编辑项目"},
	} {
		resp, body = get(page.path)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, page.want) {
			t.Fatalf("访问 %s 失败：状态 %d，期望包含 %q", page.path, resp.StatusCode, page.want)
		}
	}

	// 修改服务器配置（密码留空表示保持原值）
	resp = post("/projects/"+projectID+"/servers/"+serverID, url.Values{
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
	updated, err := store.GetServer(projectID, serverID)
	if err != nil {
		t.Fatalf("读取修改后的服务器失败：%v", err)
	}
	if updated.Name != "生产节点（已更新）" || updated.Port != 2223 || updated.Password != "server-password" {
		t.Fatalf("服务器修改结果不正确：%+v", updated)
	}

	// 校验失败时回显错误并保留表单
	resp, body = postBody("/projects/"+projectID+"/servers", url.Values{
		"_csrf":     {csrf},
		"name":      {""},
		"host":      {"192.0.2.11"},
		"port":      {"22"},
		"username":  {"root"},
		"auth_type": {"password"},
		"password":  {"password"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "服务器名称不能为空") {
		t.Fatalf("校验失败应返回 422 并显示中文错误，实际：%d", resp.StatusCode)
	}

	// ===== 项目增删改查 =====
	resp = post("/projects", url.Values{
		"_csrf":       {csrf},
		"name":        {"测试项目二"},
		"description": {"第二个项目"},
	})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/projects/") {
		t.Fatalf("新增项目应成功，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	projects := store.ListProjects()
	if len(projects) != 2 || projects[1].Name != "测试项目二" {
		t.Fatalf("新增项目未持久化：%+v", projects)
	}
	second := projects[1]

	// 重名项目应校验失败
	resp, body = postBody("/projects", url.Values{
		"_csrf": {csrf},
		"name":  {" 测试项目二 "},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "项目名称已存在") {
		t.Fatalf("重名项目应返回 422 并提示已存在，实际：%d", resp.StatusCode)
	}

	resp, body = get("/projects/" + second.ID + "/edit")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "编辑项目") || !strings.Contains(body, "测试项目二") {
		t.Fatalf("编辑项目页面显示不正确：状态 %d", resp.StatusCode)
	}
	resp = post("/projects/"+second.ID, url.Values{
		"_csrf":       {csrf},
		"name":        {"测试项目二（新）"},
		"description": {"更新描述"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("修改项目应成功，实际：%d", resp.StatusCode)
	}
	if got, err := store.GetProject(second.ID); err != nil || got.Name != "测试项目二（新）" || got.Description != "更新描述" {
		t.Fatalf("项目修改结果不正确：%+v，错误：%v", got, err)
	}

	// 删除项目会一并删除该项目下的服务器，但不影响其他项目
	if _, err := store.CreateServer(second.ID, config.ServerInput{
		Name:     "临时服务器",
		Host:     "192.0.2.20",
		Port:     22,
		Username: "root",
		AuthType: config.AuthPassword,
		Password: "temp-password",
	}); err != nil {
		t.Fatalf("为第二个项目创建服务器失败：%v", err)
	}
	resp = post("/projects/"+second.ID+"/delete", url.Values{"_csrf": {csrf}})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/projects") {
		t.Fatalf("删除项目应成功，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, err := store.GetProject(second.ID); !errors.Is(err, config.ErrProjectNotFound) {
		t.Fatalf("项目应已删除，实际错误：%v", err)
	}
	if _, err := store.GetServer(projectID, serverID); err != nil {
		t.Fatalf("删除其他项目不应影响当前项目的服务器：%v", err)
	}

	// 修改首个项目信息
	resp = post("/projects/"+projectID, url.Values{
		"_csrf":       {csrf},
		"name":        {"生产项目（新）"},
		"description": {"更新描述"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("更新项目信息应成功，实际：%d", resp.StatusCode)
	}
	if got, err := store.GetProject(projectID); err != nil || got.Name != "生产项目（新）" || got.Description != "更新描述" {
		t.Fatalf("项目信息未正确更新：%+v，错误：%v", got, err)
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

	// 普通成员可以浏览项目并维护服务器，但不能管理项目或成员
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
	memberLoginCSRF := extractCSRF(t, memberBody)
	resp, err = memberClient.PostForm(httpServer.URL+"/login", url.Values{
		"_csrf":    {memberLoginCSRF},
		"username": {"member"},
		"password": {"member1234"},
	})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("成员登录失败：%v，状态：%v", err, resp)
	}
	resp.Body.Close()
	resp, err = memberClient.Get(httpServer.URL + "/projects")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("成员访问项目列表失败：%v", err)
	}
	memberProjectsBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(memberProjectsBody), `href="/users"`) {
		t.Fatal("普通成员的账号菜单不应包含用户管理入口")
	}
	if !strings.Contains(string(memberProjectsBody), "修改密码") {
		t.Fatal("普通成员的账号菜单应包含修改密码入口")
	}
	memberCSRF := extractCSRF(t, memberProjectsBody)
	resp, err = memberClient.Get(httpServer.URL + "/projects/" + projectID)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("成员访问项目服务器列表失败：%v", err)
	}
	resp.Body.Close()

	// 成员可以在项目中新增服务器
	resp, err = memberClient.PostForm(httpServer.URL+"/projects/"+projectID+"/servers", url.Values{
		"_csrf":     {memberCSRF},
		"name":      {"成员添加的服务器"},
		"host":      {"192.0.2.30"},
		"port":      {"22"},
		"username":  {"deploy"},
		"auth_type": {"password"},
		"password":  {"member-server-password"},
	})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("成员新增服务器应成功：%v，状态：%v", err, resp)
	}
	resp.Body.Close()

	// 成员不能管理项目或成员
	for _, check := range []struct {
		method string
		path   string
		values url.Values
	}{
		{"GET", "/users", nil},
		{"GET", "/projects/new", nil},
		{"GET", "/projects/" + projectID + "/edit", nil},
		{"POST", "/projects", url.Values{"_csrf": {memberCSRF}, "name": {"越权项目"}}},
		{"POST", "/projects/" + projectID + "/delete", url.Values{"_csrf": {memberCSRF}}},
	} {
		var memberResp *http.Response
		if check.method == "GET" {
			memberResp, err = memberClient.Get(httpServer.URL + check.path)
		} else {
			memberResp, err = memberClient.PostForm(httpServer.URL+check.path, check.values)
		}
		if err != nil {
			t.Fatalf("成员访问 %s 失败：%v", check.path, err)
		}
		memberResp.Body.Close()
		if memberResp.StatusCode != http.StatusForbidden {
			t.Fatalf("成员访问 %s 应返回 403，实际：%d", check.path, memberResp.StatusCode)
		}
	}

	// 管理员修改成员角色
	resp = post("/users/"+member.ID+"/role", url.Values{"_csrf": {usersCSRF}, "role": {"admin"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("修改成员角色应成功，实际：%d", resp.StatusCode)
	}
	if got := store.UserByUsername("member"); got == nil || got.Role != config.RoleAdmin {
		t.Fatalf("成员角色应更新为管理员，实际：%+v", got)
	}

	// 未知页面与不存在的项目返回中文 404
	resp, body = get("/not-exists")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "页面不存在") {
		t.Fatalf("未知页面应返回中文 404，实际：%d", resp.StatusCode)
	}
	resp, body = get("/projects/not-exists")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "项目不存在") {
		t.Fatalf("不存在的项目应返回中文 404，实际：%d", resp.StatusCode)
	}

	// 当前登录用户可以修改自己的密码
	resp, body = get("/account/password")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "修改密码") || !strings.Contains(body, `id="current-password"`) {
		t.Fatalf("修改密码页面显示不正确：状态 %d", resp.StatusCode)
	}
	resp, body = postBody("/account/password", url.Values{
		"_csrf":            {csrf},
		"current_password": {"错误密码"},
		"password":         {"newpass1"},
		"password_confirm": {"newpass1"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "当前密码不正确") {
		t.Fatalf("当前密码错误应返回 422，实际：%d", resp.StatusCode)
	}
	resp, body = postBody("/account/password", url.Values{
		"_csrf":            {csrf},
		"current_password": {"admin1234"},
		"password":         {"newpass1"},
		"password_confirm": {"newpass2"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "两次输入的新密码不一致") {
		t.Fatalf("两次新密码不一致应返回 422，实际：%d", resp.StatusCode)
	}
	resp, body = postBody("/account/password", url.Values{
		"_csrf":            {csrf},
		"current_password": {"admin1234"},
		"password":         {"12345"},
		"password_confirm": {"12345"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "密码长度不能少于 6 个字符") {
		t.Fatalf("不足 6 位的新密码应返回 422，实际：%d", resp.StatusCode)
	}
	resp = post("/account/password", url.Values{
		"_csrf":            {csrf},
		"current_password": {"admin1234"},
		"password":         {"newpass1"},
		"password_confirm": {"newpass1"},
	})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/account/password") {
		t.Fatalf("修改密码应成功，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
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

	// 修改密码后旧密码失效、新密码可登录
	_, body = get("/login")
	newLoginCSRF := extractCSRF(t, []byte(body))
	resp = post("/login", url.Values{"_csrf": {newLoginCSRF}, "username": {"admin"}, "password": {"admin1234"}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("旧密码应无法登录，实际：%d", resp.StatusCode)
	}
	resp = post("/login", url.Values{"_csrf": {newLoginCSRF}, "username": {"admin"}, "password": {"newpass1"}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/projects" {
		t.Fatalf("新密码应登录成功并跳转项目列表首页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}
