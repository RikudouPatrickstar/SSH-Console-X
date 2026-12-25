package web

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"

	"ssh-console-x/internal/auth"
	"ssh-console-x/internal/config"
)

const (
	// uploadConcurrency 为单个上传文件并发写入 SFTP 的请求数，用于提升高延迟链路下的吞吐量。
	uploadConcurrency = 16
	// uploadPermissionCheckBytes 与 uploadPermissionCheckInterval 控制上传期间复检项目访问权限的频率。
	uploadPermissionCheckBytes    = 1 << 20
	uploadPermissionCheckInterval = time.Second
)

var (
	// errRemoteNotDirectory 表示目标远程路径不是目录。
	errRemoteNotDirectory = errors.New("远程路径不是目录")
	// errInvalidRemotePath 表示远程路径包含非法字符或格式错误。
	errInvalidRemotePath = errors.New("远程路径无效")
	// errUploadAccessRevoked 表示文件上传过程中用户的项目访问权限被撤销。
	errUploadAccessRevoked = errors.New("项目访问权限已被撤销，上传已中止")
	// errRemoteFileExists 表示不覆盖上传时目标文件在安装前已存在。
	errRemoteFileExists = errors.New("目标文件已存在")
)

// uploadPermissionReader 在流式读取上传内容时定期复检用户权限，避免大文件传输期间权限撤销后仍继续写入。
type uploadPermissionReader struct {
	reader        io.Reader
	check         func() bool
	mu            sync.Mutex
	bytesSince    int64
	lastCheckedAt time.Time
	revoked       bool
}

// newUploadPermissionReader 创建带定期权限复检能力的读取器。
func newUploadPermissionReader(reader io.Reader, check func() bool) *uploadPermissionReader {
	return &uploadPermissionReader{
		reader:        reader,
		check:         check,
		lastCheckedAt: time.Now(),
	}
}

func (r *uploadPermissionReader) Read(p []byte) (int, error) {
	if r.check != nil {
		r.mu.Lock()
		if r.revoked {
			r.mu.Unlock()
			return 0, errUploadAccessRevoked
		}
		now := time.Now()
		shouldCheck := r.bytesSince >= uploadPermissionCheckBytes || now.Sub(r.lastCheckedAt) >= uploadPermissionCheckInterval
		if shouldCheck {
			r.bytesSince = 0
			r.lastCheckedAt = now
		}
		r.mu.Unlock()

		if shouldCheck && !r.check() {
			r.mu.Lock()
			r.revoked = true
			r.mu.Unlock()
			return 0, errUploadAccessRevoked
		}
	}

	n, err := r.reader.Read(p)
	if n > 0 && r.check != nil {
		r.mu.Lock()
		r.bytesSince += int64(n)
		r.mu.Unlock()
	}
	return n, err
}

// maxUploadBytes 返回当前配置的单个文件上传字节上限。
func (s *Server) maxUploadBytes() (int, int64) {
	maxMB := s.store.TerminalConfig().MaxUploadSizeMB
	if maxMB <= 0 {
		maxMB = config.DefaultTerminalMaxUploadSizeMB
	}
	return maxMB, int64(maxMB) * 1024 * 1024
}

// remoteFileEntry 是文件列表中的单个条目。
type remoteFileEntry struct {
	Name      string `json:"name"`
	IsDir     bool   `json:"isDir"`
	IsSymlink bool   `json:"isSymlink"`
	Size      int64  `json:"size"`
	ModTime   int64  `json:"modTime"`
	Mode      string `json:"mode"`
}

// remoteFileList 是目录列表接口的响应。
type remoteFileList struct {
	Cwd       string            `json:"cwd"`
	Path      string            `json:"path"`
	Parent    string            `json:"parent"`
	Entries   []remoteFileEntry `json:"entries"`
	Truncated bool              `json:"truncated,omitempty"`
}

// maxRemoteFileListEntries 限制单个目录返回给浏览器的最大条目数，避免超大目录拖慢本地浏览器。
const maxRemoteFileListEntries = 500

// limitRemoteFileList 截取排序后的目录条目并返回是否发生截断，复制新切片以释放原大数组引用。
func limitRemoteFileList(entries []remoteFileEntry) ([]remoteFileEntry, bool) {
	if len(entries) <= maxRemoteFileListEntries {
		return entries, false
	}
	limited := make([]remoteFileEntry, maxRemoteFileListEntries)
	copy(limited, entries[:maxRemoteFileListEntries])
	return limited, true
}

// writeJSON 写出 JSON 响应，并禁止浏览器缓存文件相关接口结果。
func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		log.Printf("写入 JSON 响应失败：%v", err)
	}
}

// writeJSONError 写出带中文错误信息与可选错误代码的 JSON 响应。
func writeJSONError(w http.ResponseWriter, status int, message, code string) {
	payload := map[string]string{"error": message}
	if code != "" {
		payload["code"] = code
	}
	writeJSON(w, status, payload)
}

// writeRemoteError 将 SFTP 与路径错误转换为合适的状态码与中文提示。
func writeRemoteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, os.ErrNotExist):
		writeJSONError(w, http.StatusNotFound, "远程文件或目录不存在。", "not_found")
	case errors.Is(err, os.ErrPermission):
		writeJSONError(w, http.StatusForbidden, "没有权限访问该远程路径。", "permission_denied")
	case errors.Is(err, errTerminalCwdPending):
		writeJSONError(w, http.StatusConflict, err.Error(), "cwd_pending")
	case errors.Is(err, errTerminalClosed):
		writeJSONError(w, http.StatusConflict, err.Error(), "terminal_disconnected")
	case errors.Is(err, errRemoteNotDirectory):
		writeJSONError(w, http.StatusBadRequest, err.Error(), "not_directory")
	case errors.Is(err, errInvalidRemotePath):
		writeJSONError(w, http.StatusBadRequest, err.Error(), "invalid_path")
	default:
		writeJSONError(w, http.StatusBadGateway, "远程文件操作失败："+err.Error(), "remote_error")
	}
}

// authenticateFileRequest 校验登录状态、终端会话令牌与服务器归属。
func (s *Server) authenticateFileRequest(w http.ResponseWriter, r *http.Request) (*auth.Session, *config.User, *terminalContext, bool) {
	sess, user := s.authenticate(w, r)
	if sess == nil || user == nil {
		writeJSONError(w, http.StatusUnauthorized, "未登录或会话已过期，请刷新页面重新登录。", "unauthorized")
		return nil, nil, nil, false
	}
	// 每次文件接口请求都实时校验项目访问权限，管理员撤销授权后已有终端也无法继续操作文件。
	if !s.store.CanAccessProject(user, r.PathValue("id")) {
		writeJSONError(w, http.StatusForbidden, "您没有权限访问该项目，请联系管理员授权。", "forbidden")
		return nil, nil, nil, false
	}
	token := strings.TrimSpace(r.URL.Query().Get("session"))
	if token == "" {
		writeJSONError(w, http.StatusBadRequest, "缺少终端会话标识，请刷新终端页面后重试。", "missing_session")
		return nil, nil, nil, false
	}
	ctx := s.terminals.get(token)
	if ctx == nil || ctx.userID != user.ID || ctx.projectID != r.PathValue("id") || ctx.serverID != r.PathValue("serverID") {
		writeJSONError(w, http.StatusConflict, "终端未连接或已断开，请保持终端页面打开并重新连接后再试。", "terminal_disconnected")
		return nil, nil, nil, false
	}
	return sess, user, ctx, true
}

// validateUploadName 校验上传文件名，禁止路径分隔符与控制字符。
func validateUploadName(name string) error {
	if name == "" || strings.TrimSpace(name) == "" {
		return errors.New("文件名不能为空")
	}
	if name == "." || name == ".." {
		return errors.New("文件名无效")
	}
	if strings.ContainsAny(name, "/\\\x00") {
		return errors.New("文件名不能包含路径分隔符")
	}
	if len(name) > 255 {
		return errors.New("文件名过长")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return errors.New("文件名包含控制字符")
		}
	}
	return nil
}

// normalizeRemotePath 将相对路径基于当前目录转换为清理后的绝对路径。
func normalizeRemotePath(raw, cwd string) (string, error) {
	if strings.ContainsRune(raw, 0) || strings.TrimSpace(raw) == "" {
		return "", errInvalidRemotePath
	}
	if !strings.HasPrefix(raw, "/") {
		if cwd == "" {
			return "", errInvalidRemotePath
		}
		raw = path.Join(cwd, raw)
	} else {
		raw = path.Clean(raw)
	}
	if !strings.HasPrefix(raw, "/") {
		return "", errInvalidRemotePath
	}
	return raw, nil
}

// resolveRemoteDir 解析并规范化远程目录路径，确认其存在且为目录。
func resolveRemoteDir(client *sftp.Client, raw, cwd string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		raw = cwd
	}
	normalized, err := normalizeRemotePath(raw, cwd)
	if err != nil {
		return "", err
	}
	resolved, err := client.RealPath(normalized)
	if err != nil {
		return "", err
	}
	info, err := client.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errRemoteNotDirectory
	}
	return resolved, nil
}

// handleFileCwd 返回终端交互式 Shell 的当前工作目录。
func (s *Server) handleFileCwd(w http.ResponseWriter, r *http.Request) {
	_, _, ctx, ok := s.authenticateFileRequest(w, r)
	if !ok {
		return
	}
	cwd, err := ctx.currentWorkingDir()
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"cwd": cwd})
}

// handleFileList 列出终端当前目录或指定目录中的文件。
func (s *Server) handleFileList(w http.ResponseWriter, r *http.Request) {
	_, _, ctx, ok := s.authenticateFileRequest(w, r)
	if !ok {
		return
	}
	client, err := ctx.sftpClient()
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	requestedPath := r.URL.Query().Get("path")
	cwd, cwdErr := ctx.currentWorkingDir()
	needsCwd := strings.TrimSpace(requestedPath) == "" || !strings.HasPrefix(requestedPath, "/")
	if cwdErr != nil && needsCwd {
		writeRemoteError(w, cwdErr)
		return
	}
	if cwdErr != nil {
		cwd = ""
	}
	dir, err := resolveRemoteDir(client, requestedPath, cwd)
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	infos, err := client.ReadDir(dir)
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	entries := make([]remoteFileEntry, 0, len(infos))
	for _, info := range infos {
		name := info.Name()
		mode := info.Mode()
		isDir := info.IsDir()
		isSymlink := mode&os.ModeSymlink != 0
		size := info.Size()
		modTime := info.ModTime()
		if isSymlink {
			if targetInfo, statErr := client.Stat(path.Join(dir, name)); statErr == nil {
				isDir = targetInfo.IsDir()
				size = targetInfo.Size()
				modTime = targetInfo.ModTime()
			}
		}
		entries = append(entries, remoteFileEntry{
			Name:      name,
			IsDir:     isDir,
			IsSymlink: isSymlink,
			Size:      size,
			ModTime:   modTime.UnixMilli(),
			Mode:      mode.Perm().String(),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		left := strings.ToLower(entries[i].Name)
		right := strings.ToLower(entries[j].Name)
		if left != right {
			return left < right
		}
		return entries[i].Name < entries[j].Name
	})
	parent := ""
	if dir != "/" {
		parent = path.Dir(dir)
	}
	entries, truncated := limitRemoteFileList(entries)
	writeJSON(w, http.StatusOK, remoteFileList{
		Cwd:       cwd,
		Path:      dir,
		Parent:    parent,
		Entries:   entries,
		Truncated: truncated,
	})
}

// handleFileStat 确认指定远程文件或目录是否存在及其类型，用于下载前校验。
func (s *Server) handleFileStat(w http.ResponseWriter, r *http.Request) {
	_, _, ctx, ok := s.authenticateFileRequest(w, r)
	if !ok {
		return
	}
	requestedPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if requestedPath == "" {
		writeJSONError(w, http.StatusBadRequest, "缺少文件路径。", "missing_path")
		return
	}
	client, err := ctx.sftpClient()
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	cwd, cwdErr := ctx.currentWorkingDir()
	needsCwd := !strings.HasPrefix(requestedPath, "/")
	if cwdErr != nil && needsCwd {
		writeRemoteError(w, cwdErr)
		return
	}
	if cwdErr != nil {
		cwd = ""
	}
	remotePath, err := normalizeRemotePath(requestedPath, cwd)
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	info, err := client.Stat(remotePath)
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":   remotePath,
		"is_dir": info.IsDir(),
		"size":   info.Size(),
	})
}

// handleFileDownload 将远程文件以流式下载的方式返回给浏览器。
func (s *Server) handleFileDownload(w http.ResponseWriter, r *http.Request) {
	_, user, ctx, ok := s.authenticateFileRequest(w, r)
	if !ok {
		return
	}
	requestedPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if requestedPath == "" {
		writeJSONError(w, http.StatusBadRequest, "缺少要下载的文件路径。", "missing_path")
		return
	}
	client, err := ctx.sftpClient()
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	cwd, cwdErr := ctx.currentWorkingDir()
	needsCwd := !strings.HasPrefix(requestedPath, "/")
	if cwdErr != nil && needsCwd {
		writeRemoteError(w, cwdErr)
		return
	}
	if cwdErr != nil {
		cwd = ""
	}
	remotePath, err := normalizeRemotePath(requestedPath, cwd)
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	info, err := client.Stat(remotePath)
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	if info.IsDir() {
		writeJSONError(w, http.StatusBadRequest, "暂不支持直接下载目录，请选择具体文件。", "is_directory")
		return
	}
	if !info.Mode().IsRegular() {
		writeJSONError(w, http.StatusBadRequest, "只能下载普通文件。", "not_regular")
		return
	}
	file, err := client.Open(remotePath)
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	defer file.Close()

	name := path.Base(remotePath)
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if disposition == "" {
		disposition = "attachment"
	}
	// 不设置 Content-Length，由标准库使用分块传输，避免文件在下载期间变化导致响应头与响应体长度不一致。
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	written, copyErr := file.WriteTo(w)
	safePath := sanitizeLogField(remotePath)
	if copyErr != nil {
		log.Printf("用户 %s 从服务器 %s（登录账号 %s）下载文件 %s 失败：%v", user.Username, ctx.serverID, ctx.accountUsername, safePath, copyErr)
		return
	}
	if written != info.Size() {
		log.Printf("用户 %s 从服务器 %s（登录账号 %s）下载文件 %s 时大小发生变化（预期 %d，实际 %d）", user.Username, ctx.serverID, ctx.accountUsername, safePath, info.Size(), written)
	}
	log.Printf("用户 %s 从服务器 %s（登录账号 %s）下载文件 %s（%d 字节）", user.Username, ctx.serverID, ctx.accountUsername, safePath, written)
}

// handleFileUpload 接收流式上传请求并写入终端当前目录或指定目录。
func (s *Server) handleFileUpload(w http.ResponseWriter, r *http.Request) {
	sess, user, ctx, ok := s.authenticateFileRequest(w, r)
	if !ok {
		return
	}
	if !verifyToken(r.Header.Get("X-CSRF-Token"), sess.CSRF) {
		writeJSONError(w, http.StatusForbidden, "请求校验失败，请刷新终端页面后重试。", "csrf_failed")
		return
	}
	name := r.URL.Query().Get("name")
	if err := validateUploadName(name); err != nil {
		writeJSONError(w, http.StatusBadRequest, "文件名无效："+err.Error(), "invalid_name")
		return
	}
	overwrite := r.URL.Query().Get("overwrite") == "1"
	requestedDir := r.URL.Query().Get("path")
	projectID := r.PathValue("id")
	maxMB, maxBytes := s.maxUploadBytes()
	if r.ContentLength > maxBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("文件大小超过限制（最大支持 %d MiB）。", maxMB), "file_too_large")
		return
	}

	client, err := ctx.sftpClient()
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	cwd, cwdErr := ctx.currentWorkingDir()
	needsCwd := strings.TrimSpace(requestedDir) == "" || !strings.HasPrefix(requestedDir, "/")
	if cwdErr != nil && needsCwd {
		writeRemoteError(w, cwdErr)
		return
	}
	if cwdErr != nil {
		cwd = ""
	}
	dir, err := resolveRemoteDir(client, requestedDir, cwd)
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	finalPath := path.Join(dir, name)
	safeFinalPath := sanitizeLogField(finalPath)
	if existing, statErr := client.Stat(finalPath); statErr == nil {
		if existing.IsDir() {
			writeJSONError(w, http.StatusConflict, "目标位置已存在同名目录，无法上传文件。", "is_directory")
			return
		}
		if !overwrite {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("目录中已存在同名文件“%s”，是否覆盖？", name), "exists")
			return
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		writeRemoteError(w, statErr)
		return
	}

	tmpPath, tmpFile, err := createRemoteTempFile(client, dir)
	if err != nil {
		writeRemoteError(w, err)
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = tmpFile.Close()
			_ = client.Remove(tmpPath)
		}
	}()

	limitedBody := http.MaxBytesReader(w, r.Body, maxBytes)
	checkedBody := newUploadPermissionReader(limitedBody, func() bool {
		return s.store.CanAccessProjectByUserID(user.ID, projectID)
	})

	written, copyErr := tmpFile.ReadFromWithConcurrency(checkedBody, uploadConcurrency)
	if copyErr != nil || (r.ContentLength >= 0 && written != r.ContentLength) {
		var maxBytesErr *http.MaxBytesError
		if errors.As(copyErr, &maxBytesErr) {
			log.Printf("用户 %s 向服务器 %s（登录账号 %s）上传文件 %s 失败：超过大小限制（%d MiB）", user.Username, ctx.serverID, ctx.accountUsername, safeFinalPath, maxMB)
			writeJSONError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("文件大小超过限制（最大支持 %d MiB）。", maxMB), "file_too_large")
			return
		}
		if errors.Is(copyErr, errUploadAccessRevoked) {
			log.Printf("用户 %s 向服务器 %s（登录账号 %s）上传文件 %s 中止：项目访问权限已被撤销", user.Username, ctx.serverID, ctx.accountUsername, safeFinalPath)
			writeJSONError(w, http.StatusForbidden, "项目访问权限已被撤销，上传已中止。", "forbidden")
			return
		}
		if copyErr == nil {
			copyErr = io.ErrUnexpectedEOF
		}
		log.Printf("用户 %s 向服务器 %s（登录账号 %s）上传文件 %s 失败：%v", user.Username, ctx.serverID, ctx.accountUsername, safeFinalPath, copyErr)
		writeJSONError(w, http.StatusBadRequest, "上传失败，文件传输未完成："+copyErr.Error(), "upload_failed")
		return
	}
	if !s.store.CanAccessProjectByUserID(user.ID, projectID) {
		log.Printf("用户 %s 向服务器 %s（登录账号 %s）上传文件 %s 中止：项目访问权限已被撤销", user.Username, ctx.serverID, ctx.accountUsername, safeFinalPath)
		writeJSONError(w, http.StatusForbidden, "项目访问权限已被撤销，上传已中止。", "forbidden")
		return
	}
	if err := tmpFile.Close(); err != nil {
		writeRemoteError(w, err)
		return
	}
	if err := installRemoteFile(client, tmpPath, finalPath, overwrite); err != nil {
		if errors.Is(err, errRemoteFileExists) {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("目录中已存在同名文件“%s”，是否覆盖？", name), "exists")
			return
		}
		writeRemoteError(w, err)
		return
	}
	committed = true
	log.Printf("用户 %s 向服务器 %s（登录账号 %s）上传文件 %s（%d 字节）", user.Username, ctx.serverID, ctx.accountUsername, safeFinalPath, written)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"name": name,
		"path": finalPath,
		"size": written,
	})
}

// createRemoteTempFile 在目标目录创建唯一的上传临时文件，写入成功后再改名。
func createRemoteTempFile(client *sftp.Client, dir string) (string, *sftp.File, error) {
	for attempt := 0; attempt < 5; attempt++ {
		var random [8]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", nil, fmt.Errorf("生成临时文件名失败：%w", err)
		}
		tmpPath := path.Join(dir, ".sm-upload-"+hex.EncodeToString(random[:])+".part")
		file, err := client.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		if err == nil {
			return tmpPath, file, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", nil, err
		}
	}
	return "", nil, errors.New("创建上传临时文件失败，请重试")
}

// installRemoteFile 将上传完成的临时文件替换到最终路径。
func installRemoteFile(client *sftp.Client, tmpPath, finalPath string, overwrite bool) error {
	if !overwrite {
		// SFTP 标准 rename 不保证“不覆盖”语义，这里在改名前提早复检一次以缩小并发窗口。
		if _, statErr := client.Stat(finalPath); statErr == nil {
			return errRemoteFileExists
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		return client.Rename(tmpPath, finalPath)
	}
	if _, supported := client.HasExtension("posix-rename@openssh.com"); supported {
		return client.PosixRename(tmpPath, finalPath)
	}
	// 无 posix-rename 扩展时，先尝试标准 v3 rename：多数服务器（含 OpenSSH）会原子覆盖目标。
	renameErr := client.Rename(tmpPath, finalPath)
	if renameErr == nil {
		return nil
	}
	// 仅在目标确认存在时才退化为先删除再改名，避免瞬时错误下误删旧文件。
	if _, statErr := client.Stat(finalPath); statErr != nil {
		return renameErr
	}
	if err := client.Remove(finalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return client.Rename(tmpPath, finalPath)
}
