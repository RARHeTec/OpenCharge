package wechatpay

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"strings"
	"time"
)

// Authorization builds the WeChat Pay v3 Authorization header. The signed
// message is: HTTPMethod\nURLPath\nTimestamp\nNonce\nBody\n (trailing newline).
func (m Merchant) Authorization(method, urlPath, body string, now time.Time) (string, string, string, error) {
	if !m.Valid() {
		return "", "", "", ErrNoMerchant
	}
	nonce := randomNonce()
	ts := fmt.Sprintf("%d", now.Unix())
	message := method + "\n" + urlPath + "\n" + ts + "\n" + nonce + "\n" + body + "\n"
	digest := sha256.Sum256([]byte(message))
	sig, err := rsa.SignPKCS1v15(rand.Reader, m.PrivateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", "", "", fmt.Errorf("wechatpay: sign: %w", err)
	}
	auth := fmt.Sprintf("WECHATPAY2-SHA256-RSA2048 mchid=\"%s\",nonce_str=\"%s\",signature=\"%s\",timestamp=\"%s\",serial_no=\"%s\"",
		m.MchID, nonce, base64.StdEncoding.EncodeToString(sig), ts, m.SerialNo)
	return auth, ts, nonce, nil
}

// VerifyCallbackHeader verifies a WeChat Pay callback signature. The header
// serial is either a platform certificate serial (平台证书模式) or a public key
// id like PUB_KEY_ID_0115... (公钥模式); both are registered ahead of time and
// looked up here. Signed message: Timestamp\nNonce\nBody\n.
func (m Merchant) VerifyCallbackHeader(serial, timestamp, nonce, signature, body string) error {
	if serial == "" || timestamp == "" || nonce == "" || signature == "" {
		return ErrBadSignature
	}
	verifier, ok := m.Verifier(serial)
	if !ok {
		return ErrNoCert
	}
	var pub *rsa.PublicKey
	switch v := verifier.(type) {
	case *x509.Certificate:
		rsaKey, isRSA := v.PublicKey.(*rsa.PublicKey)
		if !isRSA {
			return ErrNoCert
		}
		pub = rsaKey
	case *rsa.PublicKey:
		pub = v
	default:
		return ErrNoCert
	}
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return ErrBadSignature
	}
	message := timestamp + "\n" + nonce + "\n" + body + "\n"
	digest := sha256.Sum256([]byte(message))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return ErrBadSignature
	}
	return nil
}

// DecryptResource decrypts an API v3 callback resource (AEAD_AES_256_GCM).
func (m Merchant) DecryptResource(resource Resource) ([]byte, error) {
	if len(m.APIv3Key) != 32 {
		return nil, ErrNoMerchant
	}
	if !strings.EqualFold(resource.Algorithm, "AEAD_AES_256_GCM") {
		return nil, ErrBadCipher
	}
	ciphertext, err := base64.StdEncoding.DecodeString(resource.Ciphertext)
	if err != nil {
		return nil, ErrBadCipher
	}
	return aesGCMDecrypt(m.APIv3Key, []byte(resource.Nonce), []byte(resource.AssociatedData), ciphertext)
}

func randomNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return strings.ToUpper(hexEncode(b))
}

func hexEncode(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = digits[v>>4]
		out[i*2+1] = digits[v&0x0F]
	}
	return string(out)
}
