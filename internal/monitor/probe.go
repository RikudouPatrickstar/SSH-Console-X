package monitor

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

// ExecResult 是一次远端命令执行结果。
// ExitCode 是远端命令退出码；err 仅在连接/会话层面失败时非空。
type ExecResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Conn 是监控长连接的最小接口，便于在测试中替换为假连接。
type Conn interface {
	// Run 在连接上执行一条只读命令；ctx 取消时应尽快结束会话。
	Run(ctx context.Context, command string) (ExecResult, error)
	// Keepalive 发送 SSH 保活请求。
	Keepalive(ctx context.Context) error
	// Close 关闭底层 SSH 连接。
	Close() error
}

// DiskMetric 是单个挂载点的使用率指标。
type DiskMetric struct {
	Mount   string  `json:"mount"`
	Percent float64 `json:"percent"`
	Used    uint64  `json:"used"`
	Total   uint64  `json:"total"`
	Error   string  `json:"error"`
}

// ProbeResult 是一次完整探测成功（CPU、内存采集成功）后的结果。
type ProbeResult struct {
	CPUPercent  float64
	MemPercent  float64
	MemUsed     uint64
	MemTotal    uint64
	Disks       []DiskMetric
	CollectedAt time.Time
	CPUSample   CPUSample
}

// diskFailure 记录单个挂载点的连续失败次数、下次允许重试时间与上次错误结果。
type diskFailure struct {
	failures    int
	nextProbeAt time.Time
	metric      DiskMetric
}

// diskBackoffSchedule 是单个挂载点失败后的重试退避节奏。
var diskBackoffSchedule = []time.Duration{
	10 * time.Second,
	30 * time.Second,
	60 * time.Second,
	300 * time.Second,
}

// ProbeOutcome 表示一次探测的最终分类。
type ProbeOutcome int

const (
	// OutcomeOK 表示 CPU 与内存采集成功（磁盘错误不影响该结果）。
	OutcomeOK ProbeOutcome = iota
	// OutcomeUnsupported 表示 exec 通道正常但远端缺少可读的 /proc/stat。
	OutcomeUnsupported
	// OutcomeError 表示连接、超时或输出格式等错误。
	OutcomeError
)

const (
	// statMissingMarker 是系统探针在无法读取 /proc/stat 时输出的标记。
	statMissingMarker = "__SCX_NO_STAT__"
	// memSeparator 分隔 /proc/stat 与 /proc/meminfo 输出。
	memSeparator = "__SCX_MEMINFO__"
	// systemProbeCommand 在单次 exec 中读取 /proc/stat 与 /proc/meminfo。
	systemProbeCommand = "if cat /proc/stat; then :; else echo " + statMissingMarker + "; fi; echo " + memSeparator + "; cat /proc/meminfo"
	// cpuSampleCommand 在没有历史样本时等待 1 秒后再次读取 /proc/stat。
	cpuSampleCommand = "sleep 1; cat /proc/stat"
)

// probeServer 在给定连接上执行一次资源使用率探测。
// lastCPU 为上一次成功采样的 CPU 计数器；为空时在本次探测内间隔 1 秒读取两次。
// diskFailures 保存各挂载点的失败退避状态，nil 表示不启用挂载点退避。
// 返回值中的 CPUSample 是本次用于计算的最后一个样本，供下次差值计算使用。
func probeServer(ctx context.Context, exec Conn, mounts []string, lastCPU *CPUSample, diskFailures map[string]*diskFailure, timeout, diskTimeout time.Duration, now func() time.Time) (ProbeResult, ProbeOutcome, string) {
	if now == nil {
		now = time.Now
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if diskTimeout <= 0 {
		diskTimeout = 3 * time.Second
	}

	sysCtx, cancel := context.WithTimeout(ctx, timeout)
	sysRes, err := exec.Run(sysCtx, systemProbeCommand)
	cancel()
	if err != nil {
		if errors.Is(sysCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			return ProbeResult{}, OutcomeError, "系统指标读取超时"
		}
		return ProbeResult{}, OutcomeError, "系统指标读取失败"
	}
	statOutput, memOutput, found := splitSystemProbeOutput(sysRes.Stdout)
	if containsMarkerLine(statOutput, statMissingMarker) {
		return ProbeResult{}, OutcomeUnsupported, ""
	}
	if sysRes.ExitCode != 0 {
		return ProbeResult{}, OutcomeError, "系统指标读取失败"
	}
	if !found {
		return ProbeResult{}, OutcomeError, "系统指标读取失败"
	}
	if strings.TrimSpace(statOutput) == "" && strings.TrimSpace(memOutput) == "" {
		return ProbeResult{}, OutcomeError, "系统指标读取失败"
	}

	memUsed, memTotal, err := ParseMemInfo(memOutput)
	if err != nil {
		return ProbeResult{}, OutcomeError, "内存信息读取失败"
	}
	curSample, err := ParseCPUStat(statOutput)
	if err != nil {
		return ProbeResult{}, OutcomeError, "CPU 信息读取失败"
	}

	var cpuPercent float64
	if lastCPU != nil {
		cpuPercent, err = CPUUsage(*lastCPU, curSample)
		if err != nil {
			return ProbeResult{}, OutcomeError, "CPU 计数器异常"
		}
	} else {
		// 首次采集没有历史样本：等待 1 秒后再次读取，确保使用率有可计算的差值。
		sampleCtx, sampleCancel := context.WithTimeout(ctx, timeout+time.Second)
		sampleRes, sampleErr := exec.Run(sampleCtx, cpuSampleCommand)
		sampleCancel()
		if sampleErr != nil {
			if errors.Is(sampleCtx.Err(), context.DeadlineExceeded) || errors.Is(sampleErr, context.DeadlineExceeded) {
				return ProbeResult{}, OutcomeError, "CPU 采样超时"
			}
			return ProbeResult{}, OutcomeError, "CPU 采样失败"
		}
		if sampleRes.ExitCode != 0 {
			return ProbeResult{}, OutcomeError, "CPU 采样失败"
		}
		nextSample, parseErr := ParseCPUStat(sampleRes.Stdout)
		if parseErr != nil {
			return ProbeResult{}, OutcomeError, "CPU 信息读取失败"
		}
		cpuPercent, err = CPUUsage(curSample, nextSample)
		if err != nil {
			return ProbeResult{}, OutcomeError, "CPU 计数器异常"
		}
		curSample = nextSample
	}

	disks, attempted := probeDisks(ctx, exec, mounts, diskTimeout, diskFailures, now())
	collectedAt := now()
	// 父上下文已取消时本次结果会被丢弃，不写入挂载点失败退避，避免取消被误判为挂载点故障。
	if diskFailures != nil && ctx.Err() == nil {
		for index, disk := range disks {
			if !attempted[index] {
				// 退避期内复用的上次错误结果，不重复累加失败次数。
				continue
			}
			if disk.Error == "" {
				delete(diskFailures, disk.Mount)
				continue
			}
			entry := diskFailures[disk.Mount]
			if entry == nil {
				entry = &diskFailure{}
				diskFailures[disk.Mount] = entry
			}
			entry.failures++
			delay := diskBackoffSchedule[minInt(entry.failures-1, len(diskBackoffSchedule)-1)]
			entry.nextProbeAt = collectedAt.Add(delay)
			entry.metric = disk
		}
	}
	result := ProbeResult{
		CPUPercent:  cpuPercent,
		MemPercent:  MemPercent(memUsed, memTotal),
		MemUsed:     memUsed,
		MemTotal:    memTotal,
		Disks:       disks,
		CollectedAt: collectedAt,
		CPUSample:   curSample,
	}
	return result, OutcomeOK, ""
}

// splitSystemProbeOutput 拆分系统探针输出为 /proc/stat 与 /proc/meminfo 两部分。
func splitSystemProbeOutput(output string) (statPart, memPart string, found bool) {
	marker := "\n" + memSeparator + "\n"
	index := strings.Index(output, marker)
	if index < 0 {
		if strings.HasPrefix(output, memSeparator+"\n") {
			return "", output[len(memSeparator)+1:], true
		}
		return output, "", false
	}
	statPart = output[:index]
	memPart = output[index+len(marker):]
	return statPart, memPart, true
}

// containsMarkerLine 判断文本中是否存在独立的标记行。
func containsMarkerLine(text, marker string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == marker {
			return true
		}
	}
	return false
}

// probeDisks 并发探测每个挂载点；单项失败只影响对应磁盘项。
// 处于失败退避期内的挂载点跳过本次命令执行，沿用上次错误结果。
// attempted 标记每项本次是否实际执行过探测。
func probeDisks(parent context.Context, exec Conn, mounts []string, diskTimeout time.Duration, failures map[string]*diskFailure, now time.Time) ([]DiskMetric, []bool) {
	disks := make([]DiskMetric, len(mounts))
	attempted := make([]bool, len(mounts))
	var wg sync.WaitGroup
	for index, mount := range mounts {
		if failure := failures[mount]; failure != nil && now.Before(failure.nextProbeAt) {
			metric := failure.metric
			metric.Mount = mount
			disks[index] = metric
			continue
		}
		attempted[index] = true
		wg.Add(1)
		go func(index int, mount string) {
			defer wg.Done()
			disks[index] = probeDisk(parent, exec, mount, diskTimeout)
		}(index, mount)
	}
	wg.Wait()
	return disks, attempted
}

// probeDisk 探测单个挂载点。
func probeDisk(parent context.Context, exec Conn, mount string, diskTimeout time.Duration) DiskMetric {
	metric := DiskMetric{Mount: mount}
	ctx, cancel := context.WithTimeout(parent, diskTimeout)
	defer cancel()
	command := "LC_ALL=C df -Pk " + ShellQuote(mount)
	res, err := exec.Run(ctx, command)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			metric.Error = "读取磁盘信息超时"
		} else {
			metric.Error = "读取磁盘信息失败"
		}
		return metric
	}
	if res.ExitCode != 0 {
		metric.Error = "挂载点不存在或未挂载"
		return metric
	}
	sample, err := ParseDF(res.Stdout)
	if err != nil {
		metric.Error = "磁盘信息解析失败"
		return metric
	}
	metric.Percent = sample.Percent
	metric.Used = sample.UsedKB * 1024
	metric.Total = sample.TotalKB * 1024
	return metric
}
