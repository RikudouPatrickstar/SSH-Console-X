package web

import (
	"io/fs"
	"strings"
	"testing"
)

func TestTerminalMobileHeaderManualOnlyAndBottomAnchor(t *testing.T) {
	raw, err := fs.ReadFile(staticFiles, "static/js/terminal.js")
	if err != nil {
		t.Fatalf("读取终端脚本失败：%v", err)
	}
	script := string(raw)

	for _, snippet := range []string{
		"function terminalIsAtBottom(tab)",
		"function restoreTerminalBottom(tab)",
		"function clampTerminalToHost(tab)",
		"function shouldUseCanvasRenderer()",
		"function getTerminalFontSize()",
		"tab.terminal.scrollToBottom();",
		"deltaY <= -32",
		"deltaY >= 32",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("终端脚本缺少手动折叠或底部锚定逻辑：%s", snippet)
		}
	}

	for _, snippet := range []string{
		"toggleTerminalHeaderForScroll",
		"headerScrollAccum",
		"resetTerminalScrollBaseline",
	} {
		if strings.Contains(script, snippet) {
			t.Fatalf("标题栏不应随终端滚动自动折叠：%s", snippet)
		}
	}
}
