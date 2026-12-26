package pipeline

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aiulian25/composewright/internal/extract"
	"github.com/aiulian25/composewright/internal/fetch"
	"github.com/aiulian25/composewright/internal/images"
	"github.com/aiulian25/composewright/internal/ir"
	"github.com/aiulian25/composewright/internal/llm"
	"github.com/aiulian25/composewright/internal/policy"
	"github.com/aiulian25/composewright/internal/render"
	"github.com/aiulian25/composewright/internal/rules"
	"github.com/aiulian25/composewright/internal/store"
	"github.com/aiulian25/composewright/internal/workspace"
)

// ErrNotRereadable is a version made from files someone uploaded or pasted:
// they were kept only for that run.
var ErrNotRereadable = errors.New("the files this project was made from were kept only for that run, so its optional services and compose file cannot be switched here; run composewright gen --enable-optional or --compose-file on a folder of them")

// provenanceSeparator parts the file a provenance cites from its line.
const provenanceSeparator = ":"

// Stored is a project's latest generation with its decrypted .env values.
type Stored struct {
	Project    store.Project
	Generation store.Generation
	Facts      *extract.Facts
	Plan       *ir.IR
	Options    Options
	Report     policy.Report
	Values     map[string]string
	Images     []store.Image
}

func Load(ctx context.Context, workspace *workspace.Workspace, name string) (*Stored, error) {
	database := workspace.Store
	project, err := database.FindProject(ctx, name)
	if err != nil {
		return nil, err
	}
	generation, err := database.LatestGeneration(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	plan, err := ir.Decode([]byte(generation.IRJSON))
	if err != nil {
		return nil, fmt.Errorf("stored plan of %s: %w", name, err)
	}
	if generation.ValidationJSON == "" && claimsValidation(generation.DeployMD) {
		// An edit of an older release copied its DEPLOY.md, PASS and all.
		generation.DeployMD = statusLine(generation.DeployMD, notValidated)
	}
	stored := &Stored{Project: project, Generation: generation, Plan: plan, Values: map[string]string{}}
	if err := json.Unmarshal([]byte(generation.OptionsJSON), &stored.Options); err != nil {
		return nil, err
	}
	if generation.FactsJSON != "" {
		stored.Facts = &extract.Facts{}
		if err := json.Unmarshal([]byte(generation.FactsJSON), stored.Facts); err != nil {
			return nil, fmt.Errorf("stored facts of %s: %w", name, err)
		}
	}
	if generation.PolicyJSON != "" {
		if err := json.Unmarshal([]byte(generation.PolicyJSON), &stored.Report); err != nil {
			return nil, err
		}
	}
	variables, err := database.EnvVars(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	for _, variable := range variables {
		stored.Values[variable.Key] = variable.Value
	}
	if stored.Generation.Files, err = database.Files(ctx, generation.ID); err != nil {
		return nil, err
	}
	stored.Images, err = database.Images(ctx, generation.ID)
	return stored, err
}

// EnvFile renders the stored .env. A non-empty mask replaces every value
// that holds secret material, so the output is safe to show; values that
// only refer to other variables stay readable. An empty mask reveals all.
func (stored *Stored) EnvFile(mask string) ([]byte, error) {
	values := map[string]string{}
	for key, value := range stored.Values {
		values[key] = value
	}
	for _, key := range stored.MaskedKeys() {
		if mask != "" {
			values[key] = mask
		}
	}
	return render.Env(stored.Plan, values, envHeader(stored.Plan))
}

// MaskedKeys are the variables a mask hides: secrets with a value that a
// person cannot read or change in the plan.
func (stored *Stored) MaskedKeys() []string {
	var keys []string
	for _, entry := range stored.Plan.EnvFile {
		if stored.Values[entry.Key] != "" && !Editable(entry) {
			keys = append(keys, entry.Key)
		}
	}
	return keys
}

// EnvExample renders a shareable .env: secrets are left empty with a note.
func (stored *Stored) EnvExample() ([]byte, error) {
	values := map[string]string{}
	for key, value := range stored.Values {
		values[key] = value
	}
	for _, entry := range stored.Plan.EnvFile {
		if entry.Secret {
			values[entry.Key] = ""
		}
	}
	return render.Env(stored.Plan, values, "# "+stored.Plan.App.Name+" settings; fill in the secrets before starting\n")
}

// result rebuilds what a pipeline run knows from a stored generation, so it
// can be revised or validated without fetching or asking a model again.
// Images verified at generation time count as found; unverified ones are
// left for the policy gate to warn about, as an offline run would.
// source is where the project came from, as the store recorded it.
func (stored *Stored) source() *fetch.Source {
	project := stored.Project
	return &fetch.Source{Kind: project.SourceKind, URL: project.SourceURL, Ref: project.SourceRef, Commit: project.SourceCommit, Owner: project.SourceOwner}
}

// current refuses with ErrStale a change a page made from base, a version
// that is no longer this latest one; an empty base names none.
func (stored *Stored) current(base string) error {
	if base != "" && base != stored.Generation.ID {
		return ErrStale
	}
	return nil
}

func (stored *Stored) result() (*Result, error) {
	env, err := stored.EnvFile(Revealed)
	if err != nil {
		return nil, err
	}
	project := stored.Project
	result := &Result{Source: stored.source(), Facts: stored.Facts, Plan: stored.Plan.Clone(), Report: stored.Report, Values: stored.Values,
		Files: Files{Compose: []byte(stored.Generation.ComposeYAML), Env: env, Deploy: []byte(stored.Generation.DeployMD),
			Config: stored.Generation.Files},
		Project: project, Generation: stored.Generation, Engine: stored.Generation.Engine,
		Call: llm.Call{Provider: stored.Generation.Provider, Model: stored.Generation.Model, PromptHash: stored.Generation.PromptHash}}
	result.Inspected, result.Checks = stored.verifiedImages()
	return result, nil
}

// verifiedImages is what image verification found when this version was
// made, without opening any secret.
func (stored *Stored) verifiedImages() (map[string]images.Metadata, map[string]policy.ImageCheck) {
	inspected, checks := map[string]images.Metadata{}, map[string]policy.ImageCheck{}
	verified := map[string]store.Image{}
	for _, image := range stored.Images {
		verified[image.Service] = image
	}
	for _, service := range stored.Plan.Services {
		image, found := verified[service.Name]
		if !found || image.VerifiedAt.IsZero() {
			continue
		}
		key := rules.ImageKey(service.Image)
		inspected[key] = images.Metadata{Reference: image.Reference, Digest: image.Digest, Source: image.OCISource, FetchedAt: image.VerifiedAt,
			Labels: image.Labels, Created: image.Created}
		checks[key] = policy.ImageCheck{Found: true}
	}
	return inspected, checks
}

// Revealed is the mask that shows every value.
const Revealed = ""

// Rereadable reports whether the project's source can be read again: a
// repository on a code host, or a folder or archive on this machine, not
// files someone uploaded or pasted.
func (stored *Stored) Rereadable() bool {
	return !stored.Options.Uploaded
}

// BuiltFrom is the upstream compose file the plan was built from, as
// recorded; a version generated before it was recorded, the first file its
// services' provenance cites.
func (stored *Stored) BuiltFrom() string {
	if stored.Options.ComposeFile != "" || stored.Facts == nil {
		return stored.Options.ComposeFile
	}
	for _, service := range stored.Plan.Services {
		file, _, _ := strings.Cut(service.Provenance.SourceRef, provenanceSeparator)
		if slices.ContainsFunc(stored.Facts.ComposeFiles, func(compose extract.ComposeFile) bool { return compose.Path == file }) {
			return file
		}
	}
	return ""
}

// CanBuildFrom reports whether the project can be generated again from the
// upstream compose file path: one the facts hold, other than the plan was
// built from, of a source that can be read again.
func (stored *Stored) CanBuildFrom(path string) bool {
	if !stored.Rereadable() || stored.Facts == nil || path == stored.BuiltFrom() {
		return false
	}
	return slices.ContainsFunc(stored.Facts.ComposeFiles, func(compose extract.ComposeFile) bool { return compose.Path == path })
}

// Regeneration are the options that generate the project again from its
// source as its latest version was, with the optional services enabled
// switched on, from the compose file composeFile when one is named. A
// repository on a code host is read at the stored commit, so the files are
// the same.
func (stored *Stored) Regeneration(enabled []string, composeFile string) (Options, error) {
	if !stored.Rereadable() {
		return Options{}, ErrNotRereadable
	}
	kept, project := stored.Options, stored.Project
	options := Options{SourceRoot: kept.SourceRoot, Name: cmp.Or(kept.Name, project.Name), Engine: kept.Engine, Source: kept.Source, Ref: kept.Ref, Owner: kept.Owner,
		Upstream: kept.Upstream, ExposeVia: kept.ExposeVia, Networks: kept.Networks, PublicHost: kept.PublicHost, Storage: kept.Storage, ProfileFile: kept.ProfileFile,
		AllowNeeds: kept.AllowNeeds, AllowRegistries: kept.AllowRegistries, BenignLogPatterns: kept.BenignLogPatterns, EnabledOptional: enabled,
		ComposeFile: cmp.Or(composeFile, kept.ComposeFile), AppService: kept.AppService, Ports: kept.Ports, Mounts: kept.Mounts, ImageTags: kept.ImageTags, Regenerating: true}
	if project.SourceKind != fetch.SourceLocal && project.SourceCommit != "" {
		options.Ref = project.SourceCommit
	}
	return options, nil
}
