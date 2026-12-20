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
	// DefaultServerPort 是服务默认监听端口。
	DefaultServerPort = 8080
	// DefaultLogDir 是默认日志目录名，位于数据目录同一级（即其上一级目录中）。
	DefaultLogDir = "logs"
	// DefaultLogRetentionDays 是默认的日志保留天数（含当天）。
	DefaultLogRetentionDays = 90
	// DefaultTerminalMaxTabs 是终端页面默认同时打开的最大标签数。
	DefaultTerminalMaxTabs = 8
	// MaxTerminalMaxTabs 是终端页面同时打开的最大标签数上限。
	MaxTerminalMaxTabs = 15
	// DefaultTerminalMaxUploadSizeMB 是终端文件传输默认的单文件上传大小上限（单位：MB）。
	DefaultTerminalMaxUploadSizeMB = 500
	// DefaultProjectExchangeMaxPackageMB 是项目迁移包默认允许的最大大小（单位：MB）。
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

// AuthConfig 是登录与认证防爆破限流配置，可在配置文件中手动修改，重启服务后生效。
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

// ServerConfig 是 HTTP 服务配置，可在配置文件中手动修改，重启服务后生效。
type ServerConfig struct {
	// Port 是 HTTP 服务监听端口，取值范围 1 到 65535。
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

// LogConfig 是日志持久化配置，可在配置文件中手动修改，重启服务后生效。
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

// TerminalConfig 是终端页面配置，可在配置文件中手动修改，重启服务后生效。
type TerminalConfig struct {
	// MaxTabs 是终端页面一次最多同时打开的服务器标签数。
	MaxTabs int `yaml:"max_tabs"`
	// MaxUploadSizeMB 是终端文件传输允许上传的单个文件最大大小（单位：MB）。
	MaxUploadSizeMB int `yaml:"max_upload_size_mb"`
}

// defaultTerminalConfig 返回默认终端配置。
func defaultTerminalConfig() TerminalConfig {
	return TerminalConfig{
		MaxTabs:         DefaultTerminalMaxTabs,
		MaxUploadSizeMB: DefaultTerminalMaxUploadSizeMB,
	}
}

// ProjectExchangeConfig 是项目迁移包导入导出配置，可在配置文件中手动修改，重启服务后生效。
type ProjectExchangeConfig struct {
	// MaxPackageMB 是允许导入的项目迁移包最大大小（单位：MB）。
	MaxPackageMB int `yaml:"max_package_mb"`
}

// defaultProjectExchangeConfig 返回默认项目迁移包配置。
func defaultProjectExchangeConfig() ProjectExchangeConfig {
	return ProjectExchangeConfig{MaxPackageMB: DefaultProjectExchangeMaxPackageMB}
}

// Config 是运行时的内存配置，聚合服务静态配置与业务数据。
// 持久化时拆分为 config.yaml（Server、Log、Terminal）与 data.yaml（Users、Projects）。
type Config struct {
	// Server 保存 HTTP 服务配置。
	Server ServerConfig `yaml:"server"`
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
	Log             LogConfig             `yaml:"log"`
	Terminal        TerminalConfig        `yaml:"terminal"`
	ProjectExchange ProjectExchangeConfig `yaml:"project_exchange"`
}

// dataFile 是 data.yaml 的持久化结构，保存由系统自动维护的用户、项目与服务器配置。
type dataFile struct {
	Users    []*User    `yaml:"users"`
	Projects []*Project `yaml:"projects"`
}

// legacyConfigFile 用于读取旧版将业务数据合并保存在 config.yaml 中的配置。
type legacyConfigFile struct {
	Server          ServerConfig          `yaml:"server"`
	Log             LogConfig             `yaml:"log"`
	Terminal        TerminalConfig        `yaml:"terminal"`
	ProjectExchange ProjectExchangeConfig `yaml:"project_exchange"`
	Users           []*User               `yaml:"users"`
	Projects        []*Project            `yaml:"projects"`
}

// Project 表示一个项目，项目下包含若干服务器连接配置。
type Project struct {
	ID          string `yaml:"id"`
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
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

// Server 表示一条 SSH 服务器连接配置。
type Server struct {
	ID                 string    `yaml:"id"`
	Name               string    `yaml:"name"`
	Group              string    `yaml:"group,omitempty"`
	Host               string    `yaml:"host"`
	Port               int       `yaml:"port"`
	Username           string    `yaml:"username"`
	AuthType           AuthType  `yaml:"auth_type"`
	Password           string    `yaml:"password,omitempty"`
	PrivateKey         string    `yaml:"private_key,omitempty"`
	Passphrase         string    `yaml:"passphrase,omitempty"`
	HostKeyFingerprint string    `yaml:"host_key_fingerprint,omitempty"`
	Description        string    `yaml:"description,omitempty"`
	CreatedAt          time.Time `yaml:"created_at"`
	UpdatedAt          time.Time `yaml:"updated_at"`
}

// Address 返回用于展示的主机地址。
func (s *Server) Address() string {
	return fmt.Sprintf("%s@%s:%d", s.Username, s.Host, s.Port)
}

// ServerInput 是创建或修改服务器配置时提交的数据。
type ServerInput struct {
	Name        string
	Group       string
	Host        string
	Port        int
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

// cloneServer 深拷贝单个服务器配置。
func cloneServer(s *Server) *Server {
	if s == nil {
		return nil
	}
	copied := *s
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
