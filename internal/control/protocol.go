package control

import "ssh-console-x/internal/config"

const (
	// ActionReload 是控制通道中触发一次配置热加载的请求动作。
	ActionReload = "reload"
	// maxRequestBytes 限制服务端单次读取的控制请求大小。
	maxRequestBytes = 64 << 10
	// maxResponseBytes 限制客户端读取的控制响应大小，避免异常服务端耗尽内存。
	maxResponseBytes = 1 << 20
)

// Request 是控制 Socket 的请求结构。
type Request struct {
	Action string `json:"action"`
}

// Response 是控制 Socket 的响应结构，Message 为面向用户的中文校验结果或摘要。
type Response struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// newResponse 将重载结果或错误转换为统一响应。
func newResponse(result *config.ReloadResult, err error) Response {
	if err != nil {
		return Response{OK: false, Message: err.Error()}
	}
	return Response{OK: true, Message: result.Summary()}
}
