package config

import (
	"testing"
	"time"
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
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":8080" {
		t.Fatalf("HTTPAddr = %q", cfg.HTTPAddr)
	}
	if cfg.DeployTimeout != 10*time.Minute {
		t.Fatalf("DeployTimeout = %v", cfg.DeployTimeout)
	}
	if len(cfg.AllowedRegistries) != 2 || cfg.AllowedRegistries[0] != "ghcr.io" || cfg.AllowedRegistries[1] != "CONTAINER.pkg.github.com" {
		t.Fatalf("AllowedRegistries = %v", cfg.AllowedRegistries)
	}
	if cfg.AllowedOwners[0] != "example-org" {
		t.Fatalf("owners not lowercased: %v", cfg.AllowedOwners)
	}
	if cfg.AllowLatestTag {
		t.Fatal("AllowLatestTag must default to false")
	}
	if cfg.MaxBodyBytes != 1<<20 {
		t.Fatalf("MaxBodyBytes = %d", cfg.MaxBodyBytes)
	}
	if cfg.QueueSize != 64 {
		t.Fatalf("QueueSize = %d", cfg.QueueSize)
	}
}

func TestLoadMultipleSecretsAndMappings(t *testing.T) {
	m := validEnv()
	m["GITHUB_WEBHOOK_SECRETS"] = "old-secret, new-secret,"
	m["PATH_MAPPINGS"] = "/opt=/projects,/mnt/data=/data"
	m["DEPLOY_TIMEOUT"] = "5m"
	cfg, err := parse(m)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Secrets) != 2 || cfg.Secrets[0] != "old-secret" || cfg.Secrets[1] != "new-secret" {
		t.Fatalf("Secrets = %v", cfg.Secrets)
	}
	if len(cfg.PathMappings) != 2 ||
		cfg.PathMappings[0].HostPrefix != "/opt" ||
		cfg.PathMappings[0].ControllerPrefix != "/projects" ||
		cfg.PathMappings[1].HostPrefix != "/mnt/data" {
		t.Fatalf("PathMappings = %+v", cfg.PathMappings)
	}
	if cfg.DeployTimeout != 5*time.Minute {
		t.Fatalf("DeployTimeout = %v", cfg.DeployTimeout)
	}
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
			if _, err := parse(m); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}
