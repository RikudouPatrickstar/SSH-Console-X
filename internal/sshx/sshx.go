// Package sshx 提供终端与资源监控共用的 SSH 认证、主机指纹校验与拨号逻辑。
package sshx

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"ssh-console-x/internal/config"
)

// Auth 是一次 SSH 登录所需的账号凭据。
type Auth struct {
	Username   string
	AuthType   config.AuthType
	Password   string
	PrivateKey string
	Passphrase string
}

// AuthMethods 根据账号认证方式构造 SSH 认证方法。
// 凭据不完整或私钥无法解析时返回中文错误，终端页面可直接展示。
func AuthMethods(auth Auth) ([]ssh.AuthMethod, error) {
	var authMethods []ssh.AuthMethod
	switch auth.AuthType {
	case config.AuthPassword:
		if auth.Password == "" {
			return nil, errors.New("该登录账号尚未配置登录密码，请先在账号编辑页面填写")
		}
		password := auth.Password
		authMethods = append(authMethods,
			ssh.Password(password),
			ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = password
				}
				return answers, nil
			}),
		)
	case config.AuthPrivateKey:
		signer, err := ParsePrivateKey([]byte(auth.PrivateKey), auth.Passphrase)
		if err != nil {
			return nil, fmt.Errorf("解析私钥失败：%w", err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	default:
		return nil, errors.New("不支持的 SSH 认证方式")
	}
	return authMethods, nil
}

// VerifyHostKeyFingerprint 以常量时间比较已保存与当前主机密钥指纹，不一致时返回中文错误。
func VerifyHostKeyFingerprint(saved, current string) error {
	if subtle.ConstantTimeCompare([]byte(saved), []byte(current)) != 1 {
		return fmt.Errorf("主机密钥指纹不匹配（已保存：%s，当前：%s），可能存在中间人攻击；如确认服务器更换了密钥，请在编辑页面重置主机密钥指纹", saved, current)
	}
	return nil
}

// ParsePrivateKey 解析私钥，支持带口令的加密私钥。
func ParsePrivateKey(keyData []byte, passphrase string) (ssh.Signer, error) {
	if strings.TrimSpace(string(keyData)) == "" {
		return nil, errors.New("私钥内容为空")
	}
	signer, err := ssh.ParsePrivateKey(keyData)
	if err == nil {
		return signer, nil
	}
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		if passphrase == "" {
			return nil, errors.New("私钥已加密，请填写私钥口令")
		}
		signer, err = ssh.ParsePrivateKeyWithPassphrase(keyData, []byte(passphrase))
		if err != nil {
			return nil, errors.New("私钥口令错误或私钥格式无效")
		}
		return signer, nil
	}
	return nil, errors.New("私钥格式无效，请确认粘贴了完整的私钥内容")
}

// DialContext 使用给定认证方式与主机密钥回调建立 SSH 客户端连接。
// 支持通过 ctx 取消 TCP 建连与 SSH 握手；ctx 取消时会关闭底层连接以中断握手。
func DialContext(ctx context.Context, address string, auth Auth, hostKeyCallback ssh.HostKeyCallback, timeout time.Duration) (*ssh.Client, error) {
	authMethods, err := AuthMethods(auth)
	if err != nil {
		return nil, err
	}
	if hostKeyCallback == nil {
		return nil, errors.New("缺少主机密钥校验回调")
	}
	dialer := net.Dialer{Timeout: timeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, errors.New("连接已取消")
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("连接 %s 超时", address)
		}
		return nil, fmt.Errorf("无法连接到 %s：%w", address, err)
	}
	clientConfig := &ssh.ClientConfig{
		User:            auth.Username,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCallback,
		Timeout:         timeout,
	}

	type handshakeResult struct {
		conn     ssh.Conn
		channels <-chan ssh.NewChannel
		requests <-chan *ssh.Request
		err      error
	}
	results := make(chan handshakeResult, 1)
	go func() {
		conn, channels, requests, handshakeErr := ssh.NewClientConn(rawConn, address, clientConfig)
		results <- handshakeResult{conn: conn, channels: channels, requests: requests, err: handshakeErr}
	}()

	select {
	case <-ctx.Done():
		_ = rawConn.Close()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("连接 %s 超时", address)
		}
		return nil, errors.New("连接已取消")
	case result := <-results:
		if result.err != nil {
			_ = rawConn.Close()
			return nil, fmt.Errorf("SSH 握手失败：%w", result.err)
		}
		return ssh.NewClient(result.conn, result.channels, result.requests), nil
	}
}
