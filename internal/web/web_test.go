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
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
)

// ===== 测试用 SSH 服务器 =====

type fakeSSHServer struct {
	listener net.Listener
	signer   ssh.Signer
	addr     string
	wg       sync.WaitGroup
	mu       sync.RWMutex
	shellPID int
	// execHandler 可接管 exec 请求（例如资源监控探测命令）；返回 handled=false 时回退到交互式 Shell。
	execHandler func(command string) (stdout string, exitCode int, handled bool)
	// acceptHook 可选回调，在接受 TCP 连接后、SSH 握手前调用，用于测试中控制建连时序。
	acceptHook func(net.Conn)
}

// setAcceptHook 设置接受 TCP 连接后的测试钩子。
func (f *fakeSSHServer) setAcceptHook(hook func(net.Conn)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acceptHook = hook
}

// getAcceptHook 获取当前接受 TCP 连接后的测试钩子。
func (f *fakeSSHServer) getAcceptHook() func(net.Conn) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.acceptHook
}

// setExecHandler 设置接管 exec 请求的回调。
func (f *fakeSSHServer) setExecHandler(handler func(command string) (stdout string, exitCode int, handled bool)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execHandler = handler
}

// getExecHandler 获取当前 exec 请求回调。
func (f *fakeSSHServer) getExecHandler() func(command string) (stdout string, exitCode int, handled bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.execHandler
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

// startFakeSSHServer 启动一个仅接受 root 密码登录的测试 SSH 服务器。
func startFakeSSHServer(t *testing.T, password string) *fakeSSHServer {
	t.Helper()
	return startFakeSSHServerUsers(t, map[string]string{"root": password})
}

// startFakeSSHServerUsers 启动支持多个用户名密码组合的测试 SSH 服务器。
func startFakeSSHServerUsers(t *testing.T, users map[string]string) *fakeSSHServer {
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
			if want, ok := users[meta.User()]; ok && string(pass) == want {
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
			go func(conn net.Conn) {
				if hook := fake.getAcceptHook(); hook != nil {
					hook(conn)
				}
				handleFakeSSHConn(conn, serverConfig, fake)
			}(conn)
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
				case "shell":
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
					go fakeShellLoop(channel, fake)
				case "exec":
					var payload struct {
						Command string
					}
					_ = ssh.Unmarshal(req.Payload, &payload)
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
					if handler := fake.getExecHandler(); handler != nil {
						if stdout, exitCode, handled := handler(payload.Command); handled {
							go func(output string, code int, ch ssh.Channel) {
								defer ch.Close()
								if output != "" {
									_, _ = ch.Write([]byte(output))
								}
								_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{Status: uint32(code)}))
							}(stdout, exitCode, channel)
							continue
						}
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
		Name: "测试服务器",
		Host: host,
		Port: port,
	}, config.ServerAccountInput{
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

// dialTestTerminal 使用指定登录会话发起终端 WebSocket 连接，不等待连接成功消息。
func dialTestTerminal(t *testing.T, httpServer *httptest.Server, projectID, serverID, accountID, sessionID, sessionToken string) *websocket.Conn {
	t.Helper()
	query := url.Values{}
	query.Set("project", projectID)
	query.Set("server", serverID)
	query.Set("account", accountID)
	if sessionToken != "" {
		query.Set("session", sessionToken)
		query.Set("csrf", "csrf-"+sessionToken)
	}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?" + query.Encode()
	header := http.Header{}
	header.Set("Origin", httpServer.URL)
	header.Set("Cookie", sessionCookieName+"="+sessionID)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("连接终端 WebSocket 失败：%v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
	})
	return conn
}

// openTestTerminal 使用指定登录会话建立终端 WebSocket，并等待连接成功消息。
// sessionToken 为空时不注册终端上下文，非空时用于按会话或用户强制关闭测试。
func openTestTerminal(t *testing.T, httpServer *httptest.Server, projectID, serverID, accountID, sessionID, sessionToken string) *websocket.Conn {
	t.Helper()
	conn := dialTestTerminal(t, httpServer, projectID, serverID, accountID, sessionID, sessionToken)
	readWSUntilText(t, conn, "connected", 5*time.Second)
	return conn
}

// assertTerminalClosed 断言终端 WebSocket 在超时时间内被服务端关闭。
func assertTerminalClosed(t *testing.T, conn *websocket.Conn, timeout time.Duration) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatal("终端连接未在预期时间内断开")
		}
		return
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

	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?project=" + url.QueryEscape(project.ID) + "&server=" + url.QueryEscape(server.ID) + "&account=" + url.QueryEscape(server.DefaultAccountID)
	header := http.Header{}
	header.Set("Origin", httpServer.URL)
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
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?project=" + url.QueryEscape(project.ID) + "&server=" + url.QueryEscape(server.ID) + "&account=" + url.QueryEscape(server.DefaultAccountID)
	header := http.Header{}
	header.Set("Origin", httpServer.URL)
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
		Name: "密码错误的服务器",
		Host: host,
		Port: port,
	}, config.ServerAccountInput{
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
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?project=" + url.QueryEscape(project.ID) + "&server=" + url.QueryEscape(server.ID) + "&account=" + url.QueryEscape(server.DefaultAccountID)
	header := http.Header{}
	header.Set("Origin", httpServer.URL)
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

	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/terminal?project=" + url.QueryEscape(project.ID) + "&server=" + url.QueryEscape(server.ID) + "&account=" + url.QueryEscape(server.DefaultAccountID)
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

func TestTerminalWebSocketRequiresCSRFForSession(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	token, err := auth.RandomToken(18)
	if err != nil {
		t.Fatalf("生成终端会话令牌失败：%v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") +
		"/ws/terminal?project=" + url.QueryEscape(project.ID) +
		"&server=" + url.QueryEscape(server.ID) +
		"&account=" + url.QueryEscape(server.DefaultAccountID) +
		"&session=" + url.QueryEscape(token)
	header := http.Header{}
	header.Set("Origin", httpServer.URL)
	header.Set("Cookie", sessionCookieName+"="+session.ID)
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err == nil {
		_ = conn.Close()
		t.Fatal("携带终端会话令牌但缺少 csrf 时不应允许连接")
	}
	if resp == nil || resp.StatusCode != http.StatusBadRequest {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("缺少终端 csrf 应返回 400，实际：%d", code)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "刷新终端页面") {
		t.Fatalf("缺少终端 csrf 应提示刷新终端页面，实际：%s", string(body))
	}
}

func TestTerminalWebSocketRequiresSameOrigin(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") +
		"/ws/terminal?project=" + url.QueryEscape(project.ID) +
		"&server=" + url.QueryEscape(server.ID) + "&account=" + url.QueryEscape(server.DefaultAccountID)

	for name, origin := range map[string]string{
		"空Origin":  "",
		"跨站Origin": "https://evil.example.com",
		"非法Origin": "://bad-origin",
	} {
		t.Run(name, func(t *testing.T) {
			header := http.Header{}
			header.Set("Cookie", sessionCookieName+"="+session.ID)
			if origin != "" {
				header.Set("Origin", origin)
			}
			conn, resp, err := websocket.DefaultDialer.Dial(wsURL, header)
			if err == nil {
				conn.Close()
				t.Fatalf("%s 不应允许连接终端", name)
			}
			if resp == nil || resp.StatusCode != http.StatusForbidden {
				code := 0
				if resp != nil {
					code = resp.StatusCode
				}
				t.Fatalf("%s 应返回 403，实际：%d", name, code)
			}
		})
	}
}

func TestTerminalMultiTabPage(t *testing.T) {
	store, _, project, _ := newTestStore(t, false)
	servers := make([]*config.Server, 0, 13)
	for i := 1; i <= 13; i++ {
		// 前三台保持未分组，其余服务器分到两个分组，用于验证分组导航渲染。
		group := ""
		if i > 3 {
			group = "测试环境"
			if i%2 == 0 {
				group = "生产环境"
			}
		}
		server, err := store.CreateServer(project.ID, config.ServerInput{
			Name:  fmt.Sprintf("节点 %d", i),
			Group: group,
			Host:  fmt.Sprintf("192.0.2.%d", i),
			Port:  22,
		}, config.ServerAccountInput{
			Username: "root",
			AuthType: config.AuthPassword,
			Password: "password",
		})
		if err != nil {
			t.Fatalf("创建第 %d 台服务器失败：%v", i, err)
		}
		servers = append(servers, server)
	}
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
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	get := func(requestPath string) (*http.Response, string) {
		t.Helper()
		req, reqErr := http.NewRequest(http.MethodGet, httpServer.URL+requestPath, nil)
		if reqErr != nil {
			t.Fatalf("创建请求失败：%v", reqErr)
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.ID})
		resp, reqErr := client.Do(req)
		if reqErr != nil {
			t.Fatalf("请求 %s 失败：%v", requestPath, reqErr)
		}
		defer resp.Body.Close()
		data, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			t.Fatalf("读取响应失败：%v", readErr)
		}
		return resp, string(data)
	}
	tokenPattern := regexp.MustCompile(`data-terminal-session="([^"]+)"`)
	csrfPattern := regexp.MustCompile(`data-terminal-csrf="([^"]+)"`)

	// 项目服务器列表提供批量选择与“批量连接”入口。
	resp, body := get("/projects/" + project.ID)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("访问项目页失败：%d", resp.StatusCode)
	}
	for _, want := range []string{
		`id="batch-open-button"`,
		`id="batch-open-form"`,
		`class="server-select"`,
		`id="batch-account-dialog"`,
		`data-max-tabs="12"`,
		"批量连接",
		`id="server-command-bar"`,
		`class="mobile-select-all"`,
		`id="server-select-all-mobile"`,
		`id="mobile-metrics-refresh-button"`,
		`class="mobile-metrics-refresh-button"`,
		`刷新资源`,
		`id="server-selection-count"`,
		`class="server-fab server-fab-add"`,
		`href="/projects/` + project.ID + `/servers/new"`,
		`id="back-to-top-button"`,
		`id="server-group-nav"`,
		`id="server-group-nav-toggle"`,
		`class="server-group-nav-item"`,
		`data-group-target="0"`,
		`data-group-name="未分组"`,
		`aria-label="分组导航"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("项目页缺少批量连接相关元素 %q", want)
		}
	}
	// 已移除的清空选择控件不应再出现在服务器列表页。
	for _, removed := range []string{
		`id="clear-server-selection"`,
		`class="selection-clear-button"`,
		`清空选择`,
	} {
		if strings.Contains(body, removed) {
			t.Fatalf("服务器列表页不应再包含已移除的清空选择控件：%s", removed)
		}
	}

	// 多台服务器与重复目标应去重，并为每个标签生成独立终端会话令牌。
	query := url.Values{"target": {
		servers[0].ID + ":" + servers[0].DefaultAccountID,
		servers[1].ID + ":" + servers[1].DefaultAccountID,
		servers[2].ID + ":" + servers[2].DefaultAccountID,
		servers[0].ID + ":" + servers[0].DefaultAccountID,
	}}
	resp, body = get("/projects/" + project.ID + "/terminals?" + query.Encode())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("访问多标签终端页失败：%d %s", resp.StatusCode, body)
	}
	for _, want := range []string{servers[0].Name, servers[1].Name, servers[2].Name, `data-server-group="未分组"`, "xterm.js", `id="terminal-sync-toggle"`, `id="terminal-tabs"`, `id="terminal-tabs-prev"`, `id="terminal-tabs-next"`, `id="terminal-tab-menu-button"`, `id="terminal-tab-menu-panel"`, `id="terminal-header-collapse"`, `id="terminal-special-keys"`, `data-modifier="ctrl"`, `data-key="tab"`, "全部终端", "同步输入", "文件传输"} {
		if !strings.Contains(body, want) {
			t.Fatalf("多标签终端页缺少 %q", want)
		}
	}
	tokenMatches := tokenPattern.FindAllStringSubmatch(body, -1)
	if len(tokenMatches) != 3 {
		t.Fatalf("去重后应生成 3 个终端令牌，实际 %d 个", len(tokenMatches))
	}
	seenTokens := map[string]bool{}
	for _, match := range tokenMatches {
		if match[1] == "" || seenTokens[match[1]] {
			t.Fatalf("每个标签应生成独立非空令牌：%v", tokenMatches)
		}
		seenTokens[match[1]] = true
	}
	if !strings.Contains(body, `data-csrf="`) {
		t.Fatal("终端页面应保留页面级 data-csrf 供布局表单使用")
	}
	csrfMatches := csrfPattern.FindAllStringSubmatch(body, -1)
	if len(csrfMatches) != 3 {
		t.Fatalf("去重后应生成 3 个终端 CSRF 令牌，实际 %d 个", len(csrfMatches))
	}
	seenCSRF := map[string]bool{}
	for _, match := range csrfMatches {
		if match[1] == "" || seenCSRF[match[1]] {
			t.Fatalf("每个标签应生成独立非空 CSRF 令牌：%v", csrfMatches)
		}
		seenCSRF[match[1]] = true
	}

	// 单服务器终端地址必须指定登录账号。
	resp, body = get("/projects/" + project.ID + "/servers/" + servers[0].ID + "/terminal?account=" + servers[0].DefaultAccountID)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "xterm.js") {
		t.Fatalf("单服务器终端地址应可用：%d %s", resp.StatusCode, body)
	}
	if matches := tokenPattern.FindAllStringSubmatch(body, -1); len(matches) != 1 {
		t.Fatalf("单服务器终端地址应生成 1 个终端令牌，实际 %d 个", len(matches))
	}
	if matches := csrfPattern.FindAllStringSubmatch(body, -1); len(matches) != 1 || matches[0][1] == "" {
		t.Fatalf("单服务器终端地址应生成 1 个非空 CSRF 令牌：%v", matches)
	}
	resp, body = get("/projects/" + project.ID + "/servers/" + servers[0].ID + "/terminal")
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "未选择登录账号") {
		t.Fatalf("缺少登录账号应返回 400 中文提示：%d %s", resp.StatusCode, body)
	}

	// 未选择服务器时返回中文错误提示。
	resp, body = get("/projects/" + project.ID + "/terminals")
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "未选择服务器") {
		t.Fatalf("未选择服务器应返回 400 中文提示：%d %s", resp.StatusCode, body)
	}

	// 超过默认最大 12 台时应被服务端拒绝。
	tooMany := make(url.Values)
	for _, server := range servers {
		tooMany.Add("target", server.ID+":"+server.DefaultAccountID)
	}
	resp, body = get("/projects/" + project.ID + "/terminals?" + tooMany.Encode())
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "终端数量超出限制") || !strings.Contains(body, "最多同时打开 12 台") {
		t.Fatalf("超过最大标签数应返回 400 中文提示：%d %s", resp.StatusCode, body)
	}

	// 不存在或不属于当前项目的服务器应返回 404。
	resp, body = get("/projects/" + project.ID + "/terminals?target=not-exists:missing")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "服务器不存在") {
		t.Fatalf("不存在的服务器应返回 404 中文提示：%d %s", resp.StatusCode, body)
	}
	otherProject, err := store.AddProject("另一个项目", "")
	if err != nil {
		t.Fatalf("创建另一个项目失败：%v", err)
	}
	otherServer, err := store.CreateServer(otherProject.ID, config.ServerInput{
		Name: "其他项目节点", Host: "192.0.2.20", Port: 22,
	}, config.ServerAccountInput{Username: "root", AuthType: config.AuthPassword, Password: "password"})
	if err != nil {
		t.Fatalf("创建其他项目服务器失败：%v", err)
	}
	resp, body = get("/projects/" + otherProject.ID)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("访问全部未分组项目页失败：%d", resp.StatusCode)
	}
	if strings.Contains(body, `id="server-group-nav"`) || strings.Contains(body, `id="server-group-nav-toggle"`) {
		t.Fatalf("全部服务器未分组的项目不应渲染分组导航")
	}
	// 只要存在一个命名分组就应显示分组导航，即使只有单个分组。
	singleGroupProject, err := store.AddProject("单命名分组项目", "")
	if err != nil {
		t.Fatalf("创建单命名分组项目失败：%v", err)
	}
	_, err = store.CreateServer(singleGroupProject.ID, config.ServerInput{
		Name: "唯一分组节点", Group: "唯一分组", Host: "192.0.2.21", Port: 22,
	}, config.ServerAccountInput{Username: "root", AuthType: config.AuthPassword, Password: "password"})
	if err != nil {
		t.Fatalf("创建单命名分组服务器失败：%v", err)
	}
	resp, body = get("/projects/" + singleGroupProject.ID)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("访问单命名分组项目页失败：%d", resp.StatusCode)
	}
	if !strings.Contains(body, `id="server-group-nav"`) || !strings.Contains(body, `id="server-group-nav-toggle"`) ||
		!strings.Contains(body, `data-group-name="唯一分组"`) {
		t.Fatalf("单个命名分组项目应渲染分组导航")
	}
	resp, body = get("/projects/" + project.ID + "/terminals?target=" + url.QueryEscape(otherServer.ID+":"+otherServer.DefaultAccountID))
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "服务器不存在") {
		t.Fatalf("其他项目的服务器不应能在当前项目打开：%d %s", resp.StatusCode, body)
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

	var logs syncLogBuffer
	originalWriter := log.Writer()
	originalFlags := log.Flags()
	log.SetOutput(&logs)
	defer func() {
		log.SetOutput(originalWriter)
		log.SetFlags(originalFlags)
	}()

	resp, err := http.Get(httpServer.URL + "/login")
	if err != nil {
		t.Fatalf("访问登录页失败：%v", err)
	}
	resp.Body.Close()
	waitForLog(t, &logs, "用户 未登录 请求 GET /login 200")

	admin, err := store.Authenticate("admin", "admin1234")
	if err != nil {
		t.Fatalf("登录测试失败：%v", err)
	}
	sess, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	logs.Reset()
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
	waitForLog(t, &logs, "用户 admin 请求 GET /projects 200")
}

func TestAuthenticatedRequestRefreshesSessionCookie(t *testing.T) {
	store, _, _, _ := newTestStore(t, false)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	admin := store.UserByUsername("admin")
	sess, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}

	req, err := http.NewRequest(http.MethodGet, httpServer.URL+"/projects", nil)
	if err != nil {
		t.Fatalf("创建请求失败：%v", err)
	}
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess.ID})
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("访问项目列表失败：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("访问项目列表状态码应为 200，实际 %d", resp.StatusCode)
	}

	// 滑动续期：已认证响应应重新下发会话 Cookie 刷新 MaxAge，且会话 ID 保持不变。
	var refreshed bool
	for _, cookie := range resp.Cookies() {
		if cookie.Name != sessionCookieName {
			continue
		}
		refreshed = true
		if cookie.Value != sess.ID {
			t.Fatalf("刷新后的会话 Cookie 值不应改变，实际 %q", cookie.Value)
		}
		if cookie.MaxAge <= 0 {
			t.Fatalf("刷新后的会话 Cookie MaxAge 应为正数，实际 %d", cookie.MaxAge)
		}
	}
	if !refreshed {
		t.Fatal("已认证响应应重新下发会话 Cookie 以刷新 MaxAge")
	}
}

func TestSessionTouchEndpoint(t *testing.T) {
	store, _, _, _ := newTestStore(t, false)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	admin := store.UserByUsername("admin")
	sess, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 有效会话应返回 200 JSON 并刷新会话 Cookie。
	req, err := http.NewRequest(http.MethodGet, httpServer.URL+"/api/session/touch", nil)
	if err != nil {
		t.Fatalf("创建续期请求失败：%v", err)
	}
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess.ID})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("发送续期请求失败：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("有效会话续期应返回 200，实际 %d：%s", resp.StatusCode, string(body))
	}
	var payload map[string]bool
	if err := json.Unmarshal(body, &payload); err != nil || !payload["ok"] {
		t.Fatalf("续期响应应为 {\"ok\":true}，实际：%s", string(body))
	}
	refreshed := false
	for _, cookie := range resp.Cookies() {
		if cookie.Name != sessionCookieName {
			continue
		}
		refreshed = true
		if cookie.Value != sess.ID || cookie.MaxAge <= 0 {
			t.Fatalf("续期后的会话 Cookie 不正确：Value=%q MaxAge=%d", cookie.Value, cookie.MaxAge)
		}
	}
	if !refreshed {
		t.Fatal("有效会话续期应刷新登录会话 Cookie")
	}

	// 无 Cookie 或已撤销会话应返回 401 JSON，而不是页面重定向。
	for _, tc := range []struct {
		name   string
		cookie string
		revoke bool
	}{
		{name: "缺少 Cookie"},
		{name: "已撤销会话", cookie: sess.ID, revoke: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.revoke {
				webServer.sessions.Revoke(sess.ID)
			}
			req, err := http.NewRequest(http.MethodGet, httpServer.URL+"/api/session/touch", nil)
			if err != nil {
				t.Fatalf("创建续期请求失败：%v", err)
			}
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tc.cookie})
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("发送续期请求失败：%v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("无效会话续期应返回 401，实际 %d：%s", resp.StatusCode, string(body))
			}
			if strings.Contains(resp.Header.Get("Location"), "/login") {
				t.Fatalf("无效会话续期不应重定向登录页，实际 Location：%q", resp.Header.Get("Location"))
			}
			var errorPayload map[string]string
			if err := json.Unmarshal(body, &errorPayload); err != nil {
				t.Fatalf("无效会话续期应返回 JSON：%v，内容：%s", err, string(body))
			}
			if errorPayload["error"] != "未登录或会话已过期，请重新登录。" || errorPayload["code"] != "unauthorized" {
				t.Fatalf("无效会话续期错误响应不正确：%s", string(body))
			}
		})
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

func TestProjectAccessControlWeb(t *testing.T) {
	store, _, projectA, serverA := newTestStore(t, true)
	projectB, err := store.AddProject("未授权项目", "普通成员不应看到该项目")
	if err != nil {
		t.Fatalf("创建项目 B 失败：%v", err)
	}
	serverB, err := store.CreateServer(projectB.ID, config.ServerInput{
		Name: "B 节点",
		Host: "127.0.0.1",
		Port: 22,
	}, config.ServerAccountInput{
		Username: "root",
		AuthType: config.AuthPassword,
		Password: "password-b",
	})
	if err != nil {
		t.Fatalf("创建项目 B 的服务器失败：%v", err)
	}
	member, err := store.AddUser("member", "member1234", config.RoleMember)
	if err != nil {
		t.Fatalf("添加成员失败：%v", err)
	}
	otherMember, err := store.AddUser("other", "member1234", config.RoleMember)
	if err != nil {
		t.Fatalf("添加另一名成员失败：%v", err)
	}
	if err := store.UpdateProjectWithAccess(projectA.ID, projectA.Name, projectA.Description, []string{member.ID}); err != nil {
		t.Fatalf("为成员授予项目 A 访问权限失败：%v", err)
	}

	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	admin := store.UserByUsername("admin")
	adminSess, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建管理员会话失败：%v", err)
	}
	memberSess, err := webServer.sessions.Create(member.ID)
	if err != nil {
		t.Fatalf("创建成员会话失败：%v", err)
	}
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	do := func(sessionID, method, requestPath string, form url.Values) (*http.Response, []byte) {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, reqErr := http.NewRequest(method, httpServer.URL+requestPath, body)
		if reqErr != nil {
			t.Fatalf("创建请求 %s %s 失败：%v", method, requestPath, reqErr)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if sessionID != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionID})
		}
		resp, reqErr := client.Do(req)
		if reqErr != nil {
			t.Fatalf("发送请求 %s %s 失败：%v", method, requestPath, reqErr)
		}
		defer resp.Body.Close()
		data, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			t.Fatalf("读取响应 %s %s 失败：%v", method, requestPath, readErr)
		}
		return resp, data
	}

	// 项目列表按权限过滤：管理员看到全部项目，普通成员只看到被授权的项目。
	resp, body := do(adminSess.ID, http.MethodGet, "/projects", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(projectA.Name)) || !bytes.Contains(body, []byte(projectB.Name)) {
		t.Fatalf("管理员项目列表应展示全部项目：状态 %d", resp.StatusCode)
	}
	resp, body = do(memberSess.ID, http.MethodGet, "/projects", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(projectA.Name)) || bytes.Contains(body, []byte(projectB.Name)) {
		t.Fatalf("普通成员项目列表应只展示已授权项目：状态 %d，内容：%s", resp.StatusCode, string(body))
	}

	// 管理员可在项目表单中看到普通成员选项并配置授权。
	resp, body = do(adminSess.ID, http.MethodGet, "/projects/"+projectA.ID+"/edit", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("管理员访问项目编辑页失败：%d", resp.StatusCode)
	}
	if !strings.Contains(string(body), `name="allowed_users" value="`+member.ID+`" checked`) {
		t.Fatalf("项目编辑页应回填已授权成员：%s", string(body))
	}
	if !strings.Contains(string(body), `name="allowed_users" value="`+otherMember.ID+`"`) {
		t.Fatalf("项目编辑页应展示未授权的普通成员：%s", string(body))
	}

	// 普通成员可以访问已授权项目及其服务器配置页面。
	for _, check := range []struct {
		path string
		want string
	}{
		{"/projects/" + projectA.ID, serverA.Name},
		{"/projects/" + projectA.ID + "/servers/new", "新增服务器"},
		{"/projects/" + projectA.ID + "/servers/" + serverA.ID + "/edit", "编辑服务器"},
		{"/projects/" + projectA.ID + "/servers/" + serverA.ID + "/terminal?account=" + serverA.DefaultAccountID, "xterm.js"},
		{"/projects/" + projectA.ID + "/terminals?target=" + url.QueryEscape(serverA.ID+":"+serverA.DefaultAccountID), "xterm.js"},
	} {
		resp, body = do(memberSess.ID, http.MethodGet, check.path, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), check.want) {
			t.Fatalf("普通成员访问已授权页面 %s 应成功：状态 %d", check.path, resp.StatusCode)
		}
	}

	// 普通成员访问未授权项目的页面与服务器操作均应被拒绝。
	for _, check := range []struct {
		method string
		path   string
		form   url.Values
	}{
		{http.MethodGet, "/projects/" + projectB.ID, nil},
		{http.MethodGet, "/projects/" + projectB.ID + "/servers/new", nil},
		{http.MethodGet, "/projects/" + projectB.ID + "/servers/" + serverB.ID + "/edit", nil},
		{http.MethodGet, "/projects/" + projectB.ID + "/servers/" + serverB.ID + "/terminal?account=" + serverB.DefaultAccountID, nil},
		{http.MethodGet, "/projects/" + projectB.ID + "/terminals?target=" + url.QueryEscape(serverB.ID+":"+serverB.DefaultAccountID), nil},
		{http.MethodGet, "/projects/" + projectB.ID + "/edit", nil},
		{http.MethodPost, "/projects/" + projectB.ID + "/servers", url.Values{
			"_csrf": {memberSess.CSRF}, "name": {"越权新增"}, "host": {"127.0.0.1"}, "port": {"22"},
			"username": {"root"}, "auth_type": {"password"}, "password": {"password"},
		}},
		{http.MethodPost, "/projects/" + projectB.ID + "/servers/" + serverB.ID, url.Values{
			"_csrf": {memberSess.CSRF}, "name": {"越权修改"}, "host": {"127.0.0.1"}, "port": {"22"},
			"default_account_id": {serverB.DefaultAccountID},
		}},
		{http.MethodPost, "/projects/" + projectB.ID + "/servers/" + serverB.ID + "/delete", url.Values{"_csrf": {memberSess.CSRF}}},
		{http.MethodPost, "/projects/" + projectB.ID + "/servers/" + serverB.ID + "/reset-hostkey", url.Values{"_csrf": {memberSess.CSRF}}},
	} {
		resp, body = do(memberSess.ID, check.method, check.path, check.form)
		if resp.StatusCode != http.StatusForbidden || !bytes.Contains(body, []byte("无权")) {
			t.Fatalf("普通成员越权请求 %s %s 应返回 403 中文提示，实际：%d %s", check.method, check.path, resp.StatusCode, string(body))
		}
	}
	serversB, err := store.ListServers(projectB.ID)
	if err != nil || len(serversB) != 1 || serversB[0].ID != serverB.ID || serversB[0].Name != serverB.Name {
		t.Fatalf("越权操作不应修改未授权项目的服务器：%+v，错误：%v", serversB, err)
	}

	// 未授权项目的终端 WebSocket 应直接拒绝。
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") +
		"/ws/terminal?project=" + url.QueryEscape(projectB.ID) +
		"&server=" + url.QueryEscape(serverB.ID) + "&account=" + url.QueryEscape(serverB.DefaultAccountID)
	header := http.Header{}
	header.Set("Origin", httpServer.URL)
	header.Set("Cookie", sessionCookieName+"="+memberSess.ID)
	deniedConn, deniedResp, deniedErr := websocket.DefaultDialer.Dial(wsURL, header)
	if deniedErr == nil {
		_ = deniedConn.Close()
		t.Fatal("普通成员不应能连接未授权项目的终端")
	}
	if deniedResp == nil || deniedResp.StatusCode != http.StatusForbidden {
		code := 0
		if deniedResp != nil {
			code = deniedResp.StatusCode
		}
		t.Fatalf("未授权终端连接应返回 403，实际：%d，错误：%v", code, deniedErr)
	}

	// 已授权成员可以连接终端；撤销授权后，已有终端与文件接口都应立即失效。
	_, pageBody := do(memberSess.ID, http.MethodGet, "/projects/"+projectA.ID+"/servers/"+serverA.ID+"/terminal?account="+serverA.DefaultAccountID, nil)
	tokenMatch := regexp.MustCompile(`data-terminal-session="([^"]+)"`).FindSubmatch(pageBody)
	if len(tokenMatch) < 2 {
		t.Fatalf("终端页面缺少会话令牌：%s", string(pageBody))
	}
	terminalToken := string(tokenMatch[1])
	csrfMatch := regexp.MustCompile(`data-terminal-csrf="([^"]+)"`).FindSubmatch(pageBody)
	if len(csrfMatch) < 2 {
		t.Fatalf("终端页面缺少校验令牌：%s", string(pageBody))
	}
	terminalCSRF := string(csrfMatch[1])
	wsURL = "ws" + strings.TrimPrefix(httpServer.URL, "http") +
		"/ws/terminal?project=" + url.QueryEscape(projectA.ID) +
		"&server=" + url.QueryEscape(serverA.ID) + "&account=" + url.QueryEscape(serverA.DefaultAccountID) +
		"&session=" + url.QueryEscape(terminalToken) +
		"&csrf=" + url.QueryEscape(terminalCSRF)
	wsConn, wsResp, wsErr := websocket.DefaultDialer.Dial(wsURL, header)
	if wsErr != nil {
		status := 0
		if wsResp != nil {
			status = wsResp.StatusCode
		}
		t.Fatalf("已授权成员连接终端失败（HTTP %d）：%v", status, wsErr)
	}
	defer wsConn.Close()
	readWSUntilText(t, wsConn, "connected", 5*time.Second)

	// 管理员通过项目编辑页面取消该成员授权。
	resp, body = do(adminSess.ID, http.MethodPost, "/projects/"+projectA.ID, url.Values{
		"_csrf":       {adminSess.CSRF},
		"name":        {projectA.Name},
		"description": {projectA.Description},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("管理员取消项目授权失败：%d %s", resp.StatusCode, string(body))
	}

	// 撤销后项目列表隐藏该项目，页面拒绝访问。
	resp, body = do(memberSess.ID, http.MethodGet, "/projects", nil)
	if resp.StatusCode != http.StatusOK || bytes.Contains(body, []byte(projectA.Name)) || bytes.Contains(body, []byte(projectB.Name)) {
		t.Fatalf("撤销授权后项目列表不应再展示该项目：状态 %d，内容：%s", resp.StatusCode, string(body))
	}
	resp, body = do(memberSess.ID, http.MethodGet, "/projects/"+projectA.ID, nil)
	if resp.StatusCode != http.StatusForbidden || !bytes.Contains(body, []byte("无权访问项目")) {
		t.Fatalf("撤销授权后访问项目应返回 403：%d", resp.StatusCode)
	}

	// 已有终端的文件接口立即被拒绝。
	fileURL := "/api/projects/" + projectA.ID + "/servers/" + serverA.ID + "/files/cwd?session=" + url.QueryEscape(terminalToken)
	resp, body = do(memberSess.ID, http.MethodGet, fileURL, nil)
	if resp.StatusCode != http.StatusForbidden || !bytes.Contains(body, []byte(`"forbidden"`)) || !bytes.Contains(body, []byte("没有权限访问该项目")) {
		t.Fatalf("撤销授权后文件接口应返回 403：%d %s", resp.StatusCode, string(body))
	}

	// 已有终端继续发送输入会被拒绝并断开。
	if err := wsConn.WriteJSON(map[string]any{"type": "input", "data": "echo after-revoke\r"}); err != nil {
		t.Fatalf("向已有终端发送输入失败：%v", err)
	}
	_ = wsConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	revokedNotice := false
	for {
		messageType, data, readErr := wsConn.ReadMessage()
		if readErr != nil {
			break
		}
		if messageType == websocket.TextMessage && strings.Contains(string(data), "项目访问权限已被撤销") {
			revokedNotice = true
			break
		}
	}
	if !revokedNotice {
		t.Fatal("撤销授权后已有终端应收到权限撤销提示并断开")
	}

	// 管理员仍可访问所有项目（包括刚取消授权的项目）。
	resp, body = do(adminSess.ID, http.MethodGet, "/projects/"+projectA.ID, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(serverA.Name)) {
		t.Fatalf("管理员应始终可以访问项目：%d", resp.StatusCode)
	}

	// 管理员可以通过项目创建表单一次授权多名普通成员。
	resp, body = do(adminSess.ID, http.MethodPost, "/projects", url.Values{
		"_csrf":         {adminSess.CSRF},
		"name":          {"管理员授权项目"},
		"description":   {"通过表单授权"},
		"allowed_users": {member.ID, otherMember.ID, member.ID},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("管理员创建带授权项目失败：%d %s", resp.StatusCode, string(body))
	}
	var createdProject *config.Project
	for _, project := range store.ListProjects() {
		if project.Name == "管理员授权项目" {
			createdProject = project
			break
		}
	}
	if createdProject == nil {
		t.Fatal("创建的项目未持久化")
	}
	if got := createdProject.AllowedUsers; len(got) != 2 || got[0] != member.ID || got[1] != otherMember.ID {
		t.Fatalf("通过表单配置的项目授权不正确：%+v", got)
	}

	// 提交无效成员 ID 时应返回中文校验错误。
	resp, body = do(adminSess.ID, http.MethodPost, "/projects", url.Values{
		"_csrf":         {adminSess.CSRF},
		"name":          {"无效授权项目"},
		"description":   {""},
		"allowed_users": {"not-a-user"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !bytes.Contains(body, []byte("允许访问的用户不存在或不是普通成员")) {
		t.Fatalf("无效授权用户应返回 422 中文提示：%d %s", resp.StatusCode, string(body))
	}
}

func TestGroupServersUngroupedLast(t *testing.T) {
	groups := groupServers([]*config.Server{
		{Name: "未分组节点", Group: ""},
		{Name: "显式未分组", Group: " 未分组 "},
		{Name: "B 节点", Group: "B"},
		{Name: "A 节点", Group: "a"},
	})
	if len(groups) != 3 {
		t.Fatalf("应归类为 3 个分组，实际：%+v", groups)
	}
	var names []string
	for _, group := range groups {
		names = append(names, group.Name)
	}
	if got := strings.Join(names, "|"); got != "a|B|未分组" {
		t.Fatalf("分组排序不正确，实际：%s", got)
	}
	if len(groups[0].Servers) != 1 || groups[0].Servers[0].Name != "A 节点" {
		t.Fatalf("分组 a 内的服务器不正确：%+v", groups[0].Servers)
	}
	if len(groups[1].Servers) != 1 || groups[1].Servers[0].Name != "B 节点" {
		t.Fatalf("分组 B 内的服务器不正确：%+v", groups[1].Servers)
	}
	if len(groups[2].Servers) != 2 || groups[2].Servers[0].Name != "未分组节点" || groups[2].Servers[1].Name != "显式未分组" {
		t.Fatalf("未分组应合并空分组与显式“未分组”并保持顺序：%+v", groups[2].Servers)
	}
	if !hasNamedServerGroups(groups) {
		t.Fatalf("包含命名分组时应判定存在命名分组")
	}
	if hasNamedServerGroups(groups[2:]) {
		t.Fatalf("只有未分组时不应判定存在命名分组")
	}
}

func TestServerGroupingDisplayAndForm(t *testing.T) {
	store, _, project, _ := newTestStore(t, false)
	for _, input := range []config.ServerInput{
		{Name: "Gamma Web", Group: "生产环境", Host: "192.0.2.11", Port: 22},
		{Name: "Core DB", Group: "数据库", Host: "192.0.2.12", Port: 22},
		{Name: "Alpha Web", Group: "生产环境", Host: "192.0.2.13", Port: 22},
		{Name: "Standalone", Group: "", Host: "192.0.2.14", Port: 22},
	} {
		if _, err := store.CreateServer(project.ID, input, config.ServerAccountInput{
			Username: "root", AuthType: config.AuthPassword, Password: "password",
		}); err != nil {
			t.Fatalf("创建测试服务器 %s 失败：%v", input.Name, err)
		}
	}

	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	admin := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建管理员会话失败：%v", err)
	}
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	do := func(method, requestPath string, form url.Values) (*http.Response, string) {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, reqErr := http.NewRequest(method, httpServer.URL+requestPath, body)
		if reqErr != nil {
			t.Fatalf("创建请求 %s %s 失败：%v", method, requestPath, reqErr)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.ID})
		resp, reqErr := client.Do(req)
		if reqErr != nil {
			t.Fatalf("发送请求 %s %s 失败：%v", method, requestPath, reqErr)
		}
		defer resp.Body.Close()
		data, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			t.Fatalf("读取响应 %s %s 失败：%v", method, requestPath, readErr)
		}
		return resp, string(data)
	}

	// 项目服务器列表按分组归类展示：分组按名称排序，未分组始终在最后。
	resp, body := do(http.MethodGet, "/projects/"+project.ID, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("访问项目服务器列表失败：状态 %d", resp.StatusCode)
	}
	csrf := extractCSRF(t, []byte(body))
	groupPattern := regexp.MustCompile(`(?s)<tbody class="server-group" data-group="([^"]+)">(.*?)</tbody>`)
	matches := groupPattern.FindAllStringSubmatch(body, -1)
	var groupNames []string
	groupBodies := make(map[string]string, len(matches))
	for _, match := range matches {
		groupNames = append(groupNames, match[1])
		groupBodies[match[1]] = match[2]
	}
	if got := strings.Join(groupNames, "|"); got != "数据库|生产环境|未分组" {
		t.Fatalf("服务器分组展示顺序不正确，实际：%s，页面内容：%s", got, body)
	}
	production := groupBodies["生产环境"]
	if !strings.Contains(production, "Alpha Web") || !strings.Contains(production, "Gamma Web") || !strings.Contains(production, "2 台服务器") {
		t.Fatalf("生产环境分组内容不正确：%s", production)
	}
	if strings.Contains(production, "Core DB") || strings.Contains(production, "Standalone") {
		t.Fatalf("生产环境分组不应包含其他分组的服务器：%s", production)
	}
	if !strings.Contains(production, `data-search="Alpha Web 生产环境`) {
		t.Fatalf("服务器搜索数据应包含分组名称：%s", production)
	}
	if !strings.Contains(production, `class="server-group-select"`) {
		t.Fatalf("分组标题应提供全选分组内服务器的复选框：%s", production)
	}
	if !strings.Contains(production, `class="server-group-pill"`) || !strings.Contains(production, `title="2 台服务器">2</span>`) {
		t.Fatalf("分组标题应使用紧凑胶囊并内置数量胶囊：%s", production)
	}
	database := groupBodies["数据库"]
	if !strings.Contains(database, "Core DB") || !strings.Contains(database, "1 台服务器") || strings.Contains(database, "Alpha Web") {
		t.Fatalf("数据库分组内容不正确：%s", database)
	}
	ungrouped := groupBodies["未分组"]
	if !strings.Contains(ungrouped, "Standalone") || !strings.Contains(ungrouped, "未分组") {
		t.Fatalf("未分组内容不正确：%s", ungrouped)
	}
	if !strings.Contains(ungrouped, `class="server-group-pill is-muted"`) {
		t.Fatalf("未分组标题应使用中性灰胶囊：%s", ungrouped)
	}

	// 新增服务器表单支持填写分组，保存时去除首尾空白并在编辑页面回填。
	resp, body = do(http.MethodGet, "/projects/"+project.ID+"/servers/new", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `name="group"`) {
		t.Fatalf("新增服务器页面应包含分组输入框：状态 %d", resp.StatusCode)
	}
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/servers", url.Values{
		"_csrf":       {csrf},
		"name":        {"容器节点"},
		"group":       {" 容器平台 "},
		"host":        {"192.0.2.50"},
		"port":        {"22"},
		"username":    {"root"},
		"auth_type":   {"password"},
		"password":    {"secret-password"},
		"description": {"容器服务"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("新增带分组的服务器应成功：状态 %d，响应：%s", resp.StatusCode, body)
	}
	var container *config.Server
	servers, err := store.ListServers(project.ID)
	if err != nil {
		t.Fatalf("读取服务器列表失败：%v", err)
	}
	for _, server := range servers {
		if server.Name == "容器节点" {
			container = server
		}
	}
	if container == nil || container.Group != "容器平台" {
		t.Fatalf("新增服务器的分组未正确保存：%+v", container)
	}
	resp, body = do(http.MethodGet, "/projects/"+project.ID+"/servers/"+container.ID+"/edit", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `id="server-group" name="group" value="容器平台"`) {
		t.Fatalf("编辑页面应回填服务器分组：状态 %d", resp.StatusCode)
	}

	// 修改分组后，服务器移动到新的分组，原分组不再显示。
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/servers/"+container.ID, url.Values{
		"_csrf":              {csrf},
		"name":               {"容器节点"},
		"group":              {" 数据库 "},
		"host":               {"192.0.2.50"},
		"port":               {"22"},
		"description":        {"容器服务"},
		"default_account_id": {container.DefaultAccountID},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("修改服务器分组应成功：状态 %d，响应：%s", resp.StatusCode, body)
	}
	updated, err := store.GetServer(project.ID, container.ID)
	if err != nil || updated.Group != "数据库" || updated.DefaultAccount() == nil || updated.DefaultAccount().Password != "secret-password" {
		t.Fatalf("服务器分组修改结果不正确：%+v，错误：%v", updated, err)
	}
	_, body = do(http.MethodGet, "/projects/"+project.ID, nil)
	if strings.Contains(body, `data-group="容器平台"`) {
		t.Fatalf("原分组为空后不应继续显示：%s", body)
	}
	matches = groupPattern.FindAllStringSubmatch(body, -1)
	groupBodies = make(map[string]string, len(matches))
	for _, match := range matches {
		groupBodies[match[1]] = match[2]
	}
	if databaseBody := groupBodies["数据库"]; !strings.Contains(databaseBody, "Core DB") || !strings.Contains(databaseBody, "容器节点") || !strings.Contains(databaseBody, "2 台服务器") {
		t.Fatalf("移动后的服务器应归入数据库分组：%s", databaseBody)
	}

	// 超长分组名称应返回中文校验错误并保留表单输入。
	longGroup := strings.Repeat("组", 65)
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/servers", url.Values{
		"_csrf":     {csrf},
		"name":      {"超长分组节点"},
		"group":     {longGroup},
		"host":      {"192.0.2.51"},
		"port":      {"22"},
		"username":  {"root"},
		"auth_type": {"password"},
		"password":  {"secret-password"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "分组名称不能超过 64 个字符") || !strings.Contains(body, `value="`+longGroup+`"`) {
		t.Fatalf("超长分组应返回 422 校验错误并回填输入：状态 %d，响应：%s", resp.StatusCode, body)
	}
	servers, err = store.ListServers(project.ID)
	if err != nil || len(servers) != 5 {
		t.Fatalf("校验失败的创建不应写入配置：数量 %d，错误：%v", len(servers), err)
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

	// 未初始化时应生成非空初始化令牌。
	if webServer.SetupToken() == "" {
		t.Fatal("未初始化时应生成初始化令牌")
	}

	// 首次初始化：缺少或错误的初始化令牌应被拒绝，且系统保持未初始化。
	_, body := get("/setup")
	if strings.Contains(body, webServer.SetupToken()) {
		t.Fatal("初始化页面不应包含初始化令牌本身")
	}
	csrf := extractCSRF(t, []byte(body))
	resp = post("/setup", url.Values{
		"_csrf":            {csrf},
		"project_name":     {"生产项目"},
		"description":      {"自动化测试项目"},
		"username":         {"admin"},
		"password":         {"admin1234"},
		"password_confirm": {"admin1234"},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("缺少初始化令牌应返回 403，实际：%d", resp.StatusCode)
	}
	if store.Initialized() {
		t.Fatal("缺少初始化令牌不应完成初始化")
	}
	resp = post("/setup", url.Values{
		"_csrf":            {csrf},
		"setup_token":      {"错误的令牌"},
		"project_name":     {"生产项目"},
		"description":      {"自动化测试项目"},
		"username":         {"admin"},
		"password":         {"admin1234"},
		"password_confirm": {"admin1234"},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("错误的初始化令牌应返回 403，实际：%d", resp.StatusCode)
	}
	if store.Initialized() {
		t.Fatal("错误的初始化令牌不应完成初始化")
	}
	// 正确令牌可完成初始化。
	resp = post("/setup", url.Values{
		"_csrf":            {csrf},
		"setup_token":      {webServer.SetupToken()},
		"project_name":     {"生产项目"},
		"description":      {"自动化测试项目"},
		"username":         {"admin"},
		"password":         {"admin1234"},
		"password_confirm": {"admin1234"},
	})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Fatalf("初始化应成功并跳转登录页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if webServer.SetupToken() != "" {
		t.Fatal("初始化完成后初始化令牌应失效")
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
		t.Fatalf("登录应成功并跳转统一入口，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	project := store.ListProjects()[0]
	projectID := project.ID

	// 只有一个可访问项目时，首页直接进入服务器列表。
	resp, _ = get("/")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/projects/"+projectID {
		t.Fatalf("单项目首页应跳转服务器列表，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// 项目列表页保留项目管理入口，顶部只保留品牌与账号下拉菜单。
	resp, body = get("/projects")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "项目管理") || !strings.Contains(body, "生产项目") || !strings.Contains(body, "新增项目") {
		t.Fatalf("项目列表页显示不正确：状态 %d", resp.StatusCode)
	}
	for _, want := range []string{
		`class="list-command-bar project-command-bar" id="project-command-bar"`,
		`id="project-search"`,
		`class="list-count-pill" id="project-count"`,
		`class="list-command-actions project-command-actions"`,
		`class="fab-stack"`,
		`class="fab-add-wrap" data-project-add`,
		`class="fab fab-add" id="project-add-button"`,
		`id="project-add-menu"`,
		`data-open-dialog="project-import-dialog"`,
		`href="/projects/new"`,
		`class="fab fab-top" id="back-to-top-button"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("项目列表页缺少列表命令栏或悬浮操作元素 %q", want)
		}
	}
	if strings.Contains(body, `class="page-actions"`) {
		t.Fatal("项目列表页不应在标题区显示操作按钮")
	}
	commandBarStart := strings.Index(body, `id="project-command-bar"`)
	if commandBarStart < 0 {
		t.Fatal("项目列表页缺少命令栏")
	}
	commandBarEnd := strings.Index(body[commandBarStart:], `id="project-groups"`)
	if commandBarEnd < 0 {
		t.Fatal("项目列表页缺少项目分组区域")
	}
	commandBar := body[commandBarStart : commandBarStart+commandBarEnd]
	if strings.Contains(commandBar, `data-open-dialog="project-import-dialog"`) ||
		strings.Contains(commandBar, `href="/projects/new"`) {
		t.Fatal("项目命令栏不应再直接放置导入与新增项目按钮")
	}
	if !strings.Contains(body, `class="brand" href="/"`) {
		t.Fatal("点击左上角品牌应返回服务器列表或项目列表")
	}
	if strings.Contains(body, `class="main-nav"`) || strings.Contains(body, `class="project-chip"`) {
		t.Fatal("顶部导航栏不应再显示项目名称、项目、服务器与成员管理菜单")
	}
	if !strings.Contains(body, `id="user-menu-button"`) || !strings.Contains(body, "修改密码") || !strings.Contains(body, `href="/projects" role="menuitem">项目管理</a>`) || !strings.Contains(body, "用户管理") {
		t.Fatal("管理员账号下拉菜单应包含修改密码、项目管理与用户管理入口")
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
		{"/projects/" + projectID + "/servers/" + serverID + "/terminal?account=" + projectServers[0].DefaultAccountID, "xterm.js"},
		{"/projects/" + projectID + "/edit", "编辑项目"},
	} {
		resp, body = get(page.path)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, page.want) {
			t.Fatalf("访问 %s 失败：状态 %d，期望包含 %q", page.path, resp.StatusCode, page.want)
		}
	}

	// 修改服务器配置（密码留空表示保持原值）
	resp = post("/projects/"+projectID+"/servers/"+serverID, url.Values{
		"_csrf":              {csrf},
		"name":               {"生产节点（已更新）"},
		"host":               {"192.0.2.10"},
		"port":               {"2223"},
		"default_account_id": {projectServers[0].DefaultAccountID},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("修改服务器应成功，实际：%d", resp.StatusCode)
	}
	updated, err := store.GetServer(projectID, serverID)
	if err != nil {
		t.Fatalf("读取修改后的服务器失败：%v", err)
	}
	if updated.Name != "生产节点（已更新）" || updated.Port != 2223 || updated.DefaultAccount() == nil || updated.DefaultAccount().Password != "server-password" {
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
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/projects?msg=") {
		t.Fatalf("新增项目应成功并返回项目管理页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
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
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/projects?msg=") {
		t.Fatalf("修改项目应成功并返回项目管理页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got, err := store.GetProject(second.ID); err != nil || got.Name != "测试项目二（新）" || got.Description != "更新描述" {
		t.Fatalf("项目修改结果不正确：%+v，错误：%v", got, err)
	}

	// 删除项目会一并删除该项目下的服务器，但不影响其他项目
	if _, err := store.CreateServer(second.ID, config.ServerInput{
		Name: "临时服务器",
		Host: "192.0.2.20",
		Port: 22,
	}, config.ServerAccountInput{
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
	for _, want := range []string{
		`class="card add-user-card"`,
		`class="list-command-bar" id="user-command-bar"`,
		`id="user-search"`,
		`class="list-count-pill" id="user-count"`,
		`class="card table-card users-table-card"`,
		`id="users-table"`,
		`id="user-empty-search"`,
		`class="fab-stack"`,
		`class="fab fab-top" id="back-to-top-button"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("用户管理页缺少成员搜索、吸顶表头或回到顶部元素 %q", want)
		}
	}
	if strings.Contains(body, `fab-add`) {
		t.Fatal("用户管理页不应显示右下角新增按钮")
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

	// 添加成员时留空初始密码，应使用“用户名 + 6636”作为默认密码。
	resp = post("/users", url.Values{
		"_csrf":    {usersCSRF},
		"username": {"defaultpass"},
		"password": {""},
		"role":     {"member"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("留空初始密码添加成员应成功，实际：%d", resp.StatusCode)
	}
	defaultMember := store.UserByUsername("defaultpass")
	if defaultMember == nil {
		t.Fatal("留空初始密码新增的成员应已持久化")
	}
	if _, err := store.Authenticate("defaultpass", "defaultpass6636"); err != nil {
		t.Fatalf("新增成员应可使用默认密码登录：%v", err)
	}

	// 用户名过长导致默认密码超过 72 字节时，应提示手动输入密码。
	_, body = postBody("/users", url.Values{
		"_csrf":    {usersCSRF},
		"username": {strings.Repeat("测", 25)},
		"password": {""},
		"role":     {"member"},
	})
	if !strings.Contains(body, "默认密码超过 72 字节") {
		t.Fatalf("默认密码超长应给出中文提示：%s", body)
	}

	// 用户列表行提供“编辑”与“删除”操作，当前登录账号不显示删除按钮。
	_, body = get("/users")
	if !strings.Contains(body, `href="/users/`+member.ID+`">编辑</a>`) {
		t.Fatal("用户列表行应提供“编辑”入口")
	}
	if !strings.Contains(body, `action="/users/`+member.ID+`/delete"`) || !strings.Contains(body, `data-confirm-title="删除用户"`) {
		t.Fatal("其他成员行应提供带确认弹窗的删除表单")
	}
	if strings.Contains(body, `action="/users/`+store.UserByUsername("admin").ID+`/delete"`) {
		t.Fatal("当前登录账号所在行不应显示删除按钮")
	}

	// 管理员在项目编辑页面为该成员授予项目访问权限。
	resp, body = get("/projects/" + projectID + "/edit")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `name="allowed_users" value="`+member.ID+`"`) {
		t.Fatalf("项目编辑页面应显示成员访问授权选项：状态 %d", resp.StatusCode)
	}
	resp = post("/projects/"+projectID, url.Values{
		"_csrf":         {csrf},
		"name":          {"生产项目（新）"},
		"description":   {"更新描述"},
		"allowed_users": {member.ID},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("保存项目访问授权应成功，实际：%d", resp.StatusCode)
	}
	resp, body = get("/projects/" + projectID + "/edit")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `name="allowed_users" value="`+member.ID+`" checked`) {
		t.Fatalf("已授权成员应在项目编辑页面回填勾选：状态 %d", resp.StatusCode)
	}

	// 普通成员可以浏览被授权的项目并维护服务器，但不能管理项目或成员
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

	// 重置密码时只填写其中一个密码应提示不一致；两者均留空时使用“用户名 + 6636”。
	resp, body = postBody("/users/"+member.ID+"/password", url.Values{
		"_csrf":            {usersCSRF},
		"password":         {""},
		"password_confirm": {"only-one"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "两次输入的密码不一致") {
		t.Fatalf("只填写一个重置密码字段应返回 422，实际：%d %s", resp.StatusCode, body)
	}
	resp = post("/users/"+member.ID+"/password", url.Values{
		"_csrf":            {usersCSRF},
		"password":         {""},
		"password_confirm": {""},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("留空重置密码应成功，实际：%d", resp.StatusCode)
	}
	if _, err := store.Authenticate("member", "member6636"); err != nil {
		t.Fatalf("重置后目标用户应可使用默认密码登录：%v", err)
	}
	if _, err := store.Authenticate("member", "member1234"); err == nil {
		t.Fatal("重置后旧密码应失效")
	}

	// 列表行删除按钮可删除其他成员。
	resp = post("/users/"+defaultMember.ID+"/delete", url.Values{"_csrf": {usersCSRF}})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/users") {
		t.Fatalf("删除成员应成功，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if store.UserByID(defaultMember.ID) != nil {
		t.Fatal("删除成员后不应再存在")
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
	if resp.StatusCode != http.StatusSeeOther ||
		!strings.HasPrefix(resp.Header.Get("Location"), "/login?msg=") ||
		!strings.Contains(resp.Header.Get("Location"), url.QueryEscape("密码已修改，请重新登录")) {
		t.Fatalf("修改密码应成功并跳转登录页提示重新登录，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// 修改密码后当前会话也被销毁，需要重新登录。
	resp, _ = get("/")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("修改密码后访问首页应跳转登录页，实际：%d", resp.StatusCode)
	}

	// 修改密码后旧密码失效、新密码可登录
	_, body = get("/login")
	newLoginCSRF := extractCSRF(t, []byte(body))
	resp = post("/login", url.Values{"_csrf": {newLoginCSRF}, "username": {"admin"}, "password": {"admin1234"}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("旧密码应无法登录，实际：%d", resp.StatusCode)
	}
	resp = post("/login", url.Values{"_csrf": {newLoginCSRF}, "username": {"admin"}, "password": {"newpass1"}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("新密码应登录成功并跳转统一入口，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestHomeLandingBehavior(t *testing.T) {
	store, _, projectA, _ := newTestStore(t, false)
	admin := store.UserByUsername("admin")

	memberOne, err := store.AddUser("member-one", "member1234", config.RoleMember)
	if err != nil {
		t.Fatalf("创建单项目成员失败：%v", err)
	}
	memberMulti, err := store.AddUser("member-multi", "member1234", config.RoleMember)
	if err != nil {
		t.Fatalf("创建多项目成员失败：%v", err)
	}
	memberNone, err := store.AddUser("member-none", "member1234", config.RoleMember)
	if err != nil {
		t.Fatalf("创建无项目成员失败：%v", err)
	}
	if err := store.UpdateProjectWithAccess(projectA.ID, projectA.Name, projectA.Description, []string{memberOne.ID, memberMulti.ID}); err != nil {
		t.Fatalf("设置项目授权失败：%v", err)
	}

	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	newSession := func(user *config.User) string {
		t.Helper()
		session, sessionErr := webServer.sessions.Create(user.ID)
		if sessionErr != nil {
			t.Fatalf("创建用户 %s 的会话失败：%v", user.Username, sessionErr)
		}
		return session.ID
	}
	adminSession := newSession(admin)
	memberOneSession := newSession(memberOne)
	memberMultiSession := newSession(memberMulti)
	memberNoneSession := newSession(memberNone)

	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	get := func(sessionID, path string) (*http.Response, string) {
		t.Helper()
		req, reqErr := http.NewRequest(http.MethodGet, httpServer.URL+path, nil)
		if reqErr != nil {
			t.Fatalf("创建请求 GET %s 失败：%v", path, reqErr)
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionID})
		resp, doErr := client.Do(req)
		if doErr != nil {
			t.Fatalf("请求 GET %s 失败：%v", path, doErr)
		}
		defer resp.Body.Close()
		body, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			t.Fatalf("读取 GET %s 响应失败：%v", path, readErr)
		}
		return resp, string(body)
	}

	// 单项目管理员与单项目成员访问首页时应直达服务器列表。
	for _, tc := range []struct {
		name      string
		sessionID string
	}{
		{"管理员", adminSession},
		{"单项目成员", memberOneSession},
	} {
		resp, _ := get(tc.sessionID, "/")
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/projects/"+projectA.ID {
			t.Fatalf("%s访问首页应直达服务器列表，实际：%d %s", tc.name, resp.StatusCode, resp.Header.Get("Location"))
		}
	}

	// 无项目成员访问首页时显示项目选择空状态，且看不到管理员专属的新增与导入入口。
	resp, body := get(memberNoneSession, "/")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "选择项目") || !strings.Contains(body, "当前没有可访问的项目") {
		t.Fatalf("无项目成员首页应显示空状态：状态 %d，内容：%s", resp.StatusCode, body)
	}
	for _, forbidden := range []string{`data-project-add`, `id="project-add-button"`, `id="project-add-menu"`, `fab-add`, `/projects/new`, `data-open-dialog="project-import-dialog"`, `id="project-import-dialog"`, "导入项目", "新增项目"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("无项目成员项目页不应显示管理员新增或导入入口：%s", forbidden)
		}
	}

	// 管理员服务器页与账号菜单应能进入项目管理。
	resp, body = get(adminSession, "/projects/"+projectA.ID)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "<h1>"+projectA.Name+"</h1>") {
		t.Fatalf("服务器页应显示项目名称：状态 %d，内容：%s", resp.StatusCode, body)
	}
	if strings.Contains(body, `class="back-link" href="/projects"`) {
		t.Fatal("单项目服务器页不应显示项目列表返回链接")
	}
	if !strings.Contains(body, `href="/projects" role="menuitem">项目管理</a>`) {
		t.Fatal("管理员账号菜单应包含项目管理入口")
	}

	// 新增第二个项目并只授权给多项目成员。
	projectB, err := store.AddProjectWithAccess("第二项目", "第二个测试项目", []string{memberMulti.ID})
	if err != nil {
		t.Fatalf("创建第二项目失败：%v", err)
	}

	// 管理员拥有多个项目时，首页展示项目管理页。
	resp, body = get(adminSession, "/")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "项目管理") || !strings.Contains(body, projectA.Name) || !strings.Contains(body, projectB.Name) {
		t.Fatalf("多项目管理员首页应展示项目管理页：状态 %d，内容：%s", resp.StatusCode, body)
	}

	// 多项目普通成员进入项目选择页，服务器页显示项目列表返回链接。
	resp, body = get(memberMultiSession, "/")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "选择项目") || !strings.Contains(body, projectA.Name) || !strings.Contains(body, projectB.Name) {
		t.Fatalf("多项目成员首页应展示项目选择页：状态 %d，内容：%s", resp.StatusCode, body)
	}
	if strings.Contains(body, `href="/projects"`) {
		t.Fatal("普通成员项目选择页不应包含项目管理入口")
	}
	resp, body = get(memberMultiSession, "/projects/"+projectA.ID)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `class="back-link" href="/projects"`) || !strings.Contains(body, "← 项目列表") {
		t.Fatalf("多项目成员服务器页应显示项目列表返回链接：状态 %d，内容：%s", resp.StatusCode, body)
	}

	// 仅有一个项目的成员仍然直达服务器列表，且不显示项目列表返回链接。
	resp, _ = get(memberOneSession, "/")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/projects/"+projectA.ID {
		t.Fatalf("单项目成员新增其他项目后仍应直达原项目服务器列表，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, body = get(memberOneSession, "/projects/"+projectA.ID)
	if resp.StatusCode != http.StatusOK || strings.Contains(body, `class="back-link" href="/projects"`) {
		t.Fatalf("单项目成员服务器页不应显示项目列表返回链接：状态 %d", resp.StatusCode)
	}
}

func TestLoginRateLimitAndTrustedProxies(t *testing.T) {
	dataDir := t.TempDir()
	yamlCfg := `server:
  port: 8080
  auth:
    login_window_minutes: 5
    login_lock_minutes: 10
    login_max_attempts: 2
    login_max_ip_attempts: 3
`
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte(yamlCfg), 0o600); err != nil {
		t.Fatalf("写入测试配置失败：%v", err)
	}
	store, err := config.Open(dataDir)
	if err != nil {
		t.Fatalf("打开测试配置失败：%v", err)
	}
	if err := store.Initialize("限流测试项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()

	// 未配置 trusted_proxies 时，伪造 X-Forwarded-For 不应绕过限流。
	doLogin := func(remoteAddr, xff, username, password string) *http.Response {
		t.Helper()
		csrf := "test-guest-csrf-token-1234567890"
		form := url.Values{
			"_csrf":    {csrf},
			"username": {username},
			"password": {password},
		}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
		rec := httptest.NewRecorder()
		webServer.Handler().ServeHTTP(rec, req)
		return rec.Result()
	}

	r1 := doLogin("198.51.100.1:1234", "203.0.113.1", "admin", "wrong1")
	if r1.StatusCode != http.StatusUnauthorized {
		t.Fatalf("第 1 次失败应返回 401，实际：%d", r1.StatusCode)
	}
	r2 := doLogin("198.51.100.1:1234", "203.0.113.2", "admin", "wrong2")
	if r2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("未信任代理时伪造 XFF 第 2 次失败应触发 429，实际：%d", r2.StatusCode)
	}
	if r2.Header.Get("Retry-After") == "" {
		t.Fatal("429 响应缺少 Retry-After 头")
	}
	r3 := doLogin("198.51.100.1:1234", "203.0.113.3", "admin", "admin1234")
	if r3.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("锁定期间即使密码正确也应返回 429，实际：%d", r3.StatusCode)
	}

	// 配置 trusted_proxies 后，从右向左解析 X-Forwarded-For，伪造最左侧地址无法绕过。
	trustedDataDir := t.TempDir()
	trustedCfg := `server:
  port: 8080
  trusted_proxies:
    - "127.0.0.1"
  auth:
    login_window_minutes: 5
    login_lock_minutes: 10
    login_max_attempts: 2
    login_max_ip_attempts: 3
`
	if err := os.WriteFile(filepath.Join(trustedDataDir, "config.yaml"), []byte(trustedCfg), 0o600); err != nil {
		t.Fatalf("写入可信代理测试配置失败：%v", err)
	}
	trustedStore, err := config.Open(trustedDataDir)
	if err != nil {
		t.Fatalf("打开可信代理测试配置失败：%v", err)
	}
	if err := trustedStore.Initialize("代理限流测试项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化代理测试系统失败：%v", err)
	}
	proxyServer, err := New(trustedStore)
	if err != nil {
		t.Fatalf("创建代理场景 Web 服务失败：%v", err)
	}
	defer proxyServer.Close()

	doProxyLogin := func(xff, username, password string) *http.Response {
		t.Helper()
		csrf := "test-guest-csrf-token-1234567890"
		form := url.Values{"_csrf": {csrf}, "username": {username}, "password": {password}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "127.0.0.1:50000"
		req.Header.Set("X-Forwarded-For", xff)
		req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
		rec := httptest.NewRecorder()
		proxyServer.Handler().ServeHTTP(rec, req)
		return rec.Result()
	}

	// 攻击者伪造左侧 IP，但右侧真实 IP 相同，仍应被同一限流键锁定。
	if resp := doProxyLogin("192.0.2.10, 203.0.113.50", "admin", "wrong1"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("代理场景第 1 次失败应返回 401，实际：%d", resp.StatusCode)
	}
	if resp := doProxyLogin("192.0.2.11, 203.0.113.50", "admin", "wrong2"); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("代理场景伪造左侧 XFF 仍应触发 429，实际：%d", resp.StatusCode)
	}
	// 其他真实 IP 不受影响。
	if resp := doProxyLogin("203.0.113.60", "admin", "admin1234"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("其他真实客户端 IP 应可正常登录，实际：%d", resp.StatusCode)
	}
}

func TestAccountPasswordRateLimit(t *testing.T) {
	dataDir := t.TempDir()
	yamlCfg := `server:
  port: 8080
  auth:
    login_window_minutes: 5
    login_lock_minutes: 10
    login_max_attempts: 2
    login_max_ip_attempts: 5
`
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte(yamlCfg), 0o600); err != nil {
		t.Fatalf("写入测试配置失败：%v", err)
	}
	store, err := config.Open(dataDir)
	if err != nil {
		t.Fatalf("打开测试配置失败：%v", err)
	}
	if err := store.Initialize("改密限流项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()

	admin := store.UserByUsername("admin")
	sess, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建会话失败：%v", err)
	}

	doUpdate := func(currentPassword string) *http.Response {
		t.Helper()
		form := url.Values{
			"_csrf":            {sess.CSRF},
			"current_password": {currentPassword},
			"password":         {"newpass1"},
			"password_confirm": {"newpass1"},
		}
		req := httptest.NewRequest(http.MethodPost, "/account/password", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "198.51.100.9:3456"
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess.ID})
		rec := httptest.NewRecorder()
		webServer.Handler().ServeHTTP(rec, req)
		return rec.Result()
	}

	if resp := doUpdate("wrong1"); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("第 1 次改密输错应返回 422，实际：%d", resp.StatusCode)
	}
	resp := doUpdate("wrong2")
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("第 2 次改密输错应触发 429 并返回 Retry-After，实际：%d %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if resp := doUpdate("admin1234"); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("锁定期间即使输入正确当前密码也应返回 429，实际：%d", resp.StatusCode)
	}
}

func TestTerminalWebSocketDisconnectsWhenSessionInvalidated(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	conn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, session.ID, "ws-revoke-token")

	// 显式撤销会话应立即关闭已连接终端，无需等待下一次用户输入。
	webServer.sessions.Revoke(session.ID)

	message := readWSUntilText(t, conn, "error", 5*time.Second)
	if !strings.Contains(message["message"], "登录会话已失效") {
		t.Fatalf("会话失效后终端应提示并断开，实际：%s", message["message"])
	}
	assertTerminalClosed(t, conn, 5*time.Second)
}

// slowConnectGate 通过测试 SSH 服务的 acceptHook 控制建连时序：
// 收到 accepted 表示终端已发起 SSH 连接，阻塞直到 release 关闭后才进行 SSH 握手。
type slowConnectGate struct {
	accepted chan struct{}
	release  chan struct{}
	accept   sync.Once
	unblock  sync.Once
}

func newSlowConnectGate() *slowConnectGate {
	return &slowConnectGate{
		accepted: make(chan struct{}),
		release:  make(chan struct{}),
	}
}

func (g *slowConnectGate) hook(net.Conn) {
	g.accept.Do(func() { close(g.accepted) })
	<-g.release
}

func (g *slowConnectGate) unblockConnections() {
	g.unblock.Do(func() { close(g.release) })
}

func TestTerminalClosesWhenRevokedDuringConnect(t *testing.T) {
	cases := []struct {
		name   string
		revoke func(webServer *Server, user *config.User, session *auth.Session)
	}{
		{
			name: "会话撤销",
			revoke: func(webServer *Server, _ *config.User, session *auth.Session) {
				webServer.sessions.Revoke(session.ID)
			},
		},
		{
			name: "按用户撤销",
			revoke: func(webServer *Server, user *config.User, _ *auth.Session) {
				webServer.sessions.RevokeByUser(user.ID)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, fake, project, server := newTestStore(t, true)
			gate := newSlowConnectGate()
			fake.setAcceptHook(gate.hook)
			t.Cleanup(gate.unblockConnections)

			webServer, err := New(store)
			if err != nil {
				t.Fatalf("创建 Web 服务失败：%v", err)
			}
			defer webServer.Close()
			httpServer := httptest.NewServer(webServer.Handler())
			defer httpServer.Close()

			user := store.UserByUsername("admin")
			session, err := webServer.sessions.Create(user.ID)
			if err != nil {
				t.Fatalf("创建测试会话失败：%v", err)
			}
			conn := dialTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, session.ID, "ws-connect-revoke")

			select {
			case <-gate.accepted:
			case <-time.After(5 * time.Second):
				t.Fatal("终端未在预期时间内发起 SSH 连接")
			}
			// 终端已通过握手但尚未注册，此时显式撤销不会命中注册表回调，只能依靠撤销标记。
			tc.revoke(webServer, user, session)
			gate.unblockConnections()

			message := readWSUntilText(t, conn, "error", 5*time.Second)
			if message["message"] != terminalSessionRevokedMessage {
				t.Fatalf("建连期间撤销应提示会话失效，实际：%s", message["message"])
			}
			assertTerminalClosed(t, conn, 5*time.Second)
			webServer.terminals.waitEmpty(5 * time.Second)
			webServer.terminals.mu.Lock()
			remaining := len(webServer.terminals.byToken)
			webServer.terminals.mu.Unlock()
			if remaining != 0 {
				t.Fatalf("建连期间撤销后终端注册表应为空，实际剩余 %d", remaining)
			}
		})
	}
}

func TestTerminalContinuesWhenSessionIdleExpiredDuringConnect(t *testing.T) {
	store, fake, project, server := newTestStore(t, true)
	gate := newSlowConnectGate()
	fake.setAcceptHook(gate.hook)
	t.Cleanup(gate.unblockConnections)

	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	// 使用较短会话有效期，验证终端建连期间登录会话空闲过期不会触发显式撤销关闭逻辑。
	webServer.sessions = auth.NewManager(300 * time.Millisecond)
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	conn := dialTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, session.ID, "ws-connect-idle-expire")

	select {
	case <-gate.accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("终端未在预期时间内发起 SSH 连接")
	}
	if wait := time.Until(session.ExpiresAt); wait > 0 {
		timer := time.NewTimer(wait + 20*time.Millisecond)
		<-timer.C
	}
	if _, ok := webServer.sessions.Get(session.ID); ok {
		t.Fatal("测试会话应已空闲过期")
	}
	gate.unblockConnections()

	readWSUntilText(t, conn, "connected", 5*time.Second)
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "echo after-expire\r"}); err != nil {
		t.Fatalf("向终端发送输入失败：%v", err)
	}
	output := readWSOutputUntil(t, conn, "echo:echo after-expire", 5*time.Second)
	if !strings.Contains(output, "echo:echo after-expire") {
		t.Fatalf("空闲过期不应关闭建连中的终端，实际输出：%q", output)
	}
}

func TestTerminalContinuesAfterSessionDestroyed(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	conn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, session.ID, "ws-still-alive-token")

	// 静默删除会话记录（例如重新登录清理残留 Cookie）或会话记录已不存在时，已连接终端继续可用。
	webServer.sessions.Destroy(session.ID)
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "echo still-alive\r"}); err != nil {
		t.Fatalf("向终端发送输入失败：%v", err)
	}
	output := readWSOutputUntil(t, conn, "echo:echo still-alive", 5*time.Second)
	if !strings.Contains(output, "echo:echo still-alive") {
		t.Fatalf("会话静默删除后终端应继续回显输入，实际：%q", output)
	}
}

func TestTerminalClosedOnLogout(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	conn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, session.ID, "ws-logout-token")

	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequest(http.MethodPost, httpServer.URL+"/logout", strings.NewReader(url.Values{"_csrf": {session.CSRF}}.Encode()))
	if err != nil {
		t.Fatalf("创建退出请求失败：%v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.ID})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("退出登录请求失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Fatalf("退出登录应跳转登录页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	message := readWSUntilText(t, conn, "error", 5*time.Second)
	if !strings.Contains(message["message"], "登录会话已失效") {
		t.Fatalf("退出登录后终端应提示会话失效，实际：%s", message["message"])
	}
	assertTerminalClosed(t, conn, 5*time.Second)
}

func TestChangeOwnPasswordRevokesSessionsAndTerminals(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	currentSession, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建当前会话失败：%v", err)
	}
	otherSession, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建其他会话失败：%v", err)
	}
	currentConn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, currentSession.ID, "ws-pw-current")
	otherConn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, otherSession.ID, "ws-pw-other")

	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	form := url.Values{
		"_csrf":            {currentSession.CSRF},
		"current_password": {"admin1234"},
		"password":         {"newpass1"},
		"password_confirm": {"newpass1"},
	}
	req, err := http.NewRequest(http.MethodPost, httpServer.URL+"/account/password", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("创建改密请求失败：%v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: currentSession.ID})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("修改密码请求失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther ||
		!strings.HasPrefix(resp.Header.Get("Location"), "/login?msg=") ||
		!strings.Contains(resp.Header.Get("Location"), url.QueryEscape("密码已修改，请重新登录")) {
		t.Fatalf("修改密码后应跳转登录页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	cleared := false
	for _, cookie := range resp.Cookies() {
		if cookie.Name == sessionCookieName && cookie.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("修改密码后应清除登录 Cookie")
	}
	for _, conn := range []*websocket.Conn{currentConn, otherConn} {
		message := readWSUntilText(t, conn, "error", 5*time.Second)
		if !strings.Contains(message["message"], "登录会话已失效") {
			t.Fatalf("修改密码后终端应提示会话失效，实际：%s", message["message"])
		}
		assertTerminalClosed(t, conn, 5*time.Second)
	}
	// 当前会话与其他会话都必须失效，旧 Cookie 访问受保护页面会跳转登录。
	oldCookieReq, err := http.NewRequest(http.MethodGet, httpServer.URL+"/", nil)
	if err != nil {
		t.Fatalf("创建受保护页面请求失败：%v", err)
	}
	oldCookieReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: currentSession.ID})
	resp, err = client.Do(oldCookieReq)
	if err != nil {
		t.Fatalf("旧 Cookie 访问首页失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("修改密码后旧会话访问首页应跳转登录页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, ok := webServer.sessions.Get(otherSession.ID); ok {
		t.Fatal("修改密码后该用户其他会话应失效")
	}
}

func TestChangeOwnPasswordReloginTerminalConnects(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	oldSession, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建旧会话失败：%v", err)
	}
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	form := url.Values{
		"_csrf":            {oldSession.CSRF},
		"current_password": {"admin1234"},
		"password":         {"newpass1"},
		"password_confirm": {"newpass1"},
	}
	req, err := http.NewRequest(http.MethodPost, httpServer.URL+"/account/password", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("创建改密请求失败：%v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: oldSession.ID})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("修改密码请求失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("修改密码应跳转登录页，实际：%d", resp.StatusCode)
	}

	// 模拟修改密码后重新登录，新会话不在用户撤销标记的生效范围内。
	newSession, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建重新登录会话失败：%v", err)
	}
	conn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, newSession.ID, "ws-pw-relogin")
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "echo relogin-ok\r"}); err != nil {
		t.Fatalf("向新终端发送输入失败：%v", err)
	}
	output := readWSOutputUntil(t, conn, "echo:echo relogin-ok", 5*time.Second)
	if !strings.Contains(output, "echo:echo relogin-ok") {
		t.Fatalf("改密重新登录后的终端应可正常输入，实际输出：%q", output)
	}
}

func TestAdminResetPasswordReloginTerminalConnects(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	member := addMemberWithProject(t, store, project.ID, "member", "member1234")
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	admin := store.UserByUsername("admin")
	adminSession, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建管理员会话失败：%v", err)
	}
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp := postAdminForm(t, client, httpServer, adminSession, "/users/"+member.ID+"/password", url.Values{
		"password":         {"resetpass1"},
		"password_confirm": {"resetpass1"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("管理员重置成员密码应成功，实际：%d", resp.StatusCode)
	}

	// 模拟成员被重置密码后重新登录，新会话不应被用户撤销标记误伤。
	newSession, err := webServer.sessions.Create(member.ID)
	if err != nil {
		t.Fatalf("创建重新登录会话失败：%v", err)
	}
	conn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, newSession.ID, "ws-reset-relogin")
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "echo reset-relogin-ok\r"}); err != nil {
		t.Fatalf("向新终端发送输入失败：%v", err)
	}
	output := readWSOutputUntil(t, conn, "echo:echo reset-relogin-ok", 5*time.Second)
	if !strings.Contains(output, "echo:echo reset-relogin-ok") {
		t.Fatalf("管理员重置密码后重新登录的终端应可正常输入，实际输出：%q", output)
	}
}

func TestAdminResetSelfPasswordRevokesCurrentTerminal(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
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
	conn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, session.ID, "ws-admin-self")

	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	form := url.Values{
		"_csrf":            {session.CSRF},
		"password":         {"newpass1"},
		"password_confirm": {"newpass1"},
	}
	req, err := http.NewRequest(http.MethodPost, httpServer.URL+"/users/"+admin.ID+"/password", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("创建重置密码请求失败：%v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.ID})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("管理员重置自己密码失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther ||
		!strings.HasPrefix(resp.Header.Get("Location"), "/login?msg=") ||
		!strings.Contains(resp.Header.Get("Location"), url.QueryEscape("密码已修改，请重新登录")) {
		t.Fatalf("管理员重置自己密码后应跳转登录页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	message := readWSUntilText(t, conn, "error", 5*time.Second)
	if !strings.Contains(message["message"], "登录会话已失效") {
		t.Fatalf("管理员重置自己密码后终端应提示会话失效，实际：%s", message["message"])
	}
	assertTerminalClosed(t, conn, 5*time.Second)
	if _, ok := webServer.sessions.Get(session.ID); ok {
		t.Fatal("管理员重置自己密码后当前会话应失效")
	}
}

// addMemberWithProject 添加可访问指定项目的普通成员，返回成员对象。
func addMemberWithProject(t *testing.T, store *config.Store, projectID, username, password string) *config.User {
	t.Helper()
	member, err := store.AddUser(username, password, config.RoleMember)
	if err != nil {
		t.Fatalf("新增成员失败：%v", err)
	}
	project, err := store.GetProject(projectID)
	if err != nil {
		t.Fatalf("读取项目失败：%v", err)
	}
	if err := store.UpdateProjectWithAccess(projectID, project.Name, project.Description, []string{member.ID}); err != nil {
		t.Fatalf("设置项目授权失败：%v", err)
	}
	return member
}

// postAdminForm 使用管理员会话提交表单。
func postAdminForm(t *testing.T, client *http.Client, httpServer *httptest.Server, adminSession *auth.Session, path string, values url.Values) *http.Response {
	t.Helper()
	if values == nil {
		values = url.Values{}
	}
	values.Set("_csrf", adminSession.CSRF)
	req, err := http.NewRequest(http.MethodPost, httpServer.URL+path, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatalf("创建表单请求失败：%v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminSession.ID})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("提交表单请求失败：%v", err)
	}
	resp.Body.Close()
	return resp
}

func TestAdminResetPasswordClosesTargetTerminals(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	member := addMemberWithProject(t, store, project.ID, "member", "member1234")
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	admin := store.UserByUsername("admin")
	adminSession, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建管理员会话失败：%v", err)
	}
	memberSession, err := webServer.sessions.Create(member.ID)
	if err != nil {
		t.Fatalf("创建成员会话失败：%v", err)
	}
	conn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, memberSession.ID, "ws-reset-other")

	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp := postAdminForm(t, client, httpServer, adminSession, "/users/"+member.ID+"/password", url.Values{
		"password":         {"resetpass1"},
		"password_confirm": {"resetpass1"},
	})
	if resp.StatusCode != http.StatusSeeOther ||
		!strings.HasPrefix(resp.Header.Get("Location"), "/users/"+member.ID+"?msg=") {
		t.Fatalf("管理员重置他人密码应跳转用户详情页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	message := readWSUntilText(t, conn, "error", 5*time.Second)
	if !strings.Contains(message["message"], "登录会话已失效") {
		t.Fatalf("管理员重置他人密码后终端应提示会话失效，实际：%s", message["message"])
	}
	assertTerminalClosed(t, conn, 5*time.Second)
	if _, ok := webServer.sessions.Get(memberSession.ID); ok {
		t.Fatal("管理员重置他人密码后目标用户会话应失效")
	}
}

func TestAdminDeleteUserClosesTargetTerminals(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	member := addMemberWithProject(t, store, project.ID, "member", "member1234")
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	admin := store.UserByUsername("admin")
	adminSession, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建管理员会话失败：%v", err)
	}
	memberSession, err := webServer.sessions.Create(member.ID)
	if err != nil {
		t.Fatalf("创建成员会话失败：%v", err)
	}
	conn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, memberSession.ID, "ws-delete-user")

	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp := postAdminForm(t, client, httpServer, adminSession, "/users/"+member.ID+"/delete", nil)
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/users?msg=") {
		t.Fatalf("删除成员应成功，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	message := readWSUntilText(t, conn, "error", 5*time.Second)
	if !strings.Contains(message["message"], "登录会话已失效") {
		t.Fatalf("删除用户后终端应提示会话失效，实际：%s", message["message"])
	}
	assertTerminalClosed(t, conn, 5*time.Second)
	if _, ok := webServer.sessions.Get(memberSession.ID); ok {
		t.Fatal("删除用户后目标用户会话应失效")
	}
}

func TestReloginKeepsOldSessionTerminalAlive(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	oldSession, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建旧会话失败：%v", err)
	}
	conn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, oldSession.ID, "ws-relogin-old")

	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(httpServer.URL + "/login")
	if err != nil {
		t.Fatalf("访问登录页失败：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	csrf := extractCSRF(t, body)
	serverURL, _ := url.Parse(httpServer.URL)
	jar.SetCookies(serverURL, []*http.Cookie{{Name: sessionCookieName, Value: oldSession.ID, Path: "/"}})

	resp, err = client.PostForm(httpServer.URL+"/login", url.Values{
		"_csrf":    {csrf},
		"username": {"admin"},
		"password": {"admin1234"},
	})
	if err != nil {
		t.Fatalf("重新登录失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("重新登录应成功并跳转首页，实际：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, ok := webServer.sessions.Get(oldSession.ID); ok {
		t.Fatal("重新登录应清理旧 Cookie 对应的会话记录")
	}

	// 旧会话被静默删除后，其已连接终端仍可正常输入输出。
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "echo old-terminal\r"}); err != nil {
		t.Fatalf("向旧终端发送输入失败：%v", err)
	}
	output := readWSOutputUntil(t, conn, "echo:echo old-terminal", 5*time.Second)
	if !strings.Contains(output, "echo:echo old-terminal") {
		t.Fatalf("重新登录不应关闭旧会话终端，实际输出：%q", output)
	}
}

func TestTerminalInputTouchesSession(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer webServer.Close()
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	user := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	conn := openTestTerminal(t, httpServer, project.ID, server.ID, server.DefaultAccountID, session.ID, "ws-touch-token")

	before, ok := webServer.sessions.Get(session.ID)
	if !ok {
		t.Fatal("连接终端后会话应仍然有效")
	}
	time.Sleep(10 * time.Millisecond)
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "echo renew\r"}); err != nil {
		t.Fatalf("向终端发送输入失败：%v", err)
	}
	readWSOutputUntil(t, conn, "echo:echo renew", 5*time.Second)

	after, ok := webServer.sessions.Get(session.ID)
	if !ok {
		t.Fatal("发送输入后会话应仍然有效")
	}
	if !after.ExpiresAt.After(before.ExpiresAt) {
		t.Fatalf("终端输入应滑动续期登录会话，续期前：%s，续期后：%s", before.ExpiresAt, after.ExpiresAt)
	}
}

func TestTerminalRegistryCloseBySessionAndUser(t *testing.T) {
	registry := newTerminalRegistry()
	sessionCtx := &terminalContext{token: "token-session", sessionID: "s1", userID: "u1", projectID: "p1", serverID: "s1"}
	userCtx := &terminalContext{token: "token-user", sessionID: "s2", userID: "u1", projectID: "p1", serverID: "s2"}
	otherCtx := &terminalContext{token: "token-other", sessionID: "s3", userID: "u2", projectID: "p1", serverID: "s3"}
	for _, ctx := range []*terminalContext{sessionCtx, userCtx, otherCtx} {
		if err := registry.register(ctx); err != nil {
			t.Fatalf("注册终端上下文失败：%v", err)
		}
	}

	registry.closeBySessionID("s1", terminalSessionRevokedMessage)
	if reason := sessionCtx.forceCloseReason(); reason != terminalSessionRevokedMessage {
		t.Fatalf("按会话关闭应记录关闭原因，实际：%q", reason)
	}
	select {
	case <-sessionCtx.closeChannel():
	default:
		t.Fatal("按会话关闭后关闭通知通道应关闭")
	}
	if reason := userCtx.forceCloseReason(); reason != "" {
		t.Fatalf("按会话关闭不应影响同一用户其他终端，实际原因：%q", reason)
	}
	if reason := otherCtx.forceCloseReason(); reason != "" {
		t.Fatalf("按会话关闭不应影响其他用户终端，实际原因：%q", reason)
	}

	registry.closeByUserID("u1", terminalSessionRevokedMessage)
	if reason := userCtx.forceCloseReason(); reason != terminalSessionRevokedMessage {
		t.Fatalf("按用户关闭应记录关闭原因，实际：%q", reason)
	}
	if reason := otherCtx.forceCloseReason(); reason != "" {
		t.Fatalf("按用户关闭不应影响其他用户终端，实际原因：%q", reason)
	}
	// 重复关闭保持幂等。
	registry.closeBySessionID("s1", terminalSessionRevokedMessage)
	registry.closeByUserID("u1", terminalSessionRevokedMessage)

	for _, ctx := range []*terminalContext{sessionCtx, userCtx, otherCtx} {
		registry.unregister(ctx)
	}
	registry.waitEmpty(time.Second)
}

func TestTerminalRegistryShutdownAll(t *testing.T) {
	registry := newTerminalRegistry()
	ctx := &terminalContext{token: "token-1", userID: "u1", projectID: "p1", serverID: "s1"}
	if err := registry.register(ctx); err != nil {
		t.Fatalf("注册终端上下文失败：%v", err)
	}
	registry.shutdownAll()
	ctx.mu.Lock()
	closed := ctx.closed
	ctx.mu.Unlock()
	if !closed {
		t.Fatal("shutdownAll 应关闭所有已注册的终端上下文")
	}
	registry.unregister(ctx)
	registry.waitEmpty(time.Second)
}

func TestServerAccountsWebAndTerminal(t *testing.T) {
	store, _, project, server := newTestStore(t, false)
	fake := startFakeSSHServerUsers(t, map[string]string{"root": "root-password", "deploy": "deploy-password"})
	host, portText, err := net.SplitHostPort(fake.addr)
	if err != nil {
		t.Fatalf("解析测试 SSH 地址失败：%v", err)
	}
	port, _ := net.LookupPort("tcp", portText)
	created, err := store.CreateServer(project.ID, config.ServerInput{
		Name: "双账号节点", Group: "测试分组", Host: host, Port: port,
	}, config.ServerAccountInput{
		Username: "root", AuthType: config.AuthPassword, Password: "root-password",
	})
	if err != nil {
		t.Fatalf("创建双账号服务器失败：%v", err)
	}
	_ = server

	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()
	admin := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	do := func(method, requestPath string, form url.Values) (*http.Response, string) {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, reqErr := http.NewRequest(method, httpServer.URL+requestPath, body)
		if reqErr != nil {
			t.Fatalf("创建请求失败：%v", reqErr)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.ID})
		resp, reqErr := client.Do(req)
		if reqErr != nil {
			t.Fatalf("发送请求失败：%v", reqErr)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp, string(data)
	}

	resp, body := do(http.MethodGet, "/projects/"+project.ID+"/servers/"+created.ID+"/edit", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("访问编辑页失败：%d", resp.StatusCode)
	}
	csrf := extractCSRF(t, []byte(body))
	if !strings.Contains(body, `name="default_account_id" value="`+created.DefaultAccountID+`"`) {
		t.Fatalf("编辑页应展示默认账号单选框：%s", body)
	}

	// 新增第二个登录账号。
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/servers/"+created.ID+"/accounts", url.Values{
		"_csrf": {csrf}, "username": {"deploy"},
		"auth_type": {"password"}, "password": {"deploy-password"}, "description": {"发布专用"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("新增账号应成功：%d %s", resp.StatusCode, body)
	}
	current, err := store.GetServer(project.ID, created.ID)
	if err != nil || len(current.Accounts) != 2 {
		t.Fatalf("新增账号后应有两个账号：%+v，错误：%v", current, err)
	}
	deployAccount := current.AccountByID("")
	for _, account := range current.Accounts {
		if account.Username == "deploy" {
			deployAccount = account
		}
	}
	if deployAccount == nil || deployAccount.Username != "deploy" {
		t.Fatalf("未找到新增的 deploy 账号：%+v", current.Accounts)
	}

	// 多账号服务器在列表页点击“连接”后弹出账号选择弹窗，账号模板包含全部登录账号。
	resp, body = do(http.MethodGet, "/projects/"+project.ID, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `class="btn btn-sm btn-connect server-connect-button"`) ||
		!strings.Contains(body, `data-terminal-base="/projects/`+project.ID+`/servers/`+created.ID+`/terminal"`) {
		t.Fatalf("多账号服务器应展示账号选择连接按钮：%d %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, `value="`+current.DefaultAccountID+`"`) || !strings.Contains(body, `value="`+deployAccount.ID+`"`) ||
		!strings.Contains(body, `id="single-connect-dialog"`) || !strings.Contains(body, "选择登录账号") ||
		!strings.Contains(body, `id="single-connect-form"`) || !strings.Contains(body, `id="single-connect-picker"`) ||
		!strings.Contains(body, `name="account" id="single-connect-account-input"`) ||
		!strings.Contains(body, "打开终端") {
		t.Fatalf("多账号服务器应包含全部账号选项与账号选择弹窗：%s", body)
	}
	if !strings.Contains(body, "/clone") {
		t.Fatalf("服务器列表应提供克隆操作：%s", body)
	}

	// 通过服务器编辑表单切换默认账号并在同一事务保存。
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/servers/"+created.ID, url.Values{
		"_csrf":              {csrf},
		"name":               {"双账号节点"},
		"group":              {"测试分组"},
		"host":               {host},
		"port":               {portText},
		"description":        {""},
		"default_account_id": {deployAccount.ID},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("切换默认账号应成功：%d %s", resp.StatusCode, body)
	}
	current, _ = store.GetServer(project.ID, created.ID)
	if current.DefaultAccountID != deployAccount.ID {
		t.Fatalf("默认账号应切换为 deploy，实际：%s", current.DefaultAccountID)
	}

	// 默认账号不能删除，提示需先切换默认账号。
	resp, _ = do(http.MethodPost, "/projects/"+project.ID+"/servers/"+created.ID+"/accounts/"+deployAccount.ID+"/delete", url.Values{"_csrf": {csrf}})
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "msg=") {
		t.Fatalf("删除默认账号应被拒绝并给出提示：%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if after, _ := store.GetServer(project.ID, created.ID); len(after.Accounts) != 2 {
		t.Fatalf("默认账号不应被删除：%+v", after.Accounts)
	}

	// 编辑账号时凭据留空应保持原值。
	rootAccount := current.AccountByID(current.DefaultAccountID)
	for _, account := range current.Accounts {
		if account.Username == "root" {
			rootAccount = account
		}
	}
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/servers/"+created.ID+"/accounts/"+rootAccount.ID, url.Values{
		"_csrf": {csrf}, "username": {"root"},
		"auth_type": {"password"}, "password": {""}, "description": {"更新说明"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("更新账号应成功：%d %s", resp.StatusCode, body)
	}
	updatedRoot, _ := store.GetServer(project.ID, created.ID)
	if got := updatedRoot.AccountByID(rootAccount.ID); got == nil || got.Password != "root-password" || got.Description != "更新说明" {
		t.Fatalf("账号更新后应保留原密码：%+v", got)
	}

	// 两个账号分别生成独立的终端页面与 WebSocket 会话。
	tokenPattern := regexp.MustCompile(`data-terminal-session="([^"]+)"`)
	for _, account := range current.Accounts {
		resp, body = do(http.MethodGet, "/projects/"+project.ID+"/servers/"+created.ID+"/terminal?account="+account.ID, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("账号 %s 的终端页面应可打开：%d", account.Username, resp.StatusCode)
		}
		if !strings.Contains(body, `data-server-group="测试分组"`) {
			t.Fatalf("终端页面应输出服务器分组信息：%s", body)
		}
		match := tokenPattern.FindStringSubmatch(body)
		if len(match) < 2 {
			t.Fatalf("终端页面缺少会话令牌：%s", body)
		}
		csrfMatch := regexp.MustCompile(`data-terminal-csrf="([^"]+)"`).FindStringSubmatch(body)
		if len(csrfMatch) < 2 {
			t.Fatalf("终端页面缺少校验令牌：%s", body)
		}
		wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") +
			"/ws/terminal?project=" + url.QueryEscape(project.ID) +
			"&server=" + url.QueryEscape(created.ID) +
			"&account=" + url.QueryEscape(account.ID) +
			"&session=" + url.QueryEscape(match[1]) +
			"&csrf=" + url.QueryEscape(csrfMatch[1])
		header := http.Header{}
		header.Set("Origin", httpServer.URL)
		header.Set("Cookie", sessionCookieName+"="+session.ID)
		conn, _, dialErr := websocket.DefaultDialer.Dial(wsURL, header)
		if dialErr != nil {
			t.Fatalf("账号 %s 连接终端失败：%v", account.Username, dialErr)
		}
		readWSUntilText(t, conn, "connected", 5*time.Second)
		_ = conn.Close()
	}

	// 批量连接同一服务器的两个账号应生成两个标签，非法账号返回 404。
	query := url.Values{"target": {
		created.ID + ":" + current.Accounts[0].ID,
		created.ID + ":" + current.Accounts[1].ID,
	}}
	resp, body = do(http.MethodGet, "/projects/"+project.ID+"/terminals?"+query.Encode(), nil)
	if resp.StatusCode != http.StatusOK || len(tokenPattern.FindAllStringSubmatch(body, -1)) != 2 {
		t.Fatalf("同一服务器两个账号应生成两个终端标签：%d %s", resp.StatusCode, body)
	}
	resp, body = do(http.MethodGet, "/projects/"+project.ID+"/terminals?target="+created.ID+":missing", nil)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "登录账号不存在") {
		t.Fatalf("无效账号目标应返回 404 中文提示：%d %s", resp.StatusCode, body)
	}

	// 项目成员可以按原分组克隆服务器及其全部账号。
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/servers/"+created.ID+"/clone", url.Values{"_csrf": {csrf}})
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "/projects/"+project.ID) {
		t.Fatalf("克隆服务器应成功并返回服务器列表：%d %s", resp.StatusCode, body)
	}
	allServers, err := store.ListServers(project.ID)
	if err != nil || len(allServers) != 2 {
		t.Fatalf("克隆后项目中应有两台服务器：%+v，错误：%v", allServers, err)
	}
	var cloned *config.Server
	for _, item := range allServers {
		if item.ID != created.ID {
			cloned = item
		}
	}
	if cloned == nil || cloned.Name != "双账号节点（副本）" || cloned.Group != "测试分组" || len(cloned.Accounts) != 2 ||
		cloned.DefaultAccountID == created.DefaultAccountID || cloned.DefaultAccount() == nil ||
		cloned.DefaultAccount().Username != "deploy" {
		t.Fatalf("克隆的服务器配置不正确：%+v", cloned)
	}
	resp, body = do(http.MethodGet, "/projects/"+project.ID, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "双账号节点（副本）") {
		t.Fatalf("克隆出的服务器应展示在原分组中：%d %s", resp.StatusCode, body)
	}

	// 删除非默认账号应成功。
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/servers/"+created.ID+"/accounts/"+rootAccount.ID+"/delete", url.Values{"_csrf": {csrf}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("删除非默认账号应成功：%d %s", resp.StatusCode, body)
	}
	if after, _ := store.GetServer(project.ID, created.ID); len(after.Accounts) != 1 || after.DefaultAccountID != deployAccount.ID {
		t.Fatalf("删除非默认账号后状态不正确：%+v", after)
	}
}

func TestProjectCloneWeb(t *testing.T) {
	store, _, project, _ := newTestStore(t, false)
	server, err := store.CreateServer(project.ID, config.ServerInput{
		Name: "克隆测试节点", Group: "测试分组", Host: "192.0.2.60", Port: 22,
	}, config.ServerAccountInput{
		Username: "root", AuthType: config.AuthPassword, Password: "clone-password",
	})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	member, err := store.AddUser("member", "member1234", config.RoleMember)
	if err != nil {
		t.Fatalf("新增成员失败：%v", err)
	}
	if err := store.UpdateProjectWithAccess(project.ID, project.Name, project.Description, []string{member.ID}); err != nil {
		t.Fatalf("设置项目授权失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()
	admin := store.UserByUsername("admin")
	adminSession, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建管理员会话失败：%v", err)
	}
	memberSession, err := webServer.sessions.Create(member.ID)
	if err != nil {
		t.Fatalf("创建成员会话失败：%v", err)
	}
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	do := func(sessionID, method, requestPath string, form url.Values) (*http.Response, string) {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, _ := http.NewRequest(method, httpServer.URL+requestPath, body)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionID})
		resp, reqErr := client.Do(req)
		if reqErr != nil {
			t.Fatalf("请求失败：%v", reqErr)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp, string(data)
	}

	resp, body := do(adminSession.ID, http.MethodGet, "/projects", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "/projects/"+project.ID+"/clone") {
		t.Fatalf("项目管理页应提供克隆按钮：%d %s", resp.StatusCode, body)
	}
	// 普通成员不能克隆项目。
	resp, body = do(memberSession.ID, http.MethodPost, "/projects/"+project.ID+"/clone", url.Values{"_csrf": {memberSession.CSRF}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("普通成员不应能克隆项目：%d %s", resp.StatusCode, body)
	}
	resp, body = do(adminSession.ID, http.MethodPost, "/projects/"+project.ID+"/clone", url.Values{"_csrf": {adminSession.CSRF}})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/projects?msg=") {
		t.Fatalf("管理员克隆项目应成功并返回项目管理页：%d %s", resp.StatusCode, body)
	}
	projects := store.ListProjects()
	if len(projects) != 2 {
		t.Fatalf("克隆后应有两个项目，实际 %d 个", len(projects))
	}
	var cloned *config.Project
	for _, item := range projects {
		if item.ID != project.ID {
			cloned = item
		}
	}
	if cloned == nil || cloned.Name != project.Name+"（副本）" || len(cloned.Servers) != 1 ||
		cloned.Servers[0].ID == server.ID || cloned.Servers[0].DefaultAccountID == server.DefaultAccountID ||
		len(cloned.Servers[0].Accounts) != 1 || len(cloned.AllowedUsers) != 1 || cloned.AllowedUsers[0] != member.ID {
		t.Fatalf("克隆项目内容不正确：%+v", cloned)
	}
	resp, body = do(adminSession.ID, http.MethodGet, "/projects", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, project.Name+"（副本）") {
		t.Fatalf("克隆项目应显示在项目管理页：%d %s", resp.StatusCode, body)
	}
}

func TestServerBatchExportWeb(t *testing.T) {
	store, _, source, _ := newTestStore(t, false)
	// newTestStore(false) 不会创建服务器，这里手动创建两台服务器用于批量导出。
	grouped, err := store.CreateServer(source.ID, config.ServerInput{
		Name: "导出节点一", Group: "生产环境", Host: "192.0.2.80", Port: 22,
	}, config.ServerAccountInput{Username: "root", AuthType: config.AuthPassword, Password: "password-one"})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	ungrouped, err := store.CreateServer(source.ID, config.ServerInput{
		Name: "导出节点二", Host: "192.0.2.81", Port: 22,
	}, config.ServerAccountInput{Username: "ops", AuthType: config.AuthPassword, Password: "password-two"})
	if err != nil {
		t.Fatalf("创建未分组服务器失败：%v", err)
	}
	target, err := store.AddProject("接收项目", "")
	if err != nil {
		t.Fatalf("创建目标项目失败：%v", err)
	}
	member, err := store.AddUser("member", "member1234", config.RoleMember)
	if err != nil {
		t.Fatalf("新增成员失败：%v", err)
	}
	if err := store.UpdateProjectWithAccess(source.ID, source.Name, source.Description, []string{member.ID}); err != nil {
		t.Fatalf("设置项目授权失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()
	admin := store.UserByUsername("admin")
	adminSession, _ := webServer.sessions.Create(admin.ID)
	memberSession, _ := webServer.sessions.Create(member.ID)
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	do := func(sessionID, method, requestPath string, form url.Values) (*http.Response, string) {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, _ := http.NewRequest(method, httpServer.URL+requestPath, body)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionID})
		resp, reqErr := client.Do(req)
		if reqErr != nil {
			t.Fatalf("请求失败：%v", reqErr)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp, string(data)
	}

	// 管理员服务器列表应展示批量导出按钮与目标项目选择弹窗。
	resp, body := do(adminSession.ID, http.MethodGet, "/projects/"+source.ID, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `id="batch-export-button"`) ||
		!strings.Contains(body, `id="batch-export-dialog"`) || !strings.Contains(body, target.Name) {
		t.Fatalf("管理员项目页应提供批量导出入口：%d %s", resp.StatusCode, body)
	}
	form := url.Values{
		"_csrf":             {adminSession.CSRF},
		"target_project_id": {target.ID},
		"server_ids":        {grouped.ID, ungrouped.ID},
	}
	// 普通成员不能批量导出服务器。
	resp, body = do(memberSession.ID, http.MethodPost, "/projects/"+source.ID+"/servers/export", url.Values{
		"_csrf": {memberSession.CSRF}, "target_project_id": {target.ID}, "server_ids": {grouped.ID},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("普通成员不应能批量导出服务器：%d %s", resp.StatusCode, body)
	}
	resp, body = do(adminSession.ID, http.MethodPost, "/projects/"+source.ID+"/servers/export", form)
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "/projects/"+source.ID) {
		t.Fatalf("管理员批量导出应成功：%d %s", resp.StatusCode, body)
	}
	updatedTarget, err := store.GetProject(target.ID)
	if err != nil || len(updatedTarget.Servers) != 2 {
		t.Fatalf("目标项目应收到 2 台服务器：%+v，错误：%v", updatedTarget, err)
	}
	groupNames := map[string]bool{}
	for _, server := range updatedTarget.Servers {
		groupNames[server.Group] = true
	}
	for _, wantPrefix := range []string{"生产环境-测试项目-", "未分组-测试项目-"} {
		matched := false
		for group := range groupNames {
			if strings.HasPrefix(group, wantPrefix) {
				matched = true
			}
		}
		if !matched {
			t.Fatalf("目标项目缺少预期前缀的分组 %q，实际分组：%+v", wantPrefix, groupNames)
		}
	}
	if len(updatedTarget.Servers[0].Accounts) != 1 || updatedTarget.Servers[0].DefaultAccount() == nil {
		t.Fatalf("导出的服务器应保留登录账号：%+v", updatedTarget.Servers[0])
	}

	resp, body = do(adminSession.ID, http.MethodPost, "/projects/"+source.ID+"/servers/export", url.Values{
		"_csrf": {adminSession.CSRF}, "target_project_id": {source.ID}, "server_ids": {grouped.ID},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "不能将服务器导出到当前项目") {
		t.Fatalf("导出到当前项目应返回中文校验错误：%d %s", resp.StatusCode, body)
	}
}

func TestServerGroupRenameWeb(t *testing.T) {
	store, _, project, _ := newTestStore(t, false)
	serverA, err := store.CreateServer(project.ID, config.ServerInput{
		Name: "节点 A", Group: "生产环境", Host: "192.0.2.95", Port: 22,
	}, config.ServerAccountInput{Username: "root", AuthType: config.AuthPassword, Password: "password"})
	if err != nil {
		t.Fatalf("创建服务器 A 失败：%v", err)
	}
	serverB, err := store.CreateServer(project.ID, config.ServerInput{
		Name: "节点 B", Host: "192.0.2.96", Port: 22,
	}, config.ServerAccountInput{Username: "root", AuthType: config.AuthPassword, Password: "password"})
	if err != nil {
		t.Fatalf("创建服务器 B 失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()
	admin := store.UserByUsername("admin")
	session, _ := webServer.sessions.Create(admin.ID)
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	do := func(method, requestPath string, form url.Values) (*http.Response, string) {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, _ := http.NewRequest(method, httpServer.URL+requestPath, body)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.ID})
		resp, reqErr := client.Do(req)
		if reqErr != nil {
			t.Fatalf("请求失败：%v", reqErr)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp, string(data)
	}

	resp, body := do(http.MethodGet, "/projects/"+project.ID, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `class="server-group-rename-button"`) ||
		!strings.Contains(body, `data-group="生产环境"`) || !strings.Contains(body, `id="rename-group-dialog"`) {
		t.Fatalf("服务器列表应展示分组重命名按钮和弹窗：%d %s", resp.StatusCode, body)
	}
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/groups/rename", url.Values{
		"_csrf": {session.CSRF}, "old_group": {"生产环境"}, "new_group": {"核心服务"},
	})
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "/projects/"+project.ID) {
		t.Fatalf("重命名分组应成功：%d %s", resp.StatusCode, body)
	}
	if got, _ := store.GetServer(project.ID, serverA.ID); got.Group != "核心服务" {
		t.Fatalf("分组未更新：%q", got.Group)
	}
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/groups/rename", url.Values{
		"_csrf": {session.CSRF}, "old_group": {"未分组"}, "new_group": {"默认分组"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("重命名未分组应成功：%d %s", resp.StatusCode, body)
	}
	if got, _ := store.GetServer(project.ID, serverB.ID); got.Group != "默认分组" {
		t.Fatalf("未分组服务器未更新：%q", got.Group)
	}
	resp, body = do(http.MethodPost, "/projects/"+project.ID+"/groups/rename", url.Values{
		"_csrf": {session.CSRF}, "old_group": {"不存在"}, "new_group": {"新组"},
	})
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "分组不存在") {
		t.Fatalf("不存在分组应返回 404：%d %s", resp.StatusCode, body)
	}
}
