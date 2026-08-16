// Package compose reads Docker Compose YAML and detects the environment
// variable used for a service's image version.
package compose

import (
	"errors"
	"fmt"
	"os"
	"regexp"

	"gopkg.in/yaml.v3"
)

type ComposeFile struct {
	Services map[string]ComposeService `yaml:"services"`
}

type ComposeService struct {
	Image string `yaml:"image"`
}

func LoadComposeFile(path string) (ComposeFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ComposeFile{}, fmt.Errorf("read Compose YAML %q: %w", path, err)
	}

	var file ComposeFile
	if err := yaml.Unmarshal(data, &file); err != nil {
		return ComposeFile{}, fmt.Errorf("parse Compose YAML %q: %w", path, err)
	}

	return file, nil
}

var variablePattern = regexp.MustCompile(
	`(?:\$\{([A-Za-z_][A-Za-z0-9_]*)(?::?[-+?][^}]*)?\}|\$([A-Za-z_][A-Za-z0-9_]*))`,
)

// tagSplitIndex returns the index of the colon separating repository and
// tag, ignoring colons inside ${...} interpolation expressions.
// It returns -1 when the expression has no tag.
func tagSplitIndex(imageExpression string) int {
	depth := 0
	split := -1

	for i := 0; i < len(imageExpression); i++ {
		switch {
		case imageExpression[i] == '$' &&
			i+1 < len(imageExpression) &&
			imageExpression[i+1] == '{':
			depth++
			i++
		case imageExpression[i] == '}' && depth > 0:
			depth--
		case imageExpression[i] == ':' && depth == 0:
			split = i
		case imageExpression[i] == '/' && depth == 0:
			// A later slash means the earlier colon was a registry port.
			split = -1
		}
	}

	return split
}

var (
	ErrNoTag             = errors.New("image expression has no tag")
	ErrNoVersionVariable = errors.New("no version variable in tag")
	ErrAmbiguousVariable = errors.New("multiple variables in tag are ambiguous")
)

// DetectVersionVariable returns the environment variable that controls the
// image tag in a raw Compose image expression. Variables are detected only
// in the tag portion, never in the registry or repository path.
func DetectVersionVariable(imageExpression string) (string, error) {
	split := tagSplitIndex(imageExpression)
	if split == -1 {
		return "", ErrNoTag
	}

	tagExpression := imageExpression[split+1:]
	matches := variablePattern.FindAllStringSubmatch(tagExpression, -1)

	switch len(matches) {
	case 0:
		return "", ErrNoVersionVariable
	case 1:
		if matches[0][1] != "" {
			return matches[0][1], nil
		}
		return matches[0][2], nil
	default:
		return "", ErrAmbiguousVariable
	}
}
