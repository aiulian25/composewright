package redact

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestIsSecretName(t *testing.T) {
	cases := map[string]bool{
		"POSTGRES_PASSWORD": true, "ADMIN_TOKEN": true, "SECRET_KEY_BASE": true, "OPENAI_API_KEY": true,
		"SMTP_PASS": true, "api_key": true, "llm.apikey": true, "JWT_SECRET": true, "DB_PWD": true,
		"KEYCLOAK_URL": false, "MONKEY": false, "BASE_URL": false, "SIGNUPS_ALLOWED": false,
		"PASSENGER_COUNT": false, "TZ": false, "DATABASE_URL": false, "variable": false,
	}
	for name, want := range cases {
		if got := IsSecretName(name); got != want {
			t.Errorf("IsSecretName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestText(t *testing.T) {
	cases := []struct{ input, want string }{
		{"POSTGRES_PASSWORD=secret", "POSTGRES_PASSWORD=" + Mask},
		{"  - ADMIN_PASSWORD=test123", "  - ADMIN_PASSWORD=" + Mask},
		{"POSTGRES_PASSWORD: ${POSTGRES_PASSWORD}", "POSTGRES_PASSWORD: ${POSTGRES_PASSWORD}"},
		{`"api_key": "sk-123456"`, `"api_key": ` + Mask},
		{"DATABASE_URL=postgres://miniflux:secret@db/miniflux", "DATABASE_URL=postgres://miniflux:" + Mask + "@db/miniflux"},
		{"connect to postgres://miniflux:secret@db/miniflux now", "connect to postgres://miniflux:" + Mask + "@db/miniflux now"},
		{"Authorization: Bearer abcdefghijklmnop", "Authorization: Bearer " + Mask},
		{"BASE_URL=http://localhost:8080", "BASE_URL=" + Mask},
		{"RUN_MIGRATIONS=1", "RUN_MIGRATIONS=1"},
		{"level=INFO msg=started listen=0.0.0.0:8080", "level=INFO msg=started listen=0.0.0.0:8080"},
		{"TOKEN=", "TOKEN="},
		{"-----BEGIN RSA PRIVATE KEY-----\nMIIabc\n-----END RSA PRIVATE KEY-----", privateKeyMask},
	}
	for _, testCase := range cases {
		if got := Text(testCase.input); got != testCase.want {
			t.Errorf("Text(%q)\n got  %q\n want %q", testCase.input, got, testCase.want)
		}
	}
}

func TestValuesLongestFirst(t *testing.T) {
	got := Values("pw=abcdef1234 short=abcd x=ab", []string{"abcd", "abcdef1234", "ab"})
	want := "pw=" + Mask + " short=" + Mask + " x=ab"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestHandlerMasksSecrets(t *testing.T) {
	var buffer bytes.Buffer
	logger := slog.New(NewHandler(slog.NewTextHandler(&buffer, nil)))
	logger.With(slog.String("token", "ghp_123456789")).Info("fetch",
		slog.String("password", "hunter2"),
		slog.String("stderr", "ADMIN_PASSWORD=hunter3"),
		slog.Any("error", errors.New("dial postgres://u:hunter4@db")),
		slog.Group("request", slog.String("api_key", "sk-hunter5"), slog.String("host", "api.github.com")),
	)
	output := buffer.String()
	for _, leaked := range []string{"ghp_123456789", "hunter2", "hunter3", "hunter4", "hunter5"} {
		if strings.Contains(output, leaked) {
			t.Fatalf("secret %q leaked: %s", leaked, output)
		}
	}
	if !strings.Contains(output, "api.github.com") {
		t.Fatalf("non-secret attribute lost: %s", output)
	}
}

// TestMaskerNumbersSecrets: equal secrets get the same mask wherever they
// are, others another one, and a short one the bare mask.
func TestMaskerNumbersSecrets(t *testing.T) {
	masker := NewMasker()
	got := []string{
		masker.Value("DB_PASSWORD", "hunter22"),
		masker.Value("DATABASE_URL", "postgres://app:hunter22@db/app"),
		masker.Value("SECRET_KEY", "other-secret"),
		masker.Value("DB_PASSWORD", "${DB_PASSWORD:-hunter22}"),
		masker.Value("API_KEY", "abc"),
		masker.Value("DB_PASSWORD", "<redacted-1>"),
	}
	want := []string{"<redacted-1>", "postgres://app:<redacted-1>@db/app", "<redacted-2>", "${DB_PASSWORD:-<redacted-1>}", Mask, "<redacted-1>"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if text := Text(`ROCKET_TLS={certs="/path/to/certs.pem",key="/path/to/key.pem"}`); strings.Contains(text, Mask) {
		t.Fatalf("a file path was masked: %s", text)
	}
	if text := Text("dial postgres://u:" + got[0] + "@db"); text != "dial postgres://u:<redacted-1>@db" {
		t.Fatalf("a numbered mask was masked again: %s", text)
	}
}

// TestMaskerMasksAFallbackSecret: under a key that does not sound secret, a
// fallback for a secret variable is masked as the variable's default is, in
// the - and the :- form.
func TestMaskerMasksAFallbackSecret(t *testing.T) {
	masker := NewMasker()
	defaultMask := masker.Value("DB_PASSWORD", "hunter22secret")
	for _, form := range []string{"-", ":-"} {
		got := masker.Value("APP_DATABASE", "${DB_PASSWORD"+form+"hunter22secret}")
		if want := "${DB_PASSWORD" + form + defaultMask + "}"; got != want {
			t.Errorf("%s form: got %q, want %q", form, got, want)
		}
	}
}

// TestReferencesKeepNoSecretDefault: a value that only refers to other
// variables stays useful, but a default or alternative it gives a secret is
// a value and is masked, nested or not; literal text, an escaped $$
// included, makes it a value, and a ${VAR:?message} keeps its message.
func TestReferencesKeepNoSecretDefault(t *testing.T) {
	cases := []struct{ name, value, want string }{
		{"DB_PASSWORD", "${POSTGRES_PASSWORD}", "${POSTGRES_PASSWORD}"},
		{"DB_PASSWORD", "${PG:-hunter2}", "${PG:-" + Mask + "}"},
		{"DB_PASSWORD", "${PG:+hunter2}", "${PG:+" + Mask + "}"},
		{"DB_PASSWORD", "${A:-${B:-hunter2}}", "${A:-${B:-" + Mask + "}}"},
		{"DB_PASSWORD", "$hunter2x", Mask},
		{"DB_PASSWORD", "---", Mask},
		{"DB_PASSWORD", "${A:-literal${B}}", "${A:-" + Mask + "${B}}"},
		{"DB_HOST", "$DB_HOST_NAME", "$DB_HOST_NAME"},
		{"DB_PASSWORD", "$$hunter2", Mask},
		{"DB_PASSWORD", "${PG}hunter2", Mask},
		{"DB_PASSWORD", "${PG:?set the password}", "${PG:?set the password}"},
		{"PG", "${DB_PASSWORD:-hunter2}", "${DB_PASSWORD:-" + Mask + "}"},
		{"PG", "${DB_PASSWORD:-${B:-hunter2}}", "${DB_PASSWORD:-${B:-" + Mask + "}}"},
		{"DATABASE_HOST", "${HOST}:${PORT:-5432}", "${HOST}:${PORT:-5432}"},
	}
	for _, test := range cases {
		if got := Value(test.name, test.value); got != test.want {
			t.Errorf("Value(%s, %q) = %q, want %q", test.name, test.value, got, test.want)
		}
	}
	if got := Secret("${HOST:-hunter2}"); got != "${HOST:-"+Mask+"}" {
		t.Errorf("Secret kept a default: %q", got)
	}
	text := Text("export POSTGRES_PASSWORD=${PG:-hunter2} TOKEN=$$s3cret DATABASE_HOST=${HOST}")
	if strings.Contains(text, "hunter2") || strings.Contains(text, "s3cret") || !strings.Contains(text, "DATABASE_HOST=${HOST}") {
		t.Errorf("Text: %q", text)
	}
}

// TestSecretsThatLookLikeReferencesAreMasked: a password that starts with a
// dollar sign reads as a bare variable reference, so for a secret only the
// braced form is kept; and the client and URL spellings of a credential that
// carry no name are masked too, while a uid and a path in a folder stay.
func TestSecretsThatLookLikeReferencesAreMasked(t *testing.T) {
	masked := []string{
		"POSTGRES_PASSWORD=$uperSecret1", "API_TOKEN=$Tr0ub4dor", "SECRET_KEY=$abc$def$ghi", "PASSWORD=./Hunter2.Hunter2",
		"curl -u admin:Hunter2Hunter2 http://localhost", "app --password Hunter2Hunter2", "redis://:Hunter2Hunter2@cache:6379",
		"Authorization: Basic YWRtaW46SHVudGVyMkh1bnRlcjI=",
	}
	for _, text := range masked {
		if got := Text(text); got == text || !strings.Contains(got, Mask) {
			t.Errorf("Text(%q) = %q, not masked", text, got)
		}
	}
	kept := []string{"POSTGRES_PASSWORD=${PG_PASSWORD}", "DATABASE_URL=$DB_URL", "docker run -u 1000:1000 app", "TLS_KEY=/etc/ssl/private/app.pem",
		"app --password ${APP_PASSWORD}"}
	for _, text := range kept {
		if got := Text(text); got != text {
			t.Errorf("Text(%q) = %q, want it kept", text, got)
		}
	}
	if got := Secret("$uperSecret1"); got != Mask {
		t.Errorf("Secret kept a dollar-led password: %q", got)
	}
}

// TestDeepNestingIsReadInLinearTime: a value nested tens of thousands deep,
// as a hostile README can hold, is redacted in time that grows with its
// size, not with the square of its depth: four times the depth takes far
// less than sixteen times as long.
func TestDeepNestingIsReadInLinearTime(t *testing.T) {
	redact := func(depth int) time.Duration {
		value := "PASSWORD=" + strings.Repeat("${A:-", depth) + "x" + strings.Repeat("}", depth)
		started := time.Now()
		Text(value)
		Value("NOTE", value)
		return time.Since(started)
	}
	const depth, factor = 4_000, 4
	redact(depth)
	shallow, deep := redact(depth), redact(depth*factor)
	if deep > shallow*factor*linearSlack {
		t.Fatalf("depth %d took %v and depth %d took %v: more than linear", depth, shallow, depth*factor, deep)
	}
}

// linearSlack is how far above a straight line a timing may fall before it
// is read as quadratic, which would be factor times more again.
const linearSlack = 2
