# mobius-cligen

Code generator that emits `commands.gen.go` (and `commands_<group>.gen.go`) for the `mobius` CLI from the OpenAPI spec and the oapi-codegen client in `api`.

It walks every `*ClientWithResponses` method, matches it to an `operationId` in `openapi.yaml`, applies any overrides from `overrides.go`, and emits one `wonton/cli` command per operation.

Invoked via the `go:generate` directive in `cmd/mobius/app.go` and via `make generate-go-cli`. Never hand-edit the generated files.

## Customizing generated commands

All customization goes through the `overrides` map in [`overrides.go`](./overrides.go), keyed by OpenAPI `operationId`. Each entry is an `Override`:

| Field | Effect |
|---|---|
| `Skip` | Drop the operation from CLI generation. Use when the command is hand-written in `cmd/mobius`, or when the endpoint is webhook-style and not meant for interactive use. |
| `Group` | Override the subcommand group. Defaults to the operation's first OpenAPI tag. |
| `Command` | Override the leaf command name. Defaults to a name derived from the `operationId` (e.g. `listLoops` -> `list`, `getLoop` -> `get`). |
| `Description` | Override the short help text. Defaults to the OpenAPI operation summary. |
| `PathFlags` | Turn path parameters into optional flags, each with the value to send when the flag is absent. |
| `ArgDefaults` | Make the last path parameter an optional argument, with the value to send when it is left out. |

An `org_id` path parameter is not an argument: the command sends `current`, the caller's active organization. Commands in the `organizations` group are the exception and take the ID; the reads there default to `current`.

Example:

```go
var overrides = map[string]Override{
    // Hidden: hand-written elsewhere, not auto-generated.
    "openWorkerSocket": {Skip: true},

    // Rename: auto-derive keeps a redundant token the verb-stripper can't see.
    "invokeAction": {Command: "invoke"},
}
```

## Group descriptions

Group descriptions are opt-in. By default `app.Group("name")` is emitted with no description — the group name alone carries the help. To attach a short help string to a specific group, add an entry to the `groupDescriptions` map in `overrides.go`, keyed by the group name (its kebab-case tag or any explicit `Override.Group`):

```go
var groupDescriptions = map[string]string{
    "loops": "Loop definitions, versions, and runs",
}
```

## Regenerating

After editing `overrides.go`, regenerate:

```bash
make generate-go-cli
```
