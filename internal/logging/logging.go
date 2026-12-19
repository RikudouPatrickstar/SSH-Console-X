// Package logging 提供按天分割并自动清理旧文件的日志写入器。
package logging

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// filePrefix 与 fileSuffix 组成日志文件名：app-YYYY-MM-DD.log。
	filePrefix = "app-"
	fileSuffix = ".log"
	// dateLayout 是日志文件名中的日期格式。
	dateLayout = "2006-01-02"
)

// Logger 是按天分割文件的日志写入器，实现 io.Writer，可直接交给标准库 log 使用。
// 写入时若跨天会自动关闭旧文件并创建当天的日志文件，同时清理超出保留天数的旧日志。
type Logger struct {
	mu            sync.Mutex
	dir           string
	retentionDays int
	now           func() time.Time
	file          *os.File
	date          string
	path          string
}

// New 创建日志目录并打开当天的日志文件，同时清理超出保留天数的旧日志。
func New(dir string, retentionDays int) (*Logger, error) {
	return newLogger(dir, retentionDays, time.Now)
}

// newLogger 允许测试注入当前时间函数。
func newLogger(dir string, retentionDays int, now func() time.Time) (*Logger, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("日志目录不能为空")
	}
	if retentionDays < 1 {
		return nil, errors.New("日志保留天数至少为 1")
	}
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建日志目录失败：%w", err)
	}
	logger := &Logger{
		dir:           dir,
		retentionDays: retentionDays,
		now:           now,
	}
	if err := logger.rotateLocked(now()); err != nil {
		return nil, err
	}
	return logger, nil
}

// Write 将日志写入当天文件；跨天时自动切换到新的日志文件。
func (l *Logger) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.rotateLocked(l.now()); err != nil {
		return 0, err
	}
	n, err := l.file.Write(p)
	if err != nil {
		return n, fmt.Errorf("写入日志文件失败：%w", err)
	}
	return n, nil
}

// FilePath 返回当前正在写入的日志文件路径。
func (l *Logger) FilePath() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.path
}

// Close 关闭当前打开的日志文件。
func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	l.date = ""
	return err
}

// rotateLocked 在日期变化时切换到新的日志文件并执行过期清理。
// 调用方必须持有 l.mu。
func (l *Logger) rotateLocked(now time.Time) error {
	date := now.Format(dateLayout)
	if l.file != nil && l.date == date {
		return nil
	}
	path := filepath.Join(l.dir, filePrefix+date+fileSuffix)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("打开日志文件失败：%w", err)
	}
	if l.file != nil {
		_ = l.file.Close()
	}
	l.file = file
	l.date = date
	l.path = path
	l.cleanupLocked(now)
	return nil
}

// cleanupLocked 删除超出保留天数的日志文件。
// 仅匹配本程序生成的 app-YYYY-MM-DD.log 文件，目录内其他文件不会被删除。
// 调用方必须持有 l.mu。
func (l *Logger) cleanupLocked(now time.Time) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	// 保留当天在内的最近 retentionDays 天。
	cutoff := today.AddDate(0, 0, -(l.retentionDays - 1))
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, filePrefix) || !strings.HasSuffix(name, fileSuffix) {
			continue
		}
		dateText := strings.TrimSuffix(strings.TrimPrefix(name, filePrefix), fileSuffix)
		if len(dateText) != len(dateLayout) {
			continue
		}
		fileDate, err := time.ParseInLocation(dateLayout, dateText, now.Location())
		if err != nil || fileDate.Format(dateLayout) != dateText {
			continue
		}
		if fileDate.Before(cutoff) {
			_ = os.Remove(filepath.Join(l.dir, name))
		}
	}
}
