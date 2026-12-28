package config

import (
	"fmt"
	"strings"
	"time"
)

// maxImportedProjectNameRunes 与项目名称校验保持一致的最大字符数。
const maxImportedProjectNameRunes = 64

// ImportedProject 是从项目迁移包导入的项目数据。
type ImportedProject struct {
	Name        string
	Description string
	Group       string
	Servers     []ImportedServer
}

// ImportedServer 是导入项目中的单台服务器配置。
type ImportedServer struct {
	Input               ServerInput
	Accounts            []ServerAccountInput
	DefaultAccountIndex int
	HostKeyFingerprint  string
}

// ImportProject 将一个项目及其全部服务器一次性导入当前服务。
// 项目与服务器都会生成新的本地 ID；项目名称重名时自动追加“（导入）”序号。
// 导入项目不继承旧服务的用户授权，默认仅管理员可访问。
// 服务器配置先在内存中完整校验，全部通过后通过一次 update 原子写入 data.yaml，
// 并由 saveData 使用当前服务自己的 secret.key 重新加密服务器凭据。
func (s *Store) ImportProject(input ImportedProject) (*Project, error) {
	name := strings.TrimSpace(input.Name)
	description := strings.TrimSpace(input.Description)
	group := strings.TrimSpace(input.Group)
	if err := validateProjectName(name); err != nil {
		return nil, err
	}
	if err := validateProjectDescription(description); err != nil {
		return nil, err
	}
	if err := validateGroupName(group); err != nil {
		return nil, err
	}
	servers, err := prepareImportedServers(input.Servers)
	if err != nil {
		return nil, err
	}

	var created *Project
	err = s.update(func(c *Config) error {
		now := time.Now().UTC()
		project := buildImportedProject(uniqueImportedProjectName(c.Projects, name), description, group, servers, now)
		c.Projects = append(c.Projects, project)
		created = project
		return nil
	})
	if err != nil {
		return nil, err
	}
	return cloneProject(created), nil
}

// preparedImportedServer 是已完成规范化与校验、可直接写入存储的导入服务器。
type preparedImportedServer struct {
	Input               ServerInput
	Accounts            []ServerAccountInput
	DefaultAccountIndex int
	HostKeyFingerprint  string
}

// prepareImportedServers 校验导入服务器并复用页面新增时的全部字段规则。
func prepareImportedServers(items []ImportedServer) ([]preparedImportedServer, error) {
	servers := make([]preparedImportedServer, 0, len(items))
	for i, item := range items {
		normalized, err := normalizeServerInput(item.Input)
		if err != nil {
			return nil, fmt.Errorf("第 %d 台服务器配置无效：%w", i+1, err)
		}
		fingerprint := strings.TrimSpace(item.HostKeyFingerprint)
		if len([]rune(fingerprint)) > 256 {
			return nil, fmt.Errorf("第 %d 台服务器配置无效：主机密钥指纹不能超过 256 个字符", i+1)
		}
		if len(item.Accounts) == 0 {
			return nil, fmt.Errorf("第 %d 台服务器配置无效：至少需要配置一个登录账号", i+1)
		}
		if len(item.Accounts) > MaxServerAccounts {
			return nil, fmt.Errorf("第 %d 台服务器配置无效：登录账号不能超过 %d 个", i+1, MaxServerAccounts)
		}
		if item.DefaultAccountIndex < 0 || item.DefaultAccountIndex >= len(item.Accounts) {
			return nil, fmt.Errorf("第 %d 台服务器配置无效：默认登录账号索引不合法", i+1)
		}
		accounts := make([]ServerAccountInput, 0, len(item.Accounts))
		seenUsernames := make(map[string]bool, len(item.Accounts))
		for j, rawAccount := range item.Accounts {
			account, err := normalizeServerAccountInput(rawAccount)
			if err != nil {
				return nil, fmt.Errorf("第 %d 台服务器第 %d 个登录账号无效：%w", i+1, j+1, err)
			}
			key := strings.ToLower(account.Username)
			if seenUsernames[key] {
				return nil, fmt.Errorf("第 %d 台服务器配置无效：存在重复的 SSH 用户名 %q", i+1, account.Username)
			}
			seenUsernames[key] = true
			accounts = append(accounts, account)
		}
		servers = append(servers, preparedImportedServer{
			Input:               normalized,
			Accounts:            accounts,
			DefaultAccountIndex: item.DefaultAccountIndex,
			HostKeyFingerprint:  fingerprint,
		})
	}
	return servers, nil
}

// buildImportedProject 根据已校验服务器创建项目及服务器、账号实体。
// 凭据此时保持明文，写入磁盘时由 saveData 统一使用当前服务的密钥加密。
func buildImportedProject(name, description, group string, servers []preparedImportedServer, now time.Time) *Project {
	project := &Project{
		ID:          newID(),
		Name:        name,
		Description: description,
		Group:       group,
		CreatedAt:   now,
		Servers:     make([]*Server, 0, len(servers)),
	}
	for _, item := range servers {
		normalized := item.Input
		accounts := make([]*ServerAccount, 0, len(item.Accounts))
		for _, accountInput := range item.Accounts {
			accounts = append(accounts, &ServerAccount{
				ID:          newID(),
				Username:    accountInput.Username,
				AuthType:    accountInput.AuthType,
				Password:    accountInput.Password,
				PrivateKey:  accountInput.PrivateKey,
				Passphrase:  accountInput.Passphrase,
				Description: accountInput.Description,
				CreatedAt:   now,
				UpdatedAt:   now,
			})
		}
		project.Servers = append(project.Servers, &Server{
			ID:                 newID(),
			Name:               normalized.Name,
			Group:              normalized.Group,
			Host:               normalized.Host,
			Port:               normalized.Port,
			HostKeyFingerprint: item.HostKeyFingerprint,
			Description:        normalized.Description,
			MonitorEnabled:     cloneBoolPointer(normalized.MonitorEnabled),
			DiskMounts:         normalized.DiskMounts,
			Accounts:           accounts,
			DefaultAccountID:   accounts[item.DefaultAccountIndex].ID,
			CreatedAt:          now,
			UpdatedAt:          now,
		})
	}
	return project
}

// uniqueImportedProjectName 为导入项目生成不与其他项目重名的名称。
func uniqueImportedProjectName(projects []*Project, base string) string {
	if !importedProjectNameExists(projects, base) {
		return base
	}
	for seq := 1; ; seq++ {
		suffix := "（导入）"
		if seq > 1 {
			suffix = fmt.Sprintf("（导入 %d）", seq)
		}
		candidate := appendProjectNameSuffix(base, suffix)
		if !importedProjectNameExists(projects, candidate) {
			return candidate
		}
	}
}

// importedProjectNameExists 按不区分大小写的方式判断项目名称是否已存在。
func importedProjectNameExists(projects []*Project, name string) bool {
	for _, project := range projects {
		if project != nil && strings.EqualFold(project.Name, name) {
			return true
		}
	}
	return false
}

// appendProjectNameSuffix 在不超过项目名称最大长度的前提下追加导入后缀。
func appendProjectNameSuffix(base, suffix string) string {
	baseRunes := []rune(base)
	suffixRunes := []rune(suffix)
	limit := maxImportedProjectNameRunes - len(suffixRunes)
	if limit < 1 {
		limit = 1
	}
	if len(baseRunes) > limit {
		baseRunes = baseRunes[:limit]
	}
	trimmed := strings.TrimSpace(string(baseRunes))
	if trimmed == "" {
		trimmed = "项目"
	}
	return trimmed + suffix
}
