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

func TestTerminalMouseSelectionAutoCopy(t *testing.T) {
	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/terminal.js")
	if err != nil {
		t.Fatalf("读取终端脚本失败：%v", err)
	}
	script := string(scriptRaw)

	for _, snippet := range []string{
		"var mouseSelectionState = {",
		"function resetTerminalMouseSelection()",
		"function handleTerminalMousePointerDown(event)",
		"if (selectionState.active || event.pointerType !== 'mouse' || event.button !== 0)",
		"var screenEl = tab.paneEl.querySelector('.xterm-screen');",
		"screenEl.contains(event.target)",
		"function handleTerminalMousePointerCancel(event)",
		"function handleTerminalMouseUp(event)",
		"if (event.button !== 0 || !selectionChanged || selectionState.active)",
		"function copyTerminalSelectionText(tab, text, options)",
		"copyTextWithFallback(text, function ()",
		"restoreFocus();",
		"tab.terminal.focus();",
		"copyTerminalSelectionText(tab, text, { focusTerminal: true });",
		"copyTerminalSelectionText(tab, text, { exitSelectionMode: true });",
		"window.addEventListener('pointerdown', handleTerminalMousePointerDown, true);",
		"window.addEventListener('mouseup', handleTerminalMouseUp);",
		"window.addEventListener('pointercancel', handleTerminalMousePointerCancel, { passive: true });",
		"window.addEventListener('blur', resetTerminalMouseSelection);",
		"window.addEventListener('pagehide', resetTerminalMouseSelection);",
		"document.addEventListener('visibilitychange', function ()",
		"if (document.hidden) {",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("终端脚本缺少鼠标选区自动复制逻辑：%s", snippet)
		}
	}

	// 选区变化回调只负责打标，真正复制必须在 mouseup 后的冒泡阶段统一执行一次。
	start := strings.Index(script, "function handleTerminalSelectionChange(tab)")
	if start < 0 {
		t.Fatalf("缺少选区变化处理函数")
	}
	end := strings.Index(script[start:], "\n  }")
	if end < 0 {
		t.Fatalf("选区变化处理函数结构异常")
	}
	body := script[start : start+end]
	if !strings.Contains(body, "mouseSelectionState.selectionChanged = true;") {
		t.Fatalf("鼠标手势期间应在选区变化回调中打标")
	}
	if strings.Contains(body, "copyTerminalSelectionText") || strings.Contains(body, "writeText") {
		t.Fatalf("选区变化回调不应直接写剪贴板")
	}

	// mouseup 处理必须在 reset 清空共享状态前取出选区变化标记和所属标签，
	// 否则 reset 后读取同一对象的字段会恒为 false，导致自动复制永远不执行。
	mouseUpStart := strings.Index(script, "function handleTerminalMouseUp(event)")
	if mouseUpStart < 0 {
		t.Fatalf("缺少鼠标松开处理函数")
	}
	mouseUpEnd := strings.Index(script[mouseUpStart:], "\n  }\n")
	if mouseUpEnd < 0 {
		t.Fatalf("鼠标松开处理函数结构异常")
	}
	mouseUpBody := script[mouseUpStart : mouseUpStart+mouseUpEnd]
	if strings.Contains(mouseUpBody, "var state = mouseSelectionState") {
		t.Fatalf("鼠标松开处理不应在 reset 后继续读取共享状态引用")
	}
	resetIndex := strings.Index(mouseUpBody, "resetTerminalMouseSelection();")
	selectionChangedIndex := strings.Index(mouseUpBody, "var selectionChanged = mouseSelectionState.selectionChanged;")
	tabIndex := strings.Index(mouseUpBody, "var tab = mouseSelectionState.tab;")
	if resetIndex < 0 || selectionChangedIndex < 0 || tabIndex < 0 {
		t.Fatalf("鼠标松开处理缺少状态保存或清理逻辑")
	}
	if selectionChangedIndex > resetIndex || tabIndex > resetIndex {
		t.Fatalf("鼠标松开处理必须在 reset 前保存 selectionChanged 和 tab")
	}

	// 进入复制模式、切标签、关闭标签与旋转屏幕都需要丢弃待复制手势。
	if count := strings.Count(script, "resetTerminalMouseSelection();"); count < 10 {
		t.Fatalf("鼠标选区中断清理不完整，仅发现 %d 处 resetTerminalMouseSelection 调用", count)
	}
	for _, snippet := range []string{
		"function enterSelectionMode()",
		"function activateTab(tab, focus)",
		"function closeTab(tab)",
		"window.addEventListener('orientationchange', function ()",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("缺少预期的生命周期入口：%s", snippet)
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
