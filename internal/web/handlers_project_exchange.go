package web

import (
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
	"ssh-console-x/internal/projectexchange"
)

// projectImportMultipartOverhead 为 multipart 表单字段与边界预留额外空间。
const projectImportMultipartOverhead = 1 << 20

// projectImportMaxMemoryBytes 限制 multipart 解析时驻留内存的最大字节数，超出部分自动暂存到临时文件。
const projectImportMaxMemoryBytes = 16 << 20

// projectExchangeLimitMB 返回当前配置允许的项目迁移包最大大小（MiB）。
func (s *Server) projectExchangeLimitMB() int {
	mb := s.store.ProjectExchangeConfig().MaxPackageMB
	if mb <= 0 {
		mb = config.DefaultProjectExchangeMaxPackageMB
	}
	return mb
}

// projectExchangeLimit 返回项目迁移包大小限制的 MiB 数值与字节数。
func (s *Server) projectExchangeLimit() (int, int64) {
	mb := s.projectExchangeLimitMB()
	return mb, int64(mb) * 1024 * 1024
}

// handleProjectExport 导出单个项目及其服务器配置，仅管理员可用。
// 导出密码由服务端自动生成 6 位随机字母数字，并通过响应头 X-Export-Password 返回给页面展示。
func (s *Server) handleProjectExport(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	projectID := r.PathValue("id")
	project, err := s.store.GetProject(projectID)
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
		return
	}

	password, err := projectexchange.GeneratePassword()
	if err != nil {
		log.Printf("导出项目失败：%s，错误：%v", project.ID, err)
		s.renderError(w, r, http.StatusInternalServerError, "导出失败", "生成导出密码时发生错误，请稍后重试。")
		return
	}

	payload := projectexchange.Project{
		Name:        project.Name,
		Description: project.Description,
		Group:       project.Group,
		Servers:     make([]projectexchange.Server, 0, len(project.Servers)),
	}
	for _, server := range project.Servers {
		accounts := make([]projectexchange.Account, 0, len(server.Accounts))
		defaultIndex := 0
		for i, account := range server.Accounts {
			if account.ID == server.DefaultAccountID {
				defaultIndex = i
			}
			accounts = append(accounts, projectexchange.Account{
				Username:    account.Username,
				AuthType:    string(account.AuthType),
				Password:    account.Password,
				PrivateKey:  account.PrivateKey,
				Passphrase:  account.Passphrase,
				Description: account.Description,
			})
		}
		var monitorEnabled *bool
		if server.MonitorEnabled != nil {
			value := *server.MonitorEnabled
			monitorEnabled = &value
		}
		payload.Servers = append(payload.Servers, projectexchange.Server{
			Name:                server.Name,
			Group:               server.Group,
			Host:                server.Host,
			Port:                server.Port,
			HostKeyFingerprint:  server.HostKeyFingerprint,
			Description:         server.Description,
			MonitorEnabled:      monitorEnabled,
			DiskMounts:          append([]string(nil), server.DiskMounts...),
			Accounts:            accounts,
			DefaultAccountIndex: defaultIndex,
		})
	}
	data, err := projectexchange.Encode(payload, password)
	if err != nil {
		log.Printf("导出项目失败：%s，错误：%v", project.ID, err)
		s.renderError(w, r, http.StatusInternalServerError, "导出失败", "生成项目迁移包时发生错误，请稍后重试。")
		return
	}

	fileName := projectExportFileName(project.Name, time.Now())
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": fileName})
	if disposition == "" {
		disposition = `attachment; filename="project` + projectexchange.FileExtension + `"`
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Export-Password", password)
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(data); err != nil {
		log.Printf("写入导出项目迁移包失败：%s，错误：%v", project.ID, err)
	}
	log.Printf("管理员 %s 导出了项目：%s（%d 台服务器）", user.Username, sanitizeLogField(project.Name), len(project.Servers))
}

// handleEncryptedProjectImport 解密并导入项目迁移包，仅管理员可用。
func (s *Server) handleEncryptedProjectImport(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	renderError := func(message string, status int) {
		s.renderProjectsPageWithError(w, r, sess, user, s.store.ListProjectsForUser(user), message, status)
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		renderError("请选择有效的 .scx-proj 项目迁移包文件。", http.StatusUnprocessableEntity)
		return
	}
	defer file.Close()
	maxMB, maxPackageBytes := s.projectExchangeLimit()
	if header.Size > maxPackageBytes {
		renderError(fmt.Sprintf("项目迁移包超过 %d MiB 的大小限制。", maxMB), http.StatusRequestEntityTooLarge)
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxPackageBytes+1))
	if err != nil {
		log.Printf("读取上传的项目迁移包失败：%v", err)
		renderError("读取项目迁移包失败，请重试。", http.StatusBadRequest)
		return
	}
	if len(data) == 0 {
		renderError("上传的项目迁移包为空，请重新选择文件。", http.StatusUnprocessableEntity)
		return
	}
	if int64(len(data)) > maxPackageBytes {
		renderError(fmt.Sprintf("项目迁移包超过 %d MiB 的大小限制。", maxMB), http.StatusRequestEntityTooLarge)
		return
	}
	password := r.FormValue("password")
	if password == "" {
		renderError("请输入导出时设置的导出密码。", http.StatusUnprocessableEntity)
		return
	}

	document, err := projectexchange.Decode(data, password, maxPackageBytes)
	if err != nil {
		message, status := friendlyProjectImportError(err, maxMB)
		renderError(message, status)
		return
	}
	created, err := s.store.ImportProject(importedProjectFromDocument(document))
	if err != nil {
		renderError("导入失败："+err.Error(), http.StatusUnprocessableEntity)
		return
	}
	log.Printf("管理员 %s 导入了项目：%s（%d 台服务器）", user.Username, sanitizeLogField(created.Name), len(created.Servers))
	message := fmt.Sprintf("项目“%s”已导入（%d 台服务器），默认仅管理员可访问，请按需在项目编辑页配置成员授权。", created.Name, len(created.Servers))
	http.Redirect(w, r, "/projects/"+url.PathEscape(created.ID)+"?msg="+url.QueryEscape(message), http.StatusSeeOther)
}

// importedProjectFromDocument 将迁移包载荷转换为存储层导入结构。
func importedProjectFromDocument(document *projectexchange.Document) config.ImportedProject {
	servers := make([]config.ImportedServer, 0, len(document.Project.Servers))
	for _, server := range document.Project.Servers {
		accounts := make([]config.ServerAccountInput, 0, len(server.Accounts))
		for _, account := range server.Accounts {
			accounts = append(accounts, config.ServerAccountInput{
				Username:    account.Username,
				AuthType:    config.AuthType(account.AuthType),
				Password:    account.Password,
				PrivateKey:  account.PrivateKey,
				Passphrase:  account.Passphrase,
				Description: account.Description,
			})
		}
		servers = append(servers, config.ImportedServer{
			Input: config.ServerInput{
				Name:           server.Name,
				Group:          server.Group,
				Host:           server.Host,
				Port:           server.Port,
				Description:    server.Description,
				MonitorEnabled: server.MonitorEnabled,
				DiskMounts:     append([]string(nil), server.DiskMounts...),
			},
			Accounts:            accounts,
			DefaultAccountIndex: server.DefaultAccountIndex,
			HostKeyFingerprint:  server.HostKeyFingerprint,
		})
	}
	return config.ImportedProject{
		Name:        document.Project.Name,
		Description: document.Project.Description,
		Group:       document.Project.Group,
		Servers:     servers,
	}
}

// friendlyProjectImportError 将迁移包解密与解析错误转换为中文提示和 HTTP 状态码。
func friendlyProjectImportError(err error, maxMB int) (string, int) {
	switch {
	case errors.Is(err, projectexchange.ErrDecrypt):
		return "导入密码错误，或项目迁移包已损坏或被篡改。", http.StatusUnprocessableEntity
	case errors.Is(err, projectexchange.ErrInvalidKDF):
		return "项目迁移包加密参数不合法或超出允许范围。", http.StatusBadRequest
	case errors.Is(err, projectexchange.ErrPackageTooLarge):
		return fmt.Sprintf("项目迁移包超过 %d MiB 的大小限制。", maxMB), http.StatusRequestEntityTooLarge
	case errors.Is(err, projectexchange.ErrInvalidPassword):
		return fmt.Sprintf("导出密码长度需为 %d 到 %d 个字符。", projectexchange.MinPasswordRunes, projectexchange.MaxPasswordRunes), http.StatusUnprocessableEntity
	case errors.Is(err, projectexchange.ErrInvalidPayload):
		return "项目迁移包内容无效，请确认文件完整且格式正确。", http.StatusBadRequest
	default:
		return "文件不是有效的 SSH控制台-X 项目迁移包，或文件已损坏。", http.StatusBadRequest
	}
}

// projectExportFileName 生成安全且可读的下载文件名，并统一使用 .scx-proj 扩展名。
func projectExportFileName(projectName string, now time.Time) string {
	var builder strings.Builder
	for _, r := range strings.TrimSpace(projectName) {
		switch {
		case r < 32 || r == 127:
			continue
		case strings.ContainsRune(`/\:*?"<>|`, r), unicode.IsSpace(r):
			builder.WriteRune('_')
		default:
			builder.WriteRune(r)
		}
	}
	name := strings.Trim(builder.String(), "._-")
	if name == "" {
		name = "project"
	}
	runes := []rune(name)
	if len(runes) > 40 {
		name = string(runes[:40])
	}
	return fmt.Sprintf("%s-%s%s", name, now.Format("20060102-150405"), projectexchange.FileExtension)
}
