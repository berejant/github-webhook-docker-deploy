package webhook

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func packageBody(action, owner, name, registry, tag string) []byte {
	return fmt.Appendf(nil, `{
		"action": %q,
		"package": {
			"name": %q,
			"namespace": %q,
			"package_type": "CONTAINER",
			"package_version": {
				"package_url": %q,
				"container_metadata": {"tag": {"name": %q}}
			}
		}
	}`, action, name, owner,
		fmt.Sprintf("%s/%s/%s:%s", registry, strings.ToLower(owner), strings.ToLower(name), tag), tag)
}

func TestParsePackageEventAccepted(t *testing.T) {
	body := packageBody("published", "Example-Org", "My-Service", "https://ghcr.io", "1.2.3")
	pub, reject := ParsePackageEvent(body, []string{"example-org"}, []string{"ghcr.io"}, false)
	require.Nil(t, reject)
	require.Equal(t, "ghcr.io/example-org/my-service", pub.Repository)
	require.Equal(t, "1.2.3", pub.Version)
}

func TestParsePackageEventRegistryPackageShape(t *testing.T) {
	body := []byte(`{
		"action": "published",
		"registry_package": {
			"name": "my-service",
			"namespace": "example-org",
			"ecosystem": "CONTAINER",
			"package_version": {
				"package_url": "ghcr.io/example-org/my-service:abc1234",
				"container_metadata": {"tag": {"name": "abc1234"}}
			}
		}
	}`)
	pub, reject := ParsePackageEvent(body, []string{"example-org"}, []string{"ghcr.io"}, false)
	require.Nil(t, reject)
	require.Equal(t, "ghcr.io/example-org/my-service", pub.Repository)
}

func TestParsePackageEventPrefersPackageURLRegistry(t *testing.T) {
	// Real registry_package payloads carry an internal host in
	// registry.url; package_url has the pullable registry.
	body := []byte(`{
		"action": "published",
		"registry_package": {
			"name": "test-app",
			"namespace": "example",
			"ecosystem": "CONTAINER",
			"registry": {"url": "https://CONTAINER.pkg.github.com/example"},
			"package_version": {
				"package_url": "ghcr.io/example/test-app:1.0.12",
				"container_metadata": {"tag": {"name": "1.0.12"}}
			}
		}
	}`)
	pub, reject := ParsePackageEvent(body, []string{"example"}, []string{"ghcr.io"}, false)
	require.Nil(t, reject)
	require.Equal(t, "ghcr.io/example/test-app", pub.Repository)
	require.Equal(t, "ghcr.io", pub.Registry)
	require.Equal(t, "1.0.12", pub.Version)
}

func TestParsePackageEventExamplePayload(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "examples", "package-webhook.json"))
	require.NoError(t, err)

	pub, reject := ParsePackageEvent(body, []string{"example"}, []string{"ghcr.io"}, false)
	require.Nil(t, reject)
	require.Equal(t, "ghcr.io/example/test-app", pub.Repository)
	require.Equal(t, "1.0.12", pub.Version)
}

func TestParsePackageEventRejections(t *testing.T) {
	tests := []struct {
		name       string
		body       []byte
		wantReason string
	}{
		{"non-published action", packageBody("updated", "example-org", "svc", "https://ghcr.io", "1.0.0"), "ignored"},
		{"non-allowlisted owner", packageBody("published", "evil-org", "svc", "https://ghcr.io", "1.0.0"), "ignored"},
		{"non-allowlisted registry", packageBody("published", "example-org", "svc", "https://docker.io", "1.0.0"), "ignored"},
		{"latest tag", packageBody("published", "example-org", "svc", "https://ghcr.io", "latest"), "invalid_version"},
		{"missing tag", packageBody("published", "example-org", "svc", "https://ghcr.io", ""), "invalid_version"},
		{"malformed tag", packageBody("published", "example-org", "svc", "https://ghcr.io", "bad tag!"), "invalid_version"},
		{"not json", []byte("not json"), "ignored"},
		{"no package object", []byte(`{"action":"published"}`), "ignored"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, reject := ParsePackageEvent(tt.body, []string{"example-org"}, []string{"ghcr.io"}, false)
			require.NotNil(t, reject)
			require.Equal(t, tt.wantReason, reject.Reason, "detail: %s", reject.Detail)
		})
	}
}

func TestParsePackageEventNonContainerType(t *testing.T) {
	body := []byte(`{
		"action": "published",
		"package": {
			"name": "svc",
			"namespace": "example-org",
			"package_type": "npm",
			"registry": {"url": "https://ghcr.io"},
			"package_version": {"container_metadata": {"tag": {"name": "1.0.0"}}}
		}
	}`)
	_, reject := ParsePackageEvent(body, []string{"example-org"}, []string{"ghcr.io"}, false)
	require.NotNil(t, reject)
	require.Equal(t, "ignored", reject.Reason)
}

func TestParsePackageEventAllowLatest(t *testing.T) {
	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "latest")
	_, reject := ParsePackageEvent(body, []string{"example-org"}, []string{"ghcr.io"}, true)
	require.Nil(t, reject, "latest should be accepted when explicitly allowed")
}

func TestValidateVersion(t *testing.T) {
	valid := []string{"1.2.3", "v1.2.3", "abc1234", "1.2.3-rc.1", "2024.01.15", "release_1"}
	for _, v := range valid {
		require.NoError(t, ValidateVersion(v, false), "ValidateVersion(%q)", v)
	}
	invalid := []string{"", "latest", "LATEST", "-leading-dash", ".leading-dot", "has space", "has/slash", "tab\tchar"}
	for _, v := range invalid {
		require.Error(t, ValidateVersion(v, false), "ValidateVersion(%q)", v)
	}
}
