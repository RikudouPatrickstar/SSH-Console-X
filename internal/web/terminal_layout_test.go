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

func TestTerminalMobileTextSelectionAndCopy(t *testing.T) {
	templateRaw, err := fs.ReadFile(templateFiles, "templates/terminal.html")
	if err != nil {
		t.Fatalf("读取终端模板失败：%v", err)
	}
	template := string(templateRaw)
	for _, snippet := range []string{
		`id="terminal-select-toggle"`,
		`id="terminal-selection-bar"`,
		`id="terminal-selection-info"`,
		`id="terminal-selection-all"`,
		`id="terminal-selection-copy"`,
		`id="terminal-selection-done"`,
		`id="terminal-copy-toast"`,
	} {
		if !strings.Contains(template, snippet) {
			t.Fatalf("终端模板缺少移动端文字选择控件：%s", snippet)
		}
	}

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/terminal.js")
	if err != nil {
		t.Fatalf("读取终端脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"function getTerminalCellFromPoint(tab, clientX, clientY)",
		"function selectTerminalRange(tab, anchor, current)",
		"function enterSelectionMode()",
		"function exitSelectionMode(clearSelection)",
		"function copyTextWithFallback(text, onSuccess, onFailure)",
		"function copySelectedTerminalText()",
		"handleTerminalSelectionChange(tab)",
		"tab.terminal.select(",
		"tab.terminal.selectAll()",
		"tab.terminal.getSelection()",
		"navigator.clipboard.writeText(text)",
		"document.execCommand('copy')",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("终端脚本缺少移动端选区或复制逻辑：%s", snippet)
		}
	}

	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		".terminal-select-toggle",
		".terminal-selection-bar[hidden]",
		".terminal-page.is-selecting",
		"touch-action: none",
		"pointer-events: none",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("样式缺少移动端文字选择规则：%s", snippet)
		}
	}
}
