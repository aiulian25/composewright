package cli

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/aiulian25/composewright/internal/config"
)

const (
	healthAddressFlag = "address"
	healthPath        = "/login"
	healthTimeout     = 3 * time.Second
	unhealthyStatus   = "the web UI at %s answered %s"
	loopbackHost      = "127.0.0.1"
	localhostName     = "localhost"
	notThisMachine    = "--address %q is not on this machine: healthcheck only asks a loopback address"
)

func (application *app) healthcheckCommand() *cobra.Command {
	address := healthAddress(config.Default().Listen)
	command := &cobra.Command{
		Use:   "healthcheck",
		Short: "Check that the web UI answers",
		Long: `Ask the running web UI for its sign-in page and exit 0 when it answers,
1 when it does not or answers with a server error. It reads no configuration
and only ever asks this machine: an address that is not loopback is refused.
The container image runs it as its health check, since the image has no shell
or curl.`,
		Example: "  composewright healthcheck\n  composewright healthcheck --address 127.0.0.1:9000",
		Args:    cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			return checkHealth(command.Context(), address)
		},
	}
	command.Flags().StringVar(&address, healthAddressFlag, address, "host:port the web UI listens on")
	return command
}

// healthAddress is where a server listening on listen is reached from its
// own machine: a server on every address answers on loopback.
func healthAddress(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = loopbackHost
	}
	return net.JoinHostPort(host, port)
}

// onThisMachine reports whether address names a loopback host.
func onThisMachine(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == localhostName || ip != nil && ip.IsLoopback()
}

// checkHealth asks for the sign-in page without following where it leads:
// a redirect to the setup page is a server that answers.
func checkHealth(ctx context.Context, address string) error {
	target := healthAddress(address)
	if !onThisMachine(target) {
		return fmt.Errorf(notThisMachine, address)
	}
	// The one client outside the egress guard: it can only reach loopback,
	// which the guard exists to keep the rest of the program away from.
	client := &http.Client{Timeout: healthTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }} //nolint:forbidigo // loopback only, checked above
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+target+healthPath, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= http.StatusInternalServerError {
		return fmt.Errorf(unhealthyStatus, address, response.Status)
	}
	return nil
}
