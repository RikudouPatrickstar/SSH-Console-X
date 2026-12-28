package config

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	// ExternalServerImportPassword 是外部服务器清单中密码留空或未提供密码列时使用的默认密码。
	ExternalServerImportPassword = "123456"
	// externalProjectNamePrefix 是外部导入自动创建项目的名称前缀。
	externalProjectNamePrefix = "外部导入-"
	// externalProjectSuffixAlphabet 刻意去掉 0、1、i、l、o 等容易混淆的字符。
	externalProjectSuffixAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	// externalProjectSuffixLength 是项目名称末尾随机部分的长度。
	externalProjectSuffixLength = 6
	// externalProjectNameRetryLimit 防止随机源异常时无限重试。
	externalProjectNameRetryLimit = 100
)

// generateExternalProjectName 生成“外部导入-时间-随机字符串”形式的唯一项目名称。
// 时间使用服务所在时区的本地时间，便于管理员在项目列表中辨认导入时间；名称冲突时重新生成随机部分。
func generateExternalProjectName(projects []*Project, now time.Time, random io.Reader) (string, error) {
	for attempt := 0; attempt < externalProjectNameRetryLimit; attempt++ {
		suffix, err := randomExternalSuffix(random)
		if err != nil {
			return "", err
		}
		name := externalProjectNamePrefix + now.Local().Format("20060102-150405") + "-" + suffix
		if !importedProjectNameExists(projects, name) {
			return name, nil
		}
	}
	return "", errors.New("生成导入项目名称失败，请稍后重试")
}

// randomExternalSuffix 从无混淆字符表中均匀生成随机后缀。
func randomExternalSuffix(random io.Reader) (string, error) {
	const limit = 256 - (256 % len(externalProjectSuffixAlphabet))
	result := make([]byte, 0, externalProjectSuffixLength)
	buf := make([]byte, 1)
	for len(result) < externalProjectSuffixLength {
		if _, err := io.ReadFull(random, buf); err != nil {
			return "", fmt.Errorf("生成导入项目随机名称失败：%w", err)
		}
		if int(buf[0]) >= limit {
			continue
		}
		result = append(result, externalProjectSuffixAlphabet[int(buf[0])%len(externalProjectSuffixAlphabet)])
	}
	return string(result), nil
}

// ImportExternalProject 将外部服务器清单创建为一个新项目。
// 项目名称固定自动生成，不继承任何成员授权，服务器账号不保留主机密钥指纹。
// 全部服务器在校验通过后通过一次 update 原子写入，并由 saveData 使用当前密钥加密密码。
func (s *Store) ImportExternalProject(items []ImportedServer) (*Project, error) {
	servers, err := prepareImportedServers(items)
	if err != nil {
		return nil, err
	}
	var created *Project
	err = s.update(func(c *Config) error {
		now := time.Now()
		name, err := generateExternalProjectName(c.Projects, now, rand.Reader)
		if err != nil {
			return err
		}
		project := buildImportedProject(name, "", "", servers, now.UTC())
		c.Projects = append(c.Projects, project)
		created = project
		return nil
	})
	if err != nil {
		return nil, err
	}
	return cloneProject(created), nil
}

// InitializeWithImportedProject 完成首次初始化：创建首位管理员，并把导入服务器作为一个新项目。
// 管理员、项目与全部服务器在一次写入中创建，任何校验或保存失败都不会留下部分初始化状态。
func (s *Store) InitializeWithImportedProject(items []ImportedServer, adminUsername, adminPassword string) (*Project, error) {
	if len(items) == 0 {
		return nil, errors.New("导入文件中没有有效的服务器账号")
	}
	servers, err := prepareImportedServers(items)
	if err != nil {
		return nil, err
	}
	adminUsername = strings.TrimSpace(adminUsername)
	if err := validateUsername(adminUsername); err != nil {
		return nil, err
	}
	if err := validatePassword(adminPassword); err != nil {
		return nil, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(adminPassword), bcryptCost)
	if err != nil {
		return nil, fmt.Errorf("生成密码哈希失败：%w", err)
	}
	var created *Project
	err = s.updateEnsureConfig(func(c *Config) error {
		if len(c.Users) > 0 || len(c.Projects) > 0 {
			return ErrAlreadyInitialized
		}
		now := time.Now()
		name, err := generateExternalProjectName(nil, now, rand.Reader)
		if err != nil {
			return err
		}
		project := buildImportedProject(name, "", "", servers, now.UTC())
		c.Users = []*User{{
			ID:           newID(),
			Username:     adminUsername,
			PasswordHash: string(hash),
			Role:         RoleAdmin,
			CreatedAt:    now.UTC(),
		}}
		c.Projects = []*Project{project}
		created = project
		return nil
	})
	if err != nil {
		return nil, err
	}
	return cloneProject(created), nil
}
