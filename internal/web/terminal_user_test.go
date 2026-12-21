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
	state, err := parseShellUserProbeOutput([]byte("shell\nroot\n"))
	if err != nil || state.username != "root" || state.nestedSSH {
		t.Fatalf("应解析 Shell 用户名，实际 %+v %v", state, err)
	}
	state, err = parseShellUserProbeOutput([]byte("nested\n"))
	if err != nil || !state.nestedSSH || state.username != "" {
		t.Fatalf("应解析嵌套 SSH 状态，实际 %+v %v", state, err)
	}
	for _, raw := range []string{"", "root\n", "shell\n", "shell\nroot user\n", "shell\nroot\nother\n", "shell\nroot\x00", "shell\n" + strings.Repeat("a", 129) + "\n", "nested\nextra\n"} {
		if _, err := parseShellUserProbeOutput([]byte(raw)); err == nil {
			t.Fatalf("非法探测输出应被拒绝：%q", raw)
		}
	}
	if _, err := shellUserProbeCommand(0); err == nil {
		t.Fatalf("非正进程号应被拒绝")
	}
}

func TestTerminalUserWatcherNotifiesOnlyOnChanges(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	nextState := terminalForegroundState{username: "root"}
	var nextErr error
	probe := func(context.Context) (terminalForegroundState, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return nextState, nextErr
	}
	setProbe := func(state terminalForegroundState, err error) {
		mu.Lock()
		nextState, nextErr = state, err
		mu.Unlock()
	}
	callCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
	userChanges := make(chan string, 4)
	nestedChanges := make(chan bool, 4)
	watcher := newTerminalUserWatcher(probe, func(username string) {
		userChanges <- username
	}, func(active bool) {
		nestedChanges <- active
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
	expectUser := func(want string) {
		t.Helper()
		select {
		case got := <-userChanges:
			if got != want {
				t.Fatalf("期望用户变为 %q，实际 %q", want, got)
			}
		case <-time.After(time.Second):
			t.Fatalf("等待用户变化为 %q 超时", want)
		}
	}
	expectNested := func(want bool) {
		t.Helper()
		select {
		case got := <-nestedChanges:
			if got != want {
				t.Fatalf("期望嵌套 SSH 状态为 %v，实际 %v", want, got)
			}
		case <-time.After(time.Second):
			t.Fatalf("等待嵌套 SSH 状态变化为 %v 超时", want)
		}
	}
	expectNoChange := func() {
		t.Helper()
		select {
		case got := <-userChanges:
			t.Fatalf("不应重复通知用户：%q", got)
		case got := <-nestedChanges:
			t.Fatalf("不应重复通知嵌套 SSH 状态：%v", got)
		default:
		}
	}

	// 首次探测识别到 root，初始登录账号 deploy 应更新为 root。
	waitForCalls(1)
	expectUser("root")

	before := callCount()
	watcher.notify()
	waitForCalls(before + 1)
	expectNoChange()

	// 进入嵌套 SSH 只通知保护状态，不改变当前用户。
	before = callCount()
	setProbe(terminalForegroundState{nestedSSH: true}, nil)
	watcher.notify()
	waitForCalls(before + 1)
	expectNested(true)
	expectNoChange()

	// 持续保持嵌套 SSH 不重复通知。
	before = callCount()
	watcher.notify()
	waitForCalls(before + 1)
	expectNoChange()

	// 探测失败时保持当前展示与保护状态，不发送错误或回退。
	before = callCount()
	setProbe(terminalForegroundState{}, errors.New("探测失败"))
	watcher.notify()
	waitForCalls(before + 1)
	expectNoChange()

	// 退出嵌套 SSH 并切回原用户时恢复保护状态和用户名。
	before = callCount()
	setProbe(terminalForegroundState{username: "deploy"}, nil)
	watcher.notify()
	waitForCalls(before + 1)
	expectNested(false)
	expectUser("deploy")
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
