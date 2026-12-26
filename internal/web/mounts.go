package web

import (
	"net/url"
	"path"
	"strings"

	"github.com/aiulian25/composewright/internal/ir"
	"github.com/aiulian25/composewright/internal/pipeline"
)

const (
	// The Review page's fields for one mount, each followed by the mount's
	// key: mountField marks a row the form holds, so an unticked read-only
	// box is told from a row that was never sent.
	mountField        = "mount."
	mountStorageField = "mount_storage."
	mountSourceField  = "mount_source."
	mountReadOnly     = "mount_ro."

	mountFollowLabel = "project's storage"
	mountNamedLabel  = "named volume"
	mountFolderLabel = "folder under the profile's layout"
	mountHostLabel   = "existing path on the Docker host"
)

// mountRow is one mount on the Review page with what is chosen for it.
type mountRow struct {
	Key      string
	Service  string
	Path     string
	Storage  string
	Source   string
	ReadOnly bool
	Storages []option
}

func mountRows(plan *ir.IR) []mountRow {
	var rows []mountRow
	for _, service := range plan.Services {
		for _, volume := range service.Volumes {
			row := mountRow{Key: pipeline.MountKey(service.Name, path.Clean(volume.ContainerPath)), Service: service.Name, Path: volume.ContainerPath,
				Storage: volume.Storage, Source: volume.Source, ReadOnly: volume.ReadOnly}
			for _, storage := range []option{{Value: "", Label: mountFollowLabel}, {Value: ir.MountNamed, Label: mountNamedLabel},
				{Value: ir.MountFolder, Label: mountFolderLabel}, {Value: ir.MountHostPath, Label: mountHostLabel}} {
				storage.Selected = storage.Value == volume.Storage
				row.Storages = append(row.Storages, storage)
			}
			rows = append(rows, row)
		}
	}
	return rows
}

// mountChoices are the mounts the form sets otherwise than the plan has
// them: where each lives, its host path, and its mode.
func mountChoices(form url.Values, plan *ir.IR) map[string]pipeline.MountChoice {
	choices := map[string]pipeline.MountChoice{}
	for _, row := range mountRows(plan) {
		if !form.Has(mountField + row.Key) {
			continue
		}
		storage, readOnly := form.Get(mountStorageField+row.Key), form.Has(mountReadOnly+row.Key)
		source := ""
		if storage == ir.MountHostPath {
			source = strings.TrimSpace(form.Get(mountSourceField + row.Key))
		}
		if storage == row.Storage && source == row.Source && readOnly == row.ReadOnly {
			continue
		}
		mode := pipeline.MountReadWrite
		if readOnly {
			mode = pipeline.MountReadOnly
		}
		choices[row.Key] = pipeline.MountChoice{Storage: storage, Source: source, Mode: mode}
	}
	return choices
}
