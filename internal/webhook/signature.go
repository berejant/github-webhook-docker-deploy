package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// VerifySignature checks an X-Hub-Signature-256 header value against the raw
// request body using constant-time comparison. Verification succeeds when the
// signature matches under any configured non-empty secret.
func VerifySignature(body []byte, signature string, secrets []string) bool {
	const prefix = "sha256="

	if len(signature) <= len(prefix) ||
		signature[:len(prefix)] != prefix {
		return false
	}

	expected, err := hex.DecodeString(signature[len(prefix):])
	if err != nil {
		return false
	}

	for _, secret := range secrets {
		if secret == "" {
			continue
		}

		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(body)

		if hmac.Equal(expected, mac.Sum(nil)) {
			return true
		}
	}

	return false
}
