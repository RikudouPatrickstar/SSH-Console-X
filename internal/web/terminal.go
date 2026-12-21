package web

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
)

const (
	// sshDialTimeout 为 TCP 连接与 SSH 握手的超时时间。
	sshDialTimeout = 15 * time.Second
	// wsWriteTimeout 为发送单条 WebSocket 消息的超时时间。
	wsWriteTimeout = 15 * time.Second
	// wsMaxMessageBytes 限制浏览器发送的单条消息大小。
	wsMaxMessageBytes = 2 << 20
)

// wsClientMessage 是浏览器发往服务端的文本控制消息。
type wsClientMessage struct {
	Type  string `json:"type"`
	Data  string `json:"data"`
	Cols  int    `json:"cols"`
	Rows  int    `json:"rows"`
	Bytes int    `json:"bytes"`
}

// terminalTarget 表示一次终端连接的目标：服务器与所选登录账号。
type terminalTarget struct {
	Server  *config.Server
	Account *config.ServerAccount
}

// terminalTab 表示多标签终端页面中的一个终端标签，每个标签对应独立的服务器登录账号。
type terminalTab struct {
	Server  *config.Server
	Account *config.ServerAccount
	Session string
}

// handleTerminalPage 展示单个服务器登录账号的终端页面，必须明确指定登录账号。
func (s *Server) handleTerminalPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	serverID := r.PathValue("serverID")
	accountID := strings.TrimSpace(r.URL.Query().Get("account"))
	server, account, err := s.resolveTerminalTarget(w, r, project.ID, serverID, accountID)
	if err != nil {
		return
	}
	s.renderTerminalPage(w, r, sess, user, project, []terminalTarget{{Server: server, Account: account}})
}

// resolveTerminalTarget 按服务器与账号 ID 加载终端目标并返回中文错误页面。
func (s *Server) resolveTerminalTarget(w http.ResponseWriter, r *http.Request, projectID, serverID, accountID string) (*config.Server, *config.ServerAccount, error) {
	server, err := s.store.GetServer(projectID, serverID)
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "服务器不存在", "服务器不存在或已被删除。")
		return nil, nil, err
	}
	if accountID == "" {
		err = errors.New("缺少登录账号")
		s.renderError(w, r, http.StatusBadRequest, "未选择登录账号", "请先选择登录账号。")
		return nil, nil, err
	}
	account := server.AccountByID(accountID)
	if account == nil {
		err = config.ErrAccountNotFound
		s.renderError(w, r, http.StatusNotFound, "登录账号不存在", "登录账号不存在或已被删除。")
		return nil, nil, err
	}
	return server, account, nil
}

// handleTerminalsPage 根据批量连接目标列表渲染多标签终端页面。
// 每个 target 参数格式为 serverID:accountID，一个目标对应一个终端标签。
func (s *Server) handleTerminalsPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	maxTabs := s.store.TerminalConfig().MaxTabs
	if maxTabs <= 0 {
		maxTabs = config.DefaultTerminalMaxTabs
	}
	rawTargets := r.URL.Query()["target"]
	if len(rawTargets) == 0 {
		s.renderError(w, r, http.StatusBadRequest, "未选择服务器", "请先勾选服务器。")
		return
	}
	type rawTarget struct {
		serverID  string
		accountID string
	}
	targets := make([]rawTarget, 0, len(rawTargets))
	seen := make(map[string]bool)
	for _, raw := range rawTargets {
		serverID, accountID, found := strings.Cut(strings.TrimSpace(raw), ":")
		serverID = strings.TrimSpace(serverID)
		accountID = strings.TrimSpace(accountID)
		if !found || serverID == "" || accountID == "" {
			s.renderError(w, r, http.StatusBadRequest, "连接目标无效", "连接目标格式不正确。")
			return
		}
		key := serverID + "\x00" + accountID
		if seen[key] {
			continue
		}
		seen[key] = true
		targets = append(targets, rawTarget{serverID: serverID, accountID: accountID})
	}
	if len(targets) == 0 {
		s.renderError(w, r, http.StatusBadRequest, "未选择服务器", "请先勾选服务器。")
		return
	}
	if len(targets) > maxTabs {
		s.renderError(w, r, http.StatusBadRequest, "终端数量超出限制", fmt.Sprintf("一次最多同时打开 %d 台终端。", maxTabs))
		return
	}
	resolved := make([]terminalTarget, 0, len(targets))
	for _, target := range targets {
		server, account, err := s.resolveTerminalTarget(w, r, project.ID, target.serverID, target.accountID)
		if err != nil {
			return
		}
		resolved = append(resolved, terminalTarget{Server: server, Account: account})
	}
	s.renderTerminalPage(w, r, sess, user, project, resolved)
}

// renderTerminalPage 为选中的终端目标分别生成独立会话令牌并渲染多标签终端页面。
func (s *Server) renderTerminalPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User, project *config.Project, targets []terminalTarget) {
	data := s.newPageData(r, sess, user)
	if len(targets) == 1 {
		data.Title = targets[0].Server.Name + " · " + targets[0].Account.Username + " · SSH 终端"
	} else {
		data.Title = fmt.Sprintf("%d 个终端 · %s", len(targets), project.Name)
	}
	data.Active = "servers"
	data.Project = project
	termCfg := s.store.TerminalConfig()
	data.MaxTerminalTabs = termCfg.MaxTabs
	if data.MaxTerminalTabs <= 0 {
		data.MaxTerminalTabs = config.DefaultTerminalMaxTabs
	}
	data.MaxUploadSizeMB = termCfg.MaxUploadSizeMB
	if data.MaxUploadSizeMB <= 0 {
		data.MaxUploadSizeMB = config.DefaultTerminalMaxUploadSizeMB
	}
	for _, target := range targets {
		token, err := auth.RandomToken(24)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, "页面加载失败", "生成终端会话标识失败，请稍后重试。")
			return
		}
		data.TerminalTabs = append(data.TerminalTabs, terminalTab{Server: target.Server, Account: target.Account, Session: token})
	}
	if len(data.TerminalTabs) > 0 {
		data.Server = data.TerminalTabs[0].Server
		data.ServerAccount = data.TerminalTabs[0].Account
		data.TerminalSession = data.TerminalTabs[0].Session
	}
	s.renderPage(w, "terminal", "layout", data, http.StatusOK)
}

// handleTerminalWS 将 WebSocket 连接桥接到 SSH 会话。
func (s *Server) handleTerminalWS(w http.ResponseWriter, r *http.Request) {
	sess, user := s.authenticate(w, r)
	if sess == nil || user == nil {
		http.Error(w, "未登录或会话已过期，请刷新页面重新登录。", http.StatusUnauthorized)
		return
	}
	projectID := r.URL.Query().Get("project")
	if _, err := s.store.GetProject(projectID); err != nil {
		http.Error(w, "项目或服务器配置不存在或已被删除。", http.StatusNotFound)
		return
	}
	if !s.store.CanAccessProject(user, projectID) {
		http.Error(w, "您没有权限访问该项目，请联系管理员授权。", http.StatusForbidden)
		return
	}
	server, err := s.store.GetServer(projectID, r.URL.Query().Get("server"))
	if err != nil {
		http.Error(w, "项目或服务器配置不存在或已被删除。", http.StatusNotFound)
		return
	}
	accountID := strings.TrimSpace(r.URL.Query().Get("account"))
	if accountID == "" {
		http.Error(w, "缺少登录账号。", http.StatusBadRequest)
		return
	}
	account := server.AccountByID(accountID)
	if account == nil {
		http.Error(w, "所选登录账号不存在或已被删除。", http.StatusNotFound)
		return
	}

	upgrader := websocket.Upgrader{
		HandshakeTimeout: 10 * time.Second,
		ReadBufferSize:   4096,
		WriteBufferSize:  4096,
		CheckOrigin: func(req *http.Request) bool {
			origin := strings.TrimSpace(req.Header.Get("Origin"))
			if origin == "" {
				return false
			}
			parsed, err := url.Parse(origin)
			if err != nil {
				return false
			}
			return strings.EqualFold(parsed.Host, req.Host)
		},
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("WebSocket 升级失败：%v", err)
		return
	}
	defer conn.Close()
	conn.SetReadLimit(wsMaxMessageBytes)

	log.Printf("用户 %s 打开服务器 %s 的终端（登录账号 %s）", user.Username, server.ID, sanitizeLogField(account.Username))
	sessionToken := strings.TrimSpace(r.URL.Query().Get("session"))
	if err := s.runSSHSession(r.Context(), conn, projectID, server, account, sessionToken, sess.ID, user.ID, user.Username); err != nil {
		log.Printf("服务器 %s（登录账号 %s）的 SSH 会话结束：%v", server.ID, sanitizeLogField(account.Username), err)
	}
}

// wsWriter 串行化 WebSocket 写操作，避免并发写入导致连接异常。
type wsWriter struct {
	mu   sync.Mutex
	conn *websocket.Conn
}

// writeBinary 将终端输出发送给浏览器。
func (w *wsWriter) writeBinary(data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	return w.conn.WriteMessage(websocket.BinaryMessage, data)
}

// writeJSON 向浏览器发送 JSON 控制消息。
func (w *wsWriter) writeJSON(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	return w.conn.WriteMessage(websocket.TextMessage, data)
}

// sendError 将中文错误信息发送给浏览器。
func (w *wsWriter) sendError(message string) {
	_ = w.writeJSON(map[string]string{"type": "error", "message": message})
}

// sendClosed 告知浏览器远程会话已结束。
func (w *wsWriter) sendClosed(message string) {
	_ = w.writeJSON(map[string]string{"type": "closed", "message": message})
}

// terminalOutputFlowLimit 是单个终端会话允许尚未被浏览器确认的最大输出字节数。
const terminalOutputFlowLimit = 256 * 1024

// terminalOutputFlow 通过等待浏览器 ACK 控制服务端输出速度，避免大量输出瞬间堆积到浏览器。
type terminalOutputFlow struct {
	mu      sync.Mutex
	cond    *sync.Cond
	pending int
	limit   int
	closed  bool
}

// newTerminalOutputFlow 创建带指定待确认字节上限的输出流控器。
func newTerminalOutputFlow(limit int) *terminalOutputFlow {
	f := &terminalOutputFlow{limit: limit}
	f.cond = sync.NewCond(&f.mu)
	return f
}

// acquire 预留待发送字节额度；额度不足时阻塞，直到浏览器确认或会话关闭。
func (f *terminalOutputFlow) acquire(n int) bool {
	if n <= 0 {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for !f.closed && f.pending > 0 && f.pending+n > f.limit {
		f.cond.Wait()
	}
	if f.closed {
		return false
	}
	f.pending += n
	return true
}

// ack 释放浏览器已确认的字节额度。
func (f *terminalOutputFlow) ack(n int) {
	if n <= 0 {
		return
	}
	f.mu.Lock()
	if n >= f.pending {
		f.pending = 0
	} else {
		f.pending -= n
	}
	f.cond.Broadcast()
	f.mu.Unlock()
}

// close 结束流控等待并唤醒所有阻塞中的输出协程。
func (f *terminalOutputFlow) close() {
	f.mu.Lock()
	f.closed = true
	f.cond.Broadcast()
	f.mu.Unlock()
}

// runSSHSession 建立 SSH 会话并在 WebSocket 与终端之间转发数据。
// 用户提交的命令行会连同所属服务器编号一并写入运行日志。
// sessionID 用于在终端连接存续期间持续滑动续期登录会话，避免长时间挂机任务期间会话过期。
func (s *Server) runSSHSession(ctx context.Context, conn *websocket.Conn, projectID string, server *config.Server, account *config.ServerAccount, sessionToken, sessionID, userID, username string) error {
	writer := &wsWriter{conn: conn}
	outputFlow := newTerminalOutputFlow(terminalOutputFlowLimit)
	defer outputFlow.close()

	client, err := s.dialSSH(projectID, server, account)
	if err != nil {
		writer.sendError(err.Error())
		return err
	}
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		message := "创建 SSH 会话失败：" + err.Error()
		writer.sendError(message)
		return errors.New(message)
	}
	defer session.Close()

	stdin, err := session.StdinPipe()
	if err != nil {
		message := "获取标准输入管道失败：" + err.Error()
		writer.sendError(message)
		return errors.New(message)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		message := "获取标准输出管道失败：" + err.Error()
		writer.sendError(message)
		return errors.New(message)
	}
	stderr, err := session.StderrPipe()
	if err != nil {
		message := "获取标准错误管道失败：" + err.Error()
		writer.sendError(message)
		return errors.New(message)
	}

	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := session.RequestPty("xterm-256color", 30, 100, modes); err != nil {
		message := "申请伪终端失败（服务器可能禁用了 PTY）：" + err.Error()
		writer.sendError(message)
		return errors.New(message)
	}

	// 通过包装命令启动 Shell，以便在不修改用户配置的前提下获取 Shell 进程号。
	// 若服务器禁止 exec 请求，则退回普通交互式 Shell，文件面板将使用用户主目录。
	cwdFallback := false
	if err := session.Start(shellBootstrapCommand); err != nil {
		if shellErr := session.Shell(); shellErr != nil {
			message := "启动远程 Shell 失败：" + shellErr.Error()
			writer.sendError(message)
			return errors.New(message)
		}
		cwdFallback = true
	}

	var tctx *terminalContext
	if sessionToken != "" {
		tctx = &terminalContext{
			token:           sessionToken,
			userID:          userID,
			projectID:       projectID,
			serverID:        server.ID,
			accountID:       account.ID,
			accountUsername: account.Username,
			client:          client,
			cwdFallback:     cwdFallback,
		}
		if err := s.terminals.register(tctx); err != nil {
			writer.sendError(err.Error())
			return err
		}
		defer func() {
			s.terminals.unregister(tctx)
			tctx.shutdown()
		}()
	}

	if err := writer.writeJSON(map[string]string{"type": "connected"}); err != nil {
		return err
	}

	// 输出停滞后检测终端前台 Shell 用户；只在用户变化时通知页面，探测失败不影响终端。
	userWatcher := newShellUserWatcher(tctx, writer)
	if userWatcher != nil {
		userWatcher.start()
		// 先关闭 SSH 客户端以中断可能阻塞的 SFTP/exec 探测，再等待监视协程退出；外层清理会再次调用且保持幂等。
		defer func() {
			tctx.shutdown()
			userWatcher.stop()
		}()
	}

	// 将远程标准输出与标准错误转发到浏览器，并过滤内部的目录追踪控制序列。
	var outputWG sync.WaitGroup
	outputWG.Add(2)
	copyOutput := func(reader io.Reader) {
		defer outputWG.Done()
		filter := &terminalOutputFilter{}
		if tctx != nil {
			filter.onPID = func(pid int) {
				if tctx.setPID(pid) {
					go s.pushTerminalCwd(tctx, writer)
				}
			}
		}
		buffer := make([]byte, 32*1024)
		for {
			n, readErr := reader.Read(buffer)
			if n > 0 {
				data := filter.Process(buffer[:n])
				if len(data) > 0 {
					if !outputFlow.acquire(len(data)) {
						return
					}
					if writeErr := writer.writeBinary(data); writeErr != nil {
						outputFlow.ack(len(data))
						return
					}
					if userWatcher != nil {
						userWatcher.notify()
					}
				}
			}
			if readErr != nil {
				if rest := filter.Flush(); len(rest) > 0 && outputFlow.acquire(len(rest)) {
					if writeErr := writer.writeBinary(rest); writeErr != nil {
						outputFlow.ack(len(rest))
					}
				}
				return
			}
		}
	}
	go copyOutput(stdout)
	go copyOutput(stderr)

	done := make(chan struct{})
	defer close(done)

	// 定期发送 SSH 保活请求，避免空闲连接被网络设备断开。
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if !s.store.CanAccessProjectByUserID(userID, projectID) {
					writer.sendError("项目访问权限已被撤销，终端连接已断开。")
					_ = conn.Close()
					return
				}
				// 只要终端还连着，就持续滑动续期登录会话；若会话已被销毁（退出登录、修改或重置密码），立即断开终端。
				if !s.sessions.Touch(sessionID) {
					writer.sendError("登录会话已失效，终端连接已断开。")
					_ = conn.Close()
					return
				}
				if _, _, keepaliveErr := client.SendRequest("keepalive@openssh.com", true, nil); keepaliveErr != nil {
					return
				}
			}
		}
	}()

	// 定期发送 WebSocket 心跳帧，浏览器会自动回复 Pong。
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if pingErr := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteTimeout)); pingErr != nil {
					return
				}
			}
		}
	}()

	// 记录用户在终端中提交的命令，日志中同时标注所属服务器编号。
	commandTracker := newTerminalInputTracker(func(command string) {
		log.Printf("用户 %s 在服务器 %s（登录账号 %s）执行命令：%s", username, server.ID, sanitizeLogField(account.Username), sanitizeLogField(command))
	})

	// 读取浏览器发来的键盘输入与窗口尺寸变化。
	inputDone := make(chan error, 1)
	go func() {
		for {
			messageType, data, readErr := conn.ReadMessage()
			if readErr != nil {
				inputDone <- readErr
				return
			}
			// 每次收到浏览器操作时实时检查项目访问权限，管理员撤销授权后立即断开已有终端。
			if !s.store.CanAccessProjectByUserID(userID, projectID) {
				writer.sendError("项目访问权限已被撤销，终端连接已断开。")
				inputDone <- errors.New("项目访问权限已被撤销")
				return
			}
			// 同时校验登录会话仍然有效：退出登录、修改或重置密码后立即断开已有终端。
			if !s.sessions.Touch(sessionID) {
				writer.sendError("登录会话已失效，终端连接已断开。")
				inputDone <- errors.New("登录会话已失效")
				return
			}
			switch messageType {
			case websocket.TextMessage:
				var message wsClientMessage
				if jsonErr := json.Unmarshal(data, &message); jsonErr != nil {
					continue
				}
				switch message.Type {
				case "input":
					if message.Data != "" {
						if _, writeErr := io.WriteString(stdin, message.Data); writeErr != nil {
							inputDone <- writeErr
							return
						}
						commandTracker.Feed(message.Data)
					}
				case "resize":
					if message.Cols > 0 && message.Rows > 0 && message.Cols <= 1000 && message.Rows <= 1000 {
						if resizeErr := session.WindowChange(message.Rows, message.Cols); resizeErr != nil {
							inputDone <- resizeErr
							return
						}
					}
				case "ack":
					if message.Bytes > 0 {
						outputFlow.ack(message.Bytes)
					}
				}
			case websocket.BinaryMessage:
				if len(data) > 0 {
					if _, writeErr := stdin.Write(data); writeErr != nil {
						inputDone <- writeErr
						return
					}
					commandTracker.Feed(string(data))
				}
			}
		}
	}()

	sessionDone := make(chan error, 1)
	go func() {
		sessionDone <- session.Wait()
	}()

	select {
	case <-ctx.Done():
		return nil
	case <-inputDone:
		// 浏览器关闭了连接或输入管道出错。
		return nil
	case waitErr := <-sessionDone:
		// 远程 Shell 退出，等待剩余输出发送完毕。
		waitWithTimeout(&outputWG, 2*time.Second)
		if waitErr != nil {
			writer.sendClosed("远程会话已结束")
		} else {
			writer.sendClosed("远程会话已正常退出")
		}
		return nil
	}
}

// pushTerminalCwd 在获取到终端 Shell 进程号后主动推送一次当前目录。
func (s *Server) pushTerminalCwd(tctx *terminalContext, writer *wsWriter) {
	path, err := tctx.currentWorkingDir()
	if err == nil {
		_ = writer.writeJSON(map[string]string{"type": "cwd", "path": path})
	}
}

// dialSSH 根据服务器与登录账号配置建立 SSH 客户端连接。
func (s *Server) dialSSH(projectID string, server *config.Server, account *config.ServerAccount) (*ssh.Client, error) {
	if account == nil {
		return nil, config.ErrAccountNotFound
	}
	var authMethods []ssh.AuthMethod
	switch account.AuthType {
	case config.AuthPassword:
		if account.Password == "" {
			return nil, errors.New("该登录账号尚未配置登录密码，请先在账号编辑页面填写")
		}
		password := account.Password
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
		signer, err := parsePrivateKey([]byte(account.PrivateKey), account.Passphrase)
		if err != nil {
			return nil, fmt.Errorf("解析私钥失败：%w", err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	default:
		return nil, errors.New("不支持的 SSH 认证方式")
	}

	// 首次连接采用 TOFU（首次使用即信任）策略：握手与认证全部成功后再持久化指纹，
	// 避免认证失败时提前信任了不可靠的主机密钥。
	var firstSeenFingerprint string
	hostKeyCallback := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		fingerprint := ssh.FingerprintSHA256(key)
		if server.HostKeyFingerprint != "" {
			return verifyHostKeyFingerprint(server.HostKeyFingerprint, fingerprint)
		}
		// 快照指纹为空时，按服务器串行化首次信任决策，并重新读取库中当前指纹，
		// 避免并发首次连接时分别信任不同指纹。
		lock := s.hostKeyLock(projectID, server.ID)
		lock.Lock()
		defer lock.Unlock()
		current, err := s.store.GetServer(projectID, server.ID)
		if err != nil {
			return fmt.Errorf("读取服务器配置失败：%w", err)
		}
		if current.HostKeyFingerprint != "" {
			return verifyHostKeyFingerprint(current.HostKeyFingerprint, fingerprint)
		}
		firstSeenFingerprint = fingerprint
		return nil
	}

	address := net.JoinHostPort(server.Host, strconv.Itoa(server.Port))
	dialer := net.Dialer{Timeout: sshDialTimeout}
	rawConn, err := dialer.Dial("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("无法连接到 %s：%w", address, err)
	}
	clientConfig := &ssh.ClientConfig{
		User:            account.Username,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCallback,
		Timeout:         sshDialTimeout,
	}
	conn, channels, requests, err := ssh.NewClientConn(rawConn, address, clientConfig)
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("SSH 握手失败：%w", err)
	}
	if firstSeenFingerprint != "" {
		current, recorded, err := s.store.RecordHostKeyFingerprint(projectID, server.ID, firstSeenFingerprint)
		if err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("保存主机密钥指纹失败：%w", err)
		}
		if !recorded {
			// 并发首次连接中另一连接已写入指纹：必须与本次接受的指纹一致，否则拒绝连接。
			if verifyErr := verifyHostKeyFingerprint(current, firstSeenFingerprint); verifyErr != nil {
				_ = conn.Close()
				return nil, verifyErr
			}
		} else {
			log.Printf("首次连接主机 %s，已信任主机密钥指纹：%s", address, firstSeenFingerprint)
		}
	}
	return ssh.NewClient(conn, channels, requests), nil
}

// verifyHostKeyFingerprint 以常量时间比较已保存与当前主机密钥指纹，不一致时返回中文错误。
func verifyHostKeyFingerprint(saved, current string) error {
	if subtle.ConstantTimeCompare([]byte(saved), []byte(current)) != 1 {
		return fmt.Errorf("主机密钥指纹不匹配（已保存：%s，当前：%s），可能存在中间人攻击；如确认服务器更换了密钥，请在编辑页面重置主机密钥指纹", saved, current)
	}
	return nil
}

// parsePrivateKey 解析私钥，支持带口令的加密私钥。
func parsePrivateKey(keyData []byte, passphrase string) (ssh.Signer, error) {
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

// waitWithTimeout 最多等待指定时间让 WaitGroup 完成。
func waitWithTimeout(wg *sync.WaitGroup, timeout time.Duration) {
	finished := make(chan struct{})
	go func() {
		wg.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(timeout):
	}
}
