package webhook

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// packageEvent covers both the "package" and "registry_package" GitHub
// event payload shapes; they share the same package object structure.
type packageEvent struct {
	Action          string       `json:"action"`
	Package         *packageInfo `json:"package"`
	RegistryPackage *packageInfo `json:"registry_package"`
}

type packageInfo struct {
	Name           string        `json:"name"`
	Namespace      string        `json:"namespace"`
	Ecosystem      string        `json:"ecosystem"`
	PackageType    string        `json:"package_type"`
	Registry       *registryInfo `json:"registry"`
	PackageVersion *packageVer   `json:"package_version"`
}

type registryInfo struct {
	URL string `json:"url"`
}

type packageVer struct {
	ContainerMetadata *containerMetadata `json:"container_metadata"`
}

type containerMetadata struct {
	Tag *tagInfo `json:"tag"`
}

type tagInfo struct {
	Name string `json:"name"`
}

// PackagePublication is a validated package publication extracted from a
// webhook payload.
type PackagePublication struct {
	Repository string // normalized: <registry>/<owner>/<name>
	Owner      string
	Name       string
	Registry   string
	Version    string
}

// RejectError explains why a payload was not accepted. Reason strings for
// skips come from the canonical reason list.
type RejectError struct {
	Reason string // e.g. "invalid_version", "ignored"
	Detail string
}

func (e *RejectError) Error() string { return e.Detail }

var versionPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)

// ValidateVersion applies the deterministic tag policy: a syntactically
// valid image tag, with "latest" rejected unless explicitly allowed.
func ValidateVersion(version string, allowLatest bool) error {
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("tag %q is not a valid image tag", version)
	}
	if !allowLatest && strings.EqualFold(version, "latest") {
		return fmt.Errorf(`tag "latest" is not allowed; publish an immutable version tag`)
	}
	return nil
}

// ParsePackageEvent validates a package webhook payload against the
// configured allowlists and returns the publication to deploy.
func ParsePackageEvent(
	body []byte,
	allowedOwners []string,
	allowedRegistries []string,
	allowLatest bool,
) (PackagePublication, *RejectError) {
	var event packageEvent
	if err := json.Unmarshal(body, &event); err != nil {
		return PackagePublication{}, &RejectError{
			Reason: "ignored",
			Detail: "payload is not valid JSON",
		}
	}

	pkg := event.Package
	if pkg == nil {
		pkg = event.RegistryPackage
	}
	if pkg == nil {
		return PackagePublication{}, &RejectError{
			Reason: "ignored",
			Detail: "payload contains no package object",
		}
	}

	if event.Action != "published" {
		return PackagePublication{}, &RejectError{
			Reason: "ignored",
			Detail: fmt.Sprintf("package action %q is not published", event.Action),
		}
	}

	packageType := pkg.PackageType
	if packageType == "" {
		packageType = pkg.Ecosystem
	}
	if !strings.EqualFold(packageType, "container") {
		return PackagePublication{}, &RejectError{
			Reason: "ignored",
			Detail: fmt.Sprintf("package type %q is not container", packageType),
		}
	}

	registry := registryHost(pkg.Registry)
	if registry == "" {
		return PackagePublication{}, &RejectError{
			Reason: "ignored",
			Detail: "payload contains no registry",
		}
	}
	if !containsFold(allowedRegistries, registry) {
		return PackagePublication{}, &RejectError{
			Reason: "ignored",
			Detail: fmt.Sprintf("registry %q is not allowlisted", registry),
		}
	}

	owner := strings.ToLower(strings.TrimSpace(pkg.Namespace))
	if owner == "" {
		return PackagePublication{}, &RejectError{
			Reason: "ignored",
			Detail: "payload contains no package owner",
		}
	}
	if !containsFold(allowedOwners, owner) {
		return PackagePublication{}, &RejectError{
			Reason: "ignored",
			Detail: fmt.Sprintf("owner %q is not allowlisted", owner),
		}
	}

	name := strings.ToLower(strings.TrimSpace(pkg.Name))
	if name == "" || strings.ContainsAny(name, "/\\ ") {
		return PackagePublication{}, &RejectError{
			Reason: "ignored",
			Detail: "package name is missing or malformed",
		}
	}

	tag := ""
	if pkg.PackageVersion != nil &&
		pkg.PackageVersion.ContainerMetadata != nil &&
		pkg.PackageVersion.ContainerMetadata.Tag != nil {
		tag = pkg.PackageVersion.ContainerMetadata.Tag.Name
	}
	if err := ValidateVersion(tag, allowLatest); err != nil {
		return PackagePublication{}, &RejectError{
			Reason: "invalid_version",
			Detail: err.Error(),
		}
	}

	return PackagePublication{
		Repository: strings.ToLower(registry) + "/" + owner + "/" + name,
		Owner:      owner,
		Name:       name,
		Registry:   strings.ToLower(registry),
		Version:    tag,
	}, nil
}

func registryHost(r *registryInfo) string {
	if r == nil || strings.TrimSpace(r.URL) == "" {
		return ""
	}
	raw := strings.TrimSpace(r.URL)
	if !strings.Contains(raw, "://") {
		return strings.TrimSuffix(raw, "/")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

func containsFold(list []string, value string) bool {
	for _, item := range list {
		if strings.EqualFold(item, value) {
			return true
		}
	}
	return false
}
