# Mobius

Mobius is an agent loop platform for humans, systems, and AI agents. This repo contains the `mobius` CLI plus generated SDKs for Go, Python, and TypeScript.

## Installation

```bash
# Homebrew
brew tap deepnoodle-ai/tap
brew install mobius

# Standalone installer (macOS / Linux)
curl -fsSL https://raw.githubusercontent.com/deepnoodle-ai/mobius/main/scripts/install.sh | sh

# Go install
go install github.com/deepnoodle-ai/mobius/cmd/mobius@latest
```

Windows builds are attached to each `v*` GitHub Release as `mobius-windows-amd64.zip`.

## Get Started

Set your API key:

```bash
export MOBIUS_API_KEY=mbx_your_api_key_here
```

Or sign in from the browser with `mobius auth login --profile <name>`.

The CLI uses the first credential it finds, in this order:

1. The `--api-key` flag.
2. `MOBIUS_API_KEY_FILE`, the path of a file that holds the key.
3. `MOBIUS_API_KEY`.
4. The saved profile (`--profile`, `MOBIUS_PROFILE`, or the default).

An `--api-key` value that equals `MOBIUS_API_KEY` counts as the variable, so
`MOBIUS_API_KEY_FILE` wins over it.

`MOBIUS_API_KEY_FILE` is for a short-lived token that another program renews
by replacing the file, as Mobius Developer does for each coding agent. The CLI
reads the file on each command and again before each request, so it sends
the current token. Automatic retries of a request reuse the token from its
first attempt. Surrounding whitespace is ignored. When the variable
is set and the file is missing, empty, or unreadable, the command fails with
an error that names the variable. It never falls back to `MOBIUS_API_KEY` or a
saved profile. To replace the file safely, write a temporary file in the same
directory and rename it over the old one.

`mobius auth status` shows which credential the next command uses, for example
`Auth source: MOBIUS_API_KEY_FILE (/path/to/token)`, and the organization it is
for. It never prints the key.

Check the CLI is working:

```bash
mobius --version
mobius --help
```

Inspect the resources available in your org:

```bash
mobius agents list
mobius sessions list
mobius routines list
```

A list holds what is outside projects. Add `--projects all` to include every
project you can reach:

```bash
mobius tables list --projects all
```

Start the stock worker:

```bash
mobius worker \
    --queues default
```

Hold up to N jobs in flight from one worker process — recommended for raw
throughput, since the workers page shows it as a single saturation bar:

```bash
mobius worker \
    --queues default \
    --concurrency 5
```

Or scale by spawning N independent worker instances (one presence row per
worker) when each child needs to drain or be observed independently. This is
the advanced mode; `--concurrency` is the default and usually what you want.

```bash
mobius worker \
    --queues default \
    --workers 5
```

Each worker process auto-detects a stable `worker_instance_id` from the
runtime platform (Cloud Run revision, Kubernetes pod, Fly machine, Railway
replica, Render instance) and falls back to a per-boot UUID. Override with
`--instance-id` only when you need a fixed identifier across restarts.

The stock worker registers built-in actions like `print`, `fail`, `json`, `time`, and `random`. Run `mobius worker --help` for the full worker flags. Global flags can also be provided via `MOBIUS_API_URL`, `MOBIUS_API_KEY` (or `MOBIUS_API_KEY_FILE`), and `MOBIUS_LOG_LEVEL`.

## Push a project app

Sign in as a manager of the open project. API keys cannot draft or publish.
Check `mobius auth status` if an environment credential overrides your profile.

```sh
mobius auth login --profile work
mobius projects push-app <project-id> ./app --profile work --dry-run
mobius projects push-app <project-id> ./app --profile work
```

The CLI sends the source files, including `app.json`, and the self-contained
screen from `dist/index.html`. Inline scripts and styles in that HTML file.
The preview cannot load linked scripts or stylesheets.

Check the dry run for secrets. The CLI skips
dotfiles, hidden directories, `node_modules`, and top-level `dist`. A binary
file, a non-UTF-8 file, or a source over 512 KiB stops the push. Move the
file named in the error out of the app directory or fix it before retrying.
The API applies the same per-file limit to `package-lock.json`. Keep the
lockfile for `npm ci`. If it is too large, reduce the app's dependencies
and regenerate it.

You can send up to 300 source files totaling 4 MiB and a screen up to 2 MiB.
The complete JSON request must fit in 10,000,000 bytes after escaping.

Use `--build` on trusted code to build from the same source snapshot before
uploading. The CLI runs `npm ci --ignore-scripts`, `npm run check` and
`npm run build` locally in a temporary directory. This also runs with
`--dry-run`. Without `--build`, rebuild the screen yourself after edits.

The source bundle carries text only. Call scripts through their interpreter
(for example, `sh build.sh`) because the bundle does not preserve executable
bits. The temporary copy excludes the project's `.npmrc`. If your local
build needs that file, build in your own directory and push the resulting
screen without `--build`. Hosted builds must work from the uploaded files.

Open **App** in the project to review the draft and make it live. For hosted
apps, Mobius builds the server from the uploaded source when you publish.
Mobius rejects direct pushes of apps that use embedded chat or its tools.
Ask an assistant in a project chat to draft those apps. That assistant
answers messages inside the app.

## Documentation

- [Go API reference](https://pkg.go.dev/github.com/deepnoodle-ai/mobius/mobius)
- [Mobius docs](https://mobiusops.com/docs)

## SDKs

- Go: `github.com/deepnoodle-ai/mobius/mobius`
- Python: [`deepnoodle-mobius`](https://pypi.org/project/deepnoodle-mobius/)
- TypeScript: [`@deepnoodle/mobius`](https://www.npmjs.com/package/@deepnoodle/mobius)

The SDKs expose two layers:

- A high-level surface for common agent and worker flows: send input to agent
  sessions and follow a session's live transcript, manage sessions, turns, and nudges,
  upload artifacts and session attachments, read and synchronize agent memory,
  run WebSocket workers that execute action jobs and LLM generation jobs,
  verify and parse webhook deliveries, and deliver synthetic local webhooks.
- Generated OpenAPI bindings for the full API contract when you need a lower
  level escape hatch.

See [`docs/sdk-helpers.md`](./docs/sdk-helpers.md) for cross-language examples
of the webhook, artifact, session-transcript, and worker helpers.

Resolve a session and render a real multi-tool turn with the Go SDK:

```go
session, err := client.CreateSession(ctx, mobius.CreateSessionRequest{
	AgentId:    agentID,
	SessionKey: &conversationKey, // the same key resolves the same session
})
if err != nil { return err }
in, err := client.SendSessionInput(ctx, session.Id, mobius.SendSessionInputOptions{
	Content: []map[string]any{{
		"type": "text", "text": "Check the name and create a shortlist.",
	}},
	IdempotencyKey: inboundMessageID,
})
if err != nil { return err }
turn := in.Turn // set because the input started a new turn
for turn.Next() {
	for _, message := range turn.RenderableMessages() {
		fmt.Println(mobius.TextOf(message))
		for _, block := range message.Content {
			if tool, err := block.AsSessionToolUseBlock(); err == nil {
				normalized := mobius.NormalizeToolUse(tool)
				if normalized.ResolvedAction != nil {
					fmt.Println(normalized.ResolvedAction.Name)
				}
			}
		}
	}
}
if err := turn.Err(); err != nil { return err }
if err := turn.TurnError(); err != nil { return err }
```

Imports omitted above: `github.com/deepnoodle-ai/mobius/mobius` and `fmt`.
Sending a distinct new turn while another turn is active returns typed
`*mobius.APIError` code `session_turn_active`; wait, or send again with
`Delivery: mobius.DeliverCurrentTurn` to steer the active turn.

All three SDKs share the same retry and rate-limit handling: `429` and
`503` responses are retried transparently (respecting `Retry-After`), and
`429`s that can't be retried surface as a typed `RateLimitError` carrying
the server's rate-limit headers. See [`docs/retries.md`](./docs/retries.md)
for the full policy.

## Development

```bash
make build-cli       # local mobius binary at bin/mobius
make release-cli VERSION=0.1.0  # cross-build release artifacts into dist/
make tools           # install codegen tools
make generate        # regenerate Go / Python / TypeScript clients from openapi.yaml
make generate-check  # verify committed generated files match the spec
make test            # run every language's test suite
```

Release tags are namespaced by package target:

- `vX.Y.Z` publishes the CLI binaries and updates the Homebrew tap.
- `npm-vX.Y.Z` publishes `@deepnoodle/mobius` to npm.
- `pypi-vX.Y.Z` publishes `deepnoodle-mobius` to PyPI.

## Security

See [SECURITY.md](SECURITY.md) for how to report vulnerabilities.

## License

Apache License 2.0 — see [LICENSE](LICENSE).
