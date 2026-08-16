package imageref

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeRepository(t *testing.T) {
	tests := []struct {
		name    string
		image   string
		want    string
		wantErr bool
	}{
		{"tagged", "ghcr.io/example-org/my-service:1.2.3", "ghcr.io/example-org/my-service", false},
		{"tagless implicit latest", "ghcr.io/example-org/my-service", "ghcr.io/example-org/my-service", false},
		{"digest pinned", "ghcr.io/example-org/my-service@sha256:abc123", "ghcr.io/example-org/my-service", false},
		{"tag and digest", "ghcr.io/example-org/my-service:1.2.3@sha256:abc123", "ghcr.io/example-org/my-service", false},
		{"registry port", "registry:5000/svc:1.0.0", "registry:5000/svc", false},
		{"registry port tagless", "registry:5000/svc", "registry:5000/svc", false},
		{"bare name", "nginx:1.25", "nginx", false},
		{"whitespace", "  ghcr.io/o/s:1  ", "ghcr.io/o/s", false},
		{"empty", "", "", true},
		{"only tag", ":1.2.3", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeRepository(tt.image)
			if tt.wantErr {
				require.Error(t, err, "NormalizeRepository(%q)", tt.image)
			} else {
				require.NoError(t, err, "NormalizeRepository(%q)", tt.image)
			}
			require.Equal(t, tt.want, got, "NormalizeRepository(%q)", tt.image)
		})
	}
}
