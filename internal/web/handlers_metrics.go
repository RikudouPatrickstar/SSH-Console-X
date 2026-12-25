package web

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"ssh-console-x/internal/monitor"
)

// metricsStatusLabel 返回状态对应的中文展示文字。
func metricsStatusLabel(status string) string {
	switch monitor.Status(status) {
	case monitor.StatusDisabled:
		return "监控已关闭"
	case monitor.StatusUntrusted:
		return "待首次连接"
	case monitor.StatusNoAccount:
		return "未配置账号"
	case monitor.StatusIncomplete:
		return "账号凭据不完整"
	case monitor.StatusUnsupported:
		return "不支持"
	case monitor.StatusPending:
		return "检测中"
	case monitor.StatusError:
		return "采集失败"
	default:
		return "检测中"
	}
}

// metricsStatusDetail 返回状态对应的简短中文说明。
func metricsStatusDetail(status string, errorMessage string) string {
	switch monitor.Status(status) {
	case monitor.StatusDisabled:
		return "已在服务器或全局设置中关闭资源监控"
	case monitor.StatusUntrusted:
		return "主机尚未信任，终端首次连接后将开始监控"
	case monitor.StatusNoAccount:
		return "请先为该服务器配置默认登录账号"
	case monitor.StatusIncomplete:
		return "请检查登录密码、私钥内容或私钥口令"
	case monitor.StatusUnsupported:
		return "远端系统不支持或缺少可读的 /proc/stat"
	case monitor.StatusPending:
		return "正在采集资源使用率…"
	case monitor.StatusError:
		if strings.TrimSpace(errorMessage) != "" {
			return errorMessage
		}
		return "无法采集资源使用率"
	default:
		return ""
	}
}

// metricBarView 是进度条与数值的模板视图数据。
type metricBarView struct {
	Text    string
	Width   int
	Level   string
	Label   string
	Tooltip string
}

// metricDiskView 是单个磁盘行的模板视图数据。
type metricDiskView struct {
	Mount   string
	Text    string
	Width   int
	Level   string
	Error   string
	Aria    string
	Tooltip string
}

// metricsView 是服务器列表资源使用率单元格的模板视图数据。
type metricsView struct {
	Status       string
	StatusLabel  string
	StatusDetail string
	HasMetrics   bool
	Stale        bool
	Error        string
	CPU          metricBarView
	Mem          metricBarView
	Disks        []metricDiskView
}

// percentLevel 根据百分比返回进度条颜色等级。
func percentLevel(percent float64) string {
	switch {
	case percent >= 80:
		return "red"
	case percent >= 60:
		return "yellow"
	default:
		return "green"
	}
}

// formatPercentMetric 格式化百分比文本（保留至多 1 位小数）。
func formatPercentMetric(percent float64) string {
	text := fmt.Sprintf("%.1f", percent)
	text = strings.TrimSuffix(text, ".0")
	return text + "%"
}

// formatBytesMetric 将字节数格式化为便于阅读的容量文本。
func formatBytesMetric(bytes uint64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
		tb = 1024 * gb
	)
	switch {
	case bytes >= tb:
		return fmt.Sprintf("%.1f TiB", float64(bytes)/float64(tb))
	case bytes >= gb:
		return fmt.Sprintf("%.1f GiB", float64(bytes)/float64(gb))
	case bytes >= mb:
		return fmt.Sprintf("%.1f MiB", float64(bytes)/float64(mb))
	case bytes >= kb:
		return fmt.Sprintf("%.1f KiB", float64(bytes)/float64(kb))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

// percentWidth 将百分比转换为 0-100 的整数宽度。
func percentWidth(percent float64) int {
	width := int(percent + 0.5)
	if width < 0 {
		return 0
	}
	if width > 100 {
		return 100
	}
	return width
}

// buildMetricsView 将接口指标转换为模板视图数据。
func buildMetricsView(item monitor.ServerMetrics) metricsView {
	view := metricsView{
		Status:      string(item.Status),
		StatusLabel: metricsStatusLabel(string(item.Status)),
		Error:       item.Error,
	}
	if item.Status != monitor.StatusOK && item.Status != monitor.StatusError {
		view.StatusDetail = metricsStatusDetail(string(item.Status), item.Error)
		return view
	}
	if item.CPUPercent == nil || item.MemPercent == nil || item.MemUsed == nil || item.MemTotal == nil {
		// 采集失败且从未成功：显示状态文字与原因。
		view.Status = string(monitor.StatusError)
		view.StatusLabel = metricsStatusLabel(view.Status)
		view.StatusDetail = metricsStatusDetail(view.Status, item.Error)
		return view
	}

	view.HasMetrics = true
	view.Stale = item.Status == monitor.StatusError
	cpuPercent := *item.CPUPercent
	memPercent := *item.MemPercent
	memUsed := *item.MemUsed
	memTotal := *item.MemTotal

	cpuLabel := fmt.Sprintf("CPU 使用率 %s", formatPercentMetric(cpuPercent))
	view.CPU = metricBarView{
		Text:    formatPercentMetric(cpuPercent),
		Width:   percentWidth(cpuPercent),
		Level:   percentLevel(cpuPercent),
		Label:   cpuLabel,
		Tooltip: cpuLabel,
	}
	memLabel := fmt.Sprintf("内存已用 %s / %s（%s）", formatBytesMetric(memUsed), formatBytesMetric(memTotal), formatPercentMetric(memPercent))
	view.Mem = metricBarView{
		Text:    formatPercentMetric(memPercent),
		Width:   percentWidth(memPercent),
		Level:   percentLevel(memPercent),
		Label:   memLabel,
		Tooltip: memLabel,
	}
	for _, disk := range item.Disks {
		diskView := metricDiskView{Mount: disk.Mount}
		if disk.Error != "" {
			diskView.Error = disk.Error
			diskView.Text = "—"
			diskView.Aria = fmt.Sprintf("磁盘 %s 采集失败：%s", disk.Mount, disk.Error)
			diskView.Tooltip = disk.Error
		} else {
			diskView.Text = formatPercentMetric(disk.Percent)
			diskView.Width = percentWidth(disk.Percent)
			diskView.Level = percentLevel(disk.Percent)
			diskView.Aria = fmt.Sprintf("磁盘 %s 使用率 %s，已用 %s / %s", disk.Mount, formatPercentMetric(disk.Percent), formatBytesMetric(disk.Used), formatBytesMetric(disk.Total))
			diskView.Tooltip = diskView.Aria
		}
		view.Disks = append(view.Disks, diskView)
	}
	return view
}

// buildMetricsViewMap 将接口响应转换为按服务器 ID 索引的模板视图。
func buildMetricsViewMap(metrics monitor.ProjectMetrics) map[string]metricsView {
	views := make(map[string]metricsView, len(metrics.Servers))
	for serverID, item := range metrics.Servers {
		views[serverID] = buildMetricsView(item)
	}
	return views
}

// pendingMetricsView 返回未获取到指标时的默认占位视图。
func pendingMetricsView() metricsView {
	return metricsView{
		Status:       string(monitor.StatusPending),
		StatusLabel:  metricsStatusLabel(string(monitor.StatusPending)),
		StatusDetail: metricsStatusDetail(string(monitor.StatusPending), ""),
	}
}

// handleProjectMetrics 返回当前项目全部服务器的资源监控数据。
// 请求本身会更新项目查看租约并触发按需采集，但不会阻塞等待探测完成。
func (s *Server) handleProjectMetrics(w http.ResponseWriter, r *http.Request) {
	sess, user := s.authenticate(w, r)
	if sess == nil || user == nil {
		writeJSONError(w, http.StatusUnauthorized, "未登录或会话已过期，请刷新页面重新登录。", "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	if _, err := s.store.GetProject(projectID); err != nil {
		writeJSONError(w, http.StatusNotFound, "项目不存在或已被删除。", "not_found")
		return
	}
	if !s.store.CanAccessProject(user, projectID) {
		writeJSONError(w, http.StatusForbidden, "您没有权限访问该项目，请联系管理员授权。", "forbidden")
		return
	}
	force := strings.TrimSpace(r.URL.Query().Get("refresh")) == "1"
	metrics := s.monitor.EnsureProject(projectID, force)
	if metrics.RefreshedAt == "" {
		metrics.RefreshedAt = time.Now().In(time.Local).Format(time.RFC3339)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, metrics)
}
