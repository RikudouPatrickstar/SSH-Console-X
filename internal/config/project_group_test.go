package config

import (
	"strings"
	"testing"
)

// TestProjectGroupCreateUpdateCloneAndValidation 验证项目分组的保存、校验、更新与克隆行为。
func TestProjectGroupCreateUpdateCloneAndValidation(t *testing.T) {
	store, _, first := initializedStore(t)
	member, err := store.AddUser("member", "member1234", RoleMember)
	if err != nil {
		t.Fatalf("创建普通成员失败：%v", err)
	}

	project, err := store.AddProjectWithAccessAndGroup("带分组项目", "描述", " 生产环境 ", []string{member.ID})
	if err != nil {
		t.Fatalf("创建带分组项目失败：%v", err)
	}
	if project.Group != "生产环境" {
		t.Fatalf("分组名称应去除首尾空白，实际：%q", project.Group)
	}

	// 普通更新与授权更新不应意外清空既有分组。
	if err := store.UpdateProjectWithAccess(project.ID, project.Name, "更新描述", []string{member.ID}); err != nil {
		t.Fatalf("更新项目失败：%v", err)
	}
	updated, err := store.GetProject(project.ID)
	if err != nil {
		t.Fatalf("读取项目失败：%v", err)
	}
	if updated.Group != "生产环境" || updated.Description != "更新描述" {
		t.Fatalf("更新项目信息后分组应保持不变：%+v", updated)
	}

	if err := store.UpdateProjectWithAccessAndGroup(project.ID, project.Name, project.Description, " 测试 ", []string{member.ID}); err != nil {
		t.Fatalf("修改项目分组失败：%v", err)
	}
	updated, err = store.GetProject(project.ID)
	if err != nil {
		t.Fatalf("读取项目失败：%v", err)
	}
	if updated.Group != "测试" || len(updated.AllowedUsers) != 1 || updated.AllowedUsers[0] != member.ID {
		t.Fatalf("修改分组后项目分组或访问授权不正确：%+v", updated)
	}

	cloned, err := store.CloneProject(project.ID)
	if err != nil {
		t.Fatalf("克隆项目失败：%v", err)
	}
	if cloned.Group != "测试" || len(cloned.AllowedUsers) != 1 || cloned.AllowedUsers[0] != member.ID {
		t.Fatalf("克隆项目应保留原分组与访问授权：%+v", cloned)
	}

	// 长度与控制字符校验。
	if _, err := store.AddProjectWithAccessAndGroup("过长分组", "", strings.Repeat("组", 65), nil); err == nil || !strings.Contains(err.Error(), "分组名称不能超过 64 个字符") {
		t.Fatalf("超长项目分组应返回中文校验错误，实际：%v", err)
	}
	if _, err := store.AddProjectWithAccessAndGroup("控制字符分组", "", "生产\x00环境", nil); err == nil || !strings.Contains(err.Error(), "分组名称不能包含控制字符") {
		t.Fatalf("含控制字符的项目分组应返回中文校验错误，实际：%v", err)
	}
	if err := store.UpdateProjectWithAccessAndGroup(first.ID, first.Name, first.Description, "测试\n环境", nil); err == nil || !strings.Contains(err.Error(), "分组名称不能包含控制字符") {
		t.Fatalf("更新项目时也应校验分组字符，实际：%v", err)
	}

	// 未分组项目保持空分组，旧数据无需迁移。
	if first.Group != "" {
		t.Fatalf("初始项目默认应为未分组，实际：%q", first.Group)
	}
}

// TestRenameProjectGroupAcrossProjects 验证重命名跨全部项目生效，并正确处理未分组与已有分组合并。
func TestRenameProjectGroupAcrossProjects(t *testing.T) {
	store, _, first := initializedStore(t)
	member, err := store.AddUser("member", "member1234", RoleMember)
	if err != nil {
		t.Fatalf("创建普通成员失败：%v", err)
	}
	second, err := store.AddProjectWithAccessAndGroup("第二项目", "", "未分组", []string{member.ID})
	if err != nil {
		t.Fatalf("创建第二项目失败：%v", err)
	}
	third, err := store.AddProjectWithAccessAndGroup("第三项目", "", " 未分组 ", []string{member.ID})
	if err != nil {
		t.Fatalf("创建第三项目失败：%v", err)
	}
	production, err := store.AddProjectWithAccessAndGroup("生产项目", "", "生产", []string{member.ID})
	if err != nil {
		t.Fatalf("创建生产项目失败：%v", err)
	}
	testingProject, err := store.AddProjectWithAccessAndGroup("测试环境项目", "", "测试", []string{member.ID})
	if err != nil {
		t.Fatalf("创建测试项目失败：%v", err)
	}

	// 未分组同时匹配空值与字面量“未分组”，并保留各项目访问授权。
	updated, err := store.RenameProjectGroup("未分组", "归档")
	if err != nil {
		t.Fatalf("重命名未分组失败：%v", err)
	}
	if updated != 3 {
		t.Fatalf("应重命名 3 个未分组项目，实际：%d", updated)
	}
	for _, id := range []string{first.ID, second.ID, third.ID} {
		project, err := store.GetProject(id)
		if err != nil {
			t.Fatalf("读取项目失败：%v", err)
		}
		if project.Group != "归档" {
			t.Fatalf("项目 %s 分组应变为归档，实际：%q", project.Name, project.Group)
		}
	}
	secondUpdated, err := store.GetProject(second.ID)
	if err != nil {
		t.Fatalf("读取第二项目失败：%v", err)
	}
	if len(secondUpdated.AllowedUsers) != 1 || secondUpdated.AllowedUsers[0] != member.ID {
		t.Fatalf("重命名分组不应修改项目访问授权：%+v", secondUpdated)
	}

	// 重命名为已有分组时合并，且未涉及其他分组。
	updated, err = store.RenameProjectGroup("生产", "测试")
	if err != nil {
		t.Fatalf("合并项目分组失败：%v", err)
	}
	if updated != 1 {
		t.Fatalf("应重命名 1 个项目，实际：%d", updated)
	}
	for _, id := range []string{production.ID, testingProject.ID} {
		project, err := store.GetProject(id)
		if err != nil {
			t.Fatalf("读取项目失败：%v", err)
		}
		if project.Group != "测试" {
			t.Fatalf("合并后项目 %s 分组应为测试，实际：%q", project.Name, project.Group)
		}
	}

	// 留空将项目移入未分组，存为空字符串。
	updated, err = store.RenameProjectGroup("归档", "")
	if err != nil {
		t.Fatalf("移入未分组失败：%v", err)
	}
	if updated != 3 {
		t.Fatalf("应移入未分组 3 个项目，实际：%d", updated)
	}
	for _, id := range []string{first.ID, second.ID, third.ID} {
		project, err := store.GetProject(id)
		if err != nil {
			t.Fatalf("读取项目失败：%v", err)
		}
		if project.Group != "" {
			t.Fatalf("移入未分组后分组应为空：%q", project.Group)
		}
	}

	if _, err := store.RenameProjectGroup("不存在", "新分组"); err != ErrProjectGroupNotFound {
		t.Fatalf("重命名不存在分组应返回 ErrProjectGroupNotFound，实际：%v", err)
	}
	if _, err := store.RenameProjectGroup("测试", "测试"); err == nil {
		t.Fatal("重命名为原名称应报错")
	}
	if _, err := store.RenameProjectGroup("未分组", ""); err == nil {
		t.Fatal("未分组移入未分组应报错")
	}
	if _, err := store.RenameProjectGroup("测试", strings.Repeat("组", 65)); err == nil || !strings.Contains(err.Error(), "分组名称不能超过 64 个字符") {
		t.Fatalf("重命名为超长分组应报错，实际：%v", err)
	}
	if _, err := store.RenameProjectGroup("测试", "测试\x00"); err == nil || !strings.Contains(err.Error(), "分组名称不能包含控制字符") {
		t.Fatalf("重命名为含控制字符分组应报错，实际：%v", err)
	}
}

// TestImportProjectCarriesGroup 验证项目迁移导入携带分组并执行相同校验。
func TestImportProjectCarriesGroup(t *testing.T) {
	store, _, _ := initializedStore(t)
	imported, err := store.ImportProject(ImportedProject{
		Name:        "导入分组项目",
		Description: "描述",
		Group:       " 导入分组 ",
		Servers:     nil,
	})
	if err != nil {
		t.Fatalf("导入项目失败：%v", err)
	}
	if imported.Group != "导入分组" {
		t.Fatalf("导入项目应携带并清理分组名称，实际：%q", imported.Group)
	}
	if _, err := store.ImportProject(ImportedProject{
		Name:  "导入非法分组项目",
		Group: "导入\x01分组",
	}); err == nil || !strings.Contains(err.Error(), "分组名称不能包含控制字符") {
		t.Fatalf("导入非法分组应返回校验错误，实际：%v", err)
	}
}

// TestValidateReloadRejectsInvalidProjectGroup 验证热加载数据会校验项目分组。
func TestValidateReloadRejectsInvalidProjectGroup(t *testing.T) {
	store, _, _ := initializedStore(t)
	store.mu.RLock()
	snapshot := *store.cfg
	store.mu.RUnlock()
	projects := cloneProjects(snapshot.Projects)
	projects[0].Group = "分组\x00非法"
	snapshot.Projects = projects
	if err := validateReloadSnapshot(&snapshot); err == nil || !strings.Contains(err.Error(), "分组不合法") {
		t.Fatalf("热加载应拒绝非法项目分组，实际：%v", err)
	}
}
