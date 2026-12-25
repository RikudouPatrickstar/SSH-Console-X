//go:build !unix

package config

import "os"

// openNoFollow 在非 Unix 平台上退回普通只读打开；调用方会先通过 Lstat 拒绝符号链接，
// 并在打开后再次确认文件仍为同一普通文件。
func openNoFollow(path string) (*os.File, error) {
	return os.Open(path)
}
