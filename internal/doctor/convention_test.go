package doctor

import (
	"slices"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/sandbox"
)

func stackContainer(project, directory string, change func(*sandbox.StackContainer)) sandbox.StackContainer {
	container := sandbox.StackContainer{Name: project + "-app-1", Image: "example/" + project, Project: project, Directory: directory}
	if change != nil {
		change(&container)
	}
	return container
}

func proposalOf(t *testing.T, convention Convention, key string) Proposal {
	t.Helper()
	proposal, found := convention.Proposal(key)
	if !found {
		t.Fatalf("no proposal for %s in %+v", key, convention.Proposals)
	}
	return proposal
}

// TestConventionOfAHomeServer: stacks kept the usual way, each in its own
// folder under one root with its data beside its compose file, give that
// root, layout, owner and time zone, with how many stacks say so; the one
// that does otherwise is listed as an exception.
func TestConventionOfAHomeServer(t *testing.T) {
	const root = "/home/iulian/docker"
	usual := func(project string) sandbox.StackContainer {
		return stackContainer(project, root+"/"+project, func(container *sandbox.StackContainer) {
			container.PUID, container.PGID, container.TimeZone = "1000", "1000", "Europe/London"
			container.Binds = []sandbox.Mount{{Source: root + "/" + project + "/config", Target: "/config"}, {Source: "/mnt/media", Target: "/media"},
				{Source: "/var/run/docker.sock", Target: "/var/run/docker.sock"}, {Source: "/etc/localtime", Target: "/etc/localtime"}}
			container.Addresses = []string{"0.0.0.0", "::"}
		})
	}
	containers := []sandbox.StackContainer{usual("jellyfin"), usual("sonarr"), usual("radarr"),
		stackContainer("vault", "/opt/vault", func(container *sandbox.StackContainer) {
			container.PUID, container.PGID, container.NamedVolumes = "568", "568", 1
		}),
		{Name: "watchtower", Image: "containrrr/watchtower"}}
	convention := conventionOf(containers, Habits{Network: FoundNetwork{Network: "npm_default", Kind: "proxy", Provider: "npm", Proxy: "Nginx Proxy Manager"}, NetworkApps: 3})
	want := map[string]string{KeyStorageStyle: "bind", KeyBasePath: root, KeyLayout: "{base}/{project}/{volume}", KeySaveDir: "{base}/{project}",
		KeyOwner: "1000:1000", KeyPUID: "1000", KeyPGID: "1000", KeyTimeZone: "Europe/London", KeyNetworks: "npm_default"}
	for key, value := range want {
		if proposal := proposalOf(t, convention, key); proposal.Value != value || proposal.Evidence == "" {
			t.Errorf("%s: %q (%s), want %q", key, proposal.Value, proposal.Evidence, value)
		}
	}
	if len(convention.Proposals) != len(want) || convention.Stacks != 5 {
		t.Fatalf("%d proposals from %d stacks: %+v", len(convention.Proposals), convention.Stacks, convention.Proposals)
	}
	basePath := proposalOf(t, convention, KeyBasePath)
	if basePath.Confidence != ConfidenceMedium || !strings.Contains(basePath.Evidence, "3 of 4") || len(basePath.Alternatives) != 1 || basePath.Alternatives[0] != (Alternative{Value: "/opt", Stacks: 1}) {
		t.Fatalf("the root: %+v", basePath)
	}
	if owner := proposalOf(t, convention, KeyOwner); owner.Confidence != ConfidenceMedium || len(owner.Alternatives) != 1 || owner.Alternatives[0].Value != "568:568" {
		t.Fatalf("the owner: %+v", owner)
	}
	if puid := proposalOf(t, convention, KeyPUID); puid.Alternatives[0].Value != "568" {
		t.Fatalf("PUID alternatives: %+v", puid.Alternatives)
	}
	if layout := proposalOf(t, convention, KeyLayout); layout.Confidence != ConfidenceHigh || len(layout.Alternatives) != 0 {
		t.Fatalf("the layout: %+v", layout)
	}
	for _, exception := range []string{"vault was started from /opt/vault, outside " + root, "vault-app-1 runs as 568:568"} {
		if !slices.Contains(convention.Exceptions, exception) {
			t.Errorf("exceptions lack %q: %v", exception, convention.Exceptions)
		}
	}
	for _, observation := range []string{"/mnt/media is mounted by 3 stacks (jellyfin, radarr, sonarr)", "3 of 5 stacks publish a port on every interface, 0 on this machine only, 2 publish none"} {
		if !slices.Contains(convention.Observations, observation) {
			t.Errorf("observations lack %q: %v", observation, convention.Observations)
		}
	}
	keys := make([]string, 0, len(convention.Proposals))
	for _, proposal := range convention.Proposals {
		keys = append(keys, proposal.Key)
	}
	if !slices.IsSortedFunc(keys, func(first, second string) int { return proposalOrder(first) - proposalOrder(second) }) {
		t.Fatalf("proposals out of order: %v", keys)
	}
}

// TestConventionOffersChoicesWhenStacksDisagree: with stacks split between
// two ways, the commonest is proposed at low or medium confidence and the
// other is offered beside it, never dropped.
func TestConventionOffersChoicesWhenStacksDisagree(t *testing.T) {
	data := func(project, layout string) sandbox.StackContainer {
		return stackContainer(project, "/srv/stacks/"+project, func(container *sandbox.StackContainer) {
			source := map[string]string{"nested": "/srv/stacks/" + project + "/data/db", "flat": "/srv/stacks/" + project + "/db", "apart": "/mnt/appdata/" + project + "/db"}[layout]
			container.Binds = []sandbox.Mount{{Source: source, Target: "/var/lib/db"}}
		})
	}
	convention := conventionOf([]sandbox.StackContainer{data("a", "nested"), data("b", "nested"), data("c", "flat"), data("d", "apart")}, Habits{})
	layout := proposalOf(t, convention, KeyLayout)
	if layout.Value != "{base}/{project}/data/{volume}" || layout.Confidence != ConfidenceMedium {
		t.Fatalf("the layout: %+v", layout)
	}
	offered := []Alternative{{Value: "/mnt/appdata/{project}/{volume}", Stacks: 1}, {Value: "{base}/{project}/{volume}", Stacks: 1}}
	if !slices.Equal(layout.Alternatives, offered) {
		t.Fatalf("alternatives %+v, want %+v", layout.Alternatives, offered)
	}
	split := conventionOf([]sandbox.StackContainer{
		stackContainer("a", "/srv/a", func(container *sandbox.StackContainer) { container.TimeZone = "Europe/London" }),
		stackContainer("b", "/srv/b", func(container *sandbox.StackContainer) { container.TimeZone = "Europe/Bucharest" })}, Habits{})
	if zone := proposalOf(t, split, KeyTimeZone); zone.Confidence != ConfidenceLow || len(zone.Alternatives) != 1 {
		t.Fatalf("a time zone two stacks disagree on: %+v", zone)
	}
}

// TestConventionOfOtherHosts: named volumes only give volumes and no
// layout; containers told which user to run as, with no PUID, give the
// owner alone; a host with nothing running proposes nothing.
func TestConventionOfOtherHosts(t *testing.T) {
	volumes := conventionOf([]sandbox.StackContainer{
		stackContainer("a", "/srv/a", func(container *sandbox.StackContainer) { container.NamedVolumes, container.User = 2, "1001:1001" }),
		stackContainer("b", "/srv/b", func(container *sandbox.StackContainer) { container.NamedVolumes, container.User = 1, "1001:1001" }),
		stackContainer("c", "/srv/c", func(container *sandbox.StackContainer) { container.User = "postgres" })}, Habits{})
	if style := proposalOf(t, volumes, KeyStorageStyle); style.Value != "volumes" || style.Confidence != ConfidenceHigh {
		t.Fatalf("the style: %+v", style)
	}
	if _, found := volumes.Proposal(KeyLayout); found {
		t.Fatal("a layout was proposed for named volumes")
	}
	if owner := proposalOf(t, volumes, KeyOwner); owner.Value != "1001:1001" || !strings.Contains(owner.Evidence, "none sets PUID") {
		t.Fatalf("the owner: %+v", owner)
	}
	if _, found := volumes.Proposal(KeyPUID); found {
		t.Fatal("PUID was proposed though no container sets it")
	}
	if empty := conventionOf(nil, Habits{}); len(empty.Proposals) != 0 || len(empty.Observations) != 0 || empty.Stacks != 0 {
		t.Fatalf("an empty host: %+v", empty)
	}
}
