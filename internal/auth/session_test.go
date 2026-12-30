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
