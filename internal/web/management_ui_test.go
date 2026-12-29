package web

import (
	"io/fs"
	"strings"
	"testing"
)

func TestManagementPageToastAndScrollRestoration(t *testing.T) {
	layoutRaw, err := fs.ReadFile(templateFiles, "templates/layout.html")
	if err != nil {
		t.Fatalf("读取管理页布局模板失败：%v", err)
	}
	layout := string(layoutRaw)

	toastIndex := strings.Index(layout, `class="page-toast-region"`)
	mainIndex := strings.Index(layout, `<main class="page">`)
	if toastIndex < 0 || mainIndex < 0 || toastIndex > mainIndex {
		t.Fatalf("悬浮提示区域应位于正文之外且置于正文之前")
	}
	for _, snippet := range []string{
		`class="page-toast page-toast-success"`,
		`class="page-toast page-toast-error"`,
		`data-page-toast`,
		`data-dismiss-toast`,
		`data-toast-dismiss-ms="5000"`,
		`aria-live="polite"`,
	} {
		if !strings.Contains(layout, snippet) {
			t.Fatalf("管理页布局缺少悬浮提示结构：%s", snippet)
		}
	}
	for _, obsolete := range []string{
		`<main class="page">
    {{if .Flash}}`,
		`class="alert alert-success" role="status"`,
		`class="alert alert-error" role="alert"`,
	} {
		if strings.Contains(layout, obsolete) {
			t.Fatalf("管理页消息不应继续渲染在正文顶部：%s", obsolete)
		}
	}

	for _, name := range []string{"templates/server_form.html", "templates/server_account_form.html"} {
		raw, err := fs.ReadFile(templateFiles, name)
		if err != nil {
			t.Fatalf("读取模板失败 %s：%v", name, err)
		}
		if strings.Contains(string(raw), `class="form-error"`) {
			t.Fatalf("模板 %s 不应重复渲染页面级错误提示", name)
		}
	}

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取管理页脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"function saveCurrentScrollPosition()",
		"function restoreSavedScrollPosition()",
		"function removeFlashMessageQueryParam()",
		"function initPageToasts()",
		"window.addEventListener('pagehide', saveCurrentScrollPosition)",
		"window.sessionStorage",
		"window.history.replaceState",
		"url.searchParams.delete('msg')",
		"window.scrollTo(0, y)",
		"data-toast-dismiss-ms",
		"data-dismiss-toast",
		"--app-header-height",
		"prefers-reduced-motion: reduce",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("管理页脚本缺少提示或滚动恢复逻辑：%s", snippet)
		}
	}

	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		".page-toast-region {",
		"position: fixed;",
		"top: calc(var(--app-header-height, 62px) + 12px);",
		"right: max(24px, env(safe-area-inset-right, 0px));",
		"width: min(380px, calc(100vw - 32px));",
		".page-toast-success {",
		".page-toast-error {",
		".page-toast.is-leaving {",
		"@keyframes page-toast-in",
		"@keyframes page-toast-out",
		"@media (max-width: 640px)",
		"prefers-reduced-motion: reduce",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("管理页悬浮提示样式缺少规则：%s", snippet)
		}
	}
}

func TestServerTableCompactDesktopLayout(t *testing.T) {
	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		"@media (min-width: 1181px) {",
		"@media (min-width: 901px) and (max-width: 1180px) {",
		"table-layout: fixed;",
		"grid-template-columns: repeat(12, minmax(0, 1fr));",
		"grid-column: span 4;",
		".row-actions.is-balanced-grid",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("服务器列表响应式样式缺少规则：%s", snippet)
		}
	}

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"function initServerActionLayout()",
		"'(min-width: 901px) and (max-width: 1180px)'",
		"initServerActionLayout();",
		"var compactMaxColumns = 3;",
		"var wideMaxColumns = 4;",
		"Math.ceil(itemCount / maxColumns)",
		"Math.floor(itemCount / rowCount)",
		"row.classList.add('is-balanced-grid');",
		"row.classList.remove('is-balanced-grid');",
		"items[itemIndex].style.gridColumn = 'span ' + span;",
		"item.style.gridColumn = '';",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("服务器列表操作按钮布局脚本缺少逻辑：%s", snippet)
		}
	}
}

// TestServerGroupHeaderStickyWithoutMask 验证服务器分组标题吸顶生效且完全无遮罩，
// 只显示选框、胶囊与重命名笔，滚过的分组自动离开不残留。
func TestServerGroupHeaderStickyWithoutMask(t *testing.T) {
	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	requireCSSRule(t, css, ".server-table-card.table-card",
		"background: transparent;",
		"border: 0;",
		"box-shadow: none;",
	)
	requireCSSRule(t, css, ".server-group-row td",
		"background: transparent;",
		"border-top: none;",
	)
	requireCSSRule(t, css, ".server-group-head",
		"display: inline-flex;",
		"gap: 6px;",
		"background: transparent;",
		"pointer-events: auto;",
	)
	requireCSSRule(t, css, ".server-table-card #server-table tbody.server-group tr.server-group-row.is-stuck td",
		"position: sticky;",
		"top: calc(var(--app-header-height, 62px) + var(--list-bar-height, 58px) + var(--list-thead-height, 44px));",
		"z-index: 9;",
		"background: transparent;",
		"box-shadow: none;",
		"pointer-events: none;",
	)
	requireCSSRule(t, css, "#server-table tbody.server-group tr.server-group-row.is-stuck",
		"position: sticky;",
		"top: calc(var(--app-header-height, 62px) + var(--list-bar-height, 58px));",
		"z-index: 9;",
		"pointer-events: none;",
	)
	requireCSSRule(t, css, "#server-table tbody.server-group tr.server-group-row.is-stuck td",
		"background: transparent;",
		"border-top: none;",
		"box-shadow: none;",
	)
	// 与项目页分组标题共用同一套重命名笔按钮样式：透明幽灵按钮、悬浮只变色、固定 26px，
	// 不再有项目页双类覆盖或窄屏 34px 放大规则。
	requireCSSRule(t, css, ".server-group-rename-button",
		"width: 26px;",
		"height: 26px;",
		"border: none;",
		"background: transparent;",
		"box-shadow: none;",
		"color: var(--muted);",
	)
	requireCSSRule(t, css, ".server-group-rename-button:hover",
		"background: transparent;",
		"color: var(--primary);",
	)
	for _, body := range findCSSRuleBodies(css, ".server-group-rename-button") {
		if strings.Contains(body, "width: 34px") {
			t.Fatalf("重命名按钮不应再放大到 34px，应与项目页保持一致：%s", body)
		}
	}
	if strings.Contains(css, ".project-group .project-group-rename-button") {
		t.Fatalf("项目页重命名按钮应直接复用 .server-group-rename-button 样式，不再保留重复覆盖规则")
	}
	// 移动端分组标题左侧与条目卡片内复选框对齐，重命名笔保留 26px 视觉但用伪元素扩大热区。
	requireCSSRule(t, css, "#server-table .server-group-row td",
		"display: block;",
		"padding: 4px 14px 0 25px;",
	)
	requireCSSRule(t, css, ".server-group-rename-button::after",
		"content: \"\";",
		"position: absolute;",
		"inset: -4px;",
	)
	// 未标记 .is-stuck 的分组标题不能吸顶，否则所有滚过的分组标题都会堆在顶部重叠。
	for _, selector := range []string{
		"#server-table tbody.server-group tr.server-group-row",
		"#server-table tbody.server-group tr.server-group-row td",
		".server-table-card #server-table tbody.server-group tr.server-group-row td",
	} {
		for _, body := range findCSSRuleBodies(css, selector) {
			if strings.Contains(body, "position: sticky") {
				t.Fatalf("普通分组标题不应默认吸顶，只允许当前分组 .is-stuck 吸顶：%s => %s", selector, body)
			}
		}
	}
	requireCSSRule(t, css, ".server-table-card #server-table thead th",
		"background: var(--surface);",
		"border-top: 1px solid var(--border);",
		"border-bottom: 1px solid var(--border);",
	)
	requireCSSRule(t, css, "#server-table tr.server-row",
		"margin: 0 10px 8px;",
		"border: 1px solid var(--border);",
		"border-radius: 12px;",
	)
	requireCSSRule(t, css, ".server-group-pill",
		"height: 26px;",
		"background: var(--primary-soft);",
		"border-radius: 999px;",
	)

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"function initServerGroupStickyHeaders()",
		"headerRow.classList.toggle('is-stuck', group === activeGroup);",
		"var syncServerGroupSticky = initServerGroupStickyHeaders();",
		"syncServerGroupSticky();",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("服务器分组标题吸顶脚本缺少单一当前分组逻辑：%s", snippet)
		}
	}
	// 条目应像项目页一样自然从标题后方穿过，不再用 clip-path 整行裁剪。
	for _, snippet := range []string{"clipPath", "clearClippedRows", "inset("} {
		if strings.Contains(script, snippet) {
			t.Fatalf("服务器分组标题吸顶脚本不应再裁剪条目：%s", snippet)
		}
	}
}

// TestServerGroupSearchFilterLayout 验证服务器搜索过滤后隐藏空分组，
// 并通过显式 class 为首尾可见分组应用圆角与间距，桌面端同样不回归。
func TestServerGroupSearchFilterLayout(t *testing.T) {
	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	requireCSSRule(t, css, "[hidden]", "display: none !important;")
	requireCSSRule(t, css, "#server-table tbody.server-group.is-first-visible", "margin-top: 0;")
	requireCSSRule(t, css, ".server-table-card #server-table", "border-spacing: 0 8px;")
	requireCSSRule(t, css, ".server-table-card #server-table tbody tr.server-row > td:first-child",
		"border-top-left-radius: 12px;",
		"border-bottom-left-radius: 12px;",
	)
	requireCSSRule(t, css, ".server-table-card #server-table tbody tr.server-row > td:last-child",
		"border-top-right-radius: 12px;",
		"border-bottom-right-radius: 12px;",
	)
	requireCSSRule(t, css, ".server-group-pill",
		"background: var(--primary-soft);",
		"border-radius: 999px;",
	)

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"var syncServerGroupVisibility = function ()",
		"group.hidden = !group.querySelector('tr.server-row:not([hidden])');",
		"syncServerGroupVisibility();",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("服务器搜索过滤后的分组可见性同步脚本缺少逻辑：%s", snippet)
		}
	}
	if strings.Count(script, "syncServerGroupVisibility();") < 2 {
		t.Fatalf("分组可见性同步应在初始化与搜索过滤后都执行")
	}
	syncBody := extractJSFunctionBody(t, script, "var syncServerGroupVisibility = function ()")
	for _, snippet := range []string{
		"header.hidden = !hasVisibleRow;",
		"group.classList.remove('is-first-visible');",
		"firstVisibleGroup.classList.add('is-first-visible');",
	} {
		if !strings.Contains(syncBody, snippet) {
			t.Fatalf("服务器搜索过滤后的分组可见性同步逻辑缺失：%s", snippet)
		}
	}
	// 条目圆角改由每行独立卡片承担后，不再需要维护末组/末行的 is-last-visible。
	if strings.Contains(script, "is-last-visible") {
		t.Fatalf("不再使用 is-last-visible 标记，应已清理")
	}
}

func TestServerGroupNavInteractionAndPositioning(t *testing.T) {
	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		"--server-group-nav-bottom",
		"--server-group-nav-max-height",
		"--server-group-nav-left",
		".server-group-nav.is-horizontally-positioned {",
		"width: fit-content;",
		"min-width: min(112px, calc(100vw - 36px));",
		"max-width: min(240px, calc(100vw - 36px));",
		"--safe-area-left: max(18px, env(safe-area-inset-left, 0px));",
		"--safe-area-right: max(18px, env(safe-area-inset-right, 0px));",
		"scrollbar-width: none;",
		"overscroll-behavior: contain;",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("分组导航样式缺少自适应宽度或动态定位规则：%s", snippet)
		}
	}
	requireCSSRule(t, css, ".server-group-nav::-webkit-scrollbar", "display: none;")

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"'(max-width: 900px)'",
		"var groupNavMobileMode = isMobileGroupNav();",
		"var positionGroupNav = function ()",
		"document.querySelector(options.fabStackSelector)",
		"groupNav.style.setProperty('--server-group-nav-bottom'",
		"groupNav.style.setProperty('--server-group-nav-max-height'",
		"var readSafeAreaInset = function (property, fallback)",
		"groupNav.getBoundingClientRect().width",
		"var getGroupNavTopBoundary = function ()",
		"var topBoundary = getGroupNavTopBoundary() + 8;",
		"var maxLeft = viewportWidth - safeRight - panelWidth;",
		"var alignedLeft = Math.min(stackRect.left, maxLeft);",
		"groupNav.style.setProperty('--server-group-nav-left'",
		"groupNav.classList.add('is-horizontally-positioned')",
		"groupNavPositionObserver.observe(groupNav)",
		"if (!isMobileGroupNav() || !groupNav.classList.contains('is-open'))",
		"!isMobileGroupNav() || event.key !== 'Escape'",
		"if (nowMobile !== groupNavMobileMode)",
		"var groupNavPositionObserver = new ResizeObserver(function ()",
		"var keepActiveItemVisible = function (item)",
		"if (activeChanged) {",
		"keepActiveItemVisible(activeItem);",
		"if (target && target.getBoundingClientRect().top <= stickyOffset + 1)",
		"navId: 'project-group-nav'",
		"toggleId: 'project-group-nav-toggle'",
		"groupSelector: '#project-groups .project-group'",
		"fabStackSelector: '.fab-stack'",
		"commandBarSelector: '#project-command-bar'",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("分组导航脚本缺少布局或定位逻辑：%s", snippet)
		}
	}
	if strings.Contains(script, "atPageBottom") {
		t.Fatalf("分组导航不应在页面底部强行高亮最后一个分组")
	}
	if strings.Contains(script, "group-nav-tail-space") || strings.Contains(css, "group-nav-tail-space") {
		t.Fatalf("分组导航不应通过增加页面底部留白让末尾分组滚到吸顶线")
	}
	if strings.Contains(script, "(min-width: 1600px)") {
		t.Fatalf("分组导航不应再按 1600px 宽屏断点控制默认展开")
	}
}

func TestFloatingStackWideScreenAlignment(t *testing.T) {
	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		"var(--fab-stack-right-offset, 0px)",
		"right: max(18px, env(safe-area-inset-right), var(--fab-stack-right-offset, 0px));",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("右下角悬浮按钮样式缺少宽屏对齐规则：%s", snippet)
		}
	}
	// 悬浮按钮组与分组导航面板必须使用同一右侧偏移，避免展开时分居两处。
	if strings.Count(css, "var(--fab-stack-right-offset, 0px)") < 2 {
		t.Fatalf("悬浮按钮组与分组导航面板应共用宽屏右侧偏移变量")
	}

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"function initFloatingStackOffset()",
		"initFloatingStackOffset();",
		"document.querySelector('.page')",
		"document.querySelector('.server-fab-stack, .fab-stack')",
		"function resolveFloatingStackGap(viewportWidth, pageWidth)",
		"var minGap = 24;",
		"var maxGap = 48;",
		"var sideSpace = Math.max(0, (viewportWidth - pageWidth) / 2);",
		"return Math.min(maxGap, minGap + sideSpace * 0.035);",
		"var pageRect = page.getBoundingClientRect();",
		"var contentRight = pageRect.right - paddingRight;",
		"var contentGap = resolveFloatingStackGap(viewportWidth, pageRect.width);",
		"document.documentElement.clientWidth",
		"var fabSize = 46;",
		"var minViewportOffset = 18;",
		"rootStyle.setProperty('--fab-stack-right-offset', rightValue);",
		"new ResizeObserver(syncOffset).observe(page)",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("右下角悬浮按钮脚本缺少宽屏对齐逻辑：%s", snippet)
		}
	}
}

func TestFloatingStackLargeScreenVerticalOffset(t *testing.T) {
	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		"--safe-area-bottom: max(18px, env(safe-area-inset-bottom, 0px));",
		"bottom: max(var(--safe-area-bottom), var(--fab-stack-bottom-offset, 0px));",
		"padding-bottom: calc(max(var(--safe-area-bottom), var(--fab-stack-bottom-offset, 0px)) + 86px);",
		"padding-bottom: calc(max(var(--safe-area-bottom), var(--fab-stack-bottom-offset, 0px)) + 78px);",
		"calc(max(var(--safe-area-bottom), var(--fab-stack-bottom-offset, 0px)) + 168px)",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("大屏悬浮按钮样式缺少纵向偏移或底部留白规则：%s", snippet)
		}
	}
	// 悬浮按钮组、分组导航兜底位置和正文底部留白必须共用同一纵向偏移变量。
	if strings.Count(css, "var(--fab-stack-bottom-offset, 0px)") < 4 {
		t.Fatalf("悬浮按钮、分组导航与正文留白应共用大屏纵向偏移变量")
	}

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"function clampUnit(value)",
		"function resolveFloatingStackBottomOffset(viewportWidth, viewportHeight)",
		"var minOffset = 18;",
		"var maxOffset = 144;",
		"var widthProgress = clampUnit((viewportWidth - 1440) / (1920 - 1440));",
		"var heightProgress = clampUnit((viewportHeight - 900) / (2160 - 900));",
		"var progress = Math.min(widthProgress, heightProgress);",
		"return minOffset + progress * (maxOffset - minOffset);",
		"var viewportHeight = document.documentElement.clientHeight || window.innerHeight || 0;",
		"var bottomOffset = Math.round(resolveFloatingStackBottomOffset(viewportWidth, viewportHeight));",
		"rootStyle.setProperty('--fab-stack-bottom-offset', bottomValue);",
		"document.dispatchEvent(new Event('floating-stack-offset-change'));",
		"document.addEventListener('floating-stack-offset-change', positionGroupNav);",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("右下角悬浮按钮脚本缺少大屏纵向偏移或面板同步逻辑：%s", snippet)
		}
	}
}
