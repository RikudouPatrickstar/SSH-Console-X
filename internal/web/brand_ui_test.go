package web

import (
	"io/fs"
	"strings"
	"testing"
)

// TestBrandMarkIsUnifiedMonochromeSVG 校验顶部导航与认证页共用同一套黑白灰 SVG 品牌标识。
func TestBrandMarkIsUnifiedMonochromeSVG(t *testing.T) {
	for _, name := range []string{"templates/layout.html", "templates/auth_layout.html"} {
		raw, err := fs.ReadFile(templateFiles, name)
		if err != nil {
			t.Fatalf("读取模板失败 %s：%v", name, err)
		}
		content := string(raw)
		if !strings.Contains(content, `{{template "brand_mark" .}}`) {
			t.Fatalf("模板 %s 应引用统一品牌标识片段", name)
		}
		if strings.Contains(content, `<span class="brand-mark`) {
			t.Fatalf("模板 %s 不应继续使用文本品牌标识", name)
		}
	}

	brandRaw, err := fs.ReadFile(templateFiles, "templates/brand.html")
	if err != nil {
		t.Fatalf("读取品牌标识模板失败：%v", err)
	}
	brand := string(brandRaw)
	for _, snippet := range []string{
		`{{define "brand_mark"}}`,
		`<svg class="brand-mark"`,
		`class="brand-mark-bg"`,
		`class="brand-mark-fg"`,
		`d="M10.5 10.5 16 16l-5.5 5.5M18.5 22H24"`,
		`aria-hidden="true"`,
	} {
		if !strings.Contains(brand, snippet) {
			t.Fatalf("品牌标识片段缺少预期内容：%s", snippet)
		}
	}

	cssRaw, err := fs.ReadFile(staticFiles, "static/css/app.css")
	if err != nil {
		t.Fatalf("读取样式失败：%v", err)
	}
	css := string(cssRaw)
	for _, snippet := range []string{
		"--brand-mark-bg: #f1f5f9;",
		"--brand-mark-fg: #0b1220;",
		".auth-brand .brand-mark {",
		"--brand-mark-bg: #111827;",
		"--brand-mark-fg: #f8fafc;",
	} {
		if !strings.Contains(css, snippet) {
			t.Fatalf("品牌图标样式缺少预期规则：%s", snippet)
		}
	}
	if strings.Contains(css, "box-shadow: 0 6px 18px -8px rgba(56, 189, 248, 0.8)") {
		t.Fatal("品牌图标不应保留蓝色光晕样式")
	}
}
