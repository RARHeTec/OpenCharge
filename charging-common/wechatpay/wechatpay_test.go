package wechatpay

import (
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"testing"
	"time"
)

func testMerchant(t *testing.T) Merchant {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	m := Merchant{TenantID: "T1", MchID: "1900000001", SerialNo: "MERCH-SERIAL-1",
		PrivateKey: key, APIv3Key: []byte("0123456789abcdef0123456789abcdef")}
	return m
}

func TestAuthorizationSignedAndVerifiable(t *testing.T) {
	m := testMerchant(t)
	auth, ts, nonce, err := m.Authorization("POST", "/v3/pay/transactions/native", `{"a":1}`, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if auth == "" || ts != "1700000000" || len(nonce) != 32 {
		t.Fatalf("auth=%q ts=%s nonce=%q", auth, ts, nonce)
	}
	// Re-derive the signature and verify with our own public key (same math as
	// a platform certificate).
	message := "POST\n/v3/pay/transactions/native\n" + ts + "\n" + nonce + "\n{\"a\":1}\n"
	sig := extractSignature(t, auth)
	digest := sha256.Sum256([]byte(message))
	if err := rsa.VerifyPKCS1v15(&m.PrivateKey.PublicKey, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("signature does not verify: %v", err)
	}
}

func TestVerifyCallbackHeader(t *testing.T) {
	m := testMerchant(t)
	platKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(42), Subject: pkix.Name{CommonName: "wechatpay"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &platKey.PublicKey, platKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ParsePlatformCert(der)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AddPlatformCert("PLAT-1", cert); err != nil {
		t.Fatal(err)
	}

	ts, nonce, body := "1700000000", "ABCDEF", `{"resource":{"ciphertext":"x"}}`
	message := ts + "\n" + nonce + "\n" + body + "\n"
	digest := sha256.Sum256([]byte(message))
	sig, err := rsa.SignPKCS1v15(rand.Reader, platKey, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	sigB64 := base64.StdEncoding.EncodeToString(sig)

	if err := m.VerifyCallbackHeader("PLAT-1", ts, nonce, sigB64, body); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := m.VerifyCallbackHeader("UNKNOWN", ts, nonce, sigB64, body); err != ErrNoCert {
		t.Fatalf("unknown cert = %v", err)
	}
	if err := m.VerifyCallbackHeader("PLAT-1", ts, nonce, sigB64, body+"!"); err != ErrBadSignature {
		t.Fatalf("tampered body = %v", err)
	}
}

func TestDecryptResource(t *testing.T) {
	m := testMerchant(t)
	nonce := []byte("abcdefghijkl") // 12 bytes for GCM
	aad := []byte("transaction")
	plain := []byte(`{"out_trade_no":"RC123","trade_state":"SUCCESS","amount":{"total":2000}}`)
	block, err := aes.NewCipher(m.APIv3Key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext := gcm.Seal(nil, nonce, plain, aad)

	res := Resource{Algorithm: "AEAD_AES_256_GCM", AssociatedData: string(aad),
		Nonce: string(nonce), Ciphertext: base64.StdEncoding.EncodeToString(ciphertext)}
	got, err := m.DecryptResource(res)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plain) {
		t.Fatalf("decrypted = %s", got)
	}
	var parsed ParsedPayment
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.OutTradeNo != "RC123" || parsed.Amount.Total != 2000 {
		t.Fatalf("parsed = %+v", parsed)
	}

	res.Ciphertext = base64.StdEncoding.EncodeToString(append(ciphertext, 0x00))
	if _, err := m.DecryptResource(res); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
}

// helpers -------------------------------------------------------------------

func extractSignature(t *testing.T, auth string) []byte {
	t.Helper()
	const key = `signature="`
	i := indexOf(auth, key)
	if i < 0 {
		t.Fatalf("no signature in %q", auth)
	}
	rest := auth[i+len(key):]
	j := indexOf(rest, `"`)
	b64 := rest[:j]
	sig, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
