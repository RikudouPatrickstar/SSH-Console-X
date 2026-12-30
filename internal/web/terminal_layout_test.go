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
		"function pasteTextIntoTab(tab, text, options)",
		"function openTerminalPasteDialog(tab, options)",
		"function pasteFromClipboard(options)",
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
		"if (selectionState.active || event.pointerType !== 'mouse')",
		"if (event.button === 0) {",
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

func TestTerminalMouseRightClickPaste(t *testing.T) {
	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/terminal.js")
	if err != nil {
		t.Fatalf("读取终端脚本失败：%v", err)
	}
	script := string(scriptRaw)

	for _, snippet := range []string{
		"var mouseContextMenuState = {",
		"function resetTerminalMouseContextMenu()",
		"function canUseTerminalDirectRightClickPaste()",
		"if (rightClickDirectPasteUnavailable || !window.isSecureContext)",
		"typeof clipboard.readText !== 'function'",
		"window.setTimeout(resetTerminalMouseContextMenu, 2000)",
		"function pasteTerminalClipboardPromise(tab, readPromise, requestId, options)",
		"clipboardPromise.catch(function () {})",
		"rightClickDirectPasteUnavailable = true;",
		"无法读取剪贴板，下次右键将显示浏览器菜单",
		"function handleTerminalContextMenu(event)",
		"if (selectionState.active) {",
		"event.preventDefault();",
		"event.stopPropagation();",
		"pasteTerminalClipboardPromise(tab, clipboardPromise, requestId, { focusTerminal: true });",
		"els.panesEl.addEventListener('contextmenu', handleTerminalContextMenu, true);",
		"window.addEventListener('keydown', resetTerminalMouseContextMenu, true);",
		"mouseContextMenuState && mouseContextMenuState.pending",
		"var pasteDialogFocusTerminal = false;",
		"pasteDialogFocusTerminal = Boolean(options.focusTerminal);",
		"var focusTerminal = pasteDialogFocusTerminal;",
		"pasteTextIntoTab(tab, text, { focusTerminal: focusTerminal });",
		"if (options.focusTerminal && !tab.closed && tab === app.activeTab && tab.terminal)",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("终端脚本缺少鼠标右键粘贴逻辑：%s", snippet)
		}
	}

	// 右键只在真实鼠标按下活动终端屏幕后建立状态，触摸与复制模式不会进入该流程。
	pointerStart := strings.Index(script, "function handleTerminalMousePointerDown(event)")
	if pointerStart < 0 {
		t.Fatalf("缺少鼠标按下处理函数")
	}
	pointerEnd := strings.Index(script[pointerStart:], "\n  }\n")
	if pointerEnd < 0 {
		t.Fatalf("鼠标按下处理函数结构异常")
	}
	pointerBody := script[pointerStart : pointerStart+pointerEnd]
	for _, snippet := range []string{
		"if (selectionState.active || event.pointerType !== 'mouse')",
		"if (event.button === 0) {",
		"if (event.button !== 2) {",
		"if (!canUseTerminalDirectRightClickPaste()) {",
		"clipboardPromise = navigator.clipboard.readText();",
		"mouseContextMenuState.pending = true;",
		"mouseContextMenuState.tab = tab;",
		"screenEl.contains(event.target)",
	} {
		if !strings.Contains(pointerBody, snippet) {
			t.Fatalf("鼠标按下处理缺少右键手势隔离、目标校验或能力判断：%s", snippet)
		}
	}
	guardIndex := strings.Index(pointerBody, "if (selectionState.active || event.pointerType !== 'mouse')")
	leftButtonIndex := strings.Index(pointerBody, "if (event.button === 0) {")
	rightButtonIndex := strings.Index(pointerBody, "if (event.button !== 2) {")
	capabilityIndex := strings.Index(pointerBody, "if (!canUseTerminalDirectRightClickPaste()) {")
	readIndex := strings.Index(pointerBody, "clipboardPromise = navigator.clipboard.readText();")
	pendingIndex := strings.Index(pointerBody, "mouseContextMenuState.pending = true;")
	if guardIndex < 0 || leftButtonIndex < 0 || rightButtonIndex < 0 || capabilityIndex < 0 || readIndex < 0 || pendingIndex < 0 ||
		guardIndex > leftButtonIndex || guardIndex > rightButtonIndex || rightButtonIndex > capabilityIndex ||
		capabilityIndex > readIndex || readIndex > pendingIndex {
		t.Fatalf("必须先确认真实鼠标与右键、支持直接读取剪贴板，并在 pointerdown 发起读取后才能建立右键粘贴状态")
	}

	// 公网 HTTP 等不可直接读取剪贴板的场景必须放行 contextmenu，让 xterm 与浏览器原生菜单处理。
	contextStart := strings.Index(script, "function handleTerminalContextMenu(event)")
	if contextStart < 0 {
		t.Fatalf("缺少右键菜单处理函数")
	}
	contextEnd := strings.Index(script[contextStart:], "\n  }\n")
	if contextEnd < 0 {
		t.Fatalf("右键菜单处理函数结构异常")
	}
	contextBody := script[contextStart : contextStart+contextEnd]
	pendingCheckIndex := strings.Index(contextBody, "if (!mouseContextMenuState.pending) {")
	if pendingCheckIndex < 0 {
		t.Fatalf("右键菜单处理必须先判断是否由可接管的手势建立状态")
	}
	if strings.Contains(contextBody, "var state = mouseContextMenuState") {
		t.Fatalf("右键菜单处理不应在 reset 后继续读取共享状态引用")
	}
	tabIndex := strings.Index(contextBody, "var tab = mouseContextMenuState.tab;")
	if tabIndex < 0 {
		t.Fatalf("右键菜单处理必须在 reset 前保存所属标签")
	}
	mainBody := contextBody[tabIndex:]
	resetIndex := strings.Index(mainBody, "resetTerminalMouseContextMenu();")
	preventIndex := strings.Index(mainBody, "event.preventDefault();")
	stopIndex := strings.Index(mainBody, "event.stopPropagation();")
	pasteIndex := strings.Index(mainBody, "pasteTerminalClipboardPromise(tab, clipboardPromise, requestId, { focusTerminal: true });")
	if resetIndex < 0 || preventIndex < 0 || stopIndex < 0 || pasteIndex < 0 ||
		preventIndex > pasteIndex || stopIndex > pasteIndex || resetIndex > pasteIndex {
		t.Fatalf("右键粘贴必须先保存标签并清理状态，再阻止默认菜单与事件传播后执行粘贴")
	}
	for _, forbidden := range []string{"writeText", "execCommand", "readText", "clearSelection", "openTerminalPasteDialog"} {
		if strings.Contains(contextBody, forbidden) {
			t.Fatalf("右键菜单处理应复用现有粘贴链路且不弹移动端粘贴框，不应直接操作剪贴板或选区：%s", forbidden)
		}
	}

	// 右键直接粘贴读取失败时只提示并切换到原生菜单，不再打开移动端粘贴弹窗。
	promiseStart := strings.Index(script, "function pasteTerminalClipboardPromise(tab, readPromise, requestId, options)")
	if promiseStart < 0 {
		t.Fatalf("缺少右键剪贴板结果处理函数")
	}
	promiseEnd := strings.Index(script[promiseStart:], "\n  }\n")
	if promiseEnd < 0 {
		t.Fatalf("右键剪贴板结果处理函数结构异常")
	}
	promiseBody := script[promiseStart : promiseStart+promiseEnd]
	if strings.Contains(promiseBody, "openTerminalPasteDialog") || strings.Contains(promiseBody, "readText") {
		t.Fatalf("右键剪贴板结果处理不应打开移动端粘贴框或重复读取剪贴板")
	}
	if !strings.Contains(promiseBody, "rightClickDirectPasteUnavailable = true;") ||
		!strings.Contains(promiseBody, "showTerminalMobileToast('无法读取剪贴板，下次右键将显示浏览器菜单')") {
		t.Fatalf("右键读取失败后应提示并切换为浏览器原生右键菜单")
	}

	// 左键与右键状态共享生命周期清理，失焦、切标签、布局变化等入口都会清除残留手势。
	selectionResetStart := strings.Index(script, "function resetTerminalMouseSelection()")
	if selectionResetStart < 0 {
		t.Fatalf("缺少鼠标选区清理函数")
	}
	selectionResetEnd := strings.Index(script[selectionResetStart:], "\n  }\n")
	if selectionResetEnd < 0 {
		t.Fatalf("鼠标选区清理函数结构异常")
	}
	if !strings.Contains(script[selectionResetStart:selectionResetStart+selectionResetEnd], "resetTerminalMouseContextMenu();") {
		t.Fatalf("鼠标选区清理应同时清理右键粘贴状态")
	}
}

func TestTerminalInputTouchesSessionWithThrottle(t *testing.T) {
	utilsRaw, err := fs.ReadFile(staticFiles, "static/js/terminal-utils.js")
	if err != nil {
		t.Fatalf("读取终端工具脚本失败：%v", err)
	}
	utils := string(utilsRaw)
	for _, snippet := range []string{
		"var SESSION_TOUCH_INTERVAL_MS = 60 * 1000;",
		"var lastSessionTouchAt = 0;",
		"function touchSessionIfNeeded()",
		"fetch('/api/session/touch'",
		"cache: 'no-store'",
		".catch(function () {})",
	} {
		if !strings.Contains(utils, snippet) {
			t.Fatalf("终端工具脚本缺少会话续期或节流逻辑：%s", snippet)
		}
	}

	// 续期调用必须位于发送 input 消息的入口，且节流时间戳在发起请求前更新。
	sendInputBody := extractJSFunctionBody(t, utils, "function sendInput(tab, data)")
	if !strings.Contains(sendInputBody, "touchSessionIfNeeded();") ||
		!strings.Contains(sendInputBody, "sendJSON(tab, { type: 'input', data: data });") {
		t.Fatalf("发送终端输入时应触发会话续期：%s", sendInputBody)
	}
	touchBody := extractJSFunctionBody(t, utils, "function touchSessionIfNeeded()")
	timestampIndex := strings.Index(touchBody, "lastSessionTouchAt = now;")
	fetchIndex := strings.Index(touchBody, "fetch('/api/session/touch'")
	if timestampIndex < 0 || fetchIndex < 0 || timestampIndex > fetchIndex {
		t.Fatalf("会话续期应先更新节流时间戳再发起请求：%s", touchBody)
	}

	// 续期请求只能出现在终端输入链路，不应进入输出、目录刷新或文件上传脚本。
	for _, name := range []string{"static/js/terminal.js", "static/js/terminal-files.js", "static/js/terminal-upload.js"} {
		raw, err := fs.ReadFile(staticFiles, name)
		if err != nil {
			t.Fatalf("读取脚本 %s 失败：%v", name, err)
		}
		if strings.Contains(string(raw), "/api/session/touch") {
			t.Fatalf("会话续期请求不应出现在 %s 的输出、目录刷新或文件路径中", name)
		}
	}
}

func TestTerminalCSRFTokenWiring(t *testing.T) {
	templateRaw, err := fs.ReadFile(templateFiles, "templates/terminal.html")
	if err != nil {
		t.Fatalf("读取终端模板失败：%v", err)
	}
	template := string(templateRaw)
	for _, snippet := range []string{
		`data-csrf="{{.CSRF}}"`,
		`data-terminal-session="{{.Session}}"`,
		`data-terminal-csrf="{{.CSRF}}"`,
	} {
		if !strings.Contains(template, snippet) {
			t.Fatalf("终端模板缺少 CSRF 相关属性：%s", snippet)
		}
	}

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/terminal.js")
	if err != nil {
		t.Fatalf("读取终端脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"var csrfToken = page.getAttribute('data-csrf') || '';",
		"var csrfToken = meta.getAttribute('data-terminal-csrf') || '';",
		"csrfToken: csrfToken,",
		"'&csrf=' + encodeURIComponent(tab.csrfToken)",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("终端脚本缺少标签 CSRF 绑定片段：%s", snippet)
		}
	}

	uploadRaw, err := fs.ReadFile(staticFiles, "static/js/terminal-upload.js")
	if err != nil {
		t.Fatalf("读取上传脚本失败：%v", err)
	}
	upload := string(uploadRaw)
	if !strings.Contains(upload, "xhr.setRequestHeader('X-CSRF-Token', tab.csrfToken || '');") {
		t.Fatal("上传请求应使用当前标签的 CSRF 令牌")
	}
	if strings.Contains(upload, "app.csrfToken") {
		t.Fatal("上传请求不应再使用页面级 CSRF 令牌")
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

func TestTerminalMobileKeyboardViewportBottomAnchor(t *testing.T) {
	raw, err := fs.ReadFile(staticFiles, "static/js/terminal.js")
	if err != nil {
		t.Fatalf("读取终端脚本失败：%v", err)
	}
	script := string(raw)

	for _, snippet := range []string{
		"var appliedViewportHeight = 0;",
		"var viewportTransition = null;",
		"function captureViewportTransition()",
		"function clearViewportTransition()",
		"function markViewportUserScroll()",
		"function handleTerminalViewportScroll(event)",
		"function scheduleViewportSettle(tab, transition)",
		"captureViewportTransition();",
		"var wasAtBottom = transition ? transition.atBottom : terminalIsAtBottom(tab);",
		"transition.fittedHeight = appliedViewportHeight;",
		"scheduleViewportSettle(tab, transition);",
		"if (transition.atBottom) {",
		"restoreTerminalBottom(tab);",
		"els.panesEl.addEventListener('scroll', handleTerminalViewportScroll, true);",
		"els.panesEl.addEventListener('wheel', markViewportUserScroll, { passive: true });",
		"if (updateTerminalViewportHeight()) {",
		"scheduleFit();",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("终端脚本缺少键盘视口底部锚定逻辑：%s", snippet)
		}
	}
	if strings.Contains(script, "event.pointerType === 'mouse' && target && target.classList && target.classList.contains('xterm-viewport')") {
		t.Fatalf("不应仅凭 pointerdown 将终端标记为用户滚动")
	}
	if strings.Contains(script, "viewportTransition.height") || strings.Contains(script, "height: nextHeight") {
		t.Fatalf("视口过渡状态不应保留未被读取的目标高度字段")
	}

	// 必须先捕获底部锚点再写入新的 CSS 高度，避免浏览器夹紧 scrollTop 后误判。
	updateBody := extractJSFunctionBody(t, script, "var updateTerminalViewportHeight = function ()")
	captureIndex := strings.Index(updateBody, "captureViewportTransition();")
	applyIndex := strings.Index(updateBody, "appliedViewportHeight = nextHeight;")
	setIndex := strings.Index(updateBody, "style.setProperty('--terminal-viewport-height', nextHeight + 'px')")
	if captureIndex < 0 || applyIndex < 0 || setIndex < 0 || captureIndex > applyIndex || applyIndex > setIndex {
		t.Fatalf("更新视口高度前必须先捕获底部锚点，再更新已应用高度和 CSS 变量")
	}

	clearBody := extractJSFunctionBody(t, script, "function clearViewportTransition()")
	for _, snippet := range []string{
		"window.clearTimeout(viewportTransition.settleTimer);",
		"window.clearTimeout(viewportTransition.userScrollTimer);",
		"viewportTransition = null;",
	} {
		if !strings.Contains(clearBody, snippet) {
			t.Fatalf("清理视口过渡状态时应释放定时器并置空状态：%s", snippet)
		}
	}

	fitBody := extractJSFunctionBody(t, script, "function fitAndResize(tab)")
	if strings.Contains(fitBody, "var wasAtBottom = terminalIsAtBottom(tab);") {
		t.Fatalf("视口过渡期间 fit 不应重新读取可能已被夹紧的 viewportY")
	}
	anchorIndex := strings.Index(fitBody, "transition ? transition.atBottom : terminalIsAtBottom(tab)")
	fitCallIndex := strings.Index(fitBody, "tab.fitAddon.fit();")
	restoreIndex := strings.Index(fitBody, "restoreTerminalBottom(tab);")
	if anchorIndex < 0 || fitCallIndex < 0 || restoreIndex < 0 || anchorIndex > fitCallIndex || fitCallIndex > restoreIndex {
		t.Fatalf("fit 必须先确定底部锚点，再执行 fit 并恢复底部")
	}
	catchIndex := strings.Index(fitBody, "} catch (error) {")
	if catchIndex < 0 || !strings.Contains(fitBody[catchIndex:], "clearViewportTransition();") {
		t.Fatalf("fit 异常时应清理视口过渡状态")
	}
	if strings.Count(fitBody, "clearViewportTransition();") < 2 {
		t.Fatalf("fit 提前返回与异常路径都应清理视口过渡状态")
	}

	// 用户手势只有伴随实际 scrollTop 变化时才更新底部锚点，未滚动时由短时计时器清理。
	markBody := extractJSFunctionBody(t, script, "function markViewportUserScroll()")
	for _, snippet := range []string{
		"if (!transition.userScrolled) {",
		"transition.userScrollTop = viewport.scrollTop;",
		"window.setTimeout(function () {",
		"transition.userScrolled = false;",
	} {
		if !strings.Contains(markBody, snippet) {
			t.Fatalf("记录用户滚动意图时应保存基线并启动清理计时器：%s", snippet)
		}
	}
	if strings.Contains(markBody, "transition.atBottom") {
		t.Fatalf("仅记录滚动意图时不应直接改写底部锚点")
	}
	handleBody := extractJSFunctionBody(t, script, "function handleTerminalViewportScroll(event)")
	for _, snippet := range []string{
		"scrollTop === transition.userScrollTop",
		"transition.userScrollTop = scrollTop;",
		"transition.atBottom = terminalIsAtBottom(tab);",
		"transition.userScrolled = false;",
	} {
		if !strings.Contains(handleBody, snippet) {
			t.Fatalf("终端滚动事件处理缺少位置变化校验或清理逻辑：%s", snippet)
		}
	}

	// 用户主动滚动历史后，收起输入法只做窗口校正，不能无条件把终端拉回底部。
	settleBody := extractJSFunctionBody(t, script, "function scheduleViewportSettle(tab, transition)")
	if !strings.Contains(settleBody, "if (transition.atBottom) {") ||
		strings.Count(settleBody, "restoreTerminalBottom(tab);") != 1 {
		t.Fatalf("延迟校正只能在底部锚点仍然有效时重新贴底")
	}
}
