package pipeline

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/docker/go-units"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/ir"
	"github.com/aiulian25/composewright/internal/redact"
	"github.com/aiulian25/composewright/internal/render"
	"github.com/aiulian25/composewright/internal/rules"
	"github.com/aiulian25/composewright/internal/store"
)

const (
	reviewSource     = "review"
	addedDescription = "added on the Review page"
	referenceMarker  = "${"
)

// addedDescriptions mark a variable a person added, on the Review page or
// in the editor.
var addedDescriptions = []string{addedDescription, addedInEditor}

var (
	ErrUnknownVariable = errors.New("the plan has no such variable")
	ErrUnknownService  = errors.New("the plan has no such service")
	ErrNotEditable     = errors.New("this value cannot be changed here")
	ErrNotASize        = errors.New("not a size such as 512m")
	ErrEmptyPattern    = errors.New("an empty log pattern would ignore every line")
	ErrInvalidTag      = errors.New("not a valid image tag")
	// ErrStale is a change made from a version that is no longer the
	// latest; nothing of it is saved.
	ErrStale = store.ErrStale
)

// handEditReplaced says, when a Review change renders compose.yaml again,
// where the version edited by hand went.
const handEditReplaced = "compose.yaml was rendered again from the plan; the version you edited by hand, v%d, stays in the history"

// Revision is what a person changes on the Review page before approving.
type Revision struct {
	// Base is the version the page was opened on; a revision of an older
	// one is refused with ErrStale.
	Base            string
	ExposeVia       string
	Networks        []string
	PublicHost      string
	Storage         string
	AllowNeeds      []string
	AllowRegistries []string
	// Values are new values for variables that carry no secret material.
	Values map[string]string
	// Secrets are values a person types in for secrets the plan cannot
	// generate. They are stored sealed and never enter the plan.
	Secrets map[string]string
	// Regenerate lists generated secrets to replace with fresh values.
	Regenerate []string
	// Add are new variables for the app service.
	Add []Variable
	// MemoryLimits are new mem_limit values by service, such as 1024m.
	MemoryLimits map[string]string
	// Ports are host ports to publish container ports on, keyed as
	// Options.Ports.
	Ports map[string]int
	// Images are new tags by service; each is verified and pinned again.
	Images map[string]string
	// Mounts are where to keep single mounts, keyed as Options.Mounts.
	Mounts map[string]MountChoice
}

type Variable struct {
	Key   string
	Value string
}

// Revise applies a Review page revision to a project's latest generation,
// gates and renders it again, and stores it as a new generation. Nothing is
// fetched and no model is asked; images are checked again when the run can
// reach registries, so a namespace trusted here gets its digests pinned.
func Revise(ctx context.Context, dependencies Dependencies, name string, revision Revision) (*Result, error) {
	timed, dependencies := measured(dependencies)
	result, err := revise(ctx, dependencies, name, revision)
	timed.record(ctx, dependencies, RunRevise, EngineRules, name, err)
	return result, err
}

func revise(ctx context.Context, dependencies Dependencies, name string, revision Revision) (*Result, error) {
	stored, err := Load(ctx, dependencies.Workspace, name)
	if err != nil {
		return nil, err
	}
	if err := stored.current(revision.Base); err != nil {
		return nil, err
	}
	result, err := stored.result()
	if err != nil {
		return nil, err
	}
	options := stored.Options
	if options.Edited {
		result.Notices = append(result.Notices, fmt.Sprintf(handEditReplaced, stored.Generation.Number))
	}
	options.Edited = false
	options.ExposeVia, options.Networks, options.Storage, options.AllowNeeds = revision.ExposeVia, revision.Networks, revision.Storage, revision.AllowNeeds
	options.AllowRegistries, options.PublicHost = revision.AllowRegistries, revision.PublicHost
	options.Ports = chosenPorts(stored.Options.Ports, revision.Ports)
	options.Mounts = chosenMounts(stored.Options.Mounts, revision.Mounts)
	options.ImageTags = withTags(options.ImageTags, revision.Images)
	if err := options.Check(); err != nil {
		return nil, err
	}
	shown, err := stored.publicURL(dependencies.Config.Profile)
	if err != nil {
		return nil, err
	}
	unpinShownURL(result.Plan, shown)
	if err := revision.apply(result.Plan); err != nil {
		return nil, err
	}
	for _, key := range setMounts(result.Plan, options.Mounts) {
		if _, asked := revision.Mounts[key]; asked {
			return nil, fmt.Errorf("%w: %s", ErrUnknownMount, key)
		}
		result.Notices = append(result.Notices, fmt.Sprintf(unmatchedMountNote, key))
	}
	values, err := revision.values(result.Plan, stored.Values)
	if err != nil {
		return nil, err
	}
	input := policyInput(ctx, dependencies, result.Plan, result.Source, options)
	if dependencies.Inspector != nil {
		leaveNetwork, err := enterImages(ctx, dependencies)
		if err != nil {
			return nil, err
		}
		result.Inspected, result.Checks = verifyImages(ctx, dependencies.Inspector, result.Plan, input, revision.Images)
		leaveNetwork()
		rules.ApplyImages(result.Plan, result.Inspected, result.Source.RepositoryURL())
	}
	result.Plan.Unfilled = rules.Gaps(result.Plan)
	input.Plan, input.Images = result.Plan, result.Checks
	if err := renderAndGate(ctx, dependencies, options, result, input, values); err != nil {
		return nil, err
	}
	return result, persist(ctx, dependencies, options, result, 1, store.ActionRevise)
}

// benignMutex keeps two quick changes to one project's patterns from both
// building on the same version and losing one of them.
// ponytail: one lock per process, and Revise or EditCompose do not take it;
// a per-project lock or a store transaction if those race too.
var benignMutex sync.Mutex

// AddBenignPattern stores a log pattern that no longer fails a project's
// runs, as a new version of its latest generation; the files stay the same.
func AddBenignPattern(ctx context.Context, dependencies Dependencies, name, pattern string) error {
	if strings.TrimSpace(pattern) == "" {
		return ErrEmptyPattern
	}
	return changeBenignPatterns(ctx, dependencies, name, func(patterns []string) []string {
		if slices.Contains(patterns, pattern) {
			return patterns
		}
		return append(slices.Clone(patterns), pattern)
	})
}

// RemoveBenignPattern stops ignoring a log pattern, keeping the files and an
// edited compose.yaml as they are.
func RemoveBenignPattern(ctx context.Context, dependencies Dependencies, name, pattern string) error {
	return changeBenignPatterns(ctx, dependencies, name, func(patterns []string) []string {
		return slices.DeleteFunc(slices.Clone(patterns), func(kept string) bool { return kept == pattern })
	})
}

func changeBenignPatterns(ctx context.Context, dependencies Dependencies, name string, change func([]string) []string) error {
	benignMutex.Lock()
	defer benignMutex.Unlock()
	stored, err := Load(ctx, dependencies.Workspace, name)
	if err != nil {
		return err
	}
	patterns := change(stored.Options.BenignLogPatterns)
	if slices.Equal(patterns, stored.Options.BenignLogPatterns) {
		return nil
	}
	result, err := stored.result()
	if err != nil {
		return err
	}
	options := stored.Options
	options.BenignLogPatterns = patterns
	return persist(ctx, dependencies, options, result, 1, store.ActionRevise)
}

// Editable reports whether a variable's value may be shown and changed as
// plain text: it holds no secret, or only refers to other variables, such
// as a connection string built from a generated password.
func Editable(entry ir.EnvFileEntry) bool {
	return !entry.Secret || (entry.Generate == "" && strings.Contains(entry.Value, referenceMarker))
}

// Supplied reports whether a secret must be typed in by a person: the plan
// can neither generate it nor build it from other variables.
func Supplied(entry ir.EnvFileEntry) bool {
	return entry.Secret && entry.Generate == "" && entry.Value == ""
}

// publicURL is the public URL the project's options render, as the Review
// page showed it.
func (stored *Stored) publicURL(configured config.Profile) (string, error) {
	profile, err := loadProfile(configured, stored.Options.ProfileFile)
	if err != nil {
		return "", err
	}
	_, networks := render.Exposure(profile, stored.Options.ExposeVia, stored.Options.Networks)
	return render.Options{Profile: profile, Networks: networks, PublicHost: stored.Options.PublicHost}.PublicURL(stored.Plan.App.Name), nil
}

// unpinShownURL gives a public URL back to the renderer when the Review
// page once pinned it as a person's edit only by sending back the URL it
// showed, so it follows a new public address or network again.
// ponytail: the plan's own loopback value was lost to the pin, so with no
// address left the URL stays as shown until a regeneration builds it again.
func unpinShownURL(plan *ir.IR, shown string) {
	if shown == "" {
		return
	}
	for index := range plan.EnvFile {
		entry := &plan.EnvFile[index]
		pinned := entry.Provenance.Source == ir.SourceUser && entry.Provenance.SourceRef == reviewSource
		if pinned && rules.IsPublicURL(entry.Key) && entry.Value == shown {
			entry.Provenance = ir.Provenance{Source: ir.SourceDefault, Confidence: ir.ConfidenceMedium}
		}
	}
}

func (revision *Revision) apply(plan *ir.IR) error {
	edited := ir.Provenance{Source: ir.SourceUser, SourceRef: reviewSource, Confidence: ir.ConfidenceHigh}
	for key, value := range revision.Values {
		entry, found := plan.EnvEntry(key)
		switch {
		case !found:
			return fmt.Errorf("%w: %s", ErrUnknownVariable, key)
		case !Editable(*entry):
			return fmt.Errorf("%w: %s holds a secret", ErrNotEditable, key)
		case entry.Value != value:
			entry.Value, entry.Provenance = value, edited
			if sealCredential(entry) {
				revision.supply(entry.Key, value)
			}
		}
	}
	for _, variable := range revision.Add {
		if err := addVariable(plan, variable, edited); err != nil {
			return err
		}
	}
	for name, limit := range revision.MemoryLimits {
		if err := setMemoryLimit(plan, name, limit, edited); err != nil {
			return err
		}
	}
	if unmatched := setHostPorts(plan, revision.Ports, edited); len(unmatched) > 0 {
		return fmt.Errorf("%w: %s", ErrUnknownPort, strings.Join(unmatched, ", "))
	}
	for name, tag := range revision.Images {
		service, found := plan.Service(name)
		if !found {
			return fmt.Errorf("%w: %s", ErrUnknownService, name)
		}
		if !validTag(service.Image, tag) {
			return fmt.Errorf("%w: %q", ErrInvalidTag, tag)
		}
		service.Image.Tag, service.Image.Digest, service.Image.Provenance = tag, "", edited
	}
	return nil
}

func setMemoryLimit(plan *ir.IR, name, limit string, provenance ir.Provenance) error {
	service, found := plan.Service(name)
	if !found {
		return fmt.Errorf("%w: %s", ErrUnknownService, name)
	}
	if _, err := units.RAMInBytes(limit); err != nil {
		return fmt.Errorf("%q is %w", limit, ErrNotASize)
	}
	service.Resources.MemoryLimit, service.Resources.Provenance = limit, provenance
	return nil
}

// sealCredential turns an entry whose typed value carries a credential,
// such as a mailer address with a password, into a secret a person
// supplies, taking the value out of the plan; it reports whether it did.
func sealCredential(entry *ir.EnvFileEntry) bool {
	if strings.Contains(entry.Value, referenceMarker) || !rules.HoldsSecret(entry.Key, entry.Value) {
		return false
	}
	entry.Secret, entry.Value = true, ""
	return true
}

func (revision *Revision) supply(key, value string) {
	if revision.Secrets == nil {
		revision.Secrets = map[string]string{}
	}
	revision.Secrets[key] = value
}

// validTag reports whether tag is a tag alone, with no digest or other
// reference syntax, for the image's repository.
func validTag(image ir.Image, tag string) bool {
	image.Tag = tag
	parsed, err := ir.ParseImage(image.TaggedReference())
	return err == nil && parsed.Tag == tag && parsed.Digest == ""
}

func addVariable(plan *ir.IR, variable Variable, provenance ir.Provenance) error {
	if _, exists := plan.EnvEntry(variable.Key); exists {
		return fmt.Errorf("%s is already in the plan", variable.Key)
	}
	service := plan.AppService()
	if service == nil {
		return errors.New("the plan has no app service to add a variable to")
	}
	secret := redact.IsSecretName(variable.Key)
	entry := ir.EnvFileEntry{Key: variable.Key, Secret: secret, Required: true, Description: addedDescription, Provenance: provenance}
	if !secret {
		entry.Value = variable.Value
	}
	plan.EnvFile = append(plan.EnvFile, entry)
	service.Env = append(service.Env, ir.EnvRef{Key: variable.Key, Ref: variable.Key, Secret: secret, Required: true, Provenance: provenance})
	return nil
}

// values are the stored .env values after the revision: typed-in secrets
// replace the old ones, regenerated secrets are dropped so rendering makes
// new ones.
func (revision Revision) values(plan *ir.IR, stored map[string]string) (map[string]string, error) {
	values, supplied := map[string]string{}, map[string]string{}
	maps.Copy(values, stored)
	maps.Copy(supplied, revision.Secrets)
	for _, variable := range revision.Add {
		if redact.IsSecretName(variable.Key) {
			supplied[variable.Key] = variable.Value
		}
	}
	for key, value := range supplied {
		entry, found := plan.EnvEntry(key)
		if !found || !Supplied(*entry) {
			return nil, fmt.Errorf("%w: %s is not a secret you supply", ErrNotEditable, key)
		}
		values[key] = value
	}
	for _, key := range revision.Regenerate {
		entry, found := plan.EnvEntry(key)
		if !found || entry.Generate == "" {
			return nil, fmt.Errorf("%w: %s is not a generated secret", ErrNotEditable, key)
		}
		delete(values, key)
	}
	return values, nil
}
