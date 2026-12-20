package web

import (
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"ssh-console-x/internal/config"
)

func TestIsHTTPSTrustsForwardedProtoOnlyFromTrustedProxy(t *testing.T) {
	store, _, _, _ := newTestStore(t, false)
	server, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	server.trustedProxies, err = parseTrustedProxies([]string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("解析可信代理失败：%v", err)
	}

	newRequest := func(remoteAddr, forwardedProto string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remoteAddr
		if forwardedProto != "" {
			req.Header.Set("X-Forwarded-Proto", forwardedProto)
		}
		return req
	}

	if !server.isHTTPS(newRequest("127.0.0.1:12345", "https")) {
		t.Fatal("可信代理直连且 X-Forwarded-Proto=https 时应视为 HTTPS")
	}
	if server.isHTTPS(newRequest("127.0.0.1:12345", "http")) {
		t.Fatal("可信代理直连但 X-Forwarded-Proto=http 时不应视为 HTTPS")
	}
	if server.isHTTPS(newRequest("203.0.113.7:12345", "https")) {
		t.Fatal("非可信来源伪造 X-Forwarded-Proto=https 不应视为 HTTPS")
	}
}

func TestContentSecurityPolicyRestrictsWebSocketHost(t *testing.T) {
	store, _, _, _ := newTestStore(t, false)
	server, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	handler := server.Handler()

	req := httptest.NewRequest(http.MethodGet, "http://example.test:8080/login", nil)
	req.Host = "example.test:8080"
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "connect-src 'self' ws://example.test:8080 wss://example.test:8080") {
		t.Fatalf("CSP 应按主机注入 WebSocket 来源，实际：%s", csp)
	}
	if strings.Contains(csp, "ws: wss:") {
		t.Fatalf("CSP 不应允许任意主机的 ws/wss，实际：%s", csp)
	}

	// 含分隔符的异常 Host 不应被拼入 CSP。
	bad := httptest.NewRequest(http.MethodGet, "http://example.test/login", nil)
	bad.Host = "evil.test; script-src 'unsafe-inline'"
	bad.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, bad)
	csp = rec.Header().Get("Content-Security-Policy")
	if strings.Contains(csp, "evil.test") {
		t.Fatalf("异常 Host 不应被拼入 CSP，实际：%s", csp)
	}
	if !strings.Contains(csp, "connect-src 'self';") {
		t.Fatalf("异常 Host 时应回退为仅 'self'，实际：%s", csp)
	}

	// 通配符 Host 不应被拼入 CSP，避免变成通配来源。
	wildcard := httptest.NewRequest(http.MethodGet, "http://example.test/login", nil)
	wildcard.Host = "*"
	wildcard.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, wildcard)
	csp = rec.Header().Get("Content-Security-Policy")
	if strings.Contains(csp, "ws://*") || strings.Contains(csp, "wss://*") {
		t.Fatalf("通配符 Host 不应被拼入 CSP，实际：%s", csp)
	}
	if !strings.Contains(csp, "connect-src 'self';") {
		t.Fatalf("通配符 Host 时应回退为仅 'self'，实际：%s", csp)
	}

	// 可信代理且 X-Forwarded-Proto=https 时，CSP 仅允许 wss 来源。
	server.trustedProxies, err = parseTrustedProxies([]string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("解析可信代理失败：%v", err)
	}
	httpsReq := httptest.NewRequest(http.MethodGet, "https://example.test/login", nil)
	httpsReq.Host = "example.test"
	httpsReq.RemoteAddr = "127.0.0.1:12345"
	httpsReq.Header.Set("X-Forwarded-Proto", "https")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httpsReq)
	csp = rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "connect-src 'self' wss://example.test;") {
		t.Fatalf("HTTPS 请求应仅允许 wss 来源，实际：%s", csp)
	}
	if strings.Contains(csp, "ws://example.test") {
		t.Fatalf("HTTPS 请求不应再允许明文 ws 来源，实际：%s", csp)
	}
}

func TestSanitizeLogField(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"普通文本保持不变", "普通命令", "普通命令"},
		{"换行被转义", "a\nb", `a\u000ab`},
		{"回车被转义", "a\rb", `a\u000db`},
		{"ANSI 转义被转义", "a\x1b[31mb", `a\u001b[31mb`},
		{"Unicode 行分隔符被转义", "a\u2028b", `a\u2028b`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeLogField(tc.input); got != tc.want {
				t.Fatalf("sanitizeLogField(%q) = %q，期望 %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestLoginFailureLogEscapesUsername(t *testing.T) {
	store, _, _, _ := newTestStore(t, false)
	server, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer server.Close()
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	var logs syncLogBuffer
	originalWriter := log.Writer()
	originalFlags := log.Flags()
	log.SetOutput(&logs)
	defer func() {
		log.SetOutput(originalWriter)
		log.SetFlags(originalFlags)
	}()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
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

	resp, err = client.PostForm(httpServer.URL+"/login", url.Values{
		"_csrf":    {csrf},
		"username": {"evil\n伪造日志"},
		"password": {"wrong-password"},
	})
	if err != nil {
		t.Fatalf("提交登录失败：%v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	waitForLog(t, &logs, "登录用户 evil\\u000a伪造日志")
	if strings.Contains(logs.String(), "登录用户 evil\n") {
		t.Fatalf("登录失败日志不应包含未转义换行：%q", logs.String())
	}
}

func TestSetupInvalidTokenRateLimit(t *testing.T) {
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("打开配置失败：%v", err)
	}
	server, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	defer server.Close()
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(httpServer.URL + "/setup")
	if err != nil {
		t.Fatalf("访问初始化页失败：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	csrf := extractCSRF(t, body)

	postSetup := func(token string) int {
		t.Helper()
		resp, postErr := client.PostForm(httpServer.URL+"/setup", url.Values{
			"_csrf":            {csrf},
			"setup_token":      {token},
			"project_name":     {"生产项目"},
			"description":      {"限流测试"},
			"username":         {"admin"},
			"password":         {"admin1234"},
			"password_confirm": {"admin1234"},
		})
		if postErr != nil {
			t.Fatalf("提交初始化失败：%v", postErr)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}

	for i := 0; i < 4; i++ {
		if status := postSetup("错误令牌"); status != http.StatusForbidden {
			t.Fatalf("第 %d 次错误令牌应返回 403，实际：%d", i+1, status)
		}
	}
	if status := postSetup("错误令牌"); status != http.StatusTooManyRequests {
		t.Fatalf("第 5 次错误令牌应触发限流返回 429，实际：%d", status)
	}
	// 锁定期间即使提交正确令牌也应被限流，且系统仍未初始化。
	if status := postSetup(server.SetupToken()); status != http.StatusTooManyRequests {
		t.Fatalf("锁定期间应返回 429，实际：%d", status)
	}
	if store.Initialized() {
		t.Fatal("限流期间不应完成初始化")
	}
}
