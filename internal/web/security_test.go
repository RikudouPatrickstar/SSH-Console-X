package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
