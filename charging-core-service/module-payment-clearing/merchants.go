package payment

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"strings"

	"github.com/RARHeTec/OpenCharge/charging-common/wechatpay"
)

// serialOf returns the decimal string of a certificate serial number, which is
// what WeChat sends in Wechatpay-Serial.
func serialOf(n *big.Int) string { return n.String() }

// merchantEnv is "OC_WX_MERCHANTS": a JSON object keyed by tenant id. Credentials
// are never written into the repo; the operator injects them at deploy time.
// A tenant without an entry stays in dev mode.
//
// Example value:
//
//	{"T1":{"mchId":"1900000001","serialNo":"SERIAL",
//	       "privateKeyPem":"-----BEGIN PRIVATE KEY-----\n...\n-----END PRIVATE KEY-----\n",
//	       "apiV3Key":"0123456789abcdef0123456789abcdef",
//	       "platformCertDer":"<base64 DER>"}}
const merchantEnv = "OC_WX_MERCHANTS"

type merchantConfig struct {
	MchID          string `json:"mchId"`
	SerialNo       string `json:"serialNo"`
	PrivateKeyPem  string `json:"privateKeyPem"`
	APIv3Key       string `json:"apiV3Key"`
	PlatformCertDER string `json:"platformCertDer"`
	// 公钥模式 (merchants opened since 2024): WeChat sends the key id in the
	// Wechatpay-Serial header, so register the public key under that id.
	PublicKeyID  string `json:"publicKeyId"`
	PublicKeyPem string `json:"publicKeyPem"`
}

// MerchantRegistry holds one WeChat merchant per tenant (decision Q4).
type MerchantRegistry struct {
	merchants map[string]wechatpay.Merchant
}

// MerchantCount reports how many tenants have real WeChat credentials loaded.
func (r *MerchantRegistry) MerchantCount() int {
	if r == nil {
		return 0
	}
	return len(r.merchants)
}

func (r *MerchantRegistry) Get(tenantID string) (wechatpay.Merchant, bool) {
	if r == nil {
		return wechatpay.Merchant{}, false
	}
	m, ok := r.merchants[tenantID]
	return m, ok
}

// LoadMerchants reads OC_WX_MERCHANTS from the environment. No env means an
// empty registry — the gateway keeps its deterministic dev payment flow.
func LoadMerchants() (*MerchantRegistry, error) {
	raw := strings.TrimSpace(os.Getenv(merchantEnv))
	r := &MerchantRegistry{merchants: map[string]wechatpay.Merchant{}}
	if raw == "" {
		return r, nil
	}
	var configs map[string]merchantConfig
	if err := json.Unmarshal([]byte(raw), &configs); err != nil {
		return nil, fmt.Errorf("payment: parse %s: %w", merchantEnv, err)
	}
	for tenantID, cfg := range configs {
		key, err := wechatpay.ParsePrivateKey([]byte(cfg.PrivateKeyPem))
		if err != nil {
			return nil, fmt.Errorf("payment: tenant %s private key: %w", tenantID, err)
		}
		m := wechatpay.Merchant{TenantID: tenantID, MchID: cfg.MchID,
			SerialNo: cfg.SerialNo, PrivateKey: key, APIv3Key: []byte(cfg.APIv3Key)}
		if !m.Valid() {
			return nil, fmt.Errorf("payment: tenant %s incomplete merchant config", tenantID)
		}
		if cfg.PlatformCertDER != "" {
			der, err := base64.StdEncoding.DecodeString(cfg.PlatformCertDER)
			if err != nil {
				return nil, fmt.Errorf("payment: tenant %s platform cert base64: %w", tenantID, err)
			}
			cert, err := wechatpay.ParsePlatformCert(der)
			if err != nil {
				return nil, fmt.Errorf("payment: tenant %s platform cert: %w", tenantID, err)
			}
			if err := m.AddPlatformCert(serialOf(cert.SerialNumber), cert); err != nil {
				return nil, err
			}
		}
		if cfg.PublicKeyPem != "" || cfg.PublicKeyID != "" {
			if cfg.PublicKeyPem == "" || cfg.PublicKeyID == "" {
				return nil, fmt.Errorf("payment: tenant %s publicKeyId and publicKeyPem must be set together", tenantID)
			}
			key, err := wechatpay.ParsePublicKeyPEM([]byte(cfg.PublicKeyPem))
			if err != nil {
				return nil, fmt.Errorf("payment: tenant %s public key: %w", tenantID, err)
			}
			if err := m.AddPublicKey(strings.TrimSpace(cfg.PublicKeyID), key); err != nil {
				return nil, fmt.Errorf("payment: tenant %s public key: %w", tenantID, err)
			}
		}
		r.merchants[tenantID] = m
	}
	return r, nil
}
