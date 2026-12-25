package monitor

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeRunResponse struct {
	result ExecResult
	err    error
}

type fakeRunRecord struct {
	command string
}

// scriptedConn 是按命令返回预设结果的假连接。
type scriptedConn struct {
	mu        sync.Mutex
	responses map[string]fakeRunResponse
	sequences map[string][]fakeRunResponse
	prefix    []struct {
		prefix   string
		response fakeRunResponse
	}
	defaultResponse fakeRunResponse
	records         []fakeRunRecord
	closed          bool
	keepaliveErr    error
	blockCommands   map[string]chan struct{}
}

func newScriptedConn() *scriptedConn {
	return &scriptedConn{responses: make(map[string]fakeRunResponse), sequences: make(map[string][]fakeRunResponse), blockCommands: make(map[string]chan struct{})}
}

// push 为指定命令追加按顺序返回的响应；队列耗尽后回退到固定响应或默认响应。
func (c *scriptedConn) push(command string, responses ...fakeRunResponse) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sequences[command] = append(c.sequences[command], responses...)
}

func (c *scriptedConn) set(command string, response fakeRunResponse) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.responses[command] = response
}

func (c *scriptedConn) setPrefix(prefix string, response fakeRunResponse) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prefix = append(c.prefix, struct {
		prefix   string
		response fakeRunResponse
	}{prefix: prefix, response: response})
}

func (c *scriptedConn) block(command string) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan struct{})
	c.blockCommands[command] = ch
	return ch
}

func (c *scriptedConn) Run(ctx context.Context, command string) (ExecResult, error) {
	c.mu.Lock()
	c.records = append(c.records, fakeRunRecord{command: command})
	blockCh := c.blockCommands[command]
	c.mu.Unlock()
	if blockCh != nil {
		select {
		case <-blockCh:
		case <-ctx.Done():
			return ExecResult{}, ctx.Err()
		case <-time.After(2 * time.Second):
			return ExecResult{}, errors.New("block timeout")
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if queue := c.sequences[command]; len(queue) > 0 {
		response := queue[0]
		if len(queue) > 1 {
			c.sequences[command] = queue[1:]
		}
		return response.result, response.err
	}
	if response, ok := c.responses[command]; ok {
		return response.result, response.err
	}
	for _, item := range c.prefix {
		if strings.HasPrefix(command, item.prefix) {
			return item.response.result, item.response.err
		}
	}
	return c.defaultResponse.result, c.defaultResponse.err
}

func (c *scriptedConn) Keepalive(ctx context.Context) error {
	return c.keepaliveErr
}

func (c *scriptedConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	return nil
}

func (c *scriptedConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *scriptedConn) commands() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	commands := make([]string, len(c.records))
	for i, record := range c.records {
		commands[i] = record.command
	}
	return commands
}

const testCPUFirst = "cpu  100 0 0 100 0 0 0 0\n"
const testCPUSecond = "cpu  120 0 0 180 0 0 0 0\n"
const testMemInfo = "MemTotal: 1000 kB\nMemAvailable: 400 kB\n"
const testDFRoot = "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 1000 300 600 34% /\n"

func systemOKOutput(stat, mem string) string {
	return stat + "\n" + memSeparator + "\n" + mem
}

func scriptHealthy(conn *scriptedConn) {
	conn.set(systemProbeCommand, fakeRunResponse{result: ExecResult{Stdout: systemOKOutput(testCPUFirst, testMemInfo)}})
	conn.set(cpuSampleCommand, fakeRunResponse{result: ExecResult{Stdout: testCPUSecond}})
	conn.setPrefix("LC_ALL=C df -Pk ", fakeRunResponse{result: ExecResult{Stdout: testDFRoot}})
}

func TestProbeFirstSampleAndReuse(t *testing.T) {
	conn := newScriptedConn()
	scriptHealthy(conn)
	now := time.Date(2026, 12, 25, 21, 50, 0, 0, time.FixedZone("CST", 8*3600))

	result, outcome, message := probeServer(context.Background(), conn, []string{"/"}, nil, nil, 5*time.Second, 2*time.Second, func() time.Time { return now })
	if outcome != OutcomeOK {
		t.Fatalf("探测应成功，结果=%v 消息=%q", outcome, message)
	}
	if result.CPUPercent != 20 {
		t.Fatalf("CPU 使用率应为 20%%（idle 增 80 / total 增 100），实际 %v", result.CPUPercent)
	}
	if result.MemPercent != 60 || result.MemUsed != 600*1024 || result.MemTotal != 1000*1024 {
		t.Fatalf("内存指标错误：%+v", result)
	}
	if len(result.Disks) != 1 || result.Disks[0].Percent != 33.3 || result.Disks[0].Total != 1000*1024 || result.Disks[0].Used != 300*1024 {
		t.Fatalf("磁盘指标错误：%+v", result.Disks)
	}
	if result.CollectedAt != now {
		t.Fatalf("采集时间应使用注入时钟，实际 %v", result.CollectedAt)
	}
	commands := conn.commands()
	sawSample := false
	for _, command := range commands {
		if command == cpuSampleCommand {
			sawSample = true
		}
	}
	if !sawSample {
		t.Fatal("首次采集没有历史样本时应执行 sleep 1 二次采样")
	}

	// 第二次使用历史样本，不应再执行 sleep 1 采样。
	conn2 := newScriptedConn()
	const thirdCPU = "cpu  140 0 0 260 0 0 0 0\n"
	conn2.set(systemProbeCommand, fakeRunResponse{result: ExecResult{Stdout: systemOKOutput(thirdCPU, testMemInfo)}})
	conn2.setPrefix("LC_ALL=C df -Pk ", fakeRunResponse{result: ExecResult{Stdout: testDFRoot}})
	sample := result.CPUSample
	second, outcome, _ := probeServer(context.Background(), conn2, []string{"/"}, &sample, nil, 5*time.Second, 2*time.Second, func() time.Time { return now.Add(5 * time.Second) })
	if outcome != OutcomeOK {
		t.Fatalf("复用样本的探测应成功，结果=%v", outcome)
	}
	if second.CPUPercent != 20 {
		t.Fatalf("复用样本 CPU 使用率应为 20%%，实际 %v", second.CPUPercent)
	}
	for _, command := range conn2.commands() {
		if command == cpuSampleCommand {
			t.Fatal("已有历史样本时不应再次执行 sleep 1 采样")
		}
	}
}

func TestProbeUnsupportedOnlyWhenExecSucceeds(t *testing.T) {
	conn := newScriptedConn()
	markerOutput := statMissingMarker + "\n" + memSeparator + "\n" + testMemInfo
	conn.set(systemProbeCommand, fakeRunResponse{result: ExecResult{Stdout: markerOutput}})
	_, outcome, _ := probeServer(context.Background(), conn, []string{"/"}, nil, nil, time.Second, time.Second, time.Now)
	if outcome != OutcomeUnsupported {
		t.Fatalf("exec 正常但 /proc/stat 不可读应判为 unsupported，实际 %v", outcome)
	}

	transportConn := newScriptedConn()
	transportConn.set(systemProbeCommand, fakeRunResponse{err: errors.New("connection lost")})
	_, outcome, message := probeServer(context.Background(), transportConn, []string{"/"}, nil, nil, time.Second, time.Second, time.Now)
	if outcome != OutcomeError || message == "" {
		t.Fatalf("连接级错误应判为 error，实际 outcome=%v message=%q", outcome, message)
	}
}

func TestProbeSystemTimeoutAndBadOutput(t *testing.T) {
	conn := newScriptedConn()
	release := conn.block(systemProbeCommand)
	defer close(release)
	_, outcome, message := probeServer(context.Background(), conn, []string{"/"}, nil, nil, 20*time.Millisecond, time.Second, time.Now)
	if outcome != OutcomeError || message != "系统指标读取超时" {
		t.Fatalf("系统指标超时应返回超时错误，实际 outcome=%v message=%q", outcome, message)
	}

	bad := newScriptedConn()
	bad.set(systemProbeCommand, fakeRunResponse{result: ExecResult{Stdout: "not-a-valid-output"}})
	_, outcome, _ = probeServer(context.Background(), bad, []string{"/"}, nil, nil, time.Second, time.Second, time.Now)
	if outcome != OutcomeError {
		t.Fatal("输出格式异常应判为 error")
	}
}

func TestProbeDiskFailureBackoff(t *testing.T) {
	conn := newScriptedConn()
	scriptHealthy(conn)
	conn.set("LC_ALL=C df -Pk '/slow'", fakeRunResponse{err: context.DeadlineExceeded})
	conn.set("LC_ALL=C df -Pk '/ok'", fakeRunResponse{result: ExecResult{Stdout: testDFRoot}})

	now := time.Date(2026, 12, 25, 21, 50, 0, 0, time.UTC)
	nowFunc := func() time.Time { return now }
	failures := make(map[string]*diskFailure)
	slowRun := func() int {
		count := 0
		for _, command := range conn.commands() {
			if command == "LC_ALL=C df -Pk '/slow'" {
				count++
			}
		}
		return count
	}

	// 首次探测：/slow 失败，记录 10 秒后重试。
	result, outcome, _ := probeServer(context.Background(), conn, []string{"/slow", "/ok"}, nil, failures, time.Second, 100*time.Millisecond, nowFunc)
	if outcome != OutcomeOK || len(result.Disks) != 2 {
		t.Fatalf("探测结果不正确：outcome=%v disks=%+v", outcome, result.Disks)
	}
	if result.Disks[0].Error == "" || result.Disks[1].Error != "" {
		t.Fatalf("首次探测磁盘错误状态不正确：%+v", result.Disks)
	}
	if entry := failures["/slow"]; entry == nil || entry.failures != 1 || !entry.nextProbeAt.Equal(now.Add(10*time.Second)) {
		t.Fatalf("失败退避状态不正确：%+v", entry)
	}
	if slowRun() != 1 {
		t.Fatalf("/slow 首次应执行一次 df，实际 %d", slowRun())
	}

	// 退避期内跳过 /slow，仍探测 /ok，并沿用上次错误结果。
	now = now.Add(5 * time.Second)
	result, outcome, _ = probeServer(context.Background(), conn, []string{"/slow", "/ok"}, nil, failures, time.Second, 100*time.Millisecond, nowFunc)
	if outcome != OutcomeOK || result.Disks[0].Error == "" || result.Disks[1].Error != "" {
		t.Fatalf("退避期内结果不正确：outcome=%v disks=%+v", outcome, result.Disks)
	}
	if slowRun() != 1 {
		t.Fatalf("退避期内不应重复执行 /slow 的 df，实际 %d", slowRun())
	}
	if entry := failures["/slow"]; entry == nil || entry.failures != 1 {
		t.Fatalf("跳过项不应累加失败次数：%+v", entry)
	}
	okRun := 0
	for _, command := range conn.commands() {
		if command == "LC_ALL=C df -Pk '/ok'" {
			okRun++
		}
	}
	if okRun != 2 {
		t.Fatalf("正常挂载点应继续每轮探测，实际 %d", okRun)
	}

	// 退避到期后再次尝试，连续失败进入 30 秒退避。
	now = now.Add(6 * time.Second)
	_, outcome, _ = probeServer(context.Background(), conn, []string{"/slow", "/ok"}, nil, failures, time.Second, 100*time.Millisecond, nowFunc)
	if outcome != OutcomeOK || slowRun() != 2 {
		t.Fatalf("退避到期应重新探测 /slow，实际次数 %d", slowRun())
	}
	if entry := failures["/slow"]; entry == nil || entry.failures != 2 || !entry.nextProbeAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("连续失败退避时间不正确：%+v", entry)
	}

	// 恢复成功后清除失败状态。
	now = now.Add(30 * time.Second)
	conn.set("LC_ALL=C df -Pk '/slow'", fakeRunResponse{result: ExecResult{Stdout: testDFRoot}})
	result, outcome, _ = probeServer(context.Background(), conn, []string{"/slow", "/ok"}, nil, failures, time.Second, 100*time.Millisecond, nowFunc)
	if outcome != OutcomeOK || result.Disks[0].Error != "" || result.Disks[0].Percent != 33.3 {
		t.Fatalf("挂载点恢复后应返回正常指标：outcome=%v disks=%+v", outcome, result.Disks)
	}
	if _, exists := failures["/slow"]; exists {
		t.Fatalf("挂载点恢复后应清除失败退避：%+v", failures["/slow"])
	}
}

func TestProbeDiskErrorsAreIsolatedAndConcurrent(t *testing.T) {
	conn := newScriptedConn()
	scriptHealthy(conn)
	// 第一个挂载点超时，第二个正常。
	conn.set("LC_ALL=C df -Pk '/slow'", fakeRunResponse{err: context.DeadlineExceeded})
	conn.set("LC_ALL=C df -Pk '/missing'", fakeRunResponse{result: ExecResult{ExitCode: 1, Stderr: "No such file"}})
	conn.set("LC_ALL=C df -Pk '/ok'", fakeRunResponse{result: ExecResult{Stdout: testDFRoot}})

	result, outcome, _ := probeServer(context.Background(), conn, []string{"/slow", "/missing", "/ok"}, nil, nil, time.Second, 30*time.Millisecond, time.Now)
	if outcome != OutcomeOK {
		t.Fatalf("磁盘错误不应影响整台服务器状态，实际 outcome=%v", outcome)
	}
	if len(result.Disks) != 3 {
		t.Fatalf("应返回全部挂载点结果，实际 %d", len(result.Disks))
	}
	if result.Disks[0].Error == "" || result.Disks[1].Error == "" {
		t.Fatalf("前两个挂载点应有错误：%+v", result.Disks)
	}
	if result.Disks[2].Error != "" || result.Disks[2].Percent != 33.3 {
		t.Fatalf("正常挂载点不应受影响：%+v", result.Disks[2])
	}

	// 并发验证：两个挂载点的 df 同时阻塞，若串行则会超时失败。
	parallelConn := newScriptedConn()
	scriptHealthy(parallelConn)
	blockOne := parallelConn.block("LC_ALL=C df -Pk '/one'")
	blockTwo := parallelConn.block("LC_ALL=C df -Pk '/two'")
	parallelConn.setPrefix("LC_ALL=C df -Pk ", fakeRunResponse{result: ExecResult{Stdout: testDFRoot}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		probeServer(context.Background(), parallelConn, []string{"/one", "/two"}, nil, nil, time.Second, 500*time.Millisecond, time.Now)
	}()
	// 两个命令都已被调用（阻塞）说明是并发执行。
	deadline := time.After(time.Second)
	for {
		started := 0
		for _, command := range parallelConn.commands() {
			if command == "LC_ALL=C df -Pk '/one'" || command == "LC_ALL=C df -Pk '/two'" {
				started++
			}
		}
		if started == 2 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("多个挂载点应并发执行 df")
		default:
			time.Sleep(2 * time.Millisecond)
		}
	}
	close(blockOne)
	close(blockTwo)
	<-done
}
