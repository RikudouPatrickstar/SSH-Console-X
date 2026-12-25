package monitor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"ssh-console-x/internal/config"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 12, 25, 21, 50, 0, 0, time.FixedZone("CST", 8*3600))}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type fakeSource struct {
	mu              sync.Mutex
	cfg             config.MonitorConfig
	projects        map[string]*config.Project
	getProjectCalls int
}

func newFakeSource(project *config.Project) *fakeSource {
	cfg := config.MonitorConfig{
		Enabled:                   true,
		IntervalSeconds:           5,
		TimeoutSeconds:            2,
		DiskTimeoutSeconds:        1,
		Concurrency:               10,
		IdleCloseSeconds:          60,
		UnsupportedRecheckSeconds: 86400,
	}
	projects := make(map[string]*config.Project)
	if project != nil {
		projects[project.ID] = cloneProjectForTest(project)
	}
	return &fakeSource{cfg: cfg, projects: projects}
}

func (s *fakeSource) MonitorConfig() config.MonitorConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

func (s *fakeSource) GetProject(id string) (*config.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getProjectCalls++
	project, ok := s.projects[id]
	if !ok || project == nil {
		return nil, config.ErrProjectNotFound
	}
	return cloneProjectForTest(project), nil
}

func (s *fakeSource) getProjectCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getProjectCalls
}

func (s *fakeSource) setConfig(cfg config.MonitorConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
}

func (s *fakeSource) updateConfig(fn func(*config.MonitorConfig)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.cfg)
}

func (s *fakeSource) updateProject(id string, fn func(*config.Project)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if project := s.projects[id]; project != nil {
		fn(project)
	}
}

func (s *fakeSource) removeProject(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.projects, id)
}

func cloneProjectForTest(project *config.Project) *config.Project {
	if project == nil {
		return nil
	}
	copied := *project
	copied.Servers = make([]*config.Server, len(project.Servers))
	for i, server := range project.Servers {
		if server == nil {
			continue
		}
		sc := *server
		if server.MonitorEnabled != nil {
			v := *server.MonitorEnabled
			sc.MonitorEnabled = &v
		}
		sc.DiskMounts = append([]string(nil), server.DiskMounts...)
		sc.Accounts = make([]*config.ServerAccount, len(server.Accounts))
		for j, account := range server.Accounts {
			if account == nil {
				continue
			}
			ac := *account
			sc.Accounts[j] = &ac
		}
		copied.Servers[i] = &sc
	}
	return &copied
}

func boolPtr(value bool) *bool {
	return &value
}

func makeTestServer(id string) *config.Server {
	return &config.Server{
		ID:                 id,
		Name:               "server-" + id,
		Host:               "10.0.0.1",
		Port:               22,
		HostKeyFingerprint: "SHA256:trusted",
		DefaultAccountID:   "acc-" + id,
		Accounts: []*config.ServerAccount{{
			ID:       "acc-" + id,
			Username: "root",
			AuthType: config.AuthPassword,
			Password: "pw",
		}},
	}
}

func makeTestProject(servers ...*config.Server) *config.Project {
	return &config.Project{ID: "p1", Name: "项目一", Servers: servers}
}

type fakeDialer struct {
	mu        sync.Mutex
	dials     []dialTarget
	conns     []*scriptedConn
	makeConn  func(ctx context.Context, target dialTarget, index int) (Conn, error)
	blockCh   chan struct{}
	dialCalls int
}

func (d *fakeDialer) Dial(ctx context.Context, target dialTarget) (Conn, error) {
	d.mu.Lock()
	index := d.dialCalls
	d.dialCalls++
	d.dials = append(d.dials, target)
	block := d.blockCh
	makeConn := d.makeConn
	d.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if makeConn == nil {
		return nil, errors.New("未配置假连接")
	}
	conn, err := makeConn(ctx, target, index)
	if err != nil {
		return nil, err
	}
	if scripted, ok := conn.(*scriptedConn); ok {
		d.mu.Lock()
		d.conns = append(d.conns, scripted)
		d.mu.Unlock()
	}
	return conn, nil
}

func (d *fakeDialer) dialCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dialCalls
}

func (d *fakeDialer) connList() []*scriptedConn {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]*scriptedConn(nil), d.conns...)
}

func healthyConnFactory(conn *scriptedConn) func(context.Context, dialTarget, int) (Conn, error) {
	return func(context.Context, dialTarget, int) (Conn, error) {
		scriptHealthy(conn)
		return conn, nil
	}
}

type logRecorder struct {
	mu       sync.Mutex
	messages []string
}

func (l *logRecorder) Logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.messages = append(l.messages, fmt.Sprintf(format, args...))
}

func (l *logRecorder) countContaining(substr string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	count := 0
	for _, message := range l.messages {
		if strings.Contains(message, substr) {
			count++
		}
	}
	return count
}

func waitFor(t *testing.T, timeout time.Duration, description string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", description)
}

func waitStatus(t *testing.T, c *Collector, projectID, serverID string, want Status) ServerMetrics {
	t.Helper()
	var last ServerMetrics
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		metrics := c.EnsureProject(projectID, false)
		last = metrics.Servers[serverID]
		if last.Status == want {
			return last
		}
		time.Sleep(3 * time.Millisecond)
	}
	t.Fatalf("等待服务器 %s 状态变为 %s 超时，当前 %+v", serverID, want, last)
	return last
}

func countCommands(conn *scriptedConn, command string) int {
	count := 0
	for _, item := range conn.commands() {
		if item == command {
			count++
		}
	}
	return count
}

func TestDerivedStatusesNeverDial(t *testing.T) {
	disabled := makeTestServer("disabled")
	disabled.MonitorEnabled = boolPtr(false)
	untrusted := makeTestServer("untrusted")
	untrusted.HostKeyFingerprint = ""
	noAccount := makeTestServer("noaccount")
	noAccount.DefaultAccountID = "missing"
	noAccount.Accounts = nil
	incomplete := makeTestServer("incomplete")
	incomplete.Accounts[0].AuthType = config.AuthPrivateKey
	incomplete.Accounts[0].PrivateKey = ""
	okServer := makeTestServer("ok")

	source := newFakeSource(makeTestProject(disabled, untrusted, noAccount, incomplete, okServer))
	dialer := &fakeDialer{makeConn: func(context.Context, dialTarget, int) (Conn, error) {
		conn := newScriptedConn()
		scriptHealthy(conn)
		return conn, nil
	}}
	clock := newTestClock()
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(func(string, ...any) {}))
	defer collector.Close()

	metrics := collector.EnsureProject("p1", false)
	want := map[string]Status{
		"disabled":   StatusDisabled,
		"untrusted":  StatusUntrusted,
		"noaccount":  StatusNoAccount,
		"incomplete": StatusIncomplete,
		"ok":         StatusPending,
	}
	for id, status := range want {
		if metrics.Servers[id].Status != status {
			t.Fatalf("服务器 %s 初始状态应为 %s，实际 %s", id, status, metrics.Servers[id].Status)
		}
	}
	if metrics.PollAfterSeconds != 2 {
		t.Fatalf("存在 pending 时 pollAfterSeconds 应为 2，实际 %d", metrics.PollAfterSeconds)
	}
	waitStatus(t, collector, "p1", "ok", StatusOK)
	if dialer.dialCount() != 1 {
		t.Fatalf("仅可监控服务器应建立连接，实际拨号 %d 次", dialer.dialCount())
	}
	if len(dialer.dials) != 1 || dialer.dials[0].Fingerprint != "SHA256:trusted" {
		t.Fatalf("拨号目标应携带已信任指纹：%+v", dialer.dials)
	}

	// 全局关闭时全部服务器为 disabled，不发起任何连接。
	source.updateConfig(func(cfg *config.MonitorConfig) { cfg.Enabled = false })
	collector.Wake()
	metrics = collector.EnsureProject("p1", false)
	for id := range want {
		if metrics.Servers[id].Status != StatusDisabled {
			t.Fatalf("全局关闭后服务器 %s 应为 disabled，实际 %s", id, metrics.Servers[id].Status)
		}
	}
	for _, conn := range dialer.connList() {
		if !conn.isClosed() {
			t.Fatal("全局关闭后应关闭已有监控连接")
		}
	}
	if dialer.dialCount() != 1 {
		t.Fatalf("全局关闭后不应再拨号，实际 %d 次", dialer.dialCount())
	}
}

func TestCollectReuseIntervalAndBackoffRetention(t *testing.T) {
	source := newFakeSource(makeTestProject(makeTestServer("s1")))
	conn := newScriptedConn()
	conn.push(systemProbeCommand,
		fakeRunResponse{result: ExecResult{Stdout: systemOKOutput(testCPUFirst, testMemInfo)}},
		fakeRunResponse{result: ExecResult{Stdout: systemOKOutput("cpu  140 0 0 260 0 0 0 0\n", testMemInfo)}},
		fakeRunResponse{err: errors.New("connection reset")},
	)
	conn.set(cpuSampleCommand, fakeRunResponse{result: ExecResult{Stdout: testCPUSecond}})
	conn.setPrefix("LC_ALL=C df -Pk ", fakeRunResponse{result: ExecResult{Stdout: testDFRoot}})

	conn2 := newScriptedConn()
	conn2.set(systemProbeCommand, fakeRunResponse{result: ExecResult{Stdout: systemOKOutput(testCPUSecond, testMemInfo)}})
	conn2.set(cpuSampleCommand, fakeRunResponse{result: ExecResult{Stdout: "cpu  140 0 0 260 0 0 0 0\n"}})
	conn2.setPrefix("LC_ALL=C df -Pk ", fakeRunResponse{result: ExecResult{Stdout: testDFRoot}})

	dialer := &fakeDialer{makeConn: func(_ context.Context, _ dialTarget, index int) (Conn, error) {
		if index == 0 {
			return conn, nil
		}
		return conn2, nil
	}}
	clock := newTestClock()
	logs := &logRecorder{}
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(logs.Logf))
	defer collector.Close()

	metrics := collector.EnsureProject("p1", false)
	if metrics.Servers["s1"].Status != StatusPending {
		t.Fatalf("首次应为 pending，实际 %s", metrics.Servers["s1"].Status)
	}
	okMetrics := waitStatus(t, collector, "p1", "s1", StatusOK)
	if okMetrics.CPUPercent == nil || *okMetrics.CPUPercent != 20 {
		t.Fatalf("CPU 使用率应为 20，实际 %+v", okMetrics.CPUPercent)
	}
	if okMetrics.MemPercent == nil || *okMetrics.MemPercent != 60 {
		t.Fatalf("内存使用率应为 60，实际 %+v", okMetrics.MemPercent)
	}
	if len(okMetrics.Disks) != 1 || okMetrics.Disks[0].Mount != "/" || okMetrics.Disks[0].Percent != 33.3 {
		t.Fatalf("磁盘指标错误：%+v", okMetrics.Disks)
	}
	if dialer.dialCount() != 1 {
		t.Fatalf("初次探测应只拨号一次，实际 %d", dialer.dialCount())
	}
	if countCommands(conn, cpuSampleCommand) != 1 {
		t.Fatal("首次采集应执行一次 sleep 1 二次采样")
	}
	metrics = collector.EnsureProject("p1", false)
	if metrics.PollAfterSeconds != 15 {
		t.Fatalf("全部正常时 pollAfterSeconds 应为 15，实际 %d", metrics.PollAfterSeconds)
	}

	// 未到 5 秒间隔不应重复采集。
	clock.Advance(4 * time.Second)
	time.Sleep(30 * time.Millisecond)
	if countCommands(conn, systemProbeCommand) != 1 {
		t.Fatalf("未到刷新间隔不应重复探测，实际 %d 次", countCommands(conn, systemProbeCommand))
	}

	// 到间隔后复用连接、使用历史 CPU 样本（不再 sleep 1）。
	clock.Advance(1500 * time.Millisecond)
	waitFor(t, 2*time.Second, "第二次成功采集", func() bool {
		return countCommands(conn, systemProbeCommand) >= 2
	})
	waitStatus(t, collector, "p1", "s1", StatusOK)
	if dialer.dialCount() != 1 {
		t.Fatalf("连接正常时应复用长连接，实际拨号 %d 次", dialer.dialCount())
	}
	if countCommands(conn, cpuSampleCommand) != 1 {
		t.Fatalf("已有历史样本时不应再次 sleep 1 采样，实际 %d 次", countCommands(conn, cpuSampleCommand))
	}

	// 第三次采集连接出错：进入 error 并保留上次成功值，同时按 5 秒退避。
	clock.Advance(5 * time.Second)
	waitStatus(t, collector, "p1", "s1", StatusError)
	metrics = collector.EnsureProject("p1", false)
	item := metrics.Servers["s1"]
	if item.Status != StatusError || item.Error == "" {
		t.Fatalf("连接失败应进入 error 并带错误原因：%+v", item)
	}
	if item.CPUPercent == nil || *item.CPUPercent != 20 || len(item.Disks) != 1 {
		t.Fatalf("失败后应保留上次成功指标：%+v", item)
	}
	if metrics.PollAfterSeconds < 2 || metrics.PollAfterSeconds > 5 {
		t.Fatalf("退避期间 pollAfterSeconds 应在 2-5 秒之间，实际 %d", metrics.PollAfterSeconds)
	}
	if !conn.isClosed() {
		t.Fatal("连接级错误后应关闭旧连接")
	}

	// 退避中提前推进 4 秒不应重连。
	clock.Advance(4 * time.Second)
	time.Sleep(30 * time.Millisecond)
	if dialer.dialCount() != 1 {
		t.Fatalf("退避未到期不应重连，实际拨号 %d 次", dialer.dialCount())
	}
	// 到期后重连并恢复；恢复间隔回到 5 秒。
	clock.Advance(1500 * time.Millisecond)
	waitStatus(t, collector, "p1", "s1", StatusOK)
	if dialer.dialCount() != 2 {
		t.Fatalf("退避到期应重新拨号，实际 %d 次", dialer.dialCount())
	}
	if logs.countContaining("采集失败") != 1 {
		t.Fatalf("首次失败应只记录一次日志，实际 %d 次", logs.countContaining("采集失败"))
	}
	if logs.countContaining("已恢复") != 1 {
		t.Fatalf("恢复成功应只记录一次日志，实际 %d 次", logs.countContaining("已恢复"))
	}
}

func TestForceRefreshBypassesBackoff(t *testing.T) {
	source := newFakeSource(makeTestProject(makeTestServer("s1")))
	failConn1 := newScriptedConn()
	failConn1.push(systemProbeCommand, fakeRunResponse{err: errors.New("down")})
	failConn2 := newScriptedConn()
	failConn2.push(systemProbeCommand, fakeRunResponse{err: errors.New("down")})
	healthyConn := newScriptedConn()
	scriptHealthy(healthyConn)

	dialer := &fakeDialer{makeConn: func(_ context.Context, _ dialTarget, index int) (Conn, error) {
		switch index {
		case 0:
			return failConn1, nil
		case 1:
			return failConn2, nil
		default:
			return healthyConn, nil
		}
	}}
	clock := newTestClock()
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(func(string, ...any) {}))
	defer collector.Close()

	waitStatus(t, collector, "p1", "s1", StatusError)
	// 连续失败两次后退避应已达到 10 秒。
	clock.Advance(5 * time.Second)
	waitFor(t, 2*time.Second, "第二次失败", func() bool {
		return dialer.dialCount() >= 2
	})
	waitStatus(t, collector, "p1", "s1", StatusError)

	// 强制刷新应立即重试，不等 10 秒退避。
	metrics := collector.EnsureProject("p1", true)
	if metrics.PollAfterSeconds != 2 {
		t.Fatalf("强制刷新后 pollAfterSeconds 应为 2，实际 %d", metrics.PollAfterSeconds)
	}
	waitStatus(t, collector, "p1", "s1", StatusOK)
	if dialer.dialCount() != 3 {
		t.Fatalf("强制刷新应立即重新拨号，实际拨号 %d 次", dialer.dialCount())
	}
}

func TestUnsupportedRecheckEventsAndRefresh(t *testing.T) {
	source := newFakeSource(makeTestProject(makeTestServer("s1")))
	unsupportedConn := newScriptedConn()
	unsupportedConn.set(systemProbeCommand, fakeRunResponse{result: ExecResult{Stdout: statMissingMarker + "\n" + memSeparator + "\n" + testMemInfo}})
	healthyConn := newScriptedConn()
	scriptHealthy(healthyConn)
	dialer := &fakeDialer{makeConn: func(_ context.Context, _ dialTarget, index int) (Conn, error) {
		if index == 0 {
			return unsupportedConn, nil
		}
		return healthyConn, nil
	}}
	clock := newTestClock()
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(func(string, ...any) {}))
	defer collector.Close()

	waitStatus(t, collector, "p1", "s1", StatusUnsupported)
	if !unsupportedConn.isClosed() {
		t.Fatal("unsupported 后应立即关闭连接")
	}
	// 兜底复检周期内不会再次探测。
	clock.Advance(time.Hour)
	time.Sleep(40 * time.Millisecond)
	if dialer.dialCount() != 1 {
		t.Fatalf("不支持服务器在兜底周期内不应重复探测，实际拨号 %d 次", dialer.dialCount())
	}

	// 终端成功连接后标记重检，下次 EnsureProject 探测一次并恢复。
	collector.MarkRecheck("p1", "s1")
	waitStatus(t, collector, "p1", "s1", StatusOK)
	if dialer.dialCount() != 2 {
		t.Fatalf("重检应重新连接一次，实际拨号 %d 次", dialer.dialCount())
	}

	// 再次变为不支持后，刷新按钮应强制立即复检。
	unsupportedConn2 := newScriptedConn()
	unsupportedConn2.set(systemProbeCommand, fakeRunResponse{result: ExecResult{Stdout: statMissingMarker + "\n" + memSeparator + "\n" + testMemInfo}})
	unsupportedConn2.set(cpuSampleCommand, fakeRunResponse{result: ExecResult{Stdout: testCPUSecond}})
	unsupportedConn2.setPrefix("LC_ALL=C df -Pk ", fakeRunResponse{result: ExecResult{Stdout: testDFRoot}})
	unsupportedConn2.push(systemProbeCommand,
		fakeRunResponse{result: ExecResult{Stdout: statMissingMarker + "\n" + memSeparator + "\n" + testMemInfo}},
		fakeRunResponse{result: ExecResult{Stdout: statMissingMarker + "\n" + memSeparator + "\n" + testMemInfo}},
	)
	source.updateProject("p1", func(p *config.Project) {
		p.Servers[0].DefaultAccountID = "acc-s1"
	})
	// 通过命令响应切换连接行为：让 dialer 后续返回 unsupportedConn2。
	dialer.mu.Lock()
	dialer.makeConn = func(_ context.Context, _ dialTarget, _ int) (Conn, error) {
		return unsupportedConn2, nil
	}
	dialer.mu.Unlock()
	// 等待当前连接下一轮采集命中 unsupported 响应。
	// healthyConn 默认每次成功，因此这里直接构造新连接（切换账号凭据触发连接重建）。
	source.updateProject("p1", func(p *config.Project) {
		p.Servers[0].Accounts[0].Password = "pw2"
	})
	collector.Wake()
	waitStatus(t, collector, "p1", "s1", StatusUnsupported)

	beforeRefresh := dialer.dialCount()
	metrics := collector.EnsureProject("p1", true)
	if metrics.PollAfterSeconds != 2 {
		t.Fatalf("刷新不支持服务器后 pollAfterSeconds 应为 2，实际 %d", metrics.PollAfterSeconds)
	}
	waitFor(t, 2*time.Second, "刷新后重新探测", func() bool {
		return dialer.dialCount() > beforeRefresh
	})
}

func TestIdleCloseKeepsCacheAndReconnects(t *testing.T) {
	source := newFakeSource(makeTestProject(makeTestServer("s1")))
	conn := newScriptedConn()
	scriptHealthy(conn)
	dialer := &fakeDialer{makeConn: healthyConnFactory(conn)}
	clock := newTestClock()
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(func(string, ...any) {}))
	defer collector.Close()

	waitStatus(t, collector, "p1", "s1", StatusOK)
	if conn.isClosed() {
		t.Fatal("查看期间连接应保持")
	}
	// 超过空闲回收时间且无请求：后台定时器应主动断开连接。
	clock.Advance(61 * time.Second)
	waitFor(t, 2*time.Second, "空闲回收关闭连接", func() bool { return conn.isClosed() })

	// 再次查看：首屏仍可读取缓存，并按需重新连接。
	metrics := collector.EnsureProject("p1", false)
	item := metrics.Servers["s1"]
	if item.Status != StatusOK || item.CPUPercent == nil {
		t.Fatalf("空闲回收后应保留缓存供首屏展示：%+v", item)
	}
	waitFor(t, 2*time.Second, "下次查看按需重连", func() bool { return dialer.dialCount() == 2 })
}

func TestConcurrencyLimitAndConnectionDedupe(t *testing.T) {
	project := makeTestProject(makeTestServer("s1"), makeTestServer("s2"), makeTestServer("s3"))
	source := newFakeSource(project)
	source.updateConfig(func(cfg *config.MonitorConfig) { cfg.Concurrency = 1 })
	blockCh := make(chan struct{})
	dialer := &fakeDialer{blockCh: blockCh, makeConn: func(context.Context, dialTarget, int) (Conn, error) {
		conn := newScriptedConn()
		scriptHealthy(conn)
		return conn, nil
	}}
	clock := newTestClock()
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(func(string, ...any) {}))
	defer collector.Close()

	collector.EnsureProject("p1", false)
	waitFor(t, 2*time.Second, "第一台服务器开始拨号", func() bool { return dialer.dialCount() == 1 })
	// 推进多个刷新周期，并发上限为 1，且单台服务器任务未完成不应重复入队。
	for i := 0; i < 3; i++ {
		clock.Advance(5 * time.Second)
		time.Sleep(20 * time.Millisecond)
	}
	if dialer.dialCount() != 1 {
		t.Fatalf("并发上限为 1 时不应启动更多任务，实际拨号 %d 次", dialer.dialCount())
	}
	close(blockCh)
	waitFor(t, 2*time.Second, "释放后继续处理积压任务", func() bool { return dialer.dialCount() >= 2 })
}

func TestConfigChangesRebuildCloseAndClearCache(t *testing.T) {
	source := newFakeSource(makeTestProject(makeTestServer("s1")))
	conn1 := newScriptedConn()
	scriptHealthy(conn1)
	conn2 := newScriptedConn()
	scriptHealthy(conn2)
	var mu sync.Mutex
	dialIndex := 0
	dialer := &fakeDialer{makeConn: func(context.Context, dialTarget, int) (Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		if dialIndex == 0 {
			dialIndex++
			return conn1, nil
		}
		return conn2, nil
	}}
	clock := newTestClock()
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(func(string, ...any) {}))
	defer collector.Close()

	waitStatus(t, collector, "p1", "s1", StatusOK)

	// 仅修改挂载点：清空指标缓存并立即重采，但保留连接。
	source.updateProject("p1", func(p *config.Project) {
		p.Servers[0].DiskMounts = []string{"/data/"}
	})
	collector.Wake()
	metrics := collector.EnsureProject("p1", false)
	if metrics.Servers["s1"].Status != StatusPending {
		t.Fatalf("挂载点变更后应立即清缓存进入 pending，实际 %s", metrics.Servers["s1"].Status)
	}
	ok := waitStatus(t, collector, "p1", "s1", StatusOK)
	if len(ok.Disks) != 1 || ok.Disks[0].Mount != "/data/" {
		t.Fatalf("挂载点变更后应使用新挂载点探测，实际 %+v", ok.Disks)
	}
	if dialer.dialCount() != 1 || conn1.isClosed() {
		t.Fatalf("仅修改挂载点应保留连接，实际拨号 %d 次，closed=%v", dialer.dialCount(), conn1.isClosed())
	}
	sawData := false
	for _, command := range conn1.commands() {
		if command == "LC_ALL=C df -Pk '/data/'" {
			sawData = true
		}
	}
	if !sawData {
		t.Fatal("应使用新挂载点执行 df（经单引号转义）")
	}

	// 修改凭据：关闭旧连接并重建。
	source.updateProject("p1", func(p *config.Project) {
		p.Servers[0].Accounts[0].Password = "new-pw"
	})
	collector.Wake()
	waitFor(t, 2*time.Second, "凭据变更关闭旧连接", func() bool { return conn1.isClosed() })
	waitStatus(t, collector, "p1", "s1", StatusOK)
	if dialer.dialCount() != 2 {
		t.Fatalf("凭据变更后应重建连接，实际拨号 %d 次", dialer.dialCount())
	}

	// 单台关闭：断开连接，状态变为 disabled。
	source.updateProject("p1", func(p *config.Project) {
		p.Servers[0].MonitorEnabled = boolPtr(false)
	})
	collector.Wake()
	waitFor(t, 2*time.Second, "关闭监控断开连接", func() bool { return conn2.isClosed() })
	metrics = collector.EnsureProject("p1", false)
	if metrics.Servers["s1"].Status != StatusDisabled {
		t.Fatalf("单台关闭后应为 disabled，实际 %s", metrics.Servers["s1"].Status)
	}

	// 重新开启：清缓存并立即探测。
	conn3 := newScriptedConn()
	scriptHealthy(conn3)
	dialer.mu.Lock()
	dialer.makeConn = func(context.Context, dialTarget, int) (Conn, error) { return conn3, nil }
	dialer.mu.Unlock()
	source.updateProject("p1", func(p *config.Project) {
		p.Servers[0].MonitorEnabled = boolPtr(true)
	})
	collector.Wake()
	metrics = collector.EnsureProject("p1", false)
	if metrics.Servers["s1"].Status != StatusPending {
		t.Fatalf("重新开启后应为 pending，实际 %s", metrics.Servers["s1"].Status)
	}
	waitStatus(t, collector, "p1", "s1", StatusOK)

	// 首连信任完成（指纹从空变为已信任）后自动开始监控。
	source.updateProject("p1", func(p *config.Project) {
		p.Servers[0].HostKeyFingerprint = ""
	})
	collector.Wake()
	metrics = collector.EnsureProject("p1", false)
	if metrics.Servers["s1"].Status != StatusUntrusted {
		t.Fatalf("清除指纹后应为 untrusted，实际 %s", metrics.Servers["s1"].Status)
	}
	waitFor(t, 2*time.Second, "清除指纹关闭连接", func() bool { return conn3.isClosed() })
	before := dialer.dialCount()
	source.updateProject("p1", func(p *config.Project) {
		p.Servers[0].HostKeyFingerprint = "SHA256:trusted"
	})
	collector.Wake()
	waitFor(t, 2*time.Second, "指纹恢复后重新探测", func() bool { return dialer.dialCount() > before })

	// 删除服务器：关闭连接并移除缓存。
	var activeConn *scriptedConn
	conns := dialer.connList()
	if len(conns) > 0 {
		activeConn = conns[len(conns)-1]
	}
	source.updateProject("p1", func(p *config.Project) {
		p.Servers = nil
	})
	collector.Wake()
	collector.EnsureProject("p1", false)
	if activeConn != nil {
		waitFor(t, 2*time.Second, "删除服务器关闭连接", func() bool { return activeConn.isClosed() })
	}
	metrics = collector.EnsureProject("p1", false)
	if len(metrics.Servers) != 0 {
		t.Fatalf("删除后接口不应返回该服务器：%+v", metrics.Servers)
	}
}

func TestDueCandidatesOrderedByDueTime(t *testing.T) {
	now := newTestClock().Now()
	cfg := config.MonitorConfig{
		Enabled:                   true,
		IntervalSeconds:           5,
		TimeoutSeconds:            2,
		DiskTimeoutSeconds:        1,
		Concurrency:               2,
		IdleCloseSeconds:          60,
		UnsupportedRecheckSeconds: 3600,
	}
	newState := func(projectID, serverID string, offset time.Duration, configure func(*serverState)) *serverState {
		st := &serverState{projectID: projectID, serverID: serverID, nextProbeAt: now.Add(offset)}
		if configure != nil {
			configure(st)
		}
		return st
	}
	servers := map[string]*serverState{
		"s1": newState("p1", "s1", 0, nil),
		"s2": newState("p1", "s2", -5*time.Second, nil),
		"s3": newState("p1", "s3", -2*time.Second, nil),
		"s4": newState("p1", "s4", time.Minute, nil),
		"s5": newState("p1", "s5", -10*time.Second, func(st *serverState) { st.inFlight = true }),
		"s6": newState("p1", "s6", -10*time.Second, func(st *serverState) { st.keepaliveInFlight = true }),
	}
	collector := &Collector{
		leases: map[string]time.Time{"p1": now, "p2": now, "p3": now.Add(-2 * time.Minute)},
		projects: map[string]*projectState{
			"p1": {servers: servers},
			"p2": {servers: map[string]*serverState{
				"a1": newState("p2", "a1", -3*time.Second, nil),
			}},
			"p3": {servers: map[string]*serverState{
				"x1": newState("p3", "x1", -20*time.Second, nil),
			}},
		},
	}
	got := collector.dueCandidatesLocked(now, cfg)
	want := []string{"s2", "a1", "s3", "s1"}
	if len(got) != len(want) {
		t.Fatalf("到期候选数量不正确：期望 %d，实际 %d", len(want), len(got))
	}
	for index, serverID := range want {
		if got[index].serverID != serverID {
			t.Fatalf("第 %d 个候选应为 %s，实际 %s（应优先调度最早到期的任务并跳过在途/保活/非活跃项目）",
				index, serverID, got[index].serverID)
		}
	}
}

func TestMaintainOnlyReconcilesOnWakeAndCleansDeletedProject(t *testing.T) {
	source := newFakeSource(makeTestProject(makeTestServer("s1")))
	conn := newScriptedConn()
	scriptHealthy(conn)
	dialer := &fakeDialer{makeConn: healthyConnFactory(conn)}
	clock := newTestClock()
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(func(string, ...any) {}))
	defer collector.Close()

	waitStatus(t, collector, "p1", "s1", StatusOK)
	baseline := source.getProjectCallCount()
	time.Sleep(60 * time.Millisecond)
	if got := source.getProjectCallCount(); got != baseline {
		t.Fatalf("无配置变更时后台不应反复读取项目快照：基线 %d，实际 %d", baseline, got)
	}

	// Wake 后应立即在后台对账并应用挂载点变更，无需等待页面再次请求。
	source.updateProject("p1", func(project *config.Project) {
		project.Servers[0].DiskMounts = []string{"/data/"}
	})
	collector.Wake()
	waitFor(t, 2*time.Second, "后台对账并应用挂载点变更", func() bool {
		return countCommands(conn, "LC_ALL=C df -Pk '/data/'") > 0
	})

	// 项目删除后，即使没有新的页面请求，后台对账也应清理状态与租约。
	source.removeProject("p1")
	collector.Wake()
	waitFor(t, 2*time.Second, "清理已删除项目状态", func() bool {
		collector.mu.Lock()
		defer collector.mu.Unlock()
		return len(collector.projects) == 0 && len(collector.leases) == 0
	})
}

func TestRunProbeCancelsProbeContextOnCompletion(t *testing.T) {
	conn := newScriptedConn()
	scriptHealthy(conn)
	clock := newTestClock()
	collector := &Collector{
		now:      clock.Now,
		logf:     func(string, ...any) {},
		wake:     make(chan struct{}, 1),
		projects: map[string]*projectState{},
	}
	st := &serverState{
		projectID:    "p1",
		serverID:     "s1",
		serverName:   "server-s1",
		conn:         conn,
		mounts:       []string{"/"},
		diskFailures: make(map[string]*diskFailure),
		status:       StatusPending,
		inFlight:     true,
		inFlightGen:  0,
	}
	collector.projects["p1"] = &projectState{servers: map[string]*serverState{"s1": st}}
	collector.running = 1

	probeCtx, probeCancel := context.WithCancel(context.Background())
	collector.wg.Add(1)
	collector.runProbe(st, probeCtx, probeCancel, 0, dialTarget{}, []string{"/"}, nil, st.diskFailures,
		time.Second, time.Second, 5*time.Second, time.Hour, clock.Now())
	collector.wg.Wait()

	if probeCtx.Err() == nil {
		t.Fatal("runProbe 返回后应调用 probeCancel 释放探测上下文")
	}
	if st.inFlight || st.status != StatusOK {
		t.Fatalf("探测正常完成后状态不正确：inFlight=%v status=%s", st.inFlight, st.status)
	}
}

func TestKeepaliveMutualExclusionAndStaleResultIgnored(t *testing.T) {
	source := newFakeSource(makeTestProject(makeTestServer("s1")))
	conn := newScriptedConn()
	scriptHealthy(conn)
	dialer := &fakeDialer{makeConn: healthyConnFactory(conn)}
	clock := newTestClock()
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(func(string, ...any) {}))
	defer collector.Close()
	waitStatus(t, collector, "p1", "s1", StatusOK)

	// 正在执行探测的服务器不应发起保活。
	collector.mu.Lock()
	st := collector.projects["p1"].servers["s1"]
	st.inFlight = true
	st.lastKeepalive = time.Time{}
	collector.keepaliveLocked(clock.Now())
	if st.keepaliveInFlight {
		collector.mu.Unlock()
		t.Fatal("探测在途时不应同时发起保活")
	}

	// 即使探测配置导致代数递增，当前保活仍应正常清理进行中标记。
	st.inFlight = false
	st.keepaliveSeq = 1
	st.gen++
	collector.mu.Unlock()
	collector.wg.Add(1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	collector.runKeepalive(ctx, cancel, st, conn, 1)
	collector.mu.Lock()
	if st.keepaliveInFlight || st.keepaliveCancel != nil {
		collector.mu.Unlock()
		t.Fatal("保活完成后应清理在途标记")
	}
	if st.conn != conn {
		collector.mu.Unlock()
		t.Fatal("保活成功后不应更换连接")
	}

	// 连接被重建后，旧保活失败结果必须被丢弃，不能影响新连接与状态。
	collector.resetKeepaliveLocked(st)
	newConn := newScriptedConn()
	scriptHealthy(newConn)
	st.conn = newConn
	st.status = StatusOK
	oldConn := conn
	oldConn.mu.Lock()
	oldConn.keepaliveErr = errors.New("connection lost")
	oldConn.mu.Unlock()
	seq := st.keepaliveSeq + 1
	st.keepaliveSeq = seq
	collector.mu.Unlock()

	collector.wg.Add(1)
	oldCtx, oldCancel := context.WithTimeout(context.Background(), time.Second)
	collector.runKeepalive(oldCtx, oldCancel, st, oldConn, seq-1)
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if st.conn != newConn || st.status != StatusOK {
		t.Fatalf("过期保活结果不应影响新连接：connChanged=%v status=%s", st.conn != newConn, st.status)
	}
	if newConn.isClosed() {
		t.Fatal("过期保活失败不应关闭新连接")
	}
}

func TestCredentialCacheEvictsOldestEntry(t *testing.T) {
	collector := &Collector{
		credCache: make(map[string]bool),
		projects:  map[string]*projectState{},
	}
	cfg := config.MonitorConfig{Enabled: true}
	server := makeTestServer("s1")
	firstKey := ""
	for i := 0; i < maxCredentialCacheEntries+5; i++ {
		server.Accounts[0].Password = fmt.Sprintf("pw-%d", i)
		status, _ := collector.deriveLocked(cfg, server)
		if status != "" {
			t.Fatalf("有效凭据不应被判定为不完整：%s", status)
		}
		if i == 0 {
			firstKey = credentialDigest(server.Accounts[0])
		}
	}
	lastKey := credentialDigest(server.Accounts[0])
	collector.mu.Lock()
	size := len(collector.credCache)
	_, firstExists := collector.credCache[firstKey]
	lastIncomplete, lastExists := collector.credCache[lastKey]
	collector.mu.Unlock()
	if size != maxCredentialCacheEntries {
		t.Fatalf("凭据缓存应保持在上限 %d，实际 %d", maxCredentialCacheEntries, size)
	}
	if firstExists {
		t.Fatal("达到上限后应淘汰最早插入的凭据，而不是整体清空")
	}
	if !lastExists || lastIncomplete {
		t.Fatalf("最近插入的有效凭据应保留在缓存中：exists=%v incomplete=%v", lastExists, lastIncomplete)
	}

	// 被淘汰的凭据再次出现时应正常重新缓存，且缓存大小仍不超过上限。
	server.Accounts[0].Password = "pw-0"
	collector.deriveLocked(cfg, server)
	collector.mu.Lock()
	reinsertedIncomplete, reinserted := collector.credCache[firstKey]
	reinsertedSize := len(collector.credCache)
	collector.mu.Unlock()
	if !reinserted || reinsertedIncomplete || reinsertedSize != maxCredentialCacheEntries {
		t.Fatalf("被淘汰凭据重新出现后缓存状态不正确：exists=%v incomplete=%v size=%d", reinserted, reinsertedIncomplete, reinsertedSize)
	}
}

func TestRechecksForDeletedUnviewedProjectAreCleaned(t *testing.T) {
	source := newFakeSource(makeTestProject(makeTestServer("s1")))
	collector := New(source, WithTickInterval(time.Hour), WithLogger(func(string, ...any) {}))
	defer collector.Close()

	// 项目从未被打开列表（没有 lease / projects 状态），但存在终端连接留下的重检标记。
	source.removeProject("p1")
	collector.MarkRecheck("p1", "s1")
	waitFor(t, 2*time.Second, "清理已删除项目的遗留重检标记", func() bool {
		collector.mu.Lock()
		defer collector.mu.Unlock()
		return len(collector.rechecks) == 0 && len(collector.projects) == 0 && len(collector.leases) == 0
	})
}

func TestForceRefreshRetriesFailingDisk(t *testing.T) {
	project := makeTestProject(makeTestServer("s1"))
	project.Servers[0].DiskMounts = []string{"/"}
	source := newFakeSource(project)
	conn := newScriptedConn()
	scriptHealthy(conn)
	const thirdCPU = "cpu  140 0 0 260 0 0 0 0\n"
	conn.push(systemProbeCommand,
		fakeRunResponse{result: ExecResult{Stdout: systemOKOutput(testCPUFirst, testMemInfo)}},
		fakeRunResponse{result: ExecResult{Stdout: systemOKOutput(thirdCPU, testMemInfo)}},
	)
	conn.set("LC_ALL=C df -Pk '/'", fakeRunResponse{err: context.DeadlineExceeded})
	dialer := &fakeDialer{makeConn: healthyConnFactory(conn)}
	clock := newTestClock()
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(func(string, ...any) {}))
	defer collector.Close()

	item := waitStatus(t, collector, "p1", "s1", StatusOK)
	if len(item.Disks) != 1 || item.Disks[0].Error == "" {
		t.Fatalf("首次探测应记录挂载点错误：%+v", item.Disks)
	}
	before := countCommands(conn, "LC_ALL=C df -Pk '/'")
	if before != 1 {
		t.Fatalf("首次探测应执行一次 df，实际 %d", before)
	}

	// 不推进时钟直接强制刷新：应清理挂载点退避并立即重新探测，同时前端按 2 秒轮询。
	metrics := collector.EnsureProject("p1", true)
	if metrics.PollAfterSeconds != 2 {
		t.Fatalf("强制重试失败磁盘后 pollAfterSeconds 应为 2，实际 %d", metrics.PollAfterSeconds)
	}
	waitFor(t, 2*time.Second, "强制刷新重新执行失败挂载点", func() bool {
		return countCommands(conn, "LC_ALL=C df -Pk '/'") > before
	})
	waitFor(t, 2*time.Second, "重试完成后恢复常规轮询", func() bool {
		item := collector.EnsureProject("p1", false)
		return item.PollAfterSeconds == 15
	})
}

func TestMarkRecheckSkipsAlreadyHealthyServer(t *testing.T) {
	source := newFakeSource(makeTestProject(makeTestServer("s1")))
	conn := newScriptedConn()
	scriptHealthy(conn)
	dialer := &fakeDialer{makeConn: healthyConnFactory(conn)}
	clock := newTestClock()
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(func(string, ...any) {}))
	defer collector.Close()

	waitStatus(t, collector, "p1", "s1", StatusOK)
	before := countCommands(conn, systemProbeCommand)
	clock.Advance(time.Second)
	collector.MarkRecheck("p1", "s1")
	time.Sleep(40 * time.Millisecond)
	if got := countCommands(conn, systemProbeCommand); got != before {
		t.Fatalf("健康服务器收到重检标记不应额外立即探测：之前 %d，实际 %d", before, got)
	}
}

func TestPollAfterForErrorBackoff(t *testing.T) {
	source := newFakeSource(makeTestProject(makeTestServer("s1")))
	conn := newScriptedConn()
	conn.push(systemProbeCommand, fakeRunResponse{err: errors.New("down")})
	dialer := &fakeDialer{makeConn: func(context.Context, dialTarget, int) (Conn, error) { return conn, nil }}
	clock := newTestClock()
	collector := New(source, WithClock(clock.Now), WithDialer(dialer.Dial), WithTickInterval(5*time.Millisecond), WithLogger(func(string, ...any) {}))
	defer collector.Close()

	waitStatus(t, collector, "p1", "s1", StatusError)
	metrics := collector.EnsureProject("p1", false)
	if metrics.PollAfterSeconds != 5 {
		t.Fatalf("首次失败退避 5 秒时 pollAfterSeconds 应为 5，实际 %d", metrics.PollAfterSeconds)
	}
	clock.Advance(3 * time.Second)
	metrics = collector.EnsureProject("p1", false)
	if metrics.PollAfterSeconds != 2 {
		t.Fatalf("距离下次重试不足 2 秒时 pollAfterSeconds 应下限为 2，实际 %d", metrics.PollAfterSeconds)
	}
}
