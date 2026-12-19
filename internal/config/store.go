package config

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"
)

// 常见业务错误，便于 Web 层转换为中文提示。
var (
	ErrNotInitialized     = errors.New("系统尚未初始化")
	ErrAlreadyInitialized = errors.New("系统已经初始化")
	ErrInvalidCredentials = errors.New("用户名或密码错误")
	ErrUserNotFound       = errors.New("用户不存在")
	ErrUsernameExists     = errors.New("用户名已存在")
	ErrProjectNotFound    = errors.New("项目不存在")
	ErrProjectNameExists  = errors.New("项目名称已存在")
	ErrServerNotFound     = errors.New("服务器配置不存在")
	ErrLastAdmin          = errors.New("系统中至少需要保留一名管理员")
)

// 密码哈希使用 bcrypt，默认成本为 10。
const bcryptCost = bcrypt.DefaultCost

// 当前配置文件结构版本。版本 2 起支持多项目，用户改为全局保存。
const configVersion = 2

// 配置文件名。配置文件使用 YAML 格式，旧版 JSON 配置会在启动时自动迁移。
const (
	configFileName       = "config.yaml"
	legacyConfigFileName = "config.json"
)

// configFileHeader 是写入 YAML 配置文件时的说明注释。
const configFileHeader = `# SSH 控制台配置文件
# log.dir 为日志目录（相对路径基于数据目录），log.retention_days 为按天生成的日志文件最多保留天数（含当天）。
# 修改日志配置后需要重启服务生效。
`

// 用于在用户名不存在时执行一次哈希比较，降低时序差异带来的信息泄露。
var dummyPasswordHash, _ = bcrypt.GenerateFromPassword([]byte("用于对齐登录耗时的占位密码"), bcryptCost)

// diskConfig 是读取配置文件时使用的中间结构，兼容旧版单项目配置。
type diskConfig struct {
	Version  int        `json:"version" yaml:"version"`
	Log      LogConfig  `json:"log" yaml:"log"`
	Users    []*User    `json:"users" yaml:"users"`
	Projects []*Project `json:"projects" yaml:"projects"`
	// Project 仅用于兼容读取版本 1 的单项目配置，迁移后不再写回文件。
	Project *legacyProject `json:"project,omitempty" yaml:"project,omitempty"`
}

// legacyProject 是版本 1 配置中的单项目结构。
type legacyProject struct {
	ID          string    `json:"id" yaml:"id"`
	Name        string    `json:"name" yaml:"name"`
	Description string    `json:"description" yaml:"description"`
	CreatedAt   time.Time `json:"created_at" yaml:"created_at"`
	Users       []*User   `json:"users" yaml:"users"`
	Servers     []*Server `json:"servers" yaml:"servers"`
}

// Store 负责配置文件与加密密钥的读写。
// 所有对外方法都返回配置副本，避免调用方直接修改内部状态。
type Store struct {
	mu   sync.RWMutex
	dir  string
	path string
	key  []byte
	cfg  *Config
}

// Open 打开或初始化数据目录。
// 目录结构：config.yaml 保存业务配置与日志配置，secret.key 保存 AES 加密密钥，logs/ 保存日志。
// 若仅存在旧版 config.json，会自动迁移为 config.yaml 并删除旧文件。
func Open(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("数据目录不能为空")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败：%w", err)
	}

	key, err := loadOrCreateKey(filepath.Join(dir, "secret.key"))
	if err != nil {
		return nil, err
	}

	yamlPath := filepath.Join(dir, configFileName)
	jsonPath := filepath.Join(dir, legacyConfigFileName)
	store := &Store{
		dir:  dir,
		path: yamlPath,
		key:  key,
		cfg: &Config{
			Version:  configVersion,
			Log:      defaultLogConfig(),
			Users:    []*User{},
			Projects: []*Project{},
		},
	}

	var disk diskConfig
	fromJSON := false
	data, err := os.ReadFile(yamlPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("读取配置文件失败：%w", err)
		}
		// YAML 配置不存在时尝试读取旧版 JSON 配置进行迁移。
		jsonData, jsonErr := os.ReadFile(jsonPath)
		if jsonErr != nil {
			if errors.Is(jsonErr, os.ErrNotExist) {
				return store, nil
			}
			return nil, fmt.Errorf("读取配置文件失败：%w", jsonErr)
		}
		if len(jsonData) == 0 {
			return store, nil
		}
		if err := json.Unmarshal(jsonData, &disk); err != nil {
			return nil, fmt.Errorf("解析旧版配置文件失败：%w", err)
		}
		fromJSON = true
	} else {
		if len(data) == 0 {
			return store, nil
		}
		if err := yaml.Unmarshal(data, &disk); err != nil {
			return nil, fmt.Errorf("解析配置文件失败：%w", err)
		}
	}

	cfg := &Config{
		Version:  disk.Version,
		Log:      disk.Log,
		Users:    disk.Users,
		Projects: disk.Projects,
	}
	migrated := fromJSON
	// 将旧版单项目配置迁移为多项目结构：项目内的用户提升为全局用户。
	if disk.Project != nil && len(cfg.Projects) == 0 {
		now := disk.Project.CreatedAt
		if now.IsZero() {
			now = time.Now().UTC()
		}
		projectID := disk.Project.ID
		if projectID == "" {
			projectID = newID()
		}
		cfg.Projects = []*Project{{
			ID:          projectID,
			Name:        disk.Project.Name,
			Description: disk.Project.Description,
			CreatedAt:   now,
			Servers:     disk.Project.Servers,
		}}
		for _, user := range disk.Project.Users {
			duplicated := false
			for _, existing := range cfg.Users {
				if existing.ID == user.ID || existing.Username == user.Username {
					duplicated = true
					break
				}
			}
			if !duplicated {
				cfg.Users = append(cfg.Users, user)
			}
		}
		migrated = true
	}
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	if cfg.Version < configVersion {
		cfg.Version = configVersion
		migrated = true
	}
	logChanged, err := normalizeLogConfig(&cfg.Log)
	if err != nil {
		return nil, err
	}
	if logChanged {
		migrated = true
	}
	if cfg.Users == nil {
		cfg.Users = []*User{}
	}
	if cfg.Projects == nil {
		cfg.Projects = []*Project{}
	}
	for _, project := range cfg.Projects {
		if project.Servers == nil {
			project.Servers = []*Server{}
		}
	}

	store.cfg = cfg
	if err := store.decryptSecrets(cfg); err != nil {
		return nil, err
	}

	// 旧版 JSON/单项目配置迁移、补齐日志或版本升级成功后立即按新结构写回 YAML。
	if migrated {
		if err := store.save(cfg); err != nil {
			return nil, fmt.Errorf("保存迁移后的配置失败：%w", err)
		}
		if fromJSON {
			// 迁移完成后移除旧版 JSON 配置，避免继续保留过期副本；删除失败不影响已写入的 YAML。
			_ = os.Remove(jsonPath)
		}
	}
	return store, nil
}

// normalizeLogConfig 校验日志配置并补齐默认值；返回是否做了修改。
func normalizeLogConfig(c *LogConfig) (bool, error) {
	if c.RetentionDays < 0 {
		return false, errors.New("日志保留天数不能小于 0")
	}
	changed := false
	dir := strings.TrimSpace(c.Dir)
	if dir == "" {
		dir = DefaultLogDir
	}
	if dir != c.Dir {
		c.Dir = dir
		changed = true
	}
	if c.RetentionDays == 0 {
		c.RetentionDays = DefaultLogRetentionDays
		changed = true
	}
	return changed, nil
}

// LogConfig 返回当前日志配置副本。
func (s *Store) LogConfig() LogConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Log
}

// ConfigPath 返回配置文件路径，便于日志输出。
func (s *Store) ConfigPath() string {
	return s.path
}

// DataDir 返回数据目录。
func (s *Store) DataDir() string {
	return s.dir
}

// Initialized 判断系统是否已经完成初始化。
func (s *Store) Initialized() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.cfg.Users) > 0
}

// ===== 项目管理 =====

// ListProjects 返回按创建时间排序的项目列表（含服务器配置副本）。
func (s *Store) ListProjects() []*Project {
	s.mu.RLock()
	defer s.mu.RUnlock()
	projects, err := cloneProjects(s.cfg.Projects)
	if err != nil {
		return nil
	}
	sort.Slice(projects, func(i, j int) bool {
		return projects[i].CreatedAt.Before(projects[j].CreatedAt)
	})
	return projects
}

// GetProject 按 ID 查找项目配置。
func (s *Store) GetProject(id string) (*Project, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, project := range s.cfg.Projects {
		if project.ID == id {
			return cloneProject(project)
		}
	}
	return nil, ErrProjectNotFound
}

// Initialize 完成首次初始化：创建现有系统中的首位管理员和首个项目。
func (s *Store) Initialize(name, description, adminUsername, adminPassword string) error {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	adminUsername = strings.TrimSpace(adminUsername)

	if err := validateProjectName(name); err != nil {
		return err
	}
	if err := validateProjectDescription(description); err != nil {
		return err
	}
	if err := validateUsername(adminUsername); err != nil {
		return err
	}
	if err := validatePassword(adminPassword); err != nil {
		return err
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(adminPassword), bcryptCost)
	if err != nil {
		return fmt.Errorf("生成密码哈希失败：%w", err)
	}

	return s.update(func(c *Config) error {
		if len(c.Users) > 0 || len(c.Projects) > 0 {
			return ErrAlreadyInitialized
		}
		now := time.Now().UTC()
		c.Users = []*User{{
			ID:           newID(),
			Username:     adminUsername,
			PasswordHash: string(hash),
			Role:         RoleAdmin,
			CreatedAt:    now,
		}}
		c.Projects = []*Project{{
			ID:          newID(),
			Name:        name,
			Description: description,
			CreatedAt:   now,
			Servers:     []*Server{},
		}}
		return nil
	})
}

// AddProject 新增一个项目。
func (s *Store) AddProject(name, description string) (*Project, error) {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if err := validateProjectName(name); err != nil {
		return nil, err
	}
	if err := validateProjectDescription(description); err != nil {
		return nil, err
	}

	var created *Project
	err := s.update(func(c *Config) error {
		for _, project := range c.Projects {
			if strings.EqualFold(project.Name, name) {
				return ErrProjectNameExists
			}
		}
		created = &Project{
			ID:          newID(),
			Name:        name,
			Description: description,
			CreatedAt:   time.Now().UTC(),
			Servers:     []*Server{},
		}
		c.Projects = append(c.Projects, created)
		return nil
	})
	if err != nil {
		return nil, err
	}
	result := *created
	result.Servers = append([]*Server{}, created.Servers...)
	return &result, nil
}

// UpdateProject 修改指定项目的名称与描述。
func (s *Store) UpdateProject(projectID, name, description string) error {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if err := validateProjectName(name); err != nil {
		return err
	}
	if err := validateProjectDescription(description); err != nil {
		return err
	}
	return s.update(func(c *Config) error {
		target := findProject(c, projectID)
		if target == nil {
			return ErrProjectNotFound
		}
		for _, project := range c.Projects {
			if project.ID != projectID && strings.EqualFold(project.Name, name) {
				return ErrProjectNameExists
			}
		}
		target.Name = name
		target.Description = description
		return nil
	})
}

// DeleteProject 删除指定项目及其下的全部服务器配置。
func (s *Store) DeleteProject(projectID string) error {
	return s.update(func(c *Config) error {
		index := -1
		for i, project := range c.Projects {
			if project.ID == projectID {
				index = i
				break
			}
		}
		if index < 0 {
			return ErrProjectNotFound
		}
		c.Projects = append(c.Projects[:index], c.Projects[index+1:]...)
		return nil
	})
}

// ===== 用户管理 =====

// Authenticate 校验用户名与密码。
func (s *Store) Authenticate(username, password string) (*User, error) {
	username = strings.TrimSpace(username)
	if !s.Initialized() {
		return nil, ErrNotInitialized
	}
	users := s.usersSnapshot()
	var matched *User
	for _, user := range users {
		if user.Username == username {
			matched = user
			break
		}
	}
	if matched == nil {
		// 仍然执行一次哈希比较，避免通过响应时间判断用户是否存在。
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(password))
		return nil, ErrInvalidCredentials
	}
	if err := bcrypt.CompareHashAndPassword([]byte(matched.PasswordHash), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}
	matched.PasswordHash = ""
	return matched, nil
}

// UserByID 按 ID 查找用户。
func (s *Store) UserByID(id string) *User {
	for _, user := range s.usersSnapshot() {
		if user.ID == id {
			user.PasswordHash = ""
			return user
		}
	}
	return nil
}

// UserByUsername 按用户名查找用户。
func (s *Store) UserByUsername(username string) *User {
	for _, user := range s.usersSnapshot() {
		if user.Username == username {
			user.PasswordHash = ""
			return user
		}
	}
	return nil
}

// ListUsers 返回按创建时间排序的用户列表。
func (s *Store) ListUsers() []*User {
	users := s.usersSnapshot()
	sort.Slice(users, func(i, j int) bool {
		return users[i].CreatedAt.Before(users[j].CreatedAt)
	})
	for _, user := range users {
		user.PasswordHash = ""
	}
	return users
}

// AddUser 新增用户。用户名在系统内全局唯一。
func (s *Store) AddUser(username, password string, role Role) (*User, error) {
	username = strings.TrimSpace(username)
	if err := validateUsername(username); err != nil {
		return nil, err
	}
	if err := validatePassword(password); err != nil {
		return nil, err
	}
	if !role.Valid() {
		return nil, errors.New("用户角色不合法")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return nil, fmt.Errorf("生成密码哈希失败：%w", err)
	}

	var created *User
	err = s.update(func(c *Config) error {
		for _, user := range c.Users {
			if user.Username == username {
				return ErrUsernameExists
			}
		}
		created = &User{
			ID:           newID(),
			Username:     username,
			PasswordHash: string(hash),
			Role:         role,
			CreatedAt:    time.Now().UTC(),
		}
		c.Users = append(c.Users, created)
		return nil
	})
	if err != nil {
		return nil, err
	}
	result := *created
	result.PasswordHash = ""
	return &result, nil
}

// ResetPassword 重置指定用户的密码。
func (s *Store) ResetPassword(userID, password string) error {
	if err := validatePassword(password); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return fmt.Errorf("生成密码哈希失败：%w", err)
	}
	return s.update(func(c *Config) error {
		for _, user := range c.Users {
			if user.ID == userID {
				user.PasswordHash = string(hash)
				return nil
			}
		}
		return ErrUserNotFound
	})
}

// SetUserRole 修改用户角色，并保证至少保留一名管理员。
func (s *Store) SetUserRole(userID string, role Role) error {
	if !role.Valid() {
		return errors.New("用户角色不合法")
	}
	return s.update(func(c *Config) error {
		for _, user := range c.Users {
			if user.ID != userID {
				continue
			}
			if user.Role == RoleAdmin && role != RoleAdmin && countAdmins(c.Users) <= 1 {
				return ErrLastAdmin
			}
			user.Role = role
			return nil
		}
		return ErrUserNotFound
	})
}

// DeleteUser 删除用户，并保证至少保留一名管理员。
func (s *Store) DeleteUser(userID string) error {
	return s.update(func(c *Config) error {
		index := -1
		for i, user := range c.Users {
			if user.ID == userID {
				index = i
				break
			}
		}
		if index < 0 {
			return ErrUserNotFound
		}
		if c.Users[index].Role == RoleAdmin && countAdmins(c.Users) <= 1 {
			return ErrLastAdmin
		}
		c.Users = append(c.Users[:index], c.Users[index+1:]...)
		return nil
	})
}

// ===== 服务器管理（按项目隔离） =====

// ListServers 返回指定项目下按名称排序的服务器配置列表。
func (s *Store) ListServers(projectID string) ([]*Server, error) {
	project, err := s.GetProject(projectID)
	if err != nil {
		return nil, err
	}
	servers := project.Servers
	sort.Slice(servers, func(i, j int) bool {
		return strings.ToLower(servers[i].Name) < strings.ToLower(servers[j].Name)
	})
	return servers, nil
}

// GetServer 按项目 ID 与服务器 ID 查找服务器配置。
func (s *Store) GetServer(projectID, id string) (*Server, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	project := findProject(s.cfg, projectID)
	if project == nil {
		return nil, ErrProjectNotFound
	}
	for _, server := range project.Servers {
		if server.ID == id {
			copied := *server
			return &copied, nil
		}
	}
	return nil, ErrServerNotFound
}

// CreateServer 在指定项目下新增服务器配置。
func (s *Store) CreateServer(projectID string, input ServerInput) (*Server, error) {
	normalized, err := normalizeServerInput(input)
	if err != nil {
		return nil, err
	}
	var created *Server
	err = s.update(func(c *Config) error {
		project := findProject(c, projectID)
		if project == nil {
			return ErrProjectNotFound
		}
		now := time.Now().UTC()
		created = &Server{
			ID:          newID(),
			Name:        normalized.Name,
			Host:        normalized.Host,
			Port:        normalized.Port,
			Username:    normalized.Username,
			AuthType:    normalized.AuthType,
			Password:    normalized.Password,
			PrivateKey:  normalized.PrivateKey,
			Passphrase:  normalized.Passphrase,
			Description: normalized.Description,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		project.Servers = append(project.Servers, created)
		return nil
	})
	if err != nil {
		return nil, err
	}
	result := *created
	return &result, nil
}

// UpdateServer 修改指定项目下的服务器配置。
// 调用方需要自行处理“留空表示保持原密钥”的逻辑。
func (s *Store) UpdateServer(projectID, id string, input ServerInput) (*Server, error) {
	normalized, err := normalizeServerInput(input)
	if err != nil {
		return nil, err
	}
	var updated *Server
	err = s.update(func(c *Config) error {
		project := findProject(c, projectID)
		if project == nil {
			return ErrProjectNotFound
		}
		for _, server := range project.Servers {
			if server.ID != id {
				continue
			}
			server.Name = normalized.Name
			server.Host = normalized.Host
			server.Port = normalized.Port
			server.Username = normalized.Username
			server.AuthType = normalized.AuthType
			server.Password = normalized.Password
			server.PrivateKey = normalized.PrivateKey
			server.Passphrase = normalized.Passphrase
			server.Description = normalized.Description
			server.UpdatedAt = time.Now().UTC()
			updated = server
			break
		}
		if updated == nil {
			return ErrServerNotFound
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	result := *updated
	return &result, nil
}

// DeleteServer 删除指定项目下的服务器配置。
func (s *Store) DeleteServer(projectID, id string) error {
	return s.update(func(c *Config) error {
		project := findProject(c, projectID)
		if project == nil {
			return ErrProjectNotFound
		}
		index := -1
		for i, server := range project.Servers {
			if server.ID == id {
				index = i
				break
			}
		}
		if index < 0 {
			return ErrServerNotFound
		}
		project.Servers = append(project.Servers[:index], project.Servers[index+1:]...)
		return nil
	})
}

// SetHostKeyFingerprint 记录指定服务器首次连接时信任的主机密钥指纹。
func (s *Store) SetHostKeyFingerprint(projectID, serverID, fingerprint string) error {
	return s.update(func(c *Config) error {
		project := findProject(c, projectID)
		if project == nil {
			return ErrProjectNotFound
		}
		for _, server := range project.Servers {
			if server.ID == serverID {
				server.HostKeyFingerprint = fingerprint
				return nil
			}
		}
		return ErrServerNotFound
	})
}

// ClearHostKeyFingerprint 清除已信任的主机密钥指纹，下次连接时重新信任。
func (s *Store) ClearHostKeyFingerprint(projectID, serverID string) error {
	return s.SetHostKeyFingerprint(projectID, serverID, "")
}

// ===== 内部实现 =====

// usersSnapshot 返回包含密码哈希的用户列表副本，仅供内部鉴权与查询使用。
func (s *Store) usersSnapshot() []*User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	data, err := json.Marshal(s.cfg.Users)
	if err != nil {
		return nil
	}
	var users []*User
	if err := json.Unmarshal(data, &users); err != nil {
		return nil
	}
	return users
}

// findProject 在指定配置中按 ID 查找项目。
func findProject(c *Config, projectID string) *Project {
	for _, project := range c.Projects {
		if project.ID == projectID {
			return project
		}
	}
	return nil
}

// cloneProject 深拷贝单个项目配置。
func cloneProject(project *Project) (*Project, error) {
	data, err := json.Marshal(project)
	if err != nil {
		return nil, err
	}
	var copied Project
	if err := json.Unmarshal(data, &copied); err != nil {
		return nil, err
	}
	return &copied, nil
}

// cloneProjects 深拷贝项目列表。
func cloneProjects(projects []*Project) ([]*Project, error) {
	data, err := json.Marshal(projects)
	if err != nil {
		return nil, err
	}
	var copied []*Project
	if err := json.Unmarshal(data, &copied); err != nil {
		return nil, err
	}
	return copied, nil
}

// update 在配置副本上执行修改，写入磁盘成功后才替换内存状态。
func (s *Store) update(fn func(*Config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	next, err := clone(s.cfg)
	if err != nil {
		return fmt.Errorf("复制配置失败：%w", err)
	}
	if next == nil {
		next = &Config{Version: configVersion, Users: []*User{}, Projects: []*Project{}}
	}
	if err := fn(next); err != nil {
		return err
	}
	if err := s.save(next); err != nil {
		return err
	}
	s.cfg = next
	return nil
}

// save 将配置加密后以 YAML 格式原子写入磁盘。
func (s *Store) save(c *Config) error {
	disk, err := clone(c)
	if err != nil {
		return fmt.Errorf("复制配置失败：%w", err)
	}
	if err := s.encryptSecrets(disk); err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString(configFileHeader)
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(disk); err != nil {
		return fmt.Errorf("序列化配置失败：%w", err)
	}
	if err := encoder.Close(); err != nil {
		return fmt.Errorf("序列化配置失败：%w", err)
	}
	data := buf.Bytes()

	tmp, err := os.CreateTemp(s.dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时配置文件失败：%w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("设置临时配置文件权限失败：%w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("写入临时配置文件失败：%w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("同步临时配置文件失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时配置文件失败：%w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("替换配置文件失败：%w", err)
	}
	return nil
}

// encryptSecrets 在写入磁盘前加密敏感字段。
func (s *Store) encryptSecrets(c *Config) error {
	for _, project := range c.Projects {
		for _, server := range project.Servers {
			var err error
			if server.Password, err = encryptSecret(s.key, server.Password); err != nil {
				return fmt.Errorf("加密服务器密码失败：%w", err)
			}
			if server.PrivateKey, err = encryptSecret(s.key, server.PrivateKey); err != nil {
				return fmt.Errorf("加密服务器私钥失败：%w", err)
			}
			if server.Passphrase, err = encryptSecret(s.key, server.Passphrase); err != nil {
				return fmt.Errorf("加密私钥口令失败：%w", err)
			}
		}
	}
	return nil
}

// decryptSecrets 在读取配置后解密敏感字段。
func (s *Store) decryptSecrets(c *Config) error {
	for _, project := range c.Projects {
		for _, server := range project.Servers {
			var err error
			if server.Password, err = decryptSecret(s.key, server.Password); err != nil {
				return fmt.Errorf("解密服务器“%s”的密码失败：%w", server.Name, err)
			}
			if server.PrivateKey, err = decryptSecret(s.key, server.PrivateKey); err != nil {
				return fmt.Errorf("解密服务器“%s”的私钥失败：%w", server.Name, err)
			}
			if server.Passphrase, err = decryptSecret(s.key, server.Passphrase); err != nil {
				return fmt.Errorf("解密服务器“%s”的私钥口令失败：%w", server.Name, err)
			}
		}
	}
	return nil
}

// normalizeServerInput 校验并整理服务器配置输入。
func normalizeServerInput(input ServerInput) (ServerInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.Host = strings.TrimSpace(input.Host)
	input.Username = strings.TrimSpace(input.Username)
	input.Description = strings.TrimSpace(input.Description)

	if input.Name == "" {
		return input, errors.New("服务器名称不能为空")
	}
	if len([]rune(input.Name)) > 64 {
		return input, errors.New("服务器名称不能超过 64 个字符")
	}
	if input.Host == "" {
		return input, errors.New("主机地址不能为空")
	}
	if len([]rune(input.Host)) > 255 {
		return input, errors.New("主机地址不能超过 255 个字符")
	}
	if strings.ContainsAny(input.Host, " \t\r\n") {
		return input, errors.New("主机地址不能包含空白字符")
	}
	if input.Port == 0 {
		input.Port = 22
	}
	if input.Port < 1 || input.Port > 65535 {
		return input, errors.New("端口号必须在 1 到 65535 之间")
	}
	if input.Username == "" {
		return input, errors.New("SSH 登录用户名不能为空")
	}
	if !input.AuthType.Valid() {
		return input, errors.New("认证方式不合法")
	}
	if input.AuthType == AuthPassword && input.Password == "" {
		return input, errors.New("使用密码认证时必须填写密码")
	}
	if input.AuthType == AuthPrivateKey && strings.TrimSpace(input.PrivateKey) == "" {
		return input, errors.New("使用私钥认证时必须填写私钥内容")
	}
	if len([]rune(input.Description)) > 500 {
		return input, errors.New("备注不能超过 500 个字符")
	}
	return input, nil
}

// validateProjectName 校验项目名称。
func validateProjectName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("项目名称不能为空")
	}
	if len([]rune(name)) > 64 {
		return errors.New("项目名称不能超过 64 个字符")
	}
	return nil
}

// validateProjectDescription 校验项目描述长度。
func validateProjectDescription(description string) error {
	if len([]rune(description)) > 500 {
		return errors.New("项目描述不能超过 500 个字符")
	}
	return nil
}

// validateUsername 校验用户名：支持中英文、数字、下划线、点与短横线。
func validateUsername(username string) error {
	runes := []rune(username)
	if len(runes) < 3 || len(runes) > 32 {
		return errors.New("用户名长度必须在 3 到 32 个字符之间")
	}
	for i, r := range runes {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			continue
		}
		if i > 0 && (r == '.' || r == '-') {
			continue
		}
		return errors.New("用户名只能包含中英文、数字、下划线，且点与短横线不能出现在开头")
	}
	return nil
}

// validatePassword 校验密码强度。
func validatePassword(password string) error {
	if len([]rune(password)) < 6 {
		return errors.New("密码长度不能少于 6 个字符")
	}
	if len([]rune(password)) > 128 {
		return errors.New("密码长度不能超过 128 个字符")
	}
	return nil
}

// countAdmins 统计管理员数量。
func countAdmins(users []*User) int {
	count := 0
	for _, user := range users {
		if user.Role == RoleAdmin {
			count++
		}
	}
	return count
}

// newID 生成随机 ID。
func newID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand 在现代系统上几乎不会失败，这里使用时间戳兜底。
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}
