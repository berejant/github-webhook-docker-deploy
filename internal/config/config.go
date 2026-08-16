// Package config loads controller configuration from the environment (and an
// optional .env file) using caarlos0/env and joho/godotenv.
package config

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/caarlos0/env/v10"
	"github.com/joho/godotenv"
)

// PathMapping rewrites a host path prefix (as seen in Compose labels) to the
// prefix where the same directory is mounted inside the controller container.
// The environment form is host_prefix=controller_prefix.
type PathMapping struct {
	HostPrefix       string
	ControllerPrefix string
}

type Config struct {
	HTTPAddr           string        `env:"HTTP_ADDR" envDefault:":8080"`
	Secrets            []string      `env:"GITHUB_WEBHOOK_SECRETS,required"`
	AllowedOwners      []string      `env:"ALLOWED_GITHUB_OWNERS,required"`
	AllowedRegistries  []string      `env:"ALLOWED_REGISTRIES" envDefault:"ghcr.io,CONTAINER.pkg.github.com"`
	AllowedProjectRoot string        `env:"ALLOWED_PROJECT_ROOT,required"`
	PathMappings       []PathMapping `env:"PATH_MAPPINGS"`
	DeployTimeout      time.Duration `env:"DEPLOY_TIMEOUT" envDefault:"10m"`
	AllowLatestTag     bool          `env:"ALLOW_LATEST_TAG" envDefault:"false"`
	MaxBodyBytes       int64         `env:"MAX_BODY_BYTES" envDefault:"1048576"`
	QueueSize          int           `env:"QUEUE_SIZE" envDefault:"64"`
}

// Load reads an optional .env file (existing environment variables win) and
// parses the process environment into a Config.
func Load() (Config, error) {
	// A missing .env file is not an error; it is optional local convenience.
	_ = godotenv.Load()
	return parse(nil)
}

// parse builds a Config from the given environment map, or from the process
// environment when the map is nil. Tests use the map form.
func parse(environment map[string]string) (Config, error) {
	opts := env.Options{
		FuncMap: map[reflect.Type]env.ParserFunc{
			reflect.TypeOf(PathMapping{}): parsePathMapping,
		},
	}
	if environment != nil {
		opts.Environment = environment
	}

	var cfg Config
	if err := env.ParseWithOptions(&cfg, opts); err != nil {
		return Config{}, err
	}
	return normalize(cfg)
}

// parsePathMapping parses one comma-separated PATH_MAPPINGS element.
func parsePathMapping(value string) (any, error) {
	host, controller, ok := strings.Cut(value, "=")
	host = strings.TrimSpace(host)
	controller = strings.TrimSpace(controller)
	if !ok || host == "" || controller == "" ||
		!filepath.IsAbs(host) || !filepath.IsAbs(controller) {
		return nil, fmt.Errorf("PATH_MAPPINGS entry %q must be an absolute host_prefix=controller_prefix pair", value)
	}
	return PathMapping{
		HostPrefix:       filepath.Clean(host),
		ControllerPrefix: filepath.Clean(controller),
	}, nil
}

// normalize trims list entries, lowercases owners, and enforces the
// invariants the rest of the controller relies on.
func normalize(cfg Config) (Config, error) {
	cfg.Secrets = trimNonEmpty(cfg.Secrets)
	if len(cfg.Secrets) == 0 {
		return Config{}, fmt.Errorf("GITHUB_WEBHOOK_SECRETS must contain at least one non-empty secret")
	}

	cfg.AllowedOwners = trimNonEmpty(cfg.AllowedOwners)
	for i, owner := range cfg.AllowedOwners {
		cfg.AllowedOwners[i] = strings.ToLower(owner)
	}
	if len(cfg.AllowedOwners) == 0 {
		return Config{}, fmt.Errorf("ALLOWED_GITHUB_OWNERS must contain at least one owner")
	}

	cfg.AllowedRegistries = trimNonEmpty(cfg.AllowedRegistries)
	if len(cfg.AllowedRegistries) == 0 {
		cfg.AllowedRegistries = []string{"ghcr.io"}
	}

	cfg.AllowedProjectRoot = filepath.Clean(strings.TrimSpace(cfg.AllowedProjectRoot))
	if cfg.AllowedProjectRoot == "." || cfg.AllowedProjectRoot == "/" || !filepath.IsAbs(cfg.AllowedProjectRoot) {
		return Config{}, fmt.Errorf("ALLOWED_PROJECT_ROOT must be an absolute path other than /")
	}

	if cfg.DeployTimeout <= 0 {
		return Config{}, fmt.Errorf("DEPLOY_TIMEOUT must be a positive duration")
	}
	if cfg.QueueSize <= 0 {
		return Config{}, fmt.Errorf("QUEUE_SIZE must be a positive integer")
	}
	if cfg.MaxBodyBytes <= 0 {
		return Config{}, fmt.Errorf("MAX_BODY_BYTES must be a positive integer")
	}

	return cfg, nil
}

func trimNonEmpty(values []string) []string {
	var out []string
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}
