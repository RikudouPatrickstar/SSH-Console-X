package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
)

const (
	// shellUserProbeQuietPeriod 是输出停止多久后检查前台 Shell 用户，避免持续输出时频繁执行探测命令。
	shellUserProbeQuietPeriod = 250 * time.Millisecond
	// shellUserProbeInterval 是两次探测之间的最小间隔。
	shellUserProbeInterval = 700 * time.Millisecond
	// shellUserProbeTimeout 限制单次用户探测的最长等待时间。
	shellUserProbeTimeout = 2 * time.Second
	// shellUserProbeIntervalStep 是后台检查输出是否已停止的节拍。
	shellUserProbeIntervalStep = 80 * time.Millisecond
)

// errShellUserPending 表示终端 Shell 进程尚未就绪或前台进程不是本机交互式 Shell。
var errShellUserPending = errors.New("当前无法识别终端用户")

// Linux procfs 探测能力在当前终端连接内的缓存状态。
const (
	procFSStateUnknown uint8 = iota
	procFSStateAvailable
	procFSStateUnsupported
)

// shellUserProbeScript 根据登录 Shell 进程号查找终端前台进程组。
// 只有前台进程是交互式 Shell 时才输出其有效用户对应的用户名；普通提权命令不会改变标签用户。
// 脚本只拼接服务端解析出的数字进程号，不包含任何用户输入。
const shellUserProbeScript = `p=%d
[ -r "/proc/$p/stat" ] || exit 10
s=$(cat "/proc/$p/stat") || exit 10
rest=${s##*) }
set -- $rest
tpgid=${6:-0}
case "$tpgid" in ''|*[!0-9]*) exit 11 ;; esac
[ "$tpgid" -gt 0 ] || exit 11
[ -r "/proc/$tpgid/comm" ] || exit 12
comm=$(cat "/proc/$tpgid/comm") || exit 12
case "$comm" in bash|zsh|fish|dash|ash|sh|ksh|ksh93|mksh|lksh|tcsh|csh) ;; *) exit 13 ;; esac
[ -r "/proc/$tpgid/status" ] || exit 14
uid=$(awk '/^Uid:/ { print $3; exit }' "/proc/$tpgid/status") || exit 14
case "$uid" in ''|*[!0-9]*) exit 14 ;; esac
name=$(getent passwd "$uid" 2>/dev/null | cut -d: -f1)
if [ -z "$name" ]; then
  name=$(awk -F: -v u="$uid" '$3 == u { print $1; exit }' /etc/passwd 2>/dev/null)
fi
[ -n "$name" ] || exit 15
printf '%%s\n' "$name"
`

// shellUserProbeCommand 生成只包含数字进程号的探测命令。
func shellUserProbeCommand(pid int) (string, error) {
	if pid <= 0 {
		return "", errShellUserPending
	}
	return fmt.Sprintf(shellUserProbeScript, pid), nil
}

// parseShellUserProbeOutput 校验探测命令输出的用户名，拒绝空白、多行和控制字符。
func parseShellUserProbeOutput(output []byte) (string, error) {
	value := strings.TrimSpace(string(output))
	if value == "" || strings.ContainsAny(value, "\r\n") || len([]rune(value)) > 128 {
		return "", errShellUserPending
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", errShellUserPending
		}
	}
	return value, nil
}

// looksLikeLinuxProcStat 判断读取到的内容是否符合 Linux /proc/<pid>/stat 的基本格式。
func looksLikeLinuxProcStat(data []byte) bool {
	text := string(data)
	open := strings.Index(text, " (")
	close := strings.LastIndex(text, ") ")
	return open > 0 && close > open+2
}

// detectLinuxProcFS 通过 SFTP 读取 /proc/self/stat，确认远端提供兼容 Linux 的 procfs。
// 非 Linux 系统不会因此执行任何 POSIX Shell 探测命令。
func (c *terminalContext) detectLinuxProcFS() bool {
	client, err := c.sftpClient()
	if err != nil {
		return false
	}
	file, err := client.Open("/proc/self/stat")
	if err != nil {
		return false
	}
	defer file.Close()
	buffer := make([]byte, 256)
	n, readErr := file.Read(buffer)
	if n == 0 || (readErr != nil && !errors.Is(readErr, io.EOF)) {
		return false
	}
	return looksLikeLinuxProcStat(buffer[:n])
}

// probeShellUser 在确认远端支持 Linux procfs 后，通过独立 SSH exec 通道读取终端前台 Shell 的有效用户。
// 不支持的系统或任何探测失败都会返回错误，由调用方保持当前标签不变，不影响终端输入输出。
func (c *terminalContext) probeShellUser(ctx context.Context) (string, error) {
	return c.probeShellUserWith(ctx, c.detectLinuxProcFS)
}

// probeShellUserWith 使用可替换的能力检测函数执行探测，并缓存“不支持”结果避免重复检查。
func (c *terminalContext) probeShellUserWith(ctx context.Context, detectLinuxProcFS func() bool) (string, error) {
	c.userProbeMu.Lock()
	defer c.userProbeMu.Unlock()
	if c.procFSState == procFSStateUnsupported {
		return "", errShellUserPending
	}
	c.mu.Lock()
	pid := c.pid
	client := c.client
	closed := c.closed
	c.mu.Unlock()
	if closed || client == nil || pid <= 0 {
		return "", errShellUserPending
	}
	if c.procFSState == procFSStateUnknown {
		if detectLinuxProcFS == nil || !detectLinuxProcFS() {
			c.procFSState = procFSStateUnsupported
			return "", errShellUserPending
		}
		c.procFSState = procFSStateAvailable
	}
	command, err := shellUserProbeCommand(pid)
	if err != nil {
		return "", err
	}
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer session.Close()

	type probeResult struct {
		output []byte
		err    error
	}
	resultCh := make(chan probeResult, 1)
	go func() {
		output, runErr := session.Output(command)
		resultCh <- probeResult{output: output, err: runErr}
	}()

	timer := time.NewTimer(shellUserProbeTimeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		_ = session.Close()
		return "", ctx.Err()
	case <-timer.C:
		_ = session.Close()
		return "", errShellUserPending
	case result := <-resultCh:
		if result.err != nil {
			return "", errShellUserPending
		}
		return parseShellUserProbeOutput(result.output)
	}
}

// terminalUserWatcher 在终端输出停滞后探测当前用户，仅在用户名变化时通知页面。
type terminalUserWatcher struct {
	probe         func(context.Context) (string, error)
	onChange      func(string)
	current       string
	quietPeriod   time.Duration
	probeInterval time.Duration
	intervalStep  time.Duration
	probeTimeout  time.Duration
	notifyCh      chan struct{}
	stopCh        chan struct{}
	doneCh        chan struct{}
	ctx           context.Context
	cancel        context.CancelFunc
	started       bool
}

// newTerminalUserWatcher 创建绑定到指定终端会话的用户监视器，初始用户为配置的登录账号。
func newTerminalUserWatcher(probe func(context.Context) (string, error), onChange func(string), initial string) *terminalUserWatcher {
	return &terminalUserWatcher{
		probe:         probe,
		onChange:      onChange,
		current:       initial,
		quietPeriod:   shellUserProbeQuietPeriod,
		probeInterval: shellUserProbeInterval,
		intervalStep:  shellUserProbeIntervalStep,
		probeTimeout:  shellUserProbeTimeout,
	}
}

// start 启动后台检查协程。同一监视器只启动一次。
func (w *terminalUserWatcher) start() {
	if w.started {
		return
	}
	w.started = true
	w.notifyCh = make(chan struct{}, 1)
	w.stopCh = make(chan struct{})
	w.doneCh = make(chan struct{})
	w.ctx, w.cancel = context.WithCancel(context.Background())
	go w.run()
}

// notify 告知监视器有新的终端输出；多次通知会合并，不阻塞输出转发。
func (w *terminalUserWatcher) notify() {
	if !w.started || w.notifyCh == nil {
		return
	}
	select {
	case w.notifyCh <- struct{}{}:
	default:
	}
}

// stop 结束后台协程并等待探测退出，避免会话关闭后继续访问 SSH 客户端。
func (w *terminalUserWatcher) stop() {
	if !w.started {
		return
	}
	if w.cancel != nil {
		w.cancel()
	}
	close(w.stopCh)
	<-w.doneCh
	w.started = false
}

// run 等待输出停止并限制探测频率，随后比较用户是否发生变化。
func (w *terminalUserWatcher) run() {
	defer close(w.doneCh)
	ticker := time.NewTicker(w.intervalStep)
	defer ticker.Stop()
	var lastOutput time.Time
	var lastProbe time.Time
	pending := true
	for {
		select {
		case <-w.stopCh:
			return
		case <-w.notifyCh:
			lastOutput = time.Now()
			pending = true
		case now := <-ticker.C:
			if !pending || now.Sub(lastOutput) < w.quietPeriod || now.Sub(lastProbe) < w.probeInterval {
				continue
			}
			// 探测前清除标记：没有新输出时无需重复执行同一探测。
			pending = false
			lastProbe = now
			ctx, cancel := context.WithTimeout(w.ctx, w.probeTimeout)
			username, err := w.probe(ctx)
			cancel()
			if err != nil || username == w.current {
				continue
			}
			w.current = username
			if w.onChange != nil {
				w.onChange(username)
			}
		}
	}
}

// sendShellUser 通过 WebSocket 控制消息通知浏览器更新当前用户显示。
func sendShellUser(writer *wsWriter, username string) {
	if writer == nil || username == "" {
		return
	}
	_ = writer.writeJSON(map[string]string{"type": "user", "username": username})
}

// newShellUserWatcher 为已注册的终端上下文创建用户监视器，输出停滞后检查前台 Shell 用户。
func newShellUserWatcher(tctx *terminalContext, writer *wsWriter) *terminalUserWatcher {
	if tctx == nil || writer == nil {
		return nil
	}
	return newTerminalUserWatcher(tctx.probeShellUser, func(username string) {
		sendShellUser(writer, username)
	}, tctx.accountUsername)
}
