package auth

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestSessionLifecycle(t *testing.T) {
	manager := NewManager(time.Hour)
	session, err := manager.Create("user-1")
	if err != nil {
		t.Fatalf("创建会话失败：%v", err)
	}
	if session.ID == "" || session.CSRF == "" {
		t.Fatal("会话令牌不应为空")
	}

	got, ok := manager.Get(session.ID)
	if !ok || got.UserID != "user-1" {
		t.Fatalf("读取会话失败：%+v", got)
	}

	manager.Destroy(session.ID)
	if _, ok := manager.Get(session.ID); ok {
		t.Fatal("销毁后会话不应存在")
	}
}

func TestSessionExpiry(t *testing.T) {
	manager := NewManager(time.Minute)
	current := time.Now()
	manager.now = func() time.Time { return current }

	session, _ := manager.Create("user-1")
	current = current.Add(2 * time.Minute)
	if _, ok := manager.Get(session.ID); ok {
		t.Fatal("过期会话不应有效")
	}
}

func TestSessionTouchSlidingExpiry(t *testing.T) {
	manager := NewManager(time.Minute)
	current := time.Now().UTC()
	manager.now = func() time.Time { return current }

	session, _ := manager.Create("user-1")

	// 30 秒后仍有效，续期成功。
	current = current.Add(30 * time.Second)
	if !manager.Touch(session.ID) {
		t.Fatal("有效会话应能续期")
	}
	// 距续期又过去 30 秒（距创建 60 秒），仍应在有效期内。
	current = current.Add(30 * time.Second)
	if _, ok := manager.Get(session.ID); !ok {
		t.Fatal("续期后的会话在 ttl 内不应过期")
	}
	// 距续期空闲超过 ttl 后应过期。
	current = current.Add(31 * time.Second)
	if _, ok := manager.Get(session.ID); ok {
		t.Fatal("续期后空闲超过 ttl 应过期")
	}
}

func TestSessionTouchExpiredNotRevived(t *testing.T) {
	manager := NewManager(time.Minute)
	current := time.Now().UTC()
	manager.now = func() time.Time { return current }

	session, _ := manager.Create("user-1")
	current = current.Add(2 * time.Minute)
	if manager.Touch(session.ID) {
		t.Fatal("已过期会话不应被续期复活")
	}
	if _, ok := manager.Get(session.ID); ok {
		t.Fatal("过期会话不应有效")
	}
}

func TestSessionTouchUnknownID(t *testing.T) {
	manager := NewManager(time.Minute)
	if manager.Touch("nonexistent") {
		t.Fatal("不存在的会话不应续期成功")
	}
}

func TestRevoke(t *testing.T) {
	manager := NewManager(time.Hour)
	var revoked []string
	manager.SetRevokeCallbacks(func(sessionID string) {
		revoked = append(revoked, sessionID)
		// 回调在释放内部锁后执行，回调内可安全访问 Manager。
		manager.Get(sessionID)
	}, nil)

	session, _ := manager.Create("user-1")
	other, _ := manager.Create("user-1")

	manager.Revoke(session.ID)
	if _, ok := manager.Get(session.ID); ok {
		t.Fatal("被撤销的会话应被删除")
	}
	if len(revoked) != 1 || revoked[0] != session.ID {
		t.Fatalf("Revoke 应触发一次会话撤销回调，实际：%v", revoked)
	}
	if _, ok := manager.Get(other.ID); !ok {
		t.Fatal("其他会话不应受影响")
	}

	// 会话记录已不存在时仍应通知回调，用于关闭按该会话建立的终端。
	manager.Revoke(session.ID)
	if len(revoked) != 2 || revoked[1] != session.ID {
		t.Fatalf("会话不存在时 Revoke 仍应通知回调，实际：%v", revoked)
	}
}

func TestRevokeByUser(t *testing.T) {
	manager := NewManager(time.Hour)
	var revokedUsers []string
	manager.SetRevokeCallbacks(nil, func(userID string) {
		revokedUsers = append(revokedUsers, userID)
		// 回调在释放内部锁后执行，回调内可安全访问 Manager。
		manager.Get("any")
	})

	first, _ := manager.Create("user-1")
	second, _ := manager.Create("user-1")
	other, _ := manager.Create("user-2")

	manager.RevokeByUser("user-1")
	if _, ok := manager.Get(first.ID); ok {
		t.Fatal("用户会话应被清理")
	}
	if _, ok := manager.Get(second.ID); ok {
		t.Fatal("用户会话应被清理")
	}
	if _, ok := manager.Get(other.ID); !ok {
		t.Fatal("其他用户会话不应受影响")
	}
	if len(revokedUsers) != 1 || revokedUsers[0] != "user-1" {
		t.Fatalf("RevokeByUser 应触发一次用户撤销回调，实际：%v", revokedUsers)
	}

	// 用户没有会话记录时仍应通知回调，用于关闭该用户的终端。
	manager.RevokeByUser("user-without-session")
	if len(revokedUsers) != 2 || revokedUsers[1] != "user-without-session" {
		t.Fatalf("无会话记录时 RevokeByUser 仍应通知回调，实际：%v", revokedUsers)
	}
}

func TestRevokeCallbacksIgnoreEmptyArguments(t *testing.T) {
	manager := NewManager(time.Hour)
	sessionCalled := false
	userCalled := false
	manager.SetRevokeCallbacks(func(string) { sessionCalled = true }, func(string) { userCalled = true })

	manager.Revoke("")
	manager.RevokeByUser("")
	if sessionCalled || userCalled {
		t.Fatal("参数为空时不应调用撤销回调")
	}
}

func TestDestroyDoesNotTriggerRevokeCallbacks(t *testing.T) {
	manager := NewManager(time.Hour)
	sessionCalled := false
	userCalled := false
	manager.SetRevokeCallbacks(func(string) { sessionCalled = true }, func(string) { userCalled = true })

	session, _ := manager.Create("user-1")
	manager.Destroy(session.ID)
	if _, ok := manager.Get(session.ID); ok {
		t.Fatal("Destroy 后会话应不存在")
	}
	if sessionCalled || userCalled {
		t.Fatal("Destroy 不应触发撤销回调")
	}
}

func TestExpiryAndCleanupDoNotTriggerRevokeCallbacks(t *testing.T) {
	manager := NewManager(time.Minute)
	current := time.Now().UTC()
	manager.now = func() time.Time { return current }
	sessionCalled := false
	userCalled := false
	manager.SetRevokeCallbacks(func(string) { sessionCalled = true }, func(string) { userCalled = true })

	first, _ := manager.Create("user-1")
	second, _ := manager.Create("user-2")

	// 空闲过期后，Get 只删除记录不触发回调。
	current = current.Add(2 * time.Minute)
	if _, ok := manager.Get(first.ID); ok {
		t.Fatal("过期会话不应有效")
	}
	if sessionCalled || userCalled {
		t.Fatal("过期读取不应触发撤销回调")
	}
	// Touch 对已过期会话返回 false 且不复活，也不触发回调。
	if manager.Touch(second.ID) {
		t.Fatal("已过期会话不应被续期复活")
	}
	if _, ok := manager.Get(second.ID); ok {
		t.Fatal("过期会话不应被复活")
	}
	// Cleanup 批量清理过期会话时不触发回调。
	third, _ := manager.Create("user-3")
	current = current.Add(2 * time.Minute)
	manager.Cleanup()
	if _, ok := manager.Get(third.ID); ok {
		t.Fatal("Cleanup 应清理过期会话")
	}
	if sessionCalled || userCalled {
		t.Fatal("过期清理不应触发撤销回调")
	}
}

func TestRevocationMarkersSetAndEmptyArguments(t *testing.T) {
	manager := NewManager(time.Hour)

	manager.Revoke("")
	manager.RevokeByUser("")
	if manager.IsSessionRevoked("") || manager.IsUserRevokedForSession("", time.Time{}) {
		t.Fatal("空参数不应被视为已撤销")
	}
	if manager.IsSessionRevoked("unknown") || manager.IsUserRevokedForSession("unknown", time.Time{}) {
		t.Fatal("未撤销的会话或用户不应被视为已撤销")
	}

	// 会话记录不存在时 Revoke 也应记录撤销标记。
	manager.Revoke("session-without-record")
	if !manager.IsSessionRevoked("session-without-record") {
		t.Fatal("Revoke 后应记录会话撤销标记")
	}
	if manager.IsSessionRevoked("other-session") {
		t.Fatal("其他会话不应被标记为已撤销")
	}
	// 用户没有会话记录时 RevokeByUser 也应记录撤销标记。
	manager.RevokeByUser("user-without-record")
	if !manager.IsUserRevokedForSession("user-without-record", time.Time{}) {
		t.Fatal("RevokeByUser 后应记录用户撤销标记")
	}
	if manager.IsUserRevokedForSession("other-user", time.Time{}) {
		t.Fatal("其他用户不应被标记为已撤销")
	}

	session, _ := manager.Create("user-1")
	manager.Revoke(session.ID)
	if !manager.IsSessionRevoked(session.ID) {
		t.Fatal("撤销已有会话后应记录会话撤销标记")
	}
	manager.RevokeByUser("user-1")
	if !manager.IsUserRevokedForSession("user-1", time.Time{}) {
		t.Fatal("按用户撤销后应记录用户撤销标记")
	}
}

func TestDestroyAndIdleExpiryDoNotSetRevocationMarkers(t *testing.T) {
	manager := NewManager(time.Minute)
	current := time.Now().UTC()
	manager.now = func() time.Time { return current }

	destroyed, _ := manager.Create("user-1")
	manager.Destroy(destroyed.ID)
	if manager.IsSessionRevoked(destroyed.ID) {
		t.Fatal("Destroy 不应写入会话撤销标记")
	}

	expired, _ := manager.Create("user-2")
	current = current.Add(2 * time.Minute)
	if _, ok := manager.Get(expired.ID); ok {
		t.Fatal("过期会话不应有效")
	}
	if manager.IsSessionRevoked(expired.ID) || manager.IsUserRevokedForSession("user-2", time.Time{}) {
		t.Fatal("空闲过期不应写入撤销标记")
	}

	touched, _ := manager.Create("user-3")
	current = current.Add(2 * time.Minute)
	if manager.Touch(touched.ID) {
		t.Fatal("已过期会话不应被续期复活")
	}
	if manager.IsSessionRevoked(touched.ID) || manager.IsUserRevokedForSession("user-3", time.Time{}) {
		t.Fatal("Touch 遇到过期会话不应写入撤销标记")
	}

	cleaned, _ := manager.Create("user-4")
	current = current.Add(2 * time.Minute)
	manager.Cleanup()
	if _, ok := manager.Get(cleaned.ID); ok {
		t.Fatal("Cleanup 应清理过期会话")
	}
	if manager.IsSessionRevoked(cleaned.ID) || manager.IsUserRevokedForSession("user-4", time.Time{}) {
		t.Fatal("Cleanup 清理过期会话不应写入撤销标记")
	}
}

func TestRevocationMarkersExpireAndCleanup(t *testing.T) {
	manager := NewManager(time.Hour)
	current := time.Now().UTC()
	manager.now = func() time.Time { return current }

	manager.Revoke("session-1")
	manager.RevokeByUser("user-1")
	if !manager.IsSessionRevoked("session-1") || !manager.IsUserRevokedForSession("user-1", time.Time{}) {
		t.Fatal("撤销后标记应立即生效")
	}

	// 保留期内仍应视为已撤销。
	current = current.Add(sessionRevocationRetention - time.Minute)
	if !manager.IsSessionRevoked("session-1") || !manager.IsUserRevokedForSession("user-1", time.Time{}) {
		t.Fatal("保留期内撤销标记应继续生效")
	}

	// 超过保留期后查询应恢复为未撤销，且 Cleanup 能回收标记。
	current = current.Add(2 * time.Minute)
	if manager.IsSessionRevoked("session-1") || manager.IsUserRevokedForSession("user-1", time.Time{}) {
		t.Fatal("超过保留期后撤销标记应视为未撤销")
	}
	manager.Cleanup()
	manager.mu.Lock()
	sessionMarkers := len(manager.revokedSessions)
	userMarkers := len(manager.revokedUsers)
	manager.mu.Unlock()
	if sessionMarkers != 0 || userMarkers != 0 {
		t.Fatalf("Cleanup 应回收过期撤销标记，剩余会话标记 %d，用户标记 %d", sessionMarkers, userMarkers)
	}

	// 新增标记时也应顺带清理过期标记。
	manager.Revoke("session-2")
	manager.mu.Lock()
	_, oldExists := manager.revokedSessions["session-1"]
	_, newExists := manager.revokedSessions["session-2"]
	manager.mu.Unlock()
	if oldExists || !newExists {
		t.Fatalf("新增撤销标记时应清理过期标记，旧标记存在：%v，新标记存在：%v", oldExists, newExists)
	}
}

func TestUserRevocationMarkerDistinguishesSessionCreationTime(t *testing.T) {
	manager := NewManager(time.Hour)
	current := time.Now().UTC()
	manager.now = func() time.Time { return current }

	before, _ := manager.Create("user-1")
	current = current.Add(time.Second)
	revokedAt := current
	manager.RevokeByUser("user-1")

	// 撤销前创建的会话在标记有效期内判为已撤销。
	if !manager.IsUserRevokedForSession("user-1", before.CreatedAt) {
		t.Fatal("撤销前创建的会话应判为已撤销")
	}
	// 创建时间与撤销时间相同按已撤销处理。
	if !manager.IsUserRevokedForSession("user-1", revokedAt) {
		t.Fatal("创建时间等于撤销时间应判为已撤销")
	}
	// 零值创建时间无法判断，保守按已撤销处理。
	if !manager.IsUserRevokedForSession("user-1", time.Time{}) {
		t.Fatal("零值创建时间应按已撤销处理")
	}

	// 撤销后创建的会话不判撤销。
	current = current.Add(time.Second)
	after, _ := manager.Create("user-1")
	if manager.IsUserRevokedForSession("user-1", after.CreatedAt) {
		t.Fatal("撤销后创建的会话不应判为已撤销")
	}

	// 保留期边界内仍生效，过期后不再判撤销。
	current = revokedAt.Add(sessionRevocationRetention)
	if !manager.IsUserRevokedForSession("user-1", before.CreatedAt) {
		t.Fatal("保留期边界内撤销标记应继续生效")
	}
	current = current.Add(time.Nanosecond)
	if manager.IsUserRevokedForSession("user-1", before.CreatedAt) ||
		manager.IsUserRevokedForSession("user-1", time.Time{}) {
		t.Fatal("超过保留期后不应再判为已撤销")
	}
}

func TestConcurrentSessions(t *testing.T) {
	manager := NewManager(time.Hour)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			session, err := manager.Create("user")
			if err != nil {
				t.Errorf("创建会话失败：%v", err)
				return
			}
			manager.Get(session.ID)
			manager.Destroy(session.ID)
		}()
	}
	wg.Wait()
}

func TestStartCleanupRemovesExpiredSessions(t *testing.T) {
	manager := NewManager(20 * time.Millisecond)
	current := time.Now().UTC()
	manager.now = func() time.Time { return current }

	session, err := manager.Create("user-1")
	if err != nil {
		t.Fatalf("创建会话失败：%v", err)
	}
	stop := manager.StartCleanup(context.Background(), 10*time.Millisecond)
	defer stop()

	current = current.Add(time.Minute)
	deadline := time.Now().Add(time.Second)
	for {
		manager.mu.Lock()
		_, exists := manager.sessions[session.ID]
		manager.mu.Unlock()
		if !exists {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("后台定时清理未移除过期会话")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
