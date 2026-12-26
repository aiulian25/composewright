package rules

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/aiulian25/composewright/internal/extract"
	"github.com/aiulian25/composewright/internal/ir"
)

const (
	// scoreMargin is how far the best deployment must lead the next for
	// the rules to start from it without asking.
	scoreMargin = 3

	signalProduction  = "production"
	signalDevelopment = "development"
	signalProxy       = "proxy"
	signalAddon       = "add-on"
	signalExample     = "example in the docs"
	signalNoApp       = "no app service"
	signalOtherBuild  = "builds another program"

	reasonPreferred = "has a standard compose file name"
	reasonMentioned = "the documentation names this file"
	reasonIdentity  = "runs an image named after the project"
	reasonShallow   = "sits at the top of the repository"
	reasonAddon     = "its name marks an add-on"

	layeredQuestion  = "upstream layers %s over it; the plan is built from %s alone"
	noImagePublished = "built from source"
	overrideMarker   = ".override."
	repositoryRoot   = "."
	// linkPrefix starts what is left of a URL once its scheme is cut.
	linkPrefix = "//"
)

var productionVariant = regexp.MustCompile(`(?i)(^|[/._-])(prod|production)([/._-]|$)`)

// Deployment is one way upstream ships the app: a compose file, where it
// sits, what it runs and why the rules rank it as they do.
type Deployment struct {
	// Path is the compose file, from the repository root.
	Path string
	// Directory is the app the file belongs to: the nearest folder above it
	// with a README, Dockerfile or build manifest of its own; empty for the
	// repository root.
	Directory string
	// Scope is the folder a generation from this file is read from, so
	// sibling apps add nothing to its facts; empty reads the repository.
	Scope    string
	Services []string
	Signals  []string
	Reasons  []string
	// Overrides are the files upstream layers over this one, in the order
	// upstream declares them.
	Overrides []string
	Questions []string
	Score     int
	// Automatic marks a file the rules would start from unasked.
	Automatic bool
}

// Discovery is every deployment the facts hold, best first, and whether the
// rules can tell which one is meant.
type Discovery struct {
	Deployments []Deployment
	// Chosen is the file the rules start from when nobody chooses.
	Chosen string
	// Ambiguous is true when another deployment ranks too close to the
	// chosen one to start without asking.
	Ambiguous bool
}

// Deployment is the discovered deployment of the compose file at path.
func (discovery Discovery) Deployment(file string) (Deployment, bool) {
	index := slices.IndexFunc(discovery.Deployments, func(deployment Deployment) bool { return deployment.Path == file })
	if index < 0 {
		return Deployment{}, false
	}
	return discovery.Deployments[index], true
}

// Discover lists the deployments of input's facts before any plan is
// built: the files a deployment starts from first, by rank, then the
// variants the rules leave aside, which stay there to be chosen.
func Discover(input Input) Discovery {
	catalogue := cmp.Or(input.Catalogue, shipped)
	identity := identityNames(input.Source)
	var discovery Discovery
	for index := range input.Facts.ComposeFiles {
		discovery.Deployments = append(discovery.Deployments, describe(catalogue, input.Facts, &input.Facts.ComposeFiles[index], identity))
	}
	slices.SortStableFunc(discovery.Deployments, func(first, second Deployment) int {
		return cmp.Or(compareBool(second.Automatic, first.Automatic), compareBool(first.fenced(), second.fenced()),
			cmp.Compare(second.Score, first.Score), cmp.Compare(len(first.Path), len(second.Path)))
	})
	startable := discovery.startable()
	apps := map[string]bool{}
	for _, deployment := range startable {
		apps[deployment.Directory] = true
	}
	for index := range discovery.Deployments {
		deployment := &discovery.Deployments[index]
		if len(apps) > 1 && deployment.Directory != "" {
			deployment.Scope = deployment.Directory
		}
	}
	if chosen := chooseCompose(catalogue, input.Facts, identity, ""); chosen != nil {
		discovery.Chosen = chosen.Path
	}
	discovery.Ambiguous = len(startable) > 1 && startable[0].Score-startable[1].Score < scoreMargin
	return discovery
}

// startable are the files on disk the rules would start from, best first.
func (discovery Discovery) startable() []Deployment {
	var startable []Deployment
	for _, deployment := range discovery.Deployments {
		if deployment.Automatic && !deployment.fenced() {
			startable = append(startable, deployment)
		}
	}
	return startable
}

func (deployment Deployment) fenced() bool {
	return slices.Contains(deployment.Signals, signalExample)
}

func compareBool(first, second bool) int {
	switch {
	case first == second:
		return 0
	case first:
		return 1
	}
	return -1
}

func describe(catalogue *Catalogue, facts *extract.Facts, file *extract.ComposeFile, identity []string) Deployment {
	required := file.Started(nil)
	score, reasons := composeRank(&required, facts, identity)
	deployment := Deployment{Path: file.Path, Directory: appDirectory(facts, file.Path), Score: score, Reasons: reasons,
		Automatic: candidate(catalogue, &required, identity), Overrides: overridesOf(facts, file.Path)}
	for _, service := range file.Services {
		deployment.Services = append(deployment.Services, fmt.Sprintf("%s (%s)", service.Name, cmp.Or(service.Image, noImagePublished)))
	}
	signals := map[string]bool{
		signalExample:     file.Fenced,
		signalProduction:  productionVariant.MatchString(file.Path),
		signalDevelopment: excludedVariant.MatchString(file.Path) || mountsRepository(&required),
		signalProxy:       proxyVariant.MatchString(path.Base(file.Path)),
		signalAddon:       addonVariant.MatchString(path.Base(file.Path)),
		signalNoApp:       !hasAppService(catalogue, &required),
		signalOtherBuild:  buildsAnotherProgram(catalogue, &required, identity),
	}
	for _, signal := range []string{signalProduction, signalDevelopment, signalProxy, signalAddon, signalExample, signalNoApp, signalOtherBuild} {
		if signals[signal] {
			deployment.Signals = append(deployment.Signals, signal)
		}
	}
	if len(deployment.Overrides) > 0 {
		deployment.Questions = append(deployment.Questions, fmt.Sprintf(layeredQuestion, strings.Join(deployment.Overrides, ", "), file.Path))
	}
	return deployment
}

// appDirectory is the nearest folder above file, below the repository
// root, that holds a README, a Dockerfile or a build manifest: the app the
// file deploys. A file under no such folder belongs to the repository.
func appDirectory(facts *extract.Facts, file string) string {
	marked := map[string]bool{}
	for _, name := range slices.Concat(facts.Readmes, facts.StackHints) {
		marked[path.Dir(name)] = true
	}
	for _, dockerfile := range facts.Dockerfiles {
		marked[path.Dir(dockerfile.Path)] = true
	}
	for directory := path.Dir(file); directory != repositoryRoot; directory = path.Dir(directory) {
		if marked[directory] {
			return directory
		}
	}
	return ""
}

// overridesOf are the files upstream layers over base, in declared order:
// those a documented compose command names after it with -f, then the
// override file beside it that Compose reads by itself.
func overridesOf(facts *extract.Facts, base string) []string {
	var overrides []string
	add := func(file string) {
		if file != base && !slices.Contains(overrides, file) {
			overrides = append(overrides, file)
		}
	}
	for _, set := range facts.ComposeSets {
		first, found := namedFile(facts, set.Location.File, set.Files[0])
		if !found || first != base {
			continue
		}
		for _, layered := range set.Files[1:] {
			if file, found := namedFile(facts, set.Location.File, layered); found {
				add(file)
			}
		}
	}
	extension := path.Ext(base)
	conventional := strings.TrimSuffix(base, extension) + strings.TrimSuffix(overrideMarker, ".") + extension
	if slices.Contains(facts.Files, conventional) {
		add(conventional)
	}
	return overrides
}

// mentioned reports whether a page of the documentation names file. A name
// written with its folders means that path, from the repository root or
// from the page's own folder; a bare name means the file beside the page,
// or the only file in the repository called that.
func mentioned(facts *extract.Facts, file string) bool {
	return slices.ContainsFunc(facts.FileMentions, func(note extract.Note) bool {
		named, found := namedFile(facts, note.Location.File, note.Text)
		return found && named == file
	})
}

// namedFile is the repository file a page means by text.
func namedFile(facts *extract.Facts, page, text string) (string, bool) {
	written := path.Clean(strings.TrimPrefix(text, "/"))
	beside := path.Join(path.Dir(page), written)
	if !strings.Contains(written, "/") {
		return bareName(facts, beside, written)
	}
	for _, file := range facts.Files {
		// A link to the file ends in its path, after the host and the ref.
		if file == beside || file == written || strings.HasSuffix(written, "/"+file) && strings.Contains(file, "/") {
			return file, true
		}
	}
	if !strings.HasPrefix(text, linkPrefix) {
		return "", false
	}
	// A download link names the file by its last part alone.
	return bareName(facts, "", path.Base(written))
}

// bareName resolves a file name written without folders.
func bareName(facts *extract.Facts, beside, name string) (string, bool) {
	var sameName []string
	for _, file := range facts.Files {
		if file == beside {
			return file, true
		}
		if path.Base(file) == name {
			sameName = append(sameName, file)
		}
	}
	if len(sameName) != 1 {
		return "", false
	}
	return sameName[0], true
}

// composeRank scores file among the repository's compose files and says
// what raised or lowered it.
func composeRank(file *extract.ComposeFile, facts *extract.Facts, identity []string) (int, []string) {
	base := path.Base(file.Path)
	depth := strings.Count(file.Path, "/")
	score := -scoreDepth*depth - len(file.Services)
	var reasons []string
	if depth == 0 {
		reasons = append(reasons, reasonShallow)
	}
	if slices.Contains(preferredNames, base) {
		score += scorePreferred
		reasons = append(reasons, reasonPreferred)
	}
	if mentioned(facts, file.Path) {
		score += scoreMentioned
		reasons = append(reasons, reasonMentioned)
	}
	if addonVariant.MatchString(base) {
		score -= scoreAddon
		reasons = append(reasons, reasonAddon)
	}
	for _, service := range file.Services {
		image, err := ir.ParseImage(service.Image)
		if err == nil && containsAny(strings.ToLower(image.Repository), identity) {
			score += scoreIdentity
			reasons = append(reasons, reasonIdentity)
			break
		}
	}
	return score, reasons
}
