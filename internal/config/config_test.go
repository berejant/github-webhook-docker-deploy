package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validEnv() map[string]string {
	return map[string]string{
		"GITHUB_WEBHOOK_SECRETS": "secret-1",
		"ALLOWED_GITHUB_OWNERS":  "Example-Org",
		"ALLOWED_PROJECT_ROOT":   "/opt",
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := parse(validEnv())
	require.NoError(t, err)
	assert.Equal(t, ":8080", cfg.HTTPAddr)
	assert.Equal(t, 10*time.Minute, cfg.DeployTimeout)
	assert.Equal(t, []string{"ghcr.io"}, cfg.AllowedRegistries)
	assert.Equal(t, "example-org", cfg.AllowedOwners[0], "owners must be lowercased")
	assert.False(t, cfg.AllowLatestTag, "AllowLatestTag must default to false")
	assert.Equal(t, int64(1<<20), cfg.MaxBodyBytes)
	assert.Equal(t, 64, cfg.QueueSize)
}

func TestLoadMultipleSecretsAndMappings(t *testing.T) {
	m := validEnv()
	m["GITHUB_WEBHOOK_SECRETS"] = "old-secret, new-secret,"
	m["PATH_MAPPINGS"] = "/opt=/projects,/mnt/data=/data"
	m["DEPLOY_TIMEOUT"] = "5m"
	cfg, err := parse(m)
	require.NoError(t, err)
	assert.Equal(t, []string{"old-secret", "new-secret"}, cfg.Secrets)
	require.Len(t, cfg.PathMappings, 2)
	assert.Equal(t, "/opt", cfg.PathMappings[0].HostPrefix)
	assert.Equal(t, "/projects", cfg.PathMappings[0].ControllerPrefix)
	assert.Equal(t, "/mnt/data", cfg.PathMappings[1].HostPrefix)
	assert.Equal(t, 5*time.Minute, cfg.DeployTimeout)
}

func TestLoadRejectsInvalid(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]string)
	}{
		{"secrets unset", func(m map[string]string) { delete(m, "GITHUB_WEBHOOK_SECRETS") }},
		{"secrets blank", func(m map[string]string) { m["GITHUB_WEBHOOK_SECRETS"] = " , " }},
		{"owners unset", func(m map[string]string) { delete(m, "ALLOWED_GITHUB_OWNERS") }},
		{"owners blank", func(m map[string]string) { m["ALLOWED_GITHUB_OWNERS"] = " " }},
		{"root unset", func(m map[string]string) { delete(m, "ALLOWED_PROJECT_ROOT") }},
		{"root is /", func(m map[string]string) { m["ALLOWED_PROJECT_ROOT"] = "/" }},
		{"root relative", func(m map[string]string) { m["ALLOWED_PROJECT_ROOT"] = "opt" }},
		{"bad mapping", func(m map[string]string) { m["PATH_MAPPINGS"] = "/opt" }},
		{"relative mapping", func(m map[string]string) { m["PATH_MAPPINGS"] = "opt=projects" }},
		{"bad timeout", func(m map[string]string) { m["DEPLOY_TIMEOUT"] = "soon" }},
		{"zero timeout", func(m map[string]string) { m["DEPLOY_TIMEOUT"] = "0s" }},
		{"bad queue size", func(m map[string]string) { m["QUEUE_SIZE"] = "0" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := validEnv()
			tc.mutate(m)
			_, err := parse(m)
			require.Error(t, err)
		})
	}
}
