package pipeline

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aiulian25/composewright/internal/composefile"
	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/export"
)

const (
	everyAddress       = "every address of this machine"
	outcomePort        = "%s:%s → %s:%d/%s"
	outcomeMount       = "%s → %s:%s"
	outcomeReadOnly    = " (read-only)"
	outcomeNamedVolume = "named volume %s"
	volumeTypeBind     = "bind"
)

// Outcome is what starting a project's compose.yaml gives, read from the
// file itself so it is exact: where data is mounted from, the networks
// joined, the ports published and the address people open.
type Outcome struct {
	// Mounts are each service's mounts: the host folder or named volume,
	// then the service and the path inside it.
	Mounts []string
	// ExternalNetworks must exist on the Docker host before the stack
	// starts; Networks are the ones the stack makes itself.
	ExternalNetworks []string
	Networks         []string
	// Ports are the published ports, as address:port → service:port.
	Ports []string
	// HostPaths are the folders and files mounted from the Docker host.
	HostPaths []string
	URL       string
}

// Outcome reads the stored version's compose.yaml for what it mounts,
// joins and publishes.
func (stored *Stored) Outcome(ctx context.Context, profile config.Profile) (Outcome, error) {
	project, err := composefile.Load(ctx, export.ComposeName, []byte(stored.Generation.ComposeYAML), nil, false)
	if err != nil {
		return Outcome{}, err
	}
	var outcome Outcome
	for _, name := range project.ServiceNames() {
		service := project.Services[name]
		for _, volume := range service.Volumes {
			source := fmt.Sprintf(outcomeNamedVolume, volume.Source)
			if volume.Type == volumeTypeBind {
				source = volume.Source
				outcome.HostPaths = append(outcome.HostPaths, volume.Source)
			}
			mount := fmt.Sprintf(outcomeMount, source, name, volume.Target)
			if volume.ReadOnly {
				mount += outcomeReadOnly
			}
			outcome.Mounts = append(outcome.Mounts, mount)
		}
		for _, port := range service.Ports {
			if port.Published == "" {
				continue
			}
			address := port.HostIP
			if address == "" {
				address = everyAddress
			}
			outcome.Ports = append(outcome.Ports, fmt.Sprintf(outcomePort, address, port.Published, name, port.Target, port.Protocol))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(project.Networks)) {
		network := project.Networks[key]
		if network.External {
			outcome.ExternalNetworks = append(outcome.ExternalNetworks, network.Name)
			continue
		}
		outcome.Networks = append(outcome.Networks, key)
	}
	slices.Sort(outcome.HostPaths)
	outcome.HostPaths = slices.Compact(outcome.HostPaths)
	if outcome.URL, err = stored.publicURL(profile); err != nil {
		return Outcome{}, err
	}
	outcome.URL = strings.TrimSpace(outcome.URL)
	return outcome, nil
}
