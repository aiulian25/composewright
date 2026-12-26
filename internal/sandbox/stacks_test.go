package sandbox

import (
	"strings"
	"testing"
)

// TestParseStacks: of each container only its name, image, Compose
// project and folder, user, mounts, networks, published addresses and the
// three variables are kept; a sandbox run is left out.
func TestParseStacks(t *testing.T) {
	output := `{"name":"/jellyfin","image":"jellyfin/jellyfin:latest","project":"jellyfin","directory":"/home/me/docker/jellyfin","sandbox":"","user":"1000:1000",` +
		`"mounts":[{"type":"bind","source":"/home/me/docker/jellyfin/config","target":"/config"},{"type":"volume","source":"/var/lib/docker/volumes/cache/_data","target":"/cache"},null],` +
		`"networks":["npm_default",null],"addresses":["0.0.0.0","::",null],"env":["PUID=1000","PGID=1000","TZ=Europe/London",null]}
{"name":"/cw-test-app-1","image":"nginx","project":"cw-test","directory":"/data/projects/test","sandbox":"cw-test","user":"","mounts":[null],"networks":[null],"addresses":[null],"env":[null]}
{"name":"/plain","image":"redis","project":"","directory":"","sandbox":"","user":"","mounts":[null],"networks":["bridge",null],"addresses":[null],"env":[null]}
`
	containers, err := parseStacks([]byte(output))
	if err != nil || len(containers) != 2 {
		t.Fatalf("%d containers, %v", len(containers), err)
	}
	first := containers[0]
	if first.Name != "jellyfin" || first.Project != "jellyfin" || first.Directory != "/home/me/docker/jellyfin" || first.User != "1000:1000" ||
		first.PUID != "1000" || first.PGID != "1000" || first.TimeZone != "Europe/London" || first.NamedVolumes != 1 ||
		len(first.Binds) != 1 || first.Binds[0] != (Mount{Source: "/home/me/docker/jellyfin/config", Target: "/config"}) ||
		strings.Join(first.Networks, ",") != "npm_default" || strings.Join(first.Addresses, ",") != "0.0.0.0,::" {
		t.Fatalf("the first container: %+v", first)
	}
	if plain := containers[1]; plain.Name != "plain" || plain.Project != "" || len(plain.Binds) != 0 || plain.PUID != "" {
		t.Fatalf("the plain container: %+v", plain)
	}
	if _, err := parseStacks([]byte("not json\n")); err == nil {
		t.Fatal("unexpected output was accepted")
	}
	for _, kept := range []string{"PUID", "PGID", "TZ"} {
		if !strings.Contains(stackFormat, `"`+kept+`"`) {
			t.Fatalf("the format no longer reads %s", kept)
		}
	}
	if strings.Contains(stackFormat, "json .Config.Env") {
		t.Fatal("the format prints the whole environment")
	}
}
