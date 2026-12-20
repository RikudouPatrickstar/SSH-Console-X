package projectexchange

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// testMaxPackageBytes 是测试中使用的迁移包大小上限（16 MiB）。
const testMaxPackageBytes = 16 << 20

// testProject 返回包含密码、私钥与易混淆 YAML 标量的测试项目。
func testProject() Project {
	return Project{
		Name:        "生产环境",
		Description: "核心业务服务器 # 不是注释",
		Servers: []Server{
			{
				Name:               "密码节点",
				Group:              "生产环境",
				Host:               "192.0.2.10",
				Port:               2222,
				HostKeyFingerprint: "SHA256:password-node",
				Description:        "YAML 布尔样式密码",
				Accounts: []Account{
					{
						Label:       "运维 root",
						Username:    "root",
						AuthType:    "password",
						Password:    "true",
						Description: "YAML 布尔样式密码",
					},
					{
						Label:       "部署账号",
						Username:    "deploy",
						AuthType:    "key",
						PrivateKey:  "-----BEGIN OPENSSH PRIVATE KEY-----\nsecret-key-material\n-----END OPENSSH PRIVATE KEY-----\n",
						Passphrase:  "null",
						Description: "部署专用",
					},
				},
				DefaultAccountIndex: 0,
			},
			{
				Name:  "私钥节点",
				Group: "数据库",
				Host:  "192.0.2.11",
				Port:  22,
				Accounts: []Account{
					{
						Username:    "deploy",
						AuthType:    "key",
						PrivateKey:  "-----BEGIN OPENSSH PRIVATE KEY-----\nsecret-key-material\n-----END OPENSSH PRIVATE KEY-----\n",
						Passphrase:  "null",
						Description: "123456",
					},
				},
				DefaultAccountIndex: 0,
			},
			{
				Name: "特殊字符节点",
				Host: "192.0.2.12",
				Port: 22,
				Accounts: []Account{
					{
						Username:   "ops",
						AuthType:   "password",
						Password:   "#secret: value\nwith newline",
						Passphrase: " 保留首尾空格 ",
					},
				},
				DefaultAccountIndex: 0,
			},
		},
	}
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	project := testProject()
	const password = "export-pass-1234"

	exported, err := Encode(project, password)
	if err != nil {
		t.Fatalf("加密导出项目失败：%v", err)
	}
	text := string(exported)
	if !strings.HasPrefix(text, "# SSH控制台-X 项目迁移包") {
		t.Fatalf("导出文件应以说明注释开头：%s", text)
	}
	if !strings.Contains(text, "format: ssh-console-x-project") ||
		!strings.Contains(text, "algorithm: argon2id") ||
		!strings.Contains(text, "algorithm: aes-256-gcm") ||
		!strings.Contains(text, "ciphertext:") {
		t.Fatalf("导出文件应包含完整 YAML 信封：%s", text)
	}
	for _, plaintext := range []string{
		"生产环境",
		"192.0.2.10",
		"secret-key-material",
		"password-node",
		"#secret: value",
	} {
		if strings.Contains(text, plaintext) {
			t.Fatalf("未加密的外层文件不应包含明文内容 %q：%s", plaintext, text)
		}
	}

	document, err := Decode(exported, password, testMaxPackageBytes)
	if err != nil {
		t.Fatalf("解密读取项目迁移包失败：%v", err)
	}
	if document.Schema != PayloadSchema {
		t.Fatalf("载荷版本不正确：%d", document.Schema)
	}
	if document.ExportedAt.IsZero() || time.Since(document.ExportedAt) > time.Minute {
		t.Fatalf("导出时间不正确：%v", document.ExportedAt)
	}
	if !reflect.DeepEqual(document.Project, project) {
		t.Fatalf("项目载荷还原不一致\n期望：%+v\n实际：%+v", project, document.Project)
	}
}

func TestDecodeWrongPasswordAndTampering(t *testing.T) {
	exported, err := Encode(testProject(), "export-pass-1234")
	if err != nil {
		t.Fatalf("加密导出项目失败：%v", err)
	}
	text := string(exported)

	if _, err := Decode(exported, "wrong-password", testMaxPackageBytes); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("错误密码应返回 ErrDecrypt，实际：%v", err)
	}

	// 修改 KDF time 为另一个仍在允许范围内的值，AAD 改变后必须认证失败。
	tamperedHeader := strings.Replace(text, "time: 3", "time: 2", 1)
	if tamperedHeader == text {
		t.Fatal("测试未找到 KDF time 字段")
	}
	if _, err := Decode([]byte(tamperedHeader), "export-pass-1234", testMaxPackageBytes); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("篡改 KDF 参数应导致认证失败，实际：%v", err)
	}

	// 修改密文中的一个 Base64 字符。
	lines := strings.Split(text, "\n")
	tamperedCiphertext := make([]string, len(lines))
	copy(tamperedCiphertext, lines)
	changed := false
	for i, line := range tamperedCiphertext {
		if !strings.HasPrefix(strings.TrimSpace(line), "ciphertext:") {
			continue
		}
		prefix := line[:strings.Index(line, "ciphertext:")+len("ciphertext:")]
		value := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		if value == "" {
			continue
		}
		replacement := "A"
		if value[0] == 'A' {
			replacement = "B"
		}
		line = prefix + " " + replacement + value[1:]
		tamperedCiphertext[i] = line
		changed = true
		break
	}
	if !changed {
		t.Fatal("测试未找到单行密文字段")
	}
	if _, err := Decode([]byte(strings.Join(tamperedCiphertext, "\n")), "export-pass-1234", testMaxPackageBytes); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("篡改密文应导致认证失败，实际：%v", err)
	}

	// 篡改格式版本、格式名称与 KDF 上限应返回明确错误。
	unsupported := strings.Replace(text, "version: 1", "version: 2", 1)
	if _, err := Decode([]byte(unsupported), "export-pass-1234", testMaxPackageBytes); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("不支持的版本应返回 ErrUnsupportedVersion，实际：%v", err)
	}
	badFormat := strings.Replace(text, "format: ssh-console-x-project", "format: other-format", 1)
	if _, err := Decode([]byte(badFormat), "export-pass-1234", testMaxPackageBytes); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("错误格式标识应返回 ErrInvalidPackage，实际：%v", err)
	}
	hugeKDF := strings.Replace(text, "memory_kib: 65536", "memory_kib: 1048576", 1)
	if _, err := Decode([]byte(hugeKDF), "export-pass-1234", testMaxPackageBytes); !errors.Is(err, ErrInvalidKDF) {
		t.Fatalf("超出范围的 KDF 参数应返回 ErrInvalidKDF，实际：%v", err)
	}
	badAlgorithm := strings.Replace(text, "algorithm: argon2id", "algorithm: scrypt", 1)
	if _, err := Decode([]byte(badAlgorithm), "export-pass-1234", testMaxPackageBytes); !errors.Is(err, ErrInvalidKDF) {
		t.Fatalf("不支持的 KDF 算法应返回 ErrInvalidKDF，实际：%v", err)
	}
}

func TestDecodeAllowsYAMLFormattingChanges(t *testing.T) {
	exported, err := Encode(testProject(), "export-pass-1234")
	if err != nil {
		t.Fatalf("加密导出项目失败：%v", err)
	}
	// 注释、空行与 CRLF 换行不影响按规范化头部计算的 AAD。
	reformatted := "# 额外注释\r\n\r\n" + strings.ReplaceAll(string(exported), "\n", "\r\n")
	document, err := Decode([]byte(reformatted), "export-pass-1234", testMaxPackageBytes)
	if err != nil {
		t.Fatalf("YAML 注释与换行变化不应影响导入：%v", err)
	}
	if !reflect.DeepEqual(document.Project, testProject()) {
		t.Fatalf("格式化变化后项目载荷不一致：%+v", document.Project)
	}
}

func TestDecodeRejectsStrictYAMLContent(t *testing.T) {
	const password = "export-pass-1234"
	exported, err := Encode(testProject(), password)
	if err != nil {
		t.Fatalf("加密导出项目失败：%v", err)
	}

	// 多文档 YAML 应被拒绝。
	multiDoc := append(append([]byte{}, exported...), []byte("\n---\nformat: ssh-console-x-project\n")...)
	if _, err := Decode(multiDoc, password, testMaxPackageBytes); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("多文档信封应返回 ErrInvalidPackage，实际：%v", err)
	}

	// 外层未知字段应被拒绝。
	unknownOuter := strings.Replace(string(exported), "version: 1\n", "version: 1\nextra_field: true\n", 1)
	if _, err := Decode([]byte(unknownOuter), password, testMaxPackageBytes); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("外层未知字段应返回 ErrInvalidPackage，实际：%v", err)
	}

	// 加密载荷中的未知字段应被拒绝。
	payloadWithUnknown, err := sealPayload([]byte("schema: 2\nexported_at: 2026-12-20T00:00:00Z\nproject:\n  name: 测试\n  description: ''\n  servers: []\nextra_field: true\n"), password)
	if err != nil {
		t.Fatalf("生成测试载荷失败：%v", err)
	}
	if _, err := Decode(payloadWithUnknown, password, testMaxPackageBytes); !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("载荷未知字段应返回 ErrInvalidPayload，实际：%v", err)
	}

	// 不支持的载荷 schema 应被拒绝。
	payloadWithSchema, err := sealPayload([]byte("schema: 3\nexported_at: 2026-12-20T00:00:00Z\nproject:\n  name: 测试\n  description: ''\n  servers: []\n"), password)
	if err != nil {
		t.Fatalf("生成测试载荷失败：%v", err)
	}
	if _, err := Decode(payloadWithSchema, password, testMaxPackageBytes); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("不支持的载荷版本应返回 ErrUnsupportedVersion，实际：%v", err)
	}
}

func TestEncodePasswordAndSizeValidation(t *testing.T) {
	if err := ValidatePassword("12345"); err == nil || !strings.Contains(err.Error(), "不能少于 6") {
		t.Fatalf("短导出密码应校验失败，实际：%v", err)
	}
	if _, err := Encode(testProject(), "12345"); err == nil {
		t.Fatal("Encode 应拒绝过短的导出密码")
	}
	if err := ValidatePassword("123456"); err != nil {
		t.Fatalf("6 位导出密码应允许使用：%v", err)
	}
	if err := ValidatePassword(strings.Repeat("密", 129)); err == nil || !strings.Contains(err.Error(), "不能超过 128") {
		t.Fatalf("过长的导出密码应校验失败，实际：%v", err)
	}
	if _, err := Decode([]byte(" \n\t"), "export-pass-1234", testMaxPackageBytes); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("空文件应返回 ErrInvalidPackage，实际：%v", err)
	}
	if _, err := Decode(make([]byte, testMaxPackageBytes+1), "export-pass-1234", testMaxPackageBytes); !errors.Is(err, ErrPackageTooLarge) {
		t.Fatalf("超大文件应返回 ErrPackageTooLarge，实际：%v", err)
	}
	if _, err := Decode(make([]byte, 1024), "export-pass-1234", 512); !errors.Is(err, ErrPackageTooLarge) {
		t.Fatalf("超过调用方限制的文件应返回 ErrPackageTooLarge，实际：%v", err)
	}
}

func TestDecodeRejectsInvalidPasswordLength(t *testing.T) {
	exported, err := Encode(testProject(), "export-pass-1234")
	if err != nil {
		t.Fatalf("生成测试迁移包失败：%v", err)
	}
	if _, err := Decode(exported, "12345", testMaxPackageBytes); !errors.Is(err, ErrInvalidPassword) {
		t.Fatalf("过短的导入密码应返回 ErrInvalidPassword，实际：%v", err)
	}
	if _, err := Decode(exported, strings.Repeat("密", MaxPasswordRunes+1), testMaxPackageBytes); !errors.Is(err, ErrInvalidPassword) {
		t.Fatalf("过长的导入密码应返回 ErrInvalidPassword，实际：%v", err)
	}
}

func TestGeneratePasswordFormat(t *testing.T) {
	for i := 0; i < 50; i++ {
		password, err := GeneratePassword()
		if err != nil {
			t.Fatalf("生成导出密码失败：%v", err)
		}
		if len(password) != 6 {
			t.Fatalf("导出密码应为 6 位字母数字，实际：%q", password)
		}
		for _, r := range password {
			isDigit := r >= '0' && r <= '9'
			isUpper := r >= 'A' && r <= 'Z'
			isLower := r >= 'a' && r <= 'z'
			if !isDigit && !isUpper && !isLower {
				t.Fatalf("导出密码只能包含数字与大小写字母，实际：%q", password)
			}
		}
		if err := ValidatePassword(password); err != nil {
			t.Fatalf("自动生成的导出密码应通过校验：%v", err)
		}
	}
}
