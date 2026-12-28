package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// TestModalKeepsHeaderAndActionsOutsideScrollArea 保证弹窗标题提示与操作按钮固定，仅中间内容区滚动。
func TestModalKeepsHeaderAndActionsOutsideScrollArea(t *testing.T) {
	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)

	modalBodyRule := extractCSSRule(css, ".modal-body")
	for _, want := range []string{
		"display: flex;",
		"flex-direction: column;",
		"overflow: hidden;",
	} {
		if !strings.Contains(modalBodyRule, want) {
			t.Fatalf(".modal-body 应使用纵向布局并裁剪溢出内容，缺少：%s", want)
		}
	}
	if strings.Contains(modalBodyRule, "overflow-y: auto;") {
		t.Fatalf(".modal-body 本身不应滚动，滚动应下放到 .modal-content")
	}

	modalContentRule := extractCSSRule(css, ".modal-content")
	for _, want := range []string{
		"flex: 1 1 auto;",
		"min-height: 0;",
		"overflow-y: auto;",
		"overscroll-behavior: contain;",
	} {
		if !strings.Contains(modalContentRule, want) {
			t.Fatalf(".modal-content 应作为唯一滚动区域，缺少：%s", want)
		}
	}

	modalActionsRule := extractCSSRule(css, ".modal-actions")
	if !strings.Contains(modalActionsRule, "flex: 0 0 auto;") {
		t.Fatalf(".modal-actions 应固定在弹窗底部，不应参与滚动")
	}

	expectedDialogs := map[string]int{
		"templates/index.html":    4,
		"templates/projects.html": 2,
		"templates/terminal.html": 1,
	}
	dialogPattern := regexp.MustCompile(`(?s)<dialog\b[^>]*>(.*?)</dialog>`)
	for name, expected := range expectedDialogs {
		raw, readErr := fs.ReadFile(templateFiles, name)
		if readErr != nil {
			t.Fatalf("读取模板 %s 失败：%v", name, readErr)
		}
		body := string(raw)
		if strings.Contains(body, `class="modal-body form-stack"`) {
			t.Fatalf("模板 %s 不应让整个 modal-body 作为表单堆叠滚动容器", name)
		}
		matches := dialogPattern.FindAllStringSubmatch(body, -1)
		if len(matches) != expected {
			t.Fatalf("模板 %s 弹窗数量应为 %d，实际为 %d", name, expected, len(matches))
		}
		for index, match := range matches {
			inner := match[1]
			for _, want := range []string{
				`class="modal-top"`,
				`class="modal-content"`,
				`class="modal-actions"`,
			} {
				if !strings.Contains(inner, want) {
					t.Fatalf("模板 %s 第 %d 个弹窗缺少结构：%s", name, index+1, want)
				}
			}
		}
	}

	scriptRaw, err := fs.ReadFile(staticFiles, "static/js/modal.js")
	if err != nil {
		t.Fatalf("读取全局弹窗脚本失败：%v", err)
	}
	script := string(scriptRaw)
	for _, want := range []string{
		"body.className = 'modal-body';",
		"top.className = 'modal-top';",
		"content.className = 'modal-content';",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("全局确认弹窗应使用相同的分区结构，缺少：%s", want)
		}
	}
}

// extractCSSRule 从样式文本中截取指定选择器的第一个规则块，供布局断言使用。
func extractCSSRule(css, selector string) string {
	start := strings.Index(css, selector+" {")
	if start < 0 {
		return ""
	}
	end := strings.Index(css[start:], "}")
	if end < 0 {
		return ""
	}
	return css[start : start+end+1]
}
