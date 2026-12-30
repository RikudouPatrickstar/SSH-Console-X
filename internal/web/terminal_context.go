package web

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// shellBootstrapCommand 启动远程交互式 Shell，同时通过 OSC 7777 上报 Shell 进程号。
// 进程号保持不变（后续使用 exec 替换为用户的登录 Shell），服务端据此读取 /proc/<pid>/cwd
// 获取终端真实的当前目录，无需修改用户的 Shell 配置，也不依赖解析 cd 命令。
const shellBootstrapCommand = `exec /bin/sh -c 'printf "\033]7777;pid=%s\007" "$$"; s="$SHELL"; [ -n "$s" ] || s=$(getent passwd "$(id -u)" 2>/dev/null | cut -d: -f7); [ -n "$s" ] || s=$(awk -F: -v u="$(id -u)" "\$3==u {print \$7}" /etc/passwd 2>/dev/null); [ -n "$s" ] || s=/bin/sh; exec "$s" -l'`

// errTerminalCwdPending 表示终端刚连接，尚未取得 Shell 进程号与当前目录。
var (
	errTerminalCwdPending = errors.New("正在获取终端当前目录，请稍候重试")
	errTerminalClosed     = errors.New("终端会话已结束，请重新连接后再试")
)

// terminalSessionRevokedMessage 是登录会话被显式撤销时发送给浏览器的提示文案。
const terminalSessionRevokedMessage = "登录会话已失效，终端连接已断开。"

// terminalRegistry 保存当前已连接的终端会话，供文件接口按页面令牌查找。
// 令牌由终端页面随机生成，同一页面的 WebSocket 与文件接口共用该令牌。
type terminalRegistry struct {
	mu      sync.Mutex
	byToken map[string]*terminalContext
}

// newTerminalRegistry 创建终端会话注册表。
func newTerminalRegistry() *terminalRegistry {
	return &terminalRegistry{byToken: make(map[string]*terminalContext)}
}

// register 注册终端上下文；同一浏览器页面重连时会替换旧上下文并断开旧连接。
func (r *terminalRegistry) register(ctx *terminalContext) error {
	r.mu.Lock()
	old, exists := r.byToken[ctx.token]
	if exists && (old.userID != ctx.userID || old.projectID != ctx.projectID || old.serverID != ctx.serverID || old.accountID != ctx.accountID) {
		r.mu.Unlock()
		return errors.New("终端会话标识已被占用，请刷新终端页面后重试")
	}
	r.byToken[ctx.token] = ctx
	r.mu.Unlock()
	if old != nil {
		old.shutdown()
	}
	return nil
}

// unregister 移除指定的终端上下文，仅当当前注册项仍是该上下文时才删除。
func (r *terminalRegistry) unregister(ctx *terminalContext) {
	r.mu.Lock()
	if r.byToken[ctx.token] == ctx {
		delete(r.byToken, ctx.token)
	}
	r.mu.Unlock()
}

// get 按页面令牌查找终端上下文。
func (r *terminalRegistry) get(token string) *terminalContext {
	if token == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byToken[token]
}

// shutdownAll 关闭所有已注册的终端上下文，用于服务关闭时主动断开活跃终端。
func (r *terminalRegistry) shutdownAll() {
	r.mu.Lock()
	contexts := make([]*terminalContext, 0, len(r.byToken))
	for _, ctx := range r.byToken {
		contexts = append(contexts, ctx)
	}
	r.mu.Unlock()
	for _, ctx := range contexts {
		ctx.shutdown()
	}
}

// closeBySessionID 强制关闭属于指定登录会话的全部终端上下文。
// 先复制快照再逐个关闭，避免持有注册表锁执行关闭操作；实际移除仍由各终端的 unregister 完成。
func (r *terminalRegistry) closeBySessionID(sessionID, reason string) {
	if sessionID == "" {
		return
	}
	r.mu.Lock()
	contexts := make([]*terminalContext, 0)
	for _, ctx := range r.byToken {
		if ctx.sessionID == sessionID {
			contexts = append(contexts, ctx)
		}
	}
	r.mu.Unlock()
	for _, ctx := range contexts {
		ctx.shutdownWithReason(reason)
	}
}

// closeByUserID 强制关闭属于指定用户的全部终端上下文。
// 先复制快照再逐个关闭，避免持有注册表锁执行关闭操作；实际移除仍由各终端的 unregister 完成。
func (r *terminalRegistry) closeByUserID(userID, reason string) {
	if userID == "" {
		return
	}
	r.mu.Lock()
	contexts := make([]*terminalContext, 0)
	for _, ctx := range r.byToken {
		if ctx.userID == userID {
			contexts = append(contexts, ctx)
		}
	}
	r.mu.Unlock()
	for _, ctx := range contexts {
		ctx.shutdownWithReason(reason)
	}
}

// waitEmpty 在超时时间内等待所有已注册终端完成注销。
func (r *terminalRegistry) waitEmpty(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		r.mu.Lock()
		empty := len(r.byToken) == 0
		r.mu.Unlock()
		if empty || time.Now().After(deadline) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// terminalContext 保存一次终端连接的 SSH 客户端、SFTP 客户端与 Shell 进程号。
type terminalContext struct {
	token           string
	csrfToken       string
	sessionID       string
	userID          string
	projectID       string
	serverID        string
	accountID       string
	accountUsername string

	mu          sync.Mutex
	client      *ssh.Client
	sftp        *sftp.Client
	pid         int
	closed      bool
	cwdFallback bool
	// closeReason 记录强制关闭终端时发送给浏览器的提示文案，空字符串表示正常关闭。
	closeReason string
	// closeCh 在终端关闭时关闭，用于通知 runSSHSession 及时退出并发送提示文案。
	closeCh chan struct{}
	// sftpMu 串行化 SFTP 客户端的延迟创建，避免持有主锁执行网络握手。
	sftpMu sync.Mutex
	// userProbeMu 串行化用户探测并保护 procFSState，避免并发检查或重复执行远端命令。
	userProbeMu sync.Mutex
	// procFSState 缓存当前连接是否支持 Linux procfs：0 未检查、1 可用、2 不支持。
	procFSState uint8
}

// setPID 记录首次从终端输出中解析到的 Shell 进程号，返回是否为首次设置。
func (c *terminalContext) setPID(pid int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pid > 0 || pid <= 0 {
		return false
	}
	c.pid = pid
	return true
}

// sftpClient 延迟创建并复用当前 SSH 连接上的 SFTP 客户端。
// 创建过程不持有主锁，避免网络握手期间阻塞 setPID、shutdown 等操作。
func (c *terminalContext) sftpClient() (*sftp.Client, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errTerminalClosed
	}
	if c.sftp != nil {
		client := c.sftp
		c.mu.Unlock()
		return client, nil
	}
	c.mu.Unlock()

	c.sftpMu.Lock()
	defer c.sftpMu.Unlock()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errTerminalClosed
	}
	if c.sftp != nil {
		client := c.sftp
		c.mu.Unlock()
		return client, nil
	}
	sshClient := c.client
	c.mu.Unlock()
	if sshClient == nil {
		return nil, errors.New("终端会话尚未就绪")
	}
	client, err := sftp.NewClient(sshClient, sftp.UseConcurrentWrites(true))
	if err != nil {
		return nil, fmt.Errorf("启动远程 SFTP 子系统失败：%w", err)
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = client.Close()
		return nil, errTerminalClosed
	}
	c.sftp = client
	c.mu.Unlock()
	return client, nil
}

// currentWorkingDir 读取交互式 Shell 的当前工作目录。
// 优先通过 /proc/<pid>/cwd 获取真实目录；若远端没有 procfs，则退回用户主目录。
func (c *terminalContext) currentWorkingDir() (string, error) {
	c.mu.Lock()
	pid := c.pid
	fallback := c.cwdFallback
	c.mu.Unlock()
	if pid <= 0 && !fallback {
		return "", errTerminalCwdPending
	}
	client, err := c.sftpClient()
	if err != nil {
		return "", err
	}
	if pid > 0 {
		target, readErr := client.ReadLink(fmt.Sprintf("/proc/%d/cwd", pid))
		if readErr == nil && target != "" {
			if strings.HasSuffix(target, " (deleted)") {
				return "", errors.New("终端当前目录已被删除，请先在终端中切换到其他目录")
			}
			return target, nil
		}
	}
	// 远端没有 procfs 或启动 Shell 时无法使用 exec 包装命令，退回用户主目录。
	home, homeErr := client.RealPath(".")
	if homeErr == nil && home != "" {
		return home, nil
	}
	return "", errors.New("读取终端当前目录失败")
}

// shutdown 静默关闭终端上下文并断开 SFTP/SSH 客户端，保持幂等。
func (c *terminalContext) shutdown() {
	c.closeWithReason("")
}

// shutdownWithReason 关闭终端上下文并记录关闭原因，供 runSSHSession 向浏览器发送提示文案。
// 重复调用保持幂等，首次关闭的原因生效。
func (c *terminalContext) shutdownWithReason(reason string) {
	c.closeWithReason(reason)
}

// closeWithReason 在锁内标记关闭并只关闭一次 closeCh，再在锁外释放远端客户端。
func (c *terminalContext) closeWithReason(reason string) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	if reason != "" {
		c.closeReason = reason
	}
	if c.closeCh == nil {
		c.closeCh = make(chan struct{})
	}
	close(c.closeCh)
	sftpClient := c.sftp
	c.sftp = nil
	sshClient := c.client
	c.mu.Unlock()
	if sftpClient != nil {
		_ = sftpClient.Close()
	}
	if sshClient != nil {
		_ = sshClient.Close()
	}
}

// isClosed 线程安全地返回终端上下文是否已关闭。
func (c *terminalContext) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// forceCloseReason 返回强制关闭终端时记录的提示文案。
func (c *terminalContext) forceCloseReason() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeReason
}

// closeChannel 返回终端关闭通知通道，通道在终端关闭时关闭。
func (c *terminalContext) closeChannel() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closeCh == nil {
		c.closeCh = make(chan struct{})
	}
	return c.closeCh
}

// terminalOutputFilter 过滤终端输出中的内部 OSC 7777 序列并从中提取 Shell 进程号。
// 其余字节原样输出，允许序列跨多个读取块出现。
type terminalOutputFilter struct {
	onPID func(int)
	buf   []byte
}

// maxFilteredOSCLength 限制待处理控制序列的最大长度，避免异常输出无限缓存。
const maxFilteredOSCLength = 1024

// Process 处理一段终端输出，返回应转发给浏览器的字节。
func (f *terminalOutputFilter) Process(chunk []byte) []byte {
	var out bytes.Buffer
	for _, b := range chunk {
		f.feed(b, &out)
	}
	return out.Bytes()
}

// Flush 输出尚未组成完整控制序列的剩余缓存。
func (f *terminalOutputFilter) Flush() []byte {
	if len(f.buf) == 0 {
		return nil
	}
	out := append([]byte(nil), f.buf...)
	f.buf = f.buf[:0]
	return out
}

func (f *terminalOutputFilter) feed(b byte, out *bytes.Buffer) {
	if len(f.buf) == 0 {
		if b == 0x1b {
			f.buf = append(f.buf, b)
			return
		}
		out.WriteByte(b)
		return
	}
	f.buf = append(f.buf, b)

	// 已收到 ESC，若第二个字节不是 ']' 则说明不是本过滤器关心的 OSC 序列，直接按原文输出。
	// 若第二个字节本身是 ESC，则保留它作为新的转义序列起点。
	if len(f.buf) == 2 {
		if b == ']' {
			return
		}
		if b == 0x1b {
			out.WriteByte(0x1b)
			f.buf = f.buf[:1]
			return
		}
		out.Write(f.buf)
		f.buf = f.buf[:0]
		return
	}

	// 当前正在读取 ESC ] 开头的 OSC 序列，检查终止符 BEL 或 ST（ESC \）。
	terminatorLength := 0
	if b == 0x07 {
		terminatorLength = 1
	} else if len(f.buf) >= 4 && f.buf[len(f.buf)-2] == 0x1b && b == '\\' {
		terminatorLength = 2
	}
	if terminatorLength > 0 {
		payloadEnd := len(f.buf) - terminatorLength
		payload := f.buf[2:payloadEnd]
		if bytes.HasPrefix(payload, []byte("7777;")) {
			if f.onPID != nil {
				if pid, ok := parseTerminalPID(string(payload[5:])); ok {
					f.onPID(pid)
				}
			}
		} else {
			out.Write(f.buf)
		}
		f.buf = f.buf[:0]
		return
	}

	if len(f.buf) >= maxFilteredOSCLength {
		// 控制序列异常过长，不再缓存，原样转发并重置状态。
		out.Write(f.buf)
		f.buf = f.buf[:0]
	}
}

// parseTerminalPID 解析内部 OSC 7777 载荷中的 pid=数字。
func parseTerminalPID(payload string) (int, bool) {
	if !strings.HasPrefix(payload, "pid=") {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimPrefix(payload, "pid="))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}
