package config

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// ExternalCSVHeaderName 等是服务器清单 CSV 的固定中文表头。
	ExternalCSVHeaderName          = "名称"
	ExternalCSVHeaderHost          = "主机"
	ExternalCSVHeaderUsername      = "用户名"
	ExternalCSVHeaderGroup         = "分组"
	ExternalCSVHeaderPort          = "端口"
	ExternalCSVHeaderPassword      = "密码"
	ExternalCSVHeaderDefault       = "默认"
	ExternalCSVHeaderServerNote    = "服务器备注"
	ExternalCSVHeaderAccountNote   = "账号备注"
	ExternalCSVHeaderMonitor       = "资源监控"
	ExternalCSVHeaderDiskMounts    = "监控磁盘挂载点"
	externalCSVMaxRows             = 5000
	externalCSVMaxServers          = 500
	externalCSVMaxAccounts         = 2000
	externalCSVMaxReportedProblems = 20
)

// ExternalCSVImport 是解析后的服务器清单导入结果。
type ExternalCSVImport struct {
	// Servers 已按默认值和重复规则整理，可直接交给存储层创建项目。
	Servers []ImportedServer
	// DuplicateRows 是被忽略的完全相同行数。
	DuplicateRows int
	// DefaultPasswordAccounts 是实际导入后使用默认密码的账号数（不包含被去重的行）。
	DefaultPasswordAccounts int
}

// ExternalCSVError 汇总服务器清单中的格式与数据问题，消息不包含任何密码内容。
type ExternalCSVError struct {
	problems []string
	omitted  int
}

// Error 返回便于页面直接展示的中文错误信息。
func (e *ExternalCSVError) Error() string {
	message := strings.Join(e.problems, "；")
	if e.omitted > 0 {
		message += fmt.Sprintf("；另有 %d 个问题未显示", e.omitted)
	}
	return message
}

type externalCSVProblems struct {
	items   []string
	omitted int
}

func (p *externalCSVProblems) add(format string, args ...any) {
	if len(p.items) >= externalCSVMaxReportedProblems {
		p.omitted++
		return
	}
	p.items = append(p.items, fmt.Sprintf(format, args...))
}

func (p *externalCSVProblems) err() error {
	if len(p.items) == 0 {
		return nil
	}
	return &ExternalCSVError{problems: p.items, omitted: p.omitted}
}

type externalCSVColumn int

const (
	externalColUnknown externalCSVColumn = iota
	externalColName
	externalColHost
	externalColUsername
	externalColGroup
	externalColPort
	externalColPassword
	externalColDefault
	externalColServerNote
	externalColAccountNote
	externalColMonitor
	externalColDiskMounts
)

var externalCSVHeaders = map[string]externalCSVColumn{
	ExternalCSVHeaderName:        externalColName,
	ExternalCSVHeaderHost:        externalColHost,
	ExternalCSVHeaderUsername:    externalColUsername,
	ExternalCSVHeaderGroup:       externalColGroup,
	ExternalCSVHeaderPort:        externalColPort,
	ExternalCSVHeaderPassword:    externalColPassword,
	ExternalCSVHeaderDefault:     externalColDefault,
	ExternalCSVHeaderServerNote:  externalColServerNote,
	ExternalCSVHeaderAccountNote: externalColAccountNote,
	ExternalCSVHeaderMonitor:     externalColMonitor,
	ExternalCSVHeaderDiskMounts:  externalColDiskMounts,
}

type externalCSVRow struct {
	server         ServerInput
	account        ServerAccountInput
	defaultAccount bool
	line           int
	defaultedPass  bool
}

type externalCSVRowKey struct {
	Name           string
	Group          string
	Host           string
	Port           int
	ServerNote     string
	Username       string
	Password       string
	AccountNote    string
	DefaultMarked  bool
	MonitorEnabled bool
	DiskMounts     string
}

// ParseExternalServerCSV 解析、规范化并校验外部服务器清单 CSV。
// 所有可选列缺省或留空时使用约定默认值；规范化后完全相同的行只保留第一条。
// 任一问题都会使整份文件校验失败，不返回部分结果。
func ParseExternalServerCSV(data []byte) (*ExternalCSVImport, error) {
	if !utf8.Valid(data) {
		return nil, &ExternalCSVError{problems: []string{"文件不是有效的 UTF-8 编码，请另存为 UTF-8 CSV"}}
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	reader := csv.NewReader(bytes.NewReader(data))
	reader.FieldsPerRecord = -1

	headerRecord, err := reader.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, &ExternalCSVError{problems: []string{"文件为空，缺少表头"}}
		}
		return nil, csvReadError(err)
	}
	headerLine, _ := reader.FieldPos(0)
	columns, err := parseExternalCSVHeader(headerRecord, headerLine)
	if err != nil {
		return nil, err
	}

	problems := &externalCSVProblems{}
	rows := make([]externalCSVRow, 0)
	seenRows := make(map[externalCSVRowKey]struct{})
	duplicates := 0
	rawRows := 0
	for {
		record, readErr := reader.Read()
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, csvReadError(readErr)
		}
		line, _ := reader.FieldPos(0)
		rawRows++
		if rawRows > externalCSVMaxRows {
			return nil, &ExternalCSVError{problems: []string{fmt.Sprintf("有效数据行不能超过 %d 行，请拆分文件后导入", externalCSVMaxRows)}}
		}
		if len(record) != len(headerRecord) {
			problems.add("第 %d 行有 %d 列，与表头的 %d 列不一致", line, len(record), len(headerRecord))
			continue
		}
		row, ok := normalizeExternalCSVRow(record, columns, line, problems)
		if !ok {
			continue
		}
		monitorEnabled := row.server.MonitorEnabled == nil || *row.server.MonitorEnabled
		key := externalCSVRowKey{
			Name: row.server.Name, Group: row.server.Group, Host: row.server.Host,
			Port: row.server.Port, ServerNote: row.server.Description,
			Username: row.account.Username, Password: row.account.Password,
			AccountNote: row.account.Description, DefaultMarked: row.defaultAccount,
			MonitorEnabled: monitorEnabled, DiskMounts: strings.Join(row.server.DiskMounts, "\x00"),
		}
		if _, exists := seenRows[key]; exists {
			duplicates++
			continue
		}
		seenRows[key] = struct{}{}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		if problems.err() != nil {
			return nil, problems.err()
		}
		return nil, &ExternalCSVError{problems: []string{"文件没有数据行，至少需要一个账号"}}
	}

	servers, defaultedAccounts := groupExternalCSVRows(rows, problems)
	if err := problems.err(); err != nil {
		return nil, err
	}
	return &ExternalCSVImport{
		Servers: servers, DuplicateRows: duplicates, DefaultPasswordAccounts: defaultedAccounts,
	}, nil
}

// csvReadError 将标准库 CSV 解析错误转换为包含起始行号的中文提示。
func csvReadError(err error) error {
	var parseErr *csv.ParseError
	if errors.As(err, &parseErr) {
		return &ExternalCSVError{problems: []string{fmt.Sprintf("第 %d 行 CSV 格式错误，请检查引号与分隔符", parseErr.Line)}}
	}
	return &ExternalCSVError{problems: []string{"CSV 文件无法解析，请检查文件格式"}}
}

// parseExternalCSVHeader 校验表头名称并返回每一列对应的字段。
func parseExternalCSVHeader(record []string, line int) ([]externalCSVColumn, error) {
	problems := &externalCSVProblems{}
	columns := make([]externalCSVColumn, 0, len(record))
	seen := make(map[externalCSVColumn]bool)
	for _, raw := range record {
		name := strings.TrimSpace(raw)
		column, ok := externalCSVHeaders[name]
		if !ok {
			if name == "" {
				problems.add("第 %d 行表头存在空列名", line)
			} else {
				problems.add("第 %d 行表头“%s”不受支持", line, name)
			}
			columns = append(columns, externalColUnknown)
			continue
		}
		if seen[column] {
			problems.add("第 %d 行表头“%s”重复", line, name)
		}
		seen[column] = true
		columns = append(columns, column)
	}
	for _, requiredColumn := range []struct {
		column externalCSVColumn
		label  string
	}{
		{externalColName, ExternalCSVHeaderName},
		{externalColHost, ExternalCSVHeaderHost},
		{externalColUsername, ExternalCSVHeaderUsername},
	} {
		if !seen[requiredColumn.column] {
			problems.add("表头缺少必需列“%s”", requiredColumn.label)
		}
	}
	if err := problems.err(); err != nil {
		return nil, err
	}
	return columns, nil
}

// normalizeExternalCSVRow 将一行单元格转换为已规范化的服务器与账号输入。
func normalizeExternalCSVRow(record []string, columns []externalCSVColumn, line int, problems *externalCSVProblems) (externalCSVRow, bool) {
	values := make(map[externalCSVColumn]string, len(columns))
	for i, column := range columns {
		if column == externalColUnknown {
			continue
		}
		if strings.ContainsAny(record[i], "\r\n") || strings.IndexByte(record[i], 0) >= 0 {
			problems.add("第 %d 行“%s”单元格不能包含换行或空字符", line, columnLabel(column))
			return externalCSVRow{}, false
		}
		values[column] = record[i]
	}
	port := 22
	if rawPort, exists := values[externalColPort]; exists && strings.TrimSpace(rawPort) != "" {
		parsed, err := strconv.Atoi(strings.TrimSpace(rawPort))
		if err != nil {
			problems.add("第 %d 行端口“%s”不是有效的整数", line, strings.TrimSpace(rawPort))
			return externalCSVRow{}, false
		}
		if parsed < 1 || parsed > 65535 {
			problems.add("第 %d 行端口必须在 1 到 65535 之间", line)
			return externalCSVRow{}, false
		}
		port = parsed
	}
	defaultMarked := false
	if rawDefault := strings.TrimSpace(values[externalColDefault]); rawDefault != "" {
		if rawDefault != "是" {
			problems.add("第 %d 行“默认”只能填写“是”或留空", line)
			return externalCSVRow{}, false
		}
		defaultMarked = true
	}
	password := ExternalServerImportPassword
	defaultedPassword := true
	if rawPassword, exists := values[externalColPassword]; exists && rawPassword != "" {
		password = rawPassword
		defaultedPassword = false
	}

	var monitorEnabled *bool
	if rawMonitor := strings.TrimSpace(values[externalColMonitor]); rawMonitor != "" {
		switch strings.ToLower(rawMonitor) {
		case "是", "true", "1", "开启":
			value := true
			monitorEnabled = &value
		case "否", "false", "0", "关闭":
			value := false
			monitorEnabled = &value
		default:
			problems.add("第 %d 行“%s”只能填写“是”“否”或留空", line, ExternalCSVHeaderMonitor)
			return externalCSVRow{}, false
		}
	}
	var mounts []string
	if rawMounts, exists := values[externalColDiskMounts]; exists && strings.TrimSpace(rawMounts) != "" {
		parsed, err := ParseDiskMountsInput(rawMounts)
		if err != nil {
			problems.add("第 %d 行“%s”无效：%s", line, ExternalCSVHeaderDiskMounts, err.Error())
			return externalCSVRow{}, false
		}
		mounts = parsed
	}
	server, err := normalizeServerInput(ServerInput{
		Name: values[externalColName], Group: values[externalColGroup],
		Host: values[externalColHost], Port: port, Description: values[externalColServerNote],
		MonitorEnabled: monitorEnabled, DiskMounts: mounts,
	})
	if err != nil {
		problems.add("第 %d 行服务器信息无效：%s", line, err.Error())
		return externalCSVRow{}, false
	}
	account, err := normalizeServerAccountInput(ServerAccountInput{
		Username: values[externalColUsername], AuthType: AuthPassword,
		Password: password, Description: values[externalColAccountNote],
	})
	if err != nil {
		problems.add("第 %d 行账号信息无效：%s", line, err.Error())
		return externalCSVRow{}, false
	}
	return externalCSVRow{
		server: server, account: account, defaultAccount: defaultMarked,
		line: line, defaultedPass: defaultedPassword,
	}, true
}

// columnLabel 返回字段对应的中文表头名称，用于错误定位。
func columnLabel(column externalCSVColumn) string {
	for label, value := range externalCSVHeaders {
		if value == column {
			return label
		}
	}
	return "未知列"
}

// groupExternalCSVRows 按“分组 + 名称”合并多账号服务器，并确定默认账号。
func groupExternalCSVRows(rows []externalCSVRow, problems *externalCSVProblems) ([]ImportedServer, int) {
	type serverBuilder struct {
		server        ImportedServer
		line          int
		usernames     map[string]int
		defaultIndex  int
		defaultCount  int
		defaultLine   int
		defaultedPass int
	}
	type serverKey struct{ group, name string }
	builders := make([]*serverBuilder, 0)
	byKey := make(map[serverKey]*serverBuilder)
	totalAccounts := 0
	for _, row := range rows {
		key := serverKey{group: row.server.Group, name: row.server.Name}
		builder := byKey[key]
		if builder != nil {
			existing := builder.server.Input
			if existing.Host != row.server.Host || existing.Port != row.server.Port || existing.Description != row.server.Description {
				problems.add("第 %d 行与第 %d 行属于同名服务器“%s”，但主机、端口或服务器备注不一致", row.line, builder.line, row.server.Name)
				continue
			}
			if !monitorEnabledEqual(existing.MonitorEnabled, row.server.MonitorEnabled) || !stringSlicesEqual(existing.DiskMounts, row.server.DiskMounts) {
				problems.add("第 %d 行与第 %d 行属于同名服务器“%s”，但资源监控设置不一致", row.line, builder.line, row.server.Name)
				continue
			}
			lowerName := strings.ToLower(row.account.Username)
			if firstLine, exists := builder.usernames[lowerName]; exists {
				problems.add("第 %d 行与第 %d 行的用户名“%s”重复，但配置不同", row.line, firstLine, row.account.Username)
				continue
			}
		} else {
			if len(builders) >= externalCSVMaxServers {
				problems.add("服务器数量不能超过 %d 台，请拆分文件后导入", externalCSVMaxServers)
				break
			}
			builder = &serverBuilder{
				server: ImportedServer{Input: row.server, HostKeyFingerprint: ""},
				line:   row.line, usernames: make(map[string]int),
			}
			byKey[key] = builder
			builders = append(builders, builder)
		}
		if totalAccounts >= externalCSVMaxAccounts {
			problems.add("账号总数不能超过 %d 个，请拆分文件后导入", externalCSVMaxAccounts)
			break
		}
		if len(builder.server.Accounts) >= MaxServerAccounts {
			problems.add("第 %d 行服务器“%s”的账号不能超过 %d 个", row.line, row.server.Name, MaxServerAccounts)
			continue
		}
		builder.usernames[strings.ToLower(row.account.Username)] = row.line
		index := len(builder.server.Accounts)
		builder.server.Accounts = append(builder.server.Accounts, row.account)
		totalAccounts++
		if row.defaultAccount {
			builder.defaultCount++
			builder.defaultIndex = index
			builder.defaultLine = row.line
		}
		if row.defaultedPass {
			builder.defaultedPass++
		}
	}

	servers := make([]ImportedServer, 0, len(builders))
	defaultedAccounts := 0
	for _, builder := range builders {
		if builder.defaultCount > 1 {
			problems.add("第 %d 行服务器“%s”有多个账号标记为默认", builder.defaultLine, builder.server.Input.Name)
			continue
		}
		builder.server.DefaultAccountIndex = builder.defaultIndex
		servers = append(servers, builder.server)
		defaultedAccounts += builder.defaultedPass
	}
	return servers, defaultedAccounts
}

// monitorEnabledEqual 判断两个监控开关指针是否等价（nil 视为默认开启）。
func monitorEnabledEqual(left, right *bool) bool {
	leftValue := left == nil || *left
	rightValue := right == nil || *right
	return leftValue == rightValue
}

// stringSlicesEqual 判断两个字符串切片是否长度与内容完全相同。
func stringSlicesEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
