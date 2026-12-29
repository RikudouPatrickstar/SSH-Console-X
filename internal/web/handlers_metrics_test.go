package web

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"ssh-console-x/internal/config"
	"ssh-console-x/internal/monitor"
)

type metricsTestEnv struct {
	store   *config.Store
	web     *Server
	http    *httptest.Server
	client  *http.Client
	project *config.Project
	session string
}

func loginTestClient(t *testing.T, baseURL, username, password string) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(baseURL + "/login")
	if err != nil {
		t.Fatalf("打开登录页失败：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	csrf := extractCSRF(t, body)
	resp, err = client.PostForm(baseURL+"/login", url.Values{
		"_csrf": {csrf}, "username": {username}, "password": {password},
	})
	if err != nil {
		t.Fatalf("登录失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("登录应成功跳转，实际状态码 %d", resp.StatusCode)
	}
	return client
}

func newMetricsTestEnv(t *testing.T) *metricsTestEnv {
	t.Helper()
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatalf("打开配置失败：%v", err)
	}
	if err := store.Initialize("监控测试项目", "", "admin", "admin1234"); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	t.Cleanup(func() {
		httpServer.Close()
		webServer.Close()
	})
	project := store.ListProjects()[0]
	return &metricsTestEnv{
		store:   store,
		web:     webServer,
		http:    httpServer,
		client:  loginTestClient(t, httpServer.URL, "admin", "admin1234"),
		project: project,
	}
}

func (e *metricsTestEnv) getJSON(t *testing.T, path string) (monitor.ProjectMetrics, string) {
	t.Helper()
	resp, err := e.client.Get(e.http.URL + path)
	if err != nil {
		t.Fatalf("GET %s 失败：%v", path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s 状态码应为 200，实际 %d：%s", path, resp.StatusCode, string(body))
	}
	if !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatalf("指标接口应设置 Cache-Control: no-store，实际 %q", resp.Header.Get("Cache-Control"))
	}
	var metrics monitor.ProjectMetrics
	if err := json.Unmarshal(body, &metrics); err != nil {
		t.Fatalf("解析指标 JSON 失败：%v，内容：%s", err, string(body))
	}
	return metrics, string(body)
}

func (e *metricsTestEnv) getPage(t *testing.T, path string) (int, string) {
	t.Helper()
	resp, err := e.client.Get(e.http.URL + path)
	if err != nil {
		t.Fatalf("GET %s 失败：%v", path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// scriptedMetricsExec 模拟 Linux 远端资源监控命令输出。
func scriptedMetricsExec() func(command string) (string, int, bool) {
	var sequence atomic.Int64
	const memInfo = "MemTotal: 1000 kB\nMemAvailable: 400 kB\n"
	cpuStat := func(seq int64) string {
		user := 100 + 20*seq
		idle := 100 + 80*seq
		return fmt.Sprintf("cpu  %d 0 0 %d 0 0 0 0\ncpu0 1 2 3 4\n", user, idle)
	}
	return func(command string) (string, int, bool) {
		switch {
		case strings.Contains(command, "__SCX_MEMINFO__"):
			seq := sequence.Add(1) - 1
			return cpuStat(seq) + "\n__SCX_MEMINFO__\n" + memInfo, 0, true
		case command == "sleep 1; cat /proc/stat":
			seq := sequence.Add(1) - 1
			return cpuStat(seq), 0, true
		case strings.HasPrefix(command, "LC_ALL=C df -Pk "):
			mount := strings.TrimPrefix(command, "LC_ALL=C df -Pk ")
			mount = strings.Trim(mount, "'")
			if mount == "/missing" {
				return "", 1, true
			}
			return "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 1000 300 600 34% " + mount + "\n", 0, true
		}
		return "", 0, false
	}
}

func createLinuxTestServer(t *testing.T, env *metricsTestEnv) (*config.Server, *fakeSSHServer, string) {
	t.Helper()
	fake := startFakeSSHServer(t, "secret")
	fake.setExecHandler(scriptedMetricsExec())
	host, portText, err := net.SplitHostPort(fake.addr)
	if err != nil {
		t.Fatalf("解析测试 SSH 地址失败：%v", err)
	}
	port, _ := strconv.Atoi(portText)
	created, err := env.store.CreateServer(env.project.ID, config.ServerInput{
		Name:       "Linux 主机",
		Host:       host,
		Port:       port,
		DiskMounts: []string{"/", "/data", "/missing"},
	}, config.ServerAccountInput{Username: "root", AuthType: config.AuthPassword, Password: "secret"})
	if err != nil {
		t.Fatalf("创建测试服务器失败：%v", err)
	}
	fingerprint := ssh.FingerprintSHA256(fake.signer.PublicKey())
	if err := env.store.SetHostKeyFingerprint(env.project.ID, created.ID, fingerprint); err != nil {
		t.Fatalf("记录主机指纹失败：%v", err)
	}
	return created, fake, fake.addr
}

func TestProjectMetricsAPIAndDashboard(t *testing.T) {
	env := newMetricsTestEnv(t)
	server, _, _ := createLinuxTestServer(t, env)
	apiPath := "/api/projects/" + env.project.ID + "/metrics"

	// 未登录请求返回 JSON 401。
	anonymous := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := anonymous.Get(env.http.URL + apiPath)
	if err != nil {
		t.Fatalf("匿名请求失败：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "unauthorized") {
		t.Fatalf("未登录请求应返回 401 JSON，实际 %d %s", resp.StatusCode, string(body))
	}

	// 普通成员无项目权限时返回 403。
	if _, err := env.store.AddUser("member", "member1234", config.RoleMember); err != nil {
		t.Fatalf("创建普通成员失败：%v", err)
	}
	memberClient := loginTestClient(t, env.http.URL, "member", "member1234")
	memberResp, err := memberClient.Get(env.http.URL + apiPath)
	if err != nil {
		t.Fatalf("成员请求失败：%v", err)
	}
	memberResp.Body.Close()
	if memberResp.StatusCode != http.StatusForbidden {
		t.Fatalf("无项目权限应返回 403，实际 %d", memberResp.StatusCode)
	}

	// 轮询直到首次探测成功。
	deadline := time.Now().Add(4 * time.Second)
	var metrics monitor.ProjectMetrics
	var raw string
	for {
		metrics, raw = env.getJSON(t, apiPath)
		item := metrics.Servers[server.ID]
		if item.Status == monitor.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待资源指标采集成功超时，当前：%+v", item)
		}
		time.Sleep(30 * time.Millisecond)
	}
	item := metrics.Servers[server.ID]
	if item.CPUPercent == nil || *item.CPUPercent != 20 {
		t.Fatalf("CPU 使用率应为 20，实际 %+v", item.CPUPercent)
	}
	if item.MemPercent == nil || *item.MemPercent != 60 || item.MemUsed == nil || item.MemTotal == nil {
		t.Fatalf("内存指标错误：%+v", item)
	}
	if len(item.Disks) != 3 {
		t.Fatalf("应返回 3 个挂载点，实际 %+v", item.Disks)
	}
	if item.Disks[0].Mount != "/" || item.Disks[0].Percent != 33.3 || item.Disks[0].Error != "" {
		t.Fatalf("/ 磁盘指标错误：%+v", item.Disks[0])
	}
	if item.Disks[1].Mount != "/data" || item.Disks[1].Error != "" {
		t.Fatalf("/data 磁盘指标错误：%+v", item.Disks[1])
	}
	if item.Disks[2].Mount != "/missing" || item.Disks[2].Error == "" || item.Disks[2].Percent != 0 {
		t.Fatalf("/missing 应仅该项报错：%+v", item.Disks[2])
	}
	if item.CollectedAt == "" || metrics.RefreshedAt == "" || metrics.PollAfterSeconds < 2 || metrics.PollAfterSeconds > 15 {
		t.Fatalf("响应元数据错误：%+v", metrics)
	}
	for _, sensitive := range []string{"secret", "password", "privateKey", "private_key", "pw"} {
		if strings.Contains(strings.ToLower(raw), strings.ToLower(`"`+sensitive+`"`)) {
			t.Fatalf("指标接口不应泄露凭据字段 %s：%s", sensitive, raw)
		}
	}

	// 强制刷新请求可用且仍受去重约束。
	forceMetrics, _ := env.getJSON(t, apiPath+"?refresh=1")
	if forceMetrics.RefreshedAt == "" {
		t.Fatal("强制刷新应返回有效响应")
	}

	// 服务器列表页面渲染缓存指标、图标、列结构与刷新按钮。
	status, html := env.getPage(t, "/projects/"+env.project.ID)
	if status != http.StatusOK {
		t.Fatalf("服务器列表页状态码应为 200，实际 %d", status)
	}
	for _, snippet := range []string{
		`<th class="th-metrics"><span class="th-metrics-inner">资源使用率`,
		`id="metrics-refresh-button"`,
		`aria-label="刷新资源使用率"`,
		`data-metrics-project="` + env.project.ID + `"`,
		`colspan="7"`,
		`data-metrics-server="` + server.ID + `"`,
		`data-status="ok"`,
		`class="metric-row metric-cpu"`,
		`class="metric-row metric-mem"`,
		`class="metric-row metric-disk`,
		`class="metric-meta"`,
		`aria-label="CPU 使用率 20%"`,
		`aria-label="磁盘 / 使用率 33.3%`,
	} {
		if !strings.Contains(html, snippet) {
			t.Fatalf("服务器列表页缺少片段：%s", snippet)
		}
	}
	if !strings.Contains(html, "挂载点不存在或未挂载") {
		t.Fatal("磁盘错误原因应出现在页面中")
	}
	if strings.Contains(html, "secret") {
		t.Fatal("页面不应输出 SSH 凭据")
	}
}

func TestProjectMetricsDerivedStatusesAndFormValidation(t *testing.T) {
	env := newMetricsTestEnv(t)
	apiPath := "/api/projects/" + env.project.ID + "/metrics"

	// 未信任主机不发起监控连接，直接显示待首次连接。
	untrusted, err := env.store.CreateServer(env.project.ID, config.ServerInput{
		Name: "未信任主机", Host: "127.0.0.1", Port: 1,
	}, config.ServerAccountInput{Username: "root", AuthType: config.AuthPassword, Password: "secret"})
	if err != nil {
		t.Fatalf("创建未信任服务器失败：%v", err)
	}
	metrics, _ := env.getJSON(t, apiPath)
	if metrics.Servers[untrusted.ID].Status != monitor.StatusUntrusted {
		t.Fatalf("未信任服务器状态应为 untrusted，实际 %+v", metrics.Servers[untrusted.ID])
	}
	_, html := env.getPage(t, "/projects/"+env.project.ID)
	if !strings.Contains(html, "待首次连接") {
		t.Fatal("列表页应显示待首次连接状态")
	}

	// 编辑页表单回填资源监控区域。
	disabled := false
	server, err := env.store.CreateServer(env.project.ID, config.ServerInput{
		Name: "资源监控主机", Host: "10.0.0.9", Port: 22,
		MonitorEnabled: &disabled, DiskMounts: []string{"/", "/data"},
	}, config.ServerAccountInput{Username: "root", AuthType: config.AuthPassword, Password: "secret"})
	if err != nil {
		t.Fatalf("创建服务器失败：%v", err)
	}
	status, editHTML := env.getPage(t, "/projects/"+env.project.ID+"/servers/"+server.ID+"/edit")
	if status != http.StatusOK {
		t.Fatalf("编辑页状态码应为 200，实际 %d", status)
	}
	for _, snippet := range []string{`id="server-monitor-enabled"`, `name="monitor_enabled"`, `id="server-disk-mounts"`, `name="disk_mounts"`, "资源监控", "/data", "readonly"} {
		if !strings.Contains(editHTML, snippet) {
			t.Fatalf("服务器编辑页缺少监控表单片段：%s", snippet)
		}
	}
	if strings.Contains(editHTML, `name="monitor_enabled" value="1" checked`) {
		t.Fatal("已关闭监控的服务器不应回填勾选状态")
	}

	csrf := extractCSRF(t, []byte(editHTML))
	postUpdate := func(values url.Values) (int, string) {
		t.Helper()
		values.Set("_csrf", csrf)
		values.Set("name", "资源监控主机")
		values.Set("host", "10.0.0.9")
		values.Set("port", "22")
		values.Set("default_account_id", server.DefaultAccountID)
		resp, postErr := env.client.PostForm(env.http.URL+"/projects/"+env.project.ID+"/servers/"+server.ID, values)
		if postErr != nil {
			t.Fatalf("提交服务器表单失败：%v", postErr)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}

	// 相对路径校验失败并回填。
	code, body := postUpdate(url.Values{"monitor_enabled": {"1"}, "disk_mounts": {"relative/path"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "绝对路径") {
		t.Fatalf("非法挂载点应返回 422 与中文错误，实际 %d", code)
	}
	// 超过 8 个挂载点校验失败。
	tooMany := "/a\n/b\n/c\n/d\n/e\n/f\n/g\n/h\n/i"
	code, body = postUpdate(url.Values{"monitor_enabled": {"1"}, "disk_mounts": {tooMany}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "最多配置 8 个") {
		t.Fatalf("超过 8 个挂载点应返回 422 与中文错误，实际 %d", code)
	}

	// 取消勾选并提交合法挂载点：关闭监控、规范化尾部斜杠并去重。
	resp, err := func() (*http.Response, error) {
		values := url.Values{
			"_csrf":              {csrf},
			"name":               {"资源监控主机"},
			"host":               {"10.0.0.9"},
			"port":               {"22"},
			"default_account_id": {server.DefaultAccountID},
			"disk_mounts":        {"/x/\n/x\n/data"},
		}
		return env.client.PostForm(env.http.URL+"/projects/"+env.project.ID+"/servers/"+server.ID, values)
	}()
	if err != nil {
		t.Fatalf("提交合法监控表单失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("合法表单应保存成功跳转，实际 %d", resp.StatusCode)
	}
	updated, err := env.store.GetServer(env.project.ID, server.ID)
	if err != nil {
		t.Fatalf("读取更新后的服务器失败：%v", err)
	}
	if updated.MonitoringEnabled() {
		t.Fatal("未勾选资源监控时应保存为关闭")
	}
	if len(updated.DiskMounts) != 2 || updated.DiskMounts[0] != "/x" || updated.DiskMounts[1] != "/data" {
		t.Fatalf("挂载点应规范化并去重：%v", updated.DiskMounts)
	}
	metrics, _ = env.getJSON(t, apiPath)
	if metrics.Servers[server.ID].Status != monitor.StatusDisabled {
		t.Fatalf("关闭监控的服务器状态应为 disabled，实际 %+v", metrics.Servers[server.ID])
	}
}

func TestMetricsTemplatesAndAssetsContainRequiredHooks(t *testing.T) {
	indexRaw, err := fs.ReadFile(templateFiles, "templates/index.html")
	if err != nil {
		t.Fatalf("读取服务器列表模板失败：%v", err)
	}
	index := string(indexRaw)
	for _, snippet := range []string{
		`class="th-metrics"`, `class="th-metrics-inner"`, `id="metrics-refresh-button"`, `class="metrics-refresh-icon"`, `aria-label="刷新资源使用率"`, `data-metrics-server`, `colspan="7"`,
		`class="mobile-select-all"`, `id="server-select-all-mobile"`, `id="mobile-metrics-refresh-button"`, `class="mobile-metrics-refresh-button"`, `刷新资源`,
		`aria-hidden="true"`, `class="metric-icon"`, `class="metric-bar"`, `class="metric-value"`, `class="metric-meta"`,
		`metrics-status-text`, `metrics-stale-note`, `data-metrics-project`,
	} {
		if !strings.Contains(index, snippet) {
			t.Fatalf("服务器列表模板缺少片段：%s", snippet)
		}
	}
	formRaw, err := fs.ReadFile(templateFiles, "templates/server_form.html")
	if err != nil {
		t.Fatalf("读取服务器表单模板失败：%v", err)
	}
	form := string(formRaw)
	for _, snippet := range []string{
		`name="monitor_enabled"`, `name="disk_mounts"`, `server-monitor-enabled`, `server-disk-mounts`,
		`role="switch"`, `class="monitor-switch"`, `monitor-head-row`, `monitor-mounts-field`,
	} {
		if !strings.Contains(form, snippet) {
			t.Fatalf("服务器表单模板缺少片段：%s", snippet)
		}
	}
	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"function initResourceMetrics()", "METRICS_SPIN_CYCLE_MS", "animationiteration", "pollAfterSeconds", "refresh=1", "visibilitychange",
		"data-metrics-server", "renderMetricsCell", "metric-meta", "initMonitorForm", "server-monitor-enabled",
		"server-select-all-mobile", "mobile-metrics-refresh-button",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("监控脚本缺少片段：%s", snippet)
		}
	}
	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		".server-cell-metrics", ".metric-green", ".metric-yellow", ".metric-red",
		".metrics-status", ".monitor-toggle", ".monitor-head-row", ".monitor-switch", "grid-area: metrics",
		".th-metrics-inner", ".metrics-refresh-button", ".metrics-refresh-button.is-loading svg", "@keyframes metrics-refresh-spin", "prefers-reduced-motion",
		".mobile-select-all", ".mobile-metrics-refresh-button",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("监控样式缺少片段：%s", snippet)
		}
	}
	requireCSSRule(t, css, ".mobile-select-all", "display: none;")
	requireCSSRule(t, css, ".server-command-controls .mobile-select-all",
		"display: inline-flex;", "align-items: center;", "gap: 6px;", "min-height: 32px;",
		"font-size: 13px;", "font-weight: 600;", "color: var(--text-secondary);", "white-space: nowrap;", "cursor: pointer;")
	requireCSSRule(t, css, ".server-command-bar .server-command-controls .search-box",
		"flex: 1 1 100%;", "min-width: 0;")
	requireCSSRule(t, css, ".server-command-controls .mobile-metrics-refresh-button",
		"display: inline-flex;", "margin-left: auto;", "height: 32px;", "padding: 0 9px;")
	requireCSSRule(t, css, ".server-command-controls .mobile-metrics-refresh-button.is-loading svg",
		"animation: metrics-refresh-spin 0.9s linear infinite;")
	requireCSSRule(t, css, ".server-command-controls .mobile-metrics-refresh-button:hover:not(:disabled)", "border-color: #bfdbfe;")
}
