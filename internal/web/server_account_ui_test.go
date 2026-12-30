package web

import (
	"io/fs"
	"strings"
	"testing"
)

// TestServerAccountDialogUIStaticAssets 验证服务器编辑页账号弹窗、局部刷新与指纹拦截的前端静态实现。
func TestServerAccountDialogUIStaticAssets(t *testing.T) {
	serverFormRaw, err := fs.ReadFile(templateFiles, "templates/server_form.html")
	if err != nil {
		t.Fatalf("读取服务器表单模板失败：%v", err)
	}
	serverForm := string(serverFormRaw)
	for _, snippet := range []string{
		`id="server-accounts-body"`,
		`{{template "server_account_rows" .}}`,
		`id="account-add-button"`,
		`id="account-dialog"`,
		`id="account-dialog-title"`,
		`id="account-dialog-error"`,
		`id="account-form"`,
		`data-auth-form`,
		`data-account-create-action="/projects/{{.Project.ID}}/servers/{{.Server.ID}}/accounts"`,
		`data-account-update-action-template="/projects/{{.Project.ID}}/servers/{{.Server.ID}}/accounts/__ACCOUNT_ID__"`,
		`data-account-delete-action-template="/projects/{{.Project.ID}}/servers/{{.Server.ID}}/accounts/__ACCOUNT_ID__/delete"`,
		`id="server-hostkey-section"`,
		`id="server-hostkey-reset-form"`,
		`data-close-dialog`,
	} {
		if !strings.Contains(serverForm, snippet) {
			t.Fatalf("服务器表单模板缺少账号弹窗或指纹区域结构：%s", snippet)
		}
	}
	hostkeyStart := strings.Index(serverForm, `id="server-hostkey-reset-form"`)
	if hostkeyStart < 0 {
		t.Fatal("服务器表单模板缺少清除指纹表单")
	}
	hostkeyFormStart := strings.LastIndex(serverForm[:hostkeyStart], "<form")
	hostkeyFormEndRel := strings.Index(serverForm[hostkeyStart:], ">")
	if hostkeyFormStart < 0 || hostkeyFormEndRel < 0 {
		t.Fatal("无法定位清除指纹表单标签")
	}
	hostkeyFormTag := serverForm[hostkeyFormStart : hostkeyStart+hostkeyFormEndRel+1]
	if strings.Contains(hostkeyFormTag, "data-confirm") {
		t.Fatalf("清除指纹表单不应继续依赖 data-confirm 整页提交确认：%s", hostkeyFormTag)
	}
	for _, obsolete := range []string{
		`form="delete-account-`,
		`id="delete-account-`,
		`href="/projects/{{.Project.ID}}/servers/{{.Server.ID}}/accounts/new"`,
		`accounts/{{.ID}}/edit`,
	} {
		if strings.Contains(serverForm, obsolete) {
			t.Fatalf("服务器表单模板不应继续包含账号整页跳转或隐藏删除表单：%s", obsolete)
		}
	}

	rowsRaw, err := fs.ReadFile(templateFiles, "templates/server_account_rows.html")
	if err != nil {
		t.Fatalf("读取账号行模板失败：%v", err)
	}
	rows := string(rowsRaw)
	for _, snippet := range []string{
		`{{define "server_account_rows"}}`,
		`name="default_account_id"`,
		`data-account-edit="{{.ID}}"`,
		`data-account-username="{{.Username}}"`,
		`data-account-auth-type="{{.AuthType}}"`,
		`data-account-description="{{.Description}}"`,
		`data-account-delete="{{.ID}}"`,
		`data-account-username="{{.Username}}"`,
	} {
		if !strings.Contains(rows, snippet) {
			t.Fatalf("账号行模板缺少必要字段或操作属性：%s", snippet)
		}
	}
	if strings.Contains(rows, `href="/projects/`) || strings.Contains(rows, `form="delete-account-`) {
		t.Fatalf("账号行模板应改用弹窗按钮而不是整页链接或隐藏表单提交")
	}

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/app.js")
	if err != nil {
		t.Fatalf("读取脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, snippet := range []string{
		"function showPageToast(message, kind)",
		"function bindPageToast(toast)",
		"var accountDialog = document.getElementById('account-dialog');",
		"var openCreateAccountDialog = function ()",
		"var openEditAccountDialog = function (button)",
		"var handleDeleteAccount = function (button)",
		"radio.dispatchEvent(new Event('change', { bubbles: true }));",
		"'Accept': 'application/json'",
		"'Content-Type': 'application/x-www-form-urlencoded; charset=UTF-8'",
		"new URLSearchParams(new FormData(accountForm))",
		"new URLSearchParams(new FormData(hostkeyForm))",
		"document.getElementById('server-accounts-body')",
		"tbody.innerHTML = payload.accounts_html;",
		"payload.default_account_id",
		"window.SSHConsoleModal.confirm",
		"删除登录账号“' + username + '”？此操作不可恢复。",
		"document.getElementById('server-hostkey-reset-form')",
		"清除已信任的主机密钥指纹？下次连接将重新信任。",
		"payload.has_fingerprint === false",
		"section.hidden = true;",
		"登录状态可能已过期或服务暂时不可用",
	} {
		if !strings.Contains(script, snippet) {
			t.Fatalf("服务器账号弹窗脚本缺少必要逻辑：%s", snippet)
		}
	}

	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	requireCSSRule(t, string(cssRaw), ".account-dialog",
		"width: min(640px, calc(100vw - 32px));",
	)
}
