package render

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/ir"
	"github.com/aiulian25/composewright/internal/rules"
)

// noWebPortLine is the Open it line for an app that has neither a published
// port nor a web port another container could reach.
const noWebPortLine = "No port is published, and the app has no web port to open."

const (
	modeReadOnly        = "read-only"
	modeReadWrite       = "read-write"
	hostPathLine        = "%s, mounted %s at %s in %s"
	unresolvedOwnerLine = "%s (%s): %s"
	commentPrefix       = "    # "
	ownerProjectFolder  = "the stack's own folder, for the user who manages its files; not the data folders in it"
	ownerFixedUser      = "%s runs as this user"
	ownerIdentity       = "%s runs as the PUID:PGID in .env; change both together"
	ownerTakenOver      = "the image takes ownership of its data folder itself when it first starts; leave it"
	ownerUnknown        = "the image does not say which user writes here; if the app reports a permission error, give the folder to the user its logs name"
)

// plainShellWord matches text no shell expands, splits or reads as syntax.
var plainShellWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// lineBreaks keeps a command on its line of the indented block.
var lineBreaks = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

// Deploy writes DEPLOY.md: how to start the stack, where it is reached, what
// to do on the proxy side, storage preparation and first-login steps.
func Deploy(plan *ir.IR, options Options, status string) []byte {
	var text strings.Builder
	write := func(format string, arguments ...any) { fmt.Fprintf(&text, format+"\n", arguments...) }
	write("# %s", plan.App.Name)
	write("")
	if plan.App.Summary != "" {
		write("%s", singleLine(plan.App.Summary))
		write("")
	}
	if plan.App.UpstreamURL != "" {
		write("Upstream: %s", plan.App.UpstreamURL)
	}
	write("Validation: %s", status)
	if options.CheckedPlatform != "" {
		write("Platform: verified for %s, every image has a variant for it", options.CheckedPlatform)
	}
	write("")
	write("## Start it")
	write("")
	write("In the folder that holds compose.yaml and .env:")
	write("")
	write("    docker compose up -d")
	write("    docker compose ps")
	write("")
	options.reachSection(plan, write)
	options.storageSection(plan, write)
	configSection(plan, write)
	needsSection(plan, options, write)
	optionalSection(plan, write)
	notesSection(plan, write)
	write("## Secrets")
	write("")
	write(".env holds the generated secrets in plain text. Keep it private (mode 0600) and out of version control;")
	write("composewright keeps an encrypted copy, so `composewright show %s --reveal` prints them again.", plan.App.Name)
	if files := slices.Sorted(maps.Keys(plan.SecretFiles(nil))); len(files) > 0 {
		write("")
		write("These secrets are files instead, which the containers read under %s: %s.", ir.SecretMountDirectory, strings.Join(files, ", "))
		write("Keep the %s folder private (mode 0700) and its files at mode 0600, as the export writes them.", ir.SecretsDirectory)
	}
	return []byte(text.String())
}

func (options Options) reachSection(plan *ir.IR, write func(string, ...any)) {
	app := plan.AppService()
	if app == nil {
		return
	}
	write("## Open it")
	write("")
	port, hasWebPort := webPort(app)
	networks := options.networks()
	for _, network := range networks {
		line := fmt.Sprintf("- The app joins the external network `%s`.", network.Name)
		if hasWebPort {
			line += " " + proxyStep(network, options.networkHost(network, plan.App.Name), options.publicPath(), app.Name, port)
		}
		write("%s", line)
	}
	if len(networks) > 0 {
		write("")
		write("These networks must exist before the stack starts; create one your proxy has not made yet with `docker network create <name>`.")
		write("")
	}
	hostPort := publishedHostPort(app)
	internalPort, hasInternalPort := containerWebPort(app)
	unpublished := options.ExposeVia == ExposeNone || hostPort == 0
	switch {
	case unpublished && len(networks) > 0:
		write("No port is published; the networks above are the way in.")
	case unpublished && !hasInternalPort:
		write(noWebPortLine)
	case unpublished:
		write("No port is published. Reach it from another container on the same network at http://%s:%d.", app.Name, internalPort)
	case options.ExposeVia == ExposeLAN:
		write("Published on every interface: http://<this-host>:%d. Put a reverse proxy with TLS in front before exposing it further.", hostPort)
	default:
		write("Published on this machine only: http://localhost:%d", hostPort)
	}
	servedOnPort := options.PublicHost != "" && len(networks) == 0 && options.ExposeVia != ExposeNone
	if servedOnPort {
		write("Point https://%s at the published port.", options.PublicHost)
	}
	write("")
}

func proxyStep(network config.ProfileNetwork, host, path, service string, port int) string {
	target := fmt.Sprintf("http://%s:%d", service, port)
	if step, found := pathStep(network, host, path, target); found {
		return step
	}
	switch network.Provider {
	case providerTraefik:
		return fmt.Sprintf("Traefik routes https://%s to it through the labels in compose.yaml.", host+path)
	case providerNPM:
		return fmt.Sprintf("In Nginx Proxy Manager, add a proxy host %s that forwards to %s.", host, target)
	case providerCaddy:
		return fmt.Sprintf("In your Caddyfile add:\n\n    %s {\n        reverse_proxy %s:%d\n    }", host, service, port)
	case providerCloudflare:
		return fmt.Sprintf("In the cloudflared ingress rules add: hostname %s, service %s.", host, target)
	case providerPangolin:
		return fmt.Sprintf("In Pangolin, add a resource for %s with the target %s (newt joins the same network).", host+path, target)
	case providerTailscale:
		return fmt.Sprintf("Reach it through your tailnet at %s.", target)
	}
	return fmt.Sprintf("Point %s at %s.", host+path, target)
}

// pathStep is the proxy step for an app served under a path, for the
// providers whose set-up differs: the path is stripped before the request
// reaches the app, as the Traefik labels do. Without a path there is none.
func pathStep(network config.ProfileNetwork, host, path, target string) (string, bool) {
	if path == "" {
		return "", false
	}
	switch network.Provider {
	case providerNPM:
		return fmt.Sprintf("In Nginx Proxy Manager, add a proxy host %s with a custom location %s/ that forwards to %s/.", host, path, target), true
	case providerCaddy:
		return fmt.Sprintf("In your Caddyfile add:\n\n    %s {\n        redir %s %s/\n        handle_path %s/* {\n            reverse_proxy %s\n        }\n    }",
			host, path, path, path, target), true
	case providerCloudflare:
		return fmt.Sprintf("In the cloudflared ingress rules add: hostname %s, path ^%s, service %s. cloudflared keeps the path, so the app must serve under %s.", host, path, target, path), true
	}
	return "", false
}

// storageSection says where each mount's data lives and what to prepare:
// named volumes, the folders to create with who must own each, and the
// host paths that must already be there. Ownership is given per folder and
// never recursively: the user an image runs as when that is fixed, the
// PUID and PGID of an image that takes them, nothing for a database or
// cache that takes its folder over itself, and a plain statement when the
// image does not say.
func (options Options) storageSection(plan *ir.IR, write func(string, ...any)) {
	var named, existing, unresolved []string
	var commands []string
	for index := range plan.Services {
		service := &plan.Services[index]
		for _, volume := range service.Volumes {
			switch options.MountStorage(volume) {
			case ir.MountNamed:
				named = append(named, volume.Name)
			case ir.MountHostPath:
				existing = append(existing, fmt.Sprintf(hostPathLine, volume.Source, mountMode(volume), volume.ContainerPath, service.Name))
			default:
				folder := shellWord(BindSource(options.Profile.Storage, plan.App.Name, volume.Name))
				commands = append(commands, "mkdir -p -- "+folder)
				owner, reason := options.dataOwner(service)
				if owner == "" {
					unresolved = append(unresolved, fmt.Sprintf(unresolvedOwnerLine, folder, service.Name, reason))
					continue
				}
				commands = append(commands, "sudo chown -- "+shellWord(owner)+" "+folder+commentPrefix+lineBreaks.Replace(reason))
			}
		}
	}
	if storage := options.Profile.Storage; len(commands) > 0 && storage.Owner != "" && storage.BasePath != "" {
		// The stack's own folder goes to the person who manages its files;
		// the data folders in it keep the owners given above.
		project := shellWord(strings.NewReplacer(config.LayoutBase, storage.BasePath, config.LayoutProject, plan.App.Name).Replace(storage.SaveDir))
		commands = append([]string{"mkdir -p -- " + project, "sudo chown -- " + shellWord(storage.Owner) + " " + project + commentPrefix + ownerProjectFolder}, commands...)
	}
	if len(named) > 0 {
		write("## Data")
		write("")
		write("These live in named Docker volumes (`docker volume ls | grep %s`); `docker compose down -v` deletes them: %s.", plan.App.Name, strings.Join(slices.Compact(named), ", "))
		write("")
	}
	if len(commands) > 0 {
		write("## Prepare the data folders")
		write("")
		write("Create the bind-mounted folders on the Docker host before the first start. Each is given to the one user that writes to it; nothing is changed below it:")
		write("")
		for _, command := range commands {
			write("    %s", command)
		}
		write("")
	}
	if len(unresolved) > 0 {
		write("Ownership left as it is:")
		write("")
		for _, line := range unresolved {
			write("- %s", line)
		}
		write("")
	}
	if len(existing) > 0 {
		write("## Folders that must already exist")
		write("")
		write("These paths are on the Docker host and are mounted as they are; composewright creates and changes nothing there:")
		write("")
		for _, line := range existing {
			write("- %s", line)
		}
		write("")
	}
}

func mountMode(volume ir.Volume) string {
	if volume.ReadOnly {
		return modeReadOnly
	}
	return modeReadWrite
}

// dataOwner is who must own a service's data folders, and why: the user
// the service is told to run as; else the PUID and PGID it is given; else
// nobody, with what to do about it.
func (options Options) dataOwner(service *ir.Service) (owner, reason string) {
	takesIdentity := func(name string) bool {
		return slices.ContainsFunc(service.Env, func(variable ir.EnvRef) bool { return variable.Key == name })
	}
	defaults := options.Profile.Defaults
	switch {
	case service.User != "":
		return service.User, fmt.Sprintf(ownerFixedUser, service.Name)
	case takesIdentity(variableUserID) && takesIdentity(variableGroupID):
		return fmt.Sprintf("%d:%d", defaults.PUID, defaults.PGID), fmt.Sprintf(ownerIdentity, service.Name)
	case service.Role == ir.RoleDB || service.Role == ir.RoleCache:
		return "", ownerTakenOver
	}
	return "", ownerUnknown
}

// configSection lists the repository's files that travel with the stack.
func configSection(plan *ir.IR, write func(string, ...any)) {
	if len(plan.ConfigFiles) == 0 {
		return
	}
	write("## Config files")
	write("")
	write("These files of the repository travel with compose.yaml, mounted read-only; edit them before the first start:")
	write("")
	for _, file := range plan.ConfigFiles {
		write("- %s, from %s, at %s in %s", file.Path, file.Source, file.ContainerPath, file.Service)
	}
	write("")
	write("An app that writes to its file needs the %s taken off that line of compose.yaml.", readOnlyMount)
	write("")
}

// shellWord is value as one literal word of a shell command on one line:
// as it is when the shell reads nothing into it, else in single quotes with
// each quote in it closed, escaped and reopened.
func shellWord(value string) string {
	value = lineBreaks.Replace(value)
	if plainShellWord.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func needsSection(plan *ir.IR, options Options, write func(string, ...any)) {
	if len(plan.Needs) == 0 {
		return
	}
	write("## Privileges")
	write("")
	for _, need := range plan.Needs {
		state := "requested, not granted"
		granted := options.grants(need)
		if granted {
			state = "granted by you"
		}
		if granted && need.SandboxWithholds() {
			state += "; the test run went without it, so it is untested"
		}
		capability := need.Capability
		if need.Detail != "" {
			capability += " `" + need.Detail + "`"
		}
		write("- %s for %s (%s): %s", capability, need.Service, state, singleLine(need.Reason))
	}
	write("")
}

func notesSection(plan *ir.IR, write func(string, ...any)) {
	var notes []string
	notes = append(notes, plan.PostInstallNotes...)
	for _, service := range plan.Services {
		for _, note := range service.Notes {
			notes = append(notes, service.Name+": "+note)
		}
	}
	if len(notes) == 0 {
		return
	}
	write("## After the first start")
	write("")
	for _, note := range notes {
		write("- %s", singleLine(note))
	}
	write("")
}

// containerWebPort is the first TCP port the app listens on, published or
// not: where another container on its network reaches it.
func containerWebPort(service *ir.Service) (int, bool) {
	for _, port := range service.Ports {
		if port.Protocol == ir.ProtocolTCP {
			return port.Container, true
		}
	}
	return 0, false
}

func publishedHostPort(service *ir.Service) int {
	for _, port := range service.Ports {
		if port.Publish {
			return rules.HostPort(port)
		}
	}
	return 0
}
