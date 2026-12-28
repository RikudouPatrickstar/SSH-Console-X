package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"ssh-console-x/internal/config"
)

type projectGroupTestEnv struct {
	store        *config.Store
	web          *Server
	http         *httptest.Server
	adminClient  *http.Client
	memberClient *http.Client
	adminSession *authSession
	member       *config.User
	memberSess   *authSession
	projects     map[string]*config.Project
}

// authSession 仅用于在测试中保存会话 ID 与 CSRF，避免与 auth 包类型重名。
type authSession struct {
	ID   string
	CSRF string
}

func newProjectGroupTestEnv(t *testing.T) *projectGroupTestEnv {
	t.Helper()
	store, _, initial, _ := newTestStore(t, false)
	member, err := store.AddUser("member", "member1234", config.RoleMember)
	if err != nil {
		t.Fatalf("创建普通成员失败：%v", err)
	}
	alpha, err := store.AddProjectWithAccessAndGroup("Alpha项目", "A", "alpha", []string{member.ID})
	if err != nil {
		t.Fatalf("创建 Alpha 项目失败：%v", err)
	}
	beta, err := store.AddProjectWithAccessAndGroup("Beta项目", "B", "Beta", nil)
	if err != nil {
		t.Fatalf("创建 Beta 项目失败：%v", err)
	}
	production, err := store.AddProjectWithAccessAndGroup("生产项目", "P", "生产", []string{member.ID})
	if err != nil {
		t.Fatalf("创建生产项目失败：%v", err)
	}
	explicitUngrouped, err := store.AddProjectWithAccessAndGroup("显式未分组", "U", " 未分组 ", []string{member.ID})
	if err != nil {
		t.Fatalf("创建显式未分组项目失败：%v", err)
	}
	if err := store.UpdateProjectWithAccess(initial.ID, initial.Name, initial.Description, []string{member.ID}); err != nil {
		t.Fatalf("设置初始项目授权失败：%v", err)
	}
	webServer, err := New(store)
	if err != nil {
		t.Fatalf("创建 Web 服务失败：%v", err)
	}
	httpServer := httptest.NewServer(webServer.Handler())
	t.Cleanup(func() {
		httpServer.Close()
		webServer.Close()
	})
	admin := store.UserByUsername("admin")
	adminSess, err := webServer.sessions.Create(admin.ID)
	if err != nil {
		t.Fatalf("创建管理员会话失败：%v", err)
	}
	memberSess, err := webServer.sessions.Create(member.ID)
	if err != nil {
		t.Fatalf("创建成员会话失败：%v", err)
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return &projectGroupTestEnv{
		store:        store,
		web:          webServer,
		http:         httpServer,
		adminClient:  noRedirect,
		memberClient: noRedirect,
		adminSession: &authSession{ID: adminSess.ID, CSRF: adminSess.CSRF},
		member:       member,
		memberSess:   &authSession{ID: memberSess.ID, CSRF: memberSess.CSRF},
		projects: map[string]*config.Project{
			"initial":           initial,
			"alpha":             alpha,
			"beta":              beta,
			"production":        production,
			"explicitUngrouped": explicitUngrouped,
		},
	}
}

func (e *projectGroupTestEnv) do(t *testing.T, client *http.Client, sess *authSession, method, path string, values url.Values) (*http.Response, []byte) {
	t.Helper()
	return doExchangeFormRequest(t, client, e.http.URL, sess.ID, method, path, values)
}

var projectGroupOrderPattern = regexp.MustCompile(`data-project-group="([^"]+)"`)

func projectGroupNames(body []byte) []string {
	matches := projectGroupOrderPattern.FindAllSubmatch(body, -1)
	names := make([]string, 0, len(matches))
	for _, match := range matches {
		names = append(names, string(match[1]))
	}
	return names
}

// TestProjectGroupPageLayoutSearchAndNavigation 验证项目分组顺序、页面结构、悬浮导航与成员可见范围。
func TestProjectGroupPageLayoutSearchAndNavigation(t *testing.T) {
	env := newProjectGroupTestEnv(t)

	resp, body := env.do(t, env.adminClient, env.adminSession, http.MethodGet, "/projects", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("获取项目页失败：%d %s", resp.StatusCode, string(body))
	}
	if got := strings.Join(projectGroupNames(body), "|"); got != "alpha|Beta|生产|未分组" {
		t.Fatalf("项目分组顺序不正确，实际：%s", got)
	}
	// 空分组与字面量“未分组”归入同一个未分组，组内保持创建时间顺序。
	ungroupedIndex := strings.Index(string(body), `data-project-group="未分组"`)
	initialIndex := strings.Index(string(body)[ungroupedIndex:], env.projects["initial"].Name)
	explicitIndex := strings.Index(string(body)[ungroupedIndex:], env.projects["explicitUngrouped"].Name)
	if ungroupedIndex < 0 || initialIndex < 0 || explicitIndex < 0 || initialIndex > explicitIndex {
		t.Fatalf("未分组应合并空值和字面量“未分组”并保持创建时间顺序")
	}
	for _, snippet := range []string{
		`data-project-sort`,
		`id="project-sort-button"`,
		`id="project-sort-menu"`,
		`data-sort-value="created_asc"`,
		`data-sort-value="created_desc"`,
		`data-sort-value="name_asc"`,
		`data-sort-value="name_desc"`,
		`data-sort-value="servers_desc"`,
		`data-sort-value="servers_asc"`,
		`project-group-rename-button`,
		`/projects/groups/rename`,
		`id="project-group-nav"`,
		`id="project-group-nav-toggle"`,
		`data-group-target="0"`,
		`data-project-created-at="`,
		`data-project-server-count="`,
	} {
		if !strings.Contains(string(body), snippet) {
			t.Fatalf("管理员项目页缺少分组结构或排序控件：%s", snippet)
		}
	}

	// 普通成员只看到自己有权访问的项目和分组，且看不到重命名入口。
	resp, memberBody := env.do(t, env.memberClient, env.memberSess, http.MethodGet, "/projects", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("成员获取项目页失败：%d %s", resp.StatusCode, string(memberBody))
	}
	if got := strings.Join(projectGroupNames(memberBody), "|"); got != "alpha|生产|未分组" {
		t.Fatalf("成员可见分组不正确，实际：%s", got)
	}
	if strings.Contains(string(memberBody), "Beta项目") || strings.Contains(string(memberBody), "Beta") {
		t.Fatalf("成员项目页不应包含无权访问的分组：%s", string(memberBody))
	}
	for _, forbidden := range []string{`data-group="alpha"`, `/projects/groups/rename`, `id="rename-group-dialog"`, `data-project-add`, `id="project-add-button"`, `id="project-add-menu"`, `fab-add`, `id="project-import-dialog"`, "新增项目", "导入项目"} {
		if strings.Contains(string(memberBody), forbidden) {
			t.Fatalf("普通成员不应看到项目分组重命名入口：%s", forbidden)
		}
	}
}

// TestProjectGroupRenameAndForm 验证管理员重命名、成员越权拒绝与项目表单分组字段。
func TestProjectGroupRenameAndForm(t *testing.T) {
	env := newProjectGroupTestEnv(t)

	// 普通成员调用重命名接口应被拒绝。
	resp, body := env.do(t, env.memberClient, env.memberSess, http.MethodPost, "/projects/groups/rename", url.Values{
		"_csrf":     {env.memberSess.CSRF},
		"old_group": {"alpha"},
		"new_group": {"越权分组"},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("普通成员重命名项目分组应返回 403：%d %s", resp.StatusCode, string(body))
	}
	unchanged, err := env.store.GetProject(env.projects["alpha"].ID)
	if err != nil || unchanged.Group != "alpha" {
		t.Fatalf("越权重命名不应修改项目分组：%+v，错误：%v", unchanged, err)
	}

	// 管理员重命名未分组会同时迁移空值和字面量“未分组”项目，并保留访问授权。
	resp, body = env.do(t, env.adminClient, env.adminSession, http.MethodPost, "/projects/groups/rename", url.Values{
		"_csrf":     {env.adminSession.CSRF},
		"old_group": {"未分组"},
		"new_group": {"归档"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("管理员重命名未分组应成功跳转：%d %s", resp.StatusCode, string(body))
	}
	if !strings.Contains(resp.Header.Get("Location"), "/projects?msg=") {
		t.Fatalf("重命名成功后应跳转回项目列表：%q", resp.Header.Get("Location"))
	}
	for _, key := range []string{"initial", "explicitUngrouped"} {
		project, err := env.store.GetProject(env.projects[key].ID)
		if err != nil {
			t.Fatalf("读取项目失败：%v", err)
		}
		if project.Group != "归档" {
			t.Fatalf("项目 %s 应归入归档分组，实际：%q", project.Name, project.Group)
		}
		if len(project.AllowedUsers) != 1 || project.AllowedUsers[0] != env.member.ID {
			t.Fatalf("重命名分组不应修改项目访问授权：%+v", project)
		}
	}
	alpha, err := env.store.GetProject(env.projects["alpha"].ID)
	if err != nil || alpha.Group != "alpha" {
		t.Fatalf("重命名未分组不应影响其他分组：%+v，错误：%v", alpha, err)
	}

	// 重命名不存在的分组返回 404，缺少 CSRF 返回 403。
	resp, body = env.do(t, env.adminClient, env.adminSession, http.MethodPost, "/projects/groups/rename", url.Values{
		"_csrf":     {env.adminSession.CSRF},
		"old_group": {"不存在"},
		"new_group": {"新分组"},
	})
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "分组不存在") {
		t.Fatalf("重命名不存在分组应返回 404：%d %s", resp.StatusCode, string(body))
	}
	resp, _ = env.do(t, env.adminClient, env.adminSession, http.MethodPost, "/projects/groups/rename", url.Values{
		"old_group": {"alpha"},
		"new_group": {"新分组"},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 的项目分组重命名应返回 403：%d", resp.StatusCode)
	}

	// 编辑表单回填分组与候选分组，保存后可修改分组。
	resp, editBody := env.do(t, env.adminClient, env.adminSession, http.MethodGet, "/projects/"+env.projects["alpha"].ID+"/edit", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(editBody), `name="group" value="alpha"`) {
		t.Fatalf("编辑表单应回填项目分组：%d %s", resp.StatusCode, string(editBody))
	}
	for _, snippet := range []string{
		`data-group-combobox`,
		`data-group-input`,
		`data-group-toggle`,
		`data-group-menu`,
		`id="project-group-options"`,
		`data-group-option="生产"`,
	} {
		if !strings.Contains(string(editBody), snippet) {
			t.Fatalf("项目表单缺少分组候选控件结构：%s", snippet)
		}
	}
	if strings.Contains(string(editBody), `data-group-option="未分组"`) {
		t.Fatalf("项目表单候选分组不应包含未分组")
	}
	resp, body = env.do(t, env.adminClient, env.adminSession, http.MethodPost, "/projects/"+env.projects["alpha"].ID, url.Values{
		"_csrf":         {env.adminSession.CSRF},
		"name":          {env.projects["alpha"].Name},
		"description":   {env.projects["alpha"].Description},
		"group":         {" 新分组 "},
		"allowed_users": {env.member.ID},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("保存项目分组修改应成功：%d %s", resp.StatusCode, string(body))
	}
	updated, err := env.store.GetProject(env.projects["alpha"].ID)
	if err != nil || updated.Group != "新分组" || len(updated.AllowedUsers) != 1 {
		t.Fatalf("保存后项目分组或授权不正确：%+v，错误：%v", updated, err)
	}

	// 新增项目可填写分组，非法分组返回 422 中文提示。
	resp, body = env.do(t, env.adminClient, env.adminSession, http.MethodPost, "/projects", url.Values{
		"_csrf":       {env.adminSession.CSRF},
		"name":        {"新建分组项目"},
		"description": {""},
		"group":       {" 运维 "},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("创建带分组项目应成功：%d %s", resp.StatusCode, string(body))
	}
	created := false
	for _, project := range env.store.ListProjects() {
		if project.Name == "新建分组项目" {
			created = project.Group == "运维"
		}
	}
	if !created {
		t.Fatal("新建项目未保存填写的分组")
	}
	resp, body = env.do(t, env.adminClient, env.adminSession, http.MethodPost, "/projects", url.Values{
		"_csrf":       {env.adminSession.CSRF},
		"name":        {"非法分组项目"},
		"description": {""},
		"group":       {strings.Repeat("组", 65)},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "分组名称不能超过 64 个字符") {
		t.Fatalf("非法分组应返回 422 中文提示：%d %s", resp.StatusCode, string(body))
	}
}

// TestServerGroupComboboxSuggestions 验证服务器表单会提供当前项目已有分组并排除未分组。
func TestServerGroupComboboxSuggestions(t *testing.T) {
	env := newProjectGroupTestEnv(t)
	project := env.projects["production"]
	var groupedServer *config.Server
	for index, group := range []string{"生产", " 生产 ", "测试", "未分组", ""} {
		server, err := env.store.CreateServer(project.ID, config.ServerInput{
			Name:  fmt.Sprintf("节点%d", index+1),
			Group: group,
			Host:  fmt.Sprintf("192.0.2.%d", index+1),
			Port:  22,
		}, config.ServerAccountInput{
			Username: "root",
			AuthType: config.AuthPassword,
			Password: "secret",
		})
		if err != nil {
			t.Fatalf("创建分组测试服务器失败：%v", err)
		}
		if index == 0 {
			groupedServer = server
		}
	}

	resp, body := env.do(t, env.adminClient, env.adminSession, http.MethodGet, "/projects/"+project.ID+"/servers/new", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("获取新增服务器表单失败：%d %s", resp.StatusCode, string(body))
	}
	for _, snippet := range []string{
		`id="server-group"`,
		`data-group-combobox`,
		`id="server-group-options"`,
		`data-group-option="生产"`,
		`data-group-option="测试"`,
		`可选，留空或填写“未分组”将归入未分组。`,
	} {
		if !strings.Contains(string(body), snippet) {
			t.Fatalf("服务器表单缺少分组候选结构：%s", snippet)
		}
	}
	if strings.Count(string(body), `data-group-option="生产"`) != 1 {
		t.Fatalf("服务器分组候选应去重后只出现一次：%s", string(body))
	}
	if strings.Contains(string(body), `data-group-option="未分组"`) {
		t.Fatalf("服务器分组候选不应包含未分组")
	}

	resp, editBody := env.do(t, env.adminClient, env.adminSession, http.MethodGet, "/projects/"+project.ID+"/servers/"+groupedServer.ID+"/edit", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(editBody), `id="server-group" name="group" value="生产"`) {
		t.Fatalf("编辑服务器表单应回填原分组：%d %s", resp.StatusCode, string(editBody))
	}
}

// TestProjectGroupHelpers 验证项目分组归类与候选分组逻辑。
func TestProjectGroupHelpers(t *testing.T) {
	projects := []*config.Project{
		{Name: "A", Group: ""},
		{Name: "B", Group: " 未分组 "},
		{Name: "C", Group: "beta"},
		{Name: "D", Group: "Alpha"},
	}
	groups := groupProjects(projects)
	var names []string
	for _, group := range groups {
		names = append(names, group.Name)
	}
	if got := strings.Join(names, "|"); got != "Alpha|beta|未分组" {
		t.Fatalf("项目分组排序不正确，实际：%s", got)
	}
	if len(groups[2].Projects) != 2 || groups[2].Projects[0].Name != "A" || groups[2].Projects[1].Name != "B" {
		t.Fatalf("未分组应合并空值与显式“未分组”：%+v", groups[2].Projects)
	}
	if !hasNamedProjectGroups(groups) || hasNamedProjectGroups(groups[2:]) {
		t.Fatal("命名分组判定不正确")
	}
	suggestions := projectGroupSuggestions(projects)
	if got := strings.Join(suggestions, "|"); got != "Alpha|beta" {
		t.Fatalf("候选分组应去重、排除未分组并保持排序，实际：%s", got)
	}
}
