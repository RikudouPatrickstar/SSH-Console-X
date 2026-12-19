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

func TestDestroyByUser(t *testing.T) {
	manager := NewManager(time.Hour)
	first, _ := manager.Create("user-1")
	second, _ := manager.Create("user-1")
	other, _ := manager.Create("user-2")

	manager.DestroyByUser("user-1")
	if _, ok := manager.Get(first.ID); ok {
		t.Fatal("用户会话应被清理")
	}
	if _, ok := manager.Get(second.ID); ok {
		t.Fatal("用户会话应被清理")
	}
	if _, ok := manager.Get(other.ID); !ok {
		t.Fatal("其他用户会话不应受影响")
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
