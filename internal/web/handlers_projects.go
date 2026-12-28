package web

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
)

// handleHome 是登录后的统一入口：只有一个可访问项目时直接进入服务器列表，
// 没有项目或有多个项目时展示项目列表/选择页。
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	projects := s.store.ListProjectsForUser(user)
	if len(projects) == 1 {
		http.Redirect(w, r, "/projects/"+url.PathEscape(projects[0].ID), http.StatusSeeOther)
		return
	}
	s.renderProjectsPage(w, r, sess, user, projects)
}

// handleProjectsPage 展示当前用户有权访问的项目列表，同时作为项目管理页。
func (s *Server) handleProjectsPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	s.renderProjectsPage(w, r, sess, user, s.store.ListProjectsForUser(user))
}

// renderProjectsPage 渲染项目列表；管理员看到“项目管理”，普通成员看到“选择项目”。
func (s *Server) renderProjectsPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User, projects []*config.Project) {
	s.renderProjectsPageWithState(w, r, sess, user, projects, "", "", http.StatusOK)
}

// renderProjectsPageWithError 重新渲染项目页并展示导入或导出校验错误。
func (s *Server) renderProjectsPageWithError(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User, projects []*config.Project, errorMessage string, status int) {
	s.renderProjectsPageWithState(w, r, sess, user, projects, "", errorMessage, status)
}

// renderProjectsPageWithState 统一构造项目列表页的标题、提示与状态码。
func (s *Server) renderProjectsPageWithState(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User, projects []*config.Project, flash, errorMessage string, status int) {
	data := s.newPageData(r, sess, user)
	if flash != "" {
		data.Flash = flash
	}
	data.Title = "选择项目"
	if user.IsAdmin() {
		data.Title = "项目管理"
	}
	data.Active = "projects"
	data.Projects = projects
	data.ProjectGroups = groupProjects(projects)
	data.HasNamedProjectGroups = hasNamedProjectGroups(data.ProjectGroups)
	data.ProjectPackageMaxMB = s.projectExchangeLimitMB()
	data.Error = errorMessage
	s.renderPage(w, "projects", "layout", data, status)
}

// projectGroup 是项目列表页面按分组归类后的展示数据。
type projectGroup struct {
	Name     string
	Projects []*config.Project
}

// groupProjects 将项目按分组归类，分组按服务器列表相同的规则排序，未分组始终排在最后。
// 传入的项目列表本身按创建时间排序，归类后保持组内顺序不变。
func groupProjects(projects []*config.Project) []projectGroup {
	byName := make(map[string][]*config.Project)
	names := make([]string, 0)
	for _, project := range projects {
		name := displayGroupName(project.Group)
		if _, exists := byName[name]; !exists {
			names = append(names, name)
		}
		byName[name] = append(byName[name], project)
	}
	sortGroupNames(names)
	groups := make([]projectGroup, 0, len(names))
	for _, name := range names {
		groups = append(groups, projectGroup{Name: name, Projects: byName[name]})
	}
	return groups
}

// hasNamedProjectGroups 判断项目列表中是否存在至少一个命名分组（排除“未分组”）。
func hasNamedProjectGroups(groups []projectGroup) bool {
	for _, group := range groups {
		if group.Name != ungroupedServerGroupName {
			return true
		}
	}
	return false
}

// projectGroupSuggestions 返回项目表单中可供选择的分组名称，不含未分组。
func projectGroupSuggestions(projects []*config.Project) []string {
	seen := make(map[string]bool)
	names := make([]string, 0)
	for _, project := range projects {
		name := strings.TrimSpace(project.Group)
		if name == "" || name == ungroupedServerGroupName || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	sortGroupNames(names)
	return names
}

// handleProjectNew 展示新增项目表单，仅管理员可用。
func (s *Server) handleProjectNew(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	form := map[string]string{"name": "", "description": "", "group": ""}
	s.renderProjectForm(w, r, sess, user, nil, false, form, nil, "", http.StatusOK)
}

// handleProjectCreate 保存新增项目，仅管理员可用。
func (s *Server) handleProjectCreate(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	form, allowedUsers := projectFormFromRequest(r)
	created, err := s.store.AddProjectWithAccessAndGroup(form["name"], form["description"], form["group"], allowedUsers)
	if err != nil {
		s.renderProjectForm(w, r, sess, user, nil, false, form, allowedUsers, friendlyProjectError(err), http.StatusUnprocessableEntity)
		return
	}
	log.Printf("管理员 %s 创建了项目：%s（授权 %d 名成员）", user.Username, sanitizeLogField(created.Name), len(created.AllowedUsers))
	http.Redirect(w, r, "/projects?msg="+url.QueryEscape("项目已创建"), http.StatusSeeOther)
}

// handleProjectEdit 展示编辑项目表单，仅管理员可用。
func (s *Server) handleProjectEdit(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	project, err := s.store.GetProject(r.PathValue("id"))
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
		return
	}
	form := map[string]string{
		"name":        project.Name,
		"description": project.Description,
		"group":       project.Group,
	}
	s.renderProjectForm(w, r, sess, user, project, true, form, project.AllowedUsers, "", http.StatusOK)
}

// handleProjectUpdate 保存项目信息修改，仅管理员可用。
func (s *Server) handleProjectUpdate(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	projectID := r.PathValue("id")
	project, err := s.store.GetProject(projectID)
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
		return
	}
	form, allowedUsers := projectFormFromRequest(r)
	if err := s.store.UpdateProjectWithAccessAndGroup(projectID, form["name"], form["description"], form["group"], allowedUsers); err != nil {
		s.renderProjectForm(w, r, sess, user, project, true, form, allowedUsers, friendlyProjectError(err), http.StatusUnprocessableEntity)
		return
	}
	log.Printf("管理员 %s 修改了项目信息：%s（授权 %d 名成员）", user.Username, sanitizeLogField(form["name"]), len(allowedUsers))
	http.Redirect(w, r, "/projects?msg="+url.QueryEscape("项目信息已保存"), http.StatusSeeOther)
}

// handleProjectClone 克隆指定项目及其服务器配置，仅管理员可用。
func (s *Server) handleProjectClone(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	projectID := r.PathValue("id")
	cloned, err := s.store.CloneProject(projectID)
	if err != nil {
		if errors.Is(err, config.ErrProjectNotFound) {
			s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
			return
		}
		log.Printf("克隆项目失败：%v", err)
		s.renderError(w, r, http.StatusInternalServerError, "克隆失败", "克隆项目时发生错误，请稍后重试。")
		return
	}
	log.Printf("管理员 %s 克隆了项目：%s（新项目 %s，含 %d 台服务器）", user.Username, sanitizeLogField(projectID), sanitizeLogField(cloned.ID), len(cloned.Servers))
	http.Redirect(w, r, "/projects?msg="+url.QueryEscape("已克隆项目："+cloned.Name), http.StatusSeeOther)
}

// handleProjectGroupRename 将项目列表中某个分组下的全部项目重命名为新的分组名称，仅管理员可用。
func (s *Server) handleProjectGroupRename(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	oldGroup := strings.TrimSpace(r.PostFormValue("old_group"))
	newGroup := strings.TrimSpace(r.PostFormValue("new_group"))
	updated, err := s.store.RenameProjectGroup(oldGroup, newGroup)
	if err != nil {
		switch {
		case errors.Is(err, config.ErrProjectGroupNotFound):
			s.renderError(w, r, http.StatusNotFound, "分组不存在", "该分组不存在或没有项目。")
		default:
			s.renderError(w, r, http.StatusUnprocessableEntity, "重命名失败", err.Error())
		}
		return
	}
	log.Printf("管理员 %s 将项目分组 %s 重命名为 %s（%d 个项目）", user.Username, sanitizeLogField(oldGroup), sanitizeLogField(newGroup), updated)
	message := "已重命名分组：“" + oldGroup + "” → “" + newGroup + "”"
	if newGroup == "" {
		message = "已将分组“" + oldGroup + "”移入未分组"
	}
	http.Redirect(w, r, "/projects?msg="+url.QueryEscape(message), http.StatusSeeOther)
}

// handleProjectDelete 删除项目及其服务器配置，仅管理员可用。
func (s *Server) handleProjectDelete(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	projectID := r.PathValue("id")
	project, err := s.store.GetProject(projectID)
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
		return
	}
	if err := s.store.DeleteProject(projectID); err != nil {
		if errors.Is(err, config.ErrProjectNotFound) {
			s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
			return
		}
		log.Printf("删除项目失败：%v", err)
		s.renderError(w, r, http.StatusInternalServerError, "删除失败", "删除项目时发生错误，请稍后重试。")
		return
	}
	log.Printf("管理员 %s 删除了项目：%s（含 %d 台服务器）", user.Username, sanitizeLogField(project.Name), len(project.Servers))
	http.Redirect(w, r, "/projects?msg="+url.QueryEscape("项目已删除"), http.StatusSeeOther)
}

// renderProjectForm 渲染项目新增或编辑表单。
func (s *Server) renderProjectForm(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User, project *config.Project, isEdit bool, form map[string]string, allowedUserIDs []string, errorMessage string, status int) {
	data := s.newPageData(r, sess, user)
	data.Title = "新增项目"
	if isEdit {
		data.Title = "编辑项目"
	}
	data.Active = "projects"
	data.Project = project
	data.IsEdit = isEdit
	data.Form = form
	data.ProjectGroupSuggestions = projectGroupSuggestions(s.store.ListProjects())
	data.Users = s.memberUsers()
	data.AllowedUsers = make(map[string]bool, len(allowedUserIDs))
	for _, id := range allowedUserIDs {
		data.AllowedUsers[id] = true
	}
	data.Error = errorMessage
	s.renderPage(w, "project_form", "layout", data, status)
}

// memberUsers 返回全部普通成员，用于项目访问授权选择。
func (s *Server) memberUsers() []*config.User {
	users := s.store.ListUsers()
	members := make([]*config.User, 0, len(users))
	for _, user := range users {
		if user.Role == config.RoleMember {
			members = append(members, user)
		}
	}
	return members
}

// projectFormFromRequest 读取项目表单字段，包括多选的允许访问用户 ID。
func projectFormFromRequest(r *http.Request) (map[string]string, []string) {
	form := map[string]string{
		"name":        strings.TrimSpace(r.PostFormValue("name")),
		"description": strings.TrimSpace(r.PostFormValue("description")),
		"group":       strings.TrimSpace(r.PostFormValue("group")),
	}
	allowed := make([]string, 0, len(r.PostForm["allowed_users"]))
	seen := make(map[string]struct{}, len(r.PostForm["allowed_users"]))
	for _, raw := range r.PostForm["allowed_users"] {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		allowed = append(allowed, id)
	}
	return form, allowed
}

// friendlyProjectError 将项目相关错误转换为适合展示的中文提示。
func friendlyProjectError(err error) string {
	switch {
	case errors.Is(err, config.ErrProjectNameExists):
		return "项目名称已存在，请更换一个名称。"
	case errors.Is(err, config.ErrProjectNotFound):
		return "该项目不存在或已被删除。"
	default:
		return err.Error()
	}
}
