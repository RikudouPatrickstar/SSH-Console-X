package web

import (
	"strings"
	"testing"
)

// compactCSSWhitespace 压缩 CSS 片段中的空白，降低断言对缩进与换行的依赖。
func compactCSSWhitespace(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

// findCSSRuleBodies 返回匹配选择器对应的规则体。
// 仅匹配行首（允许缩进）或逗号列表之后的选择器，避免把更长后代选择器中的片段误认为目标选择器。
func findCSSRuleBodies(css, selector string) []string {
	var bodies []string
	offset := 0
	for {
		rel := strings.Index(css[offset:], selector)
		if rel < 0 {
			break
		}
		start := offset + rel
		offset = start + len(selector)
		lineStart := strings.LastIndex(css[:start], "\n") + 1
		prefix := strings.TrimSpace(css[lineStart:start])
		if prefix != "" && !strings.HasSuffix(prefix, ",") {
			continue
		}
		rest := css[start+len(selector):]
		trimmed := strings.TrimLeft(rest, " \t\r\n")
		blockStartRel := -1
		if strings.HasPrefix(trimmed, "{") {
			blockStartRel = start + len(selector) + (len(rest) - len(trimmed)) + 1
		} else if strings.HasPrefix(trimmed, ",") {
			// 选择器位于多行逗号列表中间时，继续找到该规则块的起始花括号。
			commaPos := start + len(selector) + (len(rest) - len(trimmed))
			braceRel := strings.Index(css[commaPos:], "{")
			if braceRel < 0 {
				continue
			}
			blockStartRel = commaPos + braceRel + 1
		} else {
			continue
		}
		end := strings.Index(css[blockStartRel:], "}")
		if end < 0 {
			continue
		}
		bodies = append(bodies, compactCSSWhitespace(css[blockStartRel:blockStartRel+end]))
	}
	return bodies
}

// requireCSSRule 断言存在匹配选择器且包含全部声明片段的规则。
func requireCSSRule(t *testing.T, css, selector string, declarations ...string) {
	t.Helper()
	bodies := findCSSRuleBodies(css, selector)
	for _, body := range bodies {
		matched := true
		for _, declaration := range declarations {
			if !strings.Contains(body, compactCSSWhitespace(declaration)) {
				matched = false
				break
			}
		}
		if matched {
			return
		}
	}
	t.Fatalf("样式缺少规则 %s，需包含声明：%s（找到 %d 条候选规则）", selector, strings.Join(declarations, " "), len(bodies))
}

// extractJSFunctionBody 通过花括号配对提取函数体，避免依赖固定缩进或换行格式。
func extractJSFunctionBody(t *testing.T, script, signature string) string {
	t.Helper()
	start := strings.Index(script, signature)
	if start < 0 {
		t.Fatalf("未找到函数定义：%s", signature)
	}
	openRel := strings.Index(script[start:], "{")
	if openRel < 0 {
		t.Fatalf("函数定义缺少函数体：%s", signature)
	}
	open := start + openRel
	depth := 0
	inSingle := false
	inDouble := false
	inTemplate := false
	inLineComment := false
	inBlockComment := false
	escaped := false
	for i := open; i < len(script); i++ {
		ch := script[i]
		if inLineComment {
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			if ch == '*' && i+1 < len(script) && script[i+1] == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if inSingle || inDouble || inTemplate {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if (inSingle && ch == '\'') || (inDouble && ch == '"') || (inTemplate && ch == '`') {
				inSingle = false
				inDouble = false
				inTemplate = false
			}
			continue
		}
		switch ch {
		case '/':
			if i+1 < len(script) && script[i+1] == '/' {
				inLineComment = true
				i++
			} else if i+1 < len(script) && script[i+1] == '*' {
				inBlockComment = true
				i++
			}
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '`':
			inTemplate = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return script[open+1 : i]
			}
		}
	}
	t.Fatalf("函数体花括号未闭合：%s", signature)
	return ""
}
