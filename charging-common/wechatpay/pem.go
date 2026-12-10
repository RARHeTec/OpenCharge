package wechatpay

import "encoding/pem"

// pemBlock decodes the first PEM block from bytes, accepting both raw PEM and
// already-decoded DER (returned as-is).
func pemBlock(data []byte) []byte {
	if blk, _ := pem.Decode(data); blk != nil {
		return blk.Bytes
	}
	// Caller may have supplied DER directly.
	return data
}
