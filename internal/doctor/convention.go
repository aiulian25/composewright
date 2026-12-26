package doctor

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/sandbox"
)

// The profile settings a convention proposes, as config.UpdateFile names
// them.
const (
	KeyStorageStyle = "profile.storage.style"
	KeyBasePath     = "profile.storage.base_path"
	KeyLayout       = "profile.storage.layout"
	KeySaveDir      = "profile.storage.save_dir"
	KeyOwner        = "profile.storage.owner"
	KeyPUID         = "profile.defaults.puid"
	KeyPGID         = "profile.defaults.pgid"
	KeyTimeZone     = "profile.defaults.tz"
	KeyNetworks     = "profile.networks"
)

const (
	ConfidenceHigh   = "high"
	ConfidenceMedium = "medium"
	ConfidenceLow    = "low"
	// mostShare and halfShare are the shares of the stacks that must agree
	// for a proposal to be trusted that much.
	mostShare = 0.8
	halfShare = 0.5

	ownerSeparator  = ":"
	projectSaveDir  = config.LayoutBase + "/" + config.LayoutProject
	flatLayout      = projectSaveDir + "/" + config.LayoutVolume
	everyInterface  = "0.0.0.0"
	everyInterface6 = "::"

	styleBindEvidence    = "%d of %d stacks keep their data in folders on the host; %d use named volumes only"
	styleVolumeEvidence  = "%d of %d stacks use named volumes only; %d keep data in folders on the host"
	rootEvidence         = "%d of %d Compose stacks were started from a folder directly under it"
	saveDirEvidence      = "%d of %d of those folders are named after their project"
	layoutEvidence       = "%d of %d stacks with data folders mount them this way"
	identityEvidence     = "%d of %d containers that set PUID and PGID use %s"
	userEvidence         = "%d of %d containers told which user to run as use %s; none sets PUID and PGID"
	zoneEvidence         = "%d of %d containers that set TZ use it"
	networkEvidence      = "%s reaches %d of your apps on it"
	exposureObservation  = "%d of %d stacks publish a port on every interface, %d on this machine only, %d publish none"
	outsideRootException = "%s was started from %s, outside %s"
	identityException    = "%s runs as %s"
	sharedObservation    = "%s is mounted by %d stacks (%s)"
)

// systemMounts are host paths a container mounts to reach the host, not to
// keep data: they say nothing about where data lives.
var systemMounts = []string{"/var/run", "/run", "/etc", "/proc", "/sys", "/dev", "/lib", "/usr", "/tmp", "/var/lib/docker"}

// Alternative is another value some stacks use, with how many.
type Alternative struct {
	Value  string
	Stacks int
}

// Proposal is one profile setting as the running stacks have it, with what
// it was read from and how far they agree.
type Proposal struct {
	Key        string
	Value      string
	Evidence   string
	Confidence string
	// Alternatives are the other values in use, most common first: when
	// there are any, the stacks disagree and the choice is the person's.
	Alternatives []Alternative
}

// Convention is how the stacks already on the Docker host are set up, as
// proposals for the profile a new app follows.
type Convention struct {
	// Stacks is how many were looked at.
	Stacks    int
	Proposals []Proposal
	// Network is the proxy or tunnel network the networks proposal names,
	// with its kind and provider.
	Network FoundNetwork
	// Observations say what was seen that no profile setting holds: how
	// ports are published, and folders several stacks share.
	Observations []string
	// Exceptions are the stacks and containers that do otherwise than the
	// proposals.
	Exceptions []string
}

// Proposal is the convention's proposal for a profile setting.
func (convention Convention) Proposal(key string) (Proposal, bool) {
	index := slices.IndexFunc(convention.Proposals, func(proposal Proposal) bool { return proposal.Key == key })
	if index < 0 {
		return Proposal{}, false
	}
	return convention.Proposals[index], true
}

// stack is the containers of one Compose project, or one container started
// by itself.
type stack struct {
	name       string
	directory  string
	containers []sandbox.StackContainer
}

// HostConvention reads the convention off the running containers. Of each
// only what sandbox.Stacks reads is looked at, and the proxy network as
// HostHabits finds it.
func HostConvention(ctx context.Context, docker *sandbox.Sandbox) (Convention, error) {
	containers, err := docker.Stacks(ctx)
	if err != nil {
		return Convention{}, err
	}
	habits, err := HostHabits(ctx, docker)
	if err != nil {
		return Convention{}, err
	}
	return conventionOf(containers, habits), nil
}

// LookupConvention reads the convention of the Docker host the
// configuration names.
func LookupConvention(ctx context.Context, configuration config.Config, projectsDir string) (Convention, error) {
	docker, err := sandbox.FromConfig(configuration, projectsDir)
	if err != nil {
		return Convention{}, err
	}
	return HostConvention(ctx, docker)
}

func conventionOf(containers []sandbox.StackContainer, habits Habits) Convention {
	stacks := stacksOf(containers)
	convention := Convention{Stacks: len(stacks)}
	convention.proposeStorage(stacks, convention.proposeRoot(stacks))
	convention.proposeIdentity(containers)
	convention.proposeTimeZone(containers)
	if habits.Network.Network != "" {
		convention.Network = habits.Network
		convention.Proposals = append(convention.Proposals, Proposal{Key: KeyNetworks, Value: habits.Network.Network, Confidence: ConfidenceHigh,
			Evidence: fmt.Sprintf(networkEvidence, habits.Network.Proxy, habits.NetworkApps)})
	}
	convention.observeExposure(stacks)
	return convention
}

func stacksOf(containers []sandbox.StackContainer) []stack {
	var stacks []stack
	for _, container := range containers {
		name := cmp.Or(container.Project, container.Name)
		index := slices.IndexFunc(stacks, func(existing stack) bool { return existing.name == name })
		if index < 0 {
			stacks = append(stacks, stack{name: name, directory: container.Directory})
			index = len(stacks) - 1
		}
		stacks[index].containers = append(stacks[index].containers, container)
	}
	slices.SortFunc(stacks, func(first, second stack) int { return strings.Compare(first.name, second.name) })
	return stacks
}

// tally counts votes for values and ranks them: most votes first, then by
// name, so the same stacks always give the same proposal.
type tally map[string]int

func (votes tally) ranked() []Alternative {
	ranked := make([]Alternative, 0, len(votes))
	for value, count := range votes {
		ranked = append(ranked, Alternative{Value: value, Stacks: count})
	}
	slices.SortFunc(ranked, func(first, second Alternative) int {
		return cmp.Or(cmp.Compare(second.Stacks, first.Stacks), strings.Compare(first.Value, second.Value))
	})
	return ranked
}

func (votes tally) total() int {
	total := 0
	for _, count := range votes {
		total += count
	}
	return total
}

// confidence is how far voters agree on the winner: one voter alone is a
// choice, not a convention.
func confidence(winner, voters int) string {
	share := float64(winner) / float64(max(voters, 1))
	switch {
	case winner >= fewestToCount && share >= mostShare:
		return ConfidenceHigh
	case winner >= fewestToCount && share >= halfShare:
		return ConfidenceMedium
	}
	return ConfidenceLow
}

// propose adds the most voted value as a proposal, the rest as its
// alternatives, and returns the winner's votes.
func (convention *Convention) propose(key string, votes tally, evidence func(winner Alternative, voters int) string) (Alternative, bool) {
	ranked := votes.ranked()
	if len(ranked) == 0 {
		return Alternative{}, false
	}
	winner, voters := ranked[0], votes.total()
	convention.Proposals = append(convention.Proposals, Proposal{Key: key, Value: winner.Value, Evidence: evidence(winner, voters),
		Confidence: confidence(winner.Stacks, voters), Alternatives: ranked[1:]})
	return winner, true
}

// proposeRoot proposes the folder most Compose stacks live directly under,
// and how a stack's own folder is named, and returns that folder.
func (convention *Convention) proposeRoot(stacks []stack) string {
	parents := tally{}
	for _, each := range stacks {
		if path.IsAbs(each.directory) && path.Dir(each.directory) != "/" {
			parents[path.Dir(each.directory)]++
		}
	}
	winner, found := convention.propose(KeyBasePath, parents, func(winner Alternative, voters int) string {
		return fmt.Sprintf(rootEvidence, winner.Stacks, voters)
	})
	if !found {
		return ""
	}
	rooted, named := 0, 0
	for _, each := range stacks {
		switch {
		case each.directory == "":
		case path.Dir(each.directory) != winner.Value:
			convention.Exceptions = append(convention.Exceptions, fmt.Sprintf(outsideRootException, each.name, each.directory, winner.Value))
		case folderNamesProject(each):
			rooted, named = rooted+1, named+1
		default:
			rooted++
		}
	}
	convention.Proposals = append(convention.Proposals, Proposal{Key: KeySaveDir, Value: projectSaveDir, Confidence: confidence(named, rooted),
		Evidence: fmt.Sprintf(saveDirEvidence, named, rooted)})
	return winner.Value
}

// folderNamesProject reports whether a stack's folder is called as its
// project, as Compose names a project unless told otherwise.
func folderNamesProject(each stack) bool {
	plain := strings.NewReplacer("-", "", "_", "", ".", "", " ", "")
	return plain.Replace(strings.ToLower(path.Base(each.directory))) == plain.Replace(strings.ToLower(each.name))
}

// proposeStorage proposes folders or named volumes, and for folders how a
// volume's path is made of the root, the project and the volume.
func (convention *Convention) proposeStorage(stacks []stack, root string) {
	withFolders, namedOnly := 0, 0
	layouts := tally{}
	shared := map[string][]string{}
	for _, each := range stacks {
		patterns, others := dataLayouts(each, root)
		for _, source := range others {
			shared[source] = append(shared[source], each.name)
		}
		for _, pattern := range patterns {
			layouts[pattern]++
		}
		volumes := 0
		for _, container := range each.containers {
			volumes += container.NamedVolumes
		}
		switch {
		case len(patterns) > 0:
			withFolders++
		case volumes > 0:
			namedOnly++
		}
	}
	if withFolders+namedOnly > 0 {
		style, evidence, winner := config.StorageBind, styleBindEvidence, withFolders
		if namedOnly > withFolders {
			style, evidence, winner = config.StorageVolumes, styleVolumeEvidence, namedOnly
		}
		convention.Proposals = append(convention.Proposals, Proposal{Key: KeyStorageStyle, Value: style, Confidence: confidence(winner, withFolders+namedOnly),
			Evidence: fmt.Sprintf(evidence, winner, withFolders+namedOnly, withFolders+namedOnly-winner)})
	}
	convention.propose(KeyLayout, layouts, func(winner Alternative, _ int) string {
		return fmt.Sprintf(layoutEvidence, winner.Stacks, withFolders)
	})
	for _, source := range slices.Sorted(maps.Keys(shared)) {
		if users := shared[source]; len(users) >= fewestToCount {
			convention.Observations = append(convention.Observations, fmt.Sprintf(sharedObservation, source, len(users), strings.Join(users, ", ")))
		}
	}
}

// dataLayouts are the ways a stack's data folders are placed, each once:
// under the stack's own folder, or under another root in a folder named
// after the stack. others are the host folders that are neither: media and
// other folders stacks share.
func dataLayouts(each stack, root string) (patterns, others []string) {
	for _, container := range each.containers {
		for _, bind := range container.Binds {
			source := path.Clean(bind.Source)
			if isSystemMount(source) || source == each.directory {
				continue
			}
			pattern, placed := layoutOf(source, each, root)
			switch {
			case placed && !slices.Contains(patterns, pattern):
				patterns = append(patterns, pattern)
			case !placed && !slices.Contains(others, source):
				others = append(others, source)
			}
		}
	}
	return patterns, others
}

func isSystemMount(source string) bool {
	return slices.ContainsFunc(systemMounts, func(system string) bool { return source == system || strings.HasPrefix(source, system+"/") })
}

// layoutOf writes where a data folder sits as a layout: the stack's folder
// under the root becomes {base}/{project}, a folder named after the stack
// elsewhere {project} under that literal root, and the last part {volume}.
func layoutOf(source string, each stack, root string) (string, bool) {
	inside, isInside := strings.CutPrefix(source, each.directory+"/")
	underRoot := each.directory != "" && path.Dir(each.directory) == root
	if isInside && underRoot {
		return projectSaveDir + middle(inside) + "/" + config.LayoutVolume, true
	}
	for _, folder := range []string{path.Base(each.directory), each.name} {
		before, after, found := strings.Cut(source, "/"+folder+"/")
		if folder != "" && folder != "." && found && before != "" {
			return before + "/" + config.LayoutProject + middle(after) + "/" + config.LayoutVolume, true
		}
	}
	return "", false
}

// middle is the fixed folder between a project's folder and a volume's,
// such as /data in <project>/data/<volume>; empty when a volume sits
// directly in the project's folder.
func middle(relative string) string {
	directory := path.Dir(relative)
	if directory == "." {
		return ""
	}
	return "/" + directory
}

// proposeIdentity proposes the user and group new apps run as and own
// their folders as: what most containers set as PUID and PGID, else what
// most are told to run as.
func (convention *Convention) proposeIdentity(containers []sandbox.StackContainer) {
	pairs, users := tally{}, tally{}
	byPair := map[string][]string{}
	for _, container := range containers {
		if container.PUID != "" && container.PGID != "" {
			pair := container.PUID + ownerSeparator + container.PGID
			pairs[pair]++
			byPair[pair] = append(byPair[pair], container.Name)
		}
		if uid, gid, both := strings.Cut(container.User, ownerSeparator); both && isNumber(uid) && isNumber(gid) {
			users[container.User]++
		}
	}
	if len(pairs) == 0 {
		convention.propose(KeyOwner, users, func(winner Alternative, voters int) string {
			return fmt.Sprintf(userEvidence, winner.Stacks, voters, winner.Value)
		})
		return
	}
	ranked := pairs.ranked()
	winner, voters := ranked[0], pairs.total()
	evidence := fmt.Sprintf(identityEvidence, winner.Stacks, voters, winner.Value)
	for _, key := range []string{KeyOwner, KeyPUID, KeyPGID} {
		proposal := Proposal{Key: key, Value: identitySetting(key, winner.Value), Evidence: evidence, Confidence: confidence(winner.Stacks, voters)}
		for _, other := range ranked[1:] {
			proposal.Alternatives = append(proposal.Alternatives, Alternative{Value: identitySetting(key, other.Value), Stacks: other.Stacks})
		}
		convention.Proposals = append(convention.Proposals, proposal)
	}
	for _, other := range ranked[1:] {
		for _, name := range byPair[other.Value] {
			convention.Exceptions = append(convention.Exceptions, fmt.Sprintf(identityException, name, other.Value))
		}
	}
}

// identitySetting is the part of a uid:gid pair a profile setting holds.
func identitySetting(key, pair string) string {
	uid, gid, _ := strings.Cut(pair, ownerSeparator)
	switch key {
	case KeyPUID:
		return uid
	case KeyPGID:
		return gid
	}
	return pair
}

// proposalOrder lists the proposals as the profile page lists its
// settings.
func proposalOrder(key string) int {
	return slices.Index([]string{KeyStorageStyle, KeyBasePath, KeyLayout, KeySaveDir, KeyOwner, KeyPUID, KeyPGID, KeyTimeZone, KeyNetworks}, key)
}

func isNumber(text string) bool {
	return text != "" && strings.Trim(text, "0123456789") == ""
}

func (convention *Convention) proposeTimeZone(containers []sandbox.StackContainer) {
	zones := tally{}
	for _, container := range containers {
		if container.TimeZone != "" {
			zones[container.TimeZone]++
		}
	}
	convention.propose(KeyTimeZone, zones, func(winner Alternative, voters int) string {
		return fmt.Sprintf(zoneEvidence, winner.Stacks, voters)
	})
}

// observeExposure says how the stacks publish their ports: no profile
// setting holds it, as each project chooses.
func (convention *Convention) observeExposure(stacks []stack) {
	everywhere, local, none := 0, 0, 0
	for _, each := range stacks {
		var addresses []string
		for _, container := range each.containers {
			addresses = append(addresses, container.Addresses...)
		}
		switch {
		case len(addresses) == 0:
			none++
		case slices.Contains(addresses, everyInterface) || slices.Contains(addresses, everyInterface6) || slices.Contains(addresses, ""):
			everywhere++
		default:
			local++
		}
	}
	if len(stacks) > 0 {
		convention.Observations = append(convention.Observations, fmt.Sprintf(exposureObservation, everywhere, len(stacks), local, none))
	}
	slices.SortStableFunc(convention.Proposals, func(first, second Proposal) int { return proposalOrder(first.Key) - proposalOrder(second.Key) })
}
