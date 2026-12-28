package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"
)

const (
	// maxReloadFileBytes 是重载流程允许读取的单个 .new 文件大小上限（16 MiB）。
	maxReloadFileBytes = 16 << 20
	// configNewSuffix、dataNewSuffix 与对应的 .old 后缀构成配置热加载的文件约定。
	configNewSuffix = ".new"
	dataNewSuffix   = ".new"
	oldSuffix       = ".old"
)

// ReloadResult 描述一次配置热加载成功后的摘要信息。
type ReloadResult struct {
	// AppliedFiles 是本次实际替换的正式文件名，例如 config.yaml、data.yaml。
	AppliedFiles []string
	// Users、Projects、Servers 是重载后内存快照中的业务数据数量。
	Users    int
	Projects int
	Servers  int
	// RestartRequired 列出本次修改中只写入配置、需要重启服务才能生效的配置项。
	RestartRequired []string
	// Warnings 记录重载已完成但需要提示的清理失败等非致命问题。
	Warnings []string
}

// Summary 生成适合命令行与日志输出的中文摘要。
func (r *ReloadResult) Summary() string {
	if r == nil {
		return "重载成功"
	}
	msg := fmt.Sprintf("重载成功：已应用 %s（用户 %d，项目 %d，服务器 %d）。",
		strings.Join(r.AppliedFiles, "、"), r.Users, r.Projects, r.Servers)
	if len(r.RestartRequired) > 0 {
		msg += "需重启生效：" + strings.Join(r.RestartRequired, "、") + "。"
	} else {
		msg += "无需重启。"
	}
	if len(r.Warnings) > 0 {
		msg += "警告：" + strings.Join(r.Warnings, "，") + "。"
	}
	return msg
}

// dataDraftFile 是读取 data.yaml.new 时使用的独立草稿结构。
// 草稿结构接受 *_plain 明文凭据字段；转换后明文只保留在内存快照中，写回正式 data.yaml 前统一加密，不会落盘。
type dataDraftFile struct {
	Users    []*User         `yaml:"users"`
	Projects []*projectDraft `yaml:"projects"`
}

// projectDraft 是 data.yaml.new 中项目的草稿结构。
type projectDraft struct {
	ID           string         `yaml:"id"`
	Name         string         `yaml:"name"`
	Description  string         `yaml:"description"`
	Group        string         `yaml:"group,omitempty"`
	AllowedUsers []string       `yaml:"allowed_users,omitempty"`
	CreatedAt    time.Time      `yaml:"created_at"`
	Servers      []*serverDraft `yaml:"servers"`
}

// serverDraft 是 data.yaml.new 中服务器的草稿结构。
type serverDraft struct {
	ID                 string          `yaml:"id"`
	Name               string          `yaml:"name"`
	Group              string          `yaml:"group,omitempty"`
	Host               string          `yaml:"host"`
	Port               int             `yaml:"port"`
	HostKeyFingerprint string          `yaml:"host_key_fingerprint,omitempty"`
	Description        string          `yaml:"description,omitempty"`
	MonitorEnabled     *bool           `yaml:"monitor_enabled,omitempty"`
	DiskMounts         []string        `yaml:"disk_mounts,omitempty"`
	Accounts           []*accountDraft `yaml:"accounts"`
	DefaultAccountID   string          `yaml:"default_account_id"`
	CreatedAt          time.Time       `yaml:"created_at"`
	UpdatedAt          time.Time       `yaml:"updated_at"`
}

// accountDraft 是 data.yaml.new 中服务器账号的草稿结构，额外接受仅用于热加载的明文凭据字段。
type accountDraft struct {
	ID              string    `yaml:"id"`
	Username        string    `yaml:"username"`
	AuthType        AuthType  `yaml:"auth_type"`
	Password        string    `yaml:"password,omitempty"`
	PrivateKey      string    `yaml:"private_key,omitempty"`
	Passphrase      string    `yaml:"passphrase,omitempty"`
	PasswordPlain   string    `yaml:"password_plain,omitempty"`
	PrivateKeyPlain string    `yaml:"private_key_plain,omitempty"`
	PassphrasePlain string    `yaml:"passphrase_plain,omitempty"`
	Description     string    `yaml:"description,omitempty"`
	CreatedAt       time.Time `yaml:"created_at"`
	UpdatedAt       time.Time `yaml:"updated_at"`
}

// fileSnapshot 保存正式文件在重载前的原始内容，供生成 .old 与替换失败回滚使用。
type fileSnapshot struct {
	exists bool
	data   []byte
}

// Reload 在 Store 写锁内完成一次配置热加载：读取 .new、校验完整快照、生成 .old、原子替换正式文件并切换内存快照。
// 任何校验失败都不会改动正式文件、.old 与内存状态，且保留 .new 文件。
// 变更回调在释放写锁后调用，避免回调读取最新快照时与写锁互相等待。
func (s *Store) Reload() (*ReloadResult, error) {
	s.mu.Lock()
	result, err := s.reloadLocked()
	var changeHook func()
	if err == nil {
		changeHook = s.changeHook
	}
	s.mu.Unlock()
	if err == nil && changeHook != nil {
		changeHook()
	}
	return result, err
}

// reloadLocked 在已持有 Store 写锁的前提下执行完整重载流程。
func (s *Store) reloadLocked() (*ReloadResult, error) {
	configNewPath := s.path + configNewSuffix
	dataNewPath := s.dataPath + dataNewSuffix
	configRaw, configNew, configErr := readReloadInput(configNewPath, "config.yaml.new", false)
	dataRaw, dataNew, dataErr := readReloadInput(dataNewPath, "data.yaml.new", true)
	if configErr != nil {
		return nil, formatReloadError(configErr, dataNew)
	}
	if dataErr != nil {
		return nil, formatReloadError(dataErr, dataNew)
	}
	if !configNew && !dataNew {
		return nil, errors.New("没有待应用文件（请先准备 config.yaml.new 或 data.yaml.new）")
	}

	previous := clone(s.cfg)
	if previous == nil {
		previous = defaultConfig()
	}
	next := clone(previous)

	// config.yaml.new 与启动时使用相同的严格字段与取值规则校验，默认值只补到内存，不写回 .new 内容。
	if configNew {
		loaded, err := parseConfigFileStrict(configRaw)
		if err != nil {
			return nil, formatReloadError(fmt.Errorf("配置校验失败（config.yaml.new）：%w", err), dataNew)
		}
		next.Server = loaded.Server
		next.Monitor = loaded.MonitorConfig
		next.Log = loaded.Log
		next.Terminal = loaded.Terminal
		next.ProjectExchange = loaded.ProjectExchange
	}

	// data.yaml.new 是全量替换文件：用当前 secret.key 解密密文字段，并转换明文草稿字段。
	if dataNew {
		users, projects, err := parseDataDraftStrict(dataRaw, s.key)
		if err != nil {
			return nil, formatReloadError(fmt.Errorf("数据校验失败（data.yaml.new）：%w", err), true)
		}
		next.Users = users
		next.Projects = projects
	}
	normalizeDataSlices(next)

	// data.yaml.new 是全量替换文件，替换时必须校验完整业务数据完整性；
	// 只替换 config.yaml 时沿用启动时已加载的数据快照，不额外套用启动流程未执行的业务约束。
	if dataNew {
		if err := validateReloadSnapshot(next); err != nil {
			return nil, formatReloadError(fmt.Errorf("数据校验失败：%w", err), dataNew)
		}
	}

	// 提前准备要写入的完整内容，避免替换到一半才发现序列化或加密失败。
	configPayload := configRaw
	var dataPayload []byte
	if dataNew {
		payload, err := s.marshalData(next)
		if err != nil {
			return nil, formatReloadError(fmt.Errorf("生成 data.yaml 内容失败：%w", err), true)
		}
		dataPayload = payload
	}

	// 保存正式文件原内容，既用于生成 .old，也用于第二个文件替换失败时恢复第一个文件。
	configOriginal, err := snapshotFile(s.path, "config.yaml")
	if err != nil {
		return nil, formatReloadError(err, dataNew)
	}
	dataOriginal, err := snapshotFile(s.dataPath, "data.yaml")
	if err != nil {
		return nil, formatReloadError(err, dataNew)
	}

	// 只为本次实际替换且正式文件原本存在的文件生成或覆盖 .old；复制失败时正式文件尚未改动。
	if configNew && configOriginal.exists {
		if err := writeFileAtomically(s.dir, s.path+oldSuffix, ".config-old-*.tmp", configOriginal.data); err != nil {
			return nil, formatReloadError(fmt.Errorf("生成 config.yaml.old 失败：%w", err), dataNew)
		}
	}
	if dataNew && dataOriginal.exists {
		if err := writeFileAtomically(s.dir, s.dataPath+oldSuffix, ".data-old-*.tmp", dataOriginal.data); err != nil {
			return nil, formatReloadError(fmt.Errorf("生成 data.yaml.old 失败：%w", err), dataNew)
		}
	}

	// 原子替换正式文件：config.yaml 写入校验后的 .new 原文，data.yaml 写入重新加密序列化后的完整内容。
	configReplaced := false
	if configNew {
		if err := writeFileAtomically(s.dir, s.path, ".config-*.tmp", configPayload); err != nil {
			return nil, formatReloadError(fmt.Errorf("替换 config.yaml 失败：%w", err), dataNew)
		}
		configReplaced = true
	}
	if dataNew {
		if err := writeFileAtomically(s.dir, s.dataPath, ".data-*.tmp", dataPayload); err != nil {
			rollbackErr := error(nil)
			if configReplaced {
				rollbackErr = restoreFileSnapshot(s, s.path, configOriginal, ".config-*.tmp")
			}
			if rollbackErr != nil {
				return nil, fmt.Errorf("替换 data.yaml 失败：%w。恢复 config.yaml 也失败：%v，请使用 %s 手工恢复", err, rollbackErr, s.path+oldSuffix)
			}
			return nil, formatReloadError(fmt.Errorf("替换 data.yaml 失败：%w，已恢复 config.yaml", err), true)
		}
	}

	// 先在写锁内刷新运行时组件；刷新失败时回滚正式文件，不切换内存快照。
	if s.reloadHook != nil {
		if err := s.reloadHook(next); err != nil {
			var rollbackErrs []string
			if dataNew {
				if restoreErr := restoreFileSnapshot(s, s.dataPath, dataOriginal, ".data-*.tmp"); restoreErr != nil {
					rollbackErrs = append(rollbackErrs, fmt.Sprintf("恢复 data.yaml 失败：%v", restoreErr))
				}
			}
			if configNew {
				if restoreErr := restoreFileSnapshot(s, s.path, configOriginal, ".config-*.tmp"); restoreErr != nil {
					rollbackErrs = append(rollbackErrs, fmt.Sprintf("恢复 config.yaml 失败：%v", restoreErr))
				}
			}
			if len(rollbackErrs) > 0 {
				return nil, fmt.Errorf("刷新运行时配置失败：%w。恢复正式文件也失败：%s，请使用 .old 手工恢复", err, strings.Join(rollbackErrs, "；"))
			}
			return nil, formatReloadError(fmt.Errorf("刷新运行时配置失败，已恢复正式文件：%w", err), dataNew)
		}
	}

	// 内存快照一次性切换；变更回调由 Reload 在释放写锁后触发。
	s.cfg = next

	// 删除已应用的 .new；删除失败只警告，不重复应用也不会让本次重载失败。
	result := &ReloadResult{
		Users:           len(next.Users),
		Projects:        len(next.Projects),
		RestartRequired: restartRequiredFields(previous, next),
	}
	if configNew {
		result.AppliedFiles = append(result.AppliedFiles, configFileName)
		if err := os.Remove(configNewPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			result.Warnings = append(result.Warnings, fmt.Sprintf("删除 config.yaml.new 失败：%v", err))
		}
	}
	if dataNew {
		result.AppliedFiles = append(result.AppliedFiles, dataFileName)
		if err := os.Remove(dataNewPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			result.Warnings = append(result.Warnings, fmt.Sprintf("删除 data.yaml.new 失败：%v", err))
		}
	}
	for _, project := range next.Projects {
		if project != nil {
			result.Servers += len(project.Servers)
		}
	}
	return result, nil
}

// formatReloadError 在失败信息中提示待应用文件被保留；涉及 data.yaml.new 时提示可能含明文凭据。
func formatReloadError(err error, dataNew bool) error {
	if dataNew {
		return fmt.Errorf("%w。data.yaml.new 已保留且可能含明文凭据，请妥善保管", err)
	}
	return fmt.Errorf("%w。待应用文件已保留", err)
}

// readReloadInput 以不跟随符号链接的方式读取重载 .new 文件。
// 文件不存在时返回 exists=false；存在但校验失败时返回 exists=true 与具体原因。
func readReloadInput(path, label string, requireSecretPerm bool) ([]byte, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("检查 %s 失败：%w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, true, fmt.Errorf("%s 不能是符号链接", label)
	}
	if !info.Mode().IsRegular() {
		return nil, true, fmt.Errorf("%s 必须是普通文件", label)
	}
	if requireSecretPerm && info.Mode().Perm()&0o077 != 0 {
		return nil, true, fmt.Errorf("%s 权限过宽（%04o），不能向其他用户开放访问，请执行 chmod 600 收紧权限", label, info.Mode().Perm())
	}
	file, err := openNoFollow(path)
	if err != nil {
		return nil, true, fmt.Errorf("打开 %s 失败：%w", label, err)
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil {
		return nil, true, fmt.Errorf("读取 %s 信息失败：%w", label, err)
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return nil, true, fmt.Errorf("%s 在读取过程中被替换或不是普通文件", label)
	}
	if requireSecretPerm && openedInfo.Mode().Perm()&0o077 != 0 {
		return nil, true, fmt.Errorf("%s 权限过宽（%04o），不能向其他用户开放访问，请执行 chmod 600 收紧权限", label, openedInfo.Mode().Perm())
	}
	if openedInfo.Size() <= 0 {
		return nil, true, fmt.Errorf("%s 不能为空", label)
	}
	if openedInfo.Size() > maxReloadFileBytes {
		return nil, true, fmt.Errorf("%s 超过 16 MiB 大小上限", label)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxReloadFileBytes+1))
	if err != nil {
		return nil, true, fmt.Errorf("读取 %s 失败：%w", label, err)
	}
	if len(raw) == 0 || len(bytes.TrimSpace(raw)) == 0 {
		return nil, true, fmt.Errorf("%s 不能为空", label)
	}
	if len(raw) > maxReloadFileBytes {
		return nil, true, fmt.Errorf("%s 超过 16 MiB 大小上限", label)
	}
	return raw, true, nil
}

// parseConfigFileStrict 按与启动时一致的严格字段规则解析配置内容，并在内存中补齐默认值。
func parseConfigFileStrict(raw []byte) (configFile, error) {
	var loaded configFile
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&loaded); err != nil && !errors.Is(err, io.EOF) {
		return loaded, fmt.Errorf("解析配置文件失败：%w", err)
	}
	if _, err := normalizeServerConfig(&loaded.Server); err != nil {
		return loaded, err
	}
	monitorCfg, _, err := resolveMonitorFileConfig(loaded.Monitor)
	if err != nil {
		return loaded, err
	}
	loaded.MonitorConfig = monitorCfg
	if _, err := normalizeLogConfig(&loaded.Log); err != nil {
		return loaded, err
	}
	if _, err := normalizeTerminalConfig(&loaded.Terminal); err != nil {
		return loaded, err
	}
	if _, err := normalizeProjectExchangeConfig(&loaded.ProjectExchange); err != nil {
		return loaded, err
	}
	return loaded, nil
}

// parseDataDraftStrict 解析 data.yaml.new 草稿并转换为内存业务数据。
// 密文字段使用当前 secret.key 解密，*_plain 字段按原样使用；明文只存在于内存快照，写回正式 data.yaml 前统一加密。
func parseDataDraftStrict(raw []byte, key []byte) ([]*User, []*Project, error) {
	var draft dataDraftFile
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&draft); err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, fmt.Errorf("解析数据文件失败：%w", err)
	}
	projects := make([]*Project, 0, len(draft.Projects))
	for _, projectDraft := range draft.Projects {
		if projectDraft == nil {
			continue
		}
		project := &Project{
			ID:          projectDraft.ID,
			Name:        projectDraft.Name,
			Description: projectDraft.Description,
			Group:       projectDraft.Group,
			CreatedAt:   projectDraft.CreatedAt,
			Servers:     []*Server{},
		}
		if projectDraft.AllowedUsers != nil {
			project.AllowedUsers = append([]string(nil), projectDraft.AllowedUsers...)
		}
		for _, serverDraft := range projectDraft.Servers {
			if serverDraft == nil {
				continue
			}
			server := &Server{
				ID:                 serverDraft.ID,
				Name:               serverDraft.Name,
				Group:              serverDraft.Group,
				Host:               serverDraft.Host,
				Port:               serverDraft.Port,
				HostKeyFingerprint: serverDraft.HostKeyFingerprint,
				Description:        serverDraft.Description,
				MonitorEnabled:     cloneBoolPointer(serverDraft.MonitorEnabled),
				DefaultAccountID:   serverDraft.DefaultAccountID,
				CreatedAt:          serverDraft.CreatedAt,
				UpdatedAt:          serverDraft.UpdatedAt,
				Accounts:           []*ServerAccount{},
			}
			mounts, err := NormalizeDiskMounts(serverDraft.DiskMounts)
			if err != nil {
				return nil, nil, fmt.Errorf("服务器“%s”配置无效：%w", server.Name, err)
			}
			server.DiskMounts = mounts
			for _, accountDraft := range serverDraft.Accounts {
				if accountDraft == nil {
					continue
				}
				account, err := resolveAccountDraft(accountDraft, key, server.Name)
				if err != nil {
					return nil, nil, err
				}
				server.Accounts = append(server.Accounts, account)
			}
			project.Servers = append(project.Servers, server)
		}
		projects = append(projects, project)
	}
	return cloneUsers(draft.Users), projects, nil
}

// resolveAccountDraft 将账号草稿转换为正式账号模型，同时处理密文字段解密与明文凭据冲突检查。
func resolveAccountDraft(draft *accountDraft, key []byte, serverName string) (*ServerAccount, error) {
	password, err := resolveCredentialValue(key, "password", "password_plain", draft.Password, draft.PasswordPlain, serverName, draft.Username, "密码")
	if err != nil {
		return nil, err
	}
	privateKey, err := resolveCredentialValue(key, "private_key", "private_key_plain", draft.PrivateKey, draft.PrivateKeyPlain, serverName, draft.Username, "私钥")
	if err != nil {
		return nil, err
	}
	passphrase, err := resolveCredentialValue(key, "passphrase", "passphrase_plain", draft.Passphrase, draft.PassphrasePlain, serverName, draft.Username, "私钥口令")
	if err != nil {
		return nil, err
	}
	return &ServerAccount{
		ID:          draft.ID,
		Username:    draft.Username,
		AuthType:    draft.AuthType,
		Password:    password,
		PrivateKey:  privateKey,
		Passphrase:  passphrase,
		Description: draft.Description,
		CreatedAt:   draft.CreatedAt,
		UpdatedAt:   draft.UpdatedAt,
	}, nil
}

// resolveCredentialValue 解析一对密文字段与明文字段：空字符串视为未提供；
// 同一对字段同时提供时报错；仅明文时原样使用，仅密文时使用当前密钥解密。
func resolveCredentialValue(key []byte, cipherField, plainField, cipherValue, plainValue, serverName, accountName, label string) (string, error) {
	if plainValue != "" && cipherValue != "" {
		return "", fmt.Errorf("服务器“%s”账号“%s”同时提供了 %s 与 %s，两者不能同时提供，只能保留其中一个", serverName, accountName, cipherField, plainField)
	}
	if plainValue != "" {
		// 明文原样使用，不解析任何前缀。
		return plainValue, nil
	}
	if cipherValue == "" {
		return "", nil
	}
	plain, err := decryptSecret(key, cipherValue)
	if err != nil {
		return "", fmt.Errorf("解密服务器“%s”账号“%s”的%s失败：%w", serverName, accountName, label, err)
	}
	return plain, nil
}

// snapshotFile 以不跟随符号链接的方式读取正式文件原内容，文件不存在时返回 exists=false。
func snapshotFile(path, label string) (fileSnapshot, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fileSnapshot{}, nil
		}
		return fileSnapshot{}, fmt.Errorf("检查%s失败：%w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fileSnapshot{}, fmt.Errorf("%s 不能是符号链接", label)
	}
	if !info.Mode().IsRegular() {
		return fileSnapshot{}, fmt.Errorf("%s 必须是普通文件", label)
	}
	file, err := openNoFollow(path)
	if err != nil {
		return fileSnapshot{}, fmt.Errorf("打开%s失败：%w", label, err)
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil {
		return fileSnapshot{}, fmt.Errorf("读取%s信息失败：%w", label, err)
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return fileSnapshot{}, fmt.Errorf("%s 在读取过程中被替换或不是普通文件", label)
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return fileSnapshot{}, fmt.Errorf("读取%s失败：%w", label, err)
	}
	return fileSnapshot{exists: true, data: data}, nil
}

// restoreFileSnapshot 在第二个文件替换失败时恢复第一个文件；原文件不存在时删除本次新建的文件。
func restoreFileSnapshot(s *Store, path string, original fileSnapshot, tmpPattern string) error {
	if !original.exists {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return writeFileAtomically(s.dir, path, tmpPattern, original.data)
}

// restartRequiredFields 比较新旧配置，列出只保存到配置文件和内存快照、需要重启才生效的项目。
func restartRequiredFields(previous, next *Config) []string {
	fields := make([]string, 0, 3)
	if previous.Server.Port != next.Server.Port {
		fields = append(fields, "server.port")
	}
	if previous.Log.Dir != next.Log.Dir {
		fields = append(fields, "log.dir")
	}
	if previous.Log.RetentionDays != next.Log.RetentionDays {
		fields = append(fields, "log.retention_days")
	}
	return fields
}

// validateReloadSnapshot 对 data.yaml.new 替换后的完整业务数据快照做完整性校验，
// 强制要求至少一名管理员、至少一个项目和一台服务器。
func validateReloadSnapshot(c *Config) error {
	userIDs := make(map[string]struct{}, len(c.Users))
	usernames := make(map[string]struct{}, len(c.Users))
	adminCount := 0
	for index, user := range c.Users {
		if user == nil {
			return fmt.Errorf("第 %d 个用户配置为空", index+1)
		}
		if user.ID == "" {
			return fmt.Errorf("第 %d 个用户缺少 ID", index+1)
		}
		if _, exists := userIDs[user.ID]; exists {
			return fmt.Errorf("用户 ID 重复：%s", user.ID)
		}
		userIDs[user.ID] = struct{}{}
		if err := validateUsername(user.Username); err != nil {
			return fmt.Errorf("用户“%s”不合法：%w", user.Username, err)
		}
		lowerName := strings.ToLower(user.Username)
		if _, exists := usernames[lowerName]; exists {
			return fmt.Errorf("用户名重复（不区分大小写）：%s", user.Username)
		}
		usernames[lowerName] = struct{}{}
		if !user.Role.Valid() {
			return fmt.Errorf("用户“%s”的角色不合法：%s", user.Username, user.Role)
		}
		if user.Role == RoleAdmin {
			adminCount++
		}
		if user.PasswordHash == "" {
			return fmt.Errorf("用户“%s”缺少密码哈希", user.Username)
		}
		if _, err := bcrypt.Cost([]byte(user.PasswordHash)); err != nil {
			return fmt.Errorf("用户“%s”的密码哈希不是有效的 bcrypt 格式", user.Username)
		}
	}

	projectIDs := make(map[string]struct{}, len(c.Projects))
	projectNames := make(map[string]struct{}, len(c.Projects))
	serverIDs := make(map[string]struct{})
	accountIDs := make(map[string]struct{})
	totalServers := 0
	for projectIndex, project := range c.Projects {
		if project == nil {
			return fmt.Errorf("第 %d 个项目配置为空", projectIndex+1)
		}
		if project.ID == "" {
			return fmt.Errorf("第 %d 个项目缺少 ID", projectIndex+1)
		}
		if _, exists := projectIDs[project.ID]; exists {
			return fmt.Errorf("项目 ID 重复：%s", project.ID)
		}
		projectIDs[project.ID] = struct{}{}
		if err := validateProjectName(project.Name); err != nil {
			return fmt.Errorf("项目“%s”不合法：%w", project.Name, err)
		}
		lowerProjectName := strings.ToLower(project.Name)
		if _, exists := projectNames[lowerProjectName]; exists {
			return fmt.Errorf("项目名称重复（不区分大小写）：%s", project.Name)
		}
		projectNames[lowerProjectName] = struct{}{}
		if err := validateProjectDescription(project.Description); err != nil {
			return fmt.Errorf("项目“%s”描述不合法：%w", project.Name, err)
		}
		if err := validateGroupName(project.Group); err != nil {
			return fmt.Errorf("项目“%s”分组不合法：%w", project.Name, err)
		}
		for _, userID := range project.AllowedUsers {
			if strings.TrimSpace(userID) == "" {
				return fmt.Errorf("项目“%s”的 allowed_users 包含空的用户 ID", project.Name)
			}
			user := findUser(c, userID)
			if user == nil {
				return fmt.Errorf("项目“%s”的 allowed_users 引用了不存在的用户：%s", project.Name, userID)
			}
			if user.Role != RoleMember {
				return fmt.Errorf("项目“%s”的 allowed_users 引用了非普通成员用户：%s", project.Name, userID)
			}
		}

		for serverIndex, server := range project.Servers {
			totalServers++
			if server == nil {
				return fmt.Errorf("项目“%s”第 %d 台服务器配置为空", project.Name, serverIndex+1)
			}
			if server.ID == "" {
				return fmt.Errorf("项目“%s”第 %d 台服务器缺少 ID", project.Name, serverIndex+1)
			}
			if _, exists := serverIDs[server.ID]; exists {
				return fmt.Errorf("服务器 ID 重复：%s", server.ID)
			}
			serverIDs[server.ID] = struct{}{}
			if err := validateReloadServerFields(server); err != nil {
				return fmt.Errorf("项目“%s”服务器“%s”不合法：%w", project.Name, server.Name, err)
			}
			if len(server.Accounts) == 0 {
				return fmt.Errorf("服务器“%s”至少需要一个登录账号", server.Name)
			}
			if len(server.Accounts) > MaxServerAccounts {
				return fmt.Errorf("服务器“%s”最多配置 %d 个登录账号", server.Name, MaxServerAccounts)
			}
			accountNames := make(map[string]struct{}, len(server.Accounts))
			for accountIndex, account := range server.Accounts {
				if account == nil {
					return fmt.Errorf("服务器“%s”第 %d 个账号配置为空", server.Name, accountIndex+1)
				}
				if account.ID == "" {
					return fmt.Errorf("服务器“%s”第 %d 个账号缺少 ID", server.Name, accountIndex+1)
				}
				if _, exists := accountIDs[account.ID]; exists {
					return fmt.Errorf("账号 ID 重复：%s", account.ID)
				}
				accountIDs[account.ID] = struct{}{}
				if err := validateReloadAccount(account); err != nil {
					return fmt.Errorf("服务器“%s”账号“%s”不合法：%w", server.Name, account.Username, err)
				}
				lowerAccountName := strings.ToLower(account.Username)
				if _, exists := accountNames[lowerAccountName]; exists {
					return fmt.Errorf("服务器“%s”下已存在相同 SSH 用户名的账号：%s", server.Name, account.Username)
				}
				accountNames[lowerAccountName] = struct{}{}
			}
			if server.DefaultAccountID == "" {
				return fmt.Errorf("服务器“%s”缺少 default_account_id", server.Name)
			}
			if server.AccountByID(server.DefaultAccountID) == nil {
				return fmt.Errorf("服务器“%s”的 default_account_id 无效：%s", server.Name, server.DefaultAccountID)
			}
		}
	}

	if adminCount == 0 {
		return errors.New("数据中至少需要保留一名管理员")
	}
	if len(c.Projects) == 0 {
		return errors.New("数据中至少需要保留一个项目")
	}
	if totalServers == 0 {
		return errors.New("数据中至少需要保留一台服务器")
	}
	return nil
}

// validateReloadServerFields 校验重载数据中服务器主机信息的合法性。
func validateReloadServerFields(server *Server) error {
	if strings.TrimSpace(server.Name) == "" {
		return errors.New("服务器名称不能为空")
	}
	if len([]rune(server.Name)) > 64 {
		return errors.New("服务器名称不能超过 64 个字符")
	}
	if containsControlRune(server.Name) {
		return errors.New("服务器名称不能包含控制字符")
	}
	if err := validateGroupName(server.Group); err != nil {
		return err
	}
	if strings.TrimSpace(server.Host) == "" {
		return errors.New("主机地址不能为空")
	}
	if len([]rune(server.Host)) > 255 {
		return errors.New("主机地址不能超过 255 个字符")
	}
	if containsControlRune(server.Host) || strings.ContainsAny(server.Host, " \t\r\n") {
		return errors.New("主机地址包含非法空白或控制字符")
	}
	if server.Port < 1 || server.Port > 65535 {
		return errors.New("端口号必须在 1 到 65535 之间")
	}
	if len([]rune(server.Description)) > 500 {
		return errors.New("备注不能超过 500 个字符")
	}
	if containsControlRune(server.Description) {
		return errors.New("备注不能包含控制字符")
	}
	if _, err := NormalizeDiskMounts(server.DiskMounts); err != nil {
		return err
	}
	return nil
}

// validateReloadAccount 校验重载数据中账号字段、凭据与认证方式是否匹配。
func validateReloadAccount(account *ServerAccount) error {
	if strings.TrimSpace(account.Username) == "" {
		return errors.New("SSH 登录用户名不能为空")
	}
	if len([]rune(account.Username)) > 128 {
		return errors.New("SSH 登录用户名不能超过 128 个字符")
	}
	if containsControlRune(account.Username) || strings.ContainsAny(account.Username, " \t\r\n") {
		return errors.New("SSH 登录用户名不能包含空白或控制字符")
	}
	if !account.AuthType.Valid() {
		return fmt.Errorf("认证方式不合法：%s", account.AuthType)
	}
	if len([]rune(account.Password)) > 256 {
		return errors.New("SSH 登录密码不能超过 256 个字符")
	}
	if len(account.PrivateKey) > maxPrivateKeyBytes {
		return errors.New("私钥内容过大，不能超过 256 KiB")
	}
	if len([]rune(account.Passphrase)) > 256 {
		return errors.New("私钥口令不能超过 256 个字符")
	}
	if len([]rune(account.Description)) > 500 {
		return errors.New("账号备注不能超过 500 个字符")
	}
	if containsControlRune(account.Description) {
		return errors.New("账号备注不能包含控制字符")
	}
	switch account.AuthType {
	case AuthPassword:
		if account.Password == "" {
			return errors.New("使用密码认证时必须提供密码")
		}
		if account.PrivateKey != "" {
			return errors.New("密码认证账号不能配置私钥")
		}
		if account.Passphrase != "" {
			return errors.New("私钥口令只能用于保护带口令的私钥，密码认证账号不能配置私钥口令")
		}
	case AuthPrivateKey:
		if strings.TrimSpace(account.PrivateKey) == "" {
			return errors.New("使用私钥认证时必须提供私钥内容")
		}
		if account.Password != "" {
			return errors.New("私钥认证账号不能配置密码")
		}
	}
	return nil
}
