// Package monitor 实现服务器列表的资源使用率采集、缓存与调度。
package monitor

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// CPUSample 是从 /proc/stat 首行解析出的累计 CPU 计数器样本。
type CPUSample struct {
	// Idle 是空闲时间（idle + iowait）。
	Idle uint64
	// Total 是 CPU 总时间（不含 guest/guest_nice，内核已将其计入 user/nice）。
	Total uint64
}

// DiskSample 是从 df -Pk 输出解析出的单个挂载点容量信息（单位：1K 块）。
type DiskSample struct {
	TotalKB     uint64
	UsedKB      uint64
	AvailableKB uint64
	// Percent 是与 df Use% 口径一致的使用率：used / (used + available)。
	Percent float64
}

// ParseCPUStat 解析 /proc/stat 输出中的首行总体 CPU 统计。
// 固定取 user nice system idle iowait irq softirq steal 前 8 项，
// 不把 guest/guest_nice 计入 total，避免与 user/nice 重复计算。
func ParseCPUStat(output string) (CPUSample, error) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return CPUSample{}, errors.New("CPU 统计字段不足")
		}
		values := make([]uint64, 0, 8)
		for _, field := range fields[1:] {
			value, err := strconv.ParseUint(field, 10, 64)
			if err != nil {
				return CPUSample{}, errors.New("CPU 统计字段格式无效")
			}
			values = append(values, value)
			if len(values) == 8 {
				break
			}
		}
		if len(values) < 4 {
			return CPUSample{}, errors.New("CPU 统计字段不足")
		}
		var total uint64
		for _, value := range values {
			total += value
		}
		idle := values[3]
		if len(values) > 4 {
			idle += values[4]
		}
		return CPUSample{Idle: idle, Total: total}, nil
	}
	return CPUSample{}, errors.New("未找到 CPU 统计行")
}

// CPUUsage 根据前后两次 /proc/stat 样本计算 CPU 使用率百分比（0-100，保留 1 位小数）。
// 计数器回绕或增量为零时返回错误。
func CPUUsage(prev, cur CPUSample) (float64, error) {
	if cur.Total < prev.Total || cur.Idle < prev.Idle {
		return 0, errors.New("CPU 计数器回绕")
	}
	totalDelta := cur.Total - prev.Total
	if totalDelta == 0 {
		return 0, errors.New("CPU 计数增量为零")
	}
	idleDelta := cur.Idle - prev.Idle
	if idleDelta > totalDelta {
		idleDelta = totalDelta
	}
	usage := (1 - float64(idleDelta)/float64(totalDelta)) * 100
	return roundPercent(clampPercent(usage)), nil
}

// ParseMemInfo 解析 /proc/meminfo，返回内存已用与总量（字节）。
// 优先使用 MemTotal - MemAvailable；缺少 MemAvailable 时退回
// MemTotal - MemFree - Buffers - Cached。
func ParseMemInfo(output string) (used, total uint64, err error) {
	values := make(map[string]uint64)
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}
		key := strings.TrimSuffix(parts[0], ":")
		value, parseErr := strconv.ParseUint(parts[1], 10, 64)
		if parseErr != nil {
			continue
		}
		values[key] = value
	}
	totalKB, ok := values["MemTotal"]
	if !ok || totalKB == 0 {
		return 0, 0, errors.New("缺少 MemTotal")
	}
	var availableKB uint64
	if available, exists := values["MemAvailable"]; exists {
		availableKB = available
	} else {
		free, hasFree := values["MemFree"]
		buffers, hasBuffers := values["Buffers"]
		cached, hasCached := values["Cached"]
		if !hasFree || !hasBuffers || !hasCached {
			return 0, 0, errors.New("内存信息字段不完整")
		}
		availableKB = free + buffers + cached
	}
	if availableKB > totalKB {
		availableKB = totalKB
	}
	usedKB := totalKB - availableKB
	return usedKB * 1024, totalKB * 1024, nil
}

// MemPercent 计算内存使用率百分比（0-100，保留 1 位小数）。
func MemPercent(used, total uint64) float64 {
	if total == 0 {
		return 0
	}
	percent := float64(used) / float64(total) * 100
	return roundPercent(clampPercent(percent))
}

// ParseDF 解析 `LC_ALL=C df -Pk <挂载点>` 输出。
// 读取第二个数据行（跳过表头），前 5 列为文件系统、总块数、已用、可用、Capacity，
// 其余部分整体作为挂载点以兼容含空格的路径。
func ParseDF(output string) (DiskSample, error) {
	lines := make([]string, 0, 2)
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	if len(lines) < 2 {
		return DiskSample{}, errors.New("df 输出缺少数据行")
	}
	fields := strings.Fields(lines[1])
	if len(fields) < 6 {
		return DiskSample{}, errors.New("df 输出格式无效")
	}
	totalKB, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return DiskSample{}, errors.New("df 容量字段无效")
	}
	usedKB, err := strconv.ParseUint(fields[2], 10, 64)
	if err != nil {
		return DiskSample{}, errors.New("df 已用容量字段无效")
	}
	availableKB, err := strconv.ParseUint(fields[3], 10, 64)
	if err != nil {
		return DiskSample{}, errors.New("df 可用容量字段无效")
	}
	if totalKB == 0 {
		return DiskSample{}, errors.New("df 容量为零")
	}
	denominator := usedKB + availableKB
	if denominator == 0 {
		return DiskSample{}, errors.New("df 容量分母为零")
	}
	percent := float64(usedKB) / float64(denominator) * 100
	return DiskSample{
		TotalKB:     totalKB,
		UsedKB:      usedKB,
		AvailableKB: availableKB,
		Percent:     roundPercent(clampPercent(percent)),
	}, nil
}

// ShellQuote 使用单引号对挂载点做严格 POSIX Shell 转义。
func ShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// clampPercent 将百分比限制在 0-100。
func clampPercent(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	if value < 0 {
		return 0
	}
	if value > 100 {
		return 100
	}
	return value
}

// roundPercent 将百分比四舍五入到 1 位小数。
func roundPercent(value float64) float64 {
	return math.Round(value*10) / 10
}
