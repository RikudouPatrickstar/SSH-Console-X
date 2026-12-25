package config

import (
	"strings"
	"testing"
)

func TestParseExternalServerCSVDefaultsAndDedup(t *testing.T) {
	data := "名称,主机,用户名\nweb-01,10.0.0.11,root\nweb-01,10.0.0.11,root\nweb-01,10.0.0.11,deploy\n"
	got, err := ParseExternalServerCSV([]byte(data))
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if got.DuplicateRows != 1 || got.DefaultPasswordAccounts != 2 {
		t.Fatalf("统计不正确：重复 %d，默认密码 %d", got.DuplicateRows, got.DefaultPasswordAccounts)
	}
	if len(got.Servers) != 1 {
		t.Fatalf("应合并为一台服务器，实际 %d 台", len(got.Servers))
	}
	server := got.Servers[0]
	if server.Input.Name != "web-01" || server.Input.Host != "10.0.0.11" || server.Input.Port != 22 || server.Input.Group != "" {
		t.Fatalf("服务器默认值不正确：%+v", server.Input)
	}
	if len(server.Accounts) != 2 || server.DefaultAccountIndex != 0 {
		t.Fatalf("账号合并或默认账号不正确：%+v", server)
	}
	for _, account := range server.Accounts {
		if account.AuthType != AuthPassword || account.Password != ExternalServerImportPassword {
			t.Fatalf("账号默认密码或认证方式不正确：%+v", account)
		}
	}
}

func TestParseExternalServerCSVNormalizesBeforeDedup(t *testing.T) {
	data := "名称,主机,端口,用户名,密码,默认\nweb,host, ,root,,\nweb,host,22,root,123456,"
	got, err := ParseExternalServerCSV([]byte(data))
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if got.DuplicateRows != 1 || len(got.Servers) != 1 || len(got.Servers[0].Accounts) != 1 {
		t.Fatalf("补全默认值后相同的行应去重：%+v", got)
	}

	// 显式的默认标记属于配置差异，不能被当作重复行静默删除。
	data = "名称,主机,用户名,默认\nweb,host,root,\nweb,host,root,是"
	if _, err := ParseExternalServerCSV([]byte(data)); err == nil || !strings.Contains(err.Error(), "用户名“root”重复") {
		t.Fatalf("默认标记不同应报用户名冲突，实际：%v", err)
	}
}

func TestParseExternalServerCSVFullColumns(t *testing.T) {
	data := "\ufeff用户名,名称,分组,主机,端口,密码,默认,服务器备注,账号备注\n" +
		"deploy,官网-01,生产,10.0.0.11,2222,\"p@ss,word\",是,前端节点,部署账号\n" +
		"root,官网-01,生产,10.0.0.11,2222,  ,,前端节点,应急账号\n" +
		"admin,测试机,,test.example.com,,change-me,,,测试\n" +
		"blank,默认机,,default.example.com,,,,,\n"
	got, err := ParseExternalServerCSV([]byte(data))
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if len(got.Servers) != 3 || len(got.Servers[0].Accounts) != 2 || len(got.Servers[1].Accounts) != 1 {
		t.Fatalf("表头顺序、多账号或分组处理不正确：%+v", got.Servers)
	}
	first := got.Servers[0]
	if first.Input.Group != "生产" || first.Input.Port != 2222 || first.Input.Description != "前端节点" || first.DefaultAccountIndex != 0 {
		t.Fatalf("第一台服务器解析不正确：%+v", first)
	}
	if first.Accounts[0].Password != "p@ss,word" || first.Accounts[1].Password != "  " {
		t.Fatalf("密码应只去掉 CSV 引号且保留空格：%q %q", first.Accounts[0].Password, first.Accounts[1].Password)
	}
	second := got.Servers[1]
	if second.Input.Port != 22 || second.Input.Group != "" || second.DefaultAccountIndex != 0 || second.Accounts[0].Password != "change-me" {
		t.Fatalf("第二台服务器默认值不正确：%+v", second)
	}
	if got.DefaultPasswordAccounts != 1 || got.Servers[2].Accounts[0].Password != ExternalServerImportPassword {
		t.Fatalf("空白密码单元格应使用默认密码且计入统计，实际：%d %+v", got.DefaultPasswordAccounts, got.Servers[2])
	}
}

func TestParseExternalServerCSVDefaultAccountSelection(t *testing.T) {
	data := "名称,主机,用户名,默认\nweb,host,first,\nweb,host,second,是\n"
	got, err := ParseExternalServerCSV([]byte(data))
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if got.Servers[0].DefaultAccountIndex != 1 {
		t.Fatalf("应使用显式标记的默认账号，实际索引 %d", got.Servers[0].DefaultAccountIndex)
	}
}

func TestParseExternalServerCSVRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{"空文件", "", "文件为空"},
		{"缺少必需表头", "名称,主机\nweb,host\n", "缺少必需列"},
		{"未知表头", "名称,主机,用户名,密钥\nweb,host,root,x\n", "不受支持"},
		{"重复表头", "名称,主机,用户名,主机\nweb,host,root,host\n", "重复"},
		{"列数不一致", "名称,主机,用户名\nweb,host\n", "列不一致"},
		{"默认值非法", "名称,主机,用户名,默认\nweb,host,root,否\n", "只能填写"},
		{"端口为零", "名称,主机,用户名,端口\nweb,host,root,0\n", "1 到 65535"},
		{"多个默认账号", "名称,主机,用户名,默认\nweb,host,a,是\nweb,host,b,是\n", "多个账号标记为默认"},
		{"服务器字段冲突", "名称,主机,用户名\nweb,host1,a\nweb,host2,b\n", "主机、端口或服务器备注不一致"},
		{"用户名冲突", "名称,主机,用户名,密码\nweb,host,a,one\nweb,host,a,two\n", "用户名“a”重复"},
		{"缺少用户名", "名称,主机,用户名\nweb,host,\n", "SSH 登录用户名不能为空"},
		{"单元格换行", "名称,主机,用户名\nweb,host,\"a\nb\"\n", "不能包含换行"},
		{"非 UTF-8", "名称,主机,用户名\nweb,host,\xff\n", "UTF-8"},
		{"没有数据", "名称,主机,用户名\n", "没有数据行"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseExternalServerCSV([]byte(tt.data))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("期望包含 %q 的错误，实际：%v", tt.want, err)
			}
		})
	}
}

func TestParseExternalServerCSVMonitorColumns(t *testing.T) {
	data := "名称,主机,用户名,资源监控,监控磁盘挂载点\nweb,host,root,否,\"/,/data/\"\n"
	got, err := ParseExternalServerCSV([]byte(data))
	if err != nil {
		t.Fatalf("解析带资源监控列的 CSV 失败：%v", err)
	}
	input := got.Servers[0].Input
	if input.MonitorEnabled == nil || *input.MonitorEnabled {
		t.Fatalf("资源监控列“否”应关闭监控：%+v", input.MonitorEnabled)
	}
	if len(input.DiskMounts) != 2 || input.DiskMounts[0] != "/" || input.DiskMounts[1] != "/data" {
		t.Fatalf("挂载点应解析、规范化并去重：%v", input.DiskMounts)
	}
	// 留空时默认开启且挂载点为默认值。
	got, err = ParseExternalServerCSV([]byte("名称,主机,用户名,资源监控,监控磁盘挂载点\nweb2,host,root,,\"\"\n"))
	if err != nil {
		t.Fatalf("解析留空监控列失败：%v", err)
	}
	if got.Servers[0].Input.MonitorEnabled != nil || len(got.Servers[0].Input.DiskMounts) != 0 {
		t.Fatalf("留空监控列应保持默认：%+v", got.Servers[0].Input)
	}
	// 非法监控取值应报错。
	if _, err := ParseExternalServerCSV([]byte("名称,主机,用户名,资源监控\nweb3,host,root,maybe\n")); err == nil {
		t.Fatal("非法资源监控取值应报错")
	}
	// 同名服务器监控配置不一致应报错。
	bad := "名称,主机,用户名,监控磁盘挂载点\nweb4,host,root,\"/,/data\"\nweb4,host,deploy,\n"
	if _, err := ParseExternalServerCSV([]byte(bad)); err == nil {
		t.Fatal("同名服务器资源监控配置不一致应报错")
	}
}

func TestParseExternalServerCSVLegacyWithoutMonitorColumns(t *testing.T) {
	// 旧版 CSV 不含资源监控与挂载点列时，应按默认开启并统计 "/" 处理。
	data := "名称,主机,用户名\nweb,host,root\n"
	got, err := ParseExternalServerCSV([]byte(data))
	if err != nil {
		t.Fatalf("解析不含监控列的旧 CSV 失败：%v", err)
	}
	input := got.Servers[0].Input
	if input.MonitorEnabled != nil || len(input.DiskMounts) != 0 {
		t.Fatalf("缺少监控列时应保持默认值：%+v", input)
	}
	server := &Server{MonitorEnabled: input.MonitorEnabled, DiskMounts: input.DiskMounts}
	if !server.MonitoringEnabled() {
		t.Fatal("缺少监控列时应默认开启资源监控")
	}
	mounts := server.EffectiveDiskMounts()
	if len(mounts) != 1 || mounts[0] != "/" {
		t.Fatalf("缺少挂载点列时应默认统计 /：%v", mounts)
	}
}

func TestParseExternalServerCSVTreatsBlankAndRootMountsAsEquivalent(t *testing.T) {
	// 同一服务器多账号：一行挂载点留空、一行显式填写 "/"，两者都表示默认统计 "/"。
	data := "名称,主机,用户名,监控磁盘挂载点\nweb,host,root,\nweb,host,deploy,\"/\"\n"
	got, err := ParseExternalServerCSV([]byte(data))
	if err != nil {
		t.Fatalf("留空与显式 / 应视为一致：%v", err)
	}
	if len(got.Servers) != 1 || len(got.Servers[0].Accounts) != 2 {
		t.Fatalf("应合并为两台账号的同一服务器：%+v", got.Servers)
	}

	// 相同账号行仅在挂载点留空与显式 "/" 上不同，应按补全默认值后去重。
	data = "名称,主机,用户名,监控磁盘挂载点\nweb,host,root,\nweb,host,root,\"/\"\n"
	got, err = ParseExternalServerCSV([]byte(data))
	if err != nil {
		t.Fatalf("留空与显式 / 的重复行应去重：%v", err)
	}
	if got.DuplicateRows != 1 || len(got.Servers) != 1 || len(got.Servers[0].Accounts) != 1 {
		t.Fatalf("重复行统计不正确：%+v", got)
	}
	if len(got.Servers[0].Input.DiskMounts) != 0 {
		t.Fatalf("保留首行默认挂载点时不应写入显式挂载点：%v", got.Servers[0].Input.DiskMounts)
	}
}
