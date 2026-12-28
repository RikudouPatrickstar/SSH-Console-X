package config

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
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
	ErrNotInitialized        = errors.New("系统尚未初始化")
	ErrAlreadyInitialized    = errors.New("系统已经初始化")
	ErrInvalidCredentials    = errors.New("用户名或密码错误")
	ErrUserNotFound          = errors.New("用户不存在")
	ErrUsernameExists        = errors.New("用户名已存在")
	ErrProjectNotFound       = errors.New("项目不存在")
	ErrProjectNameExists     = errors.New("项目名称已存在")
	ErrServerNotFound        = errors.New("服务器配置不存在")
	ErrAccountNotFound       = errors.New("服务器登录账号不存在")
	ErrLastAccount           = errors.New("服务器至少需要保留一个登录账号")
	ErrDeleteDefaultAccount  = errors.New("不能删除当前默认账号，请先将其他账号设为默认并保存")
	ErrAccountUsernameExists = errors.New("该服务器下已存在相同 SSH 用户名的账号")
	ErrServerGroupNotFound   = errors.New("分组不存在或没有服务器")
	ErrProjectGroupNotFound  = errors.New("分组不存在或没有项目")
	ErrLastAdmin             = errors.New("系统中至少需要保留一名管理员")
)

// 密码哈希使用 bcrypt，默认成本为 10。
const bcryptCost = bcrypt.DefaultCost

// maxPasswordBytes 是 bcrypt 支持的最大密码字节数，超过该长度会在哈希阶段失败。
const maxPasswordBytes = 72

// 配置与业务数据统一使用 YAML 格式，分别保存到两个独立文件。
const (
	// configFileName 保存服务、日志与终端等静态配置，可由用户手动修改。
	configFileName = "config.yaml"
	// dataFileName 保存用户、项目与服务器等业务数据，由系统自动维护。
	dataFileName = "data.yaml"
)

// configFileHeader 是写入 config.yaml 时的说明注释。
const configFileHeader = `# SSH控制台-X 配置文件
# 以下配置支持通过 config.yaml.new 触发配置热加载。server.port 与 log.* 只保存并在重启后生效，
# server.trusted_proxies、server.auth.*、monitor.*、terminal.* 与 project_exchange.* 热加载后立即生效。
# server.port 为 HTTP 服务监听端口（1-65535），修改后需要重启服务生效。
# server.trusted_proxies 为可信反向代理的 IP 或 CIDR 列表（例如 ["127.0.0.1", "::1"]），留空时仅使用直连 IP。
# server.auth.login_* 为登录与修改密码防爆破限流参数，热加载后立即按新参数重建限流器。
# monitor.enabled 为资源使用率监控全局开关，默认 true。
# monitor.interval_seconds 为采集刷新间隔（2-300 秒，默认 5）。
# monitor.timeout_seconds 为建连与系统指标读取超时（1-60 秒，默认 10）。
# monitor.disk_timeout_seconds 为单个挂载点 df 超时（1-30 秒，默认 3）。
# monitor.concurrency 为并发探测服务器数量（1-64，默认 10）。
# monitor.idle_close_seconds 为无页面查看后回收监控连接的等待时间（10-3600 秒，默认 60）。
# monitor.unsupported_recheck_seconds 为不支持服务器的兜底复检周期（0 关闭，或 60-604800 秒，默认 86400）。
# log.dir 为日志目录（相对路径基于数据目录的上一级目录解析，与数据目录同级），修改后需要重启服务生效。
# log.retention_days 为按天生成的日志文件最多保留天数（含当天），修改后需要重启服务生效。
# terminal.max_tabs 为终端页面一次最多同时打开的服务器标签数（1-30），热加载后立即生效。
# terminal.max_upload_size_mb 为终端文件传输允许上传的单个文件最大大小（MiB，默认 500），热加载后立即生效。
# project_exchange.max_package_mb 为项目迁移包 .scx-proj 允许的最大大小（MiB，默认 16），热加载后立即生效。
# 用户、项目与服务器配置保存在同目录的 data.yaml 中，由系统自动维护，修改后可通过 data.yaml.new 热加载。
`

// dataFileHeader 是写入 data.yaml 时的说明注释。
const dataFileHeader = `# SSH控制台-X 业务数据文件
# 由系统自动维护，建议通过网页管理用户、项目与服务器配置。
# 服务器各登录账号的密码、私钥与私钥口令均加密保存，请与 secret.key 一起备份。
`

// 用于在用户名不存在时执行一次哈希比较，降低时序差异带来的信息泄露。
var dummyPasswordHash, _ = bcrypt.GenerateFromPassword([]byte("用于对齐登录耗时的占位密码"), bcryptCost)

// Store 负责配置文件、业务数据文件与加密密钥的读写。
// 所有对外方法都返回配置副本，避免调用方直接修改内部状态。
type Store struct {
	mu       sync.RWMutex
	dir      string
	path     string
	dataPath string
	key      []byte
	cfg      *Config
	// configExisted 记录打开存储时 config.yaml 是否已经存在，用于首次启动自动选择可用端口。
	configExisted bool
	// reloadHook 在配置热加载写锁内、切换内存快照前调用，用于刷新运行时组件。
	// 返回错误时必须尚未改动运行时状态，Store 会回滚正式文件并保留原内存快照。
	reloadHook func(*Config) error
	// reloadHookID 用于区分多次注册，避免旧的取消函数清除新注册的回调。
	reloadHookID uint64
	// changeHook 在业务数据或配置保存成功且释放写锁后调用，用于唤醒依赖最新快照的后台组件。
	changeHook func()
	// changeHookID 用于区分多次注册，避免旧的取消函数清除新注册的回调。
	changeHookID uint64
}

// defaultConfig 返回带有默认静态配置与空业务数据的内存配置。
func defaultConfig() *Config {
	return &Config{
		Server:          defaultServerConfig(),
		Monitor:         defaultMonitorConfig(),
		Log:             defaultLogConfig(),
		Terminal:        defaultTerminalConfig(),
		ProjectExchange: defaultProjectExchangeConfig(),
		Users:           []*User{},
		Projects:        []*Project{},
	}
}

// Open 打开或初始化数据目录。
// 目录结构：config.yaml 保存服务、日志、终端与项目迁移包等静态配置，data.yaml 保存用户、项目与服务器配置，
// secret.key 保存 AES 加密密钥；日志默认保存在数据目录同级的 logs/ 目录中。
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
		dir:      dir,
		path:     filepath.Join(dir, configFileName),
		dataPath: filepath.Join(dir, dataFileName),
		key:      key,
		cfg:      defaultConfig(),
	}
	cfg := store.cfg

	configRaw, configExists, err := readOptionalFile(store.path, "配置文件")
	if err != nil {
		return nil, err
	}
	store.configExisted = configExists
	dataRaw, dataExists, err := readOptionalFile(store.dataPath, "数据文件")
	if err != nil {
		return nil, err
	}

	monitorChanged := false
	if configExists && len(bytes.TrimSpace(configRaw)) > 0 {
		var loaded configFile
		decoder := yaml.NewDecoder(bytes.NewReader(configRaw))
		decoder.KnownFields(true)
		if err := decoder.Decode(&loaded); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("解析配置文件失败：%w", err)
		}
		cfg.Server = loaded.Server
		monitorCfg, monitorMissingFields, err := resolveMonitorFileConfig(loaded.Monitor)
		if err != nil {
			return nil, fmt.Errorf("解析配置文件失败：%w", err)
		}
		cfg.Monitor = monitorCfg
		monitorChanged = monitorMissingFields
		cfg.Log = loaded.Log
		cfg.Terminal = loaded.Terminal
		cfg.ProjectExchange = loaded.ProjectExchange
	}
	if dataExists {
		if len(bytes.TrimSpace(dataRaw)) == 0 {
			return nil, errors.New("数据文件为空，请从备份恢复，或确认无需保留数据后删除 data.yaml 再重新初始化")
		}
		var loaded dataFile
		decoder := yaml.NewDecoder(bytes.NewReader(dataRaw))
		decoder.KnownFields(true)
		if err := decoder.Decode(&loaded); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("解析数据文件失败：%w", err)
		}
		cfg.Users = loaded.Users
		cfg.Projects = loaded.Projects
	}

	changed := monitorChanged
	serverChanged, err := normalizeServerConfig(&cfg.Server)
	if err != nil {
		return nil, err
	}
	if serverChanged {
		changed = true
	}
	logChanged, err := normalizeLogConfig(&cfg.Log)
	if err != nil {
		return nil, err
	}
	if logChanged {
		changed = true
	}
	terminalChanged, err := normalizeTerminalConfig(&cfg.Terminal)
	if err != nil {
		return nil, err
	}
	if terminalChanged {
		changed = true
	}
	projectExchangeChanged, err := normalizeProjectExchangeConfig(&cfg.ProjectExchange)
	if err != nil {
		return nil, err
	}
	if projectExchangeChanged {
		changed = true
	}
	normalizeDataSlices(cfg)
	if err := normalizeServerMonitorFields(cfg); err != nil {
		return nil, err
	}

	if err := store.decryptSecrets(cfg); err != nil {
		return nil, err
	}

	switch {
	case configExists && changed:
		if err := store.saveConfig(cfg); err != nil {
			return nil, fmt.Errorf("保存配置文件失败：%w", err)
		}
	case !configExists && dataExists:
		// data.yaml 已存在但 config.yaml 缺失时，自动补回默认静态配置文件。
		if err := store.saveConfig(cfg); err != nil {
			return nil, fmt.Errorf("保存配置文件失败：%w", err)
		}
	}
	return store, nil
}

// readOptionalFile 读取指定路径的文件；文件不存在时返回 exists=false。
func readOptionalFile(path, label string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		return data, true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("读取%s失败：%w", label, err)
}

// normalizeDataSlices 确保业务数据列表与服务器列表不为 nil，并过滤手工编辑可能产生的空项。
func normalizeDataSlices(c *Config) {
	if c.Users == nil {
		c.Users = []*User{}
	}
	users := make([]*User, 0, len(c.Users))
	for _, user := range c.Users {
		if user != nil {
			users = append(users, user)
		}
	}
	c.Users = users

	if c.Projects == nil {
		c.Projects = []*Project{}
	}
	projects := make([]*Project, 0, len(c.Projects))
	for _, project := range c.Projects {
		if project == nil {
			continue
		}
		if project.Servers == nil {
			project.Servers = []*Server{}
		}
		servers := make([]*Server, 0, len(project.Servers))
		for _, server := range project.Servers {
			if server == nil {
				continue
			}
			if server.Accounts == nil {
				server.Accounts = []*ServerAccount{}
			}
			accounts := make([]*ServerAccount, 0, len(server.Accounts))
			for _, account := range server.Accounts {
				if account != nil {
					accounts = append(accounts, account)
				}
			}
			server.Accounts = accounts
			servers = append(servers, server)
		}
		project.Servers = servers
		projects = append(projects, project)
	}
	c.Projects = projects
}

// normalizeServerConfig 校验服务配置并补齐默认值；返回是否做了修改。
func normalizeServerConfig(c *ServerConfig) (bool, error) {
	if c.Port < 0 || c.Port > 65535 {
		return false, errors.New("服务端口必须在 1 到 65535 之间")
	}
	changed := false
	if c.Port == 0 {
		c.Port = DefaultServerPort
		changed = true
	}
	if len(c.TrustedProxies) > 0 {
		normalized := make([]string, 0, len(c.TrustedProxies))
		seen := make(map[string]struct{}, len(c.TrustedProxies))
		for _, raw := range c.TrustedProxies {
			entry := strings.TrimSpace(raw)
			if entry == "" {
				changed = true
				continue
			}
			if _, err := netip.ParsePrefix(entry); err != nil {
				if _, addrErr := netip.ParseAddr(entry); addrErr != nil {
					return false, fmt.Errorf("可信代理地址无效：%s", entry)
				}
			}
			if entry != raw {
				changed = true
			}
			if _, exists := seen[entry]; exists {
				changed = true
				continue
			}
			seen[entry] = struct{}{}
			normalized = append(normalized, entry)
		}
		if len(normalized) == 0 {
			c.TrustedProxies = nil
		} else {
			c.TrustedProxies = normalized
		}
	}
	authChanged, err := normalizeAuthConfig(&c.Auth)
	if err != nil {
		return false, err
	}
	if authChanged {
		changed = true
	}
	return changed, nil
}

// normalizeAuthConfig 校验登录与认证防爆破限流配置并补齐默认值。
func normalizeAuthConfig(c *AuthConfig) (bool, error) {
	if c.LoginWindowMinutes < 0 {
		return false, errors.New("登录限流时间窗口不能小于 0")
	}
	if c.LoginLockMinutes < 0 {
		return false, errors.New("登录限流锁定时长不能小于 0")
	}
	if c.LoginMaxAttempts < 0 {
		return false, errors.New("登录限流单账号最大失败次数不能小于 0")
	}
	if c.LoginMaxIPAttempts < 0 {
		return false, errors.New("登录限流单 IP 最大失败次数不能小于 0")
	}
	changed := false
	if c.LoginWindowMinutes == 0 {
		c.LoginWindowMinutes = DefaultLoginWindowMinutes
		changed = true
	}
	if c.LoginLockMinutes == 0 {
		c.LoginLockMinutes = DefaultLoginLockMinutes
		changed = true
	}
	if c.LoginMaxAttempts == 0 {
		c.LoginMaxAttempts = DefaultLoginMaxAttempts
		changed = true
	}
	if c.LoginMaxIPAttempts == 0 {
		c.LoginMaxIPAttempts = DefaultLoginMaxIPAttempts
		changed = true
	}
	return changed, nil
}

// normalizeTerminalConfig 校验终端配置并补齐默认值；返回是否做了修改。
func normalizeTerminalConfig(c *TerminalConfig) (bool, error) {
	if c.MaxTabs < 0 || c.MaxTabs > MaxTerminalMaxTabs {
		return false, fmt.Errorf("终端最大标签数必须在 1 到 %d 之间", MaxTerminalMaxTabs)
	}
	if c.MaxUploadSizeMB < 0 {
		return false, errors.New("终端单文件上传大小限制不能小于 0")
	}
	changed := false
	if c.MaxTabs == 0 {
		c.MaxTabs = DefaultTerminalMaxTabs
		changed = true
	}
	if c.MaxUploadSizeMB == 0 {
		c.MaxUploadSizeMB = DefaultTerminalMaxUploadSizeMB
		changed = true
	}
	return changed, nil
}

// normalizeProjectExchangeConfig 校验项目迁移包配置并补齐默认值；返回是否做了修改。
func normalizeProjectExchangeConfig(c *ProjectExchangeConfig) (bool, error) {
	if c.MaxPackageMB < 0 {
		return false, errors.New("项目迁移包大小限制不能小于 0")
	}
	if c.MaxPackageMB == 0 {
		c.MaxPackageMB = DefaultProjectExchangeMaxPackageMB
		return true, nil
	}
	return false, nil
}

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

// ServerConfig 返回当前服务配置副本。
func (s *Store) ServerConfig() ServerConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneServerConfig(s.cfg.Server)
}

// LogConfig 返回当前日志配置副本。
func (s *Store) LogConfig() LogConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Log
}

// MonitorConfig 返回当前资源监控配置副本。
func (s *Store) MonitorConfig() MonitorConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Monitor
}

// TerminalConfig 返回当前终端配置副本。
func (s *Store) TerminalConfig() TerminalConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Terminal
}

// ProjectExchangeConfig 返回当前项目迁移包配置副本。
func (s *Store) ProjectExchangeConfig() ProjectExchangeConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.ProjectExchange
}

// ConfigPath 返回静态配置文件 config.yaml 的路径，便于日志输出。
func (s *Store) ConfigPath() string {
	return s.path
}

// ConfigExistedAtOpen 返回打开存储时 config.yaml 是否已经存在。
func (s *Store) ConfigExistedAtOpen() bool {
	return s.configExisted
}

// SetReloadHook 注册配置热加载时在写锁内执行的运行时刷新回调，返回仅取消本次注册的函数。
// 回调不得访问 Store 的读写方法，避免死锁；返回错误时必须尚未改动运行时状态。
func (s *Store) SetReloadHook(hook func(*Config) error) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadHookID++
	id := s.reloadHookID
	s.reloadHook = hook
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.reloadHookID == id {
			s.reloadHook = nil
		}
	}
}

// SetChangeHook 注册配置或业务数据保存成功后的唤醒回调，返回仅取消本次注册的函数。
// 回调在释放 Store 写锁后调用，可以安全读取最新快照。
func (s *Store) SetChangeHook(hook func()) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changeHookID++
	id := s.changeHookID
	s.changeHook = hook
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.changeHookID == id {
			s.changeHook = nil
		}
	}
}

// SetServerPort 更新并持久化 HTTP 监听端口，供首次启动自动选择可用端口后写回配置。
func (s *Store) SetServerPort(port int) error {
	if port < 1 || port > 65535 {
		return errors.New("端口号必须在 1 到 65535 之间")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.cfg)
	if next == nil {
		next = defaultConfig()
	}
	next.Server.Port = port
	if err := s.saveConfig(next); err != nil {
		return fmt.Errorf("保存配置文件失败：%w", err)
	}
	s.cfg = next
	return nil
}

// DataPath 返回业务数据文件 data.yaml 的路径，便于日志输出。
func (s *Store) DataPath() string {
	return s.dataPath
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

// ListProjects 返回按创建时间排序的全部项目列表（含服务器配置副本）。
func (s *Store) ListProjects() []*Project {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return listProjectsLocked(s.cfg.Projects)
}

// ListProjectsForUser 返回当前用户可以访问的项目列表。
// 管理员可以访问全部项目；普通成员只能访问允许用户列表包含自己的项目。
func (s *Store) ListProjectsForUser(user *User) []*Project {
	if user == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	current := findUser(s.cfg, user.ID)
	if current == nil {
		return nil
	}
	if current.Role == RoleAdmin {
		return listProjectsLocked(s.cfg.Projects)
	}
	projects := make([]*Project, 0, len(s.cfg.Projects))
	for _, project := range s.cfg.Projects {
		if containsString(project.AllowedUsers, current.ID) {
			projects = append(projects, project)
		}
	}
	return listProjectsLocked(projects)
}

// CanAccessProject 判断用户是否可以访问指定项目。
// 管理员始终可以访问全部项目；普通成员需要被列入项目的允许用户列表。
func (s *Store) CanAccessProject(user *User, projectID string) bool {
	if user == nil {
		return false
	}
	return s.CanAccessProjectByUserID(user.ID, projectID)
}

// CanAccessProjectByUserID 按用户 ID 实时判断项目访问权限，
// 可用于校验已经建立的终端会话是否仍然有访问权限。
func (s *Store) CanAccessProjectByUserID(userID, projectID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	current := findUser(s.cfg, userID)
	if current == nil {
		return false
	}
	project := findProject(s.cfg, projectID)
	if project == nil {
		return false
	}
	if current.Role == RoleAdmin {
		return true
	}
	return containsString(project.AllowedUsers, current.ID)
}

// listProjectsLocked 复制并排序项目列表，调用方需要持有读锁。
func listProjectsLocked(projects []*Project) []*Project {
	copied := cloneProjects(projects)
	sort.Slice(copied, func(i, j int) bool {
		return copied[i].CreatedAt.Before(copied[j].CreatedAt)
	})
	return copied
}

// GetProject 按 ID 查找项目配置。
func (s *Store) GetProject(id string) (*Project, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, project := range s.cfg.Projects {
		if project.ID == id {
			return cloneProject(project), nil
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

	return s.updateEnsureConfig(func(c *Config) error {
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

// AddProject 新增一个项目，默认不授权任何普通成员访问。
func (s *Store) AddProject(name, description string) (*Project, error) {
	return s.AddProjectWithAccess(name, description, nil)
}

// AddProjectWithAccess 新增项目并设置允许访问的普通成员用户 ID。
func (s *Store) AddProjectWithAccess(name, description string, allowedUserIDs []string) (*Project, error) {
	return s.AddProjectWithAccessAndGroup(name, description, "", allowedUserIDs)
}

// AddProjectWithAccessAndGroup 新增项目并设置分组名称与允许访问的普通成员用户 ID。
func (s *Store) AddProjectWithAccessAndGroup(name, description, group string, allowedUserIDs []string) (*Project, error) {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	group = strings.TrimSpace(group)
	if err := validateProjectName(name); err != nil {
		return nil, err
	}
	if err := validateProjectDescription(description); err != nil {
		return nil, err
	}
	if err := validateGroupName(group); err != nil {
		return nil, err
	}

	var created *Project
	err := s.update(func(c *Config) error {
		for _, project := range c.Projects {
			if strings.EqualFold(project.Name, name) {
				return ErrProjectNameExists
			}
		}
		allowedUsers, err := normalizeAllowedUserIDs(c, allowedUserIDs)
		if err != nil {
			return err
		}
		created = &Project{
			ID:           newID(),
			Name:         name,
			Description:  description,
			Group:        group,
			AllowedUsers: allowedUsers,
			CreatedAt:    time.Now().UTC(),
			Servers:      []*Server{},
		}
		c.Projects = append(c.Projects, created)
		return nil
	})
	if err != nil {
		return nil, err
	}
	result := *created
	result.AllowedUsers = append([]string{}, created.AllowedUsers...)
	result.Servers = append([]*Server{}, created.Servers...)
	return &result, nil
}

// UpdateProject 修改指定项目的名称与描述，并保持原有分组与访问授权不变。
func (s *Store) UpdateProject(projectID, name, description string) error {
	project, err := s.GetProject(projectID)
	if err != nil {
		return err
	}
	return s.updateProject(projectID, name, description, nil, project.AllowedUsers)
}

// UpdateProjectWithAccess 修改项目名称、描述与允许访问的普通成员用户 ID，并保持原有分组不变。
func (s *Store) UpdateProjectWithAccess(projectID, name, description string, allowedUserIDs []string) error {
	return s.updateProject(projectID, name, description, nil, allowedUserIDs)
}

// UpdateProjectWithAccessAndGroup 修改项目名称、描述、分组与允许访问的普通成员用户 ID。
func (s *Store) UpdateProjectWithAccessAndGroup(projectID, name, description, group string, allowedUserIDs []string) error {
	group = strings.TrimSpace(group)
	if err := validateGroupName(group); err != nil {
		return err
	}
	return s.updateProject(projectID, name, description, &group, allowedUserIDs)
}

// updateProject 在一次存储更新内修改项目信息；group 为 nil 时保持原分组不变。
func (s *Store) updateProject(projectID, name, description string, group *string, allowedUserIDs []string) error {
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
		allowedUsers, err := normalizeAllowedUserIDs(c, allowedUserIDs)
		if err != nil {
			return err
		}
		target.Name = name
		target.Description = description
		if group != nil {
			target.Group = *group
		}
		target.AllowedUsers = allowedUsers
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

// CloneProject 克隆一个项目及其全部服务器、登录账号与访问授权，返回新项目。
// 新项目会生成新的项目、服务器与登录账号 ID，名称自动追加不重复的副本后缀。
func (s *Store) CloneProject(projectID string) (*Project, error) {
	var cloned *Project
	err := s.update(func(c *Config) error {
		source := findProject(c, projectID)
		if source == nil {
			return ErrProjectNotFound
		}
		now := time.Now().UTC()
		cloned = &Project{
			ID:          newID(),
			Name:        uniqueClonedProjectName(c.Projects, source.Name),
			Description: source.Description,
			Group:       source.Group,
			CreatedAt:   now,
		}
		if source.AllowedUsers != nil {
			cloned.AllowedUsers = append([]string(nil), source.AllowedUsers...)
		}
		cloned.Servers = make([]*Server, 0, len(source.Servers))
		for _, server := range source.Servers {
			if server == nil {
				continue
			}
			accounts := make([]*ServerAccount, 0, len(server.Accounts))
			defaultAccountID := ""
			for _, account := range server.Accounts {
				if account == nil {
					continue
				}
				newAccountID := newID()
				if account.ID == server.DefaultAccountID {
					defaultAccountID = newAccountID
				}
				accounts = append(accounts, &ServerAccount{
					ID:          newAccountID,
					Username:    account.Username,
					AuthType:    account.AuthType,
					Password:    account.Password,
					PrivateKey:  account.PrivateKey,
					Passphrase:  account.Passphrase,
					Description: account.Description,
					CreatedAt:   now,
					UpdatedAt:   now,
				})
			}
			if len(accounts) > 0 && defaultAccountID == "" {
				defaultAccountID = accounts[0].ID
			}
			cloned.Servers = append(cloned.Servers, &Server{
				ID:                 newID(),
				Name:               server.Name,
				Group:              server.Group,
				Host:               server.Host,
				Port:               server.Port,
				HostKeyFingerprint: server.HostKeyFingerprint,
				Description:        server.Description,
				MonitorEnabled:     cloneBoolPointer(server.MonitorEnabled),
				DiskMounts:         append([]string(nil), server.DiskMounts...),
				Accounts:           accounts,
				DefaultAccountID:   defaultAccountID,
				CreatedAt:          now,
				UpdatedAt:          now,
			})
		}
		c.Projects = append(c.Projects, cloned)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return cloneProject(cloned), nil
}

// uniqueClonedProjectName 为克隆项目生成不重名且不超过长度限制的名称。
func uniqueClonedProjectName(projects []*Project, base string) string {
	exists := func(name string) bool {
		for _, project := range projects {
			if project != nil && strings.EqualFold(project.Name, name) {
				return true
			}
		}
		return false
	}
	for seq := 1; ; seq++ {
		suffix := "（副本）"
		if seq > 1 {
			suffix = fmt.Sprintf("（副本 %d）", seq)
		}
		candidate := appendProjectNameSuffix(base, suffix)
		if !exists(candidate) {
			return candidate
		}
	}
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
		// 用户名不区分大小写匹配，与新增用户时的唯一性校验保持一致。
		if strings.EqualFold(user.Username, username) {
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
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, user := range s.cfg.Users {
		if user.ID == id {
			copied := *user
			copied.PasswordHash = ""
			return &copied
		}
	}
	return nil
}

// UserByUsername 按用户名查找用户（不区分大小写，与登录匹配规则一致）。
func (s *Store) UserByUsername(username string) *User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, user := range s.cfg.Users {
		if strings.EqualFold(user.Username, username) {
			copied := *user
			copied.PasswordHash = ""
			return &copied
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

// AddUser 新增用户。用户名在系统内全局唯一（不区分大小写，避免 Admin 与 admin 并存）。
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
			if strings.EqualFold(user.Username, username) {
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
// 用户升级为管理员时会从各项目的允许用户列表中移除，因为管理员始终可以访问全部项目；
// 之后如果再降级为普通成员，需要由管理员重新授权项目访问权限。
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
			if role == RoleAdmin {
				removeUserFromProjectAccess(c, userID)
			}
			return nil
		}
		return ErrUserNotFound
	})
}

// DeleteUser 删除用户，并保证至少保留一名管理员。
// 删除用户时会同步清理各项目允许用户列表中的该用户 ID。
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
		removeUserFromProjectAccess(c, userID)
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
			return cloneServer(server), nil
		}
	}
	return nil, ErrServerNotFound
}

// CreateServer 在指定项目下新增服务器配置，并同时创建首个登录账号（自动设为默认账号）。
func (s *Store) CreateServer(projectID string, input ServerInput, accountInput ServerAccountInput) (*Server, error) {
	normalized, err := normalizeServerInput(input)
	if err != nil {
		return nil, err
	}
	accountNormalized, err := normalizeServerAccountInput(accountInput)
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
		account := &ServerAccount{
			ID:          newID(),
			Username:    accountNormalized.Username,
			AuthType:    accountNormalized.AuthType,
			Password:    accountNormalized.Password,
			PrivateKey:  accountNormalized.PrivateKey,
			Passphrase:  accountNormalized.Passphrase,
			Description: accountNormalized.Description,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		created = &Server{
			ID:               newID(),
			Name:             normalized.Name,
			Group:            normalized.Group,
			Host:             normalized.Host,
			Port:             normalized.Port,
			Description:      normalized.Description,
			MonitorEnabled:   normalized.MonitorEnabled,
			DiskMounts:       normalized.DiskMounts,
			Accounts:         []*ServerAccount{account},
			DefaultAccountID: account.ID,
			CreatedAt:        now,
			UpdatedAt:        now,
		}
		project.Servers = append(project.Servers, created)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return cloneServer(created), nil
}

// UpdateServer 修改指定项目下的服务器主机信息与默认登录账号。
// 调用方需要自行处理账号凭据的“留空保持原值”逻辑。
// 当主机地址或端口发生变化时，会在同一次配置写入中自动清除已保存的主机密钥指纹。
func (s *Store) UpdateServer(projectID, id string, input ServerInput, defaultAccountID string) (*Server, error) {
	normalized, err := normalizeServerInput(input)
	if err != nil {
		return nil, err
	}
	defaultAccountID = strings.TrimSpace(defaultAccountID)
	if defaultAccountID == "" {
		return nil, errors.New("请选择默认登录账号")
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
			if server.AccountByID(defaultAccountID) == nil {
				return ErrAccountNotFound
			}
			hostChanged := server.Host != normalized.Host || server.Port != normalized.Port
			server.Name = normalized.Name
			server.Group = normalized.Group
			server.Host = normalized.Host
			server.Port = normalized.Port
			server.Description = normalized.Description
			server.MonitorEnabled = normalized.MonitorEnabled
			server.DiskMounts = normalized.DiskMounts
			server.DefaultAccountID = defaultAccountID
			if hostChanged {
				server.HostKeyFingerprint = ""
			}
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
	return cloneServer(updated), nil
}

// CreateServerAccount 在指定服务器下新增一个 SSH 登录账号。
// 同一服务器下 SSH 用户名不能重复（不区分大小写）。
func (s *Store) CreateServerAccount(projectID, serverID string, input ServerAccountInput) (*ServerAccount, error) {
	normalized, err := normalizeServerAccountInput(input)
	if err != nil {
		return nil, err
	}
	var created *ServerAccount
	err = s.update(func(c *Config) error {
		project := findProject(c, projectID)
		if project == nil {
			return ErrProjectNotFound
		}
		server := findServer(project, serverID)
		if server == nil {
			return ErrServerNotFound
		}
		if len(server.Accounts) >= MaxServerAccounts {
			return fmt.Errorf("单台服务器最多配置 %d 个登录账号", MaxServerAccounts)
		}
		for _, account := range server.Accounts {
			if strings.EqualFold(account.Username, normalized.Username) {
				return ErrAccountUsernameExists
			}
		}
		now := time.Now().UTC()
		created = &ServerAccount{
			ID:          newID(),
			Username:    normalized.Username,
			AuthType:    normalized.AuthType,
			Password:    normalized.Password,
			PrivateKey:  normalized.PrivateKey,
			Passphrase:  normalized.Passphrase,
			Description: normalized.Description,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		server.Accounts = append(server.Accounts, created)
		server.UpdatedAt = now
		return nil
	})
	if err != nil {
		return nil, err
	}
	result := *created
	return &result, nil
}

// UpdateServerAccount 修改指定服务器下的登录账号信息。
// 调用方需要自行处理“留空保持原密钥”的逻辑。
func (s *Store) UpdateServerAccount(projectID, serverID, accountID string, input ServerAccountInput) (*ServerAccount, error) {
	normalized, err := normalizeServerAccountInput(input)
	if err != nil {
		return nil, err
	}
	var updated *ServerAccount
	err = s.update(func(c *Config) error {
		project := findProject(c, projectID)
		if project == nil {
			return ErrProjectNotFound
		}
		server := findServer(project, serverID)
		if server == nil {
			return ErrServerNotFound
		}
		for _, account := range server.Accounts {
			if account.ID != accountID {
				continue
			}
			for _, other := range server.Accounts {
				if other.ID != accountID && strings.EqualFold(other.Username, normalized.Username) {
					return ErrAccountUsernameExists
				}
			}
			account.Username = normalized.Username
			account.AuthType = normalized.AuthType
			account.Password = normalized.Password
			account.PrivateKey = normalized.PrivateKey
			account.Passphrase = normalized.Passphrase
			account.Description = normalized.Description
			account.UpdatedAt = time.Now().UTC()
			server.UpdatedAt = account.UpdatedAt
			updated = account
			break
		}
		if updated == nil {
			return ErrAccountNotFound
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	result := *updated
	return &result, nil
}

// DeleteServerAccount 删除指定服务器下的登录账号。
// 服务器至少保留一个账号，且默认账号不能直接删除，需要先在服务器编辑页切换默认账号。
func (s *Store) DeleteServerAccount(projectID, serverID, accountID string) error {
	return s.update(func(c *Config) error {
		project := findProject(c, projectID)
		if project == nil {
			return ErrProjectNotFound
		}
		server := findServer(project, serverID)
		if server == nil {
			return ErrServerNotFound
		}
		index := -1
		for i, account := range server.Accounts {
			if account.ID == accountID {
				index = i
				break
			}
		}
		if index < 0 {
			return ErrAccountNotFound
		}
		if len(server.Accounts) <= 1 {
			return ErrLastAccount
		}
		if server.DefaultAccountID == accountID {
			return ErrDeleteDefaultAccount
		}
		server.Accounts = append(server.Accounts[:index], server.Accounts[index+1:]...)
		server.UpdatedAt = time.Now().UTC()
		return nil
	})
}

// RenameServerGroup 将项目内指定分组下的全部服务器修改为新的分组名称。
// oldGroup 为界面展示的分组名；当其为“未分组”时同时匹配 Group 为空和显式分组为“未分组”的服务器。
// newGroup 为空表示将服务器移入未分组。
func (s *Store) RenameServerGroup(projectID, oldGroup, newGroup string) (int, error) {
	oldGroup = strings.TrimSpace(oldGroup)
	newGroup = strings.TrimSpace(newGroup)
	if oldGroup == "" {
		return 0, errors.New("原分组名称不能为空")
	}
	if oldGroup == newGroup || (oldGroup == ungroupedServerGroupName && newGroup == "") {
		return 0, errors.New("新分组名称与原分组相同")
	}
	if err := validateGroupName(newGroup); err != nil {
		return 0, err
	}
	updated := 0
	err := s.update(func(c *Config) error {
		project := findProject(c, projectID)
		if project == nil {
			return ErrProjectNotFound
		}
		now := time.Now().UTC()
		for _, server := range project.Servers {
			if !belongsToDisplayGroup(server.Group, oldGroup) {
				continue
			}
			server.Group = newGroup
			server.UpdatedAt = now
			updated++
		}
		if updated == 0 {
			return ErrServerGroupNotFound
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return updated, nil
}

// RenameProjectGroup 将全部项目中指定分组的项目修改为新的分组名称。
// oldGroup 为界面展示的分组名；当其为“未分组”时同时匹配 Group 为空和显式分组为“未分组”的项目。
// newGroup 为空表示将项目移入未分组。
func (s *Store) RenameProjectGroup(oldGroup, newGroup string) (int, error) {
	oldGroup = strings.TrimSpace(oldGroup)
	newGroup = strings.TrimSpace(newGroup)
	if oldGroup == "" {
		return 0, errors.New("原分组名称不能为空")
	}
	if oldGroup == newGroup || (oldGroup == ungroupedServerGroupName && newGroup == "") {
		return 0, errors.New("新分组名称与原分组相同")
	}
	if err := validateGroupName(newGroup); err != nil {
		return 0, err
	}
	updated := 0
	err := s.update(func(c *Config) error {
		for _, project := range c.Projects {
			if !belongsToDisplayGroup(project.Group, oldGroup) {
				continue
			}
			project.Group = newGroup
			updated++
		}
		if updated == 0 {
			return ErrProjectGroupNotFound
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return updated, nil
}

// belongsToDisplayGroup 判断分组字段值是否属于指定展示分组。
func belongsToDisplayGroup(rawGroup, group string) bool {
	current := strings.TrimSpace(rawGroup)
	if group == ungroupedServerGroupName {
		return current == "" || current == ungroupedServerGroupName
	}
	return current == group
}

// CloneServer 在指定项目内克隆一台服务器配置（包含全部登录账号与默认账号）到原分组中。
// 克隆会生成新的服务器 ID 与账号 ID，并自动生成不与现有服务器重名的名称。
func (s *Store) CloneServer(projectID, serverID string) (*Server, error) {
	var cloned *Server
	err := s.update(func(c *Config) error {
		project := findProject(c, projectID)
		if project == nil {
			return ErrProjectNotFound
		}
		source := findServer(project, serverID)
		if source == nil {
			return ErrServerNotFound
		}
		now := time.Now().UTC()
		name := uniqueClonedServerName(project.Servers, source.Name)
		accounts := make([]*ServerAccount, 0, len(source.Accounts))
		defaultAccountID := ""
		for _, account := range source.Accounts {
			if account == nil {
				continue
			}
			newAccountID := newID()
			if account.ID == source.DefaultAccountID {
				defaultAccountID = newAccountID
			}
			accounts = append(accounts, &ServerAccount{
				ID:          newAccountID,
				Username:    account.Username,
				AuthType:    account.AuthType,
				Password:    account.Password,
				PrivateKey:  account.PrivateKey,
				Passphrase:  account.Passphrase,
				Description: account.Description,
				CreatedAt:   now,
				UpdatedAt:   now,
			})
		}
		if len(accounts) == 0 {
			return ErrAccountNotFound
		}
		if defaultAccountID == "" {
			defaultAccountID = accounts[0].ID
		}
		cloned = &Server{
			ID:                 newID(),
			Name:               name,
			Group:              source.Group,
			Host:               source.Host,
			Port:               source.Port,
			HostKeyFingerprint: source.HostKeyFingerprint,
			Description:        source.Description,
			MonitorEnabled:     cloneBoolPointer(source.MonitorEnabled),
			DiskMounts:         append([]string(nil), source.DiskMounts...),
			Accounts:           accounts,
			DefaultAccountID:   defaultAccountID,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		project.Servers = append(project.Servers, cloned)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return cloneServer(cloned), nil
}

// uniqueClonedServerName 为克隆服务器生成不重名的名称，原名过长时截断以保留副本后缀。
func uniqueClonedServerName(servers []*Server, base string) string {
	exists := func(name string) bool {
		for _, server := range servers {
			if server != nil && strings.EqualFold(server.Name, name) {
				return true
			}
		}
		return false
	}
	for seq := 1; ; seq++ {
		suffix := "（副本）"
		if seq > 1 {
			suffix = fmt.Sprintf("（副本 %d）", seq)
		}
		baseRunes := []rune(base)
		limit := 64 - len([]rune(suffix))
		if limit < 1 {
			limit = 1
		}
		if len(baseRunes) > limit {
			baseRunes = baseRunes[:limit]
		}
		candidate := strings.TrimSpace(string(baseRunes)) + suffix
		if !exists(candidate) {
			return candidate
		}
	}
}

// ExportServersToProject 将源项目中的一批服务器配置复制到另一个项目。
// 复制会为目标服务器生成新的服务器与账号 ID，并按“原分组名-原项目名-导出时间”重命名分组；
// 原分组为空时使用“未分组”，默认账号保持不变。
func (s *Store) ExportServersToProject(sourceProjectID string, serverIDs []string, targetProjectID string, exportedAt time.Time) ([]*Server, error) {
	sourceProjectID = strings.TrimSpace(sourceProjectID)
	targetProjectID = strings.TrimSpace(targetProjectID)
	if targetProjectID == "" {
		return nil, errors.New("请选择要导出到的目标项目")
	}
	if sourceProjectID == targetProjectID {
		return nil, errors.New("不能将服务器导出到当前项目")
	}
	uniqueIDs := make([]string, 0, len(serverIDs))
	seen := make(map[string]bool, len(serverIDs))
	for _, rawID := range serverIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		uniqueIDs = append(uniqueIDs, id)
	}
	if len(uniqueIDs) == 0 {
		return nil, errors.New("请先选择要导出的服务器")
	}

	var exported []*Server
	err := s.update(func(c *Config) error {
		source := findProject(c, sourceProjectID)
		if source == nil || findProject(c, targetProjectID) == nil {
			return ErrProjectNotFound
		}
		target := findProject(c, targetProjectID)
		now := time.Now().UTC()
		for _, id := range uniqueIDs {
			server := findServer(source, id)
			if server == nil {
				return ErrServerNotFound
			}
			accounts := make([]*ServerAccount, 0, len(server.Accounts))
			defaultAccountID := ""
			for _, account := range server.Accounts {
				if account == nil {
					continue
				}
				newAccountID := newID()
				if account.ID == server.DefaultAccountID {
					defaultAccountID = newAccountID
				}
				accounts = append(accounts, &ServerAccount{
					ID:          newAccountID,
					Username:    account.Username,
					AuthType:    account.AuthType,
					Password:    account.Password,
					PrivateKey:  account.PrivateKey,
					Passphrase:  account.Passphrase,
					Description: account.Description,
					CreatedAt:   now,
					UpdatedAt:   now,
				})
			}
			if len(accounts) == 0 {
				return ErrAccountNotFound
			}
			if defaultAccountID == "" {
				defaultAccountID = accounts[0].ID
			}
			copied := &Server{
				ID:                 newID(),
				Name:               server.Name,
				Group:              exportedServerGroupName(server.Group, source.Name, exportedAt),
				Host:               server.Host,
				Port:               server.Port,
				HostKeyFingerprint: server.HostKeyFingerprint,
				Description:        server.Description,
				MonitorEnabled:     cloneBoolPointer(server.MonitorEnabled),
				DiskMounts:         append([]string(nil), server.DiskMounts...),
				Accounts:           accounts,
				DefaultAccountID:   defaultAccountID,
				CreatedAt:          now,
				UpdatedAt:          now,
			}
			target.Servers = append(target.Servers, copied)
			exported = append(exported, cloneServer(copied))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return exported, nil
}

// exportedServerGroupName 生成批量导出后的分组名称：<原分组名>-<原项目名>-<导出时间>。
// 原分组为空时使用“未分组”；名称过长时截断原分组与项目名部分，保留导出时间后缀和 64 字符上限。
func exportedServerGroupName(sourceGroup, sourceProjectName string, exportedAt time.Time) string {
	group := strings.TrimSpace(sourceGroup)
	if group == "" {
		group = ungroupedServerGroupName
	}
	projectName := strings.TrimSpace(sourceProjectName)
	timestamp := exportedAt.Local().Format("2006-01-02 15:04:05")
	suffix := "-" + timestamp
	available := 64 - len([]rune(suffix))
	if available < 3 {
		// 理论不会发生（时间后缀固定长度远小于 64），兜底确保返回合法长度。
		return truncateRunes("未分组-项目"+suffix, 64)
	}
	// 先为项目名预留至少 1 个字符，保证分组名称结构完整。
	maxProjectRunes := available - 2
	projectRunes := []rune(projectName)
	if len(projectRunes) > maxProjectRunes {
		projectRunes = projectRunes[:maxProjectRunes]
		projectName = string(projectRunes)
	}
	maxGroupRunes := available - len([]rune(projectName)) - 1
	if maxGroupRunes < 1 {
		maxGroupRunes = 1
	}
	groupRunes := []rune(group)
	if len(groupRunes) > maxGroupRunes {
		groupRunes = groupRunes[:maxGroupRunes]
		group = string(groupRunes)
	}
	return group + "-" + projectName + suffix
}

// truncateRunes 按字符数截断字符串。
func truncateRunes(value string, maxRunes int) string {
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	return string(runes[:maxRunes])
}

const ungroupedServerGroupName = "未分组"

// DeleteServer 删除指定项目下的服务器配置及其全部登录账号。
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

// RecordHostKeyFingerprint 原子地记录首次信任的主机密钥指纹。
// 仅当服务器尚未保存指纹时写入；若已存在指纹则保持不变，并返回当前已保存的指纹值。
// recorded 表示本次调用是否实际写入了指纹。用于避免并发首次连接时指纹相互覆盖。
func (s *Store) RecordHostKeyFingerprint(projectID, serverID, fingerprint string) (current string, recorded bool, err error) {
	err = s.update(func(c *Config) error {
		project := findProject(c, projectID)
		if project == nil {
			return ErrProjectNotFound
		}
		for _, server := range project.Servers {
			if server.ID != serverID {
				continue
			}
			if server.HostKeyFingerprint == "" {
				server.HostKeyFingerprint = fingerprint
				recorded = true
			}
			current = server.HostKeyFingerprint
			return nil
		}
		return ErrServerNotFound
	})
	return current, recorded, err
}

// ClearHostKeyFingerprint 清除已信任的主机密钥指纹，下次连接时重新信任。
func (s *Store) ClearHostKeyFingerprint(projectID, serverID string) error {
	return s.SetHostKeyFingerprint(projectID, serverID, "")
}

// ===== 内部实现 =====

// usersSnapshot 返回包含密码哈希的用户列表副本，仅供内部鉴权使用。
func (s *Store) usersSnapshot() []*User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneUsers(s.cfg.Users)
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

// findServer 在指定项目中按 ID 查找服务器。
func findServer(project *Project, serverID string) *Server {
	if project == nil {
		return nil
	}
	for _, server := range project.Servers {
		if server.ID == serverID {
			return server
		}
	}
	return nil
}

// update 在配置副本上执行修改，仅将业务数据写入 data.yaml，成功后替换内存状态。
func (s *Store) update(fn func(*Config) error) error {
	return s.updateInternal(fn, false)
}

// updateEnsureConfig 用于首次初始化：在写入 data.yaml 前确保静态配置文件 config.yaml 存在。
func (s *Store) updateEnsureConfig(fn func(*Config) error) error {
	return s.updateInternal(fn, true)
}

func (s *Store) updateInternal(fn func(*Config) error, ensureConfig bool) error {
	s.mu.Lock()
	next := clone(s.cfg)
	if next == nil {
		next = defaultConfig()
	}
	if err := fn(next); err != nil {
		s.mu.Unlock()
		return err
	}
	// 首次初始化时若 config.yaml 尚不存在，则先写出当前默认静态配置，使三个运行文件齐备。
	if ensureConfig {
		if _, err := os.Stat(s.path); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				s.mu.Unlock()
				return fmt.Errorf("检查配置文件失败：%w", err)
			}
			if err := s.saveConfig(next); err != nil {
				s.mu.Unlock()
				return fmt.Errorf("保存配置文件失败：%w", err)
			}
		}
	}
	if err := s.saveData(next); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("保存数据文件失败：%w", err)
	}
	s.cfg = next
	hook := s.changeHook
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

// saveConfig 将服务、日志、终端与项目迁移包静态配置以 YAML 格式原子写入 config.yaml。
func (s *Store) saveConfig(c *Config) error {
	doc := configFile{
		Server:          cloneServerConfig(c.Server),
		Monitor:         toMonitorFileConfig(c.Monitor),
		Log:             c.Log,
		Terminal:        c.Terminal,
		ProjectExchange: c.ProjectExchange,
	}
	data, err := marshalYAML(configFileHeader, doc)
	if err != nil {
		return err
	}
	return writeFileAtomically(s.dir, s.path, ".config-*.tmp", data)
}

// saveData 将用户、项目与服务器配置加密后以 YAML 格式原子写入 data.yaml。
func (s *Store) saveData(c *Config) error {
	data, err := s.marshalData(c)
	if err != nil {
		return err
	}
	return writeFileAtomically(s.dir, s.dataPath, ".data-*.tmp", data)
}

// marshalData 将内存中的业务数据加密并序列化为带说明注释的 data.yaml 内容。
// 返回的字节只包含密文凭据，不会写入明文。
func (s *Store) marshalData(c *Config) ([]byte, error) {
	disk := &Config{
		Users:    cloneUsers(c.Users),
		Projects: cloneProjects(c.Projects),
	}
	normalizeDataSlices(disk)
	if err := s.encryptSecrets(disk); err != nil {
		return nil, err
	}
	doc := dataFile{Users: disk.Users, Projects: disk.Projects}
	return marshalYAML(dataFileHeader, doc)
}

// marshalYAML 将持久化结构序列化为带说明注释的 YAML 文本。
func marshalYAML(header string, value any) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(header)
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(value); err != nil {
		return nil, fmt.Errorf("序列化配置失败：%w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("序列化配置失败：%w", err)
	}
	return buf.Bytes(), nil
}

// writeFileAtomically 通过同目录临时文件、同步与原子重命名写入 0600 权限的文件。
func writeFileAtomically(dir, target, tmpPattern string, data []byte) error {
	tmp, err := os.CreateTemp(dir, tmpPattern)
	if err != nil {
		return fmt.Errorf("创建临时文件失败：%w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("设置临时文件权限失败：%w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("写入临时文件失败：%w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("同步临时文件失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时文件失败：%w", err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("替换文件失败：%w", err)
	}
	return nil
}

// encryptSecrets 在写入磁盘前加密各登录账号的敏感字段。
func (s *Store) encryptSecrets(c *Config) error {
	for _, project := range c.Projects {
		for _, server := range project.Servers {
			for _, account := range server.Accounts {
				var err error
				if account.Password, err = encryptSecret(s.key, account.Password); err != nil {
					return fmt.Errorf("加密服务器“%s”账号“%s”的密码失败：%w", server.Name, account.Username, err)
				}
				if account.PrivateKey, err = encryptSecret(s.key, account.PrivateKey); err != nil {
					return fmt.Errorf("加密服务器“%s”账号“%s”的私钥失败：%w", server.Name, account.Username, err)
				}
				if account.Passphrase, err = encryptSecret(s.key, account.Passphrase); err != nil {
					return fmt.Errorf("加密服务器“%s”账号“%s”的私钥口令失败：%w", server.Name, account.Username, err)
				}
			}
		}
	}
	return nil
}

// decryptSecrets 在读取配置后解密各登录账号的敏感字段。
func (s *Store) decryptSecrets(c *Config) error {
	for _, project := range c.Projects {
		for _, server := range project.Servers {
			for _, account := range server.Accounts {
				var err error
				if account.Password, err = decryptSecret(s.key, account.Password); err != nil {
					return fmt.Errorf("解密服务器“%s”账号“%s”的密码失败：%w", server.Name, account.Username, err)
				}
				if account.PrivateKey, err = decryptSecret(s.key, account.PrivateKey); err != nil {
					return fmt.Errorf("解密服务器“%s”账号“%s”的私钥失败：%w", server.Name, account.Username, err)
				}
				if account.Passphrase, err = decryptSecret(s.key, account.Passphrase); err != nil {
					return fmt.Errorf("解密服务器“%s”账号“%s”的私钥口令失败：%w", server.Name, account.Username, err)
				}
			}
		}
	}
	return nil
}

// maxPrivateKeyBytes 限制服务器私钥内容的最大字节数，避免超大私钥反复加密写入数据文件。
const maxPrivateKeyBytes = 256 * 1024

// containsControlRune 判断字符串是否包含控制字符或 Unicode 行/段分隔符。
func containsControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return true
		}
	}
	return false
}

// normalizeServerInput 校验并整理服务器主机信息输入。
func normalizeServerInput(input ServerInput) (ServerInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.Group = strings.TrimSpace(input.Group)
	input.Host = strings.TrimSpace(input.Host)
	input.Description = strings.TrimSpace(input.Description)

	if input.Name == "" {
		return input, errors.New("服务器名称不能为空")
	}
	if len([]rune(input.Name)) > 64 {
		return input, errors.New("服务器名称不能超过 64 个字符")
	}
	if containsControlRune(input.Name) {
		return input, errors.New("服务器名称不能包含控制字符")
	}
	if err := validateGroupName(input.Group); err != nil {
		return input, err
	}
	if input.Host == "" {
		return input, errors.New("主机地址不能为空")
	}
	if len([]rune(input.Host)) > 255 {
		return input, errors.New("主机地址不能超过 255 个字符")
	}
	if containsControlRune(input.Host) {
		return input, errors.New("主机地址不能包含控制字符")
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
	if len([]rune(input.Description)) > 500 {
		return input, errors.New("备注不能超过 500 个字符")
	}
	if containsControlRune(input.Description) {
		return input, errors.New("备注不能包含控制字符")
	}
	mounts, err := NormalizeDiskMounts(input.DiskMounts)
	if err != nil {
		return input, err
	}
	input.DiskMounts = mounts
	return input, nil
}

// cloneBoolPointer 深拷贝布尔指针，nil 保持为 nil。
func cloneBoolPointer(value *bool) *bool {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

// normalizeServerAccountInput 校验并整理服务器登录账号输入。
func normalizeServerAccountInput(input ServerAccountInput) (ServerAccountInput, error) {
	input.Username = strings.TrimSpace(input.Username)
	input.Description = strings.TrimSpace(input.Description)

	if input.Username == "" {
		return input, errors.New("SSH 登录用户名不能为空")
	}
	if len([]rune(input.Username)) > 128 {
		return input, errors.New("SSH 登录用户名不能超过 128 个字符")
	}
	if containsControlRune(input.Username) {
		return input, errors.New("SSH 登录用户名不能包含控制字符")
	}
	if strings.ContainsAny(input.Username, " \t\r\n") {
		return input, errors.New("SSH 登录用户名不能包含空白字符")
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
	// 按认证方式清理无关凭据字段，避免无用的密码或私钥入库。
	if input.AuthType == AuthPassword {
		input.PrivateKey = ""
		input.Passphrase = ""
	} else {
		input.Password = ""
	}
	if len([]rune(input.Password)) > 256 {
		return input, errors.New("SSH 登录密码不能超过 256 个字符")
	}
	if len(input.PrivateKey) > maxPrivateKeyBytes {
		return input, errors.New("私钥内容过大，不能超过 256 KiB")
	}
	if len([]rune(input.Passphrase)) > 256 {
		return input, errors.New("私钥口令不能超过 256 个字符")
	}
	if len([]rune(input.Description)) > 500 {
		return input, errors.New("账号备注不能超过 500 个字符")
	}
	if containsControlRune(input.Description) {
		return input, errors.New("账号备注不能包含控制字符")
	}
	return input, nil
}

// normalizeAllowedUserIDs 校验并整理项目允许访问的普通成员用户 ID：
// 去除首尾空白与重复项，并拒绝不存在或非普通成员的用户。
func normalizeAllowedUserIDs(c *Config, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	normalized := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		user := findUser(c, id)
		if user == nil || user.Role != RoleMember {
			return nil, errors.New("允许访问的用户不存在或不是普通成员")
		}
		seen[id] = struct{}{}
		normalized = append(normalized, id)
	}
	if len(normalized) == 0 {
		return nil, nil
	}
	return normalized, nil
}

// containsString 判断字符串切片是否包含指定值。
func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// removeUserFromProjectAccess 从全部项目的允许用户列表中移除指定用户 ID。
func removeUserFromProjectAccess(c *Config, userID string) {
	for _, project := range c.Projects {
		if !containsString(project.AllowedUsers, userID) {
			continue
		}
		remaining := project.AllowedUsers[:0]
		for _, id := range project.AllowedUsers {
			if id != userID {
				remaining = append(remaining, id)
			}
		}
		project.AllowedUsers = remaining
	}
}

// findUser 按 ID 查找用户，调用方需要持有读写锁。
func findUser(c *Config, userID string) *User {
	for _, user := range c.Users {
		if user.ID == userID {
			return user
		}
	}
	return nil
}

// validateProjectName 校验项目名称。
func validateProjectName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("项目名称不能为空")
	}
	if len([]rune(name)) > 64 {
		return errors.New("项目名称不能超过 64 个字符")
	}
	if containsControlRune(name) {
		return errors.New("项目名称不能包含控制字符")
	}
	return nil
}

// validateGroupName 校验服务器或项目分组名称长度与字符范围。
func validateGroupName(group string) error {
	if len([]rune(group)) > 64 {
		return errors.New("分组名称不能超过 64 个字符")
	}
	if containsControlRune(group) {
		return errors.New("分组名称不能包含控制字符")
	}
	return nil
}

// validateProjectDescription 校验项目描述长度。
func validateProjectDescription(description string) error {
	if len([]rune(description)) > 500 {
		return errors.New("项目描述不能超过 500 个字符")
	}
	if containsControlRune(description) {
		return errors.New("项目描述不能包含控制字符")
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
// bcrypt 最多处理 72 字节密码，因此除最少 6 个字符外，还需限制总字节数不超过 72，
// 避免中文等多字节密码在哈希阶段才失败。
func validatePassword(password string) error {
	if len([]rune(password)) < 6 {
		return errors.New("密码长度不能少于 6 个字符")
	}
	if len(password) > maxPasswordBytes {
		return errors.New("密码过长：最多支持 72 字节（约 72 个西文字符或 24 个中文字符）")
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
