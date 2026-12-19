package web

import (
	"log"
	"net/http"
	"net/url"

	"server-manager/internal/auth"
	"server-manager/internal/config"
)

// handleAccountPasswordPage 展示当前登录用户的修改密码页面。
func (s *Server) handleAccountPasswordPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	s.renderAccountPassword(w, r, sess, user, "", http.StatusOK)
}

// handleAccountPasswordUpdate 校验当前密码后修改当前登录用户的密码。
func (s *Server) handleAccountPasswordUpdate(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	currentPassword := r.PostFormValue("current_password")
	newPassword := r.PostFormValue("password")
	confirm := r.PostFormValue("password_confirm")

	if currentPassword == "" {
		s.renderAccountPassword(w, r, sess, user, "请输入当前密码。", http.StatusUnprocessableEntity)
		return
	}
	if _, err := s.store.Authenticate(user.Username, currentPassword); err != nil {
		s.renderAccountPassword(w, r, sess, user, "当前密码不正确。", http.StatusUnprocessableEntity)
		return
	}
	if newPassword != confirm {
		s.renderAccountPassword(w, r, sess, user, "两次输入的新密码不一致。", http.StatusUnprocessableEntity)
		return
	}
	if err := s.store.ResetPassword(user.ID, newPassword); err != nil {
		s.renderAccountPassword(w, r, sess, user, friendlyUserError(err), http.StatusUnprocessableEntity)
		return
	}
	// 修改密码后让该账号在其他设备上的登录会话失效，保留当前会话。
	s.sessions.DestroyByUserExcept(user.ID, sess.ID)
	log.Printf("用户 %s 修改了自己的密码", user.Username)
	http.Redirect(w, r, "/account/password?msg="+url.QueryEscape("密码已修改"), http.StatusSeeOther)
}

// renderAccountPassword 渲染修改密码页面。
func (s *Server) renderAccountPassword(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User, errorMessage string, status int) {
	data := s.newPageData(r, sess, user)
	data.Title = "修改密码"
	data.Error = errorMessage
	s.renderPage(w, "account_password", "layout", data, status)
}
