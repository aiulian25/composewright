package doctor

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiulian25/composewright/internal/sandbox"
)

// TestCheckHost: the host is asked which networks exist and what runs; a
// network the stack joins that is not there, and the containers of a
// stack of its name, are reported; a sandbox run of that name is not.
func TestCheckHost(t *testing.T) {
	var asked []string
	run := func(_ context.Context, _ string, _ io.Writer, arguments ...string) ([]byte, []byte, error) {
		command := strings.Join(arguments, " ")
		asked = append(asked, command)
		if strings.HasPrefix(command, "network ls") {
			return []byte("bridge\nnpm_default\n"), nil, nil
		}
		return []byte(`{"Names":"miniflux-app-1","Image":"miniflux/miniflux","Networks":"npm_default","Labels":"com.docker.compose.project=miniflux"}` + "\n" +
			`{"Names":"miniflux-db-1","Image":"postgres","Networks":"miniflux_default","Labels":"com.docker.compose.project=miniflux"}` + "\n" +
			`{"Names":"cw-miniflux-app-1","Image":"miniflux/miniflux","Networks":"x","Labels":"com.docker.compose.project=miniflux,io.composewright.sandbox=cw-miniflux"}` + "\n" +
			`{"Names":"other","Image":"nginx","Networks":"bridge","Labels":"com.docker.compose.project=other"}`), nil, nil
	}
	limits, _ := sandbox.ParseLimits("1g", 1, 128)
	docker := sandbox.New(run, limits, time.Minute, "policy", t.TempDir())
	check, err := CheckHost(context.Background(), docker, []string{"npm_default", "traefik"}, "miniflux")
	if err != nil || !slices.Equal(check.MissingNetworks, []string{"traefik"}) || !slices.Equal(check.Running, []string{"miniflux-app-1", "miniflux-db-1"}) {
		t.Fatalf("the check: %+v %v", check, err)
	}
	for _, command := range asked {
		if !strings.HasPrefix(command, "network ls") && !strings.HasPrefix(command, "ps") {
			t.Fatalf("the check ran %q", command)
		}
	}
	if quiet, err := CheckHost(context.Background(), docker, nil, "unknown"); err != nil || len(quiet.MissingNetworks) != 0 || len(quiet.Running) != 0 {
		t.Fatalf("a stack that is not there: %+v %v", quiet, err)
	}
}
