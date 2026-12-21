package web

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestParseShellUserProbeOutput(t *testing.T) {
	username, err := parseShellUserProbeOutput([]byte("root\n"))
	if err != nil || username != "root" {
		t.Fatalf("应解析普通用户名，实际 %q %v", username, err)
	}
	for _, raw := range []string{"", "root\nother\n", "root user", "root\x00", strings.Repeat("a", 129)} {
		if _, err := parseShellUserProbeOutput([]byte(raw)); err == nil {
			t.Fatalf("非法探测输出应被拒绝：%q", raw)
		}
	}
	if _, err := shellUserProbeCommand(0); err == nil {
		t.Fatalf("非正进程号应被拒绝")
	}
}

func TestTerminalUserWatcherNotifiesOnlyOnUserChange(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	nextUser := "root"
	var nextErr error
	probe := func(context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return nextUser, nextErr
	}
	setProbe := func(user string, err error) {
		mu.Lock()
		nextUser, nextErr = user, err
		mu.Unlock()
	}
	callCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
	changes := make(chan string, 4)
	watcher := newTerminalUserWatcher(probe, func(username string) {
		changes <- username
	}, "deploy")
	watcher.quietPeriod = 15 * time.Millisecond
	watcher.probeInterval = 10 * time.Millisecond
	watcher.intervalStep = 5 * time.Millisecond
	watcher.probeTimeout = 100 * time.Millisecond
	watcher.start()
	defer watcher.stop()

	waitForCalls := func(want int) {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for callCount() < want {
			if time.Now().After(deadline) {
				t.Fatalf("等待第 %d 次探测超时，实际 %d", want, callCount())
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	expectChange := func(want string) {
		t.Helper()
		select {
		case got := <-changes:
			if got != want {
				t.Fatalf("期望用户变为 %q，实际 %q", want, got)
			}
		case <-time.After(time.Second):
			t.Fatalf("等待用户变化为 %q 超时", want)
		}
	}
	expectNoChange := func() {
		t.Helper()
		select {
		case got := <-changes:
			t.Fatalf("不应重复通知用户：%q", got)
		default:
		}
	}

	// 首次探测识别到 root，初始登录账号 deploy 应更新为 root。
	waitForCalls(1)
	expectChange("root")

	before := callCount()
	watcher.notify()
	waitForCalls(before + 1)
	expectNoChange()

	// 探测失败时保持原用户，不发送错误或回退显示。
	before = callCount()
	setProbe("", errors.New("探测失败"))
	watcher.notify()
	waitForCalls(before + 1)
	expectNoChange()

	// 切回原用户时恢复显示。
	before = callCount()
	setProbe("deploy", nil)
	watcher.notify()
	waitForCalls(before + 1)
	expectChange("deploy")
}

func TestLooksLikeLinuxProcStat(t *testing.T) {
	if !looksLikeLinuxProcStat([]byte("123 (bash) S 1 123 123 34816 456 4194304\n")) {
		t.Fatalf("合法 Linux proc stat 应被识别")
	}
	for _, raw := range []string{"", "123 bash", "123 ()", "macOS proc format"} {
		if looksLikeLinuxProcStat([]byte(raw)) {
			t.Fatalf("非法内容不应识别为 Linux proc stat：%q", raw)
		}
	}
}

func TestProbeShellUserCachesUnsupportedSystem(t *testing.T) {
	terminal := &terminalContext{pid: 123, client: &ssh.Client{}}
	calls := 0
	detect := func() bool {
		calls++
		return false
	}
	for i := 0; i < 2; i++ {
		if _, err := terminal.probeShellUserWith(context.Background(), detect); err == nil {
			t.Fatalf("不支持 procfs 的系统应返回不可识别")
		}
	}
	if calls != 1 {
		t.Fatalf("不支持结果应缓存，能力检测实际调用 %d 次", calls)
	}
	if terminal.procFSState != procFSStateUnsupported {
		t.Fatalf("应缓存为不支持状态，实际 %d", terminal.procFSState)
	}
}
