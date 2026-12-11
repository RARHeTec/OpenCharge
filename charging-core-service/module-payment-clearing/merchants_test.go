package payment

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"testing"
)

func testCreds(t *testing.T) (privPEM, pubPEM string) {
	t.Helper()
	merchantKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate merchant key: %v", err)
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(merchantKey)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	privPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}))

	// The WeChat Pay public key is a different key pair from the merchant key.
	wechatKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate wechat key: %v", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&wechatKey.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	pubPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))
	return privPEM, pubPEM
}

// 公钥模式配置：只给 publicKeyId + publicKeyPem，不给 platformCertDer。
func TestLoadMerchantsPublicKeyMode(t *testing.T) {
	privPEM, pubPEM := testCreds(t)
	const keyID = "PUB_KEY_ID_0115039617512025010100000001"

	raw, err := json.Marshal(map[string]merchantConfig{
		"T1": {
			MchID: "1503964751", SerialNo: "MERCHANTSERIAL",
			PrivateKeyPem: privPEM, APIv3Key: "123Cmf3K23qSM3424MV8L123PC344444",
			PublicKeyID: keyID, PublicKeyPem: pubPEM,
		},
	})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	t.Setenv(merchantEnv, string(raw))

	registry, err := LoadMerchants()
	if err != nil {
		t.Fatalf("load merchants: %v", err)
	}
	if registry.MerchantCount() != 1 {
		t.Fatalf("want 1 merchant, got %d", registry.MerchantCount())
	}
	m, ok := registry.Get("T1")
	if !ok {
		t.Fatal("tenant T1 should be registered")
	}
	if !m.Valid() {
		t.Fatal("merchant should be valid for signing")
	}
	// 回调时 Wechatpay-Serial 带的是公钥 ID，必须能反查到租户。
	if _, ok := m.Verifier(keyID); !ok {
		t.Fatal("public key id must resolve as a callback verifier")
	}
}

// publicKeyId 与 publicKeyPem 必须成对出现，缺一个就应报配置错误，
// 否则上线后回调会全部被拒且原因难查。
func TestLoadMerchantsPublicKeyNeedsBothFields(t *testing.T) {
	privPEM, _ := testCreds(t)

	for name, cfg := range map[string]merchantConfig{
		"only id": {MchID: "1503964751", SerialNo: "S", PrivateKeyPem: privPEM,
			APIv3Key: "123Cmf3K23qSM3424MV8L123PC344444", PublicKeyID: "PUB_KEY_ID_X"},
		"only pem": {MchID: "1503964751", SerialNo: "S", PrivateKeyPem: privPEM,
			APIv3Key: "123Cmf3K23qSM3424MV8L123PC344444", PublicKeyPem: "-----BEGIN PUBLIC KEY-----\n"},
	} {
		raw, err := json.Marshal(map[string]merchantConfig{"T1": cfg})
		if err != nil {
			t.Fatalf("%s: marshal: %v", name, err)
		}
		t.Setenv(merchantEnv, string(raw))
		if _, err := LoadMerchants(); err == nil {
			t.Fatalf("%s: expected configuration error", name)
		}
	}
}

// APIv3 密钥长度不是 32 字节时必须拒绝，否则回调解密静默失败。
func TestLoadMerchantsRejectsShortAPIv3Key(t *testing.T) {
	privPEM, pubPEM := testCreds(t)
	raw, err := json.Marshal(map[string]merchantConfig{
		"T1": {MchID: "1503964751", SerialNo: "S", PrivateKeyPem: privPEM,
			APIv3Key: "too-short", PublicKeyID: "PUB_KEY_ID_X", PublicKeyPem: pubPEM},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	t.Setenv(merchantEnv, string(raw))
	if _, err := LoadMerchants(); err == nil {
		t.Fatal("short api v3 key must be rejected")
	}
}
