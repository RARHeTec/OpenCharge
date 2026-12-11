// Command wxcheck validates WeChat Pay merchant credentials without moving any
// money. It issues a read-only order query for an order that does not exist and
// interprets the response:
//
//	404 ORDER_NOT_EXIST  credentials and signature are accepted
//	401  SIGN_ERROR      private key does not match the certificate serial
//	401  other           merchant key or certificate not recognised
//
// Usage: fill OC_WX_MCH_ID / OC_WX_SERIAL_NO / OC_WX_PRIVATE_KEY_PATH /
// OC_WX_APIV3_KEY (see .env) then `go run ./scripts/wxcheck`.
package main

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/wechatpay"
)

func env(name string) string { return strings.TrimSpace(os.Getenv(name)) }

func loadPrivateKey(path string) (*rsa.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("no PEM block found")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("PKCS#8 key is not RSA")
		}
		return rsaKey, nil
	}
	return x509.ParsePKCS1PrivateKey(block.Bytes)
}

func main() {
	mchID := env("OC_WX_MCH_ID")
	serial := env("OC_WX_SERIAL_NO")
	keyPath := env("OC_WX_PRIVATE_KEY_PATH")
	apiV3 := env("OC_WX_APIV3_KEY")

	var missing []string
	for name, value := range map[string]string{
		"OC_WX_MCH_ID": mchID, "OC_WX_SERIAL_NO": serial,
		"OC_WX_PRIVATE_KEY_PATH": keyPath, "OC_WX_APIV3_KEY": apiV3,
	} {
		if value == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(os.Stderr, "missing: %s\n", strings.Join(missing, ", "))
		os.Exit(2)
	}
	if len(apiV3) != 32 {
		fmt.Fprintf(os.Stderr, "OC_WX_APIV3_KEY must be 32 bytes, got %d\n", len(apiV3))
		os.Exit(2)
	}

	key, err := loadPrivateKey(keyPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load private key: %v\n", err)
		os.Exit(2)
	}

	merchant := wechatpay.Merchant{
		MchID: mchID, SerialNo: serial, PrivateKey: key,
		APIv3Key: []byte(apiV3),
	}
	// The public key is only needed to verify callbacks; order queries are
	// signature-checked with the merchant private key alone.
	client := wechatpay.NewClient(merchant)

	probe := fmt.Sprintf("OC-CREDCHECK-%d", time.Now().Unix())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	fmt.Printf("probing mchid=%s serial=%s out_trade_no=%s\n", mchID, serial, probe)
	_, err = client.QueryOrder(ctx, probe)
	if err == nil {
		fmt.Println("UNEXPECTED: order exists, this probe should never hit a real order")
		os.Exit(1)
	}

	msg := err.Error()
	switch {
	case strings.Contains(msg, "ORDER_NOT_EXIST"):
		fmt.Println("OK: signature accepted, credentials are valid")
	case strings.Contains(msg, "SIGN_ERROR") || strings.Contains(msg, "SIGNATURE"):
		fmt.Printf("FAIL: signature rejected (key/serial mismatch): %s\n", msg)
		os.Exit(1)
	case strings.Contains(msg, "401"):
		fmt.Printf("FAIL: merchant key or certificate not recognised: %s\n", msg)
		os.Exit(1)
	case strings.Contains(msg, "403"):
		fmt.Printf("FAIL: merchant not authorised (product not enabled?): %s\n", msg)
		os.Exit(1)
	default:
		fmt.Printf("UNKNOWN: %s\n", msg)
		os.Exit(1)
	}
}
