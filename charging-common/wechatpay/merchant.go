// Package wechatpay implements the small slice of WeChat Pay API v3 needed by
// wallet top-ups and refunds: RSA request signing, platform-callback signature
// verification, AES-256-GCM resource decryption, Native/JSAPI order creation,
// refund and refund-query. It uses only the standard library so the platform
// keeps its "no third-party money library" rule.
package wechatpay

import (
	"crypto/rsa"
	"crypto/x509"
	"errors"
	"fmt"
)

// Merchant is one tenant's WeChat Pay credentials. Decision Q4: every tenant
// owns its own mch_id and certificates; a payment must carry the matching
// tenant or it is rejected before any network call.
type Merchant struct {
	TenantID     string
	MchID        string
	SerialNo     string // merchant certificate serial, used in request signing
	PrivateKey   *rsa.PrivateKey
	APIv3Key     []byte             // 32 bytes, decrypts callback resources
	PlatformCerts map[string]*x509.Certificate // serial -> platform cert, verifies callbacks
}

// Valid reports whether the merchant can sign requests. Verification keys may
// be added later via RefreshCert, so they are not required here.
func (m Merchant) Valid() bool {
	return m.MchID != "" && m.SerialNo != "" && m.PrivateKey != nil && len(m.APIv3Key) == 32
}

var (
	ErrNoMerchant     = errors.New("wechatpay: merchant not configured")
	ErrBadSignature   = errors.New("wechatpay: callback signature mismatch")
	ErrNoCert         = errors.New("wechatpay: unknown platform certificate serial")
	ErrBadCipher      = errors.New("wechatpay: cannot decrypt callback resource")
	ErrWeChatAPI      = errors.New("wechatpay: api error")
)

// AddPlatformCert registers a platform certificate by serial number.
func (m *Merchant) AddPlatformCert(serial string, cert *x509.Certificate) error {
	if cert == nil {
		return errors.New("wechatpay: nil platform certificate")
	}
	if m.PlatformCerts == nil {
		m.PlatformCerts = make(map[string]*x509.Certificate)
	}
	m.PlatformCerts[serial] = cert
	return nil
}

// ParsePrivateKey decodes a PKCS#1 or PKCS#8 PEM block.
func ParsePrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	if len(pemBytes) == 0 {
		return nil, errors.New("wechatpay: empty private key")
	}
	if k, err := x509.ParsePKCS1PrivateKey(pemBlock(pemBytes)); err == nil {
		return k, nil
	}
	block := pemBlock(pemBytes)
	parsed, err := x509.ParsePKCS8PrivateKey(block)
	if err != nil {
		return nil, fmt.Errorf("wechatpay: parse private key: %w", err)
	}
	k, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("wechatpay: private key is not RSA")
	}
	return k, nil
}

// ParsePlatformCert decodes one DER certificate.
func ParsePlatformCert(der []byte) (*x509.Certificate, error) {
	return x509.ParseCertificate(der)
}
