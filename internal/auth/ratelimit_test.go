package auth

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestLoginLimiterPairAndIPLimits(t *testing.T) {
	limiter := NewLoginLimiter(LoginLimiterConfig{
		Window:        5 * time.Minute,
		LockDuration:  10 * time.Minute,
		MaxAttempts:   3,
		MaxIPAttempts: 5,
	})
	now := time.Now().UTC()
	limiter.now = func() time.Time { return now }

	// 同一 IP 对同一用户名失败 2 次仍允许，第 3 次触发锁定。
	for i := 0; i < 2; i++ {
		if locked, _ := limiter.RecordFailure("192.0.2.1", "Alice"); locked {
			t.Fatalf("第 %d 次失败不应触发锁定", i+1)
		}
		if ok, _ := limiter.Allow("192.0.2.1", "alice"); !ok {
			t.Fatalf("第 %d 次失败后仍应允许重试", i+1)
		}
	}
	locked, wait := limiter.RecordFailure("192.0.2.1", "alice")
	if !locked || wait != 10*time.Minute {
		t.Fatalf("第 3 次失败应锁定 10 分钟，实际 locked=%v wait=%v", locked, wait)
	}
	if ok, remain := limiter.Allow("192.0.2.1", "ALICE"); ok || remain != 10*time.Minute {
		t.Fatalf("大小写变体应被同一限流键拦截，实际 ok=%v remain=%v", ok, remain)
	}

	// 其他 IP 不受影响，避免单账号全局 DoS。
	if ok, _ := limiter.Allow("192.0.2.2", "alice"); !ok {
		t.Fatal("其他来源 IP 访问同一用户名不应被锁定")
	}

	// 同一 IP 更换用户名仍受 IP 维度总次数限制（已失败 3 次，再失败 2 次触发 IP 锁定）。
	if locked, _ := limiter.RecordFailure("192.0.2.1", "bob"); locked {
		t.Fatal("IP 累计第 4 次失败不应锁定")
	}
	// 成功登录 bob 仅清零 IP+bob 记录，不应清零 IP 总计数。
	limiter.RecordSuccess("192.0.2.1", "bob")
	if locked, _ := limiter.RecordFailure("192.0.2.1", "carol"); !locked {
		t.Fatal("IP 累计第 5 次失败应触发纯 IP 锁定")
	}
	if ok, _ := limiter.Allow("192.0.2.1", "dave"); ok {
		t.Fatal("IP 被锁定后新用户名也应被拦截")
	}

	// 锁定到期后应恢复允许。
	now = now.Add(10*time.Minute + time.Second)
	if ok, _ := limiter.Allow("192.0.2.1", "alice"); !ok {
		t.Fatal("锁定时长到期后应允许重试")
	}
}

func TestLoginLimiterSlidingWindowExpiry(t *testing.T) {
	limiter := NewLoginLimiter(LoginLimiterConfig{
		Window:        5 * time.Minute,
		LockDuration:  10 * time.Minute,
		MaxAttempts:   3,
		MaxIPAttempts: 10,
	})
	now := time.Now().UTC()
	limiter.now = func() time.Time { return now }

	limiter.RecordFailure("192.0.2.10", "admin")
	limiter.RecordFailure("192.0.2.10", "admin")
	// 超过 5 分钟窗口后，旧失败记录应失效。
	now = now.Add(5*time.Minute + time.Second)
	if locked, _ := limiter.RecordFailure("192.0.2.10", "admin"); locked {
		t.Fatal("窗口过期后的新失败不应触发锁定")
	}
}

func TestLoginLimiterCapacityAndCleanup(t *testing.T) {
	limiter := NewLoginLimiter(LoginLimiterConfig{
		Window:        5 * time.Minute,
		LockDuration:  10 * time.Minute,
		MaxAttempts:   10,
		MaxIPAttempts: 15,
		MaxEntries:    6,
	})
	now := time.Now().UTC()
	limiter.now = func() time.Time { return now }

	for i := 0; i < 10; i++ {
		limiter.RecordFailure(fmt.Sprintf("192.0.2.%d", i), fmt.Sprintf("user%d", i))
		now = now.Add(time.Second)
	}
	limiter.mu.Lock()
	count := len(limiter.buckets)
	limiter.mu.Unlock()
	if count > 6 {
		t.Fatalf("限流表条目数不应超过上限 6，实际：%d", count)
	}

	stop := limiter.StartCleanup(context.Background(), 10*time.Millisecond)
	defer stop()
	now = now.Add(6 * time.Minute)
	deadline := time.Now().Add(time.Second)
	for {
		limiter.mu.Lock()
		count = len(limiter.buckets)
		limiter.mu.Unlock()
		if count == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("后台清理未移除过期记录，剩余 %d 条", count)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLoginLimiterConcurrent(t *testing.T) {
	limiter := NewLoginLimiter(LoginLimiterConfig{
		Window:        5 * time.Minute,
		LockDuration:  10 * time.Minute,
		MaxAttempts:   10,
		MaxIPAttempts: 15,
	})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ip := fmt.Sprintf("198.51.100.%d", id%4)
			user := fmt.Sprintf("user-%d", id%3)
			for j := 0; j < 20; j++ {
				limiter.Allow(ip, user)
				if j%3 == 0 {
					limiter.RecordSuccess(ip, user)
				} else {
					limiter.RecordFailure(ip, user)
				}
			}
		}(i)
	}
	wg.Wait()
}
