package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func sign(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"zen":"test"}`)

	t.Run("valid under first secret", func(t *testing.T) {
		if !VerifySignature(body, sign(body, "s1"), []string{"s1", "s2"}) {
			t.Fatal("expected valid")
		}
	})

	t.Run("valid under any configured secret", func(t *testing.T) {
		if !VerifySignature(body, sign(body, "s2"), []string{"s1", "s2"}) {
			t.Fatal("expected valid under second secret")
		}
	})

	t.Run("valid under no configured secret", func(t *testing.T) {
		if VerifySignature(body, sign(body, "other"), []string{"s1", "s2"}) {
			t.Fatal("expected invalid")
		}
	})

	t.Run("missing prefix", func(t *testing.T) {
		if VerifySignature(body, "abcdef", []string{"s1"}) {
			t.Fatal("expected invalid")
		}
	})

	t.Run("empty signature", func(t *testing.T) {
		if VerifySignature(body, "", []string{"s1"}) {
			t.Fatal("expected invalid")
		}
	})

	t.Run("malformed hex", func(t *testing.T) {
		if VerifySignature(body, "sha256=zzzz", []string{"s1"}) {
			t.Fatal("expected invalid")
		}
	})

	t.Run("empty secrets ignored", func(t *testing.T) {
		if VerifySignature(body, sign(body, ""), []string{"", "s1"}) {
			t.Fatal("empty secret must not verify anything")
		}
	})

	t.Run("no non-empty secrets rejects all", func(t *testing.T) {
		if VerifySignature(body, sign(body, "s1"), []string{""}) {
			t.Fatal("expected invalid with no usable secrets")
		}
	})
}
