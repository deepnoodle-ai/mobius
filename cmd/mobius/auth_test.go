package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/deepnoodle-ai/wonton/cli"

	"github.com/deepnoodle-ai/mobius/internal/authstore"
)

func TestAuthStatusReportsSavedCredentialAfterInjection(t *testing.T) {
	unsetEnv(t, "MOBIUS_API_KEY")
	unsetEnv(t, "MOBIUS_API_URL")
	t.Setenv("MOBIUS_CONFIG_DIR", t.TempDir())
	resetActiveAuth(t)
	srv := newAuthProbeServer(t, "mbc_saved", "/v1/orgs/current", http.StatusOK)
	defer srv.Close()

	err := authstore.Save(&authstore.Credential{
		Source:       authstore.SourceBrowserLogin,
		APIURL:       srv.URL,
		Token:        "mbc_saved",
		CredentialID: "cred_123",
		OrgName:      "Example Org",
		UserEmail:    "user@example.invalid",
	})
	if err != nil {
		t.Fatalf("save credential: %v", err)
	}

	result := newApp().Test(t, cli.TestArgs("auth", "status"))
	if !result.Success() {
		t.Fatalf("auth status failed: %v\nstderr: %s", result.Err, result.Stderr)
	}
	if !strings.Contains(result.Stdout, "API URL: "+srv.URL) {
		t.Fatalf("stdout missing saved API URL:\n%s", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "Auth source: saved profile") {
		t.Fatalf("stdout missing saved credential source:\n%s", result.Stdout)
	}
	if strings.Contains(result.Stdout, "MOBIUS_API_KEY environment variable") {
		t.Fatalf("stdout incorrectly reported synthetic env var:\n%s", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "Auth check: GET /v1/orgs/current -> HTTP 200") {
		t.Fatalf("stdout missing auth check:\n%s", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "Authenticated: yes (browser-based CLI credential verified)") {
		t.Fatalf("stdout missing browser credential auth status:\n%s", result.Stdout)
	}
}

func TestAuthStatusReportsRealAPIKeyEnv(t *testing.T) {
	srv := newAuthProbeServer(t, "mbx_env", "/v1/orgs/current", http.StatusOK)
	defer srv.Close()
	t.Setenv("MOBIUS_API_KEY", "mbx_env")
	t.Setenv("MOBIUS_API_URL", srv.URL)
	t.Setenv("MOBIUS_CONFIG_DIR", t.TempDir())
	resetActiveAuth(t)

	err := authstore.Save(&authstore.Credential{
		Source: authstore.SourceBrowserLogin,
		APIURL: "https://saved.example.invalid",
		Token:  "mbx_saved",
	})
	if err != nil {
		t.Fatalf("save credential: %v", err)
	}

	result := newApp().Test(t, cli.TestArgs("auth", "status"))
	if !result.Success() {
		t.Fatalf("auth status failed: %v\nstderr: %s", result.Err, result.Stderr)
	}
	if !strings.Contains(result.Stdout, "API URL: "+srv.URL) {
		t.Fatalf("stdout missing env API URL:\n%s", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "Auth source: MOBIUS_API_KEY environment variable") {
		t.Fatalf("stdout missing env auth source:\n%s", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "Auth check: GET /v1/orgs/current -> HTTP 200") {
		t.Fatalf("stdout missing auth check:\n%s", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "Authenticated: yes (raw API key verified)") {
		t.Fatalf("stdout missing raw API key auth status:\n%s", result.Stdout)
	}
}

func TestAuthStatusReportsRejectedCredential(t *testing.T) {
	srv := newAuthProbeServer(t, "mbx_env", "/v1/orgs/current", http.StatusUnauthorized)
	defer srv.Close()
	t.Setenv("MOBIUS_API_KEY", "mbx_env")
	t.Setenv("MOBIUS_API_URL", srv.URL)
	t.Setenv("MOBIUS_CONFIG_DIR", t.TempDir())
	resetActiveAuth(t)

	result := newApp().Test(t, cli.TestArgs("auth", "status"))
	if !result.Success() {
		t.Fatalf("auth status failed: %v\nstderr: %s", result.Err, result.Stderr)
	}
	if !strings.Contains(result.Stdout, "Auth check: GET /v1/orgs/current -> HTTP 401") {
		t.Fatalf("stdout missing rejected auth check:\n%s", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "Authenticated: no (raw API key rejected)") {
		t.Fatalf("stdout missing rejected auth status:\n%s", result.Stdout)
	}
}

func TestAuthStatusReportsOrgScopeForRawAPIKey(t *testing.T) {
	srv := newAuthProbeServer(t, "mbx_env", "/v1/orgs/current", http.StatusOK)
	defer srv.Close()
	t.Setenv("MOBIUS_API_KEY", "mbx_env")
	t.Setenv("MOBIUS_API_URL", srv.URL)
	t.Setenv("MOBIUS_CONFIG_DIR", t.TempDir())
	resetActiveAuth(t)

	result := newApp().Test(t, cli.TestArgs("auth", "status"))
	if !result.Success() {
		t.Fatalf("auth status failed: %v\nstderr: %s", result.Err, result.Stderr)
	}
	if !strings.Contains(result.Stdout, "Scope: org") {
		t.Fatalf("stdout missing org scope:\n%s", result.Stdout)
	}
}

func TestAuthStatusReportsUserScopeForBrowserCredential(t *testing.T) {
	unsetEnv(t, "MOBIUS_API_KEY")
	unsetEnv(t, "MOBIUS_API_URL")
	t.Setenv("MOBIUS_CONFIG_DIR", t.TempDir())
	resetActiveAuth(t)
	srv := newAuthProbeServer(t, "mbc_saved", "/v1/orgs/current", http.StatusOK)
	defer srv.Close()

	if err := authstore.Save(&authstore.Credential{
		Source:    authstore.SourceBrowserLogin,
		APIURL:    srv.URL,
		Token:     "mbc_saved",
		UserEmail: "user@example.invalid",
	}); err != nil {
		t.Fatalf("save credential: %v", err)
	}

	result := newApp().Test(t, cli.TestArgs("auth", "status"))
	if !result.Success() {
		t.Fatalf("auth status failed: %v\nstderr: %s", result.Err, result.Stderr)
	}
	if !strings.Contains(result.Stdout, "Scope: user") {
		t.Fatalf("stdout missing user scope:\n%s", result.Stdout)
	}
}

// A coding agent's own token works but may not read the organization. That is
// a 403, as is a disabled person's credential, which does not work.
func TestAuthStatusTellsALimitedCredentialFromARefusedOne(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"error":{"code":"forbidden","message":"An external agent's access token cannot call this operation."}}`, "Authenticated: yes (raw API key verified; it may not read its organization)"},
		{`{"error":{"code":"token_scope","message":"x"}}`, "Authenticated: yes (raw API key verified; it may not read its organization)"},
		{`{"error":{"code":"computer_key_route_forbidden","message":"x"}}`, "Authenticated: yes (raw API key verified; it may not read its organization)"},
		{`{"error":{"code":"forbidden","message":"x","details":{"permission":"mobius.resource.view"}}}`, "Authenticated: yes (raw API key verified; it may not read its organization)"},
		{`{"error":{"code":"forbidden","message":"principal is disabled"}}`, "Authenticated: no (raw API key rejected)"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(tc.body))
		}))
		t.Setenv("MOBIUS_API_KEY", "mbx_env")
		t.Setenv("MOBIUS_API_URL", srv.URL)
		t.Setenv("MOBIUS_CONFIG_DIR", t.TempDir())
		resetActiveAuth(t)
		result := newApp().Test(t, cli.TestArgs("auth", "status"))
		srv.Close()
		mustContain(t, result.Stdout, tc.want)
	}
}

// Profiles saved without an organization get it from the server, once. One
// whose server is down stays blank and does not fail the list.
func TestAuthListFillsInOrganizations(t *testing.T) {
	unsetEnv(t, "MOBIUS_API_KEY")
	unsetEnv(t, "MOBIUS_API_URL")
	unsetEnv(t, "MOBIUS_PROFILE")
	t.Setenv("MOBIUS_CONFIG_DIR", t.TempDir())
	resetActiveAuth(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		org := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer mbc_")
		_, _ = w.Write([]byte(`{"id":"org_` + org + `","name":"The ` + org + ` company with quite a long name"}`))
	}))
	defer srv.Close()
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	for name, url := range map[string]string{"acme": srv.URL, "ridgeline": srv.URL, "offline": down.URL} {
		if err := authstore.PutProfile(name, authstore.Profile{APIURL: url, Token: "mbc_" + name}, false); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		result := newApp().Test(t, cli.TestArgs("auth", "list"))
		if !result.Success() {
			t.Fatalf("auth list failed: %v", result.Err)
		}
		mustContain(t, result.Stdout, "The acme company with quite a long name")
		mustContain(t, result.Stdout, "The ridgeline company with quite a long name")
		mustContain(t, result.Stdout, "offline")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("the server was asked %d times, want once for each profile", got)
	}
	saved, err := authstore.ResolveProfile("acme")
	if err != nil || saved.OrgID != "org_acme" {
		t.Fatalf("saved profile = %+v, %v", saved, err)
	}
}

// A renamed organization shows its new name, and the profile keeps it.
func TestAuthStatusRefreshesTheOrganization(t *testing.T) {
	unsetEnv(t, "MOBIUS_API_KEY")
	unsetEnv(t, "MOBIUS_API_URL")
	unsetEnv(t, "MOBIUS_PROFILE")
	t.Setenv("MOBIUS_CONFIG_DIR", t.TempDir())
	resetActiveAuth(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"org_1","name":"New name"}`))
	}))
	defer srv.Close()
	if err := authstore.Save(&authstore.Profile{APIURL: srv.URL, Token: "mbc_1", OrgID: "org_1", OrgName: "Old name"}); err != nil {
		t.Fatal(err)
	}
	result := newApp().Test(t, cli.TestArgs("auth", "status"))
	mustContain(t, result.Stdout, "Org: New name (org_1)")
	if saved, err := authstore.ResolveProfile("default"); err != nil || saved.OrgName != "New name" {
		t.Fatalf("saved profile = %+v, %v", saved, err)
	}
}

// Checking a profile's token against another server says nothing about the
// profile's organization, so neither one is mixed into the other.
func TestAuthStatusOnAnotherServerLeavesTheProfileAlone(t *testing.T) {
	unsetEnv(t, "MOBIUS_API_KEY")
	unsetEnv(t, "MOBIUS_API_URL")
	unsetEnv(t, "MOBIUS_PROFILE")
	t.Setenv("MOBIUS_CONFIG_DIR", t.TempDir())
	resetActiveAuth(t)
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"id":"org_other","name":"Other"}`))
	}))
	defer srv.Close()
	if err := authstore.Save(&authstore.Profile{APIURL: "https://home.example.invalid", Token: "mbc_1", OrgID: "org_home", OrgName: "Home"}); err != nil {
		t.Fatal(err)
	}
	run := func() string {
		return newApp().Test(t, cli.TestArgs("auth", "status", "--api-url", srv.URL)).Stdout
	}
	mustContain(t, run(), "Org: Other (org_other)")
	status = http.StatusUnauthorized
	if out := run(); strings.Contains(out, "Home") {
		t.Fatalf("named the profile's organization for another server:\n%s", out)
	}
	if saved, err := authstore.ResolveProfile("default"); err != nil || saved.OrgID != "org_home" {
		t.Fatalf("saved profile = %+v, %v", saved, err)
	}
}

func TestAddDeviceCodeClientInfo(t *testing.T) {
	form := url.Values{}
	addDeviceCodeClientInfo(form)

	if got := form.Get("mobius_client"); got != "mobius-cli" {
		t.Fatalf("mobius_client = %q, want mobius-cli", got)
	}
	if got := form.Get("mobius_client_version"); got == "" {
		t.Fatalf("mobius_client_version is empty")
	}
	if got := form.Get("mobius_client_os"); got != runtime.GOOS {
		t.Fatalf("mobius_client_os = %q, want %q", got, runtime.GOOS)
	}
	if got := form.Get("mobius_client_arch"); got != runtime.GOARCH {
		t.Fatalf("mobius_client_arch = %q, want %q", got, runtime.GOARCH)
	}
}

func TestAuthLoginDisplaysVerificationURLFromCustomAPIURL(t *testing.T) {
	srv := newDeviceLoginServer(t)
	defer srv.Close()

	result := newApp().Test(t,
		cli.TestArgs("auth", "login", "--api-url", srv.URL, "--no-browser"),
		cli.TestEnv("MOBIUS_CONFIG_DIR", t.TempDir()),
	)
	if !result.Success() {
		t.Fatalf("auth login failed: %v\nstderr: %s", result.Err, result.Stderr)
	}
	mustContain(t, result.Stdout, "Logged in to Ridgeline.")
	if !strings.Contains(result.Stdout, "Open this URL:          "+srv.URL+"/auth/device?code=ABCD-EFGH") {
		t.Fatalf("stdout missing custom verification URL:\n%s", result.Stdout)
	}
	if strings.Contains(result.Stdout, "https://example.invalid/auth/device") {
		t.Fatalf("stdout used server-provided verification origin:\n%s", result.Stdout)
	}
}

func TestAuthLoginDisplaysVerificationURLFromWebURL(t *testing.T) {
	srv := newDeviceLoginServer(t)
	defer srv.Close()

	result := newApp().Test(t,
		cli.TestArgs("auth", "login", "--api-url", srv.URL, "--web-url", "http://localhost:5173", "--no-browser"),
		cli.TestEnv("MOBIUS_CONFIG_DIR", t.TempDir()),
	)
	if !result.Success() {
		t.Fatalf("auth login failed: %v\nstderr: %s", result.Err, result.Stderr)
	}
	if !strings.Contains(result.Stdout, "Open this URL:          http://localhost:5173/auth/device?code=ABCD-EFGH") {
		t.Fatalf("stdout missing web verification URL:\n%s", result.Stdout)
	}
	if strings.Contains(result.Stdout, "https://example.invalid/auth/device") {
		t.Fatalf("stdout used server-provided verification origin:\n%s", result.Stdout)
	}
}

// TestProfileFlagOverridesDefaultProfile pins the regression that triggered
// this refactor: passing --profile <name> on a non-auth command must route
// the request through that profile's API URL and credential, even when a
// different profile is marked default.
func TestProfileFlagOverridesDefaultProfile(t *testing.T) {
	unsetEnv(t, "MOBIUS_API_KEY")
	unsetEnv(t, "MOBIUS_API_URL")
	unsetEnv(t, "MOBIUS_PROFILE")
	t.Setenv("MOBIUS_CONFIG_DIR", t.TempDir())
	resetActiveAuth(t)

	prodHits := make(chan string, 1)
	prodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prodHits <- r.Method + " " + r.URL.RequestURI() + " " + r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer prodSrv.Close()

	localHits := make(chan string, 1)
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localHits <- r.Method + " " + r.URL.RequestURI() + " " + r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer localSrv.Close()

	if err := authstore.PutProfile("default", authstore.Profile{
		Source: authstore.SourceBrowserLogin,
		APIURL: prodSrv.URL,
		Token:  "mbx_prod",
	}, true); err != nil {
		t.Fatalf("save default profile: %v", err)
	}
	if err := authstore.PutProfile("local", authstore.Profile{
		Source: authstore.SourceBrowserLogin,
		APIURL: localSrv.URL,
		Token:  "mbx_local",
	}, false); err != nil {
		t.Fatalf("save local profile: %v", err)
	}

	result := newApp().Test(t, cli.TestArgs("agents", "list", "--profile", "local"))
	if !result.Success() {
		t.Fatalf("agents list --profile local failed: %v\nstderr: %s", result.Err, result.Stderr)
	}
	select {
	case got := <-localHits:
		if got != "GET /v1/agents Bearer mbx_local" {
			t.Fatalf("local server saw %q, want local profile request", got)
		}
	default:
		t.Fatalf("local server received no request — --profile flag was ignored")
	}
	select {
	case got := <-prodHits:
		t.Fatalf("default (prod) server received an unexpected request: %q", got)
	default:
	}
}

func TestGeneratedCommandUsesCustomAPIURL(t *testing.T) {
	seen := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Method + " " + r.URL.RequestURI() + " " + r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	result := newApp().Test(t,
		cli.TestArgs("agents", "list", "--api-url", srv.URL, "--api-key", "mbx_test"),
		cli.TestEnv("MOBIUS_CONFIG_DIR", t.TempDir()),
	)
	if !result.Success() {
		t.Fatalf("agents list failed: %v\nstderr: %s", result.Err, result.Stderr)
	}
	if got := <-seen; got != "GET /v1/agents Bearer mbx_test" {
		t.Fatalf("request = %q, want custom server agents request", got)
	}
}

func TestDeviceVerificationURLKeepsDefaultServerURL(t *testing.T) {
	ch := &deviceCodeResponse{
		UserCode:                "ABCD-EFGH",
		VerificationURIComplete: "https://mobiusops.com/auth/device?code=ABCD-EFGH",
	}
	if got, err := deviceVerificationURL("https://api.mobiusops.com", "", ch); err != nil || got != ch.VerificationURIComplete {
		t.Fatalf("deviceVerificationURL() = %q, want %q", got, ch.VerificationURIComplete)
	}
}

func TestDeviceVerificationURLKeepsDefaultServerURLWithExplicitPort(t *testing.T) {
	ch := &deviceCodeResponse{
		UserCode:                "ABCD-EFGH",
		VerificationURIComplete: "https://mobiusops.com/auth/device?code=ABCD-EFGH",
	}
	if got, err := deviceVerificationURL("https://api.mobiusops.com:443", "", ch); err != nil || got != ch.VerificationURIComplete {
		t.Fatalf("deviceVerificationURL() = %q, want %q", got, ch.VerificationURIComplete)
	}
}

func newAuthProbeServer(t *testing.T, wantToken, wantPath string, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != wantPath {
			t.Errorf("unexpected probe request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantToken {
			t.Errorf("Authorization = %q, want %q", got, "Bearer "+wantToken)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
}

func newDeviceLoginServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/device/code":
			if r.Method != http.MethodPost {
				t.Errorf("device code method = %s, want POST", r.Method)
				http.NotFound(w, r)
				return
			}
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse form: %v", err)
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"device_code":"dev_123","user_code":"ABCD-EFGH","verification_uri":"https://example.invalid/auth/device","verification_uri_complete":"https://example.invalid/auth/device?code=ABCD-EFGH","expires_in":60,"interval":1}`))
		case "/v1/auth/device/token":
			if r.Method != http.MethodPost {
				t.Errorf("device token method = %s, want POST", r.Method)
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"mbc_login","token_type":"Bearer","credential_id":"cred_login"}`))
		case currentOrgPath:
			_, _ = w.Write([]byte(`{"id":"org_login","name":"Ridgeline"}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	old, ok := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
	t.Cleanup(func() {
		if ok {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func resetActiveAuth(t *testing.T) {
	t.Helper()
	old := getActiveAuth()
	setActiveAuth(nil)
	t.Cleanup(func() {
		setActiveAuth(old)
	})
}
