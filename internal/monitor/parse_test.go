package monitor

import (
	"math"
	"strings"
	"testing"
)

func TestParseCPUStatExcludesGuest(t *testing.T) {
	output := "cpu  100 20 30 400 50 5 5 0 999 999\ncpu0 1 2 3 4 5 6 7 8 9 10\n"
	sample, err := ParseCPUStat(output)
	if err != nil {
		t.Fatalf("解析 CPU 统计失败：%v", err)
	}
	wantTotal := uint64(100 + 20 + 30 + 400 + 50 + 5 + 5 + 0)
	if sample.Total != wantTotal {
		t.Fatalf("total 应为前 8 项之和 %d，实际 %d", wantTotal, sample.Total)
	}
	if sample.Idle != 450 {
		t.Fatalf("idle 应为 idle+iowait=450，实际 %d", sample.Idle)
	}
}

func TestCPUUsageDeltaAndErrors(t *testing.T) {
	prev := CPUSample{Idle: 100, Total: 200}
	cur := CPUSample{Idle: 130, Total: 250}
	usage, err := CPUUsage(prev, cur)
	if err != nil {
		t.Fatalf("计算 CPU 使用率失败：%v", err)
	}
	if math.Abs(usage-40) > 0.01 {
		t.Fatalf("CPU 使用率应为 40%%，实际 %v", usage)
	}
	if _, err := CPUUsage(prev, prev); err == nil {
		t.Fatal("增量为零时应返回错误")
	}
	if _, err := CPUUsage(prev, CPUSample{Idle: 90, Total: 210}); err == nil {
		t.Fatal("计数器回绕时应返回错误")
	}
	clamped, err := CPUUsage(CPUSample{Idle: 0, Total: 0}, CPUSample{Idle: 0, Total: 10})
	if err != nil || clamped != 100 {
		t.Fatalf("应限制在 100%%，实际 %v，错误：%v", clamped, err)
	}
}

func TestParseCPUStatInvalid(t *testing.T) {
	for _, input := range []string{"", "cpu0 1 2 3 4", "cpu 1 2 x 4", "cpu 1 2 3"} {
		if _, err := ParseCPUStat(input); err == nil {
			t.Fatalf("非法输入应报错：%q", input)
		}
	}
}

func TestParseMemInfoBothPaths(t *testing.T) {
	modern := "MemTotal:       1000 kB\nMemFree:        100 kB\nMemAvailable:   400 kB\nBuffers:         50 kB\nCached:         200 kB\n"
	used, total, err := ParseMemInfo(modern)
	if err != nil {
		t.Fatalf("解析现代 meminfo 失败：%v", err)
	}
	if total != 1000*1024 || used != 600*1024 {
		t.Fatalf("现代路径结果错误：used=%d total=%d", used, total)
	}

	legacy := "MemTotal:       1000 kB\nMemFree:        100 kB\nBuffers:         50 kB\nCached:         200 kB\n"
	used, total, err = ParseMemInfo(legacy)
	if err != nil {
		t.Fatalf("解析旧内核 meminfo 失败：%v", err)
	}
	if total != 1000*1024 || used != 650*1024 {
		t.Fatalf("旧内核路径结果错误：used=%d total=%d", used, total)
	}

	if _, _, err := ParseMemInfo("MemFree: 100 kB\n"); err == nil {
		t.Fatal("缺少 MemTotal 应报错")
	}
	if _, _, err := ParseMemInfo("MemTotal: 1000 kB\nMemFree: 100 kB\n"); err == nil {
		t.Fatal("旧内核缺少字段应报错")
	}
	if got := MemPercent(1, 0); got != 0 {
		t.Fatalf("总量为 0 时内存使用率应为 0，实际 %v", got)
	}
}

func TestParseDFWithSpaceAndPercentSemantics(t *testing.T) {
	output := "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 1000 300 600 34% /mnt/my disk\n"
	sample, err := ParseDF(output)
	if err != nil {
		t.Fatalf("解析 df 输出失败：%v", err)
	}
	if sample.TotalKB != 1000 || sample.UsedKB != 300 || sample.AvailableKB != 600 {
		t.Fatalf("容量解析错误：%+v", sample)
	}
	// 与 df Use% 一致：300/(300+600)=33.3%，而不是 300/1000=30%。
	if math.Abs(sample.Percent-33.3) > 0.05 {
		t.Fatalf("使用率应按 used/(used+avail) 计算为 33.3，实际 %v", sample.Percent)
	}

	over := "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 1000 1200 0 120% /\n"
	sample, err = ParseDF(over)
	if err != nil {
		t.Fatalf("解析超 100%% 输出失败：%v", err)
	}
	if sample.Percent != 100 {
		t.Fatalf("使用率应限制在 100，实际 %v", sample.Percent)
	}

	for _, bad := range []string{"", "Filesystem 1024-blocks Used Available Capacity Mounted on\n", "Filesystem x\nbad line here extra\n", "h\n/dev/sda1 0 0 0 0% /\n", "h\n/dev/sda1 100 0 0 0% /\n"} {
		if _, err := ParseDF(bad); err == nil {
			t.Fatalf("非法 df 输出应报错：%q", bad)
		}
	}
}

func TestShellQuote(t *testing.T) {
	if got := ShellQuote("/mnt/my data"); got != "'/mnt/my data'" {
		t.Fatalf("普通路径转义错误：%s", got)
	}
	if got := ShellQuote("/a'b"); got != `'/a'\''b'` {
		t.Fatalf("单引号路径转义错误：%s", got)
	}
	if !strings.HasPrefix(ShellQuote("x"), "'") {
		t.Fatal("转义结果应使用单引号包裹")
	}
}
