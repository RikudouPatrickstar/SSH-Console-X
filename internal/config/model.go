package config

import (
	"fmt"
	"time"
)

// Role 表示项目内用户的角色。
type Role string

const (
	// RoleAdmin 管理员可以管理项目、成员、项目信息与服务器配置。
	RoleAdmin Role = "admin"
	// RoleMember 普通成员可以维护并使用项目内的服务器配置。
	RoleMember Role = "member"
)

// Label 返回角色的中文名称。
func (r Role) Label() string {
	switch r {
	case RoleAdmin:
		return "管理员"
	case RoleMember:
		return "成员"
	default:
		return string(r)
	}
}

// Valid 判断角色是否合法。
func (r Role) Valid() bool {
	return r == RoleAdmin || r == RoleMember
}

// AuthType 表示 SSH 登录使用的认证方式。
type AuthType string

const (
	// AuthPassword 使用密码认证。
	AuthPassword AuthType = "password"
	// AuthPrivateKey 使用私钥认证。
	AuthPrivateKey AuthType = "key"
)

// Label 返回认证方式的中文名称。
func (a AuthType) Label() string {
	switch a {
	case AuthPassword:
		return "密码"
	case AuthPrivateKey:
		return "私钥"
	default:
		return string(a)
	}
}

// Valid 判断认证方式是否合法。
func (a AuthType) Valid() bool {
	return a == AuthPassword || a == AuthPrivateKey
}

// 服务与日志配置的默认值。
const (
	// DefaultServerPort 是服务默认监听端口，选用较少被其他服务占用的高端口。
	DefaultServerPort = 2333
	// DefaultLogDir 是默认日志目录名，位于数据目录同一级（即其上一级目录中）。
	DefaultLogDir = "logs"
	// DefaultLogRetentionDays 是默认的日志保留天数（含当天）。
	DefaultLogRetentionDays = 90
	// DefaultTerminalMaxTabs 是终端页面默认同时打开的最大标签数。
	DefaultTerminalMaxTabs = 12
	// MaxTerminalMaxTabs 是终端页面同时打开的最大标签数上限。
	MaxTerminalMaxTabs = 30
	// DefaultTerminalMaxUploadSizeMB 是终端文件传输默认的单文件上传大小上限（单位：MiB）。
	DefaultTerminalMaxUploadSizeMB = 500
	// DefaultProjectExchangeMaxPackageMB 是项目迁移包默认允许的最大大小（单位：MiB）。
	DefaultProjectExchangeMaxPackageMB = 16
	// DefaultLoginWindowMinutes 是登录失败统计的默认时间窗口（分钟）。
	DefaultLoginWindowMinutes = 5
	// DefaultLoginLockMinutes 是触发登录限流后的默认锁定时长（分钟）。
	DefaultLoginLockMinutes = 10
	// DefaultLoginMaxAttempts 是同一 IP 对同一用户名在窗口内默认允许的最大失败次数。
	DefaultLoginMaxAttempts = 10
	// DefaultLoginMaxIPAttempts 是同一 IP（不限用户名）在窗口内默认允许的最大失败次数。
	DefaultLoginMaxIPAttempts = 15
)

// AuthConfig 是登录与认证防爆破限流配置，可在配置文件中手动修改，热加载后按新参数重建限流器。
type AuthConfig struct {
	// LoginWindowMinutes 是失败次数的统计时间窗口（分钟）。
	LoginWindowMinutes int `yaml:"login_window_minutes"`
	// LoginLockMinutes 是触发限流后的锁定时长（分钟）。
	LoginLockMinutes int `yaml:"login_lock_minutes"`
	// LoginMaxAttempts 是同一 IP 对同一用户名在窗口内允许的最大失败次数。
	LoginMaxAttempts int `yaml:"login_max_attempts"`
	// LoginMaxIPAttempts 是同一 IP（不限用户名）在窗口内允许的最大失败次数。
	LoginMaxIPAttempts int `yaml:"login_max_ip_attempts"`
}

// defaultAuthConfig 返回默认认证限流配置。
func defaultAuthConfig() AuthConfig {
	return AuthConfig{
		LoginWindowMinutes: DefaultLoginWindowMinutes,
		LoginLockMinutes:   DefaultLoginLockMinutes,
		LoginMaxAttempts:   DefaultLoginMaxAttempts,
		LoginMaxIPAttempts: DefaultLoginMaxIPAttempts,
	}
}

// ServerConfig 是 HTTP 服务配置，可在配置文件中手动修改；port 需重启生效，其余热加载后生效。
type ServerConfig struct {
	// Port 是 HTTP 服务监听端口，取值范围 1 到 65535，热加载只保存配置，需重启服务生效。
	Port int `yaml:"port"`
	// TrustedProxies 保存可信反向代理的 IP 或 CIDR 列表；留空时仅使用直连地址。
	TrustedProxies []string `yaml:"trusted_proxies,omitempty"`
	// Auth 保存登录与改密防爆破限流配置。
	Auth AuthConfig `yaml:"auth"`
}

// defaultServerConfig 返回默认服务配置。
func defaultServerConfig() ServerConfig {
	return ServerConfig{
		Port: DefaultServerPort,
		Auth: defaultAuthConfig(),
	}
}

// LogConfig 是日志持久化配置，可在配置文件中手动修改；热加载只保存配置，需重启服务生效。
type LogConfig struct {
	// Dir 是日志目录；相对路径基于数据目录的上一级目录解析，即与数据目录同级。
	Dir string `yaml:"dir"`
	// RetentionDays 是按天生成的日志文件最多保留的天数。
	RetentionDays int `yaml:"retention_days"`
}

// defaultLogConfig 返回默认日志配置。
func defaultLogConfig() LogConfig {
	return LogConfig{Dir: DefaultLogDir, RetentionDays: DefaultLogRetentionDays}
}

// TerminalConfig 是终端页面配置，可在配置文件中手动修改，热加载后立即生效。
type TerminalConfig struct {
	// MaxTabs 是终端页面一次最多同时打开的服务器标签数。
	MaxTabs int `yaml:"max_tabs"`
	// MaxUploadSizeMB 是终端文件传输允许上传的单个文件最大大小（单位：MiB，字段名保持兼容）。
	MaxUploadSizeMB int `yaml:"max_upload_size_mb"`
}

// defaultTerminalConfig 返回默认终端配置。
func defaultTerminalConfig() TerminalConfig {
	return TerminalConfig{
		MaxTabs:         DefaultTerminalMaxTabs,
		MaxUploadSizeMB: DefaultTerminalMaxUploadSizeMB,
	}
}

// ProjectExchangeConfig 是项目迁移包导入导出配置，可在配置文件中手动修改，热加载后立即生效。
type ProjectExchangeConfig struct {
	// MaxPackageMB 是允许导入的项目迁移包最大大小（单位：MiB，字段名保持兼容）。
	MaxPackageMB int `yaml:"max_package_mb"`
}

// defaultProjectExchangeConfig 返回默认项目迁移包配置。
func defaultProjectExchangeConfig() ProjectExchangeConfig {
	return ProjectExchangeConfig{MaxPackageMB: DefaultProjectExchangeMaxPackageMB}
}

// 资源使用率监控配置的默认值与取值范围。
const (
	// DefaultMonitorIntervalSeconds 是默认采集刷新间隔（秒）。
	DefaultMonitorIntervalSeconds = 5
	// MinMonitorIntervalSeconds 与 MaxMonitorIntervalSeconds 是刷新间隔的取值上下限。
	MinMonitorIntervalSeconds = 2
	MaxMonitorIntervalSeconds = 300
	// DefaultMonitorTimeoutSeconds 是默认建连与系统指标读取超时（秒）。
	DefaultMonitorTimeoutSeconds = 10
	MinMonitorTimeoutSeconds     = 1
	MaxMonitorTimeoutSeconds     = 60
	// DefaultMonitorDiskTimeoutSeconds 是默认单个挂载点 df 超时（秒）。
	DefaultMonitorDiskTimeoutSeconds = 3
	MinMonitorDiskTimeoutSeconds     = 1
	MaxMonitorDiskTimeoutSeconds     = 30
	// DefaultMonitorConcurrency 是默认并发探测服务器数量。
	DefaultMonitorConcurrency = 10
	MinMonitorConcurrency     = 1
	MaxMonitorConcurrency     = 64
	// DefaultMonitorIdleCloseSeconds 是默认无页面查看后回收连接的等待时间（秒）。
	DefaultMonitorIdleCloseSeconds = 60
	MinMonitorIdleCloseSeconds     = 10
	MaxMonitorIdleCloseSeconds     = 3600
	// DefaultMonitorUnsupportedRecheckSeconds 是默认不支持服务器的兜底复检周期（秒），0 表示关闭。
	DefaultMonitorUnsupportedRecheckSeconds = 86400
	MinMonitorUnsupportedRecheckSeconds     = 60
	MaxMonitorUnsupportedRecheckSeconds     = 604800
)

// MonitorConfig 是资源使用率监控配置，热加载后立即生效。
type MonitorConfig struct {
	// Enabled 表示是否启用全局资源监控。
	Enabled bool `yaml:"enabled"`
	// IntervalSeconds 是正常状态下每台服务器的采集刷新间隔（秒）。
	IntervalSeconds int `yaml:"interval_seconds"`
	// TimeoutSeconds 是 SSH 建连与系统指标读取的超时时间（秒）。
	TimeoutSeconds int `yaml:"timeout_seconds"`
	// DiskTimeoutSeconds 是单个挂载点 df 命令的超时时间（秒）。
	DiskTimeoutSeconds int `yaml:"disk_timeout_seconds"`
	// Concurrency 是同时探测的服务器数量上限。
	Concurrency int `yaml:"concurrency"`
	// IdleCloseSeconds 是连续无页面查看后断开监控连接的等待时间（秒）。
	IdleCloseSeconds int `yaml:"idle_close_seconds"`
	// UnsupportedRecheckSeconds 是不支持服务器的兜底复检周期（秒），0 表示关闭。
	UnsupportedRecheckSeconds int `yaml:"unsupported_recheck_seconds"`
}

// defaultMonitorConfig 返回默认资源监控配置。
func defaultMonitorConfig() MonitorConfig {
	return MonitorConfig{
		Enabled:                   true,
		IntervalSeconds:           DefaultMonitorIntervalSeconds,
		TimeoutSeconds:            DefaultMonitorTimeoutSeconds,
		DiskTimeoutSeconds:        DefaultMonitorDiskTimeoutSeconds,
		Concurrency:               DefaultMonitorConcurrency,
		IdleCloseSeconds:          DefaultMonitorIdleCloseSeconds,
		UnsupportedRecheckSeconds: DefaultMonitorUnsupportedRecheckSeconds,
	}
}

// monitorFileConfig 是 config.yaml 中 monitor 段的解析结构。
// 所有字段使用指针以区分“未填写”与“显式填写默认值（或 0）”。
type monitorFileConfig struct {
	Enabled                   *bool `yaml:"enabled"`
	IntervalSeconds           *int  `yaml:"interval_seconds"`
	TimeoutSeconds            *int  `yaml:"timeout_seconds"`
	DiskTimeoutSeconds        *int  `yaml:"disk_timeout_seconds"`
	Concurrency               *int  `yaml:"concurrency"`
	IdleCloseSeconds          *int  `yaml:"idle_close_seconds"`
	UnsupportedRecheckSeconds *int  `yaml:"unsupported_recheck_seconds"`
}

// resolveMonitorFileConfig 将配置文件中的监控段补齐默认值并校验取值范围。
// 第二个返回值表示文件中存在未填写的字段，调用方可在启动时据此把完整的 monitor 段写回配置文件。
func resolveMonitorFileConfig(file monitorFileConfig) (MonitorConfig, bool, error) {
	cfg := defaultMonitorConfig()
	changed := file.Enabled == nil ||
		file.IntervalSeconds == nil ||
		file.TimeoutSeconds == nil ||
		file.DiskTimeoutSeconds == nil ||
		file.Concurrency == nil ||
		file.IdleCloseSeconds == nil ||
		file.UnsupportedRecheckSeconds == nil
	if file.Enabled != nil {
		cfg.Enabled = *file.Enabled
	}
	if file.IntervalSeconds != nil {
		cfg.IntervalSeconds = *file.IntervalSeconds
	}
	if file.TimeoutSeconds != nil {
		cfg.TimeoutSeconds = *file.TimeoutSeconds
	}
	if file.DiskTimeoutSeconds != nil {
		cfg.DiskTimeoutSeconds = *file.DiskTimeoutSeconds
	}
	if file.Concurrency != nil {
		cfg.Concurrency = *file.Concurrency
	}
	if file.IdleCloseSeconds != nil {
		cfg.IdleCloseSeconds = *file.IdleCloseSeconds
	}
	if file.UnsupportedRecheckSeconds != nil {
		cfg.UnsupportedRecheckSeconds = *file.UnsupportedRecheckSeconds
	}
	if err := validateMonitorConfig(cfg); err != nil {
		return MonitorConfig{}, false, err
	}
	return cfg, changed, nil
}

// toMonitorFileConfig 将运行期监控配置转换为写入 config.yaml 的结构。
func toMonitorFileConfig(cfg MonitorConfig) monitorFileConfig {
	enabled := cfg.Enabled
	interval := cfg.IntervalSeconds
	timeout := cfg.TimeoutSeconds
	diskTimeout := cfg.DiskTimeoutSeconds
	concurrency := cfg.Concurrency
	idleClose := cfg.IdleCloseSeconds
	recheck := cfg.UnsupportedRecheckSeconds
	return monitorFileConfig{
		Enabled:                   &enabled,
		IntervalSeconds:           &interval,
		TimeoutSeconds:            &timeout,
		DiskTimeoutSeconds:        &diskTimeout,
		Concurrency:               &concurrency,
		IdleCloseSeconds:          &idleClose,
		UnsupportedRecheckSeconds: &recheck,
	}
}

// validateMonitorConfig 校验资源监控配置的取值范围。
func validateMonitorConfig(cfg MonitorConfig) error {
	if cfg.IntervalSeconds < MinMonitorIntervalSeconds || cfg.IntervalSeconds > MaxMonitorIntervalSeconds {
		return fmt.Errorf("监控刷新间隔必须在 %d 到 %d 秒之间", MinMonitorIntervalSeconds, MaxMonitorIntervalSeconds)
	}
	if cfg.TimeoutSeconds < MinMonitorTimeoutSeconds || cfg.TimeoutSeconds > MaxMonitorTimeoutSeconds {
		return fmt.Errorf("监控超时时间必须在 %d 到 %d 秒之间", MinMonitorTimeoutSeconds, MaxMonitorTimeoutSeconds)
	}
	if cfg.DiskTimeoutSeconds < MinMonitorDiskTimeoutSeconds || cfg.DiskTimeoutSeconds > MaxMonitorDiskTimeoutSeconds {
		return fmt.Errorf("监控磁盘超时时间必须在 %d 到 %d 秒之间", MinMonitorDiskTimeoutSeconds, MaxMonitorDiskTimeoutSeconds)
	}
	if cfg.Concurrency < MinMonitorConcurrency || cfg.Concurrency > MaxMonitorConcurrency {
		return fmt.Errorf("监控并发数必须在 %d 到 %d 之间", MinMonitorConcurrency, MaxMonitorConcurrency)
	}
	if cfg.IdleCloseSeconds < MinMonitorIdleCloseSeconds || cfg.IdleCloseSeconds > MaxMonitorIdleCloseSeconds {
		return fmt.Errorf("监控空闲回收时间必须在 %d 到 %d 秒之间", MinMonitorIdleCloseSeconds, MaxMonitorIdleCloseSeconds)
	}
	if cfg.UnsupportedRecheckSeconds != 0 &&
		(cfg.UnsupportedRecheckSeconds < MinMonitorUnsupportedRecheckSeconds || cfg.UnsupportedRecheckSeconds > MaxMonitorUnsupportedRecheckSeconds) {
		return fmt.Errorf("不支持服务器复检周期必须为 0（关闭）或在 %d 到 %d 秒之间", MinMonitorUnsupportedRecheckSeconds, MaxMonitorUnsupportedRecheckSeconds)
	}
	return nil
}

// Config 是运行时的内存配置，聚合服务静态配置与业务数据。
// 持久化时拆分为 config.yaml（Server、Monitor、Log、Terminal、ProjectExchange）与 data.yaml（Users、Projects）。
type Config struct {
	// Server 保存 HTTP 服务配置。
	Server ServerConfig `yaml:"server"`
	// Monitor 保存资源使用率监控配置。
	Monitor MonitorConfig `yaml:"monitor"`
	// Log 保存日志持久化配置。
	Log LogConfig `yaml:"log"`
	// Terminal 保存终端页面配置。
	Terminal TerminalConfig `yaml:"terminal"`
	// ProjectExchange 保存项目迁移包导入导出配置。
	ProjectExchange ProjectExchangeConfig `yaml:"project_exchange"`
	// Users 保存系统的全部登录用户。
	Users []*User `yaml:"users"`
	// Projects 保存系统中的全部项目，每个项目下管理各自的服务器连接配置。
	Projects []*Project `yaml:"projects"`
}

// configFile 是 config.yaml 的持久化结构，只保存可由用户手动维护的静态配置。
type configFile struct {
	Server          ServerConfig          `yaml:"server"`
	Monitor         monitorFileConfig     `yaml:"monitor"`
	Log             LogConfig             `yaml:"log"`
	Terminal        TerminalConfig        `yaml:"terminal"`
	ProjectExchange ProjectExchangeConfig `yaml:"project_exchange"`
	// MonitorConfig 保存 monitor 段补齐默认值并校验后的运行期配置，不参与序列化。
	MonitorConfig MonitorConfig `yaml:"-"`
}

// dataFile 是 data.yaml 的持久化结构，保存由系统自动维护的用户、项目与服务器配置。
type dataFile struct {
	Users    []*User    `yaml:"users"`
	Projects []*Project `yaml:"projects"`
}

// Project 表示一个项目，项目下包含若干服务器连接配置。
type Project struct {
	ID          string `yaml:"id"`
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	// Group 是可选的分组名称，分组本身不单独保存，空值展示为“未分组”。
	Group string `yaml:"group,omitempty"`
	// AllowedUsers 保存允许访问该项目的普通成员用户 ID；管理员始终可以访问全部项目。
	AllowedUsers []string  `yaml:"allowed_users,omitempty"`
	CreatedAt    time.Time `yaml:"created_at"`
	Servers      []*Server `yaml:"servers"`
}

// User 表示项目内的登录用户。
type User struct {
	ID           string    `yaml:"id"`
	Username     string    `yaml:"username"`
	PasswordHash string    `yaml:"password_hash"`
	Role         Role      `yaml:"role"`
	CreatedAt    time.Time `yaml:"created_at"`
}

// IsAdmin 判断用户是否为管理员。
func (u *User) IsAdmin() bool {
	return u != nil && u.Role == RoleAdmin
}

// MaxServerAccounts 是单台服务器允许配置的最大 SSH 登录账号数量。
const MaxServerAccounts = 20

// Server 表示一台 SSH 服务器及其可用的登录账号列表。
// 主机密钥指纹属于服务器（host:port），所有登录账号共享；登录凭据保存在各自的 ServerAccount 中。
type Server struct {
	ID                 string `yaml:"id"`
	Name               string `yaml:"name"`
	Group              string `yaml:"group,omitempty"`
	Host               string `yaml:"host"`
	Port               int    `yaml:"port"`
	HostKeyFingerprint string `yaml:"host_key_fingerprint,omitempty"`
	Description        string `yaml:"description,omitempty"`
	// MonitorEnabled 表示是否为该服务器开启资源监控；nil 表示默认开启。
	MonitorEnabled *bool `yaml:"monitor_enabled,omitempty"`
	// DiskMounts 保存需要统计使用率的磁盘挂载点；为空表示默认统计 "/"。
	DiskMounts       []string         `yaml:"disk_mounts,omitempty"`
	Accounts         []*ServerAccount `yaml:"accounts"`
	DefaultAccountID string           `yaml:"default_account_id"`
	CreatedAt        time.Time        `yaml:"created_at"`
	UpdatedAt        time.Time        `yaml:"updated_at"`
}

// ServerAccount 表示服务器上的一个 SSH 登录账号及其认证凭据。
type ServerAccount struct {
	ID          string    `yaml:"id"`
	Username    string    `yaml:"username"`
	AuthType    AuthType  `yaml:"auth_type"`
	Password    string    `yaml:"password,omitempty"`
	PrivateKey  string    `yaml:"private_key,omitempty"`
	Passphrase  string    `yaml:"passphrase,omitempty"`
	Description string    `yaml:"description,omitempty"`
	CreatedAt   time.Time `yaml:"created_at"`
	UpdatedAt   time.Time `yaml:"updated_at"`
}

// Address 返回账号用于展示的连接地址。
func (a *ServerAccount) Address(server *Server) string {
	if a == nil || server == nil {
		return ""
	}
	return fmt.Sprintf("%s@%s:%d", a.Username, server.Host, server.Port)
}

// HostAddress 返回服务器的主机地址（不含登录用户名）。
func (s *Server) HostAddress() string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf("%s:%d", s.Host, s.Port)
}

// DefaultAccount 返回服务器的默认登录账号，未找到时返回 nil。
func (s *Server) DefaultAccount() *ServerAccount {
	if s == nil {
		return nil
	}
	return s.AccountByID(s.DefaultAccountID)
}

// AccountByID 按账号 ID 查找服务器下的登录账号，未找到时返回 nil。
func (s *Server) AccountByID(accountID string) *ServerAccount {
	if s == nil {
		return nil
	}
	for _, account := range s.Accounts {
		if account != nil && account.ID == accountID {
			return account
		}
	}
	return nil
}

// MaxDiskMounts 是单台服务器允许配置的最大监控挂载点数量。
const MaxDiskMounts = 8

// maxDiskMountBytes 是单个挂载点允许的最大字节长度。
const maxDiskMountBytes = 512

// ServerInput 是创建或修改服务器主机信息时提交的数据，不包含任何登录凭据。
type ServerInput struct {
	Name           string
	Group          string
	Host           string
	Port           int
	Description    string
	MonitorEnabled *bool
	DiskMounts     []string
}

// MonitoringEnabled 判断该服务器是否开启资源监控；未设置时默认开启。
func (s *Server) MonitoringEnabled() bool {
	return s == nil || s.MonitorEnabled == nil || *s.MonitorEnabled
}

// EffectiveDiskMounts 返回服务器生效的监控挂载点列表，未配置时默认为 ["/"]。
func (s *Server) EffectiveDiskMounts() []string {
	if s == nil || len(s.DiskMounts) == 0 {
		return []string{"/"}
	}
	result := make([]string, len(s.DiskMounts))
	copy(result, s.DiskMounts)
	return result
}

// ServerAccountInput 是新增或修改服务器登录账号时提交的数据。
type ServerAccountInput struct {
	Username    string
	AuthType    AuthType
	Password    string
	PrivateKey  string
	Passphrase  string
	Description string
}

// clone 深拷贝配置，避免在读写锁外暴露内部指针。
// 使用手动结构体拷贝替代 YAML 序列化，降低高频读写的 CPU 与内存开销。
func clone(c *Config) *Config {
	if c == nil {
		return nil
	}
	return &Config{
		Server:          cloneServerConfig(c.Server),
		Monitor:         c.Monitor,
		Log:             c.Log,
		Terminal:        c.Terminal,
		ProjectExchange: c.ProjectExchange,
		Users:           cloneUsers(c.Users),
		Projects:        cloneProjects(c.Projects),
	}
}

// cloneServerConfig 深拷贝服务配置（含可信代理切片）。
func cloneServerConfig(cfg ServerConfig) ServerConfig {
	copied := cfg
	if cfg.TrustedProxies != nil {
		copied.TrustedProxies = append([]string(nil), cfg.TrustedProxies...)
	}
	return copied
}

// cloneUser 深拷贝单个用户配置。
func cloneUser(u *User) *User {
	if u == nil {
		return nil
	}
	copied := *u
	return &copied
}

// cloneUsers 深拷贝用户列表。
func cloneUsers(users []*User) []*User {
	if users == nil {
		return nil
	}
	copied := make([]*User, len(users))
	for i, user := range users {
		copied[i] = cloneUser(user)
	}
	return copied
}

// cloneServer 深拷贝单个服务器配置（包含账号列表与凭据）。
func cloneServer(s *Server) *Server {
	if s == nil {
		return nil
	}
	copied := *s
	if s.MonitorEnabled != nil {
		enabled := *s.MonitorEnabled
		copied.MonitorEnabled = &enabled
	}
	if s.DiskMounts != nil {
		copied.DiskMounts = append([]string(nil), s.DiskMounts...)
	}
	if s.Accounts != nil {
		copied.Accounts = make([]*ServerAccount, len(s.Accounts))
		for i, account := range s.Accounts {
			copied.Accounts[i] = cloneServerAccount(account)
		}
	}
	return &copied
}

// cloneServerAccount 深拷贝单个服务器登录账号配置。
func cloneServerAccount(a *ServerAccount) *ServerAccount {
	if a == nil {
		return nil
	}
	copied := *a
	return &copied
}

// cloneProject 深拷贝单个项目配置（包含授权成员列表与服务器列表）。
func cloneProject(project *Project) *Project {
	if project == nil {
		return nil
	}
	copied := *project
	if project.AllowedUsers != nil {
		copied.AllowedUsers = append([]string(nil), project.AllowedUsers...)
	}
	if project.Servers != nil {
		copied.Servers = make([]*Server, len(project.Servers))
		for i, server := range project.Servers {
			copied.Servers[i] = cloneServer(server)
		}
	}
	return &copied
}

// cloneProjects 深拷贝项目列表。
func cloneProjects(projects []*Project) []*Project {
	if projects == nil {
		return nil
	}
	copied := make([]*Project, len(projects))
	for i, project := range projects {
		copied[i] = cloneProject(project)
	}
	return copied
}
