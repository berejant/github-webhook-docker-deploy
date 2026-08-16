package compose

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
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
			require.ErrorIs(t, err, tt.wantErr, "DetectVersionVariable(%q)", tt.expr)
			require.Equal(t, tt.want, got, "DetectVersionVariable(%q)", tt.expr)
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
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))

	file, err := LoadComposeFile(path)
	require.NoError(t, err)
	require.Equal(t, "ghcr.io/example-org/my-service:${MY_SERVICE_VERSION}", file.Services["app"].Image)
	require.Contains(t, file.Services, "db")
}

func TestLoadComposeFileInvalidYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "compose.yaml")
	require.NoError(t, os.WriteFile(path, []byte("services: [not: valid"), 0o644))

	_, err := LoadComposeFile(path)
	require.Error(t, err)
}
