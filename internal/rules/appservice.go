package rules

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/aiulian25/composewright/internal/extract"
	"github.com/aiulian25/composewright/internal/ir"
)

// The weights rank what says a service is the app. An image named exactly
// as the repository outweighs everything else together; what the
// repository publishes and what upstream's compose file declares come
// next; a name that merely resembles the repository's is the weakest.
const (
	appExactImage  = 100
	appPublished   = 60
	appBuilt       = 40
	appDocumented  = 30
	appPorts       = 30
	appNamed       = 20
	appSimilar     = 10
	appEntryPoint  = 10
	appOtherImage  = 5
	appProxyImage  = 1
	appBackground  = -50
	appCloseMargin = 10

	reasonAppChosen     = "a person chose it as the main service"
	reasonAppExact      = "its image is named as the repository"
	reasonAppPublished  = "the repository's CI publishes its image"
	reasonAppBuilt      = "it is built from the repository"
	reasonAppDocumented = "the documentation names its image"
	reasonAppPorts      = "upstream publishes its port"
	reasonAppNamed      = "it is named as the repository"
	reasonAppSimilar    = "its image name resembles the repository's"
	reasonAppEntryPoint = "it waits for other services and none waits for it"
	reasonAppBackground = "its name marks a background job"
	reasonAppDatastore  = "its name marks a database or cache"
	reasonAppOrder      = "it comes first in upstream's compose file"

	appClaim          = "service %s is the app: %s"
	appRivalNote      = "%s could be the app instead: the evidence for the two is close; name the main service to settle it"
	missingAppService = "main service %s not found in %s; the rules chose %s"
	reasonJoiner      = "; "
)

// datastoreService names a database or cache whatever image runs it: a
// project that publishes its own build of one is not deploying it for
// people to open.
var datastoreService = regexp.MustCompile(`(?i)(^|[-_.])(db|database|postgres|postgresql|pgsql|mysql|mariadb|mongo|mongodb|redis|valkey|memcached|cache)([-_.]|$)`)

var backgroundService = regexp.MustCompile(`(?i)(^|[-_.])(worker|workers|queue|scheduler|cron|beat|consumer|migrate|migration|migrations|job|jobs|sidekiq|celery)([-_.]|$)`)

// appCandidate is a service of the chosen compose file with what speaks for
// it being the app.
type appCandidate struct {
	name    string
	score   int
	reasons []string
}

// appService picks the service people use and says why. A service a person
// named wins. Otherwise each service is scored by its evidence, strongest
// first: an image named exactly as the repository, an image the
// repository's CI publishes, a build from the repository, an image the
// documentation names, a published port, the repository's name, being what
// the others are started for, and only then a name that resembles the
// repository's. A name that marks a background job, a database or a
// cache counts against a service, and a known database or cache image is
// the app only when nothing else runs. Equal evidence leaves upstream's order to decide, and the
// runner-up is returned so the plan can say the choice was close.
func (builder *builder) appService(file *extract.ComposeFile) (chosen string, reasons []string, rival string) {
	wanted := builder.input.AppService
	named := slices.IndexFunc(file.Services, func(service extract.ComposeService) bool { return strings.EqualFold(service.Name, wanted) })
	if wanted != "" && named >= 0 {
		return file.Services[named].Name, []string{reasonAppChosen}, ""
	}
	candidates := make([]appCandidate, 0, len(file.Services))
	for _, service := range file.Services {
		candidates = append(candidates, builder.appCandidate(file, service))
	}
	slices.SortStableFunc(candidates, func(first, second appCandidate) int { return second.score - first.score })
	best := candidates[0]
	if wanted != "" {
		builder.plan.PostInstallNotes = append(builder.plan.PostInstallNotes, fmt.Sprintf(missingAppService, wanted, file.Path, best.name))
	}
	if len(candidates) > 1 && best.score-candidates[1].score < appCloseMargin && candidates[1].score > appProxyImage {
		rival = candidates[1].name
		best.reasons = append(best.reasons, reasonAppOrder)
	}
	return best.name, best.reasons, rival
}

func (builder *builder) appCandidate(file *extract.ComposeFile, service extract.ComposeService) appCandidate {
	candidate := appCandidate{name: service.Name}
	add := func(holds bool, weight int, reason string) {
		if !holds {
			return
		}
		candidate.score += weight
		if reason != "" {
			candidate.reasons = append(candidate.reasons, reason)
		}
	}
	image, err := ir.ParseImage(service.Image)
	parsed := err == nil
	family, sidecar := builder.catalogue.family(image)
	sidecar = sidecar && parsed
	proxy := sidecar && family.Role == ir.RoleProxy
	if sidecar && !proxy && !service.Build {
		return candidate
	}
	exact := parsed && builder.namedAsRepository(image)
	add(proxy, appProxyImage, "")
	add(!proxy, appOtherImage, "")
	add(exact, appExactImage, reasonAppExact)
	add(parsed && builder.imageMentioned(image, extract.KindWorkflow), appPublished, reasonAppPublished)
	add(service.Build, appBuilt, reasonAppBuilt)
	add(parsed && builder.imageMentioned(image, extract.KindReadme), appDocumented, reasonAppDocumented)
	add(len(service.Ports) > 0, appPorts, reasonAppPorts)
	add(builder.isRepositoryName(service.Name), appNamed, reasonAppNamed)
	add(parsed && !exact && builder.matchesIdentity(image), appSimilar, reasonAppSimilar)
	add(entryPoint(file, service), appEntryPoint, reasonAppEntryPoint)
	add(backgroundService.MatchString(service.Name), appBackground, reasonAppBackground)
	add(datastoreService.MatchString(service.Name), appBackground, reasonAppDatastore)
	return candidate
}

// namedAsRepository reports whether image is published under the
// repository's owner and called as the repository, or as the owner when a
// project names its image after itself, as pihole/pihole; separators and
// case are ignored.
func (builder *builder) namedAsRepository(image ir.Image) bool {
	source := builder.input.Source
	namespace, name, nested := strings.Cut(strings.ToLower(image.Repository), "/")
	if !nested || source.Owner == "" || source.Repository == "" || strings.Contains(name, "/") {
		return false
	}
	owner, repository := plainName(source.Owner), plainName(source.Repository)
	return plainName(namespace) == owner && (plainName(name) == repository || plainName(name) == owner)
}

// isRepositoryName reports whether a service is called as the repository.
func (builder *builder) isRepositoryName(service string) bool {
	repository := builder.input.Source.Repository
	return repository != "" && plainName(service) == plainName(repository)
}

func plainName(name string) string {
	return nameSeparators.Replace(strings.ToLower(name))
}

// imageMentioned reports whether the repository names image, tag aside, in
// a file of that kind: a CI workflow that publishes it, or a page that
// tells people to run it.
func (builder *builder) imageMentioned(image ir.Image, kind string) bool {
	return slices.ContainsFunc(builder.facts.Images, func(mention extract.ImageMention) bool {
		mentioned, err := ir.ParseImage(mention.Reference)
		return mention.Kind == kind && err == nil && mentioned.Registry == image.Registry && mentioned.Repository == image.Repository
	})
}

// entryPoint reports whether service is what the stack is started for: it
// waits for others, and no other service waits for it.
func entryPoint(file *extract.ComposeFile, service extract.ComposeService) bool {
	awaited := slices.ContainsFunc(file.Services, func(other extract.ComposeService) bool {
		return slices.ContainsFunc(other.DependsOn, func(dependency extract.ComposeDependency) bool { return dependency.Service == service.Name })
	})
	return len(service.DependsOn) > 0 && !awaited
}

// AppReason is why the plan's main service was chosen, as the rules
// recorded it; empty for a plan they did not build from a compose file.
func AppReason(plan *ir.IR) string {
	app := plan.AppService()
	if app == nil {
		return ""
	}
	prefix, _, _ := strings.Cut(fmt.Sprintf(appClaim, app.Name, ""), ":")
	for _, evidence := range plan.Evidence {
		if reasons, found := strings.CutPrefix(evidence.Claim, prefix+": "); found {
			return reasons
		}
	}
	return ""
}
