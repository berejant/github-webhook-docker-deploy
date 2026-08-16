// Package dockerx abstracts the Docker Engine API for container discovery.
package dockerx

import (
	"context"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// Container is the subset of container state the controller needs.
type Container struct {
	ID     string
	Name   string
	Image  string
	State  string // e.g. "running", "exited"
	Labels map[string]string
}

func (c Container) Running() bool {
	return c.State == string(container.StateRunning)
}

// Client lists containers on the Docker host.
type Client interface {
	// ListContainers returns all containers, including stopped ones.
	ListContainers(ctx context.Context) ([]Container, error)
	Ping(ctx context.Context) error
}

type sdkClient struct {
	cli *client.Client
}

// NewClient connects to the Docker daemon using standard environment
// configuration (DOCKER_HOST or the default socket).
func NewClient() (Client, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	return &sdkClient{cli: cli}, nil
}

func (c *sdkClient) ListContainers(ctx context.Context) ([]Container, error) {
	result, err := c.cli.ContainerList(ctx, client.ContainerListOptions{
		All: true,
	})
	if err != nil {
		return nil, err
	}

	out := make([]Container, 0, len(result.Items))
	for _, s := range result.Items {
		name := ""
		if len(s.Names) > 0 {
			name = strings.TrimPrefix(s.Names[0], "/")
		}
		out = append(out, Container{
			ID:     s.ID,
			Name:   name,
			Image:  s.Image,
			State:  string(s.State),
			Labels: s.Labels,
		})
	}
	return out, nil
}

func (c *sdkClient) Ping(ctx context.Context) error {
	_, err := c.cli.Ping(ctx, client.PingOptions{})
	return err
}
