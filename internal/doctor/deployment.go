package doctor

import (
	"context"
	"slices"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/sandbox"
)

// HostCheck is what the Docker host says about a stack before it is
// saved for it: the external networks it needs that the host lacks, and
// the containers of a Compose project of the same name that already run.
type HostCheck struct {
	MissingNetworks []string
	// Running are the containers of a stack called as this one that are
	// up now. Saving files never touches them.
	Running []string
}

// CheckHost asks the Docker host for the networks a stack joins and for a
// running stack of its name. Nothing on the host is changed.
func CheckHost(ctx context.Context, docker *sandbox.Sandbox, networks []string, project string) (HostCheck, error) {
	existing, err := docker.Networks(ctx)
	if err != nil {
		return HostCheck{}, err
	}
	containers, err := docker.Containers(ctx)
	if err != nil {
		return HostCheck{}, err
	}
	var check HostCheck
	for _, network := range networks {
		if !slices.Contains(existing, network) {
			check.MissingNetworks = append(check.MissingNetworks, network)
		}
	}
	for _, container := range containers {
		if container.Labels[sandbox.LabelComposeProject] == project && container.Labels[sandbox.LabelProject] == "" {
			check.Running = append(check.Running, container.Name)
		}
	}
	slices.Sort(check.Running)
	return check, nil
}

// LookupHostCheck checks the Docker host the configuration names.
func LookupHostCheck(ctx context.Context, configuration config.Config, projectsDir string, networks []string, project string) (HostCheck, error) {
	docker, err := sandbox.FromConfig(configuration, projectsDir)
	if err != nil {
		return HostCheck{}, err
	}
	return CheckHost(ctx, docker, networks, project)
}
