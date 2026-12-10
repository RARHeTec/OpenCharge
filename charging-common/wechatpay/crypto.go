package wechatpay

import (
	"crypto/aes"
	"crypto/cipher"
	"errors"
)

func aesGCMDecrypt(key, nonce, aad, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrBadCipher
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrBadCipher
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, ErrBadCipher
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, errors.Join(ErrBadCipher, err)
	}
	return plain, nil
}
