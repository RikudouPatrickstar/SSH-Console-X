package config

import (
	"encoding/json"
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

// 日志配置的默认值。
const (
	// DefaultLogDir 是相对于数据目录的默认日志目录。
	DefaultLogDir = "logs"
	// DefaultLogRetentionDays 是默认的日志保留天数（含当天）。
	DefaultLogRetentionDays = 90
)

// LogConfig 是日志持久化配置，可在配置文件中手动修改，重启服务后生效。
type LogConfig struct {
	// Dir 是日志目录；相对路径基于数据目录解析。
	Dir string `json:"dir" yaml:"dir"`
	// RetentionDays 是按天生成的日志文件最多保留的天数。
	RetentionDays int `json:"retention_days" yaml:"retention_days"`
}

// defaultLogConfig 返回默认日志配置。
func defaultLogConfig() LogConfig {
	return LogConfig{Dir: DefaultLogDir, RetentionDays: DefaultLogRetentionDays}
}

// Config 是持久化到文件的顶层配置。
type Config struct {
	// Version 用于后续配置结构升级；当前版本为 2。
	Version int `json:"version" yaml:"version"`
	// Log 保存日志持久化配置。
	Log LogConfig `json:"log" yaml:"log"`
	// Users 保存系统的全部登录用户。
	Users []*User `json:"users" yaml:"users"`
	// Projects 保存系统中的全部项目，每个项目下管理各自的服务器连接配置。
	Projects []*Project `json:"projects" yaml:"projects"`
}

// Project 表示一个项目，项目下包含若干服务器连接配置。
type Project struct {
	ID          string    `json:"id" yaml:"id"`
	Name        string    `json:"name" yaml:"name"`
	Description string    `json:"description" yaml:"description"`
	CreatedAt   time.Time `json:"created_at" yaml:"created_at"`
	Servers     []*Server `json:"servers" yaml:"servers"`
}

// User 表示项目内的登录用户。
type User struct {
	ID           string    `json:"id" yaml:"id"`
	Username     string    `json:"username" yaml:"username"`
	PasswordHash string    `json:"password_hash" yaml:"password_hash"`
	Role         Role      `json:"role" yaml:"role"`
	CreatedAt    time.Time `json:"created_at" yaml:"created_at"`
}

// IsAdmin 判断用户是否为管理员。
func (u *User) IsAdmin() bool {
	return u != nil && u.Role == RoleAdmin
}

// Server 表示一条 SSH 服务器连接配置。
type Server struct {
	ID                 string    `json:"id" yaml:"id"`
	Name               string    `json:"name" yaml:"name"`
	Host               string    `json:"host" yaml:"host"`
	Port               int       `json:"port" yaml:"port"`
	Username           string    `json:"username" yaml:"username"`
	AuthType           AuthType  `json:"auth_type" yaml:"auth_type"`
	Password           string    `json:"password,omitempty" yaml:"password,omitempty"`
	PrivateKey         string    `json:"private_key,omitempty" yaml:"private_key,omitempty"`
	Passphrase         string    `json:"passphrase,omitempty" yaml:"passphrase,omitempty"`
	HostKeyFingerprint string    `json:"host_key_fingerprint,omitempty" yaml:"host_key_fingerprint,omitempty"`
	Description        string    `json:"description,omitempty" yaml:"description,omitempty"`
	CreatedAt          time.Time `json:"created_at" yaml:"created_at"`
	UpdatedAt          time.Time `json:"updated_at" yaml:"updated_at"`
}

// Address 返回用于展示的主机地址。
func (s *Server) Address() string {
	return fmt.Sprintf("%s@%s:%d", s.Username, s.Host, s.Port)
}

// ServerInput 是创建或修改服务器配置时提交的数据。
type ServerInput struct {
	Name        string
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
func clone(c *Config) (*Config, error) {
	if c == nil {
		return nil, nil
	}
	data, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	var copied Config
	if err := json.Unmarshal(data, &copied); err != nil {
		return nil, err
	}
	return &copied, nil
}
