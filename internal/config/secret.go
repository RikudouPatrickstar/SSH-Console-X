package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// secretPrefix 用于标记经过加密的字段，便于后续识别与升级。
const secretPrefix = "enc:v1:"

// loadOrCreateKey 读取本地加密密钥；密钥不存在时自动生成。
// 密钥文件与配置文件分离保存，权限固定为 0600。
func loadOrCreateKey(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		if len(data) != 32 {
			return nil, fmt.Errorf("加密密钥长度不正确：期望 32 字节，实际 %d 字节", len(data))
		}
		// 确保已存在密钥文件权限收紧为 0600，避免权限被意外放宽后长期暴露。
		if chmodErr := os.Chmod(path, 0o600); chmodErr != nil {
			return nil, fmt.Errorf("设置加密密钥文件权限失败：%w", chmodErr)
		}
		return data, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("读取加密密钥失败：%w", err)
	}

	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("生成加密密钥失败：%w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败：%w", err)
	}
	// 使用 O_EXCL 防止并发启动时互相覆盖密钥。
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return loadOrCreateKey(path)
		}
		return nil, fmt.Errorf("写入加密密钥失败：%w", err)
	}
	defer file.Close()
	if _, err := file.Write(key); err != nil {
		return nil, fmt.Errorf("写入加密密钥失败：%w", err)
	}
	if err := file.Sync(); err != nil {
		return nil, fmt.Errorf("同步加密密钥失败：%w", err)
	}
	return key, nil
}

// encryptSecret 使用 AES-256-GCM 加密敏感字段。
func encryptSecret(key []byte, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("初始化加密算法失败：%w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("初始化加密模式失败：%w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("生成随机数失败：%w", err)
	}
	sealed := gcm.Seal(nil, nonce, []byte(plaintext), nil)
	payload := append(nonce, sealed...)
	return secretPrefix + base64.StdEncoding.EncodeToString(payload), nil
}

// decryptSecret 解密敏感字段；未加密的历史数据会原样返回。
func decryptSecret(key []byte, encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	if len(encoded) < len(secretPrefix) || encoded[:len(secretPrefix)] != secretPrefix {
		return encoded, nil
	}
	payload, err := base64.StdEncoding.DecodeString(encoded[len(secretPrefix):])
	if err != nil {
		return "", fmt.Errorf("解析密文失败：%w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("初始化加密算法失败：%w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("初始化加密模式失败：%w", err)
	}
	if len(payload) < gcm.NonceSize() {
		return "", errors.New("密文长度不正确")
	}
	nonce, ciphertext := payload[:gcm.NonceSize()], payload[gcm.NonceSize():]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("解密失败，请确认加密密钥是否与配置匹配：%w", err)
	}
	return string(plaintext), nil
}
