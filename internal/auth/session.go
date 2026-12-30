package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

// Session 表示一次登录会话。
type Session struct {
	ID        string
	UserID    string
	CSRF      string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// sessionRevocationRetention 是显式撤销标记的保留时长。
// 终端在 WebSocket 握手后可能需要较长时间完成 SSH 建连，保留一小时足以覆盖建连窗口，
// 同时让标记能在清理时及时回收，避免长期堆积。
const sessionRevocationRetention = time.Hour

// Manager 在内存中保存登录会话。
// 会话不落盘，服务重启后需要重新登录，避免长期凭证残留。
type Manager struct {
	mu       sync.Mutex
	sessions map[string]*Session
	// revokedSessions 与 revokedUsers 记录显式撤销（非空闲过期）的标记。
	// revokedSessions 保存过期时间，revokedUsers 保存撤销时间。
	// 用于覆盖终端握手后、注册前的建连窗口，防止已撤销会话新注册的终端漏关。
	revokedSessions map[string]time.Time
	revokedUsers    map[string]time.Time
	ttl             time.Duration
	now             func() time.Time
	// onRevokeSession 与 onRevokeUser 是显式撤销会话时的回调，必须在释放内部锁后调用。
	onRevokeSession func(sessionID string)
	onRevokeUser    func(userID string)
}

// NewManager 创建会话管理器，ttl 为会话有效期。
func NewManager(ttl time.Duration) *Manager {
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	return &Manager{
		sessions:        make(map[string]*Session),
		revokedSessions: make(map[string]time.Time),
		revokedUsers:    make(map[string]time.Time),
		ttl:             ttl,
		now:             time.Now,
	}
}

// Create 为用户创建新会话。
func (m *Manager) Create(userID string) (*Session, error) {
	id, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	csrf, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	now := m.now().UTC()
	session := &Session{
		ID:        id,
		UserID:    userID,
		CSRF:      csrf,
		CreatedAt: now,
		ExpiresAt: now.Add(m.ttl),
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanupLocked(now)
	m.sessions[id] = session
	return session, nil
}

// Get 按 ID 获取有效会话。
func (m *Manager) Get(id string) (*Session, bool) {
	if id == "" {
		return nil, false
	}
	now := m.now().UTC()

	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[id]
	if !ok {
		return nil, false
	}
	if now.After(session.ExpiresAt) {
		delete(m.sessions, id)
		return nil, false
	}
	copied := *session
	return &copied, true
}

// Touch 若会话仍然有效，则将其过期时间顺延一个 ttl，实现滑动过期。
// 返回 false 表示会话不存在或已过期（过期会话不会被复活）。
func (m *Manager) Touch(id string) bool {
	if id == "" {
		return false
	}
	now := m.now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[id]
	if !ok || now.After(session.ExpiresAt) {
		return false
	}
	session.ExpiresAt = now.Add(m.ttl)
	return true
}

// Destroy 静默删除指定会话记录，不触发撤销回调。
// 用于登录时清理浏览器残留的旧会话，避免误关该会话仍存活的终端。
func (m *Manager) Destroy(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, id)
}

// SetRevokeCallbacks 注册显式撤销会话时的回调。
// onSession 在调用 Revoke 时触发，即使会话记录已不存在也会触发；
// onUser 在调用 RevokeByUser 时触发，无论该用户是否有会话记录。
// 回调均在释放 Manager 内部锁后执行，参数为空时不会调用对应回调。
func (m *Manager) SetRevokeCallbacks(onSession func(sessionID string), onUser func(userID string)) {
	m.mu.Lock()
	m.onRevokeSession = onSession
	m.onRevokeUser = onUser
	m.mu.Unlock()
}

// Revoke 显式撤销指定会话并通知撤销回调。
// 即使会话记录已不存在（例如空闲过期后已被清理）也会通知回调，以便关闭仍按该会话建立的终端。
// 同时记录带过期时间的撤销标记，供终端注册时检查建连期间发生的撤销。
func (m *Manager) Revoke(id string) {
	now := m.now().UTC()
	m.mu.Lock()
	m.cleanupLocked(now)
	delete(m.sessions, id)
	if id != "" {
		m.revokedSessions[id] = now.Add(sessionRevocationRetention)
	}
	onSession := m.onRevokeSession
	m.mu.Unlock()
	if id != "" && onSession != nil {
		onSession(id)
	}
}

// RevokeByUser 显式撤销某个用户的全部会话并通知按用户撤销的回调。
// 无论该用户是否存在会话记录都会通知回调，用于修改密码、重置密码或删除用户后强制下线并关闭终端。
// 同时记录用户撤销时间，供终端注册时判断登录会话是否早于撤销。
func (m *Manager) RevokeByUser(userID string) {
	now := m.now().UTC()
	m.mu.Lock()
	m.cleanupLocked(now)
	for id, session := range m.sessions {
		if session.UserID == userID {
			delete(m.sessions, id)
		}
	}
	if userID != "" {
		m.revokedUsers[userID] = now
	}
	onUser := m.onRevokeUser
	m.mu.Unlock()
	if userID != "" && onUser != nil {
		onUser(userID)
	}
}

// IsSessionRevoked 返回指定登录会话是否处于显式撤销标记的有效期内。
func (m *Manager) IsSessionRevoked(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	now := m.now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	expiresAt, ok := m.revokedSessions[sessionID]
	if !ok {
		return false
	}
	return !now.After(expiresAt)
}

// IsUserRevokedForSession 返回指定用户在指定登录会话创建之后是否发生过显式撤销。
// 存在未过期的用户撤销标记且撤销时间不早于 sessionCreatedAt 时返回 true。
// sessionCreatedAt 为零值时无法判断创建时间，按已撤销处理。
func (m *Manager) IsUserRevokedForSession(userID string, sessionCreatedAt time.Time) bool {
	if userID == "" {
		return false
	}
	now := m.now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	revokedAt, ok := m.revokedUsers[userID]
	if !ok {
		return false
	}
	if now.After(revokedAt.Add(sessionRevocationRetention)) {
		return false
	}
	if sessionCreatedAt.IsZero() {
		return true
	}
	return !sessionCreatedAt.After(revokedAt)
}

// IsUserRevoked 返回指定用户是否处于显式撤销标记的有效期内。
// Deprecated: 仅保留用于过渡，调用方应使用 IsUserRevokedForSession。
func (m *Manager) IsUserRevoked(userID string) bool {
	return m.IsUserRevokedForSession(userID, time.Time{})
}

// Cleanup 清理过期会话。
func (m *Manager) Cleanup() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanupLocked(m.now().UTC())
}

// StartCleanup 启动后台定时清理过期会话的协程，返回停止函数。
// 当传入的 ctx 取消或调用停止函数后，清理协程会安全退出。
func (m *Manager) StartCleanup(ctx context.Context, interval time.Duration) func() {
	if interval <= 0 {
		interval = 10 * time.Minute
	}
	cleanupCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-cleanupCtx.Done():
				return
			case <-ticker.C:
				m.Cleanup()
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// cleanupLocked 清理过期会话与过期撤销标记，调用方必须持有锁。
// 用户撤销标记按撤销时间计算保留期。
// 清理只删除记录，不触发撤销回调，也不写入撤销标记。
func (m *Manager) cleanupLocked(now time.Time) {
	for id, session := range m.sessions {
		if now.After(session.ExpiresAt) {
			delete(m.sessions, id)
		}
	}
	for id, expiresAt := range m.revokedSessions {
		if now.After(expiresAt) {
			delete(m.revokedSessions, id)
		}
	}
	for userID, revokedAt := range m.revokedUsers {
		if now.After(revokedAt.Add(sessionRevocationRetention)) {
			delete(m.revokedUsers, userID)
		}
	}
}

// RandomToken 生成 URL 安全的随机令牌，供 CSRF 等场景使用。
func RandomToken(size int) (string, error) {
	return randomToken(size)
}

// randomToken 生成 URL 安全的随机令牌。
func randomToken(size int) (string, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
