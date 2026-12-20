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
		renderError("请选择 CSV 文件。", http.StatusUnprocessableEntity)
		return
	}
	defer file.Close()
	maxMB := serverCSVMaxBytes >> 20
	if header.Size > serverCSVMaxBytes {
		renderError(fmt.Sprintf("CSV 文件不能超过 %d MiB。", maxMB), http.StatusRequestEntityTooLarge)
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, serverCSVMaxBytes+1))
	if err != nil {
		log.Printf("读取上传的服务器清单失败：%v", err)
		renderError("读取 CSV 文件失败，请重试。", http.StatusBadRequest)
		return
	}
	if len(data) == 0 {
		renderError("CSV 文件为空。", http.StatusUnprocessableEntity)
		return
	}
	if len(data) > serverCSVMaxBytes {
		renderError(fmt.Sprintf("CSV 文件不能超过 %d MiB。", maxMB), http.StatusRequestEntityTooLarge)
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
	accountCount := lenImportedAccounts(created)
	log.Printf("管理员 %s 通过服务器清单导入了项目：%s（%d 台服务器，%d 个账号，忽略 %d 行重复内容）",
		user.Username, sanitizeLogField(created.Name), len(created.Servers), accountCount, parsed.DuplicateRows)
	message := fmt.Sprintf("项目“%s”已导入：%s。默认仅管理员可访问。", created.Name, externalImportSummary(created, parsed))
	http.Redirect(w, r, "/projects/"+url.PathEscape(created.ID)+"?msg="+url.QueryEscape(message), http.StatusSeeOther)
}

// lenImportedAccounts 统计项目下全部服务器的登录账号数量。
func lenImportedAccounts(project *config.Project) int {
	count := 0
	for _, server := range project.Servers {
		count += len(server.Accounts)
	}
	return count
}

// externalImportSummary 生成简洁的导入结果说明，按需补充重复行与默认密码数量。
func externalImportSummary(project *config.Project, parsed *config.ExternalCSVImport) string {
	summary := fmt.Sprintf("%d 台服务器、%d 个账号", len(project.Servers), lenImportedAccounts(project))
	if parsed.DuplicateRows > 0 {
		summary += fmt.Sprintf("；忽略 %d 行重复内容", parsed.DuplicateRows)
	}
	if parsed.DefaultPasswordAccounts > 0 {
		summary += fmt.Sprintf("；%d 个账号使用默认密码 %s", parsed.DefaultPasswordAccounts, config.ExternalServerImportPassword)
	}
	return summary
}
