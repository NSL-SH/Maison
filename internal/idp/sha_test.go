package idp_test

import "crypto/sha256"

func sha256Bytes(v string) []byte {
	sum := sha256.Sum256([]byte(v))
	return sum[:]
}
