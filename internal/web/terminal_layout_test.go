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

func TestTerminalMobileTextSelectionCopyAndPaste(t *testing.T) {
	templateRaw, err := fs.ReadFile(templateFiles, "templates/terminal.html")
	if err != nil {
		t.Fatalf("读取终端模板失败：%v", err)
	}
	template := string(templateRaw)
	for _, snippet := range []string{
		`id="terminal-mobile-tools"`,
		`id="terminal-copy-toggle"`,
		`id="terminal-paste-button"`,
		`id="terminal-selection-bar"`,
		`id="terminal-selection-info"`,
		`id="terminal-selection-all"`,
		`id="terminal-selection-copy"`,
		`id="terminal-selection-cancel"`,
		`class="terminal-selection-btn terminal-selection-icon-btn"`,
		`aria-label="取消选择"`,
		`id="terminal-mobile-toast"`,
		`id="terminal-paste-dialog"`,
		`id="terminal-paste-input"`,
		`id="terminal-paste-cancel"`,
		`id="terminal-paste-send"`,
	} {
		if !strings.Contains(template, snippet) {
			t.Fatalf("终端模板缺少移动端文字选择、复制或粘贴控件：%s", snippet)
		}
	}

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/terminal.js")
	if err != nil {
		t.Fatalf("读取终端脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"function getTerminalCellFromPoint(tab, clientX, clientY)",
		"function getSelectionAutoScrollConfig(tab, clientY)",
		"function runSelectionAutoScroll()",
		"tab.terminal.scrollLines(config.direction * config.lines)",
		"requestAnimationFrame(runSelectionAutoScroll)",
		"function scheduleSelectionToolbarUpdate()",
		"function selectTerminalRange(tab, anchor, current)",
		"function enterSelectionMode()",
		"function exitSelectionMode(clearSelection)",
		"els.selectionCancelButton.addEventListener('click'",
		"fitAndResize(tab);",
		"if (activeTouchScrolling || (selectionState && selectionState.active))",
		"function copyTextWithFallback(text, onSuccess, onFailure)",
		"function copySelectedTerminalText()",
		"function pasteTextIntoTab(tab, text)",
		"function openTerminalPasteDialog(tab)",
		"function pasteFromClipboard()",
		"tab.terminal.paste(text)",
		"var clipboard = navigator.clipboard;",
		"clipboard.readText()",
		"navigator.clipboard.writeText(text)",
		"handleTerminalSelectionChange(tab)",
		"tab.terminal.select(",
		"tab.terminal.selectAll()",
		"tab.terminal.getSelection()",
		"resetTabModifiers(tab);",
		"document.execCommand('copy')",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("终端脚本缺少移动端选区、复制或粘贴逻辑：%s", snippet)
		}
	}

	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		".terminal-mobile-tools",
		".terminal-mobile-tool",
		".terminal-selection-bar[hidden]",
		".terminal-selection-bar {\n  order: -1;",
		".terminal-selection-icon-btn",
		".terminal-mobile-toast",
		".terminal-paste-dialog",
		".terminal-page.is-selecting .terminal-mobile-tools",
		".terminal-page.is-selecting",
		"touch-action: none",
		"pointer-events: none",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("样式缺少移动端文字选择、复制或粘贴规则：%s", snippet)
		}
	}

	for _, obsolete := range []string{
		"terminal-select-toggle",
		"terminal-copy-toast",
		"terminal-selection-done",
		"selectionDoneButton",
	} {
		if strings.Contains(template, obsolete) || strings.Contains(script, obsolete) || strings.Contains(css, obsolete) {
			t.Fatalf("移动端工具栏已调整语义，不应保留旧选择器或提示标识：%s", obsolete)
		}
	}
}

func TestTerminalModalUsesDarkThemeWithinTerminalPage(t *testing.T) {
	templateRaw, err := fs.ReadFile(templateFiles, "templates/terminal.html")
	if err != nil {
		t.Fatalf("读取终端模板失败：%v", err)
	}
	if !strings.Contains(string(templateRaw), `class="modal terminal-paste-dialog"`) {
		t.Fatalf("粘贴弹窗应继续复用 modal 基础类以保持结构一致")
	}

	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		"body.terminal-body .modal {",
		"background: #262626;",
		"body.terminal-body .modal::backdrop",
		"background: rgba(0, 0, 0, 0.62);",
		"body.terminal-body .modal .confirm-message",
		"background: #171717;",
		"body.terminal-body .modal .btn-primary {",
		"background: #d4d4d4;",
		"color: #171717;",
		"body.terminal-body .modal .btn-secondary {",
		"background: rgba(255, 255, 255, 0.06);",
		"outline-color: #d4d4d4;",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("终端页深色弹窗样式缺少规则：%s", snippet)
		}
	}
}
