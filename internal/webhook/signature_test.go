package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/assert"
)

func sign(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"zen":"test"}`)

	t.Run("valid under first secret", func(t *testing.T) {
		assert.True(t, VerifySignature(body, sign(body, "s1"), []string{"s1", "s2"}))
	})

	t.Run("valid under any configured secret", func(t *testing.T) {
		assert.True(t, VerifySignature(body, sign(body, "s2"), []string{"s1", "s2"}))
	})

	t.Run("valid under no configured secret", func(t *testing.T) {
		assert.False(t, VerifySignature(body, sign(body, "other"), []string{"s1", "s2"}))
	})

	t.Run("missing prefix", func(t *testing.T) {
		assert.False(t, VerifySignature(body, "abcdef", []string{"s1"}))
	})

	t.Run("empty signature", func(t *testing.T) {
		assert.False(t, VerifySignature(body, "", []string{"s1"}))
	})

	t.Run("malformed hex", func(t *testing.T) {
		assert.False(t, VerifySignature(body, "sha256=zzzz", []string{"s1"}))
	})

	t.Run("empty secrets ignored", func(t *testing.T) {
		assert.False(t, VerifySignature(body, sign(body, ""), []string{"", "s1"}),
			"empty secret must not verify anything")
	})

	t.Run("no non-empty secrets rejects all", func(t *testing.T) {
		assert.False(t, VerifySignature(body, sign(body, "s1"), []string{""}),
			"expected invalid with no usable secrets")
	})
}
