package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/deepnoodle-ai/wonton/cli"

	"github.com/deepnoodle-ai/mobius/internal/authstore"
	"github.com/deepnoodle-ai/mobius/mobius"
)

// deviceCodeGrantType is the RFC 8628 §3.4 grant_type for the token endpoint.
const deviceCodeGrantType = "urn:ietf:params:oauth:grant-type:device_code"

// deviceCodeResponse mirrors RFC 8628 §3.2.
type deviceCodeResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

// deviceTokenResponse is the RFC 6749 §5.1 success envelope plus the
// mobius-specific credential_id extension.
type deviceTokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	CredentialID string `json:"credential_id"`
}

// oauthError matches the RFC 6749 §5.2 error envelope.
type oauthError struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// registerAuthCommands wires up the `mobius auth` group. Unlike most groups,
// auth is entirely hand-written: the generated commands for the device-flow
// endpoints are suppressed in internal/cligen/overrides.go because they are
// only useful when driven together, not as individual raw CLI calls.
func registerAuthCommands(app *cli.App) {
	grp := app.Group("auth").Description("Browser-based CLI authentication")

	grp.Command("login").
		Description("Log this device into Mobius via the browser").
		Flags(
			cli.String("org", "").Help("Requested org ID (optional; browser will prompt otherwise)"),
			cli.String("label", "").Help("Device label shown in the web app (defaults to user@host)"),
			cli.String("web-url", "").Env("MOBIUS_WEB_URL").Help("Web app base URL for browser confirmation (optional)"),
			cli.Bool("default", "").Default(false).Help("Mark this profile as the default"),
			cli.Bool("no-browser", "").Default(false).Help("Do not try to open the browser automatically"),
		).
		Run(runAuthLogin)

	grp.Command("logout").
		Description("Remove the selected local credential profile").
		Run(runAuthLogout)

	grp.Command("status").
		Description("Show the current CLI authentication status").
		Run(runAuthStatus)

	grp.Command("list").
		Description("List local credential profiles").
		Run(runAuthList)

	grp.Command("use").
		Description("Print an export command that selects a profile").
		AddArg(&cli.Arg{Name: "name", Description: "Local credential profile to select.", Required: true}).
		Run(runAuthUse)

	grp.Command("remove").
		Description("Remove a local credential profile").
		AddArg(&cli.Arg{Name: "name", Description: "Local credential profile to remove (defaults to the selected profile)."}).
		Run(runAuthRemove)

	grp.Command("revoke").
		Description("Revoke one browser-issued CLI credential").
		AddArg(&cli.Arg{Name: "id", Description: "Browser-issued CLI credential ID to revoke (omit to list available credentials)."}).
		Run(runAuthRevoke)
}

// runAuthLogin implements RFC 8628 (OAuth 2.0 Device Authorization Grant).
// It posts form-encoded requests to /auth/device/code and /auth/device/token,
// polls until the browser-side confirm completes, then persists the returned
// bearer token locally. These two endpoints are intentionally not part of the
// typed SDK client: they use form bodies and the RFC 6749 §5.2 error envelope
// rather than the API-wide {error: {code, message}} shape.
func runAuthLogin(ctx *cli.Context) error {
	apiURL := ctx.String("api-url")
	if apiURL == "" {
		apiURL = mobius.DefaultBaseURL
	}
	apiURL = strings.TrimRight(apiURL, "/")

	httpClient := &http.Client{Timeout: 15 * time.Second}

	label := ctx.String("label")
	if label == "" {
		label = defaultDeviceLabel()
	}

	form := url.Values{}
	if label != "" {
		form.Set("mobius_label", label)
	}
	if org := ctx.String("org"); org != "" {
		form.Set("mobius_requested_org_id", org)
	}
	addDeviceCodeClientInfo(form)

	challenge, err := postDeviceCode(ctx.Context(), httpClient, apiURL, form)
	if err != nil {
		return err
	}
	verificationURL, err := deviceVerificationURL(apiURL, ctx.String("web-url"), challenge)
	if err != nil {
		return err
	}

	ctx.Println("")
	ctx.Printf("  Your verification code: %s\n", challenge.UserCode)
	ctx.Printf("  Open this URL:          %s\n", verificationURL)
	ctx.Println("")

	if !ctx.Bool("no-browser") {
		if err := openBrowser(verificationURL); err != nil {
			ctx.Warn("could not open browser automatically: %s", err)
		}
	}

	ctx.Println("Waiting for you to confirm in the browser...")

	token, credID, err := pollForToken(ctx.Context(), httpClient, apiURL, challenge)
	if err != nil {
		return err
	}

	profileName := strings.TrimSpace(ctx.String("profile"))
	if profileName == "" {
		profileName = "default"
	}
	cred := authstore.Profile{
		Source:       authstore.SourceBrowserLogin,
		APIURL:       apiURL,
		Token:        token,
		CredentialID: credID,
		OrgID:        ctx.String("org"),
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
	}
	if err := authstore.PutProfile(profileName, cred, ctx.Bool("default")); err != nil {
		return fmt.Errorf("save credential: %w", err)
	}
	// The browser decides the organization, so ask the server which one it is.
	// The login is saved already and stands without the answer: `auth list`
	// asks again.
	if probe, err := probeCurrentOrg(ctx.Context(), apiURL, token, 3*time.Second); err == nil && probe.OrgID != "" {
		cred.OrgName = probe.OrgName
		_ = authstore.SetProfileOrg(profileName, token, probe.OrgID, probe.OrgName)
	}

	path, _ := authstore.Path()
	if cred.OrgName != "" {
		ctx.Success("Logged in to %s. Profile %q saved to %s", cred.OrgName, profileName, path)
	} else {
		ctx.Success("Logged in. Profile %q saved to %s", profileName, path)
	}

	// PutProfile adopts the default only when no other profile already claims
	// it, so a login alongside an existing default is saved but inert. Say
	// which profile commands will actually use, and how to switch, rather than
	// leaving the user to discover it via `auth status` reporting "none".
	if def := defaultProfileName(); def != "" && def != profileName {
		ctx.Printf("Your default profile is still %q. Run `mobius auth use %s` to switch to this one.\n", def, profileName)
	} else {
		ctx.Printf("Profile %q is your default; commands use it unless you pass --profile or set MOBIUS_PROFILE.\n", profileName)
	}
	return nil
}

// defaultProfileName returns the name of the profile currently flagged
// default, or "" if none is. It is best-effort: a load error reports no
// default rather than failing the login that just succeeded.
func defaultProfileName() string {
	store, err := authstore.LoadStore()
	if err != nil {
		return ""
	}
	for name, p := range store.Profiles {
		if p.Default {
			return name
		}
	}
	return ""
}

func addDeviceCodeClientInfo(form url.Values) {
	form.Set("mobius_client", "mobius-cli")
	form.Set("mobius_client_version", cliVersion())
	form.Set("mobius_client_os", runtime.GOOS)
	form.Set("mobius_client_arch", runtime.GOARCH)
}

// postDeviceCode calls RFC 8628 §3.1 (Device Authorization Request) with a
// form body and decodes the flat §3.2 JSON response.
func postDeviceCode(ctx context.Context, client *http.Client, apiURL string, form url.Values) (*deviceCodeResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"/v1/auth/device/code", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set(mobius.ClientHeader, cliClientHeader())
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request device code: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		var oe oauthError
		if err := json.Unmarshal(body, &oe); err == nil && oe.Error != "" {
			if oe.ErrorDescription != "" {
				return nil, fmt.Errorf("request device code: %s (%s)", oe.Error, oe.ErrorDescription)
			}
			return nil, fmt.Errorf("request device code: %s", oe.Error)
		}
		return nil, fmt.Errorf("request device code: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out deviceCodeResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode device code response: %w", err)
	}
	return &out, nil
}

func deviceVerificationURL(apiURL, webURL string, ch *deviceCodeResponse) (string, error) {
	raw := ch.VerificationURIComplete
	if raw == "" {
		raw = ch.VerificationURI
	}
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw, nil
	}
	if ch.UserCode != "" && u.Query().Get("code") == "" {
		q := u.Query()
		q.Set("code", ch.UserCode)
		u.RawQuery = q.Encode()
	}
	webURL = strings.TrimSpace(webURL)
	if webURL == "" && sameURLOrigin(apiURL, mobius.DefaultBaseURL) {
		return u.String(), nil
	}
	if webURL == "" {
		webURL = apiURL
	}
	base, err := url.Parse(webURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return "", fmt.Errorf("--web-url must be an absolute URL")
	}
	base.Path = joinURLPaths(base.Path, u.Path)
	base.RawQuery = u.RawQuery
	base.Fragment = u.Fragment
	return base.String(), nil
}

func sameURLOrigin(a, b string) bool {
	aScheme, aHostPort, aOK := urlOrigin(a)
	bScheme, bHostPort, bOK := urlOrigin(b)
	return aOK && bOK && aScheme == bScheme && aHostPort == bHostPort
}

func urlOrigin(raw string) (string, string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	return scheme, host + ":" + port, true
}

func joinURLPaths(basePath, targetPath string) string {
	basePath = strings.TrimRight(basePath, "/")
	if basePath == "" {
		if targetPath == "" {
			return "/"
		}
		return targetPath
	}
	if targetPath == "" {
		return basePath
	}
	return basePath + "/" + strings.TrimLeft(targetPath, "/")
}

// pollForToken exchanges the device code at the server-requested cadence
// using RFC 8628 §3.4–3.5 semantics: authorization_pending and slow_down
// responses are expected during the normal waiting window, everything else
// is terminal. We honor the server's suggested interval, increase it by 5s on
// slow_down, and cap the overall wait by expires_in.
func pollForToken(ctx context.Context, client *http.Client, apiURL string, ch *deviceCodeResponse) (string, string, error) {
	interval := time.Duration(ch.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	expiresAt := time.Now().Add(time.Duration(ch.ExpiresIn) * time.Second)

	for {
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-time.After(interval):
		}
		if time.Now().After(expiresAt) {
			return "", "", errors.New("login flow expired before confirmation; run `mobius auth login` again")
		}

		form := url.Values{
			"grant_type":  {deviceCodeGrantType},
			"device_code": {ch.DeviceCode},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"/v1/auth/device/token", strings.NewReader(form.Encode()))
		if err != nil {
			return "", "", err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set(mobius.ClientHeader, cliClientHeader())
		resp, err := client.Do(req)
		if err != nil {
			return "", "", fmt.Errorf("poll for token: %w", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusOK {
			var tok deviceTokenResponse
			if err := json.Unmarshal(body, &tok); err != nil {
				return "", "", fmt.Errorf("decode token response: %w", err)
			}
			if tok.AccessToken == "" {
				return "", "", errors.New("server returned 200 but no access_token")
			}
			return tok.AccessToken, tok.CredentialID, nil
		}

		var oe oauthError
		if err := json.Unmarshal(body, &oe); err != nil {
			return "", "", fmt.Errorf("poll for token: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		switch oe.Error {
		case "authorization_pending":
			continue
		case "slow_down":
			interval += 5 * time.Second
			continue
		case "access_denied":
			return "", "", errors.New("login was denied in the browser")
		case "expired_token":
			return "", "", errors.New("login flow expired before confirmation; run `mobius auth login` again")
		default:
			if oe.ErrorDescription != "" {
				return "", "", fmt.Errorf("device token exchange failed: %s (%s)", oe.Error, oe.ErrorDescription)
			}
			return "", "", fmt.Errorf("device token exchange failed: %s", oe.Error)
		}
	}
}

// runAuthLogout removes the selected local profile without revoking the
// server-side credential. Use `mobius auth revoke` for remote revocation.
func runAuthLogout(ctx *cli.Context) error {
	return runAuthRemove(ctx)
}

func runAuthRemove(ctx *cli.Context) error {
	name := ctx.Arg(0)
	if name == "" {
		name = ctx.String("profile")
	}
	if name == "" {
		profile, err := authstore.ResolveProfile("")
		if err != nil {
			// A missing default from ResolveProfile means there is nothing local
			// to remove, so logout/remove should exit successfully.
			ctx.Println("No saved profile to remove.")
			return nil
		}
		name = profile.Name
	}
	if err := authstore.DeleteProfile(name); err != nil {
		return err
	}
	ctx.Success("Removed profile %q", name)
	return nil
}

func runAuthUse(ctx *cli.Context) error {
	name := ctx.Arg(0)
	if name == "" {
		return errors.New("specify a profile name: `mobius auth use <name>`")
	}
	if err := authstore.SetDefault(name); err != nil {
		return err
	}
	ctx.Printf("export MOBIUS_PROFILE=%s\n", shellQuote(name))
	return nil
}

// runAuthStatus prints which credential source the next CLI call would use.
// It reads from the credential resolved by authMiddleware so reporting and
// actual request behavior cannot disagree.
func runAuthStatus(ctx *cli.Context) error {
	auth := authFor(ctx)
	ctx.Printf("API URL: %s\n", auth.APIURL)

	switch auth.Source {
	case authSourceProfile:
		printSavedCredentialStatus(ctx, auth.Profile)
	case authSourceKeyFile:
		// The path is shown; the key never is, nor a value that looks like
		// a key.
		ctx.Printf("Auth source: %s (%s)\n", apiKeyFileEnv, keyFileForDisplay(auth.KeyFile))
		if auth.Err != nil {
			ctx.Printf("Authenticated: no (%v)\n", auth.Err)
			return nil
		}
		// No "Scope:" line: the file usually holds a coding agent's own
		// token, which is not org-scoped, and the CLI cannot tell the scope
		// from the key alone.
		printAuthVerification(ctx, "API key file", nil)
	case authSourceEnv:
		ctx.Println("Auth source: MOBIUS_API_KEY environment variable")
		printAPIKeyScope(ctx, auth.APIKey)
		printAuthVerification(ctx, "raw API key", nil)
	case authSourceFlag:
		ctx.Println("Auth source: --api-key flag")
		printAPIKeyScope(ctx, auth.APIKey)
		printAuthVerification(ctx, "raw API key", nil)
	default:
		ctx.Println("Auth source: none")
		ctx.Println("Authenticated: no")
		ctx.Println("Run `mobius auth login --profile <name>` to sign in from the browser.")
	}
	return nil
}

// printAPIKeyScope surfaces what a raw API key carries. The name of its
// machine identity cannot be read from the key alone.
func printAPIKeyScope(ctx *cli.Context, apiKey string) {
	if apiKey != "" {
		ctx.Println("Scope: org")
	}
}

func printSavedCredentialStatus(ctx *cli.Context, cred *authstore.Profile) {
	ctx.Println("Auth source: saved profile")
	if cred.Name != "" {
		ctx.Printf("Profile: %s\n", cred.Name)
	}
	ctx.Printf("Credential file: ")
	if p, err := authstore.Path(); err == nil {
		ctx.Println(p)
	} else {
		ctx.Println("(unknown)")
	}
	if cred.CredentialID != "" {
		ctx.Printf("Credential ID: %s\n", cred.CredentialID)
	}
	// Browser-issued profiles carry the user identity. Surface scope
	// explicitly so the reader doesn't have to infer it from which fields
	// happen to be set.
	switch {
	case cred.UserEmail != "" || cred.UserID != "":
		ctx.Println("Scope: user")
	default:
		ctx.Println("Scope: org")
	}
	if cred.UserEmail != "" || cred.UserName != "" || cred.UserID != "" {
		ctx.Printf("User: %s\n", firstNonEmpty(cred.UserEmail, cred.UserName, cred.UserID))
	}
	printAuthVerification(ctx, "browser-based CLI credential", cred)
}

// printAuthVerification asks the server which organization the credential is
// for, and prints it with whether the credential works. saved is the profile
// the credential came from, if any: it names the organization when the server
// does not, and is updated when the server does.
func printAuthVerification(ctx *cli.Context, credentialKind string, saved *authstore.Profile) {
	auth := authFor(ctx)
	if saved != nil && strings.TrimRight(saved.APIURL, "/") != strings.TrimRight(auth.APIURL, "/") {
		// --api-url points at another server, whose answer is not about the
		// profile's organization.
		saved = nil
	}
	probe, err := probeCurrentOrg(ctx.Context(), auth.APIURL, auth.APIKey, 15*time.Second)
	org := orgLabel(probe.OrgName, probe.OrgID)
	if saved != nil {
		if org == "" {
			org = orgLabel(saved.OrgName, saved.OrgID)
		} else {
			// The name still prints if it cannot be saved.
			_ = authstore.SetProfileOrg(saved.Name, saved.Token, probe.OrgID, probe.OrgName)
		}
	}
	if org != "" {
		ctx.Printf("Org: %s\n", org)
	}
	if err != nil {
		ctx.Printf("Auth check: GET %s failed: %v\n", currentOrgPath, err)
		ctx.Printf("Authenticated: no (%s verification failed)\n", credentialKind)
		return
	}
	ctx.Printf("Auth check: GET %s -> HTTP %d\n", currentOrgPath, probe.Status)
	switch {
	case probe.Status == http.StatusOK:
		ctx.Printf("Authenticated: yes (%s verified)\n", credentialKind)
	case probe.Limited:
		ctx.Printf("Authenticated: yes (%s verified; it may not read its organization)\n", credentialKind)
	default:
		ctx.Printf("Authenticated: no (%s rejected)\n", credentialKind)
	}
}

type cliCredential struct {
	Id         string     `json:"id"`
	Status     string     `json:"status"`
	Label      string     `json:"label"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

type cliCredentialListResponse struct {
	Items []cliCredential `json:"items"`
}

func fetchCLICredentials(ctx *cli.Context) ([]cliCredential, error) {
	resp, err := authAPIGet(ctx, "/v1/auth/cli-credentials")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("list CLI credentials: HTTP %d: %s", resp.StatusCode, string(body))
	}
	var result cliCredentialListResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("list CLI credentials: decode: %w", err)
	}
	return result.Items, nil
}

func printCLICredentials(ctx *cli.Context, creds []cliCredential) error {
	rows := make([][]string, 0, len(creds))
	for _, c := range creds {
		lastUsed := "never"
		if c.LastUsedAt != nil {
			lastUsed = c.LastUsedAt.Format(time.RFC3339)
		}
		rows = append(rows, []string{c.Id, c.Status, c.Label, lastUsed})
	}
	return printTable(ctx, []tableColumn{
		{Title: "ID", Whole: true},
		{Title: "STATUS"},
		{Title: "LABEL"},
		{Title: "LAST USED"},
	}, rows)
}

func printProfiles(ctx *cli.Context, store *authstore.Store) error {
	names := make([]string, 0, len(store.Profiles))
	for name := range store.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	rows := make([][]string, 0, len(names))
	for _, name := range names {
		p := store.Profiles[name]
		def := ""
		if p.Default {
			def = "*"
		}
		lastUsed := "never"
		if p.LastUsedAt != "" {
			// The day is enough here, and leaves room for the organization.
			lastUsed, _, _ = strings.Cut(p.LastUsedAt, "T")
		}
		rows = append(rows, []string{def, name, firstNonEmpty(p.OrgName, p.OrgID), p.APIURL, lastUsed})
	}
	return printTable(ctx, []tableColumn{
		{Title: "DEFAULT"},
		{Title: "PROFILE", Whole: true},
		{Title: "ORG", Whole: true},
		{Title: "ENDPOINT", Whole: true},
		{Title: "LAST USED"},
	}, rows)
}

// runAuthList lists local CLI profiles and the organization each one is
// signed in to.
func runAuthList(ctx *cli.Context) error {
	store, err := authstore.LoadStore()
	if err != nil {
		return err
	}
	if len(store.Profiles) == 0 {
		ctx.Println("No credential profiles.")
		return nil
	}
	fillProfileOrgs(ctx.Context(), store)
	return printProfiles(ctx, store)
}

func runAuthRevoke(ctx *cli.Context) error {
	if err := authFor(ctx).credentialError(); err != nil {
		return err
	}
	id := ctx.Arg(0)
	if id == "" {
		creds, err := fetchCLICredentials(ctx)
		if err != nil {
			return err
		}
		if len(creds) == 0 {
			ctx.Println("No CLI credentials to revoke.")
			return nil
		}
		ctx.Println("Specify a credential ID to revoke. Available credentials:")
		if err := printCLICredentials(ctx, creds); err != nil {
			return err
		}
		return errors.New("specify a credential ID to revoke: `mobius auth revoke <id>`")
	}
	req, err := http.NewRequestWithContext(ctx.Context(), http.MethodDelete, authAPIURL(ctx, "/v1/auth/cli-credentials/"+id), nil)
	if err != nil {
		return err
	}
	authAPISetHeaders(ctx, req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("revoke CLI credential: HTTP %d: %s", resp.StatusCode, string(body))
	}
	ctx.Success("Revoked CLI credential %s", id)
	// If the user revoked the credential they are currently using, the
	// saved profile is now useless — wipe it so the next command fails fast
	// with a clear "not logged in" rather than a 401.
	if active := authFor(ctx); active.Profile != nil && active.Profile.CredentialID == id {
		_ = authstore.DeleteProfile(active.Profile.Name)
	}
	return nil
}

func authAPIURL(ctx *cli.Context, path string) string {
	base := strings.TrimRight(authFor(ctx).APIURL, "/")
	return base + path
}

func authAPISetHeaders(ctx *cli.Context, req *http.Request) {
	req.Header.Set(mobius.ClientHeader, cliClientHeader())
	if key := authFor(ctx).APIKey; key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
}

func authAPIGet(ctx *cli.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx.Context(), http.MethodGet, authAPIURL(ctx, path), nil)
	if err != nil {
		return nil, err
	}
	authAPISetHeaders(ctx, req)
	return http.DefaultClient.Do(req)
}

// openBrowser best-effort opens the URL in the user's browser. We return the
// error so the caller can fall back to "visit this URL manually".
func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

func defaultDeviceLabel() string {
	user := os.Getenv("USER")
	if user == "" {
		user = os.Getenv("USERNAME")
	}
	host, _ := os.Hostname()
	switch {
	case user != "" && host != "":
		return fmt.Sprintf("mobius CLI on %s@%s", user, host)
	case host != "":
		return fmt.Sprintf("mobius CLI on %s", host)
	default:
		return "mobius CLI"
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' ||
			r >= 'A' && r <= 'Z' ||
			r >= '0' && r <= '9' ||
			r == '_' || r == '-' || r == '.' || r == '/'
	}
	if strings.IndexFunc(s, func(r rune) bool {
		return !safe(r)
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
