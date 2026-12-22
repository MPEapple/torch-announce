package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Signer 给公告载荷签名，客户端内置公钥后就能确认内容确实来自我们，
// 即使用户装着第三方改版、或者链路中间有代理，也改不了公告。
//
// 选 ECDSA P-256 而不是 Ed25519，是因为 Android 原生只从 13 才开始支持
// Ed25519，而启动器最低要跑在 Android 8；P-256 走 java.security.Signature
// 一路兼容到 API 1，客户端不需要额外依赖。
type Signer struct {
	priv *ecdsa.PrivateKey
	pub  string // X.509 SubjectPublicKeyInfo 的 base64，构造后固定
}

// LoadOrCreateSigner 首次启动生成密钥并落盘，之后固定复用。
// 换机器部署时要把这个文件一起搬走，否则老客户端会验签失败。
func LoadOrCreateSigner(path string) (*Signer, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		block, _ := pem.Decode(raw)
		if block == nil {
			return nil, fmt.Errorf("%s 不是 PEM 私钥，删除后可重新生成", path)
		}
		key, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("解析私钥 %s 失败: %w", path, err)
		}
		return newSigner(key)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		return nil, err
	}
	return newSigner(key)
}

// newSigner 在构造时就把公钥编码好：这个值随进程不变，
// /v1/pubkey 每次请求都重新 marshal 一遍属于白做。
func newSigner(key *ecdsa.PrivateKey) (*Signer, error) {
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("导出公钥失败: %w", err)
	}
	return &Signer{priv: key, pub: base64.StdEncoding.EncodeToString(der)}, nil
}

// Sign 返回 base64 的 ASN.1 DER 签名，与 Java 的 SHA256withECDSA 输出可直接互通。
func (s *Signer) Sign(msg []byte) string {
	digest := sha256.Sum256(msg)
	sig, err := ecdsa.SignASN1(rand.Reader, s.priv, digest[:])
	if err != nil {
		// 只会在系统随机源不可用时发生，此时签什么都不安全。
		panic("签名失败: " + err.Error())
	}
	return base64.StdEncoding.EncodeToString(sig)
}

// PublicKey 返回 base64 编码的 X.509 SubjectPublicKeyInfo，
// 客户端用 X509EncodedKeySpec 一行就能还原。
func (s *Signer) PublicKey() string {
	return s.pub
}

func (s *Signer) Algorithm() string {
	return "ecdsa-p256-sha256"
}

// Public 只在测试里用来验签，生产路径走 PublicKey() 的 base64 形式。
func (s *Signer) Public() *ecdsa.PublicKey {
	return &s.priv.PublicKey
}
