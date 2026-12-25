//go:build unix

package config

import (
	"os"
	"syscall"
)

// openNoFollow 以不跟随符号链接的方式打开文件，供重载流程安全读取 .new 文件。
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
