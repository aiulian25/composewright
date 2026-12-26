package pipeline

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/aiulian25/composewright/internal/ir"
)

const (
	mountKeySeparator    = ":"
	mountChoiceSeparator = "="
	// MountReadOnly and MountReadWrite are the modes a choice can set; a
	// choice that names neither keeps the mode the mount has.
	MountReadOnly  = "ro"
	MountReadWrite = "rw"
	// MountFollowProject is the storage that takes a choice back: the
	// mount follows the project's storage style again.
	MountFollowProject = "default"

	mountChoiceProblem = "--mount %q must be SERVICE:/CONTAINER/PATH=named, folder, default or /HOST/PATH, with :ro or :rw after it to set the mode"
	unmatchedMountNote = "the storage chosen for %s was not set: the plan has no such mount"
	chosenMountSource  = "chosen mount"
	chosenMountReason  = "you chose the host path %s for %s"
)

// chosenMount marks what a person chose for a mount, kept in
// Options.Mounts.
var chosenMount = ir.Provenance{Source: ir.SourceUser, SourceRef: chosenMountSource, Confidence: ir.ConfidenceHigh}

// ErrUnknownMount means storage was chosen for a mount the plan lacks.
var ErrUnknownMount = errors.New("the plan has no such mount")

// MountChoice is what a person chose for one mount: where its data lives,
// the host path when that is an existing one, and its mode.
type MountChoice struct {
	// Storage is ir.MountNamed, ir.MountFolder or ir.MountHostPath; empty
	// follows the project's storage style.
	Storage string `json:"storage,omitempty"`
	Source  string `json:"source,omitempty"`
	// Mode is MountReadOnly or MountReadWrite; empty keeps the mount's.
	Mode string `json:"mode,omitempty"`
}

// MountKey names a mount in Options.Mounts: its service and the path
// inside the container, as app:/config.
func MountKey(service, containerPath string) string {
	return service + mountKeySeparator + containerPath
}

// ParseMountChoice reads SERVICE:/PATH=STORAGE[:ro|:rw] into the key
// Options.Mounts uses and the choice. STORAGE is named, folder, default,
// or an absolute path that exists on the Docker host.
func ParseMountChoice(text string) (string, MountChoice, error) {
	key, chosen, found := strings.Cut(text, mountChoiceSeparator)
	service, containerPath, keyed := strings.Cut(key, mountKeySeparator)
	choice := MountChoice{Storage: chosen}
	for _, mode := range []string{MountReadOnly, MountReadWrite} {
		if storage, set := strings.CutSuffix(chosen, mountKeySeparator+mode); set {
			choice.Storage, choice.Mode = storage, mode
		}
	}
	switch {
	case choice.Storage == MountFollowProject:
		choice.Storage = ""
	case path.IsAbs(choice.Storage):
		choice.Storage, choice.Source = ir.MountHostPath, path.Clean(choice.Storage)
	}
	known := choice.Storage == "" || slices.Contains(ir.MountStorages, choice.Storage)
	if !found || !keyed || service == "" || !path.IsAbs(containerPath) || !known || (choice.Storage == ir.MountHostPath) != (choice.Source != "") {
		return "", MountChoice{}, fmt.Errorf(mountChoiceProblem, text)
	}
	return MountKey(service, path.Clean(containerPath)), choice, nil
}

// chosenMounts are the kept choices with the new ones over them.
func chosenMounts(kept, chosen map[string]MountChoice) map[string]MountChoice {
	if len(chosen) == 0 {
		return kept
	}
	mounts := map[string]MountChoice{}
	maps.Copy(mounts, kept)
	maps.Copy(mounts, chosen)
	return mounts
}

// setMounts gives each mount what was chosen for it and returns the
// choices that match no mount of the plan. A host path chosen for a mount
// becomes a bind_mount request for exactly that path, in place of the
// requests earlier choices made: nothing is mounted from the host until a
// person grants it.
func setMounts(plan *ir.IR, mounts map[string]MountChoice) []string {
	matched := map[string]bool{}
	plan.Needs = slices.DeleteFunc(plan.Needs, func(need ir.Need) bool { return need.Provenance.SourceRef == chosenMountSource })
	for serviceIndex := range plan.Services {
		service := &plan.Services[serviceIndex]
		for volumeIndex := range service.Volumes {
			volume := &service.Volumes[volumeIndex]
			key := MountKey(service.Name, path.Clean(volume.ContainerPath))
			choice, chosen := mounts[key]
			if !chosen {
				continue
			}
			matched[key] = true
			volume.Storage, volume.Source = choice.Storage, choice.Source
			if choice.Mode != "" {
				volume.ReadOnly = choice.Mode == MountReadOnly
			}
			if volume.Storage != ir.MountHostPath {
				continue
			}
			need := volume.HostPathNeed(service.Name)
			need.Reason, need.Provenance = fmt.Sprintf(chosenMountReason, volume.Source, volume.ContainerPath), chosenMount
			if !slices.ContainsFunc(plan.Needs, func(existing ir.Need) bool { return existing.Grant() == need.Grant() }) {
				plan.Needs = append(plan.Needs, need)
			}
		}
	}
	var unmatched []string
	for key := range mounts {
		if !matched[key] {
			unmatched = append(unmatched, key)
		}
	}
	slices.Sort(unmatched)
	return unmatched
}
