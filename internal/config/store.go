package config

import (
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
)

// 常见业务错误，便于 Web 层转换为中文提示。
var (
	ErrNotInitialized     = errors.New("项目尚未初始化")
	ErrAlreadyInitialized = errors.New("项目已经初始化")
	ErrInvalidCredentials = errors.New("用户名或密码错误")
	ErrUserNotFound       = errors.New("用户不存在")
	ErrUsernameExists     = errors.New("用户名已存在")
	ErrServerNotFound     = errors.New("服务器配置不存在")
	ErrLastAdmin          = errors.New("项目中至少需要保留一名管理员")
	ErrInvalidCurrentPass = errors.New("当前密码不正确")
)

// 密码哈希使用 bcrypt，默认成本为 10。
const bcryptCost = bcrypt.DefaultCost

// 用于在用户名不存在时执行一次哈希比较，降低时序差异带来的信息泄露。
var dummyPasswordHash, _ = bcrypt.GenerateFromPassword([]byte("用于对齐登录耗时的占位密码"), bcryptCost)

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
// 目录结构：config.json 保存业务配置，secret.key 保存 AES 加密密钥。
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

	store := &Store{
		dir:  dir,
		path: filepath.Join(dir, "config.json"),
		key:  key,
		cfg:  &Config{Version: 1},
	}

	data, err := os.ReadFile(store.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return store, nil
		}
		return nil, fmt.Errorf("读取配置文件失败：%w", err)
	}
	if len(data) == 0 {
		return store, nil
	}
	if err := json.Unmarshal(data, store.cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件失败：%w", err)
	}
	if store.cfg.Version == 0 {
		store.cfg.Version = 1
	}
	if store.cfg.Project != nil {
		if store.cfg.Project.Users == nil {
			store.cfg.Project.Users = []*User{}
		}
		if store.cfg.Project.Servers == nil {
			store.cfg.Project.Servers = []*Server{}
		}
		if err := store.decryptSecrets(store.cfg); err != nil {
			return nil, err
		}
	}
	return store, nil
}

// ConfigPath 返回配置文件路径，便于日志输出。
func (s *Store) ConfigPath() string {
	return s.path
}

// DataDir 返回数据目录。
func (s *Store) DataDir() string {
	return s.dir
}

// HasProject 判断项目是否已经初始化。
func (s *Store) HasProject() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Project != nil
}

// Project 返回项目副本；尚未初始化时返回 nil。
func (s *Store) Project() *Project {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Project == nil {
		return nil
	}
	copied, err := clone(s.cfg)
	if err != nil || copied.Project == nil {
		return nil
	}
	return copied.Project
}

// UpdateProject 修改项目名称与描述。
func (s *Store) UpdateProject(name, description string) error {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if err := validateProjectName(name); err != nil {
		return err
	}
	if len([]rune(description)) > 500 {
		return errors.New("项目描述不能超过 500 个字符")
	}
	return s.update(func(c *Config) error {
		if c.Project == nil {
			return ErrNotInitialized
		}
		c.Project.Name = name
		c.Project.Description = description
		return nil
	})
}

// CreateProject 完成首次初始化：创建项目与首位管理员。
func (s *Store) CreateProject(name, description, adminUsername, adminPassword string) error {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	adminUsername = strings.TrimSpace(adminUsername)

	if err := validateProjectName(name); err != nil {
		return err
	}
	if len([]rune(description)) > 500 {
		return errors.New("项目描述不能超过 500 个字符")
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
		if c.Project != nil {
			return ErrAlreadyInitialized
		}
		now := time.Now().UTC()
		c.Project = &Project{
			ID:          newID(),
			Name:        name,
			Description: description,
			CreatedAt:   now,
			Users: []*User{{
				ID:           newID(),
				Username:     adminUsername,
				PasswordHash: string(hash),
				Role:         RoleAdmin,
				CreatedAt:    now,
			}},
			Servers: []*Server{},
		}
		return nil
	})
}

// Authenticate 校验用户名与密码。
func (s *Store) Authenticate(username, password string) (*User, error) {
	username = strings.TrimSpace(username)
	project := s.Project()
	if project == nil {
		return nil, ErrNotInitialized
	}
	var matched *User
	for _, user := range project.Users {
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
	project := s.Project()
	if project == nil {
		return nil
	}
	for _, user := range project.Users {
		if user.ID == id {
			user.PasswordHash = ""
			return user
		}
	}
	return nil
}

// UserByUsername 按用户名查找用户。
func (s *Store) UserByUsername(username string) *User {
	project := s.Project()
	if project == nil {
		return nil
	}
	for _, user := range project.Users {
		if user.Username == username {
			user.PasswordHash = ""
			return user
		}
	}
	return nil
}

// ListUsers 返回按创建时间排序的用户列表。
func (s *Store) ListUsers() []*User {
	project := s.Project()
	if project == nil {
		return nil
	}
	users := project.Users
	sort.Slice(users, func(i, j int) bool {
		return users[i].CreatedAt.Before(users[j].CreatedAt)
	})
	for _, user := range users {
		user.PasswordHash = ""
	}
	return users
}

// AddUser 在项目中新增用户。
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
		if c.Project == nil {
			return ErrNotInitialized
		}
		for _, user := range c.Project.Users {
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
		c.Project.Users = append(c.Project.Users, created)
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
		if c.Project == nil {
			return ErrNotInitialized
		}
		for _, user := range c.Project.Users {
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
		if c.Project == nil {
			return ErrNotInitialized
		}
		for _, user := range c.Project.Users {
			if user.ID != userID {
				continue
			}
			if user.Role == RoleAdmin && role != RoleAdmin && countAdmins(c.Project) <= 1 {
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
		if c.Project == nil {
			return ErrNotInitialized
		}
		index := -1
		for i, user := range c.Project.Users {
			if user.ID == userID {
				index = i
				break
			}
		}
		if index < 0 {
			return ErrUserNotFound
		}
		if c.Project.Users[index].Role == RoleAdmin && countAdmins(c.Project) <= 1 {
			return ErrLastAdmin
		}
		c.Project.Users = append(c.Project.Users[:index], c.Project.Users[index+1:]...)
		return nil
	})
}

// ListServers 返回按名称排序的服务器配置列表。
func (s *Store) ListServers() []*Server {
	project := s.Project()
	if project == nil {
		return nil
	}
	servers := project.Servers
	sort.Slice(servers, func(i, j int) bool {
		return strings.ToLower(servers[i].Name) < strings.ToLower(servers[j].Name)
	})
	return servers
}

// GetServer 按 ID 查找服务器配置。
func (s *Store) GetServer(id string) (*Server, error) {
	project := s.Project()
	if project == nil {
		return nil, ErrNotInitialized
	}
	for _, server := range project.Servers {
		if server.ID == id {
			return server, nil
		}
	}
	return nil, ErrServerNotFound
}

// CreateServer 新增服务器配置。
func (s *Store) CreateServer(input ServerInput) (*Server, error) {
	normalized, err := normalizeServerInput(input)
	if err != nil {
		return nil, err
	}
	var created *Server
	err = s.update(func(c *Config) error {
		if c.Project == nil {
			return ErrNotInitialized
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
		c.Project.Servers = append(c.Project.Servers, created)
		return nil
	})
	if err != nil {
		return nil, err
	}
	result := *created
	return &result, nil
}

// UpdateServer 修改服务器配置。
// 调用方需要自行处理“留空表示保持原密钥”的逻辑。
func (s *Store) UpdateServer(id string, input ServerInput) (*Server, error) {
	normalized, err := normalizeServerInput(input)
	if err != nil {
		return nil, err
	}
	var updated *Server
	err = s.update(func(c *Config) error {
		if c.Project == nil {
			return ErrNotInitialized
		}
		for _, server := range c.Project.Servers {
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

// DeleteServer 删除服务器配置。
func (s *Store) DeleteServer(id string) error {
	return s.update(func(c *Config) error {
		if c.Project == nil {
			return ErrNotInitialized
		}
		index := -1
		for i, server := range c.Project.Servers {
			if server.ID == id {
				index = i
				break
			}
		}
		if index < 0 {
			return ErrServerNotFound
		}
		c.Project.Servers = append(c.Project.Servers[:index], c.Project.Servers[index+1:]...)
		return nil
	})
}

// SetHostKeyFingerprint 记录首次连接时信任的主机密钥指纹。
func (s *Store) SetHostKeyFingerprint(serverID, fingerprint string) error {
	return s.update(func(c *Config) error {
		if c.Project == nil {
			return ErrNotInitialized
		}
		for _, server := range c.Project.Servers {
			if server.ID == serverID {
				server.HostKeyFingerprint = fingerprint
				return nil
			}
		}
		return ErrServerNotFound
	})
}

// ClearHostKeyFingerprint 清除已信任的主机密钥指纹，下次连接时重新信任。
func (s *Store) ClearHostKeyFingerprint(serverID string) error {
	return s.SetHostKeyFingerprint(serverID, "")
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
		next = &Config{Version: 1}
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

// save 将配置加密后原子写入磁盘。
func (s *Store) save(c *Config) error {
	disk, err := clone(c)
	if err != nil {
		return fmt.Errorf("复制配置失败：%w", err)
	}
	if err := s.encryptSecrets(disk); err != nil {
		return err
	}
	data, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化配置失败：%w", err)
	}
	data = append(data, '\n')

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
	if c.Project == nil {
		return nil
	}
	for _, server := range c.Project.Servers {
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
	return nil
}

// decryptSecrets 在读取配置后解密敏感字段。
func (s *Store) decryptSecrets(c *Config) error {
	if c.Project == nil {
		return nil
	}
	for _, server := range c.Project.Servers {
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
	if len([]rune(password)) < 8 {
		return errors.New("密码长度不能少于 8 个字符")
	}
	if len([]rune(password)) > 128 {
		return errors.New("密码长度不能超过 128 个字符")
	}
	return nil
}

// countAdmins 统计管理员数量。
func countAdmins(project *Project) int {
	count := 0
	for _, user := range project.Users {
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
