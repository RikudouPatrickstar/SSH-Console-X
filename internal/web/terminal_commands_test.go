package web

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// syncLogBuffer 是可并发读写的日志缓冲，避免日志测试中的数据竞争。
type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncLogBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

// waitForLog 等待日志包含指定文本。
func waitForLog(t *testing.T, buf *syncLogBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if strings.Contains(buf.String(), want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("日志中未找到期望内容 %q，实际日志：\n%s", want, buf.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTerminalInputTracker(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  []string
	}{
		{
			name:  "回车提交命令并忽略空行",
			input: "ls -la\r\r\n   \npwd\r",
			want:  []string{"ls -la", "pwd"},
		},
		{
			name:  "退格编辑后提交最终命令",
			input: "lss\x7f -la\r",
			want:  []string{"ls -la"},
		},
		{
			name:  "方向键与删除键",
			input: "pwdx\x1b[D\x1b[3~ -P\r",
			want:  []string{"pwd -P"},
		},
		{
			name:  "Home 与 End 键",
			input: "ls -la\x1b[Hsudo \x1b[F /tmp\r",
			want:  []string{"sudo ls -la /tmp"},
		},
		{
			name:  "上下键复用历史命令",
			input: "cmd1\rcmd2\r\x1b[A\x1b[A\r\x1b[B\x1b[B\x1b[A\r",
			want:  []string{"cmd1", "cmd2", "cmd1", "cmd2"},
		},
		{
			name:  "Ctrl+C 取消当前输入",
			input: "rm -rf /\x03echo ok\r",
			want:  []string{"echo ok"},
		},
		{
			name:  "Ctrl+U 与 Ctrl+W 编辑",
			input: "wrong\x15echo hello world\x17srv\r",
			want:  []string{"echo hello srv"},
		},
		{
			name:  "转义控制序列不进入命令",
			input: "\x1b[31m\x1b]0;title\x07echo hi\x1b[0m\r",
			want:  []string{"echo hi"},
		},
		{
			name:  "Tab 补全按键不进入命令",
			input: "ec\tho hi\r",
			want:  []string{"echo hi"},
		},
		{
			name:  "粘贴多条命令依次记录",
			input: "cd /tmp\rls\rpwd\r",
			want:  []string{"cd /tmp", "ls", "pwd"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			tracker := newTerminalInputTracker(func(command string) {
				got = append(got, command)
			})
			tracker.Feed(tc.input)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("记录的命令不正确：实际 %v，期望 %v", got, tc.want)
			}
		})
	}
}

func TestTerminalInputTrackerAcrossChunks(t *testing.T) {
	var got []string
	tracker := newTerminalInputTracker(func(command string) {
		got = append(got, command)
	})
	// 将转义序列与中文内容拆成多个片段依次喂入。
	for _, chunk := range []string{"ec", "ho ", "中", "\x1b", "[A", "文", "\r"} {
		tracker.Feed(chunk)
	}
	want := []string{"echo 中文"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("跨片段输入记录不正确：实际 %v，期望 %v", got, want)
	}
}

func TestTerminalInputTrackerTruncatesLongCommand(t *testing.T) {
	var got []string
	tracker := newTerminalInputTracker(func(command string) {
		got = append(got, command)
	})
	long := strings.Repeat("命", maxLoggedCommandRunes+50)
	tracker.Feed(long + "\r")
	if len(got) != 1 {
		t.Fatalf("应记录一条命令，实际 %d 条", len(got))
	}
	if !strings.HasSuffix(got[0], "…（已截断）") {
		t.Fatal("超长命令应带截断标记")
	}
	if !strings.HasPrefix(got[0], strings.Repeat("命", 10)) {
		t.Fatal("超长命令应保留开头内容")
	}
}

func TestTerminalInputTrackerLimits(t *testing.T) {
	var got []string
	tracker := newTerminalInputTracker(func(command string) {
		got = append(got, command)
	})
	// 超长未回车输入应被截断到上限，避免内存无限增长。
	tracker.Feed(strings.Repeat("a", maxTrackedLineRunes+100))
	if len(tracker.line) > maxTrackedLineRunes {
		t.Fatalf("追踪的输入行长度应受上限约束，实际：%d", len(tracker.line))
	}
	tracker.Feed("\r")
	if len(got) != 1 || !strings.HasSuffix(got[0], "…（已截断）") {
		t.Fatalf("超长输入提交后应记录截断命令，实际：%v", got)
	}
	// 命令历史条数应受上限约束，最早记录被淘汰。
	for i := 0; i < maxTrackedHistory+20; i++ {
		tracker.Feed(fmt.Sprintf("cmd-%d\r", i))
	}
	if len(tracker.history) > maxTrackedHistory {
		t.Fatalf("命令历史条数应受上限约束，实际：%d", len(tracker.history))
	}
}

func TestTerminalCommandLoggedWithServer(t *testing.T) {
	store, _, project, server := newTestStore(t, true)
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	defer httpServer.Close()

	var logs syncLogBuffer
	originalWriter := log.Writer()
	originalFlags := log.Flags()
	log.SetOutput(&logs)
	defer func() {
		log.SetOutput(originalWriter)
		log.SetFlags(originalFlags)
	}()

	user := store.UserByUsername("admin")
	session, err := webServer.sessions.Create(user.ID)
	if err != nil {
		t.Fatalf("创建测试会话失败：%v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") +
		"/ws/terminal?project=" + url.QueryEscape(project.ID) +
		"&server=" + url.QueryEscape(server.ID) +
		"&account=" + url.QueryEscape(server.DefaultAccountID)
	header := http.Header{}
	header.Set("Origin", httpServer.URL)
	header.Set("Cookie", sessionCookieName+"="+session.ID)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("连接终端 WebSocket 失败：%v", err)
	}
	defer conn.Close()
	readWSUntilText(t, conn, "connected", 5*time.Second)

	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "ls -la\r"}); err != nil {
		t.Fatalf("发送输入失败：%v", err)
	}
	readWSOutputUntil(t, conn, "echo:ls -la", 5*time.Second)

	want := fmt.Sprintf("用户 admin 在服务器 %s（登录账号 root）执行命令：ls -la", server.ID)
	waitForLog(t, &logs, want)
}

func TestFileTransferLoggedWithServer(t *testing.T) {
	env := newFileTestEnv(t)

	var logs syncLogBuffer
	originalWriter := log.Writer()
	originalFlags := log.Flags()
	log.SetOutput(&logs)
	defer func() {
		log.SetOutput(originalWriter)
		log.SetFlags(originalFlags)
	}()

	content := []byte("logged-file-content")
	resp, body := env.upload("logged.txt", content, nil, true)
	if resp.StatusCode != 200 {
		t.Fatalf("上传文件失败：%d %s", resp.StatusCode, string(body))
	}
	uploadPath := filepath.Join(env.dir, "logged.txt")
	resp, body = env.doRequest(http.MethodGet, env.apiURL("download", map[string]string{"path": uploadPath}), nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("下载文件失败：%d %s", resp.StatusCode, string(body))
	}
	if _, err := os.Stat(uploadPath); err != nil {
		t.Fatalf("上传文件不存在：%v", err)
	}

	waitForLog(t, &logs, fmt.Sprintf("用户 admin 向服务器 %s（登录账号 root）上传文件 %s（%d 字节）", env.server.ID, uploadPath, len(content)))
	waitForLog(t, &logs, fmt.Sprintf("用户 admin 从服务器 %s（登录账号 root）下载文件 %s（%d 字节）", env.server.ID, uploadPath, len(content)))
}
