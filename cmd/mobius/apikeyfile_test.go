package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/wonton/cli"

	"github.com/deepnoodle-ai/mobius/internal/authstore"
	"github.com/deepnoodle-ai/mobius/mobius"
)

// keyFileEnv isolates a test from the developer's own credentials: no
// MOBIUS_API_KEY or MOBIUS_API_KEY_FILE, an empty config directory, and
// MOBIUS_API_URL pointed at the test server. It returns the server's record
// of the Authorization header on each request.
func keyFileEnv(t *testing.T) (*httptest.Server, chan string) {
	t.Helper()
	unsetEnv(t, "MOBIUS_API_KEY")
	unsetEnv(t, apiKeyFileEnv)
	unsetEnv(t, "MOBIUS_PROFILE")
	t.Setenv("MOBIUS_CONFIG_DIR", t.TempDir())
	resetActiveAuth(t)
	seen := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MOBIUS_API_URL", srv.URL)
	return srv, seen
}

// replaceKeyFile writes the key the way Mobius Developer renews a token: a
// temporary file in the same directory, renamed over the old one.
func replaceKeyFile(t *testing.T, path, key string) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// saveOwnerProfile saves a profile that must never be used while the key
// file is set: for a coding agent it is the owner's own login.
func saveOwnerProfile(t *testing.T, apiURL string) {
	t.Helper()
	if err := authstore.Save(&authstore.Credential{
		Source: authstore.SourceBrowserLogin,
		APIURL: apiURL,
		Token:  "mbc_owner",
	}); err != nil {
		t.Fatal(err)
	}
}

func runAgentsList(t *testing.T, args ...string) *cli.TestResult {
	t.Helper()
	resetActiveAuth(t)
	return newApp().Test(t, cli.TestArgs(append([]string{"agents", "list"}, args...)...))
}

func nextAuth(t *testing.T, seen chan string) string {
	t.Helper()
	select {
	case got := <-seen:
		return got
	default:
		t.Fatal("server received no request")
		return ""
	}
}

func assertNoRequest(t *testing.T, seen chan string) {
	t.Helper()
	select {
	case got := <-seen:
		t.Fatalf("server received a request with Authorization %q, want none", got)
	default:
	}
}

// Use case 1: only the file is set. Calls use it; after the file is replaced,
// the next call uses the new token, and the saved profile is never used.
func TestAPIKeyFileIsReadAgainOnEachCall(t *testing.T) {
	srv, seen := keyFileEnv(t)
	saveOwnerProfile(t, srv.URL)
	path := filepath.Join(t.TempDir(), "token")
	replaceKeyFile(t, path, "mbat_first\n")
	t.Setenv(apiKeyFileEnv, path)

	if r := runAgentsList(t); !r.Success() {
		t.Fatalf("first call failed: %v\nstderr: %s", r.Err, r.Stderr)
	}
	if got := nextAuth(t, seen); got != "Bearer mbat_first" {
		t.Fatalf("first call Authorization = %q, want Bearer mbat_first", got)
	}

	replaceKeyFile(t, path, "mbat_renewed")
	if r := runAgentsList(t); !r.Success() {
		t.Fatalf("second call failed: %v\nstderr: %s", r.Err, r.Stderr)
	}
	if got := nextAuth(t, seen); got != "Bearer mbat_renewed" {
		t.Fatalf("second call Authorization = %q, want Bearer mbat_renewed", got)
	}
}

// A long-running command, such as `mobius worker`, sends the renewed token
// too: the client reads the file again before each request.
func TestAPIKeyFileIsReadAgainOnEachRequest(t *testing.T) {
	srv, seen := keyFileEnv(t)
	path := filepath.Join(t.TempDir(), "token")
	replaceKeyFile(t, path, "mbat_first")

	auth := &resolvedAuth{Source: authSourceKeyFile, KeyFile: path}
	client, err := mobius.NewClient(mobius.WithBaseURL(srv.URL), auth.apiKeyOption())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListAgents(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	replaceKeyFile(t, path, "mbat_renewed")
	if _, err := client.ListAgents(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if got := nextAuth(t, seen); got != "Bearer mbat_first" {
		t.Fatalf("first request Authorization = %q", got)
	}
	if got := nextAuth(t, seen); got != "Bearer mbat_renewed" {
		t.Fatalf("second request Authorization = %q", got)
	}

	// The file disappears: the next request fails and is not sent.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListAgents(context.Background(), nil); err == nil || !strings.Contains(err.Error(), apiKeyFileEnv) {
		t.Fatalf("request after removal: err = %v, want an error that names %s", err, apiKeyFileEnv)
	}
	assertNoRequest(t, seen)
}

// Use case 2: the file and MOBIUS_API_KEY are both set. The file wins.
func TestAPIKeyFileWinsOverAPIKeyEnv(t *testing.T) {
	_, seen := keyFileEnv(t)
	path := filepath.Join(t.TempDir(), "token")
	replaceKeyFile(t, path, "mbat_file")
	t.Setenv(apiKeyFileEnv, path)
	t.Setenv("MOBIUS_API_KEY", "mbat_env")

	if r := runAgentsList(t); !r.Success() {
		t.Fatalf("call failed: %v\nstderr: %s", r.Err, r.Stderr)
	}
	if got := nextAuth(t, seen); got != "Bearer mbat_file" {
		t.Fatalf("Authorization = %q, want Bearer mbat_file", got)
	}
}

// The --api-key flag on the command line still wins over the file, as it
// wins over MOBIUS_API_KEY today.
func TestAPIKeyFlagWinsOverAPIKeyFile(t *testing.T) {
	_, seen := keyFileEnv(t)
	path := filepath.Join(t.TempDir(), "token")
	replaceKeyFile(t, path, "mbat_file")
	t.Setenv(apiKeyFileEnv, path)

	if r := runAgentsList(t, "--api-key", "mbx_flag"); !r.Success() {
		t.Fatalf("call failed: %v\nstderr: %s", r.Err, r.Stderr)
	}
	if got := nextAuth(t, seen); got != "Bearer mbx_flag" {
		t.Fatalf("Authorization = %q, want Bearer mbx_flag", got)
	}
}

// Use case 3: the file cannot be used. The command fails with an error that
// names the variable, sends nothing, and never falls back to MOBIUS_API_KEY
// or the saved profile.
func TestAPIKeyFileErrorsNeverFallBack(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setup   func(t *testing.T, dir string) string
		wantErr string
	}{
		{
			name:    "missing",
			setup:   func(t *testing.T, dir string) string { return filepath.Join(dir, "token") },
			wantErr: "no such file or directory",
		},
		{
			name: "empty",
			setup: func(t *testing.T, dir string) string {
				p := filepath.Join(dir, "token")
				replaceKeyFile(t, p, " \n")
				return p
			},
			wantErr: "is empty",
		},
		{
			name:    "variable set but empty",
			setup:   func(t *testing.T, dir string) string { return "" },
			wantErr: "is set but empty",
		},
		{
			name: "two lines",
			setup: func(t *testing.T, dir string) string {
				p := filepath.Join(dir, "token")
				replaceKeyFile(t, p, "mbat_one\nmbat_two\n")
				return p
			},
			wantErr: "no spaces or line breaks",
		},
		{
			name:    "a key instead of a path",
			setup:   func(t *testing.T, dir string) string { return "mbx_SECRETVALUE123" },
			wantErr: "holds a key, not a file path",
		},
		{
			name:    "an agent token instead of a path",
			setup:   func(t *testing.T, dir string) string { return "mbat_SECRETVALUE123" },
			wantErr: "Put the key in MOBIUS_API_KEY instead",
		},
		{
			name:    "a key with surrounding whitespace instead of a path",
			setup:   func(t *testing.T, dir string) string { return " mbx_SECRETVALUE123\n" },
			wantErr: "holds a key, not a file path",
		},
		{
			name:    "a directory",
			setup:   func(t *testing.T, dir string) string { return dir },
			wantErr: "is a directory",
		},
		{
			name: "too large",
			setup: func(t *testing.T, dir string) string {
				p := filepath.Join(dir, "token")
				replaceKeyFile(t, p, strings.Repeat("a", maxAPIKeyFileBytes+1))
				return p
			},
			wantErr: "is larger than",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := keyFileEnv(t)
			saveOwnerProfile(t, srv.URL)
			t.Setenv("MOBIUS_API_KEY", "mbx_owner_env")
			t.Setenv(apiKeyFileEnv, tc.setup(t, t.TempDir()))

			r := runAgentsList(t)
			if r.Success() {
				t.Fatalf("call succeeded, want an error\nstdout: %s", r.Stdout)
			}
			msg := r.Err.Error()
			if !strings.Contains(msg, apiKeyFileEnv) || !strings.Contains(msg, tc.wantErr) {
				t.Fatalf("error = %q, want it to name %s and say %q", msg, apiKeyFileEnv, tc.wantErr)
			}
			if strings.Contains(msg, "mbat_one") || strings.Contains(msg, "SECRETVALUE") {
				t.Fatalf("error leaks a key: %q", msg)
			}
			assertNoRequest(t, seen)
		})
	}
}

// Use case 4: neither is set. MOBIUS_API_KEY and then the saved profile work
// as before.
func TestNoAPIKeyFileKeepsTodaysOrder(t *testing.T) {
	srv, seen := keyFileEnv(t)
	saveOwnerProfile(t, srv.URL)

	if r := runAgentsList(t); !r.Success() {
		t.Fatalf("profile call failed: %v\nstderr: %s", r.Err, r.Stderr)
	}
	if got := nextAuth(t, seen); got != "Bearer mbc_owner" {
		t.Fatalf("profile call Authorization = %q, want Bearer mbc_owner", got)
	}

	t.Setenv("MOBIUS_API_KEY", "mbx_env")
	if r := runAgentsList(t); !r.Success() {
		t.Fatalf("env call failed: %v\nstderr: %s", r.Err, r.Stderr)
	}
	if got := nextAuth(t, seen); got != "Bearer mbx_env" {
		t.Fatalf("env call Authorization = %q, want Bearer mbx_env", got)
	}
}

// `mobius auth status` names the variable and the path, verifies the key,
// and never prints it.
func TestAuthStatusReportsAPIKeyFile(t *testing.T) {
	srv, seen := keyFileEnv(t)
	path := filepath.Join(t.TempDir(), "token")
	replaceKeyFile(t, path, "mbat_secret_value")
	t.Setenv(apiKeyFileEnv, path)

	r := newApp().Test(t, cli.TestArgs("auth", "status"))
	if !r.Success() {
		t.Fatalf("auth status failed: %v\nstderr: %s", r.Err, r.Stderr)
	}
	for _, want := range []string{
		"API URL: " + srv.URL,
		"Auth source: MOBIUS_API_KEY_FILE (" + path + ")",
		"Authenticated: yes (API key file verified)",
	} {
		if !strings.Contains(r.Stdout, want) {
			t.Fatalf("stdout missing %q:\n%s", want, r.Stdout)
		}
	}
	if strings.Contains(r.Stdout+r.Stderr, "mbat_secret_value") {
		t.Fatalf("auth status printed the key:\n%s%s", r.Stdout, r.Stderr)
	}
	if got := nextAuth(t, seen); got != "Bearer mbat_secret_value" {
		t.Fatalf("probe Authorization = %q", got)
	}
}

func TestAuthStatusReportsUnusableAPIKeyFile(t *testing.T) {
	_, seen := keyFileEnv(t)
	t.Setenv("MOBIUS_API_KEY", "mbx_env")
	path := filepath.Join(t.TempDir(), "token")
	t.Setenv(apiKeyFileEnv, path)

	r := newApp().Test(t, cli.TestArgs("auth", "status"))
	if !r.Success() {
		t.Fatalf("auth status failed: %v\nstderr: %s", r.Err, r.Stderr)
	}
	if !strings.Contains(r.Stdout, "Auth source: MOBIUS_API_KEY_FILE ("+path+")") {
		t.Fatalf("stdout missing key file source:\n%s", r.Stdout)
	}
	if !strings.Contains(r.Stdout, "Authenticated: no (MOBIUS_API_KEY_FILE: open "+path+": no such file or directory)") {
		t.Fatalf("stdout missing the key file error:\n%s", r.Stdout)
	}
	assertNoRequest(t, seen)
}

// A key put in MOBIUS_API_KEY_FILE by mistake is never echoed by `mobius auth
// status`.
func TestAuthStatusHidesAKeyInAPIKeyFile(t *testing.T) {
	for _, value := range []string{"mbx_SECRETVALUE123", "  mbx_SECRETVALUE123\n"} {
		t.Run(strconv.Quote(value), func(t *testing.T) {
			_, seen := keyFileEnv(t)
			t.Setenv(apiKeyFileEnv, value)

			r := newApp().Test(t, cli.TestArgs("auth", "status"))
			if !r.Success() {
				t.Fatalf("auth status failed: %v\nstderr: %s", r.Err, r.Stderr)
			}
			if strings.Contains(r.Stdout+r.Stderr, "SECRETVALUE") {
				t.Fatalf("auth status printed the key:\n%s%s", r.Stdout, r.Stderr)
			}
			for _, want := range []string{
				"Auth source: MOBIUS_API_KEY_FILE (hidden: the value looks like a key)",
				"Authenticated: no (MOBIUS_API_KEY_FILE holds a key, not a file path. Put the key in MOBIUS_API_KEY instead)",
			} {
				if !strings.Contains(r.Stdout, want) {
					t.Fatalf("stdout missing %q:\n%s", want, r.Stdout)
				}
			}
			assertNoRequest(t, seen)
		})
	}
}

func TestValueLooksLikeKey(t *testing.T) {
	for value, want := range map[string]bool{
		"mbx_abc":                 true,
		"mbat_abc":                true,
		"mber_abc":                true,
		" mbx_abc":                true,
		"\tmbat_abc\n":            true,
		"/run/mobius/token/token": false,
		"./mbx_abc":               false,
		"tokens/mbat_abc":         false,
		"token":                   false,
		"mobius_token":            false,
	} {
		if got := valueLooksLikeKey(value); got != want {
			t.Errorf("valueLooksLikeKey(%q) = %v, want %v", value, got, want)
		}
	}
}
