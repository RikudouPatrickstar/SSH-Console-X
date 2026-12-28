package web

import (
	"io/fs"
	"strings"
	"testing"
)

// TestProjectGroupUIStaticAssets 验证项目分组页面、排序偏好与悬浮导航的静态实现。
func TestProjectGroupUIStaticAssets(t *testing.T) {
	templateRaw, err := fs.ReadFile(templateFiles, "templates/projects.html")
	if err != nil {
		t.Fatalf("读取项目列表模板失败：%v", err)
	}
	template := string(templateRaw)
	for _, snippet := range []string{
		`data-project-sort`,
		`id="project-sort-button"`,
		`id="project-sort-menu"`,
		`data-sort-value="created_asc"`,
		`data-sort-value="name_desc"`,
		`data-sort-value="servers_desc"`,
		`class="project-groups" id="project-groups"`,
		`class="project-group" data-project-group="{{$group.Name}}"`,
		`class="project-group-name"`,
		`server-group-rename-button project-group-rename-button`,
		`action="/projects/groups/rename"`,
		`id="project-group-nav"`,
		`id="project-group-nav-toggle"`,
		`data-project-created-at="{{.CreatedAt.UnixMilli}}"`,
		`data-project-server-count="{{len .Servers}}"`,
		`class="list-command-actions project-command-actions"`,
		`class="fab-add-wrap" data-project-add`,
		`class="fab fab-add" id="project-add-button"`,
		`id="project-add-menu"`,
		`role="menu"`,
		`class="fab-menu-item"`,
		`data-open-dialog="project-import-dialog"`,
	} {
		if !strings.Contains(template, snippet) {
			t.Fatalf("项目列表模板缺少分组或排序结构：%s", snippet)
		}
	}
	if strings.Contains(template, `class="page-actions list-command-actions"`) {
		t.Fatalf("项目命令栏不应再直接放置导入与新增项目按钮")
	}
	if strings.Count(template, `data-open-dialog="project-import-dialog"`) != 2 {
		t.Fatalf("导入入口应只保留在空状态卡片与悬浮新增菜单中")
	}

	formRaw, err := fs.ReadFile(templateFiles, "templates/project_form.html")
	if err != nil {
		t.Fatalf("读取项目表单模板失败：%v", err)
	}
	form := string(formRaw)
	for _, snippet := range []string{
		`id="project-group"`,
		`name="group"`,
		`data-group-combobox`,
		`data-group-input`,
		`data-group-toggle`,
		`data-group-menu`,
		`id="project-group-options"`,
		`data-group-option="{{.}}"`,
		`可选，留空或填写“未分组”将归入未分组。`,
	} {
		if !strings.Contains(form, snippet) {
			t.Fatalf("项目表单缺少分组组合框或提示：%s", snippet)
		}
	}
	if strings.Contains(form, "<datalist") || strings.Contains(form, `list="`) {
		t.Fatalf("项目表单不应继续使用原生 datalist 下拉框")
	}

	serverFormRaw, err := fs.ReadFile(templateFiles, "templates/server_form.html")
	if err != nil {
		t.Fatalf("读取服务器表单模板失败：%v", err)
	}
	serverForm := string(serverFormRaw)
	for _, snippet := range []string{
		`id="server-group"`,
		`name="group"`,
		`data-group-combobox`,
		`id="server-group-options"`,
		`data-group-option="{{.}}"`,
		`可选，留空或填写“未分组”将归入未分组。`,
	} {
		if !strings.Contains(serverForm, snippet) {
			t.Fatalf("服务器表单缺少分组组合框或提示：%s", snippet)
		}
	}

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"var initGroupNav = function (options)",
		"navId: 'server-group-nav'",
		"navId: 'project-group-nav'",
		"groupSelector: '#project-groups .project-group'",
		"var projectSortStorageKey = 'ssh-console-x.project-sort';",
		"new Intl.Collator('zh-CN', { numeric: true, sensitivity: 'variant' })",
		"var projectSortComparators = {",
		"var readStoredProjectSort = function ()",
		"var saveProjectSort = function (value)",
		"var applyProjectSort = function (mode)",
		"grid.appendChild(entry.card);",
		"bindCardSearch('project-search', '#project-groups .project-card'",
		"group.hidden = !group.querySelector('.project-card:not([hidden])');",
		"syncProjectGroupNav();",
		"window.localStorage.getItem(projectSortStorageKey)",
		"window.localStorage.setItem(projectSortStorageKey, value)",
		"var projectSortLabels = {",
		"projectSortButton.addEventListener('keydown'",
		"closeProjectSortMenu();",
		"selectProjectSortOption(projectSortOptions[projectSortActiveIndex])",
		"function initGroupComboboxes()",
		"initGroupComboboxes();",
		"document.querySelectorAll('[data-group-combobox]')",
		"data-group-option",
		"event.key === 'ArrowDown'",
		"event.key === 'ArrowUp'",
		"event.key === 'Escape'",
		"var initProjectAddMenu = function ()",
		"var addMenuOpen = false;",
		"document.dispatchEvent(new CustomEvent('floating-panel-open'",
		"document.addEventListener('floating-panel-open'",
		"initProjectAddMenu();",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("项目分组脚本缺少逻辑：%s", snippet)
		}
	}

	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		".project-groups {",
		"gap: 30px;",
		".project-group[hidden] {",
		".project-group-head {",
		".project-group-name {",
		".project-group .project-group-rename-button {",
		"margin-left: 0;",
		".project-sort {",
		".project-sort-button {",
		".project-sort-menu {",
		".project-sort-option {",
		".project-sort-option[aria-selected=\"true\"]::after {",
		".group-combobox {",
		".group-combobox-toggle {",
		".group-combobox-menu {",
		".group-combobox-option {",
		".group-combobox-option[hidden] {",
		"body:has(.fab-stack .server-fab-nav) .page {",
		".fab-add-wrap {",
		".fab-menu {",
		".fab-menu[hidden] {",
		".fab-menu-item {",
		"body:has(.fab-stack .fab-add) .page {",
		"body:has(.fab-stack .fab-add):has(.fab-stack .server-fab-nav) .page {",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("项目分组样式缺少规则：%s", snippet)
		}
	}
	requireCSSRule(t, css, ".project-sort-menu",
		"position: absolute;",
		"top: calc(100% + 6px);",
		"right: 0;",
		"left: auto;",
	)
}

// TestCustomSelectButtonComboboxRole 验证原生 select 渐进增强后的自定义下拉按钮带有 combobox 角色，
// 与表单分组组合框输入框的 role 保持一致，便于读屏软件识别为组合框。
func TestCustomSelectButtonComboboxRole(t *testing.T) {
	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"var initCustomSelect = function (select)",
		"button.setAttribute('role', 'combobox');",
		"button.setAttribute('aria-haspopup', 'listbox');",
		"button.setAttribute('aria-expanded', 'false');",
		"button.setAttribute('aria-controls', menu.id);",
		"button.setAttribute('aria-activedescendant', activeItem.id);",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("自定义下拉组件缺少 combobox 无障碍属性：%s", snippet)
		}
	}
}

// TestProjectGroupHeadSticky 验证项目分组标题吸顶的样式与脚本，行为与服务器列表分组标题一致。
func TestProjectGroupHeadSticky(t *testing.T) {
	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	requireCSSRule(t, css, ".project-group-head",
		"display: inline-flex;",
		"align-items: center;",
		"gap: 6px;",
		"max-width: 100%;",
		"position: sticky;",
		"top: calc(var(--app-header-height, 62px) + var(--list-bar-height, 58px));",
		"z-index: 9;",
	)
	requireCSSRule(t, css, ".project-group-name",
		"margin: 0;",
		"padding: 3px 10px;",
		"color: #1d4ed8;",
		"font-size: 12.5px;",
		"font-weight: 600;",
		"line-height: 1.4;",
		"min-width: 0;",
		"background: var(--primary-soft);",
		"border: 1px solid rgba(37, 99, 235, 0.18);",
		"border-radius: 999px;",
	)
	requireCSSRule(t, css, ".project-group[data-project-group=\"未分组\"] .project-group-name",
		"color: var(--text-secondary);",
		"background: #f1f5f9;",
		"border-color: var(--border);",
	)
	// 项目页重命名按钮必须保留双类选择器，才能覆盖窄屏通用的 34px 按钮规则。
	requireCSSRule(t, css, ".project-group .project-group-rename-button",
		"width: 26px;",
		"height: 26px;",
		"margin-left: 0;",
		"padding: 0;",
		"border: none;",
		"border-radius: 999px;",
		"background: transparent;",
		"box-shadow: none;",
		"color: var(--muted);",
	)
	requireCSSRule(t, css, ".server-group-rename-button",
		"width: 34px;",
		"height: 34px;",
	)
	requireCSSRule(t, css, "html:has(.project-command-bar)",
		"scroll-padding-top: calc(var(--app-header-height, 62px) + var(--list-bar-height, 58px) + var(--project-group-head-height, 40px) + 12px);",
	)

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"rootElement.style.setProperty('--project-group-head-height'",
		"#project-groups .project-group:not([hidden]) .project-group-head",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("项目分组吸顶脚本缺少高度同步逻辑：%s", snippet)
		}
	}
}
