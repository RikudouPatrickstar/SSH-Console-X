package web

import (
	"fmt"
	"log"
	"net/http"
	"net/url"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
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
	ip := s.clientIP(r)
	limiter := s.currentLoginLimiter()
	if ok, wait := limiter.Allow(ip, user.Username); !ok {
		w.Header().Set("Retry-After", retryAfterSeconds(wait))
		log.Printf("来源 %s 用户 %s 修改密码被限流，剩余锁定 %s", ip, sanitizeLogField(truncate(user.Username, 32)), formatRetryDuration(wait))
		s.renderAccountPassword(w, r, sess, user, fmt.Sprintf("密码校验失败次数过多，请于 %s 后重试。", formatRetryDuration(wait)), http.StatusTooManyRequests)
		return
	}
	if _, err := s.store.Authenticate(user.Username, currentPassword); err != nil {
		if locked, wait := limiter.RecordFailure(ip, user.Username); locked {
			w.Header().Set("Retry-After", retryAfterSeconds(wait))
			log.Printf("来源 %s 用户 %s 修改密码校验失败过多，已触发锁定 %s", ip, sanitizeLogField(truncate(user.Username, 32)), formatRetryDuration(wait))
			s.renderAccountPassword(w, r, sess, user, fmt.Sprintf("密码校验失败次数过多，请于 %s 后重试。", formatRetryDuration(wait)), http.StatusTooManyRequests)
			return
		}
		log.Printf("来源 %s 用户 %s 修改密码失败：当前密码不正确", ip, sanitizeLogField(truncate(user.Username, 32)))
		s.renderAccountPassword(w, r, sess, user, "当前密码不正确。", http.StatusUnprocessableEntity)
		return
	}
	limiter.RecordSuccess(ip, user.Username)
	if newPassword != confirm {
		s.renderAccountPassword(w, r, sess, user, "两次输入的新密码不一致。", http.StatusUnprocessableEntity)
		return
	}
	if err := s.store.ResetPassword(user.ID, newPassword); err != nil {
		s.renderAccountPassword(w, r, sess, user, friendlyUserError(err), http.StatusUnprocessableEntity)
		return
	}
	// 修改密码后让该账号全部登录会话失效并关闭对应终端，当前会话也需重新登录。
	s.sessions.RevokeByUser(user.ID)
	s.clearSessionCookie(w, r)
	log.Printf("用户 %s 修改了自己的密码", user.Username)
	http.Redirect(w, r, "/login?msg="+url.QueryEscape("密码已修改，请重新登录"), http.StatusSeeOther)
}

// renderAccountPassword 渲染修改密码页面。
func (s *Server) renderAccountPassword(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User, errorMessage string, status int) {
	data := s.newPageData(r, sess, user)
	data.Title = "修改密码"
	data.Error = errorMessage
	s.renderPage(w, "account_password", "layout", data, status)
}
