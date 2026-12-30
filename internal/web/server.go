package web

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
	"ssh-console-x/internal/monitor"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static
var staticFiles embed.FS

const (
	// sessionCookieName 保存登录会话 ID。
	sessionCookieName = "sm_session"
	// csrfCookieName 保存未登录页面的 CSRF 令牌。
	csrfCookieName = "sm_csrf"
	// sessionTTL 为登录会话有效期。
	sessionTTL = 12 * time.Hour
	// sessionCleanupInterval 为后台清理过期会话的周期。
	sessionCleanupInterval = 10 * time.Minute
	// maxFormBytes 限制表单请求体大小，防止超大私钥等数据耗尽内存。
	maxFormBytes = 1 << 20
)

// Server 提供 Web 管理界面与 WebSocket SSH 终端。
type Server struct {
	store        *config.Store
	sessions     *auth.Manager
	setupLimiter *auth.LoginLimiter
	// runtimeMu 保护可通过配置热加载替换的运行参数，避免请求读取与热加载切换发生数据竞争。
	runtimeMu      sync.RWMutex
	loginLimiter   *auth.LoginLimiter
	trustedProxies []netip.Prefix
	// cleanupCtx 是后台清理协程的父上下文；loginStop 随限流器重建而切换，旧实例停止后不再清理。
	cleanupCtx    context.Context
	cleanupCancel context.CancelFunc
	loginStop     func()
	setupStop     func()
	sessionsStop  func()
	templates     map[string]*template.Template
	static        http.Handler
	assetVersion  string
	terminals     *terminalRegistry
	monitor       *monitor.Collector
	// hostKeyMu 与 hostKeyLocks 用于按服务器串行化首次信任（TOFU）决策，避免并发首连竞态。
	hostKeyMu    sync.Mutex
	hostKeyLocks map[string]*sync.Mutex
	// storeHookCleanup 用于在关闭服务时取消 Store 上的重载与变更回调。
	storeHookCleanup func()
	// setupToken 是系统未初始化时的一次性初始化令牌，仅通过启动日志提供给运维人员。
	setupToken string
}

// pageData 是所有页面模板共用的数据结构。
type pageData struct {
	Title    string
	Active   string
	Project  *config.Project
	Projects []*config.Project
	User     *config.User
	CSRF     string
	Flash    string
	Error    string
	// ErrorAsToast 标记登录或初始化表单错误需通过页面悬浮提示展示；
	// 独立错误页仍将错误内容渲染在页面卡片中。
	ErrorAsToast            bool
	Code                    int
	Form                    map[string]string
	AllowedUsers            map[string]bool
	Servers                 []*config.Server
	ServerGroups            []serverGroup
	HasNamedServerGroups    bool
	ProjectGroups           []projectGroup
	HasNamedProjectGroups   bool
	ProjectGroupSuggestions []string
	ServerGroupSuggestions  []string
	Server                  *config.Server
	ServerAccount           *config.ServerAccount
	Users                   []*config.User
	Target                  *config.User
	IsEdit                  bool
	IsSelf                  bool
	TerminalSession         string
	TerminalTabs            []terminalTab
	MaxTerminalTabs         int
	MaxUploadSizeMB         int
	// ProjectCount 是当前用户可访问的项目数量，用于决定服务器页是否显示项目列表入口。
	ProjectCount int
	// ProjectPackageMaxMB 是当前配置允许导入的项目迁移包最大大小（MiB）。
	ProjectPackageMaxMB int
	// Metrics 是按服务器 ID 索引的资源监控展示视图。
	Metrics map[string]metricsView
}

// Metric 返回指定服务器的资源监控视图，不存在时返回检测中占位。
func (d pageData) Metric(serverID string) metricsView {
	if view, ok := d.Metrics[serverID]; ok {
		return view
	}
	return pendingMetricsView()
}

// FormValue 安全读取表单回填值，键不存在时返回空字符串。
func (d pageData) FormValue(key string) string {
	if d.Form == nil {
		return ""
	}
	return d.Form[key]
}

// New 初始化 Web 服务，加载内嵌模板与静态资源。
func New(store *config.Store) (*Server, error) {
	if err := mime.AddExtensionType(".webmanifest", "application/manifest+json"); err != nil {
		return nil, fmt.Errorf("注册 Web App Manifest 媒体类型失败：%w", err)
	}
	staticRoot, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return nil, fmt.Errorf("加载静态资源失败：%w", err)
	}
	assetVersion, err := computeAssetVersion(staticRoot)
	if err != nil {
		return nil, fmt.Errorf("计算静态资源版本失败：%w", err)
	}
	templates, err := parseTemplates(assetVersion)
	if err != nil {
		return nil, err
	}
	serverCfg := store.ServerConfig()
	trustedProxies, err := parseTrustedProxies(serverCfg.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("解析可信代理配置失败：%w", err)
	}
	authCfg := serverCfg.Auth
	loginLimiter := auth.NewLoginLimiter(auth.LoginLimiterConfig{
		Window:        time.Duration(authCfg.LoginWindowMinutes) * time.Minute,
		LockDuration:  time.Duration(authCfg.LoginLockMinutes) * time.Minute,
		MaxAttempts:   authCfg.LoginMaxAttempts,
		MaxIPAttempts: authCfg.LoginMaxIPAttempts,
	})
	// 初始化令牌校验失败限流：防止未认证客户端反复提交错误令牌刷日志/占用资源。
	setupLimiter := auth.NewLoginLimiter(auth.LoginLimiterConfig{
		Window:        5 * time.Minute,
		LockDuration:  10 * time.Minute,
		MaxAttempts:   5,
		MaxIPAttempts: 5,
	})
	sessions := auth.NewManager(sessionTTL)
	cleanupCtx, cancelCleanup := context.WithCancel(context.Background())
	stopSessions := sessions.StartCleanup(cleanupCtx, sessionCleanupInterval)
	stopLimiter := loginLimiter.StartCleanup(cleanupCtx, 5*time.Minute)
	stopSetupLimiter := setupLimiter.StartCleanup(cleanupCtx, 5*time.Minute)
	server := &Server{
		store:          store,
		sessions:       sessions,
		loginLimiter:   loginLimiter,
		setupLimiter:   setupLimiter,
		trustedProxies: trustedProxies,
		cleanupCtx:     cleanupCtx,
		cleanupCancel:  cancelCleanup,
		loginStop:      stopLimiter,
		setupStop:      stopSetupLimiter,
		sessionsStop:   stopSessions,
		templates:      templates,
		static:         http.FileServer(http.FS(staticRoot)),
		assetVersion:   assetVersion,
		terminals:      newTerminalRegistry(),
		monitor:        monitor.New(store),
	}
	// 显式撤销登录会话时关闭对应终端，确保退出登录、改密、重置密码和删除用户立即断开已连接终端。
	sessions.SetRevokeCallbacks(
		func(sessionID string) {
			server.terminals.closeBySessionID(sessionID, terminalSessionRevokedMessage)
		},
		func(userID string) {
			server.terminals.closeByUserID(userID, terminalSessionRevokedMessage)
		},
	)
	if !store.Initialized() {
		// 系统尚未初始化时生成一次性初始化令牌，仅在启动日志中输出，
		// 防止服务对外暴露后他人抢先完成首次初始化并接管系统。
		token, err := auth.RandomToken(32)
		if err != nil {
			server.Close()
			return nil, fmt.Errorf("生成初始化令牌失败：%w", err)
		}
		server.setupToken = token
	}
	// 配置热加载切换内存快照后，由 Store 在写锁内回调刷新可信代理与登录限流器。
	cleanupReload := store.SetReloadHook(server.applyReloadedConfig)
	// 业务数据保存或热加载后唤醒资源监控重新对账（在 Store 释放写锁后调用）。
	cleanupChange := store.SetChangeHook(server.monitor.Wake)
	server.storeHookCleanup = func() {
		cleanupReload()
		cleanupChange()
	}
	return server, nil
}

// currentLoginLimiter 返回当前生效的登录限流器，供请求在热加载重建期间安全读取。
func (s *Server) currentLoginLimiter() *auth.LoginLimiter {
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	return s.loginLimiter
}

// currentTrustedProxies 返回当前生效的可信代理前缀列表快照。
func (s *Server) currentTrustedProxies() []netip.Prefix {
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	return s.trustedProxies
}

// applyReloadedConfig 在配置热加载写锁内刷新运行时组件：
// 可信代理重新解析后原子替换，登录限流器按新参数重建并停止旧清理协程，已有锁定记录不再保留。
// 返回错误时尚未改动任何运行时状态，由 Store 回滚正式文件并保留旧内存快照。
func (s *Server) applyReloadedConfig(cfg *config.Config) error {
	trustedProxies, err := parseTrustedProxies(cfg.Server.TrustedProxies)
	if err != nil {
		return fmt.Errorf("解析可信代理配置失败：%w", err)
	}
	authCfg := cfg.Server.Auth
	nextLimiter := auth.NewLoginLimiter(auth.LoginLimiterConfig{
		Window:        time.Duration(authCfg.LoginWindowMinutes) * time.Minute,
		LockDuration:  time.Duration(authCfg.LoginLockMinutes) * time.Minute,
		MaxAttempts:   authCfg.LoginMaxAttempts,
		MaxIPAttempts: authCfg.LoginMaxIPAttempts,
	})
	s.runtimeMu.Lock()
	cleanupCtx := s.cleanupCtx
	oldLoginStop := s.loginStop
	s.trustedProxies = trustedProxies
	s.loginLimiter = nextLimiter
	if cleanupCtx != nil {
		s.loginStop = nextLimiter.StartCleanup(cleanupCtx, 5*time.Minute)
	} else {
		s.loginStop = nil
	}
	s.runtimeMu.Unlock()
	if oldLoginStop != nil {
		// 主动停止旧限流器的清理协程，旧锁记录随旧实例一起丢弃。
		oldLoginStop()
	}
	return nil
}

// SetupToken 返回尚未初始化系统的一次性初始化令牌；系统已初始化时返回空字符串。
func (s *Server) SetupToken() string {
	if s.store.Initialized() {
		return ""
	}
	return s.setupToken
}

// Close 释放 Web 服务持有的后台资源（例如会话与限流记录定时清理协程）。
// 服务关闭时会主动断开活跃终端会话并等待其完成注销，便于向浏览器发送结束提示。
func (s *Server) Close() {
	s.runtimeMu.Lock()
	hookCleanup := s.storeHookCleanup
	s.storeHookCleanup = nil
	s.runtimeMu.Unlock()
	if hookCleanup != nil {
		hookCleanup()
	}
	if s.monitor != nil {
		s.monitor.Close()
	}
	if s.terminals != nil {
		s.terminals.shutdownAll()
		s.terminals.waitEmpty(2 * time.Second)
	}
	s.runtimeMu.Lock()
	cancel := s.cleanupCancel
	loginStop := s.loginStop
	setupStop := s.setupStop
	sessionsStop := s.sessionsStop
	s.cleanupCancel = nil
	s.cleanupCtx = nil
	s.loginStop = nil
	s.setupStop = nil
	s.sessionsStop = nil
	s.runtimeMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if loginStop != nil {
		loginStop()
	}
	if setupStop != nil {
		setupStop()
	}
	if sessionsStop != nil {
		sessionsStop()
	}
}

// Handler 返回带安全响应头与访问日志的 HTTP 处理器。
func (s *Server) Handler() http.Handler {
	return s.securityHeaders(noStoreDynamic(s.logRequests(s.routes())))
}

// routes 注册全部路由。
func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// 静态资源
	staticHandler := http.StripPrefix("/static/", cacheStatic(s.static, s.assetVersion))
	mux.Handle("GET /static/", staticHandler)
	// 兼容浏览器直接请求根路径 /favicon.ico（书签、固定到任务栏等场景）。
	faviconHandler := cacheStatic(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		faviconRequest := r.Clone(r.Context())
		faviconRequest.URL.Path = "/img/favicon.ico"
		s.static.ServeHTTP(w, faviconRequest)
	}), s.assetVersion)
	mux.Handle("GET /favicon.ico", faviconHandler)

	// 未登录页面
	mux.HandleFunc("GET /setup", s.handleSetupPage)
	mux.HandleFunc("POST /setup", s.handleSetupPost)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleLoginPost)
	mux.HandleFunc("POST /logout", s.wrapAuthedPost(s.handleLogout))

	// 登录后的管理页面：根路径根据可访问项目数量决定进入服务器列表或项目选择页
	mux.HandleFunc("GET /{$}", s.wrapAuthed(s.handleHome))

	// 个人账号
	mux.HandleFunc("GET /account/password", s.wrapAuthed(s.handleAccountPasswordPage))
	mux.HandleFunc("POST /account/password", s.wrapAuthedPost(s.handleAccountPasswordUpdate))

	// 项目管理
	mux.HandleFunc("GET /projects", s.wrapAuthed(s.handleProjectsPage))
	mux.HandleFunc("GET /projects/new", s.wrapAdmin(s.handleProjectNew))
	mux.HandleFunc("POST /projects", s.wrapAdminPost(s.handleProjectCreate))
	mux.HandleFunc("POST /projects/groups/rename", s.wrapAdminPost(s.handleProjectGroupRename))
	mux.HandleFunc("POST /projects/import", s.wrapAdminPostMultipart(s.handleProjectImport))
	mux.HandleFunc("GET /projects/{id}", s.wrapAuthed(s.handleDashboard))
	mux.HandleFunc("GET /projects/{id}/edit", s.wrapAdmin(s.handleProjectEdit))
	mux.HandleFunc("POST /projects/{id}", s.wrapAdminPost(s.handleProjectUpdate))
	mux.HandleFunc("POST /projects/{id}/clone", s.wrapAdminPost(s.handleProjectClone))
	mux.HandleFunc("POST /projects/{id}/delete", s.wrapAdminPost(s.handleProjectDelete))
	mux.HandleFunc("POST /projects/{id}/export", s.wrapAdminPost(s.handleProjectExport))

	// 项目下的服务器配置
	mux.HandleFunc("GET /projects/{id}/servers/new", s.wrapAuthed(s.handleServerNew))
	mux.HandleFunc("POST /projects/{id}/servers", s.wrapAuthedPost(s.handleServerCreate))
	mux.HandleFunc("GET /projects/{id}/servers/{serverID}/edit", s.wrapAuthed(s.handleServerEdit))
	mux.HandleFunc("POST /projects/{id}/servers/{serverID}", s.wrapAuthedPost(s.handleServerUpdate))
	mux.HandleFunc("POST /projects/{id}/groups/rename", s.wrapAuthedPost(s.handleServerGroupRename))
	mux.HandleFunc("POST /projects/{id}/servers/export", s.wrapAdminPost(s.handleServerExport))
	mux.HandleFunc("POST /projects/{id}/servers/{serverID}/clone", s.wrapAuthedPost(s.handleServerClone))
	mux.HandleFunc("POST /projects/{id}/servers/{serverID}/delete", s.wrapAuthedPost(s.handleServerDelete))
	mux.HandleFunc("POST /projects/{id}/servers/{serverID}/reset-hostkey", s.wrapAuthedPost(s.handleServerResetHostKey))
	mux.HandleFunc("GET /projects/{id}/servers/{serverID}/accounts/new", s.wrapAuthed(s.handleServerAccountNew))
	mux.HandleFunc("POST /projects/{id}/servers/{serverID}/accounts", s.wrapAuthedPost(s.handleServerAccountCreate))
	mux.HandleFunc("GET /projects/{id}/servers/{serverID}/accounts/{accountID}/edit", s.wrapAuthed(s.handleServerAccountEdit))
	mux.HandleFunc("POST /projects/{id}/servers/{serverID}/accounts/{accountID}", s.wrapAuthedPost(s.handleServerAccountUpdate))
	mux.HandleFunc("POST /projects/{id}/servers/{serverID}/accounts/{accountID}/delete", s.wrapAuthedPost(s.handleServerAccountDelete))
	mux.HandleFunc("GET /projects/{id}/servers/{serverID}/terminal", s.wrapAuthed(s.handleTerminalPage))
	mux.HandleFunc("GET /projects/{id}/terminals", s.wrapAuthed(s.handleTerminalsPage))
	mux.HandleFunc("GET /ws/terminal", s.handleTerminalWS)
	// 轻量会话续期接口，终端页面在用户输入时节流调用。
	mux.HandleFunc("GET /api/session/touch", s.handleSessionTouch)

	// 终端文件传输接口（使用当前终端会话的 SSH/SFTP 连接）
	mux.HandleFunc("GET /api/projects/{id}/metrics", s.handleProjectMetrics)
	mux.HandleFunc("GET /api/projects/{id}/servers/{serverID}/files/cwd", s.handleFileCwd)
	mux.HandleFunc("GET /api/projects/{id}/servers/{serverID}/files/list", s.handleFileList)
	mux.HandleFunc("GET /api/projects/{id}/servers/{serverID}/files/stat", s.handleFileStat)
	mux.HandleFunc("GET /api/projects/{id}/servers/{serverID}/files/download", s.handleFileDownload)
	mux.HandleFunc("POST /api/projects/{id}/servers/{serverID}/files/upload", s.handleFileUpload)

	mux.HandleFunc("GET /users", s.wrapAdmin(s.handleUsersPage))
	mux.HandleFunc("POST /users", s.wrapAdminPost(s.handleUserCreate))
	mux.HandleFunc("GET /users/{id}", s.wrapAdmin(s.handleUserPage))
	mux.HandleFunc("POST /users/{id}/password", s.wrapAdminPost(s.handleUserResetPassword))
	mux.HandleFunc("POST /users/{id}/role", s.wrapAdminPost(s.handleUserRole))
	mux.HandleFunc("POST /users/{id}/delete", s.wrapAdminPost(s.handleUserDelete))

	// 未匹配的路径返回中文 404 页面
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.renderError(w, r, http.StatusNotFound, "页面不存在", "您访问的页面不存在或已被移除。")
	})
	return mux
}

// authedHandler 是已登录请求的处理函数签名。
type authedHandler func(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User)

// wrapAuthed 校验登录状态后执行处理函数。
func (s *Server) wrapAuthed(h authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, user := s.authenticate(w, r)
		if sess == nil || user == nil {
			s.clearSessionCookie(w, r)
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		h(w, r, sess, user)
	}
}

// wrapAuthedPost 在登录校验后继续校验 CSRF 令牌与请求体大小。
func (s *Server) wrapAuthedPost(h authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, user := s.authenticate(w, r)
		if sess == nil || user == nil {
			s.clearSessionCookie(w, r)
			if wantsJSON(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "未登录或会话已过期，请刷新页面重新登录。"})
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if !s.parsePostForm(w, r) {
			if wantsJSON(r) {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "表单数据无法解析或内容过大，请返回重试。"})
				return
			}
			s.renderError(w, r, http.StatusBadRequest, "请求无效", "表单数据无法解析或内容过大，请返回重试。")
			return
		}
		if !verifyToken(r.PostFormValue("_csrf"), sess.CSRF) {
			if wantsJSON(r) {
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "表单校验失败，请刷新页面后重试。"})
				return
			}
			s.renderError(w, r, http.StatusForbidden, "请求已失效", "表单校验失败，请刷新页面后重试。")
			return
		}
		h(w, r, sess, user)
	}
}

// wrapAdmin 仅允许管理员访问。
func (s *Server) wrapAdmin(h authedHandler) http.HandlerFunc {
	return s.wrapAuthed(func(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
		if !user.IsAdmin() {
			s.renderError(w, r, http.StatusForbidden, "无权访问", "该功能仅项目管理员可以使用。")
			return
		}
		h(w, r, sess, user)
	})
}

// wrapAdminPost 仅允许管理员提交表单。
func (s *Server) wrapAdminPost(h authedHandler) http.HandlerFunc {
	return s.wrapAuthedPost(func(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
		if !user.IsAdmin() {
			s.renderError(w, r, http.StatusForbidden, "无权操作", "该操作仅项目管理员可以执行。")
			return
		}
		h(w, r, sess, user)
	})
}

// wrapAdminPostMultipart 仅允许管理员提交 multipart 表单，并按导入类型限制请求体大小。
// 项目迁移包沿用配置中的大小限制；服务器清单 CSV 限制为 serverCSVMaxBytes，且整个请求留在内存中解析，避免明文凭据落到临时文件。
func (s *Server) wrapAdminPostMultipart(h authedHandler) http.HandlerFunc {
	return s.wrapAdmin(func(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
		var maxBodyBytes int64
		var maxMemoryBytes int64
		var overflowMessage string
		if r.URL.Query().Get("import_type") == "servers" {
			maxBodyBytes = serverCSVMaxBytes + projectImportMultipartOverhead
			maxMemoryBytes = maxBodyBytes
			overflowMessage = fmt.Sprintf("CSV 文件不能超过 %d MiB。", serverCSVMaxBytes>>20)
		} else {
			maxMB, maxPackageBytes := s.projectExchangeLimit()
			maxBodyBytes = maxPackageBytes + projectImportMultipartOverhead
			maxMemoryBytes = maxBodyBytes
			if maxMemoryBytes > projectImportMaxMemoryBytes {
				maxMemoryBytes = projectImportMaxMemoryBytes
			}
			overflowMessage = fmt.Sprintf("上传的项目迁移包超过 %d MiB 的大小限制。", maxMB)
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		if err := r.ParseMultipartForm(maxMemoryBytes); err != nil {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				s.renderError(w, r, http.StatusRequestEntityTooLarge, "文件过大", overflowMessage)
				return
			}
			s.renderError(w, r, http.StatusBadRequest, "请求无效", "上传内容无法解析，请检查文件后重试。")
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		csrfToken := ""
		if r.MultipartForm != nil {
			if values := r.MultipartForm.Value["_csrf"]; len(values) > 0 {
				csrfToken = values[0]
			}
		}
		if !verifyToken(csrfToken, sess.CSRF) {
			s.renderError(w, r, http.StatusForbidden, "请求已失效", "表单校验失败，请刷新页面后重试。")
			return
		}
		h(w, r, sess, user)
	})
}

// authenticate 根据 Cookie 查找会话与对应的用户。
// 认证成功后执行滑动续期：顺延服务端会话有效期，并刷新浏览器 Cookie 的 MaxAge，
// 使会话在持续使用时不会被固定时长过期，仅在实际空闲超过 sessionTTL 后失效。
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (*auth.Session, *config.User) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil, nil
	}
	sess, ok := s.sessions.Get(cookie.Value)
	if !ok {
		return nil, nil
	}
	user := s.store.UserByID(sess.UserID)
	if user == nil {
		s.sessions.Revoke(sess.ID)
		return nil, nil
	}
	s.sessions.Touch(sess.ID)
	if !hasSessionCookieHeader(w) {
		s.setSessionCookie(w, r, sess.ID)
	}
	return sess, user
}

// handleSessionTouch 处理终端页面的轻量会话续期请求，不在 wrapAuthed 内，直接返回 JSON。
// 终端页面在用户输入时节流调用，用于刷新浏览器 Cookie 的 MaxAge 和服务端会话有效期。
func (s *Server) handleSessionTouch(w http.ResponseWriter, r *http.Request) {
	sess, user := s.authenticate(w, r)
	if sess == nil || user == nil {
		writeJSONError(w, http.StatusUnauthorized, "未登录或会话已过期，请重新登录。", "unauthorized")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// wantsJSON 判断请求是否期望 JSON 响应。
func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

// writeJSON 写出 JSON 响应。
func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		log.Printf("写入 JSON 响应失败：%v", err)
	}
}

// parsePostForm 限制请求体大小并解析表单。
func (s *Server) parsePostForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		return false
	}
	return true
}

// verifyToken 使用常量时间比较校验令牌。
func verifyToken(got, want string) bool {
	if got == "" || want == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// guestCSRF 获取或签发未登录页面的 CSRF Cookie。
func (s *Server) guestCSRF(w http.ResponseWriter, r *http.Request) string {
	if cookie, err := r.Cookie(csrfCookieName); err == nil && len(cookie.Value) >= 24 {
		return cookie.Value
	}
	token, err := auth.RandomToken(32)
	if err != nil {
		log.Printf("生成 CSRF 令牌失败：%v", err)
		return ""
	}
	http.SetCookie(w, &http.Cookie{
		Name:     csrfCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isHTTPS(r),
	})
	return token
}

// verifyGuestCSRF 校验未登录页面的双提交 CSRF 令牌。
func (s *Server) verifyGuestCSRF(r *http.Request) bool {
	cookie, err := r.Cookie(csrfCookieName)
	if err != nil {
		return false
	}
	return verifyToken(r.PostFormValue("_csrf"), cookie.Value)
}

// hasSessionCookieHeader 判断响应头中是否已写入会话 Cookie，避免同一请求重复设置。
func hasSessionCookieHeader(w http.ResponseWriter) bool {
	prefix := sessionCookieName + "="
	for _, value := range w.Header().Values("Set-Cookie") {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}

// setSessionCookie 写入登录会话 Cookie。
func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, sessionID string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sessionID,
		Path:     "/",
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isHTTPS(r),
	})
}

// clearSessionCookie 清除登录会话 Cookie。
func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isHTTPS(r),
	})
}

// startSession 创建会话并写入 Cookie。
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, userID string) error {
	session, err := s.sessions.Create(userID)
	if err != nil {
		return err
	}
	s.setSessionCookie(w, r, session.ID)
	return nil
}

// newPageData 构造页面公共数据。
func (s *Server) newPageData(r *http.Request, sess *auth.Session, user *config.User) pageData {
	data := pageData{
		User:  user,
		Flash: truncate(strings.TrimSpace(r.URL.Query().Get("msg")), 200),
	}
	if sess != nil {
		data.CSRF = sess.CSRF
	}
	return data
}

// renderPage 渲染指定模板页面。
func (s *Server) renderPage(w http.ResponseWriter, name, layout string, data pageData, status int) {
	tmpl, ok := s.templates[name]
	if !ok {
		log.Printf("模板不存在：%s", name)
		http.Error(w, "页面渲染失败", http.StatusInternalServerError)
		return
	}
	if layout == "" {
		layout = "layout"
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, layout, data); err != nil {
		log.Printf("渲染模板 %s 失败：%v", name, err)
		http.Error(w, "页面渲染失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// renderError 渲染中文错误页面。
func (s *Server) renderError(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	sess, user := s.authenticate(w, r)
	data := s.newPageData(r, sess, user)
	data.Title = title
	data.Code = status
	data.Error = message
	if data.CSRF == "" {
		data.CSRF = s.guestCSRF(w, r)
	}
	s.renderPage(w, "error", "auth_layout", data, status)
}

// computeAssetVersion 根据全部内嵌静态文件内容计算版本摘要，用于静态资源 URL 的缓存破坏参数。
func computeAssetVersion(root fs.FS) (string, error) {
	hasher := sha256.New()
	err := fs.WalkDir(root, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		_, _ = hasher.Write([]byte(name))
		_, _ = hasher.Write([]byte{0})
		_, _ = hasher.Write(data)
		_, _ = hasher.Write([]byte{0})
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil))[:12], nil
}

// parseTemplates 解析各页面的模板集合。
func parseTemplates(assetVersion string) (map[string]*template.Template, error) {
	pages := map[string][]string{
		"login":               {"auth_layout.html", "brand.html", "login.html"},
		"setup":               {"auth_layout.html", "brand.html", "setup.html"},
		"error":               {"auth_layout.html", "brand.html", "error.html"},
		"index":               {"layout.html", "brand.html", "index.html"},
		"projects":            {"layout.html", "brand.html", "projects.html"},
		"project_form":        {"layout.html", "brand.html", "project_form.html"},
		"server_form":         {"layout.html", "brand.html", "server_account_rows.html", "server_form.html"},
		"server_account_form": {"layout.html", "brand.html", "server_account_form.html"},
		"server_account_rows": {"server_account_rows.html"},
		"users":               {"layout.html", "brand.html", "users.html"},
		"user_detail":         {"layout.html", "brand.html", "user_detail.html"},
		"account_password":    {"layout.html", "brand.html", "account_password.html"},
		"terminal":            {"terminal.html"},
	}
	funcs := template.FuncMap{
		"formatTime": func(t time.Time) string {
			if t.IsZero() {
				return "-"
			}
			return t.In(time.Local).Format("2006-01-02 15:04")
		},
		"initial": func(name string) string {
			for _, r := range name {
				return strings.ToUpper(string(r))
			}
			return "?"
		},
		// asset 为静态资源 URL 追加内容版本参数，界面更新后浏览器会立即获取新文件。
		"asset": func(staticPath string) string {
			return staticPath + "?v=" + assetVersion
		},
	}
	result := make(map[string]*template.Template, len(pages))
	for name, files := range pages {
		paths := make([]string, len(files))
		for i, file := range files {
			paths[i] = "templates/" + file
		}
		tmpl, err := template.New(name).Funcs(funcs).ParseFS(templateFiles, paths...)
		if err != nil {
			return nil, fmt.Errorf("解析模板 %s 失败：%w", name, err)
		}
		result[name] = tmpl
	}
	return result, nil
}

// truncate 按字符数截断文本。
func truncate(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + "…"
}

// sanitizeLogField 将日志字段中的控制字符替换为可见转义形式，
// 防止命令、远程路径等用户可控内容伪造日志行或注入终端控制序列。
func sanitizeLogField(s string) string {
	if s == "" {
		return s
	}
	clean := true
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case unicode.IsControl(r):
			fmt.Fprintf(&b, "\\u%04x", r)
		case r == '\u2028':
			b.WriteString("\\u2028")
		case r == '\u2029':
			b.WriteString("\\u2029")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// hostKeyLock 返回用于串行化指定项目下服务器首次信任（TOFU）决策的锁。
func (s *Server) hostKeyLock(projectID, serverID string) *sync.Mutex {
	key := projectID + "\x00" + serverID
	s.hostKeyMu.Lock()
	defer s.hostKeyMu.Unlock()
	if s.hostKeyLocks == nil {
		s.hostKeyLocks = make(map[string]*sync.Mutex)
	}
	lock, ok := s.hostKeyLocks[key]
	if !ok {
		lock = &sync.Mutex{}
		s.hostKeyLocks[key] = lock
	}
	return lock
}

// parseTrustedProxies 将配置中的可信代理 IP 或 CIDR 字符串解析为前缀列表。
func parseTrustedProxies(entries []string) ([]netip.Prefix, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(entry); err == nil {
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("无效的 IP 或 CIDR：%s", entry)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}

// isTrustedProxy 判断给定 IP 是否位于已配置的可信反向代理范围内。
func (s *Server) isTrustedProxy(addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, prefix := range s.currentTrustedProxies() {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// directRemoteAddr 解析直连地址（去除端口并归一化 IPv4 映射地址）。
func directRemoteAddr(r *http.Request) (netip.Addr, bool) {
	remoteHost := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		remoteHost = host
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(remoteHost))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// clientIP 解析请求来源 IP：仅当直连地址命中可信代理配置时，才解析转发请求头。
func (s *Server) clientIP(r *http.Request) string {
	remoteAddr, ok := directRemoteAddr(r)
	if !ok {
		remoteHost := r.RemoteAddr
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			remoteHost = host
		}
		return strings.TrimSpace(remoteHost)
	}
	if !s.isTrustedProxy(remoteAddr) {
		return remoteAddr.String()
	}

	// 从右向左检查 X-Forwarded-For，取第一个不在可信代理列表里的合法地址，防止客户端伪造左侧值。
	xff := r.Header.Get("X-Forwarded-For")
	if xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			candidate, parseErr := netip.ParseAddr(strings.TrimSpace(parts[i]))
			if parseErr != nil {
				continue
			}
			candidate = candidate.Unmap()
			if !s.isTrustedProxy(candidate) {
				return candidate.String()
			}
		}
	}

	if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" {
		if candidate, parseErr := netip.ParseAddr(realIP); parseErr == nil {
			return candidate.Unmap().String()
		}
	}
	return remoteAddr.String()
}

// retryAfterSeconds 将剩余锁定时长转换为向上取整的秒数字符串，用于 Retry-After 响应头。
func retryAfterSeconds(wait time.Duration) string {
	seconds := int((wait + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	return strconv.Itoa(seconds)
}

// formatRetryDuration 将剩余锁定时长格式化为中文提示文本。
func formatRetryDuration(wait time.Duration) string {
	seconds := int((wait + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	minutes := seconds / 60
	remain := seconds % 60
	if minutes > 0 && remain > 0 {
		return fmt.Sprintf("%d 分 %d 秒", minutes, remain)
	}
	if minutes > 0 {
		return fmt.Sprintf("%d 分钟", minutes)
	}
	return fmt.Sprintf("%d 秒", remain)
}

// isHTTPS 判断当前请求是否来自 HTTPS（兼容反向代理）。
// 仅当直连地址命中可信代理时才信任 X-Forwarded-Proto，避免客户端伪造请求头影响 Cookie 的 Secure 标记。
func (s *Server) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	addr, ok := directRemoteAddr(r)
	if !ok || !s.isTrustedProxy(addr) {
		return false
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// contentSecurityPolicy 生成页面安全策略，仅允许连接当前主机同源的 WebSocket。
// CSP 的 'self' 只匹配 http(s) 同源，不覆盖 ws/wss，因此需要显式列出当前主机的 WebSocket 来源；
// HTTPS 页面仅允许 wss，非 HTTPS 页面保留 ws/wss 以兼容未正确配置可信代理的反向代理部署。
func (s *Server) contentSecurityPolicy(host string, https bool) string {
	connectSrc := "'self'"
	if isValidCSPHost(host) {
		if https {
			connectSrc = "'self' wss://" + host
		} else {
			connectSrc = "'self' ws://" + host + " wss://" + host
		}
	}
	return "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src " +
		connectSrc + "; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
}

// isValidCSPHost 校验 Host 是否只包含合法的主机与端口字符，
// 拒绝通配符与分隔符，避免把不安全内容或通配来源拼入 CSP。
func isValidCSPHost(host string) bool {
	if host == "" || len(host) > 255 {
		return false
	}
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			continue
		case r == '.' || r == '-' || r == '_' || r == ':' || r == '[' || r == ']' || r == '%':
			continue
		default:
			return false
		}
	}
	return true
}

// securityHeaders 为所有响应添加安全响应头。
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", s.contentSecurityPolicy(r.Host, s.isHTTPS(r)))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// noStoreDynamic 禁止浏览器缓存全部动态页面、跳转与接口响应，确保每次进入页面都获取最新界面。
// 静态资源由 cacheStatic 单独控制缓存策略。
func noStoreDynamic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
			w.Header().Set("Pragma", "no-cache")
			w.Header().Set("Expires", "0")
		}
		next.ServeHTTP(w, r)
	})
}

// cacheStatic 为静态资源添加缓存头：
// 带当前版本参数的资源可长期缓存；未带版本或版本不匹配时禁止缓存，避免旧页面读到缓存内容。
func cacheStatic(next http.Handler, assetVersion string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") == assetVersion {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
			w.Header().Set("Pragma", "no-cache")
			w.Header().Set("Expires", "0")
		}
		next.ServeHTTP(w, r)
	})
}

// statusWriter 记录响应状态码，并透传 Hijacker 等接口。
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(data)
}

// Hijack 支持 WebSocket 升级。
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("底层连接不支持劫持")
	}
	return hijacker.Hijack()
}

// Flush 透传刷新接口。
func (w *statusWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Unwrap 让 http.ResponseController 能访问底层 ResponseWriter。
func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// requestUsername 获取当前请求对应的登录用户名，未登录或会话失效时返回“未登录”。
// 该方法只读取会话，不清理过期会话，避免在日志记录阶段产生副作用。
func (s *Server) requestUsername(r *http.Request) string {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return "未登录"
	}
	sess, ok := s.sessions.Get(cookie.Value)
	if !ok {
		return "未登录"
	}
	user := s.store.UserByID(sess.UserID)
	if user == nil {
		return "未登录"
	}
	return user.Username
}

// requestLogUsernameKey 是请求日志用户名载体的上下文键类型。
type requestLogUsernameKey struct{}

// requestLogUsernameHolder 保存处理函数为当前请求写入的日志用户名。
type requestLogUsernameHolder struct {
	username string
}

// setRequestLogUsername 为当前请求记录日志用户名，供文件接口等不走 Cookie 鉴权的处理函数使用。
func setRequestLogUsername(r *http.Request, username string) {
	holder, ok := r.Context().Value(requestLogUsernameKey{}).(*requestLogUsernameHolder)
	if !ok || holder == nil {
		return
	}
	holder.username = username
}

// logRequests 记录访问日志，并在每条日志中标注发起请求的用户。
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}
		fallbackUsername := s.requestUsername(r)
		holder := &requestLogUsernameHolder{}
		r = r.WithContext(context.WithValue(r.Context(), requestLogUsernameKey{}, holder))
		start := time.Now()
		recorder := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}
		username := holder.username
		if username == "" {
			username = fallbackUsername
		}
		log.Printf("用户 %s 请求 %s %s %d %s", username, r.Method, sanitizeLogField(r.URL.Path), status, time.Since(start).Round(time.Millisecond))
	})
}

// parsePort 解析端口输入，留空时使用默认端口 22。
func parsePort(value string) (int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 22, nil
	}
	port, err := strconv.Atoi(value)
	if err != nil {
		return 0, errors.New("端口号必须是数字")
	}
	if port < 1 || port > 65535 {
		return 0, errors.New("端口号必须在 1 到 65535 之间")
	}
	return port, nil
}
