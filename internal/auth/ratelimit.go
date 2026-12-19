package auth

import (
	"context"
	"strings"
	"sync"
	"time"
)

const (
	// defaultMaxLimiterEntries 限制限流表最多保留的记录数，防止恶意随机用户名或 IP 耗尽内存。
	defaultMaxLimiterEntries = 10000
	// defaultLimiterCleanupInterval 是后台清理过期记录的默认周期。
	defaultLimiterCleanupInterval = 5 * time.Minute
)

// LoginLimiterConfig 定义登录防爆破限流器的参数。
type LoginLimiterConfig struct {
	// Window 是失败次数的统计时间窗口。
	Window time.Duration
	// LockDuration 是触发限流后的锁定时长。
	LockDuration time.Duration
	// MaxAttempts 是同一 IP 对同一用户名在窗口内允许的最大失败次数。
	MaxAttempts int
	// MaxIPAttempts 是同一 IP（不限用户名）在窗口内允许的最大失败次数。
	MaxIPAttempts int
	// MaxEntries 是内存表允许保留的最大记录数，<= 0 时使用默认值。
	MaxEntries int
}

// loginBucket 保存单个限流键的失败时间戳与锁定截止时间。
type loginBucket struct {
	failures    []time.Time
	lockedUntil time.Time
	lastSeen    time.Time
}

// LoginLimiter 是基于内存滑动窗口的双维度（IP + 用户名、纯 IP）防爆破限流器。
// 故意不提供“纯用户名全局锁定”，避免攻击者利用他人用户名恶意锁死正常账号。
type LoginLimiter struct {
	mu            sync.Mutex
	window        time.Duration
	lockDuration  time.Duration
	maxAttempts   int
	maxIPAttempts int
	maxEntries    int
	buckets       map[string]*loginBucket
	now           func() time.Time
}

// NewLoginLimiter 创建登录防爆破限流器。
func NewLoginLimiter(cfg LoginLimiterConfig) *LoginLimiter {
	window := cfg.Window
	if window <= 0 {
		window = 5 * time.Minute
	}
	lockDuration := cfg.LockDuration
	if lockDuration <= 0 {
		lockDuration = 10 * time.Minute
	}
	maxAttempts := cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 10
	}
	maxIPAttempts := cfg.MaxIPAttempts
	if maxIPAttempts <= 0 {
		maxIPAttempts = 15
	}
	maxEntries := cfg.MaxEntries
	if maxEntries <= 0 {
		maxEntries = defaultMaxLimiterEntries
	}
	return &LoginLimiter{
		window:        window,
		lockDuration:  lockDuration,
		maxAttempts:   maxAttempts,
		maxIPAttempts: maxIPAttempts,
		maxEntries:    maxEntries,
		buckets:       make(map[string]*loginBucket),
		now:           time.Now,
	}
}

// Allow 判断指定来源 IP 与用户名当前是否允许尝试认证。
// 若被限制，返回 false 以及剩余的锁定等待时长。
func (l *LoginLimiter) Allow(ip, username string) (bool, time.Duration) {
	now := l.now().UTC()
	ipKey, pairKey := limiterKeys(ip, username)

	l.mu.Lock()
	defer l.mu.Unlock()

	ipWait := l.remainingLockLocked(ipKey, now)
	pairWait := l.remainingLockLocked(pairKey, now)
	wait := ipWait
	if pairWait > wait {
		wait = pairWait
	}
	if wait > 0 {
		return false, wait
	}
	return true, 0
}

// RecordFailure 记录一次认证失败。
// 若本次失败恰好触发了 IP 或 IP+用户名维度锁定，返回 true 与剩余锁定时长。
func (l *LoginLimiter) RecordFailure(ip, username string) (bool, time.Duration) {
	now := l.now().UTC()
	ipKey, pairKey := limiterKeys(ip, username)

	l.mu.Lock()
	defer l.mu.Unlock()

	ipLocked := l.addFailureLocked(ipKey, now, l.maxIPAttempts)
	pairLocked := false
	if pairKey != "" {
		pairLocked = l.addFailureLocked(pairKey, now, l.maxAttempts)
	}
	if ipLocked || pairLocked {
		wait := l.remainingLockLocked(ipKey, now)
		if pairWait := l.remainingLockLocked(pairKey, now); pairWait > wait {
			wait = pairWait
		}
		return true, wait
	}
	return false, 0
}

// RecordSuccess 在认证成功后清除对应的 IP+用户名失败记录。
// 故意保留纯 IP 维度的失败记录，防止攻击者利用自有账号登录清零 IP 爆破计数。
func (l *LoginLimiter) RecordSuccess(ip, username string) {
	_, pairKey := limiterKeys(ip, username)
	if pairKey == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, pairKey)
}

// Cleanup 清理所有已过期且未处于锁定状态的限流记录。
func (l *LoginLimiter) Cleanup() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cleanupLocked(l.now().UTC())
}

// StartCleanup 启动后台定时清理协程，返回停止函数。
func (l *LoginLimiter) StartCleanup(ctx context.Context, interval time.Duration) func() {
	if interval <= 0 {
		interval = defaultLimiterCleanupInterval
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
				l.Cleanup()
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// limiterKeys 生成纯 IP 与 IP+用户名两个维度的限流键。
func limiterKeys(ip, username string) (string, string) {
	normalizedIP := strings.TrimSpace(ip)
	if normalizedIP == "" {
		normalizedIP = "unknown"
	}
	ipKey := "ip:" + normalizedIP
	normalizedUser := strings.ToLower(strings.TrimSpace(username))
	if normalizedUser == "" {
		return ipKey, ""
	}
	return ipKey, "pair:" + normalizedIP + "\x00" + normalizedUser
}

// remainingLockLocked 返回指定键的剩余锁定时间，过期条目会顺带删除。
func (l *LoginLimiter) remainingLockLocked(key string, now time.Time) time.Duration {
	if key == "" {
		return 0
	}
	bucket, ok := l.buckets[key]
	if !ok {
		return 0
	}
	if now.Before(bucket.lockedUntil) {
		return bucket.lockedUntil.Sub(now)
	}
	l.pruneBucketLocked(bucket, now)
	if len(bucket.failures) == 0 && !now.Before(bucket.lockedUntil) {
		delete(l.buckets, key)
	}
	return 0
}

// addFailureLocked 向指定键写入一次失败记录；达到阈值时触发锁定并返回 true。
func (l *LoginLimiter) addFailureLocked(key string, now time.Time, threshold int) bool {
	if key == "" {
		return false
	}
	bucket, ok := l.buckets[key]
	if !ok {
		l.ensureCapacityLocked(now)
		bucket = &loginBucket{}
		l.buckets[key] = bucket
	}
	l.pruneBucketLocked(bucket, now)
	bucket.lastSeen = now
	if now.Before(bucket.lockedUntil) {
		return true
	}
	bucket.failures = append(bucket.failures, now)
	if len(bucket.failures) >= threshold {
		bucket.lockedUntil = now.Add(l.lockDuration)
		bucket.failures = nil
		return true
	}
	return false
}

// pruneBucketLocked 剔除超出统计窗口的旧失败时间点。
func (l *LoginLimiter) pruneBucketLocked(bucket *loginBucket, now time.Time) {
	cutoff := now.Add(-l.window)
	keep := bucket.failures[:0]
	for _, ts := range bucket.failures {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	bucket.failures = keep
}

// cleanupLocked 遍历清理过期记录。
func (l *LoginLimiter) cleanupLocked(now time.Time) {
	for key, bucket := range l.buckets {
		if now.Before(bucket.lockedUntil) {
			continue
		}
		l.pruneBucketLocked(bucket, now)
		if len(bucket.failures) == 0 {
			delete(l.buckets, key)
		}
	}
}

// ensureCapacityLocked 在写入新记录前确保内存表不超过上限。
func (l *LoginLimiter) ensureCapacityLocked(now time.Time) {
	if len(l.buckets) < l.maxEntries {
		return
	}
	l.cleanupLocked(now)
	if len(l.buckets) < l.maxEntries {
		return
	}
	// 若仍达到上限，优先淘汰最久未活跃的未锁定记录；全都在锁定期则淘汰最久未活跃记录。
	evictKey := ""
	var evictTime time.Time
	evictLockedKey := ""
	var evictLockedTime time.Time
	for key, bucket := range l.buckets {
		if now.Before(bucket.lockedUntil) {
			if evictLockedKey == "" || bucket.lastSeen.Before(evictLockedTime) {
				evictLockedKey = key
				evictLockedTime = bucket.lastSeen
			}
			continue
		}
		if evictKey == "" || bucket.lastSeen.Before(evictTime) {
			evictKey = key
			evictTime = bucket.lastSeen
		}
	}
	if evictKey != "" {
		delete(l.buckets, evictKey)
	} else if evictLockedKey != "" {
		delete(l.buckets, evictLockedKey)
	}
}
