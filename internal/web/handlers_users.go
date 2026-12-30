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

// defaultPasswordSuffix 是未填写初始密码或重置密码时追加到用户名后的固定后缀。
const defaultPasswordSuffix = "6636"

// maxPasswordBytes 与 config 包中的 bcrypt 密码字节上限保持一致。
const maxPasswordBytes = 72

// defaultPasswordFor 根据用户名生成默认密码（用户名 + 固定后缀）。
// 若结果超过 bcrypt 支持的 72 字节，返回中文提示要求手动输入密码。
func defaultPasswordFor(username string) (string, error) {
	password := username + defaultPasswordSuffix
	if len(password) > maxPasswordBytes {
		return "", errors.New("用户名过长，默认密码超过 72 字节，请手动输入密码。")
	}
	return password, nil
}

// handleUsersPage 展示项目成员列表与新增用户表单。
func (s *Server) handleUsersPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	form := map[string]string{"username": "", "role": string(config.RoleMember)}
	s.renderUsersPage(w, r, sess, user, form, "", http.StatusOK)
}

// handleUserCreate 新增项目成员。
func (s *Server) handleUserCreate(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	username := strings.TrimSpace(r.PostFormValue("username"))
	role := config.Role(strings.TrimSpace(r.PostFormValue("role")))
	if role == "" {
		role = config.RoleMember
	}
	form := map[string]string{"username": username, "role": string(role)}
	if !role.Valid() {
		s.renderUsersPage(w, r, sess, user, form, "用户角色不合法。", http.StatusUnprocessableEntity)
		return
	}
	password := r.PostFormValue("password")
	if password == "" {
		generated, err := defaultPasswordFor(username)
		if err != nil {
			s.renderUsersPage(w, r, sess, user, form, friendlyUserError(err), http.StatusUnprocessableEntity)
			return
		}
		password = generated
	}
	created, err := s.store.AddUser(username, password, role)
	if err != nil {
		s.renderUsersPage(w, r, sess, user, form, friendlyUserError(err), http.StatusUnprocessableEntity)
		return
	}
	log.Printf("用户 %s 添加了成员：%s（%s）", user.Username, created.Username, created.Role.Label())
	http.Redirect(w, r, "/users?msg="+url.QueryEscape("成员已添加"), http.StatusSeeOther)
}

// handleUserPage 展示单个用户的管理页面。
func (s *Server) handleUserPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	target := s.store.UserByID(r.PathValue("id"))
	if target == nil {
		s.renderError(w, r, http.StatusNotFound, "用户不存在", "该用户不存在或已被删除。")
		return
	}
	s.renderUserPage(w, r, sess, user, target, "", http.StatusOK)
}

// handleUserResetPassword 由管理员重置指定用户的密码。
func (s *Server) handleUserResetPassword(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	target := s.store.UserByID(r.PathValue("id"))
	if target == nil {
		s.renderError(w, r, http.StatusNotFound, "用户不存在", "该用户不存在或已被删除。")
		return
	}
	password := r.PostFormValue("password")
	confirm := r.PostFormValue("password_confirm")
	if password == "" && confirm == "" {
		generated, err := defaultPasswordFor(target.Username)
		if err != nil {
			s.renderUserPage(w, r, sess, user, target, friendlyUserError(err), http.StatusUnprocessableEntity)
			return
		}
		password = generated
	} else if password != confirm {
		s.renderUserPage(w, r, sess, user, target, "两次输入的密码不一致。", http.StatusUnprocessableEntity)
		return
	}
	if err := s.store.ResetPassword(target.ID, password); err != nil {
		s.renderUserPage(w, r, sess, user, target, friendlyUserError(err), http.StatusUnprocessableEntity)
		return
	}
	// 重置密码后强制该用户全部会话下线并关闭对应终端；重置自己时同样需要重新登录。
	s.sessions.RevokeByUser(target.ID)
	log.Printf("管理员 %s 重置了用户 %s 的密码", user.Username, target.Username)
	if target.ID == user.ID {
		s.clearSessionCookie(w, r)
		http.Redirect(w, r, "/login?msg="+url.QueryEscape("密码已修改，请重新登录"), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/users/"+url.PathEscape(target.ID)+"?msg="+url.QueryEscape("密码已重置"), http.StatusSeeOther)
}

// handleUserRole 修改用户角色。
func (s *Server) handleUserRole(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	target := s.store.UserByID(r.PathValue("id"))
	if target == nil {
		s.renderError(w, r, http.StatusNotFound, "用户不存在", "该用户不存在或已被删除。")
		return
	}
	if target.ID == user.ID {
		s.renderUserPage(w, r, sess, user, target, "不能修改自己的角色，请让其他管理员操作。", http.StatusUnprocessableEntity)
		return
	}
	role := config.Role(strings.TrimSpace(r.PostFormValue("role")))
	if err := s.store.SetUserRole(target.ID, role); err != nil {
		s.renderUserPage(w, r, sess, user, target, friendlyUserError(err), http.StatusUnprocessableEntity)
		return
	}
	log.Printf("管理员 %s 将用户 %s 的角色修改为 %s", user.Username, target.Username, role.Label())
	http.Redirect(w, r, "/users/"+url.PathEscape(target.ID)+"?msg="+url.QueryEscape("角色已更新"), http.StatusSeeOther)
}

// handleUserDelete 删除用户。
func (s *Server) handleUserDelete(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	target := s.store.UserByID(r.PathValue("id"))
	if target == nil {
		s.renderError(w, r, http.StatusNotFound, "用户不存在", "该用户不存在或已被删除。")
		return
	}
	if target.ID == user.ID {
		s.renderUserPage(w, r, sess, user, target, "不能删除当前登录的账号。", http.StatusUnprocessableEntity)
		return
	}
	if err := s.store.DeleteUser(target.ID); err != nil {
		s.renderUserPage(w, r, sess, user, target, friendlyUserError(err), http.StatusUnprocessableEntity)
		return
	}
	s.sessions.RevokeByUser(target.ID)
	log.Printf("管理员 %s 删除了成员 %s", user.Username, target.Username)
	http.Redirect(w, r, "/users?msg="+url.QueryEscape("成员已删除"), http.StatusSeeOther)
}

// renderUsersPage 渲染成员管理页面。
func (s *Server) renderUsersPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User, form map[string]string, errorMessage string, status int) {
	data := s.newPageData(r, sess, user)
	data.Title = "用户管理"
	data.Active = "users"
	data.Users = s.store.ListUsers()
	data.Form = form
	data.Error = errorMessage
	s.renderPage(w, "users", "layout", data, status)
}

// renderUserPage 渲染单个用户的管理页面。
func (s *Server) renderUserPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, user, target *config.User, errorMessage string, status int) {
	data := s.newPageData(r, sess, user)
	data.Title = "用户管理"
	data.Active = "users"
	data.Target = target
	data.IsSelf = target.ID == user.ID
	data.Error = errorMessage
	s.renderPage(w, "user_detail", "layout", data, status)
}

// friendlyUserError 将用户相关错误转换为适合展示的中文提示。
func friendlyUserError(err error) string {
	switch {
	case errors.Is(err, config.ErrUsernameExists):
		return "该用户名已存在，请更换一个用户名。"
	case errors.Is(err, config.ErrLastAdmin):
		return "系统中至少需要保留一名管理员。"
	default:
		return err.Error()
	}
}
