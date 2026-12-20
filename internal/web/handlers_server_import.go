package web

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
)

// serverCSVMaxBytes 是外部服务器清单 CSV 的最大文件大小。
const serverCSVMaxBytes = 5 << 20

// handleProjectImport 根据导入类型分发项目迁移包与外部服务器清单导入，仅管理员可用。
func (s *Server) handleProjectImport(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	if r.URL.Query().Get("import_type") == "servers" {
		s.handleExternalServerCSVImport(w, r, sess, user)
		return
	}
	s.handleEncryptedProjectImport(w, r, sess, user)
}

// handleExternalServerCSVImport 校验服务器清单并直接创建一个新的外部导入项目。
// 只有全部内容通过校验后才写入；错误消息仅包含行号与原因，不包含密码内容。
func (s *Server) handleExternalServerCSVImport(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	renderError := func(message string, status int) {
		s.renderProjectsPageWithError(w, r, sess, user, s.store.ListProjectsForUser(user), message, status)
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		renderError("请选择有效的 CSV 服务器清单文件。", http.StatusUnprocessableEntity)
		return
	}
	defer file.Close()
	maxMB := serverCSVMaxBytes >> 20
	if header.Size > serverCSVMaxBytes {
		renderError(fmt.Sprintf("服务器清单超过 %d MiB 的大小限制。", maxMB), http.StatusRequestEntityTooLarge)
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, serverCSVMaxBytes+1))
	if err != nil {
		log.Printf("读取上传的服务器清单失败：%v", err)
		renderError("读取服务器清单失败，请重试。", http.StatusBadRequest)
		return
	}
	if len(data) == 0 {
		renderError("上传的服务器清单为空，请重新选择文件。", http.StatusUnprocessableEntity)
		return
	}
	if len(data) > serverCSVMaxBytes {
		renderError(fmt.Sprintf("服务器清单超过 %d MiB 的大小限制。", maxMB), http.StatusRequestEntityTooLarge)
		return
	}
	parsed, err := config.ParseExternalServerCSV(data)
	if err != nil {
		renderError("导入失败："+err.Error(), http.StatusUnprocessableEntity)
		return
	}
	created, err := s.store.ImportExternalProject(parsed.Servers)
	if err != nil {
		renderError("导入失败："+err.Error(), http.StatusUnprocessableEntity)
		return
	}
	accountCount := 0
	for _, server := range created.Servers {
		accountCount += len(server.Accounts)
	}
	log.Printf("管理员 %s 通过服务器清单导入了项目：%s（%d 台服务器，%d 个账号，忽略 %d 行重复内容）",
		user.Username, sanitizeLogField(created.Name), len(created.Servers), accountCount, parsed.DuplicateRows)
	message := fmt.Sprintf("项目“%s”已导入（%d 台服务器、%d 个账号）", created.Name, len(created.Servers), accountCount)
	if parsed.DuplicateRows > 0 {
		message += fmt.Sprintf("，已忽略 %d 行重复内容", parsed.DuplicateRows)
	}
	if parsed.DefaultPasswordAccounts > 0 {
		message += fmt.Sprintf("，其中 %d 个账号使用默认密码 %s", parsed.DefaultPasswordAccounts, config.ExternalServerImportPassword)
	}
	message += "。默认仅管理员可访问，请按需在项目编辑页配置成员授权。"
	http.Redirect(w, r, "/projects/"+url.PathEscape(created.ID)+"?msg="+url.QueryEscape(message), http.StatusSeeOther)
}
