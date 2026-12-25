package monitor

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"ssh-console-x/internal/sshx"
)

// dialTarget 是建立监控长连接所需的服务器与账号信息。
type dialTarget struct {
	Host        string
	Port        int
	Fingerprint string
	Auth        sshx.Auth
	Timeout     time.Duration
}

// Dialer 建立一条可用于监控的 SSH 连接；测试可替换为假实现。
type Dialer func(ctx context.Context, target dialTarget) (Conn, error)

// userError 是可直接展示给界面的简短中文错误，不包含底层细节。
type userError struct {
	message string
}

// Error 返回简短中文错误信息。
func (e *userError) Error() string {
	return e.message
}

// classifyDialError 将底层拨号错误归类为简短中文原因，避免泄露命令输出或凭据。
func classifyDialError(err error, ctxErr error, hostKeyErr *error) error {
	if errors.Is(ctxErr, context.DeadlineExceeded) || isTimeoutError(err) {
		return &userError{message: "连接超时"}
	}
	if errors.Is(ctxErr, context.Canceled) {
		return &userError{message: "连接已取消"}
	}
	if hostKeyErr != nil && *hostKeyErr != nil {
		return &userError{message: "主机指纹不匹配"}
	}
	if err != nil {
		text := strings.ToLower(err.Error())
		if strings.Contains(text, "unable to authenticate") || strings.Contains(text, "no supported methods") {
			return &userError{message: "认证失败"}
		}
		if strings.Contains(text, "fingerprint") || strings.Contains(text, "host key") {
			return &userError{message: "主机指纹不匹配"}
		}
	}
	return &userError{message: "无法连接服务器"}
}

// isTimeoutError 判断错误链中是否包含网络超时。
func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}

// dialMonitorSSH 使用已保存的主机指纹校验远端主机，绝不触发首次信任。
func dialMonitorSSH(ctx context.Context, target dialTarget) (Conn, error) {
	if strings.TrimSpace(target.Fingerprint) == "" {
		return nil, &userError{message: "主机尚未信任"}
	}
	var hostKeyErr error
	hostKeyCallback := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		fingerprint := ssh.FingerprintSHA256(key)
		if verifyErr := sshx.VerifyHostKeyFingerprint(target.Fingerprint, fingerprint); verifyErr != nil {
			hostKeyErr = verifyErr
			return verifyErr
		}
		return nil
	}
	address := net.JoinHostPort(target.Host, strconv.Itoa(target.Port))
	client, err := sshx.DialContext(ctx, address, target.Auth, hostKeyCallback, target.Timeout)
	if err != nil {
		return nil, classifyDialError(err, ctx.Err(), &hostKeyErr)
	}
	return &sshConn{client: client}, nil
}

// sshConn 是基于 *ssh.Client 的监控长连接实现。
type sshConn struct {
	client *ssh.Client
}

// Run 在长连接上新建 session 执行远端命令，支持通过 ctx 取消并关闭会话。
func (c *sshConn) Run(ctx context.Context, command string) (ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return ExecResult{}, err
	}
	session, err := c.client.NewSession()
	if err != nil {
		return ExecResult{}, err
	}
	defer session.Close()

	var stdout, stderr bytes.Buffer
	session.Stdout = &stdout
	session.Stderr = &stderr

	done := make(chan error, 1)
	go func() {
		done <- session.Run(command)
	}()

	select {
	case <-ctx.Done():
		_ = session.Close()
		return ExecResult{}, ctx.Err()
	case runErr := <-done:
		if runErr != nil {
			var exitErr *ssh.ExitError
			if errors.As(runErr, &exitErr) {
				return ExecResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: exitErr.ExitStatus()}, nil
			}
			if errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
				return ExecResult{}, runErr
			}
			return ExecResult{}, runErr
		}
		return ExecResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: 0}, nil
	}
}

// Keepalive 发送 SSH 保活请求以探测连接是否仍然可用。
func (c *sshConn) Keepalive(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := c.client.SendRequest("keepalive@openssh.com", true, nil)
		done <- err
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}

// Close 关闭底层 SSH 连接。
func (c *sshConn) Close() error {
	if c == nil || c.client == nil {
		return nil
	}
	return c.client.Close()
}
