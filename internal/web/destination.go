package web

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/doctor"
	"github.com/aiulian25/composewright/internal/export"
	"github.com/aiulian25/composewright/internal/pipeline"
)

// HostCheckLookup asks the Docker host about a stack before it is saved:
// the external networks it joins and a running stack of its name.
type HostCheckLookup func(ctx context.Context, configuration config.Config, projectsDir string, networks []string, project string) (doctor.HostCheck, error)

const (
	hostCheckParameter = "check"
	hostCheckTimeout   = 10 * time.Second

	checkFolderOK       = "The folder can be written to."
	checkNothingThere   = "Nothing of this stack is in the folder yet."
	checkExisting       = "%d of these files are already there; Save asks before it replaces them, and a running stack keeps its old files until you restart it."
	checkNetworksOK     = "Every external network the stack joins exists on the Docker host."
	checkNetworkMissing = "The Docker host has no network %s; create it, or the stack will not start."
	checkNoStack        = "No stack called %s is running on the Docker host."
	checkStackRunning   = "A stack called %s is already running (%d containers). Saving does not stop, restart or change it."
	checkHostPaths      = "%d paths are mounted from the Docker host as they are; composewright cannot see whether they exist there."
	checkHostUnasked    = "The Docker host was not asked about networks or a running stack."
	checkHostFailed     = "The Docker host could not be asked: %s"
	checkHostOff        = "this install cannot ask the Docker host"
)

// outcomeCheck is one thing looked at before a save, with how it turned
// out.
type outcomeCheck struct {
	Tone string
	Text string
}

// outcomeFile is a file a save writes, by its full path.
type outcomeFile struct {
	Path   string
	Exists bool
}

// outcomeView is what saving and starting the project gives, shown before
// anything is written.
type outcomeView struct {
	Files            []outcomeFile
	Mounts           []string
	Ports            []string
	Networks         []string
	ExternalNetworks []string
	URL              string
	Checks           []outcomeCheck
	// HostAsked says the Docker host was asked on this page.
	HostAsked bool
}

// defaultLocation is where a project that was never saved is saved to: the
// profile's save folder when the profile says where that is, else the
// data folder.
func (server *Server) defaultLocation() string {
	if server.config().Profile.Storage.BasePath != "" {
		return locationProfile
	}
	return locationData
}

// outcome previews a save to target: every file by its path, what the
// stack mounts, joins and publishes, and the checks that need no Docker.
// askHost adds what the Docker host says.
func (server *Server) outcome(ctx context.Context, stored *pipeline.Stored, target string, askHost bool) (outcomeView, error) {
	bundle, err := stored.Bundle()
	if err != nil {
		return outcomeView{}, err
	}
	profile := server.config().Profile
	preview, err := export.Look(target, profile, bundle)
	if err != nil {
		return outcomeView{}, err
	}
	started, err := stored.Outcome(ctx, profile)
	if err != nil {
		return outcomeView{}, err
	}
	view := outcomeView{Mounts: started.Mounts, Ports: started.Ports, Networks: started.Networks, ExternalNetworks: started.ExternalNetworks,
		URL: started.URL, HostAsked: askHost}
	existing := map[string]bool{}
	for _, name := range preview.Existing {
		existing[name] = true
	}
	for _, name := range preview.Files {
		view.Files = append(view.Files, outcomeFile{Path: filepath.Join(preview.Directory, filepath.FromSlash(name)), Exists: existing[name]})
	}
	view.Checks = append(view.Checks, folderCheck(preview), collisionCheck(preview))
	if len(started.HostPaths) > 0 {
		view.Checks = append(view.Checks, outcomeCheck{Tone: toneInfo, Text: fmt.Sprintf(checkHostPaths, len(started.HostPaths))})
	}
	view.Checks = append(view.Checks, server.hostChecks(ctx, started, stored.Project.Name, askHost)...)
	return view, nil
}

func folderCheck(preview export.Preview) outcomeCheck {
	if preview.Problem != nil {
		return outcomeCheck{Tone: toneDanger, Text: capitalised(preview.Problem.Error()) + "."}
	}
	return outcomeCheck{Tone: toneOk, Text: checkFolderOK}
}

func collisionCheck(preview export.Preview) outcomeCheck {
	if len(preview.Existing) == 0 {
		return outcomeCheck{Tone: toneOk, Text: checkNothingThere}
	}
	return outcomeCheck{Tone: toneWarn, Text: fmt.Sprintf(checkExisting, len(preview.Existing))}
}

// hostChecks are what the Docker host says about the stack's external
// networks and a running stack of its name; unasked, they say so.
func (server *Server) hostChecks(ctx context.Context, started pipeline.Outcome, project string, askHost bool) []outcomeCheck {
	if !askHost {
		return []outcomeCheck{{Tone: toneInfo, Text: checkHostUnasked}}
	}
	lookup := server.options.HostCheck
	if lookup == nil {
		return []outcomeCheck{{Tone: toneWarn, Text: fmt.Sprintf(checkHostFailed, checkHostOff)}}
	}
	ctx, cancel := context.WithTimeout(ctx, hostCheckTimeout)
	defer cancel()
	found, err := lookup(ctx, server.config(), server.paths().ProjectsDir(), started.ExternalNetworks, project)
	if err != nil {
		return []outcomeCheck{{Tone: toneWarn, Text: fmt.Sprintf(checkHostFailed, err)}}
	}
	var checks []outcomeCheck
	for _, network := range found.MissingNetworks {
		checks = append(checks, outcomeCheck{Tone: toneDanger, Text: fmt.Sprintf(checkNetworkMissing, network)})
	}
	if len(found.MissingNetworks) == 0 && len(started.ExternalNetworks) > 0 {
		checks = append(checks, outcomeCheck{Tone: toneOk, Text: checkNetworksOK})
	}
	if len(found.Running) > 0 {
		return append(checks, outcomeCheck{Tone: toneWarn, Text: fmt.Sprintf(checkStackRunning, project, len(found.Running))})
	}
	return append(checks, outcomeCheck{Tone: toneOk, Text: fmt.Sprintf(checkNoStack, project)})
}
