package web

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
)

// handleLoginPage 展示登录页面。
func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if !s.store.Initialized() {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if sess, user := s.authenticate(w, r); sess != nil && user != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	data := pageData{
		Title: "登录",
		CSRF:  s.guestCSRF(w, r),
		Flash: truncate(strings.TrimSpace(r.URL.Query().Get("msg")), 200),
		Form:  map[string]string{"username": ""},
	}
	s.renderPage(w, "login", "auth_layout", data, http.StatusOK)
}

// handleLoginPost 处理登录表单。
func (s *Server) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	if !s.store.Initialized() {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if !s.parsePostForm(w, r) {
		s.renderError(w, r, http.StatusBadRequest, "请求无效", "表单数据无法解析，请返回重试。")
		return
	}
	if !s.verifyGuestCSRF(r) {
		s.renderError(w, r, http.StatusForbidden, "请求已失效", "表单校验失败，请刷新页面后重试。")
		return
	}

	username := strings.TrimSpace(r.PostFormValue("username"))
	password := r.PostFormValue("password")
	if username == "" || password == "" {
		s.renderLoginError(w, r, username, "请输入用户名和密码。", http.StatusUnauthorized)
		return
	}

	ip := s.clientIP(r)
	if ok, wait := s.loginLimiter.Allow(ip, username); !ok {
		w.Header().Set("Retry-After", retryAfterSeconds(wait))
		log.Printf("来源 %s 登录用户 %s 被限流，剩余锁定 %s", ip, sanitizeLogField(truncate(username, 32)), formatRetryDuration(wait))
		s.renderLoginError(w, r, username, fmt.Sprintf("登录失败次数过多，请于 %s 后重试。", formatRetryDuration(wait)), http.StatusTooManyRequests)
		return
	}

	user, err := s.store.Authenticate(username, password)
	if err != nil {
		if !errors.Is(err, config.ErrInvalidCredentials) && !errors.Is(err, config.ErrNotInitialized) {
			log.Printf("登录校验异常：%v", err)
		}
		if locked, wait := s.loginLimiter.RecordFailure(ip, username); locked {
			w.Header().Set("Retry-After", retryAfterSeconds(wait))
			log.Printf("来源 %s 登录用户 %s 失败次数过多，已触发锁定 %s", ip, sanitizeLogField(truncate(username, 32)), formatRetryDuration(wait))
			s.renderLoginError(w, r, username, fmt.Sprintf("登录失败次数过多，请于 %s 后重试。", formatRetryDuration(wait)), http.StatusTooManyRequests)
			return
		}
		log.Printf("来源 %s 登录用户 %s 失败：用户名或密码错误", ip, sanitizeLogField(truncate(username, 32)))
		s.renderLoginError(w, r, username, "用户名或密码错误。", http.StatusUnauthorized)
		return
	}

	s.loginLimiter.RecordSuccess(ip, username)

	// 清理浏览器中可能残留的旧会话。
	if oldCookie, err := r.Cookie(sessionCookieName); err == nil && oldCookie.Value != "" {
		s.sessions.Destroy(oldCookie.Value)
	}
	if err := s.startSession(w, r, user.ID); err != nil {
		log.Printf("创建登录会话失败：%v", err)
		s.renderLoginError(w, r, username, "登录失败，请稍后重试。", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// renderLoginError 重新渲染登录页面并显示错误。
func (s *Server) renderLoginError(w http.ResponseWriter, r *http.Request, username, message string, status int) {
	data := pageData{
		Title: "登录",
		CSRF:  s.guestCSRF(w, r),
		Error: message,
		Form:  map[string]string{"username": username},
	}
	s.renderPage(w, "login", "auth_layout", data, status)
}

// handleLogout 退出登录。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, sess *auth.Session, _ *config.User) {
	s.sessions.Destroy(sess.ID)
	s.clearSessionCookie(w, r)
	http.Redirect(w, r, "/login?msg="+url.QueryEscape("已退出登录"), http.StatusSeeOther)
}

// handleSetupPage 展示首次初始化页面。
func (s *Server) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	if s.store.Initialized() {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	data := pageData{
		Title: "初始化项目",
		CSRF:  s.guestCSRF(w, r),
		Form:  map[string]string{"project_name": "", "description": "", "username": "admin"},
	}
	s.renderPage(w, "setup", "auth_layout", data, http.StatusOK)
}

// handleSetupPost 处理首次初始化表单。
func (s *Server) handleSetupPost(w http.ResponseWriter, r *http.Request) {
	if s.store.Initialized() {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		maxBody := int64(serverCSVMaxBytes + projectImportMultipartOverhead)
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		if err := r.ParseMultipartForm(maxBody); err != nil {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				s.renderSetupError(w, r, map[string]string{}, http.StatusRequestEntityTooLarge, fmt.Sprintf("上传的服务器清单超过 %d MiB 的大小限制。", serverCSVMaxBytes>>20))
				return
			}
			s.renderSetupError(w, r, map[string]string{}, http.StatusBadRequest, "表单数据无法解析，请返回重试。")
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
	} else if !s.parsePostForm(w, r) {
		s.renderError(w, r, http.StatusBadRequest, "请求无效", "表单数据无法解析，请返回重试。")
		return
	}
	if !s.verifyGuestCSRF(r) {
		s.renderError(w, r, http.StatusForbidden, "请求已失效", "表单校验失败，请刷新页面后重试。")
		return
	}

	projectMode := strings.TrimSpace(r.PostFormValue("project_mode"))
	if projectMode == "" {
		projectMode = "manual"
	}
	if projectMode != "manual" && projectMode != "import" {
		s.renderSetupError(w, r, map[string]string{"project_mode": projectMode}, http.StatusBadRequest, "首个项目来源无效，请重新选择。")
		return
	}
	projectName := strings.TrimSpace(r.PostFormValue("project_name"))
	description := strings.TrimSpace(r.PostFormValue("description"))
	if projectMode == "import" {
		projectName = ""
		description = ""
	}
	username := strings.TrimSpace(r.PostFormValue("username"))
	password := r.PostFormValue("password")
	passwordConfirm := r.PostFormValue("password_confirm")

	form := map[string]string{
		"project_name": projectName,
		"description":  description,
		"username":     username,
		"project_mode": projectMode,
	}
	// 必须提供启动日志中打印的一次性初始化令牌，避免服务暴露后他人抢先初始化。
	ip := s.clientIP(r)
	if ok, wait := s.setupLimiter.Allow(ip, "setup"); !ok {
		w.Header().Set("Retry-After", retryAfterSeconds(wait))
		s.renderSetupError(w, r, form, http.StatusTooManyRequests, fmt.Sprintf("初始化令牌校验失败次数过多，请于 %s 后重试。", formatRetryDuration(wait)))
		return
	}
	if !verifyToken(r.PostFormValue("setup_token"), s.setupToken) {
		if locked, wait := s.setupLimiter.RecordFailure(ip, "setup"); locked {
			w.Header().Set("Retry-After", retryAfterSeconds(wait))
			log.Printf("来源 %s 初始化令牌校验失败次数过多，已触发锁定 %s", ip, formatRetryDuration(wait))
			s.renderSetupError(w, r, form, http.StatusTooManyRequests, fmt.Sprintf("初始化令牌校验失败次数过多，请于 %s 后重试。", formatRetryDuration(wait)))
			return
		}
		log.Printf("来源 %s 提交了无效的初始化令牌", ip)
		s.renderSetupError(w, r, form, http.StatusForbidden, "初始化令牌无效，请查看服务启动日志中打印的初始化令牌后重试。")
		return
	}
	s.setupLimiter.RecordSuccess(ip, "setup")
	if password != passwordConfirm {
		s.renderSetupError(w, r, form, http.StatusBadRequest, "两次输入的密码不一致。")
		return
	}

	if projectMode == "import" {
		file, header, err := r.FormFile("file")
		if err != nil {
			s.renderSetupError(w, r, form, http.StatusUnprocessableEntity, "请选择有效的 CSV 服务器清单文件。")
			return
		}
		defer file.Close()
		maxMB := serverCSVMaxBytes >> 20
		if header.Size > serverCSVMaxBytes {
			s.renderSetupError(w, r, form, http.StatusRequestEntityTooLarge, fmt.Sprintf("服务器清单超过 %d MiB 的大小限制。", maxMB))
			return
		}
		data, err := io.ReadAll(io.LimitReader(file, serverCSVMaxBytes+1))
		if err != nil {
			log.Printf("读取初始化服务器清单失败：%v", err)
			s.renderSetupError(w, r, form, http.StatusBadRequest, "读取服务器清单失败，请重新选择文件。")
			return
		}
		if len(data) == 0 {
			s.renderSetupError(w, r, form, http.StatusUnprocessableEntity, "上传的服务器清单为空，请重新选择文件。")
			return
		}
		if len(data) > serverCSVMaxBytes {
			s.renderSetupError(w, r, form, http.StatusRequestEntityTooLarge, fmt.Sprintf("服务器清单超过 %d MiB 的大小限制。", maxMB))
			return
		}
		parsed, err := config.ParseExternalServerCSV(data)
		if err != nil {
			s.renderSetupError(w, r, form, http.StatusUnprocessableEntity, "导入失败："+err.Error())
			return
		}
		created, err := s.store.InitializeWithImportedProject(parsed.Servers, username, password)
		if err != nil {
			if errors.Is(err, config.ErrAlreadyInitialized) {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			s.renderSetupError(w, r, form, http.StatusBadRequest, err.Error())
			return
		}
		accountCount := 0
		for _, server := range created.Servers {
			accountCount += len(server.Accounts)
		}
		log.Printf("系统初始化完成，首个项目由服务器清单导入：%s（%d 台服务器，%d 个账号，忽略 %d 行重复内容），管理员：%s",
			sanitizeLogField(created.Name), len(created.Servers), accountCount, parsed.DuplicateRows, username)
		message := fmt.Sprintf("初始化完成，项目“%s”已创建（%d 台服务器、%d 个账号）", created.Name, len(created.Servers), accountCount)
		if parsed.DuplicateRows > 0 {
			message += fmt.Sprintf("，已忽略 %d 行重复内容", parsed.DuplicateRows)
		}
		if parsed.DefaultPasswordAccounts > 0 {
			message += fmt.Sprintf("，其中 %d 个账号使用默认密码 %s", parsed.DefaultPasswordAccounts, config.ExternalServerImportPassword)
		}
		message += "，请使用管理员账号登录"
		http.Redirect(w, r, "/login?msg="+url.QueryEscape(message), http.StatusSeeOther)
		return
	}
	if err := s.store.Initialize(projectName, description, username, password); err != nil {
		if errors.Is(err, config.ErrAlreadyInitialized) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		s.renderSetupError(w, r, form, http.StatusBadRequest, err.Error())
		return
	}
	log.Printf("系统初始化完成，首个项目：%s，管理员：%s", sanitizeLogField(projectName), username)
	http.Redirect(w, r, "/login?msg="+url.QueryEscape("初始化完成，请使用管理员账号登录"), http.StatusSeeOther)
}

// renderSetupError 重新渲染初始化页面并显示错误。
func (s *Server) renderSetupError(w http.ResponseWriter, r *http.Request, form map[string]string, status int, message string) {
	data := pageData{
		Title: "初始化项目",
		CSRF:  s.guestCSRF(w, r),
		Error: message,
		Form:  form,
	}
	s.renderPage(w, "setup", "auth_layout", data, status)
}
