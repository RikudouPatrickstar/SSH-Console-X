package monitor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ssh-console-x/internal/config"
	"ssh-console-x/internal/sshx"
)

// Status 是资源监控在接口与界面中展示的最终状态。
type Status string

const (
	// StatusDisabled 表示全局或单台服务器关闭了资源监控。
	StatusDisabled Status = "disabled"
	// StatusUntrusted 表示主机指纹为空，监控不会触发首次信任。
	StatusUntrusted Status = "untrusted"
	// StatusNoAccount 表示没有可用的默认登录账号。
	StatusNoAccount Status = "no_account"
	// StatusIncomplete 表示账号凭据为空或私钥无法解析等建连前可判断的问题。
	StatusIncomplete Status = "incomplete"
	// StatusPending 表示尚无首次探测结果或已入队待检测。
	StatusPending Status = "pending"
	// StatusOK 表示 CPU 与内存采集成功。
	StatusOK Status = "ok"
	// StatusError 表示连接、超时或输出解析失败。
	StatusError Status = "error"
	// StatusUnsupported 表示远端不是 Linux 或缺少可读的 /proc/stat。
	StatusUnsupported Status = "unsupported"
)

// ServerMetrics 是单台服务器的资源监控接口数据。
type ServerMetrics struct {
	Status      Status       `json:"status"`
	CPUPercent  *float64     `json:"cpuPercent,omitempty"`
	MemPercent  *float64     `json:"memPercent,omitempty"`
	MemUsed     *uint64      `json:"memUsed,omitempty"`
	MemTotal    *uint64      `json:"memTotal,omitempty"`
	Disks       []DiskMetric `json:"disks,omitempty"`
	CollectedAt string       `json:"collectedAt,omitempty"`
	Error       string       `json:"error"`
}

// ProjectMetrics 是项目服务器列表的资源监控接口响应。
type ProjectMetrics struct {
	Servers          map[string]ServerMetrics `json:"servers"`
	RefreshedAt      string                   `json:"refreshedAt"`
	PollAfterSeconds int                      `json:"pollAfterSeconds"`
}

// Source 是采集器读取当前配置与项目快照的最小依赖。
type Source interface {
	MonitorConfig() config.MonitorConfig
	GetProject(id string) (*config.Project, error)
}

// Option 用于定制采集器的依赖，便于测试替换时钟、拨号器与日志。
type Option func(*Collector)

// WithClock 替换采集器使用的当前时间函数。
func WithClock(now func() time.Time) Option {
	return func(c *Collector) {
		if now != nil {
			c.now = now
		}
	}
}

// WithDialer 替换默认的 SSH 拨号实现。
func WithDialer(dialer Dialer) Option {
	return func(c *Collector) {
		if dialer != nil {
			c.dialer = dialer
		}
	}
}

// WithLogger 替换采集器日志输出函数。
func WithLogger(logf func(format string, args ...any)) Option {
	return func(c *Collector) {
		if logf != nil {
			c.logf = logf
		}
	}
}

// WithTickInterval 替换内部调度检查间隔，主要用于测试加速。
func WithTickInterval(interval time.Duration) Option {
	return func(c *Collector) {
		if interval > 0 {
			c.tick = interval
		}
	}
}

// backoffSchedule 是采集失败后的重连退避节奏。
var backoffSchedule = []time.Duration{
	5 * time.Second,
	10 * time.Second,
	30 * time.Second,
	60 * time.Second,
	300 * time.Second,
}

const (
	// defaultTickInterval 是调度循环检查到期任务的间隔。
	defaultTickInterval = 500 * time.Millisecond
	// defaultKeepaliveInterval 是监控长连接发送保活请求的间隔。
	defaultKeepaliveInterval = 30 * time.Second
	// defaultKeepaliveTimeout 是单次保活请求的等待超时。
	defaultKeepaliveTimeout = 10 * time.Second
	// maxCredentialCacheEntries 是凭据完整性缓存的最大条目数，超出后整体清空以限制内存占用。
	maxCredentialCacheEntries = 2048
)

type projectState struct {
	servers map[string]*serverState
}

type serverState struct {
	projectID  string
	serverID   string
	serverName string
	connSig    string
	probeSig   string

	conn         Conn
	lastCPU      *CPUSample
	target       dialTarget
	mounts       []string
	diskFailures map[string]*diskFailure
	result       *ProbeResult
	status       Status
	errMsg       string

	nextProbeAt      time.Time
	backoffStep      int
	diskRetryPending bool

	inFlight      bool
	probeCancel   context.CancelFunc
	inFlightGen   uint64
	gen           uint64
	failureLogged bool

	keepaliveInFlight bool
	keepaliveSeq      uint64
	keepaliveCancel   context.CancelFunc
	lastKeepalive     time.Time
}

// Collector 管理资源监控的缓存、查看租约、任务调度、连接与重试。
type Collector struct {
	source Source
	dialer Dialer
	now    func() time.Time
	logf   func(format string, args ...any)
	tick   time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	wake   chan struct{}
	stop   chan struct{}

	mu        sync.Mutex
	leases    map[string]time.Time
	projects  map[string]*projectState
	rechecks  map[string]map[string]bool
	credCache map[string]bool
	credOrder []string
	credNext  int
	running   int
	closed    bool

	// reconcileGen 由 Wake 递增，maintain 只在发现新变更时重新读取项目快照并对账。
	reconcileGen        atomic.Uint64
	appliedReconcileGen uint64

	keepaliveInterval time.Duration
	keepaliveTimeout  time.Duration
}

// New 创建采集器并启动后台调度循环。
func New(source Source, options ...Option) *Collector {
	ctx, cancel := context.WithCancel(context.Background())
	c := &Collector{
		source:            source,
		dialer:            dialMonitorSSH,
		now:               time.Now,
		logf:              log.Printf,
		tick:              defaultTickInterval,
		ctx:               ctx,
		cancel:            cancel,
		wake:              make(chan struct{}, 1),
		stop:              make(chan struct{}),
		leases:            make(map[string]time.Time),
		projects:          make(map[string]*projectState),
		rechecks:          make(map[string]map[string]bool),
		credCache:         make(map[string]bool),
		credOrder:         make([]string, 0, maxCredentialCacheEntries),
		keepaliveInterval: defaultKeepaliveInterval,
		keepaliveTimeout:  defaultKeepaliveTimeout,
	}
	for _, option := range options {
		option(c)
	}
	c.wg.Add(1)
	go c.loop()
	return c
}

// loop 周期检查到期任务，并在配置变化唤醒时立即处理。
func (c *Collector) loop() {
	defer c.wg.Done()
	ticker := time.NewTicker(c.tick)
	defer ticker.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-c.wake:
		case <-ticker.C:
		}
		c.maintain()
	}
}

// Wake 标记配置或业务数据已变化，并唤醒调度循环重新对账。
func (c *Collector) Wake() {
	if c == nil {
		return
	}
	c.reconcileGen.Add(1)
	c.signalWake()
}

// signalWake 仅唤醒调度循环检查到期任务，不触发项目快照对账。
func (c *Collector) signalWake() {
	if c == nil {
		return
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Close 关闭采集器：取消所有探测任务、关闭全部监控连接并等待后台协程退出。
func (c *Collector) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	close(c.stop)
	c.cancel()
	c.dropAllLocked()
	c.mu.Unlock()
	c.wg.Wait()
}

// maintain 执行一次空闲回收、按变更对账、到期任务调度与保活。
func (c *Collector) maintain() {
	now := c.now()
	cfg := c.source.MonitorConfig()
	targetGen := c.reconcileGen.Load()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if !cfg.Enabled {
		c.dropAllLocked()
		c.mu.Unlock()
		return
	}
	idleLimit := time.Duration(cfg.IdleCloseSeconds) * time.Second
	for projectID, lastSeen := range c.leases {
		if now.Sub(lastSeen) > idleLimit {
			delete(c.leases, projectID)
			c.expireProjectLocked(projectID)
		}
	}
	needReconcile := targetGen > c.appliedReconcileGen
	var projectIDs []string
	if needReconcile {
		// 对账范围覆盖活跃租约、缓存项目和待重检项目，用于清理已删除项目的遗留状态。
		seen := make(map[string]struct{}, len(c.leases)+len(c.projects)+len(c.rechecks))
		for projectID := range c.leases {
			seen[projectID] = struct{}{}
		}
		for projectID := range c.projects {
			seen[projectID] = struct{}{}
		}
		for projectID := range c.rechecks {
			seen[projectID] = struct{}{}
		}
		projectIDs = make([]string, 0, len(seen))
		for projectID := range seen {
			projectIDs = append(projectIDs, projectID)
		}
		sort.Strings(projectIDs)
	}
	c.mu.Unlock()

	if needReconcile {
		for _, projectID := range projectIDs {
			project, err := c.source.GetProject(projectID)
			c.mu.Lock()
			if c.closed {
				c.mu.Unlock()
				return
			}
			if err != nil || project == nil {
				c.dropProjectLocked(projectID)
			} else {
				c.reconcileProjectLocked(now, cfg, project)
			}
			c.mu.Unlock()
		}
		c.mu.Lock()
		if targetGen > c.appliedReconcileGen {
			c.appliedReconcileGen = targetGen
		}
		c.mu.Unlock()
	}

	c.mu.Lock()
	if !c.closed {
		// 先启动到期探测再考虑保活，避免刚到期可执行的探测被保活请求占住。
		c.scheduleLocked(now, cfg)
		c.keepaliveLocked(now)
	}
	c.mu.Unlock()
}

// MarkRecheck 标记某台服务器在下次查看列表时重新检测一次（如终端成功连接后）。
func (c *Collector) MarkRecheck(projectID, serverID string) {
	if c == nil || projectID == "" || serverID == "" {
		return
	}
	c.mu.Lock()
	if c.rechecks[projectID] == nil {
		c.rechecks[projectID] = make(map[string]bool)
	}
	c.rechecks[projectID][serverID] = true
	c.mu.Unlock()
	c.Wake()
}

// EnsureProject 更新项目的查看租约、对账并返回项目全部服务器的指标快照。
// 调用不会阻塞等待探测完成；force 为 true 时强制立即重试所有非 ok 服务器并重置退避。
func (c *Collector) EnsureProject(projectID string, force bool) ProjectMetrics {
	now := c.now()
	cfg := c.source.MonitorConfig()
	project, err := c.source.GetProject(projectID)
	var servers []*config.Server
	if err == nil && project != nil {
		servers = project.Servers
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return emptyMetrics(now)
	}
	valid := cfg.Enabled && err == nil && project != nil
	if valid {
		c.leases[projectID] = now
		c.reconcileProjectLocked(now, cfg, project)
		if force {
			c.forceRefreshLocked(now, project)
		}
	} else {
		c.dropProjectLocked(projectID)
	}
	metrics := c.buildMetricsLocked(now, cfg, projectID, servers)
	if valid && !c.closed {
		c.scheduleLocked(now, cfg)
	}
	c.mu.Unlock()
	c.signalWake()
	return metrics
}

// emptyMetrics 构造空项目响应。
func emptyMetrics(now time.Time) ProjectMetrics {
	return ProjectMetrics{
		Servers:          map[string]ServerMetrics{},
		RefreshedAt:      formatTime(now),
		PollAfterSeconds: 15,
	}
}

// formatTime 输出带本地时区偏移的 RFC3339 时间。
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(time.Local).Format(time.RFC3339)
}

// forceRefreshLocked 强制立即重试项目内所有非 ok 的服务器以及存在失败磁盘的 ok 服务器，并重置退避。
func (c *Collector) forceRefreshLocked(now time.Time, project *config.Project) {
	ps := c.projects[project.ID]
	if ps == nil {
		return
	}
	for _, server := range project.Servers {
		if server == nil {
			continue
		}
		st := ps.servers[server.ID]
		if st == nil {
			continue
		}
		hadDiskFailure := len(st.diskFailures) > 0
		if hadDiskFailure {
			st.diskFailures = make(map[string]*diskFailure)
		}
		if st.status == StatusOK && !hadDiskFailure {
			continue
		}
		st.nextProbeAt = now
		st.backoffStep = 0
		if st.status == StatusOK {
			st.diskRetryPending = true
			// 如果旧探测仍在途，取消它以尽快按清空后的挂载点状态重新探测。
			if st.inFlight {
				st.gen++
				if st.probeCancel != nil {
					st.probeCancel()
				}
			}
		} else {
			st.diskRetryPending = false
		}
	}
}

// reconcileProjectLocked 将项目快照与采集器状态对账：清理失效连接、发现配置变更并触发重采。
func (c *Collector) reconcileProjectLocked(now time.Time, cfg config.MonitorConfig, project *config.Project) {
	if !cfg.Enabled {
		c.dropProjectLocked(project.ID)
		return
	}
	ps := c.projects[project.ID]
	if ps == nil {
		ps = &projectState{servers: make(map[string]*serverState)}
		c.projects[project.ID] = ps
	}

	seen := make(map[string]struct{}, len(project.Servers))
	newServers := make([]*serverState, 0)
	rechecked := make([]*serverState, 0)
	for _, server := range project.Servers {
		if server == nil {
			continue
		}
		seen[server.ID] = struct{}{}
		derived, account := c.deriveLocked(cfg, server)
		if derived != "" {
			if existing := ps.servers[server.ID]; existing != nil {
				c.dropServerStateLocked(existing)
				delete(ps.servers, server.ID)
			}
			continue
		}
		connSig := buildConnSignature(server, account)
		mounts := server.EffectiveDiskMounts()
		probeSig := buildProbeSignature(mounts)

		st := ps.servers[server.ID]
		if st != nil && st.connSig != connSig {
			c.dropServerStateLocked(st)
			delete(ps.servers, server.ID)
			st = nil
		}
		if st == nil {
			st = &serverState{
				projectID:    project.ID,
				serverID:     server.ID,
				serverName:   server.Name,
				connSig:      connSig,
				probeSig:     probeSig,
				status:       StatusPending,
				nextProbeAt:  now,
				target:       buildDialTarget(server, account),
				mounts:       mounts,
				diskFailures: make(map[string]*diskFailure),
			}
			ps.servers[server.ID] = st
			newServers = append(newServers, st)
		} else {
			st.serverName = server.Name
			st.target = buildDialTarget(server, account)
			st.mounts = mounts
			if st.probeSig != probeSig {
				st.probeSig = probeSig
				st.result = nil
				st.lastCPU = nil
				st.diskFailures = make(map[string]*diskFailure)
				st.status = StatusPending
				st.errMsg = ""
				st.nextProbeAt = now
				st.backoffStep = 0
				st.diskRetryPending = false
				st.gen++
				if st.inFlight && st.probeCancel != nil {
					st.probeCancel()
				}
			}
		}

		if projectRechecks := c.rechecks[project.ID]; projectRechecks != nil && projectRechecks[server.ID] {
			rechecked = append(rechecked, st)
		}
	}

	// 清理已删除服务器的状态与连接。
	for serverID, st := range ps.servers {
		if _, exists := seen[serverID]; !exists {
			c.dropServerStateLocked(st)
			delete(ps.servers, serverID)
		}
	}

	// 错峰启动：同一批首次发现的服务器在刷新间隔内均匀错开启动时间。
	if len(newServers) > 1 {
		interval := time.Duration(cfg.IntervalSeconds) * time.Second
		count := time.Duration(len(newServers))
		for index, st := range newServers {
			st.nextProbeAt = now.Add(time.Duration(index) * interval / count)
		}
	}

	// 终端连接成功等事件触发的重检在错峰之后再应用，确保立即探测且不被错峰覆盖。
	for _, st := range rechecked {
		if projectRechecks := c.rechecks[project.ID]; projectRechecks != nil {
			delete(projectRechecks, st.serverID)
		}
		// 健康服务器无需额外触发一次探测，仅清理标记保持 5 秒周期。
		if st.status != StatusOK {
			st.nextProbeAt = now
			st.backoffStep = 0
		}
	}

	// 清理已删除服务器遗留的重检标记。
	if projectRechecks := c.rechecks[project.ID]; projectRechecks != nil {
		for serverID := range projectRechecks {
			if _, exists := seen[serverID]; !exists {
				delete(projectRechecks, serverID)
			}
		}
		if len(projectRechecks) == 0 {
			delete(c.rechecks, project.ID)
		}
	}
}

// deriveLocked 根据当前配置实时推导服务器状态；返回空字符串表示可监控。
func (c *Collector) deriveLocked(cfg config.MonitorConfig, server *config.Server) (Status, *config.ServerAccount) {
	if !cfg.Enabled || !server.MonitoringEnabled() {
		return StatusDisabled, nil
	}
	if strings.TrimSpace(server.HostKeyFingerprint) == "" {
		return StatusUntrusted, nil
	}
	account := server.DefaultAccount()
	if account == nil {
		return StatusNoAccount, nil
	}
	cacheKey := credentialDigest(account)
	incomplete, cached := c.credCache[cacheKey]
	if !cached {
		_, err := sshx.AuthMethods(sshx.Auth{
			Username:   account.Username,
			AuthType:   account.AuthType,
			Password:   account.Password,
			PrivateKey: account.PrivateKey,
			Passphrase: account.Passphrase,
		})
		incomplete = err != nil
		c.storeCredentialCache(cacheKey, incomplete)
	}
	if incomplete {
		return StatusIncomplete, nil
	}
	return "", account
}

// storeCredentialCache 将凭据完整性结果写入有界 FIFO 缓存，达到上限时仅淘汰最早的一条。
func (c *Collector) storeCredentialCache(key string, incomplete bool) {
	if _, exists := c.credCache[key]; exists {
		c.credCache[key] = incomplete
		return
	}
	if len(c.credOrder) < maxCredentialCacheEntries {
		c.credOrder = append(c.credOrder, key)
	} else {
		evicted := c.credOrder[c.credNext]
		delete(c.credCache, evicted)
		c.credOrder[c.credNext] = key
		c.credNext = (c.credNext + 1) % maxCredentialCacheEntries
	}
	c.credCache[key] = incomplete
}

// buildDialTarget 根据服务器与默认账号构造监控拨号目标。
func buildDialTarget(server *config.Server, account *config.ServerAccount) dialTarget {
	if server == nil || account == nil {
		return dialTarget{}
	}
	return dialTarget{
		Host:        server.Host,
		Port:        server.Port,
		Fingerprint: strings.TrimSpace(server.HostKeyFingerprint),
		Auth: sshx.Auth{
			Username:   account.Username,
			AuthType:   account.AuthType,
			Password:   account.Password,
			PrivateKey: account.PrivateKey,
			Passphrase: account.Passphrase,
		},
	}
}

// buildConnSignature 生成连接相关配置的摘要，任一变化都会重建监控连接。
func buildConnSignature(server *config.Server, account *config.ServerAccount) string {
	hasher := sha256.New()
	writeSigField := func(value string) {
		_, _ = hasher.Write([]byte(value))
		_, _ = hasher.Write([]byte{0})
	}
	writeSigField(server.Host)
	writeSigField(fmt.Sprintf("%d", server.Port))
	writeSigField(strings.TrimSpace(server.HostKeyFingerprint))
	if account != nil {
		writeSigField(account.ID)
		writeSigField(account.Username)
		writeSigField(string(account.AuthType))
		writeSigField(account.Password)
		writeSigField(account.PrivateKey)
		writeSigField(account.Passphrase)
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// buildProbeSignature 生成挂载点列表摘要，仅变化时清空指标缓存并保留连接。
func buildProbeSignature(mounts []string) string {
	hasher := sha256.New()
	for _, mount := range mounts {
		_, _ = hasher.Write([]byte(mount))
		_, _ = hasher.Write([]byte{0})
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// credentialDigest 生成账号凭据摘要，用于缓存凭据完整性检查结果。
func credentialDigest(account *config.ServerAccount) string {
	if account == nil {
		return ""
	}
	hasher := sha256.New()
	for _, value := range []string{account.Username, string(account.AuthType), account.Password, account.PrivateKey, account.Passphrase} {
		_, _ = hasher.Write([]byte(value))
		_, _ = hasher.Write([]byte{0})
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// resetKeepaliveLocked 取消当前保活请求并使旧保活结果失效。
func (c *Collector) resetKeepaliveLocked(st *serverState) {
	if st == nil {
		return
	}
	if st.keepaliveCancel != nil {
		st.keepaliveCancel()
		st.keepaliveCancel = nil
	}
	st.keepaliveInFlight = false
	st.keepaliveSeq++
}

// dropServerStateLocked 关闭连接、取消在途探测并递增代数，使旧探测结果失效。
func (c *Collector) dropServerStateLocked(st *serverState) {
	if st == nil {
		return
	}
	st.gen++
	if st.probeCancel != nil {
		st.probeCancel()
		st.probeCancel = nil
	}
	c.resetKeepaliveLocked(st)
	if st.conn != nil {
		_ = st.conn.Close()
		st.conn = nil
	}
	st.lastCPU = nil
	st.diskFailures = nil
	st.diskRetryPending = false
	st.inFlight = false
}

// dropProjectLocked 清理项目的全部状态与连接。
func (c *Collector) dropProjectLocked(projectID string) {
	delete(c.leases, projectID)
	delete(c.rechecks, projectID)
	ps := c.projects[projectID]
	if ps == nil {
		return
	}
	for _, st := range ps.servers {
		c.dropServerStateLocked(st)
	}
	delete(c.projects, projectID)
}

// dropAllLocked 清理全部项目状态、连接、租约与重检标记。
func (c *Collector) dropAllLocked() {
	for projectID := range c.projects {
		c.dropProjectLocked(projectID)
	}
	clear(c.leases)
	clear(c.rechecks)
}

// expireProjectLocked 空闲回收：断开连接并取消在途任务，但保留缓存供下次首屏展示。
func (c *Collector) expireProjectLocked(projectID string) {
	ps := c.projects[projectID]
	if ps == nil {
		return
	}
	for _, st := range ps.servers {
		st.gen++
		if st.probeCancel != nil {
			st.probeCancel()
			st.probeCancel = nil
		}
		c.resetKeepaliveLocked(st)
		if st.conn != nil {
			_ = st.conn.Close()
			st.conn = nil
		}
		st.lastCPU = nil
	}
}

// keepaliveLocked 为空闲的监控连接发送保活请求，失败时关闭连接并进入错误退避。
func (c *Collector) keepaliveLocked(now time.Time) {
	if c.keepaliveInterval <= 0 {
		return
	}
	for _, ps := range c.projects {
		for _, st := range ps.servers {
			// 与探测互斥，避免保活失败关闭正在采集的连接或覆盖新结果。
			if st.conn == nil || st.inFlight || st.keepaliveInFlight {
				continue
			}
			if !st.lastKeepalive.IsZero() && now.Sub(st.lastKeepalive) < c.keepaliveInterval {
				continue
			}
			st.keepaliveSeq++
			seq := st.keepaliveSeq
			st.keepaliveInFlight = true
			st.lastKeepalive = now
			ctx, cancel := context.WithTimeout(c.ctx, c.keepaliveTimeout)
			st.keepaliveCancel = cancel
			conn := st.conn
			c.wg.Add(1)
			go c.runKeepalive(ctx, cancel, st, conn, seq)
		}
	}
}

// runKeepalive 在独立协程中执行一次保活探测。
func (c *Collector) runKeepalive(ctx context.Context, cancel context.CancelFunc, st *serverState, conn Conn, seq uint64) {
	defer c.wg.Done()
	defer cancel()
	err := conn.Keepalive(ctx)

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || st.keepaliveSeq != seq {
		return
	}
	st.keepaliveInFlight = false
	st.keepaliveCancel = nil
	if st.conn != conn {
		return
	}
	if err == nil {
		st.lastKeepalive = c.now()
		c.signalWake()
		return
	}
	// 保活失败：关闭连接并把服务器置为错误状态，保留上次成功值。
	_ = conn.Close()
	st.conn = nil
	st.lastCPU = nil
	st.diskFailures = make(map[string]*diskFailure)
	st.diskRetryPending = false
	st.status = StatusError
	st.errMsg = "连接已断开"
	st.nextProbeAt = c.now().Add(backoffSchedule[minInt(st.backoffStep, len(backoffSchedule)-1)])
	if st.backoffStep < len(backoffSchedule)-1 {
		st.backoffStep++
	}
	if !st.failureLogged {
		st.failureLogged = true
		c.logf("服务器 %s 资源监控采集失败：%s", st.serverName, st.errMsg)
	}
	c.signalWake()
}

// dueCandidatesLocked 收集当前活跃租约下已到期的探测任务，并按公平顺序排序。
// 调用方需要持有 c.mu。
func (c *Collector) dueCandidatesLocked(now time.Time, cfg config.MonitorConfig) []*serverState {
	idleLimit := time.Duration(cfg.IdleCloseSeconds) * time.Second
	candidates := make([]*serverState, 0)
	for projectID, lastSeen := range c.leases {
		if now.Sub(lastSeen) > idleLimit {
			continue
		}
		ps := c.projects[projectID]
		if ps == nil {
			continue
		}
		for _, st := range ps.servers {
			if st == nil || st.inFlight || st.keepaliveInFlight {
				continue
			}
			if st.nextProbeAt.IsZero() || now.Before(st.nextProbeAt) {
				continue
			}
			candidates = append(candidates, st)
		}
	}
	// 按到期时间先后调度，避免低 ID 或先遍历到的服务器在积压时长期饿死其他服务器。
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].nextProbeAt.Equal(candidates[j].nextProbeAt) {
			return candidates[i].nextProbeAt.Before(candidates[j].nextProbeAt)
		}
		if candidates[i].projectID != candidates[j].projectID {
			return candidates[i].projectID < candidates[j].projectID
		}
		return candidates[i].serverID < candidates[j].serverID
	})
	return candidates
}

// scheduleLocked 按并发上限启动到期的探测任务。
func (c *Collector) scheduleLocked(now time.Time, cfg config.MonitorConfig) {
	if c.closed || !cfg.Enabled {
		return
	}
	concurrency := cfg.Concurrency
	if concurrency < 1 {
		concurrency = 1
	}
	if c.running >= concurrency {
		return
	}
	candidates := c.dueCandidatesLocked(now, cfg)

	interval := time.Duration(cfg.IntervalSeconds) * time.Second
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	diskTimeout := time.Duration(cfg.DiskTimeoutSeconds) * time.Second
	recheck := time.Duration(cfg.UnsupportedRecheckSeconds) * time.Second

	for _, st := range candidates {
		if c.running >= concurrency {
			break
		}
		probeCtx, probeCancel := context.WithCancel(c.ctx)
		st.inFlight = true
		st.inFlightGen = st.gen
		st.probeCancel = probeCancel
		c.running++
		c.wg.Add(1)
		go c.runProbe(st, probeCtx, probeCancel, st.gen, st.target, append([]string(nil), st.mounts...), st.lastCPU, st.diskFailures,
			timeout, diskTimeout, interval, recheck, now)
	}
}

// runProbe 在独立协程中建立（或复用）连接并执行一次采集。
func (c *Collector) runProbe(st *serverState, probeCtx context.Context, probeCancel context.CancelFunc, gen uint64, target dialTarget, mounts []string, lastCPU *CPUSample,
	diskFailures map[string]*diskFailure, timeout, diskTimeout, interval, recheck time.Duration, startedAt time.Time) {
	defer c.wg.Done()
	defer probeCancel()

	c.mu.Lock()
	if c.closed || st.gen != gen {
		c.mu.Unlock()
		c.releaseProbe(st, gen)
		return
	}
	conn := st.conn
	c.mu.Unlock()

	if conn == nil {
		targetCopy := target
		targetCopy.Timeout = timeout
		dialCtx, dialCancel := context.WithTimeout(probeCtx, timeout)
		newConn, err := c.dialer(dialCtx, targetCopy)
		dialCancel()
		if err != nil {
			c.finishProbe(st, gen, StatusError, shortErrorMessage(err), nil, interval, recheck, startedAt)
			return
		}
		c.mu.Lock()
		if c.closed || st.gen != gen || st.conn != nil {
			c.mu.Unlock()
			_ = newConn.Close()
			c.releaseProbe(st, gen)
			return
		}
		st.conn = newConn
		st.lastKeepalive = c.now()
		conn = newConn
		c.mu.Unlock()
	}

	result, outcome, message := probeServer(probeCtx, conn, mounts, lastCPU, diskFailures, timeout, diskTimeout, c.now)
	switch outcome {
	case OutcomeOK:
		resultCopy := result
		c.finishProbe(st, gen, StatusOK, "", &resultCopy, interval, recheck, startedAt)
	case OutcomeUnsupported:
		c.finishProbe(st, gen, StatusUnsupported, "", nil, interval, recheck, startedAt)
	default:
		c.finishProbe(st, gen, StatusError, message, nil, interval, recheck, startedAt)
	}
}

// shortErrorMessage 提取简短中文错误信息，未知错误统一为“无法连接服务器”。
func shortErrorMessage(err error) string {
	var userErr *userError
	if errors.As(err, &userErr) && userErr.message != "" {
		return userErr.message
	}
	return "无法连接服务器"
}

// releaseProbe 释放一次已失效探测占用的并发名额。
func (c *Collector) releaseProbe(st *serverState, gen uint64) {
	c.mu.Lock()
	c.running--
	if c.isCurrentStateLocked(st) && st.inFlightGen == gen {
		st.inFlight = false
		st.probeCancel = nil
	}
	c.mu.Unlock()
}

// finishProbe 在锁内写入探测结果、更新缓存与下次探测时间，并记录首次失败/恢复日志。
func (c *Collector) finishProbe(st *serverState, gen uint64, outcome Status, message string, result *ProbeResult, interval, recheck time.Duration, startedAt time.Time) {
	c.mu.Lock()
	c.running--
	current := c.isCurrentStateLocked(st)
	ownsFlight := current && st.inFlightGen == gen
	if ownsFlight {
		st.inFlight = false
		st.probeCancel = nil
	}

	if current && st.gen == gen && ownsFlight {
		now := c.now()
		st.lastKeepalive = now
		st.diskRetryPending = false
		switch outcome {
		case StatusOK:
			st.result = result
			st.status = StatusOK
			st.errMsg = ""
			st.backoffStep = 0
			if result != nil {
				sample := result.CPUSample
				st.lastCPU = &sample
			}
			// 按本轮启动时间计算下次到期，积压时跳过错过的轮次（实际周期约 max(interval, 排队与探测耗时)）。
			st.nextProbeAt = startedAt.Add(interval)
			if st.nextProbeAt.Before(now) {
				st.nextProbeAt = now
			}
			if st.failureLogged {
				st.failureLogged = false
				c.logf("服务器 %s 资源监控已恢复", st.serverName)
			}
		case StatusUnsupported:
			st.result = nil
			st.lastCPU = nil
			st.diskFailures = make(map[string]*diskFailure)
			st.status = StatusUnsupported
			st.errMsg = ""
			st.backoffStep = 0
			c.resetKeepaliveLocked(st)
			if st.conn != nil {
				_ = st.conn.Close()
				st.conn = nil
			}
			if recheck > 0 {
				st.nextProbeAt = now.Add(recheck)
			} else {
				st.nextProbeAt = time.Time{}
			}
			if !st.failureLogged {
				st.failureLogged = true
				c.logf("服务器 %s 资源监控不支持：远端缺少可读的 /proc/stat", st.serverName)
			}
		default: // StatusError
			if message == "" {
				message = "采集失败"
			}
			c.resetKeepaliveLocked(st)
			if st.conn != nil {
				_ = st.conn.Close()
				st.conn = nil
			}
			st.lastCPU = nil
			st.diskFailures = make(map[string]*diskFailure)
			st.status = StatusError
			st.errMsg = message
			st.nextProbeAt = now.Add(backoffSchedule[minInt(st.backoffStep, len(backoffSchedule)-1)])
			if st.backoffStep < len(backoffSchedule)-1 {
				st.backoffStep++
			}
			if !st.failureLogged {
				st.failureLogged = true
				c.logf("服务器 %s 资源监控采集失败：%s", st.serverName, st.errMsg)
			}
		}
	}
	c.mu.Unlock()
	c.signalWake()
}

// isCurrentStateLocked 判断状态对象是否仍挂在采集器的项目状态下。
func (c *Collector) isCurrentStateLocked(st *serverState) bool {
	ps := c.projects[st.projectID]
	if ps == nil {
		return false
	}
	return ps.servers[st.serverID] == st
}

// buildMetricsLocked 生成项目的接口数据，包含实时推导状态与缓存指标。
func (c *Collector) buildMetricsLocked(now time.Time, cfg config.MonitorConfig, projectID string, servers []*config.Server) ProjectMetrics {
	metrics := ProjectMetrics{
		Servers:          make(map[string]ServerMetrics, len(servers)),
		RefreshedAt:      formatTime(now),
		PollAfterSeconds: 15,
	}
	ps := c.projects[projectID]
	pollAfter := 15
	for _, server := range servers {
		if server == nil {
			continue
		}
		derived, _ := c.deriveLocked(cfg, server)
		if derived != "" {
			metrics.Servers[server.ID] = ServerMetrics{Status: derived}
			continue
		}
		var st *serverState
		if ps != nil {
			st = ps.servers[server.ID]
		}
		if st == nil {
			metrics.Servers[server.ID] = ServerMetrics{Status: StatusPending}
			pollAfter = 2
			continue
		}
		item := ServerMetrics{Status: st.status, Error: st.errMsg}
		if st.result != nil && (st.status == StatusOK || st.status == StatusError) {
			cpu := st.result.CPUPercent
			mem := st.result.MemPercent
			used := st.result.MemUsed
			total := st.result.MemTotal
			item.CPUPercent = &cpu
			item.MemPercent = &mem
			item.MemUsed = &used
			item.MemTotal = &total
			item.Disks = append([]DiskMetric(nil), st.result.Disks...)
			item.CollectedAt = formatTime(st.result.CollectedAt)
		}
		if st.status == StatusPending || st.diskRetryPending {
			pollAfter = 2
		} else if st.status == StatusError || st.status == StatusUnsupported {
			if !st.nextProbeAt.IsZero() {
				wait := st.nextProbeAt.Sub(now)
				if wait < 2*time.Second {
					wait = 2 * time.Second
				}
				seconds := int((wait + time.Second - 1) / time.Second)
				if seconds < 2 {
					seconds = 2
				}
				if seconds < pollAfter {
					pollAfter = seconds
				}
			}
		}
		metrics.Servers[server.ID] = item
	}
	metrics.PollAfterSeconds = pollAfter
	return metrics
}

// minInt 返回两个整数中的较小值。
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
