package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	// LabelComposeDirectory names the folder a Compose project was started
	// from.
	LabelComposeDirectory = "com.docker.compose.project.working_dir"
	mountBind             = "bind"
	mountVolume           = "volume"
	envPUID               = "PUID"
	envPGID               = "PGID"
	envTimeZone           = "TZ"
	envSeparator          = "="
)

// stackFormat prints, for each container, what tells how its stack is set
// up and nothing else: its name and image, its Compose project and folder,
// its sandbox label, the user it runs as, where its mounts come from, the
// networks it is on, the host addresses its ports are published on, and
// of its environment only PUID, PGID and TZ. The rest of the environment,
// secrets included, never leaves the daemon.
const stackFormat = `{"name":{{json .Name}},"image":{{json .Config.Image}}` +
	`,"project":{{json (index .Config.Labels "` + LabelComposeProject + `")}}` +
	`,"directory":{{json (index .Config.Labels "` + LabelComposeDirectory + `")}}` +
	`,"sandbox":{{json (index .Config.Labels "` + LabelProject + `")}}` +
	`,"user":{{json .Config.User}}` +
	`,"mounts":[{{range .Mounts}}{"type":{{json .Type}},"source":{{json .Source}},"target":{{json .Destination}}},{{end}}null]` +
	`,"networks":[{{range $name, $_ := .NetworkSettings.Networks}}{{json $name}},{{end}}null]` +
	`,"addresses":[{{range $_, $bindings := .NetworkSettings.Ports}}{{range $bindings}}{{json .HostIp}},{{end}}{{end}}null]` +
	`,"env":[{{range .Config.Env}}{{$key := index (split . "=") 0}}{{if or (eq $key "` + envPUID + `") (eq $key "` + envPGID + `") (eq $key "` + envTimeZone + `")}}{{json .}},{{end}}{{end}}null]}`

// Mount is a host folder a container mounts, and where.
type Mount struct {
	Source string
	Target string
}

// StackContainer is how one running container is set up, as far as a
// convention for new apps can be read off it.
type StackContainer struct {
	Name  string
	Image string
	// Project and Directory are its Compose project and the folder that
	// project was started from; empty for a container started otherwise.
	Project   string
	Directory string
	// User is the user the container is told to run as; empty is the
	// image's own.
	User     string
	PUID     string
	PGID     string
	TimeZone string
	// Binds are the host folders it mounts; NamedVolumes counts the named
	// volumes.
	Binds        []Mount
	NamedVolumes int
	Networks     []string
	// Addresses are the host addresses its ports are published on, as
	// 0.0.0.0 or 127.0.0.1; none when it publishes no port.
	Addresses []string
}

// Stacks reads how the running containers are set up, sandbox runs left
// out.
func (sandbox *Sandbox) Stacks(ctx context.Context) ([]StackContainer, error) {
	listed, stderr, err := sandbox.run(ctx, "", nil, "ps", "-q")
	if err != nil {
		return nil, fmt.Errorf("list containers: %w: %s", err, strings.TrimSpace(string(stderr)))
	}
	identifiers := strings.Fields(string(listed))
	if len(identifiers) == 0 {
		return nil, nil
	}
	output, stderr, err := sandbox.run(ctx, "", nil, append([]string{"inspect", "--format", stackFormat}, identifiers...)...)
	if err != nil {
		return nil, fmt.Errorf("read how the containers are set up: %w: %s", err, strings.TrimSpace(string(stderr)))
	}
	return parseStacks(output)
}

// parseStacks reads stackFormat's lines. Each list there ends in a null,
// which keeps the commas valid whatever its length.
func parseStacks(output []byte) ([]StackContainer, error) {
	var containers []StackContainer
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var read struct {
			Name, Image, Project, Directory, Sandbox, User string
			Mounts                                         []*struct{ Type, Source, Target string }
			Networks, Addresses, Env                       []*string
		}
		if err := json.Unmarshal([]byte(line), &read); err != nil {
			return nil, fmt.Errorf("unexpected docker inspect output: %w", err)
		}
		if read.Sandbox != "" {
			continue
		}
		container := StackContainer{Name: strings.TrimPrefix(read.Name, "/"), Image: read.Image, Project: read.Project, Directory: read.Directory,
			User: read.User, Networks: present(read.Networks), Addresses: present(read.Addresses)}
		for _, mount := range read.Mounts {
			switch {
			case mount == nil:
			case mount.Type == mountBind:
				container.Binds = append(container.Binds, Mount{Source: mount.Source, Target: mount.Target})
			case mount.Type == mountVolume:
				container.NamedVolumes++
			}
		}
		for _, variable := range present(read.Env) {
			key, value, _ := strings.Cut(variable, envSeparator)
			switch key {
			case envPUID:
				container.PUID = value
			case envPGID:
				container.PGID = value
			case envTimeZone:
				container.TimeZone = value
			}
		}
		containers = append(containers, container)
	}
	return containers, nil
}

// present are the values of a list without the null that ends it.
func present(values []*string) []string {
	var kept []string
	for _, value := range values {
		if value != nil {
			kept = append(kept, *value)
		}
	}
	return kept
}
