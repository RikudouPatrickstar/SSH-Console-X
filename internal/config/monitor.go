package config

import (
	"fmt"
	"strings"
)

// ParseDiskMountsInput 解析用户输入的监控磁盘挂载点文本。
// 支持每行一个绝对路径，也兼容逗号分隔；空白项会被忽略。
func ParseDiskMountsInput(raw string) ([]string, error) {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ','
	})
	return NormalizeDiskMounts(fields)
}

// NormalizeDiskMounts 规范化并校验挂载点列表：
// 去除首尾空白、拒绝控制字符与非绝对路径、规范化尾部斜杠、去重并限制数量。
// 空列表返回 nil，由调用方按默认值 "/" 处理。
func NormalizeDiskMounts(items []string) ([]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	normalized := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, raw := range items {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		if containsControlRune(item) {
			return nil, fmt.Errorf("监控磁盘挂载点不能包含控制字符")
		}
		if !strings.HasPrefix(item, "/") {
			return nil, fmt.Errorf("监控磁盘挂载点必须是绝对路径：%s", item)
		}
		if len(item) > maxDiskMountBytes {
			return nil, fmt.Errorf("监控磁盘挂载点不能超过 %d 个字符", maxDiskMountBytes)
		}
		if item != "/" {
			trimmed := strings.TrimRight(item, "/")
			if trimmed == "" {
				trimmed = "/"
			}
			item = trimmed
		}
		if _, exists := seen[item]; exists {
			continue
		}
		seen[item] = struct{}{}
		normalized = append(normalized, item)
	}
	if len(normalized) > MaxDiskMounts {
		return nil, fmt.Errorf("监控磁盘挂载点最多配置 %d 个", MaxDiskMounts)
	}
	if len(normalized) == 0 {
		return nil, nil
	}
	return normalized, nil
}

// normalizeServerMonitorFields 规范化加载数据中各服务器的监控开关与挂载点配置。
func normalizeServerMonitorFields(c *Config) error {
	for _, project := range c.Projects {
		if project == nil {
			continue
		}
		for _, server := range project.Servers {
			if server == nil {
				continue
			}
			mounts, err := NormalizeDiskMounts(server.DiskMounts)
			if err != nil {
				return fmt.Errorf("服务器“%s”配置无效：%w", server.Name, err)
			}
			server.DiskMounts = mounts
		}
	}
	return nil
}
