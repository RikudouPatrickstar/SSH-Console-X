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

// Manager 在内存中保存登录会话。
// 会话不落盘，服务重启后需要重新登录，避免长期凭证残留。
type Manager struct {
	mu       sync.Mutex
	sessions map[string]*Session
	ttl      time.Duration
	now      func() time.Time
}

// NewManager 创建会话管理器，ttl 为会话有效期。
func NewManager(ttl time.Duration) *Manager {
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	return &Manager{
		sessions: make(map[string]*Session),
		ttl:      ttl,
		now:      time.Now,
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

// Destroy 销毁指定会话。
func (m *Manager) Destroy(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, id)
}

// DestroyByUser 销毁某个用户的全部会话，用于删除用户或重置密码后强制下线。
func (m *Manager) DestroyByUser(userID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, session := range m.sessions {
		if session.UserID == userID {
			delete(m.sessions, id)
		}
	}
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

// cleanupLocked 清理过期会话，调用方必须持有锁。
func (m *Manager) cleanupLocked(now time.Time) {
	for id, session := range m.sessions {
		if now.After(session.ExpiresAt) {
			delete(m.sessions, id)
		}
	}
}

// RandomToken 生成 URL 安全的随机令牌，供 CSRF 等场景使用。
func RandomToken(size int) (string, error) {
	return randomToken(size)
}

// DestroyByUserExcept 销毁某个用户除指定会话外的全部会话。
func (m *Manager) DestroyByUserExcept(userID, exceptID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, session := range m.sessions {
		if session.UserID == userID && id != exceptID {
			delete(m.sessions, id)
		}
	}
}

// randomToken 生成 URL 安全的随机令牌。
func randomToken(size int) (string, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
