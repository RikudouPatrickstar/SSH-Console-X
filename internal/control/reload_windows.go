//go:build windows

package control

// Reload 在 Windows 平台不支持热加载，保留函数用于跨平台编译并返回统一中文提示。
func Reload(string) (bool, string, error) {
	return false, "Windows 平台不支持配置热加载，修改配置或数据后请重启服务生效。", nil
}
