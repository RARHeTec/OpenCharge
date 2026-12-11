package wechatpay

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"testing"
)

// wechatKeyPair stands in for the WeChat Pay key pair: the platform keeps the
// private half and signs callbacks with it, the merchant only ever holds the
// public half (公钥模式).
func wechatKeyPair(t *testing.T) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

func signCallback(t *testing.T, key *rsa.PrivateKey, timestamp, nonce, body string) string {
	t.Helper()
	digest := sha256.Sum256([]byte(timestamp + "\n" + nonce + "\n" + body + "\n"))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

func pubkeyMerchant(t *testing.T, keyID string, pemBytes []byte) Merchant {
	t.Helper()
	m := Merchant{MchID: "1503964751", SerialNo: "MERCHANTSERIAL",
		PrivateKey: &rsa.PrivateKey{}, APIv3Key: make([]byte, 32)}
	pub, err := ParsePublicKeyPEM(pemBytes)
	if err != nil {
		t.Fatalf("parse public key: %v", err)
	}
	if err := m.AddPublicKey(keyID, pub); err != nil {
		t.Fatalf("add public key: %v", err)
	}
	return m
}

// 公钥模式：请求头里的 serial 是公钥 ID（PUB_KEY_ID_...），不是证书序列号。
func TestVerifyCallbackHeaderPublicKeyMode(t *testing.T) {
	key, pubPEM := wechatKeyPair(t)
	const keyID = "PUB_KEY_ID_0115039617512025010100000001"
	m := pubkeyMerchant(t, keyID, pubPEM)

	const ts, nonce, body = "1765411200", "abc123nonce", `{"id":"evt-1"}`
	sig := signCallback(t, key, ts, nonce, body)

	if err := m.VerifyCallbackHeader(keyID, ts, nonce, sig, body); err != nil {
		t.Fatalf("public key mode verify should pass, got %v", err)
	}

	// 未知公钥 ID 必须被拒（防止伪造回调）
	if err := m.VerifyCallbackHeader("PUB_KEY_ID_UNKNOWN", ts, nonce, sig, body); err != ErrNoCert {
		t.Fatalf("unknown key id: want ErrNoCert, got %v", err)
	}

	// 报文被篡改必须被拒
	if err := m.VerifyCallbackHeader(keyID, ts, nonce, sig, body+`{"tampered":true}`); err != ErrBadSignature {
		t.Fatalf("tampered body: want ErrBadSignature, got %v", err)
	}

	// 签名里混入别的 nonce 也必须失败
	if err := m.VerifyCallbackHeader(keyID, ts, "other-nonce", sig, body); err != ErrBadSignature {
		t.Fatalf("wrong nonce: want ErrBadSignature, got %v", err)
	}
}

// 公钥模式下 Wechatpay-Serial 用公钥 ID，若误按证书序列号注册则验签失败，
// 这条用例锁住 Verifier 的查找键。
func TestVerifierPrefersRegisteredKeyID(t *testing.T) {
	key, pubPEM := wechatKeyPair(t)
	m := pubkeyMerchant(t, "PUB_KEY_ID_A", pubPEM)

	if _, ok := m.Verifier("PUB_KEY_ID_A"); !ok {
		t.Fatal("registered key id should be found")
	}
	if _, ok := m.Verifier("MERCHANTSERIAL"); ok {
		t.Fatal("merchant serial must not resolve as a verifier")
	}
	_ = key
}

// 平台证书模式仍需可用（老商户），两种验签方式并存不冲突。
func TestVerifierSupportsBothModes(t *testing.T) {
	key, pubPEM := wechatKeyPair(t)
	m := pubkeyMerchant(t, "PUB_KEY_ID_B", pubPEM)

	certKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate cert key: %v", err)
	}
	tmpl := &x509.Certificate{SerialNumber: bigFromInt(1234567890)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &certKey.PublicKey, certKey)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	if err := m.AddPlatformCert("CERT_SERIAL", cert); err != nil {
		t.Fatalf("add platform cert: %v", err)
	}

	if _, ok := m.Verifier("CERT_SERIAL"); !ok {
		t.Fatal("platform cert serial should still resolve")
	}
	if _, ok := m.Verifier("PUB_KEY_ID_B"); !ok {
		t.Fatal("public key id should still resolve")
	}
	_ = key
}

func TestParsePublicKeyPEMRejectsGarbage(t *testing.T) {
	if _, err := ParsePublicKeyPEM(nil); err == nil {
		t.Fatal("empty input should fail")
	}
	if _, err := ParsePublicKeyPEM([]byte("not a key")); err == nil {
		t.Fatal("garbage input should fail")
	}
}

// 私钥 PEM 不能被当作公钥接受，避免配置张冠李戴。
func TestParsePublicKeyPEMRejectsPrivateKey(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	privPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if _, err := ParsePublicKeyPEM(privPEM); err == nil {
		t.Fatal("private key must not parse as public key")
	}
}

func bigFromInt(v int64) *big.Int {
	return new(big.Int).SetInt64(v)
}
