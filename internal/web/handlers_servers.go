package web

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
)

// ungroupedServerGroupName 是未填写分组时服务器或项目列表中展示的默认分组名称。
const ungroupedServerGroupName = "未分组"

// displayGroupName 返回分组字段用于展示和归类的名称。
func displayGroupName(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		return ungroupedServerGroupName
	}
	return name
}

// sortGroupNames 按名称排序分组名称，忽略大小写后按字符顺序比较，未分组始终排在最后。
func sortGroupNames(names []string) {
	sort.Slice(names, func(i, j int) bool {
		if names[i] == ungroupedServerGroupName {
			return false
		}
		if names[j] == ungroupedServerGroupName {
			return true
		}
		left, right := strings.ToLower(names[i]), strings.ToLower(names[j])
		if left == right {
			return names[i] < names[j]
		}
		return left < right
	})
}

// normalizeGroupSuggestions 去重、过滤未分组并按分组顺序返回候选名称。
func normalizeGroupSuggestions(rawNames []string) []string {
	seen := make(map[string]bool)
	names := make([]string, 0, len(rawNames))
	for _, rawName := range rawNames {
		name := strings.TrimSpace(rawName)
		if name == "" || name == ungroupedServerGroupName || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	sortGroupNames(names)
	return names
}

// serverGroupSuggestions 返回服务器表单中可供选择的分组名称，不含未分组。
func serverGroupSuggestions(servers []*config.Server) []string {
	rawNames := make([]string, 0, len(servers))
	for _, server := range servers {
		rawNames = append(rawNames, server.Group)
	}
	return normalizeGroupSuggestions(rawNames)
}

// serverGroup 是服务器列表页面按分组归类后的展示数据。
type serverGroup struct {
	Name    string
	Servers []*config.Server
}

// groupServers 将服务器按分组归类，分组按名称排序，未分组始终排在最后。
// 传入的服务器列表本身已按服务器名称排序，归类后保持组内顺序不变。
func groupServers(servers []*config.Server) []serverGroup {
	byName := make(map[string][]*config.Server)
	names := make([]string, 0)
	for _, server := range servers {
		name := displayGroupName(server.Group)
		if _, exists := byName[name]; !exists {
			names = append(names, name)
		}
		byName[name] = append(byName[name], server)
	}
	sortGroupNames(names)
	groups := make([]serverGroup, 0, len(names))
	for _, name := range names {
		groups = append(groups, serverGroup{Name: name, Servers: byName[name]})
	}
	return groups
}

// hasNamedServerGroups 判断服务器列表中是否存在至少一个命名分组（排除“未分组”）。
// 分组导航仅在存在命名分组时展示；全部服务器都未分组时隐藏，避免只提供一个“未分组”入口。
func hasNamedServerGroups(groups []serverGroup) bool {
	for _, group := range groups {
		if group.Name != ungroupedServerGroupName {
			return true
		}
	}
	return false
}

// loadProject 根据路径参数加载当前项目并校验访问权限。
// 项目不存在时渲染中文 404 页面；当前用户无权限时渲染中文 403 页面。
func (s *Server) loadProject(w http.ResponseWriter, r *http.Request, user *config.User) (*config.Project, bool) {
	project, err := s.store.GetProject(r.PathValue("id"))
	if err != nil {
		if wantsJSON(r) {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "该项目不存在或已被删除。"})
			return nil, false
		}
		s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
		return nil, false
	}
	if !s.store.CanAccessProject(user, project.ID) {
		if wantsJSON(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "您没有权限访问该项目，请联系管理员授权。"})
			return nil, false
		}
		s.renderError(w, r, http.StatusForbidden, "无权访问项目", "您没有权限访问该项目，请联系管理员授权。")
		return nil, false
	}
	return project, true
}

// handleDashboard 展示当前项目下的服务器列表。
func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	servers, err := s.store.ListServers(project.ID)
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
		return
	}
	data := s.newPageData(r, sess, user)
	data.Title = "服务器连接"
	data.Active = "servers"
	data.Project = project
	data.Servers = servers
	data.ServerGroups = groupServers(servers)
	data.HasNamedServerGroups = hasNamedServerGroups(data.ServerGroups)
	data.ProjectCount = len(s.store.ListProjectsForUser(user))
	data.Metrics = buildMetricsViewMap(s.monitor.EnsureProject(project.ID, false))
	data.MaxTerminalTabs = s.store.TerminalConfig().MaxTabs
	if data.MaxTerminalTabs <= 0 {
		data.MaxTerminalTabs = config.DefaultTerminalMaxTabs
	}
	if user.IsAdmin() {
		// 批量导出目标项目下拉框只列出当前项目之外的其他项目。
		projects := s.store.ListProjects()
		otherProjects := make([]*config.Project, 0, len(projects))
		for _, item := range projects {
			if item.ID != project.ID {
				otherProjects = append(otherProjects, item)
			}
		}
		data.Projects = otherProjects
	}
	s.renderPage(w, "index", "layout", data, http.StatusOK)
}

// handleServerNew 展示新增服务器表单，同时填写首个登录账号。
func (s *Server) handleServerNew(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	form := map[string]string{
		"name":                "",
		"group":               "",
		"host":                "",
		"port":                "22",
		"description":         "",
		"username":            "",
		"auth_type":           string(config.AuthPassword),
		"account_description": "",
		"monitor_enabled":     "1",
		"disk_mounts":         "",
	}
	s.renderServerForm(w, r, sess, user, project, nil, false, form, "", http.StatusOK)
}

// handleServerCreate 保存新增的服务器配置及其首个登录账号。
func (s *Server) handleServerCreate(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	form := serverFormFromRequest(r)
	input, err := serverInputFromRequest(r)
	if err == nil {
		var accountInput config.ServerAccountInput
		accountInput, err = serverFirstAccountInputFromRequest(r)
		if err == nil {
			_, err = s.store.CreateServer(project.ID, input, accountInput)
		}
	}
	if err != nil {
		s.renderServerForm(w, r, sess, user, project, nil, false, form, friendlyServerError(err), http.StatusUnprocessableEntity)
		return
	}
	log.Printf("用户 %s 在项目“%s”中新增了服务器配置：%s", user.Username, sanitizeLogField(project.Name), sanitizeLogField(input.Name))
	http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"?msg="+url.QueryEscape("服务器配置已创建"), http.StatusSeeOther)
}

// handleServerEdit 展示编辑服务器表单，包含主机信息与登录账号默认项选择。
func (s *Server) handleServerEdit(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	server, err := s.store.GetServer(project.ID, r.PathValue("serverID"))
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "服务器不存在", "该服务器配置不存在或已被删除。")
		return
	}
	s.renderServerForm(w, r, sess, user, project, server, true, serverFormValues(server), "", http.StatusOK)
}

// handleServerUpdate 保存服务器主机信息与默认登录账号。
func (s *Server) handleServerUpdate(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	serverID := r.PathValue("serverID")
	existing, err := s.store.GetServer(project.ID, serverID)
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "服务器不存在", "该服务器配置不存在或已被删除。")
		return
	}
	form := serverFormFromRequest(r)
	input, err := serverInputFromRequest(r)
	if err == nil {
		var updated *config.Server
		updated, err = s.store.UpdateServer(project.ID, serverID, input, form["default_account_id"])
		if err == nil {
			// 主机地址或端口变化时，UpdateServer 已在同一事务中自动清除旧的主机密钥指纹。
			fingerprintCleared := (existing.Host != updated.Host || existing.Port != updated.Port) && existing.HostKeyFingerprint != ""
			log.Printf("用户 %s 修改了项目“%s”中的服务器配置：%s", user.Username, sanitizeLogField(project.Name), sanitizeLogField(updated.Name))
			message := "服务器配置已更新"
			if fingerprintCleared {
				message = "服务器配置已更新，主机地址或端口已变更，已清除旧的主机密钥指纹"
			}
			http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"?msg="+url.QueryEscape(message), http.StatusSeeOther)
			return
		}
	}
	s.renderServerForm(w, r, sess, user, project, existing, true, form, friendlyServerError(err), http.StatusUnprocessableEntity)
}

// handleServerDelete 删除服务器配置及其全部登录账号。
func (s *Server) handleServerDelete(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	serverID := r.PathValue("serverID")
	if err := s.store.DeleteServer(project.ID, serverID); err != nil {
		if errors.Is(err, config.ErrServerNotFound) || errors.Is(err, config.ErrProjectNotFound) {
			s.renderError(w, r, http.StatusNotFound, "服务器不存在", "该服务器配置不存在或已被删除。")
			return
		}
		log.Printf("删除服务器配置失败：%v", err)
		s.renderError(w, r, http.StatusInternalServerError, "删除失败", "删除服务器配置时发生错误，请稍后重试。")
		return
	}
	log.Printf("用户 %s 在项目“%s”中删除了服务器配置：%s", user.Username, sanitizeLogField(project.Name), sanitizeLogField(serverID))
	http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"?msg="+url.QueryEscape("服务器配置已删除"), http.StatusSeeOther)
}

// handleServerClone 在项目内克隆指定服务器配置到原分组中。
func (s *Server) handleServerClone(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	serverID := r.PathValue("serverID")
	cloned, err := s.store.CloneServer(project.ID, serverID)
	if err != nil {
		if errors.Is(err, config.ErrServerNotFound) || errors.Is(err, config.ErrProjectNotFound) || errors.Is(err, config.ErrAccountNotFound) {
			s.renderError(w, r, http.StatusNotFound, "服务器不存在", "该服务器配置不存在或已被删除。")
			return
		}
		log.Printf("克隆服务器配置失败：%v", err)
		s.renderError(w, r, http.StatusInternalServerError, "克隆失败", "克隆服务器配置时发生错误，请稍后重试。")
		return
	}
	log.Printf("用户 %s 在项目“%s”中克隆了服务器配置：%s -> %s", user.Username, sanitizeLogField(project.Name), sanitizeLogField(serverID), sanitizeLogField(cloned.ID))
	http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"?msg="+url.QueryEscape("已克隆服务器配置："+cloned.Name), http.StatusSeeOther)
}

// handleServerGroupRename 将项目内某个分组下的全部服务器重命名为新的分组名称。
func (s *Server) handleServerGroupRename(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	oldGroup := strings.TrimSpace(r.PostFormValue("old_group"))
	newGroup := strings.TrimSpace(r.PostFormValue("new_group"))
	updated, err := s.store.RenameServerGroup(project.ID, oldGroup, newGroup)
	if err != nil {
		switch {
		case errors.Is(err, config.ErrProjectNotFound):
			s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
		case errors.Is(err, config.ErrServerGroupNotFound):
			s.renderError(w, r, http.StatusNotFound, "分组不存在", "该分组不存在或没有服务器。")
		default:
			s.renderError(w, r, http.StatusUnprocessableEntity, "重命名失败", err.Error())
		}
		return
	}
	log.Printf("用户 %s 在项目“%s”中将分组 %s 重命名为 %s（%d 台服务器）", user.Username, sanitizeLogField(project.Name), sanitizeLogField(oldGroup), sanitizeLogField(newGroup), updated)
	message := "已重命名分组：“" + oldGroup + "” → “" + newGroup + "”"
	if newGroup == "" {
		message = "已将分组“" + oldGroup + "”移入未分组"
	}
	http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"?msg="+url.QueryEscape(message), http.StatusSeeOther)
}

// handleServerExport 将项目内勾选的一批服务器批量导出到另一个项目，仅管理员可用。
func (s *Server) handleServerExport(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	targetID := strings.TrimSpace(r.PostFormValue("target_project_id"))
	if targetID == "" {
		s.renderServerExportError(w, r, "请选择目标项目。")
		return
	}
	target, err := s.store.GetProject(targetID)
	if err != nil {
		s.renderServerExportError(w, r, "目标项目不存在或已被删除。")
		return
	}
	serverIDs := r.PostForm["server_ids"]
	exported, err := s.store.ExportServersToProject(project.ID, serverIDs, target.ID, time.Now())
	if err != nil {
		switch {
		case errors.Is(err, config.ErrProjectNotFound):
			s.renderServerExportError(w, r, "项目不存在或已被删除。")
		case errors.Is(err, config.ErrServerNotFound):
			s.renderServerExportError(w, r, "所选服务器不存在或已被删除。")
		case errors.Is(err, config.ErrAccountNotFound):
			s.renderServerExportError(w, r, "所选服务器缺少登录账号。")
		default:
			s.renderServerExportError(w, r, err.Error())
		}
		return
	}
	log.Printf("管理员 %s 从项目“%s”向项目“%s”导出了 %d 台服务器", user.Username, sanitizeLogField(project.Name), sanitizeLogField(target.Name), len(exported))
	message := fmt.Sprintf("已将 %d 台服务器导出到项目“%s”", len(exported), target.Name)
	http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"?msg="+url.QueryEscape(message), http.StatusSeeOther)
}

// renderServerExportError 返回服务器批量导出校验失败的中文错误页面。
func (s *Server) renderServerExportError(w http.ResponseWriter, r *http.Request, message string) {
	s.renderError(w, r, http.StatusUnprocessableEntity, "批量导出失败", message)
}

// handleServerResetHostKey 清除已信任的主机密钥指纹，所有登录账号共享该指纹。
func (s *Server) handleServerResetHostKey(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	serverID := r.PathValue("serverID")
	if _, err := s.store.GetServer(project.ID, serverID); err != nil {
		if wantsJSON(r) {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "该服务器配置不存在或已被删除。"})
			return
		}
		s.renderError(w, r, http.StatusNotFound, "服务器不存在", "该服务器配置不存在或已被删除。")
		return
	}
	if err := s.store.ClearHostKeyFingerprint(project.ID, serverID); err != nil {
		log.Printf("清除主机密钥指纹失败：%v", err)
		if wantsJSON(r) {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "清除主机密钥指纹时发生错误，请稍后重试。"})
			return
		}
		s.renderError(w, r, http.StatusInternalServerError, "操作失败", "清除主机密钥指纹时发生错误，请稍后重试。")
		return
	}
	log.Printf("用户 %s 清除了服务器 %s 的主机密钥指纹", user.Username, sanitizeLogField(serverID))
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"message":         "已清除主机密钥指纹，下次连接时将重新信任新的主机密钥",
			"has_fingerprint": false,
		})
		return
	}
	http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"/servers/"+url.PathEscape(serverID)+"/edit?msg="+url.QueryEscape("已清除主机密钥指纹，下次连接时将重新信任新的主机密钥"), http.StatusSeeOther)
}

// handleServerAccountNew 展示新增服务器登录账号表单。
func (s *Server) handleServerAccountNew(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	serverID := r.PathValue("serverID")
	server, err := s.store.GetServer(project.ID, serverID)
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "服务器不存在", "该服务器配置不存在或已被删除。")
		return
	}
	form := map[string]string{
		"username":    "",
		"auth_type":   string(config.AuthPassword),
		"description": "",
	}
	s.renderServerAccountForm(w, r, sess, user, project, server, nil, false, form, "", http.StatusOK)
}

// handleServerAccountCreate 在指定服务器下新增登录账号。
func (s *Server) handleServerAccountCreate(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	serverID := r.PathValue("serverID")
	server, err := s.store.GetServer(project.ID, serverID)
	if err != nil {
		if wantsJSON(r) {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "该服务器配置不存在或已被删除。"})
			return
		}
		s.renderError(w, r, http.StatusNotFound, "服务器不存在", "该服务器配置不存在或已被删除。")
		return
	}
	form := serverAccountFormFromRequest(r)
	input, err := serverAccountInputFromRequest(r)
	if err == nil {
		_, err = s.store.CreateServerAccount(project.ID, serverID, input)
	}
	if err != nil {
		if wantsJSON(r) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "error": friendlyServerError(err)})
			return
		}
		s.renderServerAccountForm(w, r, sess, user, project, server, nil, false, form, friendlyServerError(err), http.StatusUnprocessableEntity)
		return
	}
	log.Printf("用户 %s 在项目“%s”的服务器 %s 中新增了登录账号：%s", user.Username, sanitizeLogField(project.Name), sanitizeLogField(serverID), sanitizeLogField(input.Username))
	if wantsJSON(r) {
		s.writeServerAccountMutationJSON(w, project, serverID, "登录账号已创建")
		return
	}
	http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"/servers/"+url.PathEscape(serverID)+"/edit?msg="+url.QueryEscape("登录账号已创建"), http.StatusSeeOther)
}

// handleServerAccountEdit 展示编辑服务器登录账号表单。
func (s *Server) handleServerAccountEdit(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	server, account, ok := s.loadServerAccount(w, r, user, project)
	if !ok {
		return
	}
	s.renderServerAccountForm(w, r, sess, user, project, server, account, true, serverAccountFormValues(account), "", http.StatusOK)
}

// handleServerAccountUpdate 保存服务器登录账号修改。
func (s *Server) handleServerAccountUpdate(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	server, existing, ok := s.loadServerAccount(w, r, user, project)
	if !ok {
		return
	}
	form := serverAccountFormFromRequest(r)
	input, err := serverAccountInputFromRequest(r)
	if err == nil {
		input = mergeServerAccountSecrets(input, existing)
		if _, err = s.store.UpdateServerAccount(project.ID, server.ID, existing.ID, input); err == nil {
			log.Printf("用户 %s 修改了项目“%s”中服务器 %s 的登录账号：%s", user.Username, sanitizeLogField(project.Name), sanitizeLogField(server.ID), sanitizeLogField(input.Username))
			if wantsJSON(r) {
				s.writeServerAccountMutationJSON(w, project, server.ID, "登录账号已更新")
				return
			}
			http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"/servers/"+url.PathEscape(server.ID)+"/edit?msg="+url.QueryEscape("登录账号已更新"), http.StatusSeeOther)
			return
		}
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "error": friendlyServerError(err)})
		return
	}
	s.renderServerAccountForm(w, r, sess, user, project, server, existing, true, form, friendlyServerError(err), http.StatusUnprocessableEntity)
}

// handleServerAccountDelete 删除服务器登录账号；默认账号与最后一个账号不能删除。
func (s *Server) handleServerAccountDelete(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	serverID := r.PathValue("serverID")
	accountID := r.PathValue("accountID")
	if err := s.store.DeleteServerAccount(project.ID, serverID, accountID); err != nil {
		switch {
		case errors.Is(err, config.ErrServerNotFound), errors.Is(err, config.ErrAccountNotFound):
			if wantsJSON(r) {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "该登录账号不存在或已被删除。"})
				return
			}
			s.renderError(w, r, http.StatusNotFound, "登录账号不存在", "该登录账号不存在或已被删除。")
		case errors.Is(err, config.ErrLastAccount), errors.Is(err, config.ErrDeleteDefaultAccount):
			if wantsJSON(r) {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "error": friendlyServerError(err)})
				return
			}
			http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"/servers/"+url.PathEscape(serverID)+"/edit?msg="+url.QueryEscape(friendlyServerError(err)), http.StatusSeeOther)
		default:
			log.Printf("删除服务器登录账号失败：%v", err)
			if wantsJSON(r) {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "删除登录账号时发生错误，请稍后重试。"})
				return
			}
			s.renderError(w, r, http.StatusInternalServerError, "删除失败", "删除登录账号时发生错误，请稍后重试。")
		}
		return
	}
	log.Printf("用户 %s 删除了项目“%s”中服务器 %s 的登录账号 %s", user.Username, sanitizeLogField(project.Name), sanitizeLogField(serverID), sanitizeLogField(accountID))
	if wantsJSON(r) {
		s.writeServerAccountMutationJSON(w, project, serverID, "登录账号已删除")
		return
	}
	http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"/servers/"+url.PathEscape(serverID)+"/edit?msg="+url.QueryEscape("登录账号已删除"), http.StatusSeeOther)
}

// loadServerAccount 加载路径参数中的服务器及其登录账号并校验归属。
func (s *Server) loadServerAccount(w http.ResponseWriter, r *http.Request, user *config.User, project *config.Project) (*config.Server, *config.ServerAccount, bool) {
	server, err := s.store.GetServer(project.ID, r.PathValue("serverID"))
	if err != nil {
		if wantsJSON(r) {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "该服务器配置不存在或已被删除。"})
			return nil, nil, false
		}
		s.renderError(w, r, http.StatusNotFound, "服务器不存在", "该服务器配置不存在或已被删除。")
		return nil, nil, false
	}
	account := server.AccountByID(r.PathValue("accountID"))
	if account == nil {
		if wantsJSON(r) {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "该登录账号不存在或已被删除。"})
			return nil, nil, false
		}
		s.renderError(w, r, http.StatusNotFound, "登录账号不存在", "该登录账号不存在或已被删除。")
		return nil, nil, false
	}
	return server, account, true
}

// renderServerForm 渲染服务器新增或编辑表单。
func (s *Server) renderServerForm(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User, project *config.Project, server *config.Server, isEdit bool, form map[string]string, errorMessage string, status int) {
	data := s.newPageData(r, sess, user)
	data.Title = "新增服务器"
	if isEdit {
		data.Title = "编辑服务器"
	}
	data.Active = "servers"
	data.Project = project
	data.Server = server
	data.IsEdit = isEdit
	data.Form = form
	data.ServerGroupSuggestions = serverGroupSuggestions(project.Servers)
	data.Error = errorMessage
	s.renderPage(w, "server_form", "layout", data, status)
}

// renderServerAccountRows 渲染服务器编辑页账号表格的 tbody 内部行。
func (s *Server) renderServerAccountRows(server *config.Server, selectedDefaultID string) (string, error) {
	if selectedDefaultID == "" {
		selectedDefaultID = server.DefaultAccountID
	}
	data := pageData{
		Server: server,
		Form: map[string]string{
			"default_account_id": selectedDefaultID,
		},
	}
	tmpl, ok := s.templates["server_account_rows"]
	if !ok {
		return "", errors.New("模板不存在：server_account_rows")
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "server_account_rows", data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// writeServerAccountMutationJSON 重新加载服务器并返回账号变更后的 JSON 结果。
func (s *Server) writeServerAccountMutationJSON(w http.ResponseWriter, project *config.Project, serverID, message string) {
	updated, err := s.store.GetServer(project.ID, serverID)
	if err != nil {
		log.Printf("重新加载服务器失败：%v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "服务器配置读取失败，请刷新页面后重试。"})
		return
	}
	rows, err := s.renderServerAccountRows(updated, updated.DefaultAccountID)
	if err != nil {
		log.Printf("渲染服务器账号列表失败：%v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "账号列表渲染失败，请刷新页面后重试。"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"message":            message,
		"accounts_html":      rows,
		"default_account_id": updated.DefaultAccountID,
	})
}

// renderServerAccountForm 渲染服务器登录账号新增或编辑表单。
func (s *Server) renderServerAccountForm(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User, project *config.Project, server *config.Server, account *config.ServerAccount, isEdit bool, form map[string]string, errorMessage string, status int) {
	data := s.newPageData(r, sess, user)
	data.Title = "新增登录账号"
	if isEdit {
		data.Title = "编辑登录账号"
	}
	data.Active = "servers"
	data.Project = project
	data.Server = server
	data.ServerAccount = account
	data.IsEdit = isEdit
	data.Form = form
	data.Error = errorMessage
	s.renderPage(w, "server_account_form", "layout", data, status)
}

// serverFormValues 将服务器配置转换为表单回填值。
func serverFormValues(server *config.Server) map[string]string {
	monitorEnabled := ""
	if server.MonitoringEnabled() {
		monitorEnabled = "1"
	}
	return map[string]string{
		"name":               server.Name,
		"group":              server.Group,
		"host":               server.Host,
		"port":               strconv.Itoa(server.Port),
		"description":        server.Description,
		"default_account_id": server.DefaultAccountID,
		"monitor_enabled":    monitorEnabled,
		"disk_mounts":        strings.Join(server.DiskMounts, "\n"),
	}
}

// serverAccountFormValues 将服务器登录账号转换为表单回填值（不包含敏感信息）。
func serverAccountFormValues(account *config.ServerAccount) map[string]string {
	return map[string]string{
		"username":    account.Username,
		"auth_type":   string(account.AuthType),
		"description": account.Description,
	}
}

// serverFormFromRequest 读取服务器表单原始值用于校验失败后的回填。
// 新增服务器时同时包含首个登录账号的字段。
func serverFormFromRequest(r *http.Request) map[string]string {
	authType := strings.TrimSpace(r.PostFormValue("auth_type"))
	if authType == "" {
		authType = string(config.AuthPassword)
	}
	monitorEnabled := ""
	if r.PostFormValue("monitor_enabled") != "" {
		monitorEnabled = "1"
	}
	return map[string]string{
		"name":                strings.TrimSpace(r.PostFormValue("name")),
		"group":               strings.TrimSpace(r.PostFormValue("group")),
		"host":                strings.TrimSpace(r.PostFormValue("host")),
		"port":                strings.TrimSpace(r.PostFormValue("port")),
		"description":         strings.TrimSpace(r.PostFormValue("description")),
		"default_account_id":  strings.TrimSpace(r.PostFormValue("default_account_id")),
		"username":            strings.TrimSpace(r.PostFormValue("username")),
		"auth_type":           authType,
		"account_description": strings.TrimSpace(r.PostFormValue("account_description")),
		"monitor_enabled":     monitorEnabled,
		"disk_mounts":         r.PostFormValue("disk_mounts"),
	}
}

// serverAccountFormFromRequest 读取服务器登录账号表单原始值用于校验失败后的回填。
func serverAccountFormFromRequest(r *http.Request) map[string]string {
	authType := strings.TrimSpace(r.PostFormValue("auth_type"))
	if authType == "" {
		authType = string(config.AuthPassword)
	}
	return map[string]string{
		"username":    strings.TrimSpace(r.PostFormValue("username")),
		"auth_type":   authType,
		"description": strings.TrimSpace(r.PostFormValue("description")),
	}
}

// serverInputFromRequest 解析并校验表单中的服务器主机信息。
func serverInputFromRequest(r *http.Request) (config.ServerInput, error) {
	port, err := parsePort(r.PostFormValue("port"))
	if err != nil {
		return config.ServerInput{}, err
	}
	mounts, err := config.ParseDiskMountsInput(r.PostFormValue("disk_mounts"))
	if err != nil {
		return config.ServerInput{}, err
	}
	monitorEnabled := r.PostFormValue("monitor_enabled") != ""
	return config.ServerInput{
		Name:           strings.TrimSpace(r.PostFormValue("name")),
		Group:          strings.TrimSpace(r.PostFormValue("group")),
		Host:           strings.TrimSpace(r.PostFormValue("host")),
		Port:           port,
		Description:    strings.TrimSpace(r.PostFormValue("description")),
		MonitorEnabled: &monitorEnabled,
		DiskMounts:     mounts,
	}, nil
}

// serverFirstAccountInputFromRequest 解析新增服务器表单中的首个登录账号字段。
// 新增服务器与服务器基本信息共用同一个表单，因此账号备注使用带前缀的字段名避免与服务器备注冲突。
func serverFirstAccountInputFromRequest(r *http.Request) (config.ServerAccountInput, error) {
	input, err := serverAccountInputFromRequest(r)
	if err != nil {
		return input, err
	}
	input.Description = strings.TrimSpace(r.PostFormValue("account_description"))
	return input, nil
}

// serverAccountInputFromRequest 解析并校验表单中的服务器登录账号信息。
func serverAccountInputFromRequest(r *http.Request) (config.ServerAccountInput, error) {
	authType := config.AuthType(strings.TrimSpace(r.PostFormValue("auth_type")))
	if authType == "" {
		authType = config.AuthPassword
	}
	privateKey := r.PostFormValue("private_key")
	if strings.TrimSpace(privateKey) == "" {
		privateKey = ""
	} else {
		privateKey = strings.TrimRight(strings.ReplaceAll(privateKey, "\r\n", "\n"), "\n") + "\n"
	}
	return config.ServerAccountInput{
		Username:    strings.TrimSpace(r.PostFormValue("username")),
		AuthType:    authType,
		Password:    r.PostFormValue("password"),
		PrivateKey:  privateKey,
		Passphrase:  r.PostFormValue("passphrase"),
		Description: strings.TrimSpace(r.PostFormValue("description")),
	}, nil
}

// mergeServerAccountSecrets 合并编辑账号时留空的敏感字段，并清理与当前认证方式无关的字段。
func mergeServerAccountSecrets(input config.ServerAccountInput, existing *config.ServerAccount) config.ServerAccountInput {
	if input.AuthType == config.AuthPassword {
		if input.Password == "" {
			input.Password = existing.Password
		}
		input.PrivateKey = ""
		input.Passphrase = ""
		return input
	}
	// 私钥认证：提交了新私钥则使用新私钥，口令也一并按新输入处理；未提交新私钥则保持原值。
	if strings.TrimSpace(input.PrivateKey) == "" {
		input.PrivateKey = existing.PrivateKey
		if input.Passphrase == "" {
			input.Passphrase = existing.Passphrase
		}
	} else if input.Passphrase == "" && existing.AuthType == config.AuthPrivateKey {
		// 用户只更换私钥但未填写口令：可能是无口令私钥，也可能遗漏了旧口令。
		// 若旧私钥口令非空，先保留旧口令，SSH 连接时若解析失败会给出明确提示。
		input.Passphrase = existing.Passphrase
	}
	input.Password = ""
	return input
}

// friendlyServerError 将服务器相关错误转换为适合展示的中文提示。
func friendlyServerError(err error) string {
	switch {
	case errors.Is(err, config.ErrProjectNotFound):
		return "所属项目不存在或已被删除。"
	case errors.Is(err, config.ErrServerNotFound):
		return "该服务器配置不存在或已被删除。"
	case errors.Is(err, config.ErrAccountNotFound):
		return "该登录账号不存在或已被删除。"
	case errors.Is(err, config.ErrAccountUsernameExists):
		return "该服务器下已存在相同 SSH 用户名的登录账号。"
	case errors.Is(err, config.ErrLastAccount):
		return "服务器至少需要保留一个登录账号。"
	case errors.Is(err, config.ErrDeleteDefaultAccount):
		return "请先切换默认账号并保存后再删除。"
	case errors.Is(err, config.ErrServerGroupNotFound):
		return "该分组不存在或没有服务器。"
	default:
		return err.Error()
	}
}
