package web

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
)

// ungroupedServerGroupName 是未填写分组时服务器列表中展示的默认分组名称。
const ungroupedServerGroupName = "未分组"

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
		name := strings.TrimSpace(server.Group)
		if name == "" {
			name = ungroupedServerGroupName
		}
		if _, exists := byName[name]; !exists {
			names = append(names, name)
		}
		byName[name] = append(byName[name], server)
	}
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
	groups := make([]serverGroup, 0, len(names))
	for _, name := range names {
		groups = append(groups, serverGroup{Name: name, Servers: byName[name]})
	}
	return groups
}

// loadProject 根据路径参数加载当前项目并校验访问权限。
// 项目不存在时渲染中文 404 页面；当前用户无权限时渲染中文 403 页面。
func (s *Server) loadProject(w http.ResponseWriter, r *http.Request, user *config.User) (*config.Project, bool) {
	project, err := s.store.GetProject(r.PathValue("id"))
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
		return nil, false
	}
	if !s.store.CanAccessProject(user, project.ID) {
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
	data.MaxTerminalTabs = s.store.TerminalConfig().MaxTabs
	if data.MaxTerminalTabs <= 0 {
		data.MaxTerminalTabs = config.DefaultTerminalMaxTabs
	}
	s.renderPage(w, "index", "layout", data, http.StatusOK)
}

// handleServerNew 展示新增服务器表单。
func (s *Server) handleServerNew(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	form := map[string]string{
		"name":        "",
		"group":       "",
		"host":        "",
		"port":        "22",
		"username":    "",
		"auth_type":   string(config.AuthPassword),
		"description": "",
	}
	s.renderServerForm(w, r, sess, user, project, nil, false, form, "", http.StatusOK)
}

// handleServerCreate 保存新增的服务器配置。
func (s *Server) handleServerCreate(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	form := serverFormFromRequest(r)
	input, err := serverInputFromRequest(r)
	if err == nil {
		_, err = s.store.CreateServer(project.ID, input)
	}
	if err != nil {
		s.renderServerForm(w, r, sess, user, project, nil, false, form, friendlyServerError(err), http.StatusUnprocessableEntity)
		return
	}
	log.Printf("用户 %s 在项目“%s”中新增了服务器配置：%s", user.Username, project.Name, input.Name)
	http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"?msg="+url.QueryEscape("服务器配置已创建"), http.StatusSeeOther)
}

// handleServerEdit 展示编辑服务器表单。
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

// handleServerUpdate 保存服务器配置修改。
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
		input = mergeServerSecrets(input, existing)
		var updated *config.Server
		updated, err = s.store.UpdateServer(project.ID, serverID, input)
		if err == nil {
			// 主机地址或端口变化后，旧的主机密钥指纹不再适用，清除后重新信任。
			hostChanged := existing.Host != updated.Host || existing.Port != updated.Port
			if hostChanged && updated.HostKeyFingerprint != "" {
				if clearErr := s.store.ClearHostKeyFingerprint(project.ID, serverID); clearErr != nil {
					log.Printf("清除服务器 %s 的主机密钥指纹失败：%v", serverID, clearErr)
				}
			}
			log.Printf("用户 %s 修改了项目“%s”中的服务器配置：%s", user.Username, project.Name, updated.Name)
			message := "服务器配置已更新"
			if hostChanged && updated.HostKeyFingerprint != "" {
				message = "服务器配置已更新；主机地址已变更，已清除旧的主机密钥指纹"
			}
			http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"?msg="+url.QueryEscape(message), http.StatusSeeOther)
			return
		}
	}
	s.renderServerForm(w, r, sess, user, project, existing, true, form, friendlyServerError(err), http.StatusUnprocessableEntity)
}

// handleServerDelete 删除服务器配置。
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
	log.Printf("用户 %s 在项目“%s”中删除了服务器配置：%s", user.Username, project.Name, serverID)
	http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"?msg="+url.QueryEscape("服务器配置已删除"), http.StatusSeeOther)
}

// handleServerResetHostKey 清除已信任的主机密钥指纹。
func (s *Server) handleServerResetHostKey(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, ok := s.loadProject(w, r, user)
	if !ok {
		return
	}
	serverID := r.PathValue("serverID")
	if _, err := s.store.GetServer(project.ID, serverID); err != nil {
		s.renderError(w, r, http.StatusNotFound, "服务器不存在", "该服务器配置不存在或已被删除。")
		return
	}
	if err := s.store.ClearHostKeyFingerprint(project.ID, serverID); err != nil {
		log.Printf("清除主机密钥指纹失败：%v", err)
		s.renderError(w, r, http.StatusInternalServerError, "操作失败", "清除主机密钥指纹时发生错误，请稍后重试。")
		return
	}
	log.Printf("用户 %s 清除了服务器 %s 的主机密钥指纹", user.Username, serverID)
	http.Redirect(w, r, "/projects/"+url.PathEscape(project.ID)+"/servers/"+url.PathEscape(serverID)+"/edit?msg="+url.QueryEscape("已清除主机密钥指纹，下次连接时将重新信任新的主机密钥"), http.StatusSeeOther)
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
	data.Error = errorMessage
	s.renderPage(w, "server_form", "layout", data, status)
}

// serverFormValues 将服务器配置转换为表单回填值（不包含敏感信息）。
func serverFormValues(server *config.Server) map[string]string {
	return map[string]string{
		"name":        server.Name,
		"group":       server.Group,
		"host":        server.Host,
		"port":        strconv.Itoa(server.Port),
		"username":    server.Username,
		"auth_type":   string(server.AuthType),
		"description": server.Description,
	}
}

// serverFormFromRequest 读取表单原始值用于校验失败后的回填。
func serverFormFromRequest(r *http.Request) map[string]string {
	authType := strings.TrimSpace(r.PostFormValue("auth_type"))
	if authType == "" {
		authType = string(config.AuthPassword)
	}
	return map[string]string{
		"name":        strings.TrimSpace(r.PostFormValue("name")),
		"group":       strings.TrimSpace(r.PostFormValue("group")),
		"host":        strings.TrimSpace(r.PostFormValue("host")),
		"port":        strings.TrimSpace(r.PostFormValue("port")),
		"username":    strings.TrimSpace(r.PostFormValue("username")),
		"auth_type":   authType,
		"description": strings.TrimSpace(r.PostFormValue("description")),
	}
}

// serverInputFromRequest 解析并校验表单中的服务器配置。
func serverInputFromRequest(r *http.Request) (config.ServerInput, error) {
	port, err := parsePort(r.PostFormValue("port"))
	if err != nil {
		return config.ServerInput{}, err
	}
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
	return config.ServerInput{
		Name:        strings.TrimSpace(r.PostFormValue("name")),
		Group:       strings.TrimSpace(r.PostFormValue("group")),
		Host:        strings.TrimSpace(r.PostFormValue("host")),
		Port:        port,
		Username:    strings.TrimSpace(r.PostFormValue("username")),
		AuthType:    authType,
		Password:    r.PostFormValue("password"),
		PrivateKey:  privateKey,
		Passphrase:  r.PostFormValue("passphrase"),
		Description: strings.TrimSpace(r.PostFormValue("description")),
	}, nil
}

// mergeServerSecrets 合并编辑时留空的敏感字段，并清理与当前认证方式无关的字段。
func mergeServerSecrets(input config.ServerInput, existing *config.Server) config.ServerInput {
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
	default:
		return err.Error()
	}
}
