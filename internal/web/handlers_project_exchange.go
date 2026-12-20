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

// maxProjectImportBodyBytes 为 multipart 表单与文件内容预留额外空间。
const maxProjectImportBodyBytes = projectexchange.MaxPackageBytes + (1 << 20)

// handleProjectExport 导出单个项目及其服务器配置，仅管理员可用。
func (s *Server) handleProjectExport(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	projectID := r.PathValue("id")
	project, err := s.store.GetProject(projectID)
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "项目不存在", "该项目不存在或已被删除。")
		return
	}

	password := r.PostFormValue("password")
	confirm := r.PostFormValue("password_confirm")
	if err := projectexchange.ValidatePassword(password); err != nil {
		s.renderProjectsPageWithError(w, r, sess, user, s.store.ListProjectsForUser(user), err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if password != confirm {
		s.renderProjectsPageWithError(w, r, sess, user, s.store.ListProjectsForUser(user), "两次输入的导出密码不一致。", http.StatusUnprocessableEntity)
		return
	}

	payload := projectexchange.Project{
		Name:        project.Name,
		Description: project.Description,
		Servers:     make([]projectexchange.Server, 0, len(project.Servers)),
	}
	for _, server := range project.Servers {
		payload.Servers = append(payload.Servers, projectexchange.Server{
			Name:               server.Name,
			Group:              server.Group,
			Host:               server.Host,
			Port:               server.Port,
			Username:           server.Username,
			AuthType:           string(server.AuthType),
			Password:           server.Password,
			PrivateKey:         server.PrivateKey,
			Passphrase:         server.Passphrase,
			HostKeyFingerprint: server.HostKeyFingerprint,
			Description:        server.Description,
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
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(data); err != nil {
		log.Printf("写入导出项目迁移包失败：%s，错误：%v", project.ID, err)
	}
	log.Printf("管理员 %s 导出了项目：%s（%d 台服务器）", user.Username, project.Name, len(project.Servers))
}

// handleProjectImport 解密并导入项目迁移包，仅管理员可用。
func (s *Server) handleProjectImport(w http.ResponseWriter, r *http.Request, sess *auth.Session, user *config.User) {
	renderError := func(message string, status int) {
		s.renderProjectsPageWithError(w, r, sess, user, s.store.ListProjectsForUser(user), message, status)
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		renderError("请选择有效的 .scx-proj 项目迁移包文件。", http.StatusUnprocessableEntity)
		return
	}
	defer file.Close()
	if header.Size > projectexchange.MaxPackageBytes {
		renderError("项目迁移包超过 16 MiB 的大小限制。", http.StatusRequestEntityTooLarge)
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, projectexchange.MaxPackageBytes+1))
	if err != nil {
		log.Printf("读取上传的项目迁移包失败：%v", err)
		renderError("读取项目迁移包失败，请重试。", http.StatusBadRequest)
		return
	}
	if len(data) == 0 {
		renderError("上传的项目迁移包为空，请重新选择文件。", http.StatusUnprocessableEntity)
		return
	}
	if len(data) > projectexchange.MaxPackageBytes {
		renderError("项目迁移包超过 16 MiB 的大小限制。", http.StatusRequestEntityTooLarge)
		return
	}
	password := r.FormValue("password")
	if password == "" {
		renderError("请输入导出时设置的导出密码。", http.StatusUnprocessableEntity)
		return
	}

	document, err := projectexchange.Decode(data, password)
	if err != nil {
		message, status := friendlyProjectImportError(err)
		renderError(message, status)
		return
	}
	created, err := s.store.ImportProject(importedProjectFromDocument(document))
	if err != nil {
		renderError("导入失败："+err.Error(), http.StatusUnprocessableEntity)
		return
	}
	log.Printf("管理员 %s 导入了项目：%s（%d 台服务器）", user.Username, created.Name, len(created.Servers))
	message := fmt.Sprintf("项目“%s”已导入（%d 台服务器），默认仅管理员可访问，请按需在项目编辑页配置成员授权。", created.Name, len(created.Servers))
	http.Redirect(w, r, "/projects/"+url.PathEscape(created.ID)+"?msg="+url.QueryEscape(message), http.StatusSeeOther)
}

// importedProjectFromDocument 将迁移包载荷转换为存储层导入结构。
func importedProjectFromDocument(document *projectexchange.Document) config.ImportedProject {
	servers := make([]config.ImportedServer, 0, len(document.Project.Servers))
	for _, server := range document.Project.Servers {
		servers = append(servers, config.ImportedServer{
			Input: config.ServerInput{
				Name:        server.Name,
				Group:       server.Group,
				Host:        server.Host,
				Port:        server.Port,
				Username:    server.Username,
				AuthType:    config.AuthType(server.AuthType),
				Password:    server.Password,
				PrivateKey:  server.PrivateKey,
				Passphrase:  server.Passphrase,
				Description: server.Description,
			},
			HostKeyFingerprint: server.HostKeyFingerprint,
		})
	}
	return config.ImportedProject{
		Name:        document.Project.Name,
		Description: document.Project.Description,
		Servers:     servers,
	}
}

// friendlyProjectImportError 将迁移包解密与解析错误转换为中文提示和 HTTP 状态码。
func friendlyProjectImportError(err error) (string, int) {
	switch {
	case errors.Is(err, projectexchange.ErrDecrypt):
		return "导入密码错误，或项目迁移包已损坏或被篡改。", http.StatusUnprocessableEntity
	case errors.Is(err, projectexchange.ErrUnsupportedVersion):
		return "不支持该项目迁移包版本，请确认双方服务版本。", http.StatusUnprocessableEntity
	case errors.Is(err, projectexchange.ErrInvalidKDF):
		return "项目迁移包加密参数不合法或超出允许范围。", http.StatusBadRequest
	case errors.Is(err, projectexchange.ErrPackageTooLarge):
		return "项目迁移包超过 16 MiB 的大小限制。", http.StatusRequestEntityTooLarge
	case errors.Is(err, projectexchange.ErrInvalidPayload):
		return "项目迁移包内容无效，请确认文件完整且由受支持的版本导出。", http.StatusBadRequest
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
