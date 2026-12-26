package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/doctor"
	"github.com/aiulian25/composewright/internal/render"
)

// ConventionLookup reads how the stacks already on the Docker host are
// set up, as proposals for the profile.
type ConventionLookup func(ctx context.Context, configuration config.Config, projectsDir string) (doctor.Convention, error)

const (
	pageConvention       = "convention"
	conventionTitle      = "Follow my existing setup"
	conventionTimeout    = 30 * time.Second
	conventionApplyField = "apply"
	conventionValueField = "value."
	actionPreview        = "preview"
	previewProject       = "example-app"
	previewVolume        = "data"
	networkJoiner        = ", "
	noneSet              = "none"
	namedVolumePreview   = "the named volume %s_%s"

	conventionUnread     = "the Docker host could not be asked how its stacks are set up: %w"
	conventionOff        = "this install cannot ask the Docker host how its stacks are set up"
	conventionNothing    = "Tick at least one setting to apply."
	conventionNumber     = "%s must be a whole number."
	conventionApplied    = "/settings?section=profile&" + doneQuery + "=" + doneFollowed
	conventionStateOpen  = "open"
	conventionStateSame  = "same"
	conventionStateYours = "yours"
)

// conventionLabels name the profile settings a convention proposes.
var conventionLabels = map[string]string{
	doctor.KeyStorageStyle: "Storage", doctor.KeyBasePath: "Stack root", doctor.KeyLayout: "Data folder layout", doctor.KeySaveDir: "Save folder",
	doctor.KeyOwner: "Folder owner", doctor.KeyPUID: "PUID", doctor.KeyPGID: "PGID", doctor.KeyTimeZone: "Time zone", doctor.KeyNetworks: "Proxy network",
}

// conventionRow is one proposal on the page beside what the profile holds.
type conventionRow struct {
	Key          string
	Label        string
	Value        string
	Current      string
	Evidence     string
	Confidence   string
	Alternatives []doctor.Alternative
	// State is open for a setting still at its shipped value, same for one
	// that already is as proposed, yours for one a person set otherwise.
	State  string
	Ticked bool
}

// conventionPreview is what a new app would get from the profile with the
// ticked proposals in it.
type conventionPreview struct {
	Project  string
	Data     string
	Save     string
	Owner    string
	Identity string
	TimeZone string
	Networks string
}

type conventionView struct {
	Stacks       int
	Rows         []conventionRow
	Observations []string
	Exceptions   []string
	Preview      conventionPreview
	Problem      string
}

// profileSetting is what the profile holds for a setting a convention
// proposes, as text.
func profileSetting(profile config.Profile, key string) string {
	storage, defaults := profile.Storage, profile.Defaults
	switch key {
	case doctor.KeyStorageStyle:
		return storage.Style
	case doctor.KeyBasePath:
		return storage.BasePath
	case doctor.KeyLayout:
		return storage.Layout
	case doctor.KeySaveDir:
		return storage.SaveDir
	case doctor.KeyOwner:
		return storage.Owner
	case doctor.KeyPUID:
		return strconv.Itoa(defaults.PUID)
	case doctor.KeyPGID:
		return strconv.Itoa(defaults.PGID)
	case doctor.KeyTimeZone:
		return defaults.TZ
	}
	names := make([]string, 0, len(profile.Networks))
	for _, network := range profile.Networks {
		names = append(names, network.Name)
	}
	return strings.Join(names, networkJoiner)
}

// withSetting is profile with one proposed setting put in it: a network is
// added to those the profile has, never put in their place.
func withSetting(profile config.Profile, key, value string, found doctor.FoundNetwork) (config.Profile, error) {
	switch key {
	case doctor.KeyStorageStyle:
		profile.Storage.Style = value
	case doctor.KeyBasePath:
		profile.Storage.BasePath = value
	case doctor.KeyLayout:
		profile.Storage.Layout = value
	case doctor.KeySaveDir:
		profile.Storage.SaveDir = value
	case doctor.KeyOwner:
		profile.Storage.Owner = value
	case doctor.KeyTimeZone:
		profile.Defaults.TZ = value
	case doctor.KeyPUID, doctor.KeyPGID:
		number, err := strconv.Atoi(value)
		if err != nil {
			return profile, badRequest(conventionNumber, conventionLabels[key])
		}
		if key == doctor.KeyPUID {
			profile.Defaults.PUID = number
		} else {
			profile.Defaults.PGID = number
		}
	case doctor.KeyNetworks:
		if _, listed := profile.Network(value); !listed {
			isDefault := len(profile.DefaultNetworks()) == 0
			kind, provider := found.Kind, found.Provider
			if value != found.Network {
				kind, provider = "", ""
			}
			profile.Networks = append(slices.Clone(profile.Networks), config.ProfileNetwork{Name: value, Kind: kind, Provider: provider, Default: isDefault})
		}
	}
	return profile, nil
}

// conventionRows puts each proposal beside the profile's value. A setting
// is ticked only when the profile still holds its shipped value and the
// stacks agree: one a person set, or one the stacks disagree on, is theirs
// to tick. form, when given, is what the page was sent back with.
func conventionRows(convention doctor.Convention, profile config.Profile, form map[string][]string) []conventionRow {
	shipped := config.Default().Profile
	rows := make([]conventionRow, 0, len(convention.Proposals))
	for _, proposal := range convention.Proposals {
		current := profileSetting(profile, proposal.Key)
		row := conventionRow{Key: proposal.Key, Label: conventionLabels[proposal.Key], Value: proposal.Value, Current: current, Evidence: proposal.Evidence,
			Confidence: proposal.Confidence, Alternatives: proposal.Alternatives, State: conventionStateYours}
		switch {
		case current == proposal.Value, proposal.Key == doctor.KeyNetworks && slices.Contains(strings.Split(current, networkJoiner), proposal.Value):
			row.State = conventionStateSame
		case current == profileSetting(shipped, proposal.Key):
			row.State = conventionStateOpen
		}
		row.Ticked = row.State == conventionStateOpen && len(proposal.Alternatives) == 0
		if form != nil {
			row.Ticked = slices.Contains(form[conventionApplyField], proposal.Key)
			if edited := form[conventionValueField+proposal.Key]; len(edited) > 0 {
				row.Value = strings.TrimSpace(edited[0])
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// followed is the profile with the ticked rows in it.
func followed(profile config.Profile, rows []conventionRow, found doctor.FoundNetwork) (config.Profile, []string, error) {
	var keys []string
	for _, row := range rows {
		if !row.Ticked || row.State == conventionStateSame {
			continue
		}
		var err error
		if profile, err = withSetting(profile, row.Key, row.Value, found); err != nil {
			return profile, nil, err
		}
		keys = append(keys, row.Key)
	}
	return profile, keys, nil
}

func previewOf(profile config.Profile) conventionPreview {
	storage, defaults := profile.Storage, profile.Defaults
	preview := conventionPreview{Project: previewProject, Data: fmt.Sprintf(namedVolumePreview, previewProject, previewVolume), Owner: storage.Owner,
		Identity: fmt.Sprintf("%d:%d", defaults.PUID, defaults.PGID), TimeZone: cmp.Or(defaults.TZ, noneSet),
		Networks: cmp.Or(strings.Join(profile.DefaultNetworks(), networkJoiner), noneSet),
		Save:     strings.NewReplacer(config.LayoutBase, storage.BasePath, config.LayoutProject, previewProject).Replace(storage.SaveDir)}
	if storage.Style == config.StorageBind {
		preview.Data = render.BindSource(storage, previewProject, previewVolume)
	}
	return preview
}

// conventionPage looks at the Docker host afresh and shows what its stacks
// propose for the profile. Nothing is changed by looking.
func (server *Server) conventionPage(writer http.ResponseWriter, request *http.Request, current *visit) error {
	convention, err := server.readConvention(request.Context())
	if err != nil {
		return server.renderConvention(writer, request, current, conventionView{Problem: capitalised(err.Error()) + "."}, http.StatusServiceUnavailable)
	}
	rows := conventionRows(convention, server.config().Profile, nil)
	return server.renderConvention(writer, request, current, server.conventionView(convention, rows, ""), http.StatusOK)
}

func (server *Server) readConvention(ctx context.Context) (doctor.Convention, error) {
	lookup := server.options.Convention
	if lookup == nil {
		return doctor.Convention{}, errors.New(conventionOff)
	}
	ctx, cancel := context.WithTimeout(ctx, conventionTimeout)
	defer cancel()
	convention, err := lookup(ctx, server.config(), server.paths().ProjectsDir())
	if err != nil {
		return doctor.Convention{}, fmt.Errorf(conventionUnread, err)
	}
	return convention, nil
}

func (server *Server) conventionView(convention doctor.Convention, rows []conventionRow, problem string) conventionView {
	view := conventionView{Stacks: convention.Stacks, Rows: rows, Observations: convention.Observations, Exceptions: convention.Exceptions, Problem: problem}
	profile, _, err := followed(server.config().Profile, rows, convention.Network)
	if err != nil && problem == "" {
		view.Problem = err.Error()
	}
	view.Preview = previewOf(profile)
	return view
}

func (server *Server) renderConvention(writer http.ResponseWriter, request *http.Request, current *visit, view conventionView, status int) error {
	page := server.page(request, current, conventionTitle)
	page.Data = view
	return server.render(writer, status, pageConvention, page)
}

// followConvention previews the ticked proposals as edited, or writes them
// to the profile. Only ticked settings are written; the others stay as
// they are.
func (server *Server) followConvention(writer http.ResponseWriter, request *http.Request, current *visit) error {
	convention, err := server.readConvention(request.Context())
	if err != nil {
		return server.renderConvention(writer, request, current, conventionView{Problem: capitalised(err.Error()) + "."}, http.StatusServiceUnavailable)
	}
	if err := request.ParseForm(); err != nil {
		return badRequest("%s", err.Error())
	}
	rows := conventionRows(convention, server.config().Profile, request.PostForm)
	refused := func(problem string) error {
		return server.renderConvention(writer, request, current, server.conventionView(convention, rows, problem), http.StatusBadRequest)
	}
	if request.PostFormValue("action") == actionPreview {
		return server.renderConvention(writer, request, current, server.conventionView(convention, rows, ""), http.StatusOK)
	}
	server.settingsMutex.Lock()
	defer server.settingsMutex.Unlock()
	profile, keys, err := followed(server.config().Profile, rows, convention.Network)
	switch {
	case err != nil:
		return refused(err.Error())
	case len(keys) == 0:
		return refused(conventionNothing)
	}
	written := profileValues(profile)
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		values[key] = written[key]
	}
	if err := server.update(request, current, values); err != nil {
		return refused(capitalised(err.Error()) + ".")
	}
	return redirect(writer, request, conventionApplied)
}
