package web

import (
	"strings"
	"unicode"
)

// maxLoggedCommandRunes 限制单条命令写入日志的最大字符数，避免粘贴超长内容导致日志膨胀。
const maxLoggedCommandRunes = 4096

// maxTrackedLineRunes 限制单行输入追踪的最大字符数，避免超长粘贴无限占用内存。
const maxTrackedLineRunes = 8192

// maxTrackedHistory 限制本次会话保留的命令历史条数，避免历史记录无限增长。
const maxTrackedHistory = 200

// inputParseState 表示按键流解析器的当前状态。
type inputParseState int

const (
	inputStateNormal inputParseState = iota
	inputStateEsc
	inputStateCSI
	inputStateSS3
	inputStateOSC
	inputStateOSCEsc
)

// terminalInputTracker 将浏览器发送的终端按键流还原为用户按回车提交的命令行，用于记录实际执行的命令。
// 支持退格、左右方向键、Home/End、Delete、Ctrl+U/W/C 以及上下键翻阅本次终端会话中提交过的命令；
// 转义控制序列不会作为命令内容写入日志。
type terminalInputTracker struct {
	onCommand func(string)

	line   []rune
	cursor int

	state     inputParseState
	csiParams []rune

	history      []string
	historyIndex int
	draft        []rune
	pendingLF    bool
}

// newTerminalInputTracker 创建命令输入追踪器。
func newTerminalInputTracker(onCommand func(string)) *terminalInputTracker {
	return &terminalInputTracker{
		onCommand:    onCommand,
		historyIndex: 0,
	}
}

// Feed 处理一段终端按键输入。
func (t *terminalInputTracker) Feed(data string) {
	for _, r := range data {
		t.feedRune(r)
	}
}

// feedRune 处理单个输入字符，维护行缓冲、光标与转义序列解析状态。
func (t *terminalInputTracker) feedRune(r rune) {
	// 将 Windows 风格的 \r\n 视为一次回车，避免重复提交空行。
	if t.pendingLF {
		t.pendingLF = false
		if r == '\n' {
			return
		}
	}

	switch t.state {
	case inputStateEsc:
		switch r {
		case '[':
			t.state = inputStateCSI
			t.csiParams = t.csiParams[:0]
		case 'O':
			t.state = inputStateSS3
		case ']':
			t.state = inputStateOSC
		case 0x1b:
			// 连续 ESC 仍视为新的转义序列起点。
			t.state = inputStateEsc
		default:
			// Alt+按键等两字节序列不写入命令。
			t.state = inputStateNormal
		}
	case inputStateCSI:
		if r >= 0x40 && r <= 0x7e {
			t.handleCSI(string(t.csiParams) + string(r))
			t.csiParams = t.csiParams[:0]
			t.state = inputStateNormal
			return
		}
		if len(t.csiParams) < 64 {
			t.csiParams = append(t.csiParams, r)
		}
	case inputStateSS3:
		t.handleCursorFinal(r)
		t.state = inputStateNormal
	case inputStateOSC:
		if r == 0x07 {
			t.state = inputStateNormal
		} else if r == 0x1b {
			t.state = inputStateOSCEsc
		}
	case inputStateOSCEsc:
		if r == '\\' {
			t.state = inputStateNormal
		} else if r != 0x1b {
			t.state = inputStateOSC
		}
	default:
		t.handleNormalRune(r)
	}
}

// handleNormalRune 处理普通输入与控制字符。
func (t *terminalInputTracker) handleNormalRune(r rune) {
	switch r {
	case '\r':
		t.submit()
		t.pendingLF = true
	case '\n':
		t.submit()
	case 0x7f, 0x08:
		t.backspace()
	case 0x03: // Ctrl+C：放弃当前输入
		t.resetEditingState()
	case 0x04: // Ctrl+D：删除光标处字符
		t.deleteForward()
	case 0x15: // Ctrl+U：清空当前行
		t.clearLine()
	case 0x17: // Ctrl+W：删除光标前一个词
		t.deleteWordBackward()
	case 0x0b: // Ctrl+K：删除光标到行尾
		t.line = t.line[:t.cursor]
	case 0x01: // Ctrl+A / Home
		t.cursor = 0
	case 0x05: // Ctrl+E / End
		t.cursor = len(t.line)
	case 0x02: // Ctrl+B
		t.moveLeft()
	case 0x06: // Ctrl+F
		t.moveRight()
	case 0x0c: // Ctrl+L：仅重绘屏幕，不改变当前行
	case '\t': // Tab 补全由远端 Shell 处理，本地不追加到命令文本
	case 0x1b:
		t.state = inputStateEsc
		t.csiParams = t.csiParams[:0]
	default:
		if r < 0x20 || r == 0x7f {
			return
		}
		t.insert(r)
	}
}

// handleCSI 处理 ESC [ ... 形式的控制序列。
func (t *terminalInputTracker) handleCSI(sequence string) {
	if sequence == "" {
		return
	}
	final := sequence[len(sequence)-1]
	params := sequence[:len(sequence)-1]
	switch final {
	case '~':
		first := params
		if idx := strings.IndexByte(first, ';'); idx >= 0 {
			first = first[:idx]
		}
		switch first {
		case "1", "7":
			t.cursor = 0
		case "3":
			t.deleteForward()
		case "4", "8":
			t.cursor = len(t.line)
		}
	default:
		t.handleCursorFinal(rune(final))
	}
}

// handleCursorFinal 处理方向键等单字符终止序列。
func (t *terminalInputTracker) handleCursorFinal(final rune) {
	switch final {
	case 'A':
		t.historyPrev()
	case 'B':
		t.historyNext()
	case 'C':
		t.moveRight()
	case 'D':
		t.moveLeft()
	case 'H':
		t.cursor = 0
	case 'F':
		t.cursor = len(t.line)
	}
}

// insert 在光标位置插入字符。
func (t *terminalInputTracker) insert(r rune) {
	if len(t.line) >= maxTrackedLineRunes {
		return
	}
	t.line = append(t.line, 0)
	copy(t.line[t.cursor+1:], t.line[t.cursor:])
	t.line[t.cursor] = r
	t.cursor++
}

// backspace 删除光标前一个字符。
func (t *terminalInputTracker) backspace() {
	if t.cursor <= 0 {
		return
	}
	copy(t.line[t.cursor-1:], t.line[t.cursor:])
	t.line = t.line[:len(t.line)-1]
	t.cursor--
}

// deleteForward 删除光标处字符。
func (t *terminalInputTracker) deleteForward() {
	if t.cursor >= len(t.line) {
		return
	}
	copy(t.line[t.cursor:], t.line[t.cursor+1:])
	t.line = t.line[:len(t.line)-1]
}

// deleteWordBackward 删除光标前的一个词。
func (t *terminalInputTracker) deleteWordBackward() {
	end := t.cursor
	for end > 0 && unicode.IsSpace(t.line[end-1]) {
		end--
	}
	start := end
	for start > 0 && !unicode.IsSpace(t.line[start-1]) {
		start--
	}
	if start == end {
		return
	}
	copy(t.line[start:], t.line[end:])
	t.line = t.line[:len(t.line)-(end-start)]
	t.cursor -= end - start
}

func (t *terminalInputTracker) moveLeft() {
	if t.cursor > 0 {
		t.cursor--
	}
}

func (t *terminalInputTracker) moveRight() {
	if t.cursor < len(t.line) {
		t.cursor++
	}
}

func (t *terminalInputTracker) clearLine() {
	t.line = t.line[:0]
	t.cursor = 0
}

func (t *terminalInputTracker) resetEditingState() {
	t.clearLine()
	t.historyIndex = len(t.history)
	t.draft = nil
}

// submit 将当前行作为命令提交给回调，并重置编辑状态。
func (t *terminalInputTracker) submit() {
	raw := string(t.line)
	t.resetEditingState()
	command := strings.TrimSpace(raw)
	if command == "" {
		return
	}
	if !hasHistoryCommand(t.history, raw) {
		if len(t.history) >= maxTrackedHistory {
			copy(t.history, t.history[1:])
			t.history = t.history[:len(t.history)-1]
		}
		t.history = append(t.history, raw)
	}
	// 提交后历史游标应指向末尾，下一次按上方向键先取到最近提交的命令。
	t.historyIndex = len(t.history)
	if t.onCommand != nil {
		t.onCommand(truncateCommandForLog(command))
	}
}

// hasHistoryCommand 判断命令是否已存在于本次会话的历史记录中。
func hasHistoryCommand(history []string, command string) bool {
	for _, item := range history {
		if item == command {
			return true
		}
	}
	return false
}

// historyPrev 翻阅到上一条已提交命令。
func (t *terminalInputTracker) historyPrev() {
	if len(t.history) == 0 || t.historyIndex <= 0 {
		return
	}
	if t.historyIndex == len(t.history) {
		t.draft = append([]rune(nil), t.line...)
	}
	t.historyIndex--
	t.setLine(t.history[t.historyIndex])
}

// historyNext 翻阅到下一条历史命令或恢复编辑中的草稿。
func (t *terminalInputTracker) historyNext() {
	if t.historyIndex >= len(t.history) {
		return
	}
	t.historyIndex++
	if t.historyIndex == len(t.history) {
		t.setLine(string(t.draft))
		return
	}
	t.setLine(t.history[t.historyIndex])
}

func (t *terminalInputTracker) setLine(value string) {
	t.line = []rune(value)
	t.cursor = len(t.line)
}

// truncateCommandForLog 截断超长命令，避免单条日志过大。
func truncateCommandForLog(command string) string {
	runes := []rune(command)
	if len(runes) <= maxLoggedCommandRunes {
		return command
	}
	return string(runes[:maxLoggedCommandRunes]) + "…（已截断）"
}
