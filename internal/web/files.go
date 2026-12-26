package web

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/export"
	"github.com/aiulian25/composewright/internal/ir"
	"github.com/aiulian25/composewright/internal/pipeline"
	"github.com/aiulian25/composewright/internal/sandbox"
	"github.com/aiulian25/composewright/internal/store"
)

const (
	fileCompose = "compose"
	fileEnv     = "env"
	fileDeploy  = "deploy"

	locationProfile = "profile"
	locationData    = "data"
	locationArcane  = "arcane"
	locationCustom  = "custom"
	exportsDir      = "exports"
	arcanePrefix    = "arcane:"
	zipFileMode     = 0o600
	zipFolderMode   = 0o700
	// folderFiles and arcaneFiles are how many files a save writes besides
	// the secret files: compose.yaml, .env and DEPLOY.md, or compose.yaml
	// and .env.example for Arcane.
	folderFiles = 3
	arcaneFiles = 2
	// The words the Deploy card names the files a save writes with.
	secretFileSingular = "secret file"
	secretFilePlural   = "secret files"
	configFileSingular = "config file"
	configFilePlural   = "config files"
	listSeparator      = ", "
	lastSeparator      = " and "
	withoutSecrets     = ", without secrets"
	plainText          = "text/plain; charset=utf-8"
	zipType            = "application/zip"
	webMask            = "<hidden: Reveal secrets shows it>"
	// retestField asks a side-by-side save to start a test run as well.
	retestField = "retest"
	// The Save form's fields, also read from the address once the folder
	// chooser picked a folder; changeParameter opens the chooser.
	fieldFile       = "file"
	fieldFolder     = "folder"
	fieldLocation   = "location"
	fieldCustom     = "custom"
	fieldOverwrite  = "overwrite"
	changeParameter = "change"
	// A sandbox pass is named as one, so it is not read as a deployment.
	sandboxPassed   = "Sandbox test passed"
	sandboxPassedOn = "Sandbox test passed on attempt %d, %s"
)

type filesView struct {
	Project    store.Project
	Generation store.Generation
	Passed     bool
	// Failed is a project whose last test failed; the page links to why.
	Failed    bool
	Tone      string
	Headline  string
	Summary   string
	Tab       string
	Revealed  bool
	Masked    bool
	Folder    string
	Location  string
	Locations []option
	Custom    string
	Target    string
	// TargetPath is the folder Save writes to as a person reads it; Arcane
	// gets compose.yaml and a .env.example without secrets. Choosing shows
	// the folder chooser, Replace asks before replacing files from an
	// earlier save, and Saved names the folder just written.
	TargetPath string
	// DeployCommand starts the stack saved in TargetPath, its folder quoted.
	DeployCommand  string
	Arcane         bool
	Choosing       bool
	Replace        bool
	Saved          string
	TestNotStarted bool
	// Outcome is what saving to Target and starting the stack gives.
	Outcome outcomeView
	// SecretFiles are the secrets passed as files a folder save writes;
	// Saving counts every file a save writes, bundled config files too.
	SecretFiles []string
	Saving      int
	// Carried names the files a save writes, for the Deploy card.
	Carried      string
	ComposeLines []badgedLine
	EnvLines     []badgedLine
	DeployLines  []badgedLine
	ComposeText  string
	Versions     []versionRow
	// History pages through the versions, a page at a time.
	History pager
	// The side-by-side editor: the .env as shown, each compose.yaml line's
	// provenance badge, the number the next version gets, and whether the
	// latest version is an edit not tested yet.
	EnvText           string
	ComposeProvenance string
	NextVersion       int
	EditedUntested    bool
}

// provenanceMark is a compose.yaml line's badge in the side-by-side editor.
type provenanceMark struct {
	Badge string `json:"badge"`
	Tone  string `json:"tone"`
}

// versionRow is one version of a project, newest first.
type versionRow struct {
	ID      string
	Number  int
	Result  string
	Tone    string
	Change  string
	Engine  string
	When    time.Time
	Current bool
	// Tested versions link to their run; Detail is why a failed one failed.
	Tested bool
	Detail string
}

type filesState struct {
	testNotStarted bool
	revealed       bool
	tab            string
	notice         string
	problem        string
	status         int
	folder         string
	location       string
	custom         string
	choosing       bool
	replace        bool
	saved          string
	// askHost asks the Docker host about networks and a running stack.
	askHost bool
	// history is the page of the version history shown, from 1.
	history int
}

// filesPage shows the Result page; the folder chooser's choice arrives in
// the address, and one that names no usable folder reopens the chooser.
func (server *Server) filesPage(writer http.ResponseWriter, request *http.Request, current *visit) error {
	stored, err := pipeline.Load(request.Context(), server.workspace(), request.PathValue("name"))
	if err != nil {
		return err
	}
	query := request.URL.Query()
	state := filesState{tab: query.Get(fieldFile), choosing: query.Has(changeParameter), folder: strings.TrimSpace(query.Get(fieldFolder)),
		location: query.Get(fieldLocation), custom: strings.TrimSpace(query.Get(fieldCustom)), askHost: query.Has(hostCheckParameter), history: historyPage(request)}
	// A project goes where it was saved before unless the address names
	// another place: a destination changes only when a person changes it.
	if remembered, found := pipeline.SavedDestination(request.Context(), server.workspace().Store, stored.Project); found && state.location == "" && state.folder == "" {
		state.location, state.custom, state.folder = remembered.Location, remembered.Custom, remembered.Folder
	}
	if state.folder == "" {
		state.folder = stored.Project.Name
	}
	if state.location == "" {
		state.location = server.defaultLocation()
	}
	if _, err := server.target(state.folder, state.location, state.custom); err != nil {
		state.problem, state.status, state.choosing = capitalised(err.Error())+".", http.StatusBadRequest, true
	}
	if query.Get("saved") == stored.Generation.ID && query.Get("validation") == "not-started" && stored.Generation.ValidationJSON == "" {
		state.testNotStarted = true
		state.notice = fmt.Sprintf("Saved as v%d; the test could not start. Retry the test when a slot is free, or review the policy findings.", stored.Generation.Number)
	}
	return server.renderFiles(writer, request, current, stored, state)
}

func (server *Server) renderFiles(writer http.ResponseWriter, request *http.Request, current *visit, stored *pipeline.Stored, state filesState) error {
	view, err := server.filesView(request.Context(), stored, state)
	if err != nil {
		return err
	}
	page := server.page(request, current, stored.Project.Name+" files").flow(stepDone).of(stored.Project.Name)
	page.CLI = "composewright export " + stored.Project.Name + " --to " + view.Target
	page.Notice, page.Error, page.Data = state.notice, state.problem, view
	status := state.status
	if status == 0 {
		status = http.StatusOK
	}
	return server.render(writer, status, "files", page)
}

func (server *Server) filesView(ctx context.Context, stored *pipeline.Stored, state filesState) (filesView, error) {
	tab := state.tab
	if tab != fileEnv && tab != fileDeploy {
		tab = fileCompose
	}
	project := stored.Project
	view := filesView{Project: project, Generation: stored.Generation, TestNotStarted: state.testNotStarted, Tab: tab, Revealed: state.revealed, Folder: state.folder,
		Location: state.location, Custom: state.custom, Passed: project.Status == store.StatusPassed, ComposeText: stored.Generation.ComposeYAML,
		Failed: project.Status == store.StatusFailed || project.Status == store.StatusNeedsHuman, Choosing: state.choosing,
		Replace: state.replace, Saved: state.saved}
	if view.Folder == "" {
		view.Folder = project.Name
	}
	if view.Location == "" {
		view.Location = server.defaultLocation()
	}
	view.Tone, view.Headline, view.Summary = filesBanner(stored)
	env, err := fileText(stored, fileEnv, state.revealed)
	if err != nil {
		return view, err
	}
	view.Masked = !state.revealed && strings.Contains(env, webMask)
	view.ComposeLines = server.composeView(stored)
	view.EnvLines, view.DeployLines = plainLines(env, languageEnv), plainLines(stored.Generation.DeployMD, languageMarkdown)
	view.Locations = server.locationOptions(view.Location)
	if target, err := server.target(view.Folder, view.Location, view.Custom); err == nil {
		view.Target = target
		view.TargetPath, view.Arcane = shownTarget(target, view.Folder)
		view.DeployCommand = export.DeployCommand(view.TargetPath)
		if view.Outcome, err = server.outcome(ctx, stored, target, state.askHost); err != nil {
			return view, err
		}
	}
	view.SecretFiles = slices.Sorted(maps.Keys(stored.Plan.SecretFiles(nil)))
	view.Saving = folderFiles + len(view.SecretFiles) + len(stored.Generation.Files)
	view.Carried = carried(len(view.SecretFiles), len(stored.Generation.Files), view.Arcane)
	if view.Arcane {
		view.Saving = arcaneFiles + len(stored.Generation.Files)
	}
	summaries, total, err := server.workspace().Store.GenerationSummaries(ctx, project.ID, store.HistoryPage, historyOffset(state.history))
	if err != nil {
		return view, err
	}
	view.Versions = versionRows(summaries, stored.Generation.ID)
	view.History = historyPager(projectURL(project.Name, pageFiles), state.history, total)
	view.EnvText, view.NextVersion = env, stored.Generation.Number+1
	_, tested := pipeline.StoredVerdict(stored.Generation)
	view.EditedUntested = stored.Options.Edited && !tested
	marks := make([]provenanceMark, 0, len(view.ComposeLines))
	for _, line := range view.ComposeLines {
		marks = append(marks, provenanceMark{Badge: line.Badge, Tone: line.Tone})
	}
	encoded, err := json.Marshal(marks)
	view.ComposeProvenance = string(encoded)
	return view, err
}

// testedRun is the newest version that ran in the sandbox, or the one a
// link names, read alone. The plan may have changed since it ran.
func (server *Server) testedRun(ctx context.Context, projectID, wanted string) (store.Generation, sandbox.Verdict, bool, error) {
	generation, found, err := server.workspace().Store.TestedGeneration(ctx, projectID, wanted)
	if err != nil || !found {
		return store.Generation{}, sandbox.Verdict{}, false, err
	}
	verdict, tested := pipeline.StoredVerdict(generation)
	return generation, verdict, tested, nil
}

// failureText names a failed run the way the sandbox judged it.
func failureText(verdict sandbox.Verdict) string {
	return fmt.Sprintf("FAIL (%s): %s", verdict.Reason, verdict.Detail)
}

// versionRows lists a project's versions with what each one changed: the
// first plan, a Review change, an edit of compose.yaml or a repair.
func versionRows(summaries []store.GenerationSummary, current string) []versionRow {
	rows := make([]versionRow, 0, len(summaries))
	for _, summary := range summaries {
		row := versionRow{ID: summary.ID, Number: summary.Number, Engine: summary.Engine, When: summary.CreatedAt,
			Current: summary.ID == current, Result: "not tested", Tone: toneNeutral, Change: "Review changes", Tested: summary.Tested()}
		switch {
		case summary.Edited:
			row.Change = "Edited by you"
		case summary.Iteration > 1:
			row.Change = fmt.Sprintf("Repair, attempt %d", summary.Iteration)
		case row.Number == 1:
			row.Change = "Initial plan"
		}
		if summary.Passed() {
			row.Result, row.Tone = "passed", toneOk
		}
		if summary.Tested() && !summary.Passed() {
			row.Result, row.Tone, row.Detail = "failed", toneDanger, summary.Detail
		}
		rows = append(rows, row)
	}
	return rows
}

// checkFiles answers the side-by-side editor's live check.
func (server *Server) checkFiles(writer http.ResponseWriter, request *http.Request, current *visit) error {
	ctx := request.Context()
	stored, err := pipeline.Load(ctx, server.workspace(), request.PathValue("name"))
	if err != nil {
		return err
	}
	connection, err := server.connect(ctx, current.user.Username, pipeline.EngineRules, false)
	if err != nil {
		return err
	}
	check, err := pipeline.CheckEdit(ctx, connection.Dependencies, stored, editOf(request))
	if err != nil {
		return err
	}
	return writeJSON(writer, http.StatusOK, check)
}

// saveFilesResult distinguishes a committed edit from a rejected test launch.
type saveFilesResult struct {
	Next  string `json:"next"`
	Saved struct {
		ID     string `json:"id"`
		Number int    `json:"number"`
	} `json:"saved"`
	Validation struct {
		Requested bool   `json:"requested"`
		Started   bool   `json:"started"`
		Message   string `json:"message,omitempty"`
		Retry     string `json:"retry,omitempty"`
	} `json:"validation"`
}

// saveFiles stores a side-by-side edit as a new version, and with retest
// starts its test run. A refused edit answers 422 with the reasons, checked
// again here rather than trusted from the page.
func (server *Server) saveFiles(writer http.ResponseWriter, request *http.Request, current *visit) error {
	ctx := request.Context()
	name := request.PathValue("name")
	if err := server.busy(name); err != nil {
		return err
	}
	if request.PostFormValue(baseField) == "" {
		return writeJSON(writer, http.StatusConflict, map[string]string{"message": missingBaseMessage})
	}
	connection, err := server.connect(ctx, current.user.Username, pipeline.EngineRules, false)
	if err != nil {
		return err
	}
	saved, check, err := pipeline.SaveEdit(ctx, connection.Dependencies, name, editOf(request))
	if errors.Is(err, pipeline.ErrEditRefused) {
		return writeJSON(writer, http.StatusUnprocessableEntity, check)
	}
	if errors.Is(err, pipeline.ErrStale) {
		return writeJSON(writer, http.StatusConflict, map[string]string{"message": problemText(err)})
	}
	if err != nil {
		return err
	}
	answer := saveFilesResult{Next: projectURL(name, pageFiles)}
	answer.Saved.ID, answer.Saved.Number = saved.Generation.ID, saved.Generation.Number
	answer.Validation.Requested = request.PostFormValue(retestField) != ""
	if answer.Validation.Requested {
		next, launchErr := server.launchValidation(ctx, current, name)
		if launchErr == nil {
			answer.Next = next
			answer.Validation.Started = true
		} else {
			answer.Validation.Message = "Saved, but the test could not start. Retry when a slot is free, or review the policy findings."
			answer.Validation.Retry = projectURL(name, "validate")
			answer.Next += "?saved=" + url.QueryEscape(saved.Generation.ID) + "&validation=not-started"
		}
	}
	return writeJSON(writer, http.StatusOK, answer)
}

func editOf(request *http.Request) pipeline.Edit {
	return pipeline.Edit{Compose: []byte(request.PostFormValue(fileCompose)), Env: request.PostFormValue(fileEnv), Mask: webMask,
		Base: request.PostFormValue(baseField)}
}

func writeJSON(writer http.ResponseWriter, status int, value any) error {
	content, err := json.Marshal(value)
	if err != nil {
		return err
	}
	writer.Header().Set(contentType, jsonType)
	writer.WriteHeader(status)
	_, err = writer.Write(content)
	return err
}

func fileText(stored *pipeline.Stored, key string, revealed bool) (string, error) {
	switch key {
	case fileEnv:
		mask := webMask
		if revealed {
			mask = pipeline.Revealed
		}
		env, err := stored.EnvFile(mask)
		return string(env), err
	case fileDeploy:
		return stored.Generation.DeployMD, nil
	}
	return stored.Generation.ComposeYAML, nil
}

func filesBanner(stored *pipeline.Stored) (tone, headline, summary string) {
	project, plan := stored.Project, stored.Plan
	secrets := 0
	for _, entry := range plan.EnvFile {
		if entry.Secret {
			secrets++
		}
	}
	summary = countText(len(plan.Services), serviceSingular, servicePlural) + " · " + countText(len(plan.EnvFile), "variable", "variables") +
		" (" + countText(secrets, "secret", "secrets") + ") · stored encrypted"
	switch project.Status {
	case store.StatusPassed:
		return toneOk, passedText(stored.Generation), "Tested in a disposable sandbox, which has been removed; nothing is deployed until you save and start it · " + summary
	case store.StatusBlocked:
		return toneDanger, "Blocked by the policy gate", "Resolve the findings on the Review page · " + summary
	case store.StatusFailed, store.StatusNeedsHuman:
		return toneDanger, "Did not pass validation", summary
	}
	return toneInfo, "Not tested", "You can test it from the Review page any time · " + summary
}

func passedText(generation store.Generation) string {
	verdict, found := pipeline.StoredVerdict(generation)
	if !found {
		return sandboxPassed
	}
	return fmt.Sprintf(sandboxPassedOn, verdict.Iteration, verdict.Duration.Round(durationPrecision))
}

// locationOptions are where Save may write: the profile's save folder,
// the data directory, an Arcane templates folder, or any folder.
func (server *Server) locationOptions(current string) []option {
	profile := server.config().Profile
	saveDir := strings.ReplaceAll(profile.Storage.SaveDir, config.LayoutProject, "<folder>")
	saveDir = strings.ReplaceAll(saveDir, config.LayoutBase, profile.Storage.BasePath)
	profileLabel := "Profile save folder: " + saveDir
	if profile.Storage.BasePath == "" {
		profileLabel = "Profile save folder (set a base path in Settings › Paths)"
	}
	options := []option{
		{Value: locationData, Label: filepath.Join(server.paths().DataDir, exportsDir) + "/"},
		{Value: locationProfile, Label: profileLabel, Disabled: profile.Storage.BasePath == ""},
		{Value: locationArcane, Label: "Arcane templates folder (secrets left out)"},
		{Value: locationCustom, Label: "Another folder"},
	}
	if current == "" {
		current = server.defaultLocation()
	}
	for index := range options {
		options[index].Selected = options[index].Value == current
	}
	return options
}

// target is the export destination a Save form names.
func (server *Server) target(folder, location, custom string) (string, error) {
	if !store.ValidProjectName(folder) {
		return "", badRequest("A folder name uses lowercase letters, digits, - and _")
	}
	profile := server.config().Profile
	switch location {
	case locationProfile:
		if profile.Storage.BasePath == "" {
			return "", badRequest("Set a base path in Settings › Paths first")
		}
		return strings.NewReplacer(config.LayoutBase, profile.Storage.BasePath, config.LayoutProject, folder).Replace(profile.Storage.SaveDir), nil
	case locationArcane, locationCustom:
		if !filepath.IsAbs(custom) {
			return "", badRequest("Give an absolute folder path")
		}
		if location == locationArcane {
			return arcanePrefix + filepath.Clean(custom), nil
		}
		return filepath.Join(filepath.Clean(custom), folder), nil
	}
	return filepath.Join(server.paths().DataDir, exportsDir, folder), nil
}

// shownTarget is a save target as a person reads it: an Arcane target is
// the templates folder, which gets the project's folder.
func shownTarget(target, folder string) (string, bool) {
	templates, arcane := strings.CutPrefix(target, arcanePrefix)
	if arcane {
		return filepath.Join(templates, folder), true
	}
	return target, false
}

func (server *Server) save(writer http.ResponseWriter, request *http.Request, current *visit) error {
	ctx := request.Context()
	stored, err := pipeline.Load(ctx, server.workspace(), request.PathValue("name"))
	if err != nil {
		return err
	}
	state := filesState{folder: strings.TrimSpace(request.PostFormValue(fieldFolder)), location: request.PostFormValue(fieldLocation),
		custom: strings.TrimSpace(request.PostFormValue(fieldCustom)), tab: request.PostFormValue(fieldFile)}
	target, err := server.target(state.folder, state.location, state.custom)
	if err == nil {
		var written export.Written
		written, err = pipeline.Export(ctx, server.as(current.user.Username), stored, target, request.PostFormValue(fieldOverwrite) != "", viaWeb)
		state.saved = written.Directory
	}
	if err == nil {
		err = pipeline.RememberDestination(ctx, server.workspace().Store, stored.Project, pipeline.Destination{Location: state.location, Custom: state.custom, Folder: state.folder})
	}
	switch {
	case errors.Is(err, export.ErrExists):
		state.saved, state.replace, state.status = "", true, http.StatusConflict
	case err != nil:
		state.saved, state.problem, state.status = "", capitalised(err.Error())+".", http.StatusBadRequest
	}
	return server.renderFiles(writer, request, current, stored, state)
}

// copyEnv hands the .env with its secrets to the page's copy button and
// records that in the audit log.
func (server *Server) copyEnv(writer http.ResponseWriter, request *http.Request, current *visit) error {
	ctx := request.Context()
	stored, err := pipeline.Load(ctx, server.workspace(), request.PathValue("name"))
	if err != nil {
		return err
	}
	env, err := stored.EnvFile(pipeline.Revealed)
	if err != nil {
		return err
	}
	details := map[string]any{"generation": stored.Generation.ID, "via": "clipboard"}
	if err := server.workspace().Store.Audit(ctx, webActorPrefix+current.user.Username, store.ActionExport, stored.Project.ID, details); err != nil {
		return err
	}
	writer.Header().Set(contentType, plainText)
	_, err = writer.Write(env) //nolint:gosec // G705: served as text/plain with nosniff; the .env is exactly what was asked for
	return err
}

// carried names the files a save writes: compose.yaml, .env and DEPLOY.md
// with the secret and config files, or for Arcane compose.yaml and
// .env.example with the config files, and no secret.
func carried(secretFiles, configFiles int, arcane bool) string {
	names := []string{export.ComposeName, export.EnvName, export.DeployName}
	if arcane {
		names, secretFiles = []string{export.ComposeName, export.EnvExampleName}, 0
	}
	if secretFiles > 0 {
		names = append(names, countText(secretFiles, secretFileSingular, secretFilePlural))
	}
	if configFiles > 0 {
		names = append(names, countText(configFiles, configFileSingular, configFilePlural))
	}
	listed := strings.Join(names[:len(names)-1], listSeparator) + lastSeparator + names[len(names)-1]
	if arcane {
		listed += withoutSecrets
	}
	return listed
}

// zipEntry is one file of a download, by its path in the project folder.
type zipEntry struct {
	name    string
	content []byte
	mode    fs.FileMode
}

// zipFolders are the folders the files of a download sit in, beside
// compose.yaml, each once.
func zipFolders(files []zipEntry) []string {
	var folders []string
	for _, file := range files {
		if folder := path.Dir(file.name); folder != "." && !slices.Contains(folders, folder) {
			folders = append(folders, folder)
		}
	}
	return folders
}

// copyShell hands the page's copy button the files as shell commands, the
// secrets in them, and records that in the audit log.
func (server *Server) copyShell(writer http.ResponseWriter, request *http.Request, current *visit) error {
	ctx := request.Context()
	stored, err := pipeline.Load(ctx, server.workspace(), request.PathValue("name"))
	if err != nil {
		return err
	}
	bundle, err := stored.Bundle()
	if err != nil {
		return err
	}
	script, err := export.Shell(bundle)
	if err != nil {
		return err
	}
	details := map[string]any{"generation": stored.Generation.ID, "via": "clipboard"}
	if err := server.workspace().Store.Audit(ctx, webActorPrefix+current.user.Username, store.ActionExport, stored.Project.ID, details); err != nil {
		return err
	}
	writer.Header().Set(contentType, plainText)
	_, err = writer.Write(script) //nolint:gosec // G705: served as text/plain with nosniff; the commands are exactly what was asked for
	return err
}

// download sends compose.yaml, .env, DEPLOY.md and the secret files as a
// zip; the .env and secret entries are marked 0600, their folder 0700.
func (server *Server) download(writer http.ResponseWriter, request *http.Request, current *visit) error {
	ctx := request.Context()
	stored, err := pipeline.Load(ctx, server.workspace(), request.PathValue("name"))
	if err != nil {
		return err
	}
	bundle, err := stored.Bundle()
	if err != nil {
		return err
	}
	var archive bytes.Buffer
	zipped := zip.NewWriter(&archive)
	modified := stored.Generation.CreatedAt
	if modified.IsZero() {
		modified = time.Now()
	}
	files := []zipEntry{{export.ComposeName, bundle.Compose, zipFileMode}, {export.EnvName, bundle.Env, zipFileMode}, {export.DeployName, bundle.Deploy, zipFileMode}}
	for _, name := range slices.Sorted(maps.Keys(bundle.Secrets)) {
		files = append(files, zipEntry{name, bundle.Secrets[name], zipFileMode})
	}
	for _, name := range slices.Sorted(maps.Keys(bundle.Config)) {
		files = append(files, zipEntry{name, bundle.Config[name], ir.ConfigFileMode})
	}
	for _, name := range zipFolders(files) {
		folder := &zip.FileHeader{Name: bundle.Project + "/" + name + "/", Modified: modified}
		folder.SetMode(fs.ModeDir | zipFolderMode)
		if _, err := zipped.CreateHeader(folder); err != nil {
			return err
		}
	}
	for _, file := range files {
		header := &zip.FileHeader{Name: bundle.Project + "/" + file.name, Method: zip.Deflate, Modified: modified}
		header.SetMode(file.mode)
		entry, err := zipped.CreateHeader(header)
		if err != nil {
			return err
		}
		if _, err := entry.Write(file.content); err != nil {
			return err
		}
	}
	if err := zipped.Close(); err != nil {
		return err
	}
	details := map[string]any{"generation": stored.Generation.ID, "via": "download", "contains_secrets": true}
	if err := server.workspace().Store.Audit(ctx, webActorPrefix+current.user.Username, store.ActionExport, stored.Project.ID, details); err != nil {
		return err
	}
	writer.Header().Set(contentType, zipType)
	writer.Header().Set("Content-Disposition", `attachment; filename="`+bundle.Project+`.zip"`)
	_, err = archive.WriteTo(writer)
	return err
}
