// Package imageref parses Docker image references into repository identities.
package imageref

import (
	"fmt"
	"strings"
)

// NormalizeRepository returns the repository identity used for matching.
// It accepts tagged, tagless (implicit "latest"), and digest-pinned images.
func NormalizeRepository(image string) (string, error) {
	image = strings.TrimSpace(image)
	if image == "" {
		return "", fmt.Errorf("image is empty")
	}

	// Strip a digest suffix.
	if at := strings.Index(image, "@"); at != -1 {
		image = image[:at]
	}

	// Strip a tag: a colon that appears after the last slash.
	lastColon := strings.LastIndex(image, ":")
	lastSlash := strings.LastIndex(image, "/")
	if lastColon > lastSlash {
		image = image[:lastColon]
	}

	if image == "" {
		return "", fmt.Errorf("image repository is empty")
	}

	return image, nil
}
