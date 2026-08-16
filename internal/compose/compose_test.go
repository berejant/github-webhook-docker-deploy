package compose

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDetectVersionVariable(t *testing.T) {
	tests := []struct {
		name    string
		expr    string
		want    string
		wantErr error
	}{
		{"braced variable", "ghcr.io/example-org/cartgaroo:${CARTGAROO_VERSION}", "CARTGAROO_VERSION", nil},
		{"bare variable", "ghcr.io/example-org/my-service:$VERSION", "VERSION", nil},
		{"required syntax with colon", "ghcr.io/example-org/my-service:${MY_SERVICE_VERSION:?MY_SERVICE_VERSION is required}", "MY_SERVICE_VERSION", nil},
		{"default syntax with colon", "ghcr.io/example-org/my-service:${VAR:-latest}", "VAR", nil},
		{"static latest", "ghcr.io/example-org/my-service:latest", "", ErrNoVersionVariable},
		{"no tag", "ghcr.io/example-org/my-service", "", ErrNoTag},
		{"multiple variables ambiguous", "ghcr.io/example-org/my-service:${MAJOR}.${MINOR}", "", ErrAmbiguousVariable},
		{"variable in repository path not selected", "ghcr.io/${ORG}/my-service:1.2.3", "", ErrNoVersionVariable},
		{"variable in repository, variable in tag", "ghcr.io/${ORG}/my-service:${VERSION}", "VERSION", nil},
		{"registry port does not confuse split", "registry:5000/svc:${VAR}", "VAR", nil},
		{"registry port without tag", "registry:5000/svc", "", ErrNoTag},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DetectVersionVariable(tt.expr)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("DetectVersionVariable(%q) error = %v, want %v", tt.expr, err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("DetectVersionVariable(%q) = %q, want %q", tt.expr, got, tt.want)
			}
		})
	}
}

func TestLoadComposeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "compose.yaml")
	content := `
services:
  app:
    image: ghcr.io/example-org/my-service:${MY_SERVICE_VERSION}
  db:
    image: postgres:16
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	file, err := LoadComposeFile(path)
	if err != nil {
		t.Fatalf("LoadComposeFile: %v", err)
	}
	if got := file.Services["app"].Image; got != "ghcr.io/example-org/my-service:${MY_SERVICE_VERSION}" {
		t.Fatalf("app image = %q", got)
	}
	if _, ok := file.Services["db"]; !ok {
		t.Fatal("db service missing")
	}
}

func TestLoadComposeFileInvalidYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(path, []byte("services: [not: valid"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadComposeFile(path); err == nil {
		t.Fatal("expected parse error")
	}
}
