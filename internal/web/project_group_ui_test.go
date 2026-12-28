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
	} {
		if !strings.Contains(template, snippet) {
			t.Fatalf("项目列表模板缺少分组或排序结构：%s", snippet)
		}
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
		".project-group .server-group-rename-button {",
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
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("项目分组样式缺少规则：%s", snippet)
		}
	}
}
