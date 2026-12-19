package logging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// readLog 读取指定日期的日志内容。
func readLog(t *testing.T, dir, date string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filePrefix+date+fileSuffix))
	if err != nil {
		t.Fatalf("读取日志文件失败：%v", err)
	}
	return string(data)
}

func TestDailyRotationAndAppend(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 9, 30, 0, 0, time.Local)
	logger, err := newLogger(dir, 90, func() time.Time { return now })
	if err != nil {
		t.Fatalf("创建日志写入器失败：%v", err)
	}
	defer logger.Close()

	if got := logger.FilePath(); got != filepath.Join(dir, "app-2026-12-19.log") {
		t.Fatalf("当天日志路径不正确：%s", got)
	}
	if _, err := logger.Write([]byte("第一行\n")); err != nil {
		t.Fatalf("写入日志失败：%v", err)
	}
	if _, err := logger.Write([]byte("第二行\n")); err != nil {
		t.Fatalf("再次写入日志失败：%v", err)
	}
	if got := readLog(t, dir, "2026-12-19"); got != "第一行\n第二行\n" {
		t.Fatalf("同一天日志应追加写入，实际：%q", got)
	}

	info, err := os.Stat(filepath.Join(dir, "app-2026-12-19.log"))
	if err != nil {
		t.Fatalf("读取日志文件信息失败：%v", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("日志文件权限过宽：%o", info.Mode().Perm())
	}

	// 跨天后应自动生成新文件，旧文件内容保持不变
	now = now.AddDate(0, 0, 1)
	if _, err := logger.Write([]byte("新的一天\n")); err != nil {
		t.Fatalf("跨天写入日志失败：%v", err)
	}
	if got := logger.FilePath(); got != filepath.Join(dir, "app-2026-12-20.log") {
		t.Fatalf("跨天后日志路径不正确：%s", got)
	}
	if got := readLog(t, dir, "2026-12-19"); got != "第一行\n第二行\n" {
		t.Fatalf("旧日志文件不应被修改，实际：%q", got)
	}
	if got := readLog(t, dir, "2026-12-20"); got != "新的一天\n" {
		t.Fatalf("新日志文件内容不正确：%q", got)
	}
}

func TestReopenAppendsExistingLog(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 9, 30, 0, 0, time.Local)
	first, err := newLogger(dir, 90, func() time.Time { return now })
	if err != nil {
		t.Fatalf("创建日志写入器失败：%v", err)
	}
	if _, err := first.Write([]byte("重启前\n")); err != nil {
		t.Fatalf("写入日志失败：%v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("关闭日志失败：%v", err)
	}

	second, err := newLogger(dir, 90, func() time.Time { return now })
	if err != nil {
		t.Fatalf("重新创建日志写入器失败：%v", err)
	}
	defer second.Close()
	if _, err := second.Write([]byte("重启后\n")); err != nil {
		t.Fatalf("重启后写入日志失败：%v", err)
	}
	if got := readLog(t, dir, "2026-12-19"); got != "重启前\n重启后\n" {
		t.Fatalf("重启后应继续追加当天日志，实际：%q", got)
	}
}

func TestRetentionCleanup(t *testing.T) {
	dir := t.TempDir()
	// 预置旧日志、边界日志与非本程序生成的文件
	seed := map[string]string{
		"app-2026-12-18.log": "过期\n",
		"app-2026-12-19.log": "保留边界\n",
		"other.log":          "不处理\n",
		"app-not-a-date.log": "不处理\n",
		"app-2026-12-17.txt": "不处理\n",
	}
	for name, content := range seed {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("预置测试文件失败：%v", err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "app-2026-01-01.log"), 0o700); err != nil {
		t.Fatalf("预置同名目录失败：%v", err)
	}

	// 保留 2 天（含当天），当天为 2026-12-20：应保留 12-19 与 12-20，删除 12-18
	now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.Local)
	logger, err := newLogger(dir, 2, func() time.Time { return now })
	if err != nil {
		t.Fatalf("创建日志写入器失败：%v", err)
	}
	defer logger.Close()

	if _, err := os.Stat(filepath.Join(dir, "app-2026-12-18.log")); !os.IsNotExist(err) {
		t.Fatalf("超出保留天数的日志应被删除，实际错误：%v", err)
	}
	for _, keep := range []string{"app-2026-12-19.log", "app-2026-12-20.log", "other.log", "app-not-a-date.log", "app-2026-12-17.txt"} {
		if _, err := os.Stat(filepath.Join(dir, keep)); err != nil {
			t.Fatalf("文件 %s 不应被删除：%v", keep, err)
		}
	}
	info, err := os.Stat(filepath.Join(dir, "app-2026-01-01.log"))
	if err != nil || !info.IsDir() {
		t.Fatalf("同名目录不应被清理逻辑删除：%v", err)
	}

	// 跨天时再次触发清理：进入 12-21 后 12-19 过期，12-20 保留
	now = now.AddDate(0, 0, 1)
	if _, err := logger.Write([]byte("跨天\n")); err != nil {
		t.Fatalf("跨天写入日志失败：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "app-2026-12-19.log")); !os.IsNotExist(err) {
		t.Fatalf("跨天后更早的日志应被删除，实际错误：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "app-2026-12-20.log")); err != nil {
		t.Fatalf("保留期内的日志不应被删除：%v", err)
	}
}

func TestNewValidation(t *testing.T) {
	if _, err := New("  ", 90); err == nil {
		t.Fatal("空日志目录应校验失败")
	}
	if _, err := New(t.TempDir(), 0); err == nil {
		t.Fatal("保留天数小于 1 应校验失败")
	}
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 9, 30, 0, 0, time.Local)
	logger, err := newLogger(dir, 1, func() time.Time { return now })
	if err != nil {
		t.Fatalf("创建日志写入器失败：%v", err)
	}
	if _, err := logger.Write([]byte("内容")); err != nil {
		t.Fatalf("写入日志失败：%v", err)
	}
	if got := readLog(t, dir, "2026-12-19"); !strings.Contains(got, "内容") {
		t.Fatalf("写入内容不正确：%q", got)
	}
	if err := logger.Close(); err != nil {
		t.Fatalf("关闭日志失败：%v", err)
	}
}
