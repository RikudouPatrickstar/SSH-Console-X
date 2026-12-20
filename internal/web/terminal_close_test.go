package web

import (
	"io/fs"
	"strings"
	"testing"
)

func TestTerminalLastTabCloseScript(t *testing.T) {
	raw, err := fs.ReadFile(staticFiles, "static/js/terminal.js")
	if err != nil {
		t.Fatalf("读取终端脚本失败：%v", err)
	}
	script := string(raw)
	for _, snippet := range []string{
		"function closeTerminalPage()",
		"window.close();",
		"if (!window.closed) {",
		"window.location.replace(backUrl);",
		"closeTerminalPage();",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("终端脚本缺少最后一个标签关闭逻辑片段：%s", snippet)
		}
	}

	start := strings.Index(script, "if (app.tabs.length <= 1) {")
	if start < 0 {
		t.Fatal("终端脚本缺少最后一个标签判断")
	}
	end := strings.Index(script[start:], "return;")
	if end < 0 {
		t.Fatal("终端脚本缺少最后一个标签关闭分支")
	}
	branch := script[start : start+end]
	if !strings.Contains(branch, "closeTerminalPage();") {
		t.Fatalf("关闭最后一个标签时应调用 closeTerminalPage：%s", branch)
	}
	if strings.Contains(branch, "window.location.href = backUrl") {
		t.Fatalf("关闭最后一个标签时不应直接跳转服务器列表：%s", branch)
	}
}
