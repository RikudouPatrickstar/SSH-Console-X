//go:build unix

package control

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"ssh-console-x/internal/config"
)

const (
	// controlSocketMode 是控制 Socket 的文件权限，仅允许当前用户访问。
	controlSocketMode = 0o600
	// controlProbeTimeout 是启动时探测残留 Socket 的超时时间。
	controlProbeTimeout = 300 * time.Millisecond
	// controlIOTimeout 是服务端单次控制请求的读写总超时时间。
	controlIOTimeout = 30 * time.Second
)

// Server 是 Unix 平台的本地控制 Socket 服务，串行处理并发重载请求。
type Server struct {
	socketPath string
	listener   net.Listener
	socketInfo os.FileInfo
	reload     func() (*config.ReloadResult, error)

	// reloadMu 保证并发到达的重载请求逐个在 Store 写锁内串行执行。
	reloadMu sync.Mutex
	// connsMu 保护活跃连接集合与关闭状态，确保退出时能中断阻塞中的客户端。
	connsMu   sync.Mutex
	conns     map[net.Conn]struct{}
	closing   bool
	wg        sync.WaitGroup
	closeOnce sync.Once
}

// NewServer 探测并清理残留 Socket 后监听指定控制 Socket 路径。
func NewServer(socketPath string, reload func() (*config.ReloadResult, error)) (*Server, error) {
	if strings.TrimSpace(socketPath) == "" {
		return nil, errors.New("控制 Socket 路径不能为空")
	}
	if reload == nil {
		return nil, errors.New("控制通道缺少重载处理函数")
	}
	if info, err := os.Lstat(socketPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("控制 Socket 路径已存在且不是 Socket 文件：%s", socketPath)
		}
		// 尝试连接探测是否有进程仍在监听：连接成功说明服务正在运行，不能删除。
		conn, dialErr := net.DialTimeout("unix", socketPath, controlProbeTimeout)
		if dialErr == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("控制 Socket 已被其他进程监听：%s", socketPath)
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) && !errors.Is(dialErr, syscall.ENOENT) {
			return nil, fmt.Errorf("探测残留控制 Socket 失败：%w", dialErr)
		}
		if removeErr := os.Remove(socketPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return nil, fmt.Errorf("清理残留控制 Socket 失败：%w", removeErr)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("检查控制 Socket 失败：%w", err)
	}

	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("监听控制 Socket 失败：%w", err)
	}
	// 禁止 Go 在 Close 时自动删除路径，改为由本进程比对文件信息后只删除自己创建的 Socket。
	if unixListener, ok := listener.(*net.UnixListener); ok {
		unixListener.SetUnlinkOnClose(false)
	}
	if err := os.Chmod(socketPath, controlSocketMode); err != nil {
		_ = listener.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("设置控制 Socket 权限失败：%w", err)
	}
	info, err := os.Lstat(socketPath)
	if err != nil {
		_ = listener.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("读取控制 Socket 信息失败：%w", err)
	}
	server := &Server{
		socketPath: socketPath,
		listener:   listener,
		socketInfo: info,
		reload:     reload,
		conns:      make(map[net.Conn]struct{}),
	}
	server.wg.Add(1)
	go server.acceptLoop()
	return server, nil
}

// acceptLoop 持续接收控制连接，并为每个连接启动独立处理协程。
func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			return
		}
		if !s.trackConn(conn) {
			_ = conn.Close()
			continue
		}
		s.wg.Add(1)
		go s.handleConn(conn)
	}
}

// trackConn 登记活跃连接；服务正在关闭时拒绝登记并交由调用方关闭连接。
func (s *Server) trackConn(conn net.Conn) bool {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	if s.closing {
		return false
	}
	s.conns[conn] = struct{}{}
	return true
}

// untrackConn 从活跃连接集合中移除连接。
func (s *Server) untrackConn(conn net.Conn) {
	s.connsMu.Lock()
	delete(s.conns, conn)
	s.connsMu.Unlock()
}

// handleConn 读取单个控制请求、串行执行重载并返回 JSON 响应。
func (s *Server) handleConn(conn net.Conn) {
	defer s.wg.Done()
	defer s.untrackConn(conn)
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(controlIOTimeout)); err != nil {
		return
	}
	reader := bufio.NewReaderSize(io.LimitReader(conn, maxRequestBytes+1), 4096)
	decoder := json.NewDecoder(reader)
	var req Request
	if err := decoder.Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(Response{OK: false, Message: "控制请求无效：无法解析请求内容"})
		return
	}
	if req.Action != ActionReload {
		_ = json.NewEncoder(conn).Encode(Response{OK: false, Message: fmt.Sprintf("控制请求无效：不支持的操作 %q", req.Action)})
		return
	}
	// 串行执行重载，避免并发请求重复应用同一批 .new 文件。
	s.reloadMu.Lock()
	result, err := s.reload()
	s.reloadMu.Unlock()
	resp := newResponse(result, err)
	_ = conn.SetWriteDeadline(time.Now().Add(controlIOTimeout))
	if err := json.NewEncoder(conn).Encode(resp); err != nil {
		return
	}
}

// Close 关闭监听与活跃连接，并在路径仍指向本进程创建的 Socket 时删除它。
func (s *Server) Close() error {
	var closeErr error
	s.closeOnce.Do(func() {
		if s.listener != nil {
			if err := s.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				closeErr = err
			}
		}
		s.connsMu.Lock()
		s.closing = true
		for conn := range s.conns {
			_ = conn.Close()
		}
		s.connsMu.Unlock()
		s.wg.Wait()
		if s.socketInfo != nil {
			if info, err := os.Lstat(s.socketPath); err == nil && os.SameFile(s.socketInfo, info) {
				if err := os.Remove(s.socketPath); err != nil && !errors.Is(err, os.ErrNotExist) && closeErr == nil {
					closeErr = err
				}
			}
		}
	})
	return closeErr
}

// Reload 连接本地控制 Socket，发送重载请求并同步返回中文结果。
func Reload(socketPath string) (bool, string, error) {
	conn, err := net.DialTimeout("unix", socketPath, 3*time.Second)
	if err != nil {
		return false, "", err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(controlIOTimeout)); err != nil {
		return false, "", err
	}
	if err := json.NewEncoder(conn).Encode(Request{Action: ActionReload}); err != nil {
		return false, "", fmt.Errorf("发送重载请求失败：%w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(conn, maxResponseBytes+1))
	if err != nil {
		return false, "", fmt.Errorf("读取重载响应失败：%w", err)
	}
	if len(raw) > maxResponseBytes {
		return false, "", errors.New("重载响应超过大小上限")
	}
	var resp Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return false, "", fmt.Errorf("解析重载响应失败：%w", err)
	}
	if resp.Message == "" {
		if resp.OK {
			resp.Message = "重载成功"
		} else {
			resp.Message = "重载失败"
		}
	}
	return resp.OK, resp.Message, nil
}
