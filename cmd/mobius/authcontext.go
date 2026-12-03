package main

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/deepnoodle-ai/wonton/cli"

	"github.com/deepnoodle-ai/mobius/internal/authstore"
	"github.com/deepnoodle-ai/mobius/mobius"
)

// authSource identifies where the active credential came from. It drives
// status reporting and lets handlers refer to the credential without
// re-deriving it from flags + env + on-disk profiles.
type authSource int

const (
	authSourceNone authSource = iota
	authSourceFlag
	authSourceKeyFile
	authSourceEnv
	authSourceProfile
)

// resolvedAuth is the single source of truth for the credential a command
// should use. It is computed once per invocation by authMiddleware after
// flag parsing, then read by clientFromContext, the auth API helpers, and
// the auth status command.
//
// APIURL and APIKey are the *effective* values, taking the precedence rules
// into account. The key comes from the first of: the --api-key flag on the
// command line, the file MOBIUS_API_KEY_FILE names, MOBIUS_API_KEY, the saved
// profile. The URL comes from --api-url / MOBIUS_API_URL, then the profile,
// then the built-in default. Each field is resolved independently.
//
// With the key file, APIKey is the key read when the command started, KeyFile
// is the path, and the client reads the file again before each request. Err
// is set when the key file cannot be used; APIKey is then empty, and every
// command that needs a credential fails with Err instead of falling back.
type resolvedAuth struct {
	Source  authSource
	APIURL  string
	APIKey  string
	KeyFile string
	Err     error
	Profile *authstore.Profile
}

// errNotAuthenticated is the error for a command that needs a credential when
// none is configured.
var errNotAuthenticated = errors.New("not authenticated. Run `mobius auth login --profile <name>` or set --api-key, MOBIUS_API_KEY_FILE, or MOBIUS_API_KEY")

// credentialError reports why a command that needs a credential cannot run,
// or nil when it can.
func (a *resolvedAuth) credentialError() error {
	if a.Err != nil {
		return a.Err
	}
	if a.APIKey == "" {
		return errNotAuthenticated
	}
	return nil
}

// apiKeyOption is the client option that sends this credential. A key file
// is read again before each request, so a renewed token is always sent.
func (a *resolvedAuth) apiKeyOption() mobius.Option {
	if a.Source == authSourceKeyFile {
		return mobius.WithAPIKeyFunc(apiKeyFileFunc(a.KeyFile))
	}
	return mobius.WithAPIKey(a.APIKey)
}

// activeAuth caches the credential resolved for this invocation. Written by
// authMiddleware before any handler runs and read through authFor.
var (
	activeAuthMu sync.Mutex
	activeAuth   *resolvedAuth
)

// authMiddleware resolves the credential to use for this invocation and
// stashes it for later reads. It runs after flag parsing — so --profile,
// --api-key and --api-url are already populated — and before
// every handler.
//
// The middleware never fails the command: if no credential can be resolved,
// activeAuth is left with Source = authSourceNone and per-command middleware
// (requireAuth) decides whether to refuse.
func authMiddleware() cli.Middleware {
	return cli.Before(func(ctx *cli.Context) error {
		auth := resolveAuth(ctx)
		setActiveAuth(auth)

		if auth.Source == authSourceProfile {
			if warning, err := authstore.PermissionWarning(); err == nil && warning != "" {
				_, _ = fmt.Fprintf(ctx.Stderr(), "mobius: warning: credentials file %s\n", warning)
			}
			if auth.Profile != nil && auth.Profile.Name != "" {
				if err := authstore.TouchProfile(auth.Profile.Name, time.Now().UTC().Format(time.RFC3339)); err != nil {
					_, _ = fmt.Fprintf(ctx.Stderr(), "mobius: warning: update profile last-used: %v\n", err)
				}
			}
		}
		return nil
	})
}

// resolveAuth applies the precedence rules described on resolvedAuth. It is
// pure — no side effects, no last-used touch, no warnings. authMiddleware
// owns the side-effecting concerns so they fire exactly once per invocation.
//
// The flag parser folds MOBIUS_API_KEY into the --api-key value, so the flag
// and the variable are told apart by apiKeyFlagSource, and the key file goes
// between them. When the key file is set, nothing after it is consulted, even
// if the file cannot be read.
func resolveAuth(ctx *cli.Context) *resolvedAuth {
	out := &resolvedAuth{}
	apiKeySet := ctx.IsSet("api-key")
	apiKey := ctx.String("api-key")
	keyFile, keyFileSet := lookupAPIKeyFile()

	switch {
	case apiKeySet && apiKeyFlagSource(apiKey) == authSourceFlag:
		out.Source = authSourceFlag
		out.APIKey = apiKey
	case keyFileSet:
		out.Source = authSourceKeyFile
		out.KeyFile = keyFile
		out.APIKey, out.Err = readAPIKeyFile(keyFile)
	case apiKeySet:
		out.Source = authSourceEnv
		out.APIKey = apiKey
	default:
		if cred, err := authstore.ResolveProfile(ctx.String("profile")); err == nil && cred != nil && cred.Token != "" {
			out.Source = authSourceProfile
			out.Profile = cred
			out.APIKey = cred.RequestToken()
		}
	}

	out.APIURL = pickURL(ctx, out.Profile)
	return out
}

// pickURL applies the precedence: explicit --api-url / MOBIUS_API_URL >
// saved profile > built-in default. ctx.String returns the flag's Default
// when nothing is set, so we only fall through to the default when the
// profile didn't supply one either.
func pickURL(ctx *cli.Context, p *authstore.Profile) string {
	if ctx.IsSet("api-url") {
		return ctx.String("api-url")
	}
	if p != nil && p.APIURL != "" {
		return p.APIURL
	}
	if v := ctx.String("api-url"); v != "" {
		return v
	}
	return mobius.DefaultBaseURL
}

// apiKeyFlagSource decides whether an api-key flag value came from the
// command line or the MOBIUS_API_KEY environment variable. The Wonton flag
// parser doesn't expose this, so we compare against the live env value.
func apiKeyFlagSource(value string) authSource {
	if env, ok := os.LookupEnv("MOBIUS_API_KEY"); ok && env == value {
		return authSourceEnv
	}
	return authSourceFlag
}

// authFor returns the credential resolved for the running command. When
// authMiddleware has already run, the cached value is returned. Otherwise —
// for tests or other callers that bypass app.Execute — resolveAuth is invoked
// inline so consumers always get a non-nil value.
func authFor(ctx *cli.Context) *resolvedAuth {
	if a := getActiveAuth(); a != nil {
		return a
	}
	return resolveAuth(ctx)
}

func setActiveAuth(a *resolvedAuth) {
	activeAuthMu.Lock()
	defer activeAuthMu.Unlock()
	activeAuth = a
}

func getActiveAuth() *resolvedAuth {
	activeAuthMu.Lock()
	defer activeAuthMu.Unlock()
	return activeAuth
}

// requireAuth fails fast when no credential has been resolved, or when the
// key file cannot be used. It replaces the generated
// `cli.RequireFlags("api-key")` so commands work whether the user supplied
// --api-key, MOBIUS_API_KEY_FILE, or logged in via `mobius auth login`.
func requireAuth() cli.Middleware {
	return func(next cli.Handler) cli.Handler {
		return func(ctx *cli.Context) error {
			if err := authFor(ctx).credentialError(); err != nil {
				return err
			}
			return next(ctx)
		}
	}
}
