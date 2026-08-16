package webhook

import (
	"fmt"
	"testing"
)

func packageBody(action, owner, name, registryURL, tag string) []byte {
	return fmt.Appendf(nil, `{
		"action": %q,
		"package": {
			"name": %q,
			"namespace": %q,
			"package_type": "CONTAINER",
			"registry": {"url": %q},
			"package_version": {"container_metadata": {"tag": {"name": %q}}}
		}
	}`, action, name, owner, registryURL, tag)
}

func TestParsePackageEventAccepted(t *testing.T) {
	body := packageBody("published", "Example-Org", "My-Service", "https://ghcr.io", "1.2.3")
	pub, reject := ParsePackageEvent(body, []string{"example-org"}, []string{"ghcr.io"}, false)
	if reject != nil {
		t.Fatalf("unexpected reject: %v", reject)
	}
	if pub.Repository != "ghcr.io/example-org/my-service" {
		t.Fatalf("repository = %q", pub.Repository)
	}
	if pub.Version != "1.2.3" {
		t.Fatalf("version = %q", pub.Version)
	}
}

func TestParsePackageEventRegistryPackageShape(t *testing.T) {
	body := []byte(`{
		"action": "published",
		"registry_package": {
			"name": "my-service",
			"namespace": "example-org",
			"ecosystem": "CONTAINER",
			"registry": {"url": "https://ghcr.io"},
			"package_version": {"container_metadata": {"tag": {"name": "abc1234"}}}
		}
	}`)
	pub, reject := ParsePackageEvent(body, []string{"example-org"}, []string{"ghcr.io"}, false)
	if reject != nil {
		t.Fatalf("unexpected reject: %v", reject)
	}
	if pub.Repository != "ghcr.io/example-org/my-service" {
		t.Fatalf("repository = %q", pub.Repository)
	}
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
			if reject == nil {
				t.Fatal("expected reject")
			}
			if reject.Reason != tt.wantReason {
				t.Fatalf("reason = %q, want %q (%s)", reject.Reason, tt.wantReason, reject.Detail)
			}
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
	if reject == nil || reject.Reason != "ignored" {
		t.Fatalf("expected ignored reject, got %v", reject)
	}
}

func TestParsePackageEventAllowLatest(t *testing.T) {
	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "latest")
	_, reject := ParsePackageEvent(body, []string{"example-org"}, []string{"ghcr.io"}, true)
	if reject != nil {
		t.Fatalf("latest should be accepted when explicitly allowed: %v", reject)
	}
}

func TestValidateVersion(t *testing.T) {
	valid := []string{"1.2.3", "v1.2.3", "abc1234", "1.2.3-rc.1", "2024.01.15", "release_1"}
	for _, v := range valid {
		if err := ValidateVersion(v, false); err != nil {
			t.Errorf("ValidateVersion(%q) = %v, want nil", v, err)
		}
	}
	invalid := []string{"", "latest", "LATEST", "-leading-dash", ".leading-dot", "has space", "has/slash", "tab\tchar"}
	for _, v := range invalid {
		if err := ValidateVersion(v, false); err == nil {
			t.Errorf("ValidateVersion(%q) = nil, want error", v)
		}
	}
}
