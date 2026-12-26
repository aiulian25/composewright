package cli

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHealthcheck: a server that answers, even with a redirect it is not
// followed along, is healthy; a server error, or nothing listening, is not;
// an address on another machine is never asked.
func TestHealthcheck(t *testing.T) {
	status := http.StatusSeeOther
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != healthPath {
			t.Errorf("asked for %s", request.URL.Path)
		}
		writer.Header().Set("Location", "http://127.0.0.1:1/setup")
		writer.WriteHeader(status)
	}))
	address := strings.TrimPrefix(server.URL, "http://")
	environment := isolate(t)
	for name, testCase := range map[string]struct {
		status int
		want   int
	}{"redirect to setup": {http.StatusSeeOther, exitOK}, "sign-in page": {http.StatusOK, exitOK}, "server error": {http.StatusInternalServerError, exitFailure}} {
		status = testCase.status
		if result := run(t, environment, "healthcheck", "--address", address); result.code != testCase.want {
			t.Errorf("%s: %+v", name, result)
		}
	}
	server.Close()
	if result := run(t, environment, "healthcheck", "--address", address); result.code != exitFailure {
		t.Fatalf("nothing listening: %+v", result)
	}
	for _, elsewhere := range []string{"192.168.1.5:8484", "example.com:80", "nonsense"} {
		if result := run(t, environment, "healthcheck", "--address", elsewhere); result.code != exitFailure || !strings.Contains(result.stderr, "not on this machine") {
			t.Errorf("%s was asked: %+v", elsewhere, result)
		}
	}
	_, port, _ := net.SplitHostPort(address)
	for listen, want := range map[string]string{"0.0.0.0:" + port: "127.0.0.1:" + port, "[::]:" + port: "127.0.0.1:" + port, ":" + port: "127.0.0.1:" + port,
		"192.168.1.5:" + port: "192.168.1.5:" + port, "nonsense": "nonsense"} {
		if got := healthAddress(listen); got != want {
			t.Errorf("healthAddress(%q) = %q, want %q", listen, got, want)
		}
	}
}
