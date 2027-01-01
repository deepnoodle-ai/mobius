package main

//go:generate go run ../../internal/cligen --client ../../api/client.gen.go --spec ../../openapi.yaml --out-dir ../../cmd/mobius

import (
	"log/slog"
	"os"
	"strings"

	"github.com/deepnoodle-ai/wonton/cli"

	"github.com/deepnoodle-ai/mobius/mobius"
)

// newApp constructs the root `mobius` CLI application with all subcommands
// registered. Global flags and their environment-variable fallbacks are
// declared here so every subcommand inherits them.
func newApp() *cli.App {
	app := cli.New("mobius").
		Description("CLI for Mobius, which automates business operations with AI").
		Version(cliVersion()).
		AddCompletionCommand()

	app.GlobalFlags(
		cli.String("api-url", "").
			Env("MOBIUS_API_URL").
			Default(mobius.DefaultBaseURL).
			Help("Mobius API base URL"),
		cli.String("api-key", "").
			Env("MOBIUS_API_KEY").
			Help("API key (mbx_...). MOBIUS_API_KEY_FILE, a file that holds the key, takes precedence over MOBIUS_API_KEY"),
		cli.String("profile", "").
			Env("MOBIUS_PROFILE").
			Help("Credential profile"),
		cli.String("log-level", "").
			Env("MOBIUS_LOG_LEVEL").
			Default("info").
			Enum("debug", "info", "warn", "error").
			Help("Log level"),
		cli.String("output", "o").
			Env("MOBIUS_OUTPUT").
			Default("auto").
			Enum("auto", "pretty", "json", "yaml", "text").
			Help("Response format: auto (pretty on TTY, json on pipe), pretty, json, yaml, or text (tab-separated)."),
		cli.Strings("fields", "F").
			Help("Comma-separated fields to project (e.g. -F id,name). Composes with --output."),
		cli.Bool("quiet", "q").
			Help("Suppress response output on success (errors still print)."),
		cli.Strings("var", "").
			Help("${KEY} substitution applied to --file/@-file contents. Repeatable: --var ENV=prod."),
	)

	app.Use(authMiddleware())

	registerWorkerCommand(app)
	registerGitCredentialHelperCommand(app)
	registerAuthCommands(app)
	registerGeneratedCommands(app)
	registerPrincipalCreateCommand(app)
	registerArtifactUploadCommand(app)
	registerSessionAttachCommand(app)
	registerActionSecretCommands(app)
	registerScriptActionCommands(app)
	registerSkillImportCommands(app)
	registerSkillMoveCommand(app)
	registerProjectAppPushCommand(app)
	registerLibraryContentCommand(app)

	return app
}

// clientFromContext builds a *mobius.Client from the credential resolved by
// authMiddleware. An empty key is accepted here; individual subcommands that
// require auth should attach the requireAuth middleware.
func clientFromContext(ctx *cli.Context) (*mobius.Client, error) {
	return clientFromContextAs(ctx, "cli", buildVersion())
}

// clientFromContextAs is clientFromContext with the X-Mobius-Client name and
// version the client reports, so the worker can name itself apart from the
// CLI in the server's usage logs. It fails when MOBIUS_API_KEY_FILE is set but
// cannot be used, so a request never goes out with no key or another one.
func clientFromContextAs(ctx *cli.Context, name, version string) (*mobius.Client, error) {
	auth := authFor(ctx)
	if auth.Err != nil {
		return nil, auth.Err
	}
	logger := newLogger(ctx.String("log-level"))
	return mobius.NewClient(
		mobius.WithBaseURL(auth.APIURL),
		auth.apiKeyOption(),
		mobius.WithLogger(logger),
		mobius.WithClientName(name, version),
	)
}

// workerClientVersion is the version in the worker's X-Mobius-Client value:
// the --worker-version flag, else the build version.
func workerClientVersion(flag string) string {
	if v := strings.TrimSpace(flag); v != "" {
		return v
	}
	return buildVersion()
}

// cliClientHeader is the X-Mobius-Client value for the CLI's own raw HTTP
// requests, the ones that do not go through *mobius.Client.
func cliClientHeader() string {
	return "cli/" + buildVersion()
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}
