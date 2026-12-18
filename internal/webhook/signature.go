package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const SignaturePrefix = "sha256="

// Sign returns the header value GitHub sends as X-Hub-Signature-256.
func Sign(secret string, body []byte) string {
	return SignaturePrefix + hex.EncodeToString(digest(secret, body))
}

// VerifySignature accepts "sha256=<hex>" or bare hex. An empty secret never
// verifies, so a hook without a secret cannot accept a delivery by mistake.
func VerifySignature(secret string, body []byte, signatureHeader string) bool {
	if secret == "" {
		return false
	}
	got, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(signatureHeader), SignaturePrefix))
	return err == nil && hmac.Equal(got, digest(secret, body))
}

func digest(secret string, body []byte) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return mac.Sum(nil)
}
