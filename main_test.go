package main

import (
	"path/filepath"
	"testing"
)

func TestResolveLogDir(t *testing.T) {
	cases := []struct {
		name       string
		dataDir    string
		configured string
		want       string
	}{
		{"默认数据目录与默认日志目录同级", "./data", "logs", "logs"},
		{"绝对数据目录的日志目录同级", "/opt/sm/data", "logs", "/opt/sm/logs"},
		{"数据目录带结尾斜杠", "./data/", "logs", "logs"},
		{"自定义相对日志目录", "/opt/sm/data", "custom-logs", "/opt/sm/custom-logs"},
		{"绝对日志目录保持不变", "/opt/sm/data", "/var/log/server-manager", "/var/log/server-manager"},
		{"空配置使用默认日志目录", "/opt/sm/data", "  ", "/opt/sm/logs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveLogDir(tc.dataDir, tc.configured); got != tc.want {
				t.Fatalf("resolveLogDir(%q, %q) = %q，期望 %q", tc.dataDir, tc.configured, got, tc.want)
			}
		})
	}
	// 相对数据目录解析结果与数据目录处于同一级
	parent := filepath.Dir(filepath.Clean("./data"))
	if got := resolveLogDir("./data", "logs"); filepath.Dir(got) != parent {
		t.Fatalf("日志目录 %q 应与数据目录 %q 同级（上级目录 %q）", got, "./data", parent)
	}
}
