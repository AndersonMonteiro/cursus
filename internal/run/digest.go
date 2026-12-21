package run

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

const (
	saltBytes     = 32
	digestVersion = "cursus.run-content/v1"
)

// The digest covers a salt that is stored with the content and erased with
// it, so the digest of a short value is not found by trying values (ADR-0009).
func contentDigest(salt, content []byte) string {
	var preimage []byte
	for _, field := range [][]byte{[]byte(digestVersion), salt, content} {
		preimage = fmt.Appendf(preimage, "%d:", len(field))
		preimage = append(preimage, field...)
		preimage = append(preimage, ',')
	}
	sum := sha256.Sum256(preimage)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func newSalt() ([]byte, error) {
	salt := make([]byte, saltBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("draw a salt: %w", err)
	}
	return salt, nil
}
