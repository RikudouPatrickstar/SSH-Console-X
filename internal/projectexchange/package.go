package projectexchange

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/argon2"
	"gopkg.in/yaml.v3"
)

// 项目迁移包格式与大小限制。
const (
	// FileExtension 是项目迁移包使用的扩展名。
	FileExtension = ".scx-proj"
	// FormatName 是外层信封中标识文件类型的固定值。
	FormatName = "ssh-console-x-project"
	// FormatVersion 是外层信封格式版本。
	FormatVersion = 1
	// PayloadSchema 是解密后项目载荷的结构版本。
	PayloadSchema = 2
	// MinPasswordRunes 是设置导出密码时的最小字符数。
	MinPasswordRunes = 6
	// MaxPasswordRunes 是导出密码允许的最大字符数。
	MaxPasswordRunes = 128
)

// 项目迁移包各字段的固定算法名称。
const (
	kdfAlgorithm    = "argon2id"
	cipherAlgorithm = "aes-256-gcm"
)

// Argon2id 默认参数与允许导入的参数范围。
const (
	defaultKDFTime      = 3
	defaultKDFMemoryKiB = 64 * 1024
	defaultKDFThreads   = 4
	minKDFTime          = 1
	maxKDFTime          = 10
	minKDFMemoryKiB     = 16 * 1024
	maxKDFMemoryKiB     = 256 * 1024
	minKDFThreads       = 1
	maxKDFThreads       = 8
	derivedKeyBytes     = 32
	saltBytes           = 16
	nonceBytes          = 12
)

// 常见错误，便于 Web 层转换为对应的中文提示。
var (
	ErrInvalidPackage     = errors.New("项目迁移包格式无效")
	ErrUnsupportedVersion = errors.New("不支持的项目迁移包版本")
	ErrInvalidKDF         = errors.New("项目迁移包加密参数无效")
	ErrDecrypt            = errors.New("导入密码错误或文件已损坏")
	ErrInvalidPayload     = errors.New("项目迁移包内容无效")
	ErrPackageTooLarge    = errors.New("项目迁移包超过大小限制")
	ErrInvalidPassword    = errors.New("导出密码长度不符合要求")
)

const packageHeader = `# SSH控制台-X 项目迁移包
# YAML 格式，项目与服务器内容已使用导出密码加密。
# 不包含用户账号、项目授权、服务配置与 secret.key。
`

// Document 是加密保存在项目迁移包中的完整载荷。
type Document struct {
	Schema     int       `yaml:"schema"`
	ExportedAt time.Time `yaml:"exported_at"`
	Project    Project   `yaml:"project"`
}

// Project 是可在服务之间迁移的项目信息，不包含本机项目 ID 与用户授权。
type Project struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Servers     []Server `yaml:"servers"`
}

// Server 是项目迁移包中的服务器配置，敏感字段仅存在于加密载荷内。
type Server struct {
	Name                string    `yaml:"name"`
	Group               string    `yaml:"group,omitempty"`
	Host                string    `yaml:"host"`
	Port                int       `yaml:"port"`
	HostKeyFingerprint  string    `yaml:"host_key_fingerprint,omitempty"`
	Description         string    `yaml:"description,omitempty"`
	Accounts            []Account `yaml:"accounts"`
	DefaultAccountIndex int       `yaml:"default_account_index"`
}

// Account 是项目迁移包中服务器的一个 SSH 登录账号配置。
type Account struct {
	Label       string `yaml:"label,omitempty"`
	Username    string `yaml:"username"`
	AuthType    string `yaml:"auth_type"`
	Password    string `yaml:"password,omitempty"`
	PrivateKey  string `yaml:"private_key,omitempty"`
	Passphrase  string `yaml:"passphrase,omitempty"`
	Description string `yaml:"description,omitempty"`
}

// packageEnvelope 是项目迁移包的外层 YAML 信封。
type packageEnvelope struct {
	Format     string       `yaml:"format"`
	Version    int          `yaml:"version"`
	KDF        kdfConfig    `yaml:"kdf"`
	Cipher     cipherConfig `yaml:"cipher"`
	Ciphertext string       `yaml:"ciphertext"`
}

// kdfConfig 保存密钥派生参数与随机盐。
type kdfConfig struct {
	Algorithm string `yaml:"algorithm"`
	Time      int    `yaml:"time"`
	MemoryKiB int    `yaml:"memory_kib"`
	Threads   int    `yaml:"threads"`
	Salt      string `yaml:"salt"`
}

// cipherConfig 保存对称加密算法与随机 nonce。
type cipherConfig struct {
	Algorithm string `yaml:"algorithm"`
	Nonce     string `yaml:"nonce"`
}

// authenticatedHeader 是参与 AES-GCM 附加认证的规范化头部结构。
// 不直接认证原文件中的头部文本，避免 YAML 注释或缩进变化影响导入。
type authenticatedHeader struct {
	Format  string       `yaml:"format"`
	Version int          `yaml:"version"`
	KDF     kdfConfig    `yaml:"kdf"`
	Cipher  cipherConfig `yaml:"cipher"`
}

// generatedPasswordAlphabet 是自动生成导出密码使用的字符集（数字与大小写字母）。
const generatedPasswordAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// generatedPasswordLength 是自动生成导出密码的长度。
const generatedPasswordLength = 6

// GeneratePassword 使用加密安全随机源生成 6 位随机字母数字导出密码。
func GeneratePassword() (string, error) {
	limit := big.NewInt(int64(len(generatedPasswordAlphabet)))
	var builder strings.Builder
	builder.Grow(generatedPasswordLength)
	for i := 0; i < generatedPasswordLength; i++ {
		index, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", fmt.Errorf("生成导出密码失败：%w", err)
		}
		builder.WriteByte(generatedPasswordAlphabet[index.Int64()])
	}
	return builder.String(), nil
}

// ValidatePassword 校验导出密码长度。
func ValidatePassword(password string) error {
	length := len([]rune(password))
	if length < MinPasswordRunes {
		return fmt.Errorf("导出密码长度不能少于 %d 个字符", MinPasswordRunes)
	}
	if length > MaxPasswordRunes {
		return fmt.Errorf("导出密码长度不能超过 %d 个字符", MaxPasswordRunes)
	}
	return nil
}

// Encode 将项目载荷加密并序列化为 YAML 格式的项目迁移包。
func Encode(project Project, password string) ([]byte, error) {
	if err := ValidatePassword(password); err != nil {
		return nil, err
	}
	if project.Servers == nil {
		project.Servers = []Server{}
	}
	document := Document{
		Schema:     PayloadSchema,
		ExportedAt: time.Now().UTC(),
		Project:    project,
	}
	payload, err := marshalYAML(document)
	if err != nil {
		return nil, fmt.Errorf("序列化项目迁移包内容失败：%w", err)
	}
	defer zeroBytes(payload)
	sealed, err := sealPayload(payload, password)
	if err != nil {
		return nil, err
	}
	return sealed, nil
}

// Decode 校验并解密项目迁移包，返回内部项目载荷。
// maxBytes 为调用方配置的迁移包最大字节数，小于等于 0 时表示不额外限制。
func Decode(data []byte, password string, maxBytes int64) (*Document, error) {
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return nil, ErrPackageTooLarge
	}
	if err := ValidatePassword(password); err != nil {
		return nil, fmt.Errorf("%w：%v", ErrInvalidPassword, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("%w：文件内容为空", ErrInvalidPackage)
	}

	var envelope packageEnvelope
	if err := decodeSingleYAMLDocument(data, &envelope); err != nil {
		return nil, fmt.Errorf("%w：%v", ErrInvalidPackage, err)
	}
	if envelope.Format != FormatName {
		return nil, fmt.Errorf("%w：format 字段不正确", ErrInvalidPackage)
	}
	if envelope.Version != FormatVersion {
		return nil, fmt.Errorf("%w：%d", ErrUnsupportedVersion, envelope.Version)
	}
	if envelope.Cipher.Algorithm != cipherAlgorithm {
		return nil, fmt.Errorf("%w：不支持的加密算法", ErrInvalidPackage)
	}

	salt, err := validateKDF(envelope.KDF)
	if err != nil {
		return nil, err
	}
	nonce, err := decodeBase64Field(envelope.Cipher.Nonce)
	if err != nil || len(nonce) != nonceBytes {
		return nil, fmt.Errorf("%w：nonce 无效", ErrInvalidPackage)
	}
	ciphertext, err := decodeBase64Field(envelope.Ciphertext)
	if err != nil || len(ciphertext) == 0 {
		return nil, fmt.Errorf("%w：密文格式无效", ErrInvalidPackage)
	}

	// 使用解析后的规范化头部重新序列化，作为 AES-GCM 的附加认证数据。
	canonicalKDF := envelope.KDF
	canonicalKDF.Salt = base64.StdEncoding.EncodeToString(salt)
	canonicalCipher := envelope.Cipher
	canonicalCipher.Nonce = base64.StdEncoding.EncodeToString(nonce)
	aad, err := marshalHeader(envelope.Format, envelope.Version, canonicalKDF, canonicalCipher)
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrInvalidPackage, err)
	}
	key := argon2.IDKey(
		[]byte(password),
		salt,
		uint32(envelope.KDF.Time),
		uint32(envelope.KDF.MemoryKiB),
		uint8(envelope.KDF.Threads),
		derivedKeyBytes,
	)
	defer zeroBytes(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("初始化加密算法失败：%w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("初始化加密模式失败：%w", err)
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, fmt.Errorf("%w：nonce 长度不正确", ErrInvalidPackage)
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	defer zeroBytes(plaintext)

	var document Document
	if err := decodeSingleYAMLDocument(plaintext, &document); err != nil {
		return nil, fmt.Errorf("%w：%v", ErrInvalidPayload, err)
	}
	if document.Schema != PayloadSchema {
		return nil, fmt.Errorf("%w：%d", ErrUnsupportedVersion, document.Schema)
	}
	if document.Project.Servers == nil {
		document.Project.Servers = []Server{}
	}
	return &document, nil
}

// sealPayload 使用导出密码加密原始 YAML 载荷并生成外层信封。
func sealPayload(payload []byte, password string) ([]byte, error) {
	salt := make([]byte, saltBytes)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, fmt.Errorf("生成随机盐失败：%w", err)
	}
	nonce := make([]byte, nonceBytes)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("生成随机 nonce 失败：%w", err)
	}

	kdf := kdfConfig{
		Algorithm: kdfAlgorithm,
		Time:      defaultKDFTime,
		MemoryKiB: defaultKDFMemoryKiB,
		Threads:   defaultKDFThreads,
		Salt:      base64.StdEncoding.EncodeToString(salt),
	}
	cipherInfo := cipherConfig{
		Algorithm: cipherAlgorithm,
		Nonce:     base64.StdEncoding.EncodeToString(nonce),
	}
	aad, err := marshalHeader(FormatName, FormatVersion, kdf, cipherInfo)
	if err != nil {
		return nil, fmt.Errorf("序列化迁移包头部失败：%w", err)
	}

	key := argon2.IDKey(
		[]byte(password),
		salt,
		defaultKDFTime,
		defaultKDFMemoryKiB,
		defaultKDFThreads,
		derivedKeyBytes,
	)
	defer zeroBytes(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("初始化加密算法失败：%w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("初始化加密模式失败：%w", err)
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, errors.New("加密 nonce 长度不正确")
	}
	ciphertext := gcm.Seal(nil, nonce, payload, aad)

	envelope := packageEnvelope{
		Format:     FormatName,
		Version:    FormatVersion,
		KDF:        kdf,
		Cipher:     cipherInfo,
		Ciphertext: base64.StdEncoding.EncodeToString(ciphertext),
	}
	var buf bytes.Buffer
	buf.WriteString(packageHeader)
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(envelope); err != nil {
		return nil, fmt.Errorf("序列化项目迁移包失败：%w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("序列化项目迁移包失败：%w", err)
	}
	return buf.Bytes(), nil
}

// validateKDF 校验 KDF 算法与参数边界，并返回解码后的盐。
func validateKDF(kdf kdfConfig) ([]byte, error) {
	if kdf.Algorithm != kdfAlgorithm {
		return nil, fmt.Errorf("%w：不支持的 KDF 算法", ErrInvalidKDF)
	}
	if kdf.Time < minKDFTime || kdf.Time > maxKDFTime {
		return nil, fmt.Errorf("%w：time 超出允许范围", ErrInvalidKDF)
	}
	if kdf.MemoryKiB < minKDFMemoryKiB || kdf.MemoryKiB > maxKDFMemoryKiB {
		return nil, fmt.Errorf("%w：memory_kib 超出允许范围", ErrInvalidKDF)
	}
	if kdf.Threads < minKDFThreads || kdf.Threads > maxKDFThreads {
		return nil, fmt.Errorf("%w：threads 超出允许范围", ErrInvalidKDF)
	}
	salt, err := decodeBase64Field(kdf.Salt)
	if err != nil || len(salt) != saltBytes {
		return nil, fmt.Errorf("%w：salt 无效", ErrInvalidKDF)
	}
	return salt, nil
}

// marshalHeader 将固定顺序的认证头部序列化，导出与导入使用相同结构生成 AAD。
func marshalHeader(format string, version int, kdf kdfConfig, cipherInfo cipherConfig) ([]byte, error) {
	return marshalYAML(authenticatedHeader{
		Format:  format,
		Version: version,
		KDF:     kdf,
		Cipher:  cipherInfo,
	})
}

// marshalYAML 使用统一的 2 空格缩进序列化 YAML。
func marshalYAML(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decodeSingleYAMLDocument 严格解析单个 YAML 文档并拒绝未知字段与多余文档。
func decodeSingleYAMLDocument(data []byte, dst any) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("YAML 内容为空")
		}
		return err
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("只允许包含一个 YAML 文档")
		}
		return err
	}
	return nil
}

// decodeBase64Field 忽略空白后解码标准 Base64 字段。
func decodeBase64Field(value string) ([]byte, error) {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, value)
	if cleaned == "" {
		return nil, errors.New("Base64 内容为空")
	}
	return base64.StdEncoding.DecodeString(cleaned)
}

// zeroBytes 尽力清空内存中的明文或密钥字节切片。
func zeroBytes(buf []byte) {
	for i := range buf {
		buf[i] = 0
	}
}
