package web

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"

	"server-manager/internal/auth"
	"server-manager/internal/config"
)

// handleRoot 跳转到项目列表或按创建时间排序的首个项目。
func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request, _ *auth.Session, _ *config.User) {
	projects := s.store.ListProjects()
	if len(projects) == 0 {
		http.Redirect(w, r, "/projects", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/projects/"+url.PathEscape(projects[0].ID), http.StatusSeeOther)
}

// handleProjectsPage 展示全部项目列表。
func (s *Server) handleProjectsPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	data := s.newPageData(r, sess, user)
	data.Title = "项目管理"
	data.Active = "projects"
	data.Projects = s.store.ListProjects()
	s.renderPage(w, "projects", "layout", data, http.StatusOK)
}

// handleProjectNew 展示新增项目表单，仅管理员可用。
func (s *Server) handleProjectNew(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	form := map[string]string{"name": "", "description": ""}
	s.renderProjectForm(w, r, sess, user, nil, false, form, "", http.StatusOK)
}

// handleProjectCreate 保存新增项目，仅管理员可用。
func (s *Server) handleProjectCreate(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	form := projectFormFromRequest(r)
	created, err := s.store.AddProject(form["name"], form["description"])
	if err != nil {
		s.renderProjectForm(w, r, sess, user, nil, false, form, friendlyProjectError(err), http.StatusUnprocessableEntity)
		return
	}
	log.Printf("管理员 %s 创建了项目：%s", user.Username, created.Name)
	http.Redirect(w, r, "/projects/"+url.PathEscape(created.ID)+"?msg="+url.QueryEscape("项目已创建"), http.StatusSeeOther)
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
	}
	s.renderProjectForm(w, r, sess, user, project, true, form, "", http.StatusOK)
}

// handleProjectUpdate 保存项目信息修改，仅管理员可用。
func (s *Server) handleProjectUpdate(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	projectID := r.PathValue("id")
	project, err := s.store.GetProject(projectID)
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
		return
	}
	form := projectFormFromRequest(r)
	if err := s.store.UpdateProject(projectID, form["name"], form["description"]); err != nil {
		s.renderProjectForm(w, r, sess, user, project, true, form, friendlyProjectError(err), http.StatusUnprocessableEntity)
		return
	}
	log.Printf("管理员 %s 修改了项目信息：%s", user.Username, form["name"])
	http.Redirect(w, r, "/projects/"+url.PathEscape(projectID)+"?msg="+url.QueryEscape("项目信息已保存"), http.StatusSeeOther)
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
	log.Printf("管理员 %s 删除了项目：%s（含 %d 台服务器）", user.Username, project.Name, len(project.Servers))
	http.Redirect(w, r, "/projects?msg="+url.QueryEscape("项目已删除"), http.StatusSeeOther)
}

// renderProjectForm 渲染项目新增或编辑表单。
func (s *Server) renderProjectForm(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User, project *config.Project, isEdit bool, form map[string]string, errorMessage string, status int) {
	data := s.newPageData(r, sess, user)
	data.Title = "新增项目"
	if isEdit {
		data.Title = "编辑项目"
	}
	data.Active = "projects"
	data.Project = project
	data.IsEdit = isEdit
	data.Form = form
	data.Error = errorMessage
	s.renderPage(w, "project_form", "layout", data, status)
}

// projectFormFromRequest 读取项目表单字段。
func projectFormFromRequest(r *http.Request) map[string]string {
	return map[string]string{
		"name":        strings.TrimSpace(r.PostFormValue("name")),
		"description": strings.TrimSpace(r.PostFormValue("description")),
	}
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
