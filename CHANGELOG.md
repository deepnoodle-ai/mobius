# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/).

Mobius is pre-1.0 and follows SemVer's 0.x rules: the minor version carries
breaking changes, and patch releases are additive or fixes only. Pin at least
the minor version.

## [Unreleased]

## [0.18.1] - 2027-01-02

### Added

- `mobius artifacts upload --project-id` puts a file straight into a project;
  `--name` is its path, folder included. The output now carries `file_id`. In
  Go, use `CreateArtifactOptions.ProjectID`.
- `mobius library create-file` takes `--place` and `--place-id`, and moves a
  file that is already in the Library there.

## [0.18.0] - 2027-01-01

Breaking: `mobius library get-file-content` now writes the file.

### Added

- [`mobius projects push-app`](README.md#push-a-project-app) pushes a local
  build as a draft. Review it and make it live in Mobius.
- `mobius monitors` lists a project's monitors, their sources, schedule, and
  status, and what each one found. It is read only for now.
- `mobius channels list` finds the channels you are in, or every public one with
  `--scope public`.
- `--projects all` on `tables list`, `routines list`, and `channels list` covers
  every project you can reach. Each item then carries `project_name`.
- `mobius organizations get` shows the organization you are signed in to. The ID
  is optional there and on `organizations get-context`.

### Changed

- `library get-file-content` writes the file to stdout, not a link to it. Pass
  `--url` for the link and the file's type and size.
- Tables fit the terminal by leaving out columns. IDs, links, and the next
  cursor are never cut short, and `access_version` is hidden.

### Fixed

- `auth login`, `auth list`, and `auth status` name the organization. Profiles
  saved earlier get theirs the first time you run `auth list` or `auth status`.
- `auth status` no longer says that a coding agent's own token is rejected
  (#277).
- `actions invoke` waits as long as `--timeout-seconds` asks, up to 120 seconds.
  It used to give up after 60 seconds and lose the result, while the action kept
  running and could still be charged. In the Go SDK, so does
  `RawClient().InvokeActionWithResponse`.

## [0.17.0] - 2026-12-30

Breaking: the server changed how it answers several operations on 2026-12-30.
Releases up to 0.16.1 fail on the ones under Fixed.

### Changed

- Role names are lowercase: `admin`, `user`, `viewer`, `owner`. The server
  refuses the capitalized names in requests. Integration categories changed the
  same way, such as `email_and_calendar`.
- Every list comes in pages of 50 by default and 100 at most. `next_cursor` is
  always present and is null on the last page, so the generated Go type is a
  pointer. List principals takes a cursor.
- In the generated Go client, `SendSessionInput` and the newly paged lists take
  a params argument, and `SessionInputRequest` has no `IdempotencyKey`.

### Fixed

- Go: `CreateSession` returned an error each time it made a new session, because
  the server now answers 201.
- Sending session input with an idempotency key was refused with a 400. The key
  now goes only in the `Idempotency-Key` header.
- Listing role assignments or an agent's skills returned only the first 50. The
  helpers now read every page.
- Python: a channel agent knew the names of only the first 50 members of a
  channel. It now reads them all.

## [0.16.1] - 2026-12-30

### Changed

- `computer.bash` returns up to 256 KiB of each stream when the call sets
  `max_output_bytes`, so a workflow's script step can read a large result
  whole. The limit was 128 KB. A call that names no size still gets 64 KB.

## [0.16.0] - 2026-12-30

Breaking: many API operations have new addresses, and the old ones are gone.
Update the SDK or CLI together with the server: this release calls only the new
addresses, and earlier releases call only the old ones. Curated helper names and
arguments stay the same, except for updating a skill. Code that uses the
generated Go client or calls the API directly must change.

### Changed

- Organization settings now live under `/v1/orgs/{org_id}`: principals, roles,
  role assignments, API keys, action invocations, billing usage events, and the
  storage quota (`/v1/orgs/{org_id}/storage-quota`). Send `current` as the
  `org_id` for the organization your key belongs to. The SDK helpers and the CLI
  send it for you, so no command takes a new argument.
- The permission catalog is at `/v1/catalog/permissions`.
- An agent's skills are at `/v1/agents/{agent_id}/skills` (was
  `skill-assignments`).
- Table row operations are under `/v1/tables/{table_id}/rows/` (`query`,
  `search`, `upsert`, `bulk`), and artifact versions are at
  `/v1/artifacts/{artifact_id}/versions`.
- Routine occurrences are at `/v1/routines/{routine_id}/occurrences`, with `-`
  for any routine, in place of the `routine_id` filter. `mobius routines
  list-occurrences` still works without a routine, and `get-occurrence` gains an
  optional `--routine-id`.
- A routine proposal is at `/v1/me/routine-proposals/{proposal_id}`.
- `markSessionRead` and `markRoutineRead` are now `updateSessionReadState` and
  `updateRoutineReadState`: `PATCH .../read-state` in place of
  `POST .../read-mark`. The commands are still `mark-read`.
- Stopping a session's event subscriptions is now `cancel`, for one
  (`.../event-subscriptions/{subscription_id}/cancel`) or all of them
  (`.../event-subscriptions/cancel`).
- `updateSkill` is now `PATCH` and changes only the fields you send. It also
  moves a skill between projects, with `project_id` sent on its own, and replaces
  `updateSkillProject`. `UpdateSkill`, `update_skill` and `updateSkill` take an
  `UpdateSkillRequest`. `mobius skills update` no longer requires `--name` and
  `--instructions`, and drops `--owner` and `--visibility`, which an update does
  not accept. `mobius skills move` works as before.
- Path parameters named `resource_id` have real names, such as `agent_id` and
  `role_id`. In the generated Go client, `IDParam` is replaced by
  `AgentPathParam`, `RolePathParam` and others. CLI arguments keep their
  positions.
- Go: the Git credential and workflow script calls use `/v1/computers/...`.

### Added

- Synced `openapi.yaml`: interaction specs take a
  `presentation` and a `recommended` choice, and responses take `coding_choice`
  (`mobius interactions respond --coding-choice`).

## [0.15.0] - 2026-12-23

Breaking: `ImportSkill` in Go takes `*ImportSkillOptions` (with `Name` and
`Files`) in place of a name string, and `ListSkills` takes
`*ListSkillsOptions`.

### Added

- `computer.git.clone` supports `extra_refs`, blobless `partial: true` clones,
  and a workspace-local bare object cache under `.git-cache/` for faster
  repeated checkouts across runs (#289).
- Python: `ChannelAgent`, a helper for being an agent in a Mobius channel.
  It pairs, holds the channel stream, acks safely, posts replies through a
  crash-safe outbox, and asks questions whose answers return as wakes, with
  explicit `to`, `expects_reply_from` and `reply_to`.
- Synced `openapi.yaml` with `mobius-cloud` `main`:
  - Skills carry a `bundle` of supporting files and Agent Skills frontmatter
    (`mobius skills create` and `update` take `--bundle`).
  - Routines take `required_skill_ids`, skills loaded before each turn
    (`--required-skill-ids`).
  - Skill lists are paged (`mobius skills list --limit --cursor`).
- Synced `openapi.yaml` with `mobius-cloud` `main` (`b091366bab`):
  - Channel wakes: `declineChannelWake` (`mobius channels decline-wake`) lets an
    agent decline a wake with a reason.
  - External agents: `independent` flag on `ExternalAgent` and
    `replaceProjectExternalAgents` (`--independent`); `catalog list-providers`
    adds `--summary`; `library list` sort adds `modified`.
- Synced `openapi.yaml` with `mobius-cloud` `main` for explicit messaging:
  channel posts take `to`, `expects_reply_from` and `reply_to`
  (`mobius channels create-message --to --expects-reply-from --reply-to`), and
  messages and agent wakes report who a post was for and what it answers.
- `mobius skills import` takes a skill folder, or the `SKILL.md` inside one,
  and sends its supporting files. The import helpers in all three SDKs take
  `files`.

### Fixed

- `ListSkills` in all three SDKs follows every page, so orgs with more than
  one page of skills get all of them.

## [0.14.0] - 2026-12-18

Breaking: the action-invocations filter is now `computer_id` (was
`environment_id`), so `ListActionInvocationsOptions` renames that field in all
three SDKs. `copySkill` (`mobius skills copy`) is gone; use `mobius skills move`.
The agent member operations (`mobius agents add-members`, `remove-member`,
`update-member`) are gone: set access with `access` on create and copy, and a
role with `role` on update. `UpdateAgentRequest` drops `project_id`.

### Added

- Synced `openapi.yaml` with `mobius-cloud` `main` (`679e587d7`, then `b1feabdea6`):
  - Library copies: `copyLibraryFile` and `copyLibraryFolder` (`mobius library copy`, `copy-folder`).
  - `updateSkillProject` moves a skill into or out of a project (`mobius skills move`).
  - Agents gain `memory_mode`, `role`, and `use_speaker_calendar` on update; approvals accept `edited_text`.
  - Live data streams: `ingestLiveStreamEvent`; external agents gain `closeExternalAgentStream`, `revokeProjectAgentTokens`, and background status.
  - Widgets on chat and channel messages, with `widget_submission` on session input and channel posts.

### Removed

- Library spaces: the `space_id` filter is gone, and the `space` place is refused (kept in the enum for installed apps).
- Agent members: `addAgentMembers`, `removeAgentMember`, and `updateAgentMember`.

### Fixed

- A computer command whose `dir` does not exist now says so, instead of `fork/exec /usr/bin/bash: no such file or directory` (#282).
- `mobius channels create-message` sends a post with no `--body` when it attaches files or answers a view; the server decides.
- The CLI accepts `0` for a required integer, such as `channels set-live-reply --revision 0`.
- Python: generated enums accept values they do not know, so a newer server's response still parses (#278).

## [0.13.0] - 2026-12-10

Breaking: `mobius-cloud` retired the Blueprints endpoints (mobius-cloud #3816).
The `blueprints` CLI group and the curated blueprint helpers are gone from all
three SDKs (`ApplyBlueprint`, `ListBlueprintBindings`, `SetBlueprintProtection`,
`DeleteBlueprint`, and their option types).

### Added

- Synced `openapi.yaml` with `mobius-cloud` `main` (`bf5e3062d`):
  - Agent turns held by Mobius: `listAgentTurns`, `getAgentTurn`, `createLocalAgentTurn`, and accept/decline/hold/complete/fail/upsert-messages operations (`mobius agents ...`).
  - Channels: file uploads (`createChannelUpload`, `deleteChannelUpload`, `getChannelFileContent`) and live replies (`setChannelLiveReply`, `deleteChannelLiveReply`).
  - Table saved views: list/get/create/update/delete (`mobius tables ...`).

### Removed

- Blueprint operations: `applyBlueprint`, `listBlueprintBindings`, `setBlueprintProtection`, `deleteBlueprint`.

## [0.12.0] - 2026-12-03

Breaking: `ExternalAgentAccessToken.scope` is now a required response field,
matching `mobius-cloud` `main` (`120068b15`). Strict parsers (such as Python's
Pydantic model) reject token exchange responses from older Mobius servers that
omit `scope`.

### Added

- Synced `openapi.yaml` with `mobius-cloud` `main` (`120068b15`):
  - External agent token scoping: `scope` (`bridge` | `agent`) on `exchangeExternalAgentToken` (`mobius external-agents token --scope`) and `ExternalAgentAccessToken`, plus `agent_id` on `ExternalAgent`, `ProjectExternalAgentResult`, and `ExternalAgentAccessToken`.
  - Channel stream updates: `capabilities` and `activity_level` query parameters on `streamChannels`, and `online` on `external_agent.status` stream frames.
  - External agent access (`x-external-agent: true`) on `invokeAction`, `listCatalogActions`, and `getCatalogAction`.
- The `mobius` CLI reads its key from `MOBIUS_API_KEY_FILE`, after `--api-key`
  and before `MOBIUS_API_KEY` and the saved profile. It reads the file on each
  command and before each request; an unusable file is an error, never a
  fallback. See README.md.
- Go SDK: `WithAPIKeyFunc` supplies the API key before each request and worker
  socket dial, for keys that are renewed while the client runs.

### Changed

- `ExternalAgentAccessToken.scope` is now required in the token exchange
  response schema.

### Security

- `mobius worker` also removes `MOBIUS_API_KEY_FILE` from its environment at
  startup, so commands a job starts do not learn the key file's path.

## [0.11.1] - 2026-12-02

### Added

- Project reads: `listProjects`, `getProject`, and `searchProject`, with the
  `mobius projects list`, `get`, and `search` commands. Organizations without
  projects turned on get 404.

## [0.11.0] - 2026-12-01

Breaking: syncs the access reshape in mobius-cloud. Resources now say what
the caller may do in `viewer_actions` (`view`, `work_with`, `manage`,
`stop`).

### Added

- `viewer_actions` on resources, and the posture `shared_with_everyone`.
- Library folder operations: `listLibraryFolders`, `createLibraryFolder`,
  `deleteLibraryFolder`, and `moveLibraryFolder`. CLI: `library list-folders`,
  `create-folder`, `delete-folder`, and `move-folder`.
- Library trash: `restoreLibraryFile` (`library restore`), `permanent` on
  `deleteLibraryFile`, `trashed` on `listLibraryFiles`, and `project` places.
- `project_id` on sessions (with `projects=all`), routines (with occurrence
  filter and moves), tables (with moves), artifacts (`place=project`),
  interactions, channels (`project_closed`), and invocation/billing filters;
  `project_name` on agents, sessions, and interactions.
- Project skills and assistants: `copySkill` (`skills copy`), `project_id` on
  skills (create, list filter) and agents (`visibility: project`, create, list
  filter, `grant_connection_id`), and `replaces_org_skill` on `Skill`.
- `acceptRoutineResponsibility` (`routines accept`) and `RoutineAcceptance`.
- `Artifact.front_matter`, `Interaction.sign_in_request`
  (`BrowserSignInRequest`), and `channel.alert` stream frames
  (`ChannelAlertReason` and `alert_reason`).

### Changed

- `IntegrationCategory` has new values (`Email and calendar`, `Files`,
  `Developer tools`, and others). The old values are gone.
- Library spaces are addressed by space ID: `group` places become `space`,
  and the `group_id` list filter becomes `space_id`.

### Removed

- The retired access fields: `controls` on sessions, tables, computers,
  skills, and actions; `Agent.can_edit`; `can_manage` on workflows and
  assistant member lists; `Routine.available_actions`;
  `Session.viewer_access`; and the posture `shared_by_you`. Read
  `viewer_actions` instead.
- `listArtifactFolders`, `createArtifactFolder`, and `deleteArtifactFolder`
  (`/v1/artifact-folders`). CLI: `artifacts folders`, `artifacts mkdir`, and
  `artifacts rmdir`. Use the `library` folder commands. Unlike `rmdir`,
  `library delete-folder` does not refuse a non-empty folder: it moves every
  file in it, subfolders included, to the trash. Preview with `--dry-run`.

### Fixed

- `environment.git.clone` into a reused workspace updates the existing
  checkout in place instead of deleting it on retry, which discarded
  uncommitted and unpushed work. It refuses a destination holding anything
  else.
- The spec no longer lists `can_edit` as a required `Agent` field. The
  property was removed earlier, so strict validators rejected every agent.

## [0.10.0] - 2026-11-25

Breaking: syncs the next round of the API reshape in mobius-cloud
([#2627](https://github.com/deepnoodle-ai/mobius-cloud/issues/2627)). The
removed operations no longer exist in production.

### Removed

- `updateArtifact` (`PATCH /v1/artifacts/{id}`) and its `UpdateArtifactRequest`
  schema. CLI: `artifacts move`. Use `mobius library rename` (see Added).
- `getOAuthReturnOrigins` and `replaceOAuthReturnOrigins`, the org setting
  they managed, and the SDK helpers wrapping them (`GetOAuthReturnOrigins`,
  `ReplaceOAuthReturnOrigins` and Python/TS twins). CLI:
  `organizations get-oauth-return-origins` and
  `organizations replace-oauth-return-origins`. Every provider connection now
  finishes in Mobius, so nothing read the setting.
- `createSessionEventSubscription`, `getSessionEventSubscription` and
  `listSessionEventDeliveries`, with their schemas. CLI:
  `sessions create-event-subscription`, `sessions get-event-subscription`,
  `sessions list-event-deliveries`. Assistants subscribe through their own
  tools; listing and stopping subscriptions stays.
- The `http_subscriber` interaction consumer: `consumer` on
  `createInteraction` (`interactions create --consumer`), and the
  `ConsumerInput`, `HttpSubscriberConsumerInput` and `HttpSubscriberConsumer`
  schemas. It never delivered a callback.

### Changed

- `Artifact` carries `file_id` for any version of a file in the Library.

### Added

- `listCatalogProviders` (`GET /v1/catalog/providers`), the integration
  provider catalog. CLI: `catalog list-providers`.
- The Library operations under `/v1/library/files`, and the `mobius library`
  command group. `library rename` replaces `artifacts move`; `library move`
  shares a file into the team's files or takes it back. See
  `mobius library --help`.

## [0.9.0] - 2026-11-25

Breaking: syncs the API reshape in mobius-cloud
([#2627](https://github.com/deepnoodle-ai/mobius-cloud/issues/2627)). The
previous CLI calls routes that no longer exist in production.

### Removed

- `invokeAgent`, `startTurn`, `nudgeSession`, `appendSessionMessages`, inline
  SSE on those POSTs, and the SDK helpers wrapping them (`InvokeAgent`,
  `InvokeAgentStream`, `StartTurn`, `NudgeSession` and Python/TS twins). CLI:
  `agents invoke`, `sessions start-turn`, `sessions nudge`, `sessions append-messages`.
- The 11 integration operations (the `mobius integrations` group),
  `deleteInteraction` (`interactions delete`), `getRoutineThread`
  (`routines get-thread`).

### Changed

- Org-scoped routes moved to `/v1/orgs/{org_id}/…`. `organizations get-context`,
  `replace-context` and `get-oauth-return-origins` take an `ORG_ID` argument
  (`current` for the active org). The SDK helpers use `current`.
- `environment.bash` no longer sets `MOBIUS_JOB_LEASE_TOKEN`. The Git
  credential socket finds the caller's job from its parent processes, and
  ignores any lease the caller sends.
- Git credentials and action calls in a job work only on Linux and macOS,
  where the worker can tell which process is calling.

### Added

- `sendSessionInput` (`POST /v1/sessions/{id}/inputs`, `delivery` `new_turn` or
  `current_turn`): SDK `SendSessionInput` returns a `SessionInput` whose `Turn`
  follows a new turn; CLI `sessions send-input`. A `CreateSession` helper
  resolves the session first. See [docs/sdk-helpers.md](./docs/sdk-helpers.md).
- `viewer_actions` (`ViewerActions`: `view`, `work_with`, `manage`, `stop`) on
  more resource responses, so clients can gate actions on the caller's access.
- Workflow script steps can call the actions they declare: `mobius actions
  run`, `mobius actions describe`, and `from mobius import actions` in a
  managed computer, through a new worker socket (`MOBIUS_ACTION_SOCKET`).
  See SECURITY.md for what this does and does not protect.
- `Client.CreateScriptCall` and `Client.DescribeScriptAction`.

## [0.8.0] - 2026-11-25

### Removed

- `PATCH /v1/resources/{resource_type}/{resource_id}/ownership`
  (`updateResourceOwnership`), its request/state schemas, and the
  `mobius resources` command group.
- `channels` on agent messaging settings and binding requests (and the
  `--channels` flag). Channel settings now decide which assistants answer.
- The interaction review gate: `reviewInteraction`, the `in_review` status,
  the `review` resolution policy, review fields on interactions, and the
  `assign_work` kind.
- `getSessionTurnLive` and `SessionLiveSnapshot`.
- System skills: `include_system` on `listSkills`, and the SDK option for it
  (`ListSkillsOptions` in Go and TypeScript, `include_system` in Python).
- `output_folder` on agent and routine requests, `owner` on create-agent,
  visibility and member changes on update-agent, and `container` on tables.

### Added

- `q` on `listSessions` for full-text search over titles and message text, in
  the Go, Python, and TypeScript helpers and `mobius sessions list --q`.
  Matching responses carry `snippets`.
- `request_takeover` interaction kind with a `computer_takeover` card
  (`ComputerTakeoverRequest`), created only by Mobius.
- `workflow_step` on catalog actions.
- `created_by` filter on `listArtifacts` (`mobius artifacts list --created-by`).
- `monday` agent messaging provider.
- `$contains` table query operator for `array` and `multi_select` columns.
- New optional response fields: `active_chat_count` on agents, `implied_by`
  on catalog actions, `agent_id` on artifacts, `source` on table columns,
  `reason` on failed session steps, `file_id`/`current_id` on artifact
  lineages; `workflow` blueprint resources and a `removed` change action.
- Channels for scripts and external agents: get a channel, list members and
  messages, find, post, react, mark read (`mobius channels`), and stream
  (SDK only).
- External agents: connect with a pairing code, exchange a token, get,
  delete, and report status (`mobius external-agents`), and replace a
  project's agents (`mobius channels replace-external-agents`). See mobius-cloud
  `docs/design/external-agents-in-channels.md`.
- One external agent in many channels: `channels` on `ExternalAgent` and on
  each project agent's result, the `external_agent.channels` stream frame,
  and `replaceProjectExternalAgents` (`mobius external-agents
  replace-agents`), which replaces a project's agents with no channel named.
  See mobius-cloud `docs/design/external-agents-in-many-channels.md`.
- Agent email inbox: summary, messages, threads, update, and delete
  (`mobius agents get-inbox` and related commands).
- `email_replies` on agents (required in responses), `file` table column
  type, `stop_reason` on turns, `action_await` on transcript turns,
  `status_reason` on integrations, compaction thresholds on models and
  sessions, `funding_hold_reason` on event subscriptions.

### Changed

- Getting a session or routine no longer writes a read mark; post to
  read-mark instead (the `X-Mobius-Safe-Read` header is gone).
- `listRoutines` without `status` now returns only active and paused
  routines; name `completed` or `cancelled` to see those.

## [0.7.1] - 2026-11-09

### Added

- `mobius worker` registers and advertises each stock computer action under
  both names, `computer.*` and `environment.*` (`computer.bash`,
  `computer.files.read`, ...). Both run the same code. An explicit
  `--actions` list naming one name advertises the other too.
- `--computer-id` and `MOBIUS_WORKER_COMPUTER_ID`. The old `--environment-id`
  (now hidden) and `MOBIUS_WORKER_ENVIRONMENT_ID` still work; if both are set
  and differ, the worker refuses to start. The wire protocol is unchanged.

## [0.7.0] - 2026-11-09

### Removed

- `GET /v1/sessions/{session_id}/stream` (`streamSession`) and the
  `mobius sessions stream` command. Follow a session with the transcript stream
  (`streamSessionTranscript`, `mobius sessions stream-transcript`), resuming
  from `resume_cursor` or the last event `id`.
- The `generation.delta` session stream frame and the `GenerationDeltaFrame`
  type. Streamed text arrives as `message.delta`, also on the inline
  `startTurn` and `invokeAgent` streams. The worker socket's `generation.delta`
  frame is unchanged.

### Added

- `emitted_at` on `message.delta`. The server merges a block's deltas for up
  to 50 ms or 2 KiB per frame.
- `SessionStreamFrame`, the inline `startTurn` and `invokeAgent` stream frame,
  includes `message.upsert`, `message.block`, `message.block.patch`, and
  `message.delta` (Go: `AsMessageDeltaFrame` and the others).
- `controls` (`ResourceControls`: `can_edit`, `can_delete`) on sessions,
  actions, action catalog entries, interactions, skills, and tables: what the
  caller may do to each.
- `CancelSessionRequest` with `shown` (`ShownTurnRevision`), and
  `mobius sessions cancel --shown`: a stopped reply is saved through what the
  person had on screen.
- `configure` in a routine's `available_actions`: it permits changing the
  instructions, watched event, accounts, and raising limits.

### Changed

- Go: the generated `CancelSessionWithResponse` takes a request body, which
  breaks code that calls it through `RawClient()`. Pass
  `api.CancelSessionJSONRequestBody{}`. `Client.CancelSession` is unchanged.
- Routine pause and resume can return `204` with no body, when an administrator
  who may stop the routine but not read it makes the call.
- Agent commits in managed environments are authored as
  `Mobius Agent <noreply@mobiusops.com>` (was `noreply@mobiusops.ai`). Docs,
  the security contact, and the Homebrew formula homepage now point at
  mobiusops.com.

## [0.6.0] - 2026-11-05

### Added

- Background helpers in session streams: the `helper.upsert` stream frame,
  `helpers` on the session transcript, and the `SessionHelper`,
  `SessionHelperStep`, and `SessionToolHelper` types (Go, Python, TypeScript).

### Security

- `mobius worker` removes `MOBIUS_API_KEY` from its environment at startup and,
  on Linux, marks itself non-dumpable, so commands a job starts no longer
  inherit the key or read it from `/proc/<pid>/environ`. A command with root or
  passwordless sudo still can. See SECURITY.md.
- `mobius git-credential-helper` needs no API key: it asks the worker for a
  token over a private Unix socket (`MOBIUS_GIT_CREDENTIAL_SOCKET`). The worker
  writes the helper's git config at startup; `environment.git.clone` now sets
  only the commit identity. See SECURITY.md.

### Changed

- Removed five operations the platform deleted: `GetAPIKey`, `ListTurnMessages`,
  `PreviewAgentVisibilityChange`, `ReplaceAgentMembers`, and
  `DeleteAgentMessagingBinding` (Go, plus Python and TypeScript types), and the
  matching CLI commands. See [#243](https://github.com/deepnoodle-ai/mobius/pull/243).
- Breaking: job scripts that call the `mobius` CLI with the worker's key stop
  working. The key is for the worker alone.
- Breaking: `environment.artifact.publish` requires an active job lease and no
  longer falls back to an org upload without one. Its retired
  `source_artifact_id` input is removed.

### Fixed

- `environment.git.clone` with `commit` or `fetch_ref` also fetches the
  remote's branches, as a plain clone does, so a full-depth pull request
  checkout can run `git diff origin/main...HEAD`. If that fetch fails, the
  clone still succeeds at the requested commit.

## [0.5.1] - 2026-10-28

### Added

- Requests to the Mobius API, worker sockets included, send `X-Mobius-Client`
  (`sdk-go/`, `sdk-python/`, `sdk-ts/`, `cli/`, or `worker/` plus a version)
  for server usage logs. Go: `WithClientName` overrides it. Synthetic webhook
  deliveries to your own endpoint do not send it.

### Fixed

- TypeScript: the worker socket handshake now sends the API key.

## [0.5.0] - 2026-10-24

### Changed

- Go: `ListCatalogModels`, `ListCatalogModelsWithResponse`, and
  `NewListCatalogModelsRequest` take a `*ListCatalogModelsParams` argument
  (pass `nil` for the previous behavior).
- `listPrincipals` returns only API clients (standalone `service`
  principals); `kind=agent` and `kind=system` return an empty list.
- `createAPIKey` binds only to API-client principals and rejects tag keys
  starting with `mobius:` or `mobius/`. Revoking an Owner-scoped key requires
  an organization Owner.
- `updateResourceOwnership` on a `session` always returns 409: a chat's audience
  is set when it starts. Audience-confirmation rows' `allowed_actions` may hold
  a single entry (`minItems` 2 to 1).
- `show_progress_updates` on agent channel bindings is ignored on write and
  always true on read.

### Added

- `listCatalogModels` takes `capability` (`text` | `voice`); new
  `ModelCapability` schema (`mobius catalog list-models --capability`).
- Transcript stream frames `voice_call.started` and `voice_call.ended`, turn
  kind `voice`, and error code `voice_call_active` for sends during a call.

## [0.4.0] - 2026-10-23

### Changed

- Compacting a session (`CompactSession`) now queues a `compaction` turn that
  runs in turn order; it returns the session as queued and 409s when
  compaction is disabled. Follow progress on the session's turns.
- `SessionCompactionStatus` drops `started_at`, `deadline`, `from_sequence`,
  `through_sequence`, and `message_count`; `in_progress` is deprecated and
  always false. Read `compacting` / `kind` on turns instead.
- `SessionCompactionPolicy.summary_model` is deprecated and ignored.
- The platform default per-turn timeout is now 1800s (was 600s).

### Added

- Agent turns (and turn stream rows) gain `kind` (`agent` | `compaction`)
  and `compacting`; turns also report `credits_spent_milli`.
- `streamSessionTranscript` accepts `tail=true` to start at the session's
  current end instead of replaying history (`mobius sessions stream-transcript --tail`).

## [0.3.0] - 2026-10-20

### Changed

- Artifact listings default to `latest_only=true`: each file's current
  version, without trashed files. Pass `latest_only=false` for every version.
  Only an explicit `true` adds the lineage fields.
- Approving a routine proposal takes `RoutineProposalApproval`, which replaces
  `RoutineSharingConfirmation` and can carry the owner's edits (name,
  instructions, schedule, ceilings, followers, connection bindings).
- An administrator reading someone else's private action invocation no longer
  sees `error_message`; `error_type` stays.

### Added

- `GetRoutineProposal` (`GET /v1/routines/proposals/{proposal_id}`) for the
  proposed owner.
- Routine runs gain a `blocked` status, `next_attempt_at`, and
  `connection_bindings`.
- Action invocations carry `connection_id` and `grant_id`, filter by
  `connection_id`, and add a `place` owner kind for chat-app chats.
- Library listings take `place` (`company` or `personal`); artifact downloads
  take `disposition` (`inline` or `attachment`).
- Session listings take `per_agent_limit`; sessions gain an `assistant`
  source; the stream can close with `access_ended`.
- Billing usage events take `charged_only`.
- Turn usage adds `total_tokens` and is recorded on failed turns too.

### Fixed

- Brokered git calls in a session workspace (`environment.git.fetch`, the
  PR-commit checkout, a second clone) no longer print a 403 from the global
  credential helper before succeeding
  ([#234](https://github.com/deepnoodle-ai/mobius/pull/234)).

## [0.2.3] - 2026-10-07

### Added

- `ListCatalogActions` takes an optional `agent_id`
  (`catalog list-actions --agent-id`) to judge readiness from that agent's
  account grants, including team-managed ones. Go's `Client.ListActionCatalog`
  is unchanged ([#230](https://github.com/deepnoodle-ai/mobius/pull/230)).
- Agent messaging supports Microsoft Teams (`microsoft_teams`), and Slack and
  Teams bindings gain `show_progress_updates` (default false).
- A session read returns `chat_app` with the Slack, Teams, or Telegram
  conversation behind it, and integrations carry an `identity_label`.

### Changed

- Embedded OAuth return is disabled for every organization: connect requests
  with `return_url` fail with `400 embedded_return_disabled`.

### Fixed

- A session workspace worker now sends the job lease when it downloads an
  artifact, so a person's private uploads no longer 404 in the workspace. Go
  adds `DownloadArtifactToFileWithLease`
  ([#225](https://github.com/deepnoodle-ai/mobius/pull/225)).

## [0.2.2] - 2026-10-04

### Fixed

- A Sprite worker woken from an idle pause now holds the Sprite warm for the
  keep-warm window. Before, the Sprite could pause again before the worker
  reconnected, and the job that woke it failed as worker-unavailable
  ([#228](https://github.com/deepnoodle-ai/mobius/pull/228)).

## [0.2.1] - 2026-10-04

### Added

- Organizations can schedule, inspect, and cancel deletion
  (`organizations schedule-deletion` / `get-deletion` / `cancel-deletion`).
- Sessions and routines expose read marks (`mark-read`), routines can fetch a
  single occurrence, and actions can fetch a single direct invocation.
- Session tool blocks carry a `display` summary (`SessionToolDisplay`), and the
  event catalog reports `default_for` follow targets for new routines
  ([#226](https://github.com/deepnoodle-ai/mobius/pull/226)).

## [0.2.0] - 2026-09-25

### Added

- Connection governance, explicit agent grants and defaults, and multi-account
  routine bindings are available across the generated clients and CLI
  ([#216](https://github.com/deepnoodle-ai/mobius/pull/216)).
- Sessions can manage durable event subscriptions and inspect deliveries, and
  clients can create session artifact references and list artifact versions
  ([#216](https://github.com/deepnoodle-ai/mobius/pull/216)).
- Artifact lineage and explicit parent-version uploads are exposed alongside
  Library source and delivery provenance
  ([#216](https://github.com/deepnoodle-ai/mobius/pull/216),
  [#217](https://github.com/deepnoodle-ai/mobius/pull/217)).
- Event routines can follow, list, and resume stable threads and preview custom
  follow keys
  ([#218](https://github.com/deepnoodle-ai/mobius/pull/218),
  [#219](https://github.com/deepnoodle-ai/mobius/pull/219)).
- Library files can be renamed or moved (`updateArtifact`), listed by folder,
  and grouped under declared folders; sessions can delete their last turn and
  stage PDFs up to 100 MiB in chunks; messages carry a resolved `author`
  ([#223](https://github.com/deepnoodle-ai/mobius/pull/223)).
- Go, Python, and TypeScript clients add `UploadSessionPDF` /
  `upload_session_pdf` / `uploadSessionPdf` (8 MiB staged parts, up to
  100 MiB), their part/complete primitives, and `DeleteSessionTurn`
  ([#223](https://github.com/deepnoodle-ai/mobius/pull/223)).
- CLI folder commands: `mobius artifacts folders`, `mkdir`, `rmdir`, and
  `move`, plus `--folder` and `--no-recursive` on `artifacts list`
  ([#221](https://github.com/deepnoodle-ai/mobius/pull/221)).
- `output_folder` on routine and agent create, update, and read shapes, with
  `--output-folder` on the matching CLI commands: the Library folder a
  routine's or assistant's files are saved to
  ([#221](https://github.com/deepnoodle-ai/mobius/pull/221)).

### Changed

- **Breaking.** Interactions ask a list of `questions` and responses carry
  per-question `answers` (the outcome is an answer list); callers can no longer
  attach an `agent_tool` consumer, which is now runtime-only
  ([#223](https://github.com/deepnoodle-ai/mobius/pull/223)).
- **Breaking.** Integration connect responses use `kind` instead of `type`;
  agent `integration_access` is replaced by explicit grants and defaults; and
  routines use exact `source_bindings` and `connection_bindings` instead of
  `integration_id` and `act_as_user_providers` ([#216](https://github.com/deepnoodle-ai/mobius/pull/216)).
- Managed environment Git actions and the Git credential helper send the
  active job lease so automatic Sprite workspaces can broker GitHub credentials
  through the agent's live connection grant
  ([#222](https://github.com/deepnoodle-ai/mobius/pull/222)).
- Routine responses expose custody posture, audience, and caller actions, and
  private sharing accepts explicit audience-expansion confirmation
  ([#216](https://github.com/deepnoodle-ai/mobius/pull/216)).

## [0.1.0] - 2026-09-09

### Added

- Session attachments in Python and TypeScript:
  `create_session_attachment` / `delete_session_attachment` and
  `createSessionAttachment` / `deleteSessionAttachment`, matching the Go and
  CLI surfaces that shipped in 0.0.62
  ([#213](https://github.com/deepnoodle-ai/mobius/pull/213)).

### Changed

- Releases now bump the minor version for breaking changes rather than the
  patch version, which 0.0.x releases had been doing — 0.0.62 renamed loops to
  routines and 0.0.61 reshaped the CLI, both as patch bumps. Nothing in this
  release is breaking; the version is the reset.

## [0.0.62] - 2026-09-09

### Added

- Resource ownership is now explicit across configuration and work roots:
  clients expose typed owner, visibility, container, posture, and ownership
  transition contracts. New resources default to private person custody
  ([#202](https://github.com/deepnoodle-ai/mobius/pull/202)).
- `ParseSigningSecret` / `parse_signing_secret` / `parseSigningSecret` decode
  one-time `whsec_` reveals into the raw 32-byte HMAC key used by delivery
  signing and verification
  ([#203](https://github.com/deepnoodle-ai/mobius/pull/203)).
- Routines, the replacement for loops: lifecycle, occurrences, and proposals in
  all three clients and as the `routines` CLI group
  ([#205](https://github.com/deepnoodle-ai/mobius/pull/205)).
- `mobius sessions attach SESSION_ID PATH` and Go's `CreateSessionAttachment` /
  `DeleteSessionAttachment` cover the multipart session attachment endpoint,
  which had no CLI or helper surface. See `docs/sdk-helpers.md`
  ([#209](https://github.com/deepnoodle-ai/mobius/pull/209)).
- The CLI generator now warns when a spec operation produces no command, so a
  raw-body operation can no longer drop out of the CLI silently
  ([#209](https://github.com/deepnoodle-ai/mobius/pull/209)).
- Org context: the business background every agent in the org receives in its
  system prompt. Any member may read it; replacing it requires Admin or Owner
  ([#208](https://github.com/deepnoodle-ai/mobius/pull/208)).
- Routine custody and history: routine principals, change history, and run-now,
  with their supporting schemas
  ([#208](https://github.com/deepnoodle-ai/mobius/pull/208)).

### Changed

- **Breaking.** The default API base URL is now `https://api.mobiusops.com` in
  all three SDKs and the CLI, replacing the legacy `api.mobiusops.ai` host.
  Callers that never set an explicit base URL pick this up on upgrade
  ([#207](https://github.com/deepnoodle-ai/mobius/pull/207)).
- Realigned the CLI surface with the current contract: leaf names are
  verb-first in every group (`routines pause`, `interactions review`,
  `permissions list`, `sessions append-messages`), `agents invoke` moved
  beside the other agent commands, and every group now carries a description
  ([#209](https://github.com/deepnoodle-ai/mobius/pull/209)).
- Regenerated every SDK from the current public Mobius contract. Action secret
  rotation now activates immediately with a fixed 72-hour verification overlap;
  the CLI requires an explicit sink for one-time reveals
  ([#203](https://github.com/deepnoodle-ai/mobius/pull/203)).
- `tool_presentation` examples moved from `meta` to `flat`, following the
  toolkit removal on the platform
  ([#208](https://github.com/deepnoodle-ai/mobius/pull/208)).
- Updated wonton to v0.0.38 and refreshed dependencies
  ([#199](https://github.com/deepnoodle-ai/mobius/pull/199)).

### Removed

- **Breaking.** Removed projects: the `--project` global flag and
  `MOBIUS_PROJECT`, project pinning and handle extraction in all three SDKs,
  and the `CreateProject` resource. Org is now the sole tenant, and every route
  is a plain `/v1/...` path
  ([#200](https://github.com/deepnoodle-ai/mobius/pull/200)).
- Removed the duplicate organization action, organization skill, and toolkit
  surfaces; actions and skills now use their canonical catalogs and custody
  ([#202](https://github.com/deepnoodle-ai/mobius/pull/202)).
- Removed the public Secrets API models and commands, the
  `X-Mobius-Secret-Ref` delivery header, and stale organization-action,
  organization-skill, and toolkit surfaces no longer present in the public
  contract ([#203](https://github.com/deepnoodle-ai/mobius/pull/203)).
- Removed definition-resolver operations and invocation-time agent `config`.
  Agent behavior now comes from the stored agent; session creation exposes the
  narrow `model_override` used by model pickers
  ([#201](https://github.com/deepnoodle-ai/mobius/pull/201)).
- **Breaking.** Removed loops, runs, templates and generate: the `loops` and
  `runs` CLI groups, the run control and loop CRUD methods, and their models.
  Use routines for scheduled work
  ([#205](https://github.com/deepnoodle-ai/mobius/pull/205)).
- **Breaking.** Removed the environment and webhook management surfaces, which
  left the public contract in cloud #1531
  ([#205](https://github.com/deepnoodle-ai/mobius/pull/205)).
- **Breaking.** Removed the `run.completed` and `run.failed` webhook event
  constants, which nothing can emit now. Signature verification and `ping` are
  unaffected ([#205](https://github.com/deepnoodle-ai/mobius/pull/205)).

## [0.0.61] - 2026-08-17

### Added

- Session attachments: upload one document or image to a session and get back
  the artifact plus the `content_block` to append in a message or turn input.
  Accepts PDF (5 MiB, 50 pages), Office files and images (5 MiB), and text
  (100 KiB), detecting the type from the bytes; `Idempotency-Key` makes retries
  safe. Office uploads can request async Markdown extraction, reported by
  `conversion` on the artifact. Must be enabled for the org or project
  ([#197](https://github.com/deepnoodle-ai/mobius/pull/197)).
- A `document` content block for session messages and turn input, and
  `mobius sessions delete-attachment` in the CLI.

### Changed

- Image and document sources are typed descriptors: `base64`, `url`, or
  `artifact` for images, plus `text` and `file` for documents. Inline payloads
  are capped at 256 KiB, so larger documents must go through an attachment.

## [0.0.60] - 2026-08-07

### Added

- Typed turn token usage (`AgentTurnUsage`): input/output, cache read and
  create, reasoning, and LLM call count. It replaces the untyped `usage` object
  on the turn resource, the transcript turn, and the `turn.completed` stream
  frame, and is now covered by the cross-language contract fixtures.
- `compaction.started` and `compaction.failed` session stream frames, both
  carrying the new `trigger` (`auto`/`manual`/`append`) that `compaction.created`
  now reports too. Every started pass ends in exactly one of created or failed.
- `compaction` on the single-session read: whether a pass is running now, the
  range it covers, and `threshold_tokens` for the next automatic pass. The
  frames above are live-only, so a client that connects mid-pass polls this
  instead ([#195](https://github.com/deepnoodle-ai/mobius/pull/195)).

### Changed

- Skill `allowed_tools` is an invoke-time grant, not an assignment-time
  narrowing: assigning a skill changes nothing until the agent invokes it, and
  the grant then lasts the rest of the turn. `GET agent tools` `skill_name`
  simulates an invoked skill rather than preselecting an active one.
- The documented `tool_presentation` create-time default is `meta`, matching
  actual behavior since 0.0.25; the spec still said `flat`. Its description now
  explains the tradeoff — `meta` costs discovery calls every turn, `flat` costs
  one-time cached tool definitions.

## [0.0.59] - 2026-08-01

### Added

- `assign_work` interaction kind for assigned work a user or agent performs
  and submits; pair with `resolution_policy.review` to require an acceptance
  reviewer to accept or send back the submission before the interaction
  resolves ([#193](https://github.com/deepnoodle-ai/mobius/pull/193)).

### Changed

- `nudge_session` acks now carry a required `status` field. Nudges with no
  live turn to ride convert to a regular user message on a fresh turn instead
  of being queued with no input, so the ack reports `delivered` immediately
  rather than `pending` ([#193](https://github.com/deepnoodle-ai/mobius/pull/193)).

## [0.0.58] - 2026-07-22

### Added

- Exact project-scoped billing usage events in the public contract, including
  milli-credit totals and chronological incremental reads; the TypeScript SDK
  adds typed page and cursor-draining helpers.
- `mobius billing list-usage-events` now exposes the `--period-start` and
  `--recorded-after` time filters (RFC3339), so the CLI can drive the
  chronological incremental read contract.

## [0.0.57] - 2026-07-21

### Fixed

- CLI request files now reject unknown fields, `--instructions` accepts
  `@file`/`@-`, and agent toolkit assignment IDs accept repeated or
  comma-separated values ([#188](https://github.com/deepnoodle-ai/mobius/pull/188)).
- Loop create/update help now lists every step kind and points authors to
  action `config.parameters` and the step-level `if` predicate
  ([#189](https://github.com/deepnoodle-ai/mobius/pull/189)).

## [0.0.56] - 2026-07-17

### Added

- Curated create-or-adopt in all three SDKs: Go `CreateAgent`/`CreateProject`
  (plus thin agent Get/List/Update/Delete), Python `create_agent`/
  `create_project`, TS `createAgent`/`createProject`, with adopt exposed as
  `AdoptExisting`/`ExternalRef` and a client-side fail-fast. See `docs/sdk-helpers.md`.
- Adopt-mode creates now ride the replay-safe retry path in every SDK —
  transient failures are retried because `external_ref` makes the create
  idempotent; plain creates still get exactly one attempt.
- Adopt conflict codes (`external_identity_conflict`, `project_archived`,
  `project_capacity_reached`) as documented constants on the existing API
  error types in Go, Python, and TypeScript.
- Curated OAuth return-origin allowlist methods in all three SDKs
  (`GetOAuthReturnOrigins`/`ReplaceOAuthReturnOrigins` and equivalents);
  thin wrappers, server-side validation only.

### Fixed

- `mobius organizations replace-oauth-return-origins` gains `--clear` to send
  an empty list — the documented way to disable embedded return, previously
  unreachable from the CLI.

## [0.0.55] - 2026-07-17

### Added

- Go `CreateArtifact` and Python `create_artifact` project-authorized upload
  helpers matching the v0.0.53 multipart contract, plus a hand-written
  `mobius artifacts upload` command. See `docs/sdk-helpers.md`.
- Curated agent memory clients in Go, Python, and TypeScript: entry CRUD,
  keyword/semantic/hybrid search with preserved coverage, and bounded
  change-feed sync with explicit cursor-expiry recovery (#178 follow-up).
- Organization Action admin and signing-secret lifecycle in all three SDKs;
  create/rotate return one-time decoded secret material, and the CLI
  requires an explicit sink (`--secret-file` or `--show-secret`) (#179).
- Project and organization Skill lifecycle, usage, and ordered agent skill
  assignments in all three SDKs; `skills import` and `org-skills import`
  now take a document path or `-` for stdin (#181 follow-up).
- `ListActionInvocations` with every audit filter in all three SDKs, plus
  public exports of the catalog and invocation provenance types.
- `if_exists: adopt` on agent and project creation makes retries safe: a
  duplicate `external_ref` returns the existing resource (`200`) instead of
  `409`, in all three SDKs and the CLI.
- Agents gained an assign-once `external_ref` identity key, so the
  organization definition resolver can address an agent as
  `agent/<external_ref>` instead of by display name.
- Organization OAuth return-origin allowlist (`organizations
  get-oauth-return-origins` / `replace-oauth-return-origins`) in all three
  SDKs and the CLI, gating embedded partner OAuth connect flows.

### Changed

- **Breaking (Go):** deprecated `CreateArtifactFromFile` now returns a
  migration error directing callers to `CreateArtifact`; its lineage and
  visibility fields were already rejected by the v0.0.53 contract.

## [0.0.54] - 2026-07-17

### Added

- Organization-scoped Skill CRUD and usage contracts across Go, Python,
  TypeScript, plus explicit `mobius org-skills` CLI commands.

- Organization-scoped signed HTTP Action administration, catalog provenance,
  rotation-safe secret versions, and invocation audit metadata in generated
  Go, Python, TypeScript, and CLI contracts.

## [0.0.53] - 2026-07-17

### Added

- Project-authorized artifact uploads plus a TypeScript `createArtifact`
  helper for multipart bytes, metadata, and optional durable idempotency keys.
- Agent memory configuration now supports `index`, `full`, or `off` automatic
  context; keyword, semantic, and hybrid search with coverage; and a
  cursor-based, content-free mutation feed.

### Changed

- **Breaking:** Catalog entries now require `definition_scope` so clients can
  distinguish project-owned definitions from organization fallback Actions.
- **Breaking:** Agent create/update requests, responses, Blueprint inputs, and
  generated CLI commands no longer accept or expose the freeform `kind` field.
  Remove it from hand-written clients and stored Blueprint JSON before
  upgrading. Landed in the #175 spec sync.
- Session-scoped interaction filters now include every interaction opened by
  agent tool calls, rather than only `request_human_input` interactions.

## [0.0.52] - 2026-07-15

### Added

- Typed Go, Python, and TypeScript verify-then-parse helpers for signed action
  invocation v1 envelopes, with explicit signature, freshness, schema, and
  structure errors. See `docs/sdk-helpers.md`.

### Fixed

- Go, Python, and TypeScript clients now forward idempotency keys and retry
  replay-safe admissions after transient transport, response-body, `429`, and
  `5xx` failures without replaying unsafe new-session or streaming requests.

## [0.0.51] - 2026-07-14

### Added

- Turns can declare a structured-output contract via `output.schema`
  (`TurnOutputSpec`); completed turns and terminal `turn.upsert` frames expose
  the validated `output` and its `output_source` (`tool` or `text`).
- Go, Python, and TypeScript invoke/start-turn helpers now take an `output`
  option, and `TurnTranscript` exposes `output`/`output_source` (Go `Output()`/
  `OutputSource()`) read live from the terminal turn.
- Sessions accept a `retention` policy (`standard` or `bounded` with
  `ttl_seconds`) applied at creation; session reads expose the resolved
  `retention` and computed `expires_at`.
- OpenAPI spec now documents the `Idempotency-Key` request header parameter.

### Fixed

- Python request bodies now serialize alias-mapped fields under their wire
  names (e.g. `output.schema`, condition `if`) instead of the python-safe
  field name.

## [0.0.50] - 2026-07-14

### Added

- Agent invoke and existing-session turn helpers now accept a one-shot
  `operation.timeout_seconds`; turn cancellation is cooperative and permanent,
  with live loop-owned turns returning `409 turn_owned_by_run`.
- Session transcript snapshots and streams now expose human-input wait context
  and interaction lifecycle upserts across the generated Go, Python, and
  TypeScript contracts and transcript accumulators.
- TypeScript `SessionChat` wraps invoke, transcript following, pushed human-input
  interactions, and responses without polling or manual cursor handling.
- Curated Go, Python, and TypeScript clients now expose blueprint lifecycle,
  project permissions/RBAC, and filtered interaction-list operations, with
  route coverage for the complete session nudge lifecycle.

### Changed

- **Breaking:** model catalog `ModelOption.context_window_tokens` is now required;
  compaction supports model-relative `threshold` percentages plus an optional
  absolute `threshold_tokens` override.
- Reusing an invocation idempotency key returns the existing turn and never
  restarts a terminal turn, including one that was cancelled.
- TypeScript API index generation now exports composed OpenAPI schemas as well
  as object and enum schemas.

## [0.0.49] - 2026-07-13

### Added

- Agent discovery, session lookup by `agent_name` plus `session_key`, and
  opt-in transcript following across the Go, Python, and TypeScript SDKs.
- CLI surfaces for permissions, principals, and roles, including one-command
  principal creation with a role and first API key.

### Changed

- **Behavior change:** project API-key creation now rejects principals with no
  role assignments. Assign a role before minting the key, use `mobius
  principals create --role ... --with-key`, or explicitly pass
  `--allow-unassigned-principal` for a deliberately dormant credential.
- `idempotency_key` is the canonical run deduplication term. The high-level
  `external_id` aliases remain compatible but are deprecated.
- TypeScript now exposes edge-safe `./client`, `./transcript`, and `./worker`
  entrypoints that avoid importing Node-only worker dependencies.

## [0.0.48] - 2026-07-13

### Added

- Runtime and action-response context across generated clients and high-level
  session helpers, including typed existing-session turns and opt-in context
  transcript reads. See `docs/sdk-helpers.md`.

### Fixed

- `resume_cursor` is now a required stable invocation boundary for fresh and
  deduplicated turns, so terminal settlement no longer falls back to a bounded
  session tail when an idempotent invocation is resumed.

## [0.0.47] - 2026-07-13

### Fixed

- Terminal turn reconciliation now redrains from the immutable pre-turn cursor,
  recovering durable tool calls after the moving live cursor has passed them.
  See `docs/development/terminal-transcript-reconciliation-cursor.md`.

## [0.0.46] - 2026-07-13

### Fixed

- Turn transcript iterators now reconcile the durable snapshot before exposing
  their terminal update, so final tool artifacts are present when iteration ends.

## [0.0.45] - 2026-07-13

### Added

- Cross-language session SDK usability: structured errors and wait-or-nudge recovery,
  typed session/nudge/message/turn helpers, lossless and renderable transcript views,
  canonical tool normalization, stream diagnostics/logging, and shared contract fixtures.
  See `docs/sdk-helpers.md`.

## [0.0.44] - 2026-07-12

### Changed

- **Breaking:** session-transcript helpers redesigned: `SessionTranscriptReducer`
  is now `SessionTranscript`, `InvokeAgent` always returns a lazy `TurnTranscript`
  (`InvokeAgentTranscript` deleted), and watching yields a `TranscriptWatcher`.
  See `docs/development/session-transcript-api-redesign.md`.

## [0.0.43] - 2026-07-12

### Added

- Session transcripts: `getSessionTranscript` (snapshot) and `streamSessionTranscript` (SSE)
  endpoints with their transcript schemas and frames, plus generated Go/TypeScript/Python clients.
- Session transcript v2 SDK helpers: a `SessionTranscriptReducer` and the `getSessionTranscript` /
  `streamSessionTranscript` / `watchSessionTranscript` / `invokeAgentTranscript` client helpers.
  See `docs/sdk-helpers.md`.

## [0.0.42] - 2026-07-11

### Added

- Session nudge queue: a durable queue for injecting user direction into a running
  session. New endpoints and generated Go/TypeScript/Python clients, plus CLI commands
  `mobius sessions nudge`, `sessions list-nudges`, `sessions get-nudge`, and
  `sessions cancel-nudge`. A nudge lands on the newest nudgeable turn
  (`delivery: current_turn`); if no turn is nudgeable, Mobius queues a direct-session
  turn (`delivery: new_turn`) so accepted input is not lost. Queue entries have a
  `pending` | `delivered` | `cancelled` lifecycle, and reusing an `idempotency_key`
  with identical content returns the original acknowledgement (different content
  conflicts).
- Interactions `session_id` filter (`mobius interactions list --session-id`): returns
  pending interactions raised by agent tool calls
  (`consumer.kind=agent_tool`) whose invocation is a turn of the given chat session, so
  a chat surface can show which interactions its own turns are waiting on.

## [0.0.41] - 2026-07-09

### Changed

- Loop run recovery fields renamed for consistency: `StepRetriedPayload.recovery_mode`
  is now `recovery_action` (matching `RunResumedPayload.recovery_action`), and
  `retry_scope` is now a typed enum (`run_recovery` | `step_policy` | `transient`).
  `RecoverLoopRunRequest.wall_clock_timeout_seconds` is now `wall_clock_extend_seconds`
  — surfaced as the `mobius runs resume` / `runs retry` flag `--wall-clock-extend-seconds`
  and required when a run stopped on `wall_clock_exceeded`.
- Bumped the Dive dependency (CLI Ollama bridge) to v1.12.0.

### Added

- `CancelSession` accepts a `force` query param to also cancel loop-owned turns and
  unlock a wedged session (`mobius sessions cancel --force`). Use for recovery only;
  the owning run may be left inconsistent.
- `GenerationDeltaFrame` documents summarized thinking deltas, which arrive as
  `{ "type": "thinking", "thinking": "..." }` alongside normal `{ "text": "..." }` deltas.

## [0.0.40] - 2026-07-06

### Fixed

- `environment.git.clone` no longer dies when a PR branch is deleted between the
  trigger event and checkout. When the clone action receives a commit sha and/or
  fetch ref (e.g. `refs/pull/<n>/head`), it now performs an immutable checkout —
  init an empty repo, fetch the exact target, check out that commit, and recreate
  the local branch — instead of `git clone --branch <name>`, which failed on
  short-lived bot and release-automation branches. A missing branch/ref is now
  classified as a permanent error so the retry loop fails fast instead of
  widening the deletion window.

## [0.0.39] - 2026-07-06

### Added

- Projects now expose `external_ref` on create, update, and read models so
  clients can carry an assign-once tenant/workspace correlation key through the
  Go, Python, and TypeScript SDKs. The CLI adds `--external-ref` to project
  create/update commands.

## [0.0.38] - 2026-07-05

### Added

- Organization definition-resolver config: `GET`/`PUT
  /v1/organization/definition-resolver` with the `DefinitionResolverConfig`,
  `PutDefinitionResolverRequest`, and `DefinitionResolverAuth` schemas. CLI
  `organizations get-definition-resolver` / `replace-definition-resolver`.

### Changed

- Organization API key endpoints moved from `/v1/organization/api-keys` to
  `/v1/api-keys` (request/response schemas unchanged). The CLI keeps the
  dedicated `org-api-keys` group.
- Inline agent config docs clarify that a session holds one config at a time;
  concurrent definitions need separate sessions.

## [0.0.37] - 2026-07-05

### Added

- ThinkingEffort (`inherit`/`low`/`medium`/`high`/`xhigh`/`max`) as an agent
  default and an override on sessions, invoke sessions, and loop steps.
- Inline agent config on `invoke-agent`: send `instructions`, `model`,
  `effort`, `timeout`, `toolkits`, and `skills` with the request instead of
  using the stored agent definition. Surfaced as a `config` option on the
  ergonomic `InvokeAgent` helpers in all three SDKs, not just the raw client.
- `getProjectCapabilities` endpoint (CLI `projects get-capabilities`) and the
  `ProjectCapabilities` schema.
- `environment_id` filter on list-invocations and an `environment_id` field on
  the invocation record.

### Removed

- Dropped the `Worker` role from the org API key role enum.

## [0.0.36] - 2026-07-03

### Added

- Organization API keys: create/list/get/delete org-wide keys with a chosen
  role (defaults to Admin).
- Loop repositories gain an opt-in `push` flag for write-capable clones.

### Changed

- Agent memory: `putAgentMemoryEntry` renamed to `saveAgentMemoryEntry` (CLI
  `agents save-memory-entry`); `content` is now required (1..16384).
- Action signing: `secret_ref`/`secret_version` replaced by a single
  `signing_secret`, returned only on create/rotate.
- Interactions: `target_user_ids` is now required (min 1 item).
- `WorkerModelCatalogResponse` renamed to `WorkerModelCatalogListResponse`;
  `ArtifactThumbnailSummary` and several internal-only fields removed.

## [0.0.35] - 2026-07-02

### Fixed

- Environments: `environment.git.clone` now surfaces a non-zero git exit as an
  error (with bounded retries to absorb a freshly minted repo token that
  briefly 404s) instead of returning an empty workspace. A broken
  `prepare_repository` clone now fails the run at the git error rather than
  letting later steps run against an empty checkout.

## [0.0.34] - 2026-07-02

### Changed

- Environments: the bot git identity used for agent commits is now
  `Mobius Agent <noreply@mobiusops.ai>` (was `agent@mobiusops.ai`). The
  `noreply@` address follows the standard convention for an automated,
  non-deliverable committer.

## [0.0.33] - 2026-07-02

### Fixed

- Environments: `environment.git.clone` now force-sets the Mobius bot git
  identity (`Mobius Agent <agent@mobiusops.ai>`) instead of only setting it when
  unset. The base image ships a default global identity, so the old "if unset"
  guard never applied — commits made by ad-hoc git in a managed environment were
  misattributed to that default. Forcing the global identity is safe: a
  repo-local identity or an explicit `GIT_AUTHOR_*`/`GIT_COMMITTER_*` env var
  still takes precedence.

## [0.0.32] - 2026-07-02

### Added

- CLI: `mobius git-credential-helper`, a hidden broker-backed credential helper
  so ordinary git commands (`fetch` / `pull` / `push` via `environment.bash`)
  inside a managed environment can authenticate. No token is persisted; push is
  a server-enforced opt-in. `environment.git.clone` now wires
  `credential.helper` to it plus a bot identity.
- Worker (Go): `--keep-warm=on-demand|<duration>|forever`,
  `--keep-warm-required`, and SIGINT / SIGTERM graceful shutdown.
- `job_report_cancelled` contract fixture for the worker `cancelled` status.

### Changed

- Worker (Go): client-side hardening from the architecture review —
  deadline-bounded writes, ping/pong liveness, ack-driven report delivery,
  resume-from-suspend detection, per-instance keep-warm scoping, jittered
  reconnect backoff, and a `KeepWarmWindow` / `KeepWarmRequired` config
  replacing the old release grace.

### Deprecated

- Worker (Go): `WorkerConfig.KeepWarmForLifetime` — use
  `KeepWarmWindow = KeepWarmForever`.

## [0.0.31] - 2026-07-01

Publishes the project blueprint API and reworks how the worker's environment
tools truncate oversized output.

### Added

- SDKs / CLI: a project **blueprint** API. `POST
  …/projects/{project_handle}/blueprints/apply` (operation `applyBlueprint`)
  applies a desired blueprint — a declarative set of project resources plus an
  apply mode — to a project, and `GET
  …/projects/{project_handle}/blueprints/bindings`
  (`listBlueprintBindings`) returns the mapping from each blueprint-defined
  resource key to the concrete resource it resolved to. New CLI group `mobius
  blueprints` (`apply` plus bindings listing), with generated
  request/response types across the Go, TypeScript, and Python SDKs.

### Changed

- Worker (Go): the built-in environment tools now truncate oversized output
  with per-tool strategies that keep the highest-signal content and
  self-describe the truncation in-band, replacing the previous one-size
  head-cut and its parallel structured-truncation fields. `bash` / `git
  clone` / `git fetch` keep head+tail so a trailing error survives; `git
  diff` cuts on whole-file (`diff --git`) boundaries; `git status` cuts on
  whole lines; `logs.tail` keeps the newest bytes behind a prepended notice;
  `files.read` paginates by offset with a `next_offset` trailer; `files.list`
  returns mtime-ranked, byte-budgeted entries with an accurate total. New tool
  parameters: `offset` on `files.read`, `max_output_bytes` on `git status` /
  `git diff`, and `max_bytes` on `logs.tail`.

## [0.0.30] - 2026-06-30

First-class SDK wrappers for the compound agent-invoke endpoint that shipped
generated-only in 0.0.29.

### Added

- SDKs: a hand-written `InvokeAgent` / `invokeAgent` / `invoke_agent`
  convenience method on each client wraps the compound `POST …/agents/invoke`
  call (resolve-or-create session + append the caller's input message + start
  a turn), mirroring the existing `StartRun` request-building and
  error-handling pattern. It returns the `202 Accepted` turn ack carrying a
  durable `after_sequence` stream cursor. A companion `InvokeAgentStream` /
  `invokeAgentStream` / `invoke_agent_stream` variant opens the same call with
  `Accept: text/event-stream` and surfaces the turn's activity inline as
  decoded session stream frames, mirroring `WatchRun`'s SSE plumbing. Provide
  exactly one of agent id or agent name plus the input content.

## [0.0.29] - 2026-06-30

Session transcript rework, synced from the mobius-cloud spec.
`session_messages` is now the single durable conversation log; live streaming
is ephemeral (never persisted) — the stream is a view over the durable log
spliced with a live channel, keyed by one cursor.

### Added

- SDKs / CLI: a new compound `invokeAgent` endpoint
  (`POST …/agents/invoke`) resolves or creates a session, appends the
  caller's input message, and starts a turn in a single retryable call —
  collapsing the create-or-resolve-session + start-turn sequence for a
  product backend (an embedded app, a Slack handler, a Telegram bot) calling
  per inbound message. Returns `202 Accepted` with a durable
  `after_sequence` stream cursor by default; sending `Accept:
  text/event-stream` streams the turn's activity inline instead, framed
  like `GET …/sessions/{id}/stream`. A repeated call with the same
  `input.idempotency_key` resolves the same session and resumes the
  existing turn rather than starting a second one. New CLI command:
  `mobius sessions invoke-agent`.
- SDKs / CLI: `listSessions` gains a `session_key` filter for a read-only
  deterministic session lookup that avoids a create-or-resolve round trip
  (requires `agent_id`, since session keys are scoped to an agent).
  `mobius sessions list --session-key`.
- SDKs: loop run records expose `queue_reason` and `plan_concurrency_limit`.
  `queue_reason` (new `LoopRunQueueReason` enum: `plan_concurrency`,
  `loop_policy`, `trigger_concurrency`) is present only while `status` is
  `queued` and says which gate placed the run in the durable queue;
  `plan_concurrency_limit` is the org-wide concurrent-run ceiling stamped at
  run start, present when the run was evaluated against a plan limit.

### Changed

- SDKs / CLI (BREAKING): the session events endpoint
  `GET …/sessions/{id}/events` is renamed to `GET …/sessions/{id}/stream`
  (operation `streamSession`) and is SSE-only — the JSON (non-streaming)
  response branch and its `limit` parameter are gone. The cursor is
  `after_sequence` (query) / `Last-Event-ID` (header), both in message
  sequence space; one primitive covers initial join, forward streaming, and
  resume. Read `…/messages` first and feed its tail sequence into `…/stream`
  to resume without overlap or gap. The `mobius sessions list-events` CLI
  command is now `mobius sessions stream` (flags `--after-sequence` /
  `--last-event-id`).
- SDKs (BREAKING): session message content is now a frozen typed
  `SessionContentBlock` union (`SessionTextBlock`, `SessionThinkingBlock`,
  `SessionToolUseBlock`, `SessionToolResultBlock`, `SessionImageBlock`),
  typing the content of `SessionMessage`, `SessionMessagePreviewFrame`,
  `SessionUserMessagePayload`, `AgentMessagePayload`, and
  `CompactionCreatedPayload`. Each variant keeps an open
  (`additionalProperties`) map so unknown fields round-trip losslessly.
  Request bodies stay lenient — only response/frame content is frozen. The
  live `tool.result` frame (`ToolResultPayload.content`) now carries the same
  typed blocks as the durable record, and message-role fields are tightened
  (`AgentMessagePayload.role` is the `assistant` literal;
  `SessionUserMessagePayload.role` is `SessionMessageRole`, never `assistant`).
- SDKs: the session SSE stream-frame union (`SessionStreamFrame`) is
  reference-only — several payloads are structurally identical
  (`user.message` vs `agent.message`) or open objects, so the `data:` body
  cannot be shape-matched to one variant. Consumers MUST dispatch on the SSE
  `event:` name and decode the body as the corresponding payload.
- SDKs (BREAKING): the hand-written `Automation*` convenience methods never
  finished migrating to the `loops` rename from 0.0.24 (MB-455, #101) — they
  were the only working names, not aliases over a `Loop*` primary surface as
  previously documented. Completed the migration instead of carrying the
  inconsistency further: Go's `CreateAutomation`/`ListAutomations`/
  `GetAutomation`/`UpdateAutomation`/`DeleteAutomation`/`StartAutomationRun`
  are now `CreateLoop`/`ListLoops`/`GetLoop`/`UpdateLoop`/`DeleteLoop`/
  `StartRun` (`mobius/automations.go` is now `mobius/loops.go`); Python's
  `create_automation`/`list_automations`/`get_automation`/
  `update_automation`/`delete_automation`/`start_automation_run` are now
  `create_loop`/`list_loops`/`get_loop`/`update_loop`/`delete_loop`/
  `start_run`; TypeScript's `createAutomation`/`listAutomations`/
  `getAutomation`/`updateAutomation`/`deleteAutomation`/`startAutomationRun`
  are now `createLoop`/`listLoops`/`getLoop`/`updateLoop`/`deleteLoop`/
  `startRun`. `AutomationOptions` / `UpdateAutomationOptions` /
  `ListAutomationsOptions` are now `LoopOptions` / `UpdateLoopOptions` /
  `ListLoopsOptions` in all three SDKs. `ListRunsOptions.AutomationID` /
  `automation_id` is gone — use `LoopID` / `loop_id`. No deprecated aliases
  are kept; the SDKs are pre-1.0 and these names were never the documented
  public surface.

### Removed

- SDKs (BREAKING): the durable `session_events` resource is gone. Removed
  schemas: `SessionEvent`, `SessionEventListResponse`, `SessionEventPayload`,
  and `SessionLifecycleFrame`. There is no event-list resource to page
  anymore — lifecycle pulses (`turn.*`, `agent.message`,
  `compaction.created`, tool activity) still arrive as live frames on
  `…/stream`, they just aren't persisted or independently listable.

## [0.0.28] - 2026-06-22

Reliability release for the environment worker, across all three workers (Go
managed worker, TypeScript and Python SDKs).

### Fixed

- Workers (Go / TypeScript / Python): self-heal the job-claim loop instead of
  wedging on a lost claim. An outstanding `jobs.claim` was cleared only by a
  `jobs.claimed` reply, with no timeout — so a single lost claim or lost
  response could silently stop a worker from claiming until its connection
  reached max-age (~5 min). On managed runs this also froze the worker's
  `last_seen`, so the dead-worker reaper failed the run's pending jobs as
  `environment_worker_unavailable`. Workers now bound an unanswered claim with
  a 60s timeout and reconnect, and clear the outstanding claim when a matching
  nonterminal `error` frame answers it.

### Changed

- TypeScript SDK: the minimum supported Node version is now 22. The worker
  uses the global `WebSocket`, stable since Node 22; Node 18 and 20 are
  end-of-life. `engines` and the README are updated to match.

## [0.0.27] - 2026-06-22

Worker/CLI release (no SDK API changes; the npm and PyPI packages are
unchanged from 0.0.26).

### Changed

- CLI / Worker: a `go install github.com/deepnoodle-ai/mobius/cmd/mobius@<tag>`
  build — how Mobius Cloud installs the managed environment worker — now
  reports its real module version instead of `"dev"`, via a
  `debug.ReadBuildInfo()` fallback when release ldflags are absent. The
  worker session's reported version is now trustworthy.

### Added

- Worker: managed-environment workers advertise their keep-warm posture as
  session capabilities (`keep-warm:lifetime` when configured for the
  worker's lifetime, `keep-warm:established` once the hold is pinned), so the
  control plane can confirm a run-scoped worker actually kept its Sprite warm.

## [0.0.26] - 2026-06-22

### Added

- CLI / SDKs: sessions are now a top-level `sessions` resource and CLI
  group, synced from the mobius-cloud spec. Agent-scoped session lookups
  were removed from the generated surface.

### Changed

- SDKs: loop `schema_version` is now pinned to `"1"`, matching the
  currently accepted loop authoring schema.
- SDKs: retry policy now retries transport-level failures for replayable,
  idempotent requests, sharing the same retry budget and backoff used for
  `429` / `503` responses.

### Fixed

- Worker: Sprite environments now maintain a Sprites Tasks API hold while
  jobs are running so the VM does not hibernate during long outbound
  operations such as repository clones.
- Worker: run-scoped Sprite workers can pin the keep-warm hold for the
  worker lifetime via `MOBIUS_WORKER_KEEP_WARM=1`, keeping the Sprite awake
  across the idle gaps between an agent loop's tool-call jobs.
- Worker: Sprite keep-warm holds are established synchronously before a
  lifetime-pinned worker starts claiming work, stay alive briefly across
  per-job idle gaps, and warn when refreshes degrade.
- Worker: `MOBIUS_WORKER_KEEP_WARM=1` is now fail-closed: startup or
  refresh failures for the required Sprite hold cause the worker to exit so
  the Sprite Service can restart it instead of claiming work while the VM is
  free to hibernate.

## [0.0.25] - 2026-06-16

### Changed

- SDKs / CLI: runs now carry a structured `event` / `config` / `meta`
  envelope instead of a single `inputs` map, synced from the mobius-cloud
  spec. Starting a run takes `event` (the exact event object, reachable in
  templates at `event.*`), optional `config` (`config.*`), and optional
  `meta`; the loop run record exposes the same fields. The high-level
  `StartRunOptions` gains `Event` / `Config` / `Meta` (Go) and
  `event` / `config` / `meta` (Python, TypeScript) in place of `Inputs` /
  `inputs`, and the loop create/update `default_inputs` option is now
  `default_config`. The `mobius runs start` CLI flag `--inputs` is now
  `--event`, plus `--config` and `--meta`.
- SDKs: the agent `tool_presentation` default is now `meta` (grouped command
  routers) rather than `flat` (one tool per action).
- SDKs: deleting a toolkit or skill no longer returns `409 Conflict` when it
  is still assigned to agents — it is automatically detached, so deletion is
  never blocked by existing assignments.

## [0.0.24] - 2026-06-12

### Added

- SDKs: loop spec `schema_version: "2"`, synced from the mobius-cloud
  spec. v2 specs use one expression language everywhere — expr
  `${{ ... }}` templates and bare expr predicates — over one namespace
  (`inputs`, `event`, `meta`, `steps.<key>.output`). Every step variant
  gains an `if` predicate field, and the loop spec gains a top-level
  `output` block that declares the run result. `save_as` and step-level
  `input` are schema_version 1 only (v2 outputs are always at
  `steps.<key>.output`; reference namespaces directly in config
  fields). v1 specs keep working unchanged. (#102)

### Changed

- CLI / SDKs: the generated `automations` command group and resources
  are now `loops`, synced from the mobius-cloud spec. Operations route
  through loop ID endpoints with handle lookup; the high-level
  `Automation*` SDK APIs are preserved as compatibility aliases so
  existing callers keep working. (MB-455, #101)

### Fixed

- Worker: in-flight jobs now survive WebSocket reconnects. Each claimed
  job previously ran under a per-connection context and reported over
  the captured socket, so any disconnect aborted the job and dropped its
  terminal report, leaving it `claimed` until the reaper requeued it —
  most visibly wedging `environment.artifacts.publish`. Job lifecycle is
  now decoupled from the socket: jobs run under the worker lifetime,
  heartbeats and generation deltas are best-effort while disconnected,
  and the terminal report is parked and delivered idempotently over the
  reconnected connection. (MB-459, #103)

## [0.0.23] - 2026-06-05

### Added

- CLI / SDKs: automation runs are now a top-level `runs` group
  (`get` / `list` / `cancel` / `signal` / `start` /
  `stream` / `list-events` / `list-steps`), synced from the
  mobius-cloud spec. (#95)
- CLI / SDKs: custom actions can now be worker-backed. A new
  `ActionEndpointKind` (`http` | `worker`) selects the dispatch mode;
  `endpoint_url` is required only for `http` actions, while `worker`
  actions are routed through jobs to connected workers advertising the
  registered name. `actions create` gains `--endpoint-kind` and no
  longer hard-requires `--endpoint-url`. (#99)
- SDKs: `invokeAction` is now job-backed — `ActionInvocationResult`
  carries a `job_id`, the endpoint may return `409 Conflict`, and a
  new `direct_action_invoke` timeline/job kind is emitted. (#99)
- CLI: `tables update` gains `--name` to rename a table (alongside
  ownership changes). (#99)
- CLI: `environments start-worker ENV -- ...` now appends command
  argv, including values that begin with `-`, and the
  `--command=<value>` help clarifies how to pass dash-prefixed
  argv. (#98)

### Changed

- CLI: `mobius auth login` now adopts the default profile whenever no
  profile currently holds it (first login, or after the former default
  was removed), instead of only when the credential store is empty. A
  deliberately-set default is never silently replaced, and login now
  prints which profile is active and how to switch. (#94)
- Worker: a `worker_instance_conflict` protocol error received over
  the worker WebSocket is now terminal. The worker (and worker pool)
  exits non-zero instead of reconnecting, so a duplicate
  `--instance-id` fails fast under a process supervisor rather than
  losing the registration race on every reconnect. `invalid_actor` is
  likewise treated as terminal if it arrives mid-session, not only at
  registration. (MB-402, #96)
- SDKs: re-synced from the mobius-cloud spec. The `signalRun` /
  `SignalAutomationRunRequest` descriptions now frame the operation as
  resuming a suspended step, and the worker-socket protocol-error
  `code` field documents the terminal `worker_instance_conflict`. (#96)
- SDKs: regenerated from the mobius-cloud spec. The generated
  automation-run operations were renamed (`*AutomationRun*` ->
  `*Run*`); the hand-written `mobius` client wrappers (`StartRun`,
  `ListRuns`, `GetRun`, `CancelRun`, `SignalRun`, `WatchRun`,
  `WaitRun`) keep their existing signatures. (#95)
- SDKs: session message `content` is now an array of content blocks;
  the separate `content_blocks` field is removed. This is a
  wire-format change. (#99)
- SDKs: table `searchRows` switched to token-prefix search
  (punctuation and hyphens split terms); `CreateTableRequest.name`
  now requires the pattern `^[a-z][a-z0-9_]*$` (max 64 chars); and
  `create` / `update` / `searchRows` gained `409 Conflict`
  responses. (#99)
- Worker: the session staleness threshold dropped from 2 minutes to
  90 seconds. (#99)
- SDKs: `AutomationRetryPolicy.max_attempts` is now capped at 10, with
  documented worker re-queue vs. in-process delay semantics. (#99)

### Removed

- CLI: the `projects set-config` / `clear-config` commands were
  removed with the upstream project-config endpoints. (#95)
- CLI / SDKs: the `agent-tools`, `audit-logs`, `interactions`,
  `permissions`, `principals`, `roles`, and `secrets` command
  groups are no longer generated; the spec no longer exposes them.
  (#95)
- Python: the `INTERACTION_KIND_*` constants and the `InteractionKind`
  export were removed with the upstream interactions API. The generic
  `parse_interaction_callback` delivery helper is retained. (#95)
- SDKs: `ArtifactStorageProvider` drops `s3`; `mobius` is now the only
  provider. (#99)

### Fixed

- Python / TypeScript workers: a `worker_instance_conflict` protocol
  error received over the worker WebSocket is now terminal, matching
  the Go worker (#96). Both SDKs already defined
  `WorkerInstanceConflictError` but never raised it from the socket
  loop, so a duplicate `worker_instance_id` reconnected forever instead
  of exiting. They now raise it (and `AuthRevokedError` on
  `invalid_actor`) and stop without reconnecting. (MB-402, #97)

## [0.0.22] - 2026-06-04

### Added

- CLI / SDKs: new `catalog` group (`list-actions`,
  `list-events`, `get-action`) and `principals` group
  (`create` / `get` / `list` / `update` / `delete`), plus agent
  messaging-binding commands, `agents list-models`,
  `environments attach-worker`, and
  `automations deliver-http-trigger`. (#92)
- SDKs: unified signed-delivery helpers for constructing and
  verifying synthetic webhook / action deliveries, with
  validation that rejects bad overrides (negative or zero
  timestamps, empty delivery IDs) and malformed envelopes. Also
  adds `updated_by` and aligns `created_by` descriptions across
  the Agent, Channel, Workflow, Environment, Secret, Trigger,
  Webhook, Toolkit, Skill, and Table schemas. (#88)
- Worker: publish run output artifacts via job leases. (#90)
- CLI: every command now has argument and flag help. The
  generator emits positional-argument descriptions (resolving
  `$ref` path params) and matches header-parameter descriptions
  (e.g. `X-Idempotency-Key`), so no command shows blank
  arguments or flag help that echoes the field name. (#92)

### Changed

- SDKs: automation and worker surfaces updated;
  `AutomationTriggerInput` renamed to `AutomationTrigger` to
  match the spec, and the worker `--actions` flag honors
  `MOBIUS_WORKER_ACTION_NAMES`. (#89)
- CLI: the `service-accounts` group is removed (replaced by
  `principals` upstream) and audit-log filters use
  `principal_id` instead of `user_id`. (#92)
- Go SDK: `ActionCatalogEntry.Available` is replaced by
  `Readiness` / `ReadinessReason`, catalog actions moved to
  `/catalog/actions`, and `ListAutomationsOptions.Status` is now
  typed `ListAutomationsParamsStatus` (the list filter gained an
  `all` value distinct from `AutomationStatus`). (#92)

## [0.0.21] - 2026-05-22

### Added

- CLI / SDKs: new command groups regenerated from the upstream
  OpenAPI contract — `api-keys`, `permissions`, `roles`,
  `service-accounts`, `environments`, `worker-sessions`,
  `agent-tools` (Skills + Toolkits), `audit-logs` (project-scoped
  `list` and org-scoped `list-org`), plus channel drafts /
  scheduled messages / reactions / custom emoji and
  `channels block-catalog` + `channels dm`. (#81, #84, #86)
- SDKs: workflow updates now require an `expected_version` for
  optimistic concurrency. `mobius workflows apply` resolves the
  current `latest_version` automatically before sending the
  update. `UpdateWorkflowOptions` in all three SDKs threads the
  new field. (#81)
- Go SDK: `Channel` carries new required fields
  `agent_instructions`, `agent_instructions_version`, and
  `default_notification_level`. (#86)

### Changed

- CLI: top-level `mobius --help` now shows a one-line
  description for every command group. Many leaf names were
  simplified to drop redundant resource tokens
  (`webhooks ping-webhook` → `webhooks ping`,
  `team list-team` → `team list`,
  `runs fork-run` → `runs fork`,
  `interactions submit-interaction-handoff` →
  `interactions submit-handoff`, etc.). Project-scoped vs
  nested-resource list ops are disambiguated with
  `list-for-<scope>` (`runs list-for-workflow`,
  `artifacts list-for-run`, `groups list-for-member`). Catalog
  vs project actions are split into `actions invoke`,
  `actions get-catalog`, `actions list-catalog`. (#83)
- CLI: `agent-tools` no longer emits collision-suffixed leaves
  (`get-2`, `delete-2`); Skills and Toolkits each get explicit
  `<verb>-skill` / `<verb>-toolkit` leaves
  (`create-skill`, `create-toolkit`, `list-skill-assignments`,
  `list-toolkit-assignments`, …) and
  `get-agent-tool-manifest` is now `get-manifest`. (#83)
- CLI / SDKs: `Interaction.message` is renamed to
  `Interaction.title`, with a new optional `description`. The
  removed field `Interaction.accepted_submission_id` is gone.
  `send_run_signal` now returns the narrower
  `RunSignalAccepted` (`source_event_id`). `RunWaitSummary`
  reshuffles its fields into `wake_counts` /
  `subject_counts`. (#86)
- SDKs: `InteractionTarget` is now `{ user_ids, group_id }`;
  `CreateStandaloneInteractionRequest` and `Interaction` carry
  flat `target_user_ids` / `target_group_id` instead of a
  nested target object. (#81)
- SDKs: event-stream `since` is now an opaque string cursor on
  both `streamRunEvents` and `streamProjectEvents`. (#81)
- Build: `oapi-codegen` bumped to v2.7.0. Security-scheme scope
  constants in the generated Go client (`BearerAuthScopes`,
  `XApiKeyAuthScopes`) now use typed context keys, and
  nullable `omitempty` schemas are skipped (instead of emitting
  `null`) when nil. (#82)

### Removed

- CLI: dropped duplicate `projects delete-config` — use
  `projects clear-config` (which calls DELETE when
  `--key-prefix` is unset). (#83)
- CLI: `artifacts`, `observables`, `references`, `metrics`,
  `user-state`, `generate`, and `integration-providers` groups,
  plus `actions get` / `actions list`, were removed or replaced
  by the renamed surfaces above. (#84)

## [0.0.20] - 2026-05-06

### Changed

- CLI / SDKs: the `data-tables` command group is renamed to `tables`
  (alias `table`), and `DataTable` / `DataTableRow` schemas are
  renamed to `Table` / `TableRow` in all three regenerated clients.
  Operation IDs follow (`listDataTables` → `listTables`, etc.). URL
  paths were already `/v1/projects/{project}/tables/...`. The
  `TriggerKind` wire enum value `"data_table_row"` is now
  `"table_row"`. (#71)
- CLI: row commands inside the `tables` group spell their leaves
  consistently — `query-rows`, `search-rows`, `insert-row`,
  `upsert-row`, `bulk-insert-rows` — instead of the awkward
  auto-derived forms (`bulk-table-rows`, `query-table-rows`, etc.).

## [0.0.19] - 2026-05-06

### Added

- CLI: `mobius auth status` now reports the credential scope
  (`Scope: org`, `Scope: project:<handle>`, or `Scope: user`) so
  403s on a project-pinned key can be diagnosed without guessing
  whether the key targets the wrong project.
- CLI / SDKs: new command groups and operations regenerated from
  the upstream OpenAPI contract — `agent_invocations`, `data_tables`,
  `events`, `generate`, `integration_catalog`, `logs`, `messages`,
  `references`, and `spans`. The `tools` group is removed (operations
  consolidated/renamed upstream).
- SDKs: workflow data-flow surface — `bind` and `set` step types,
  declared `outputs` on workflow steps, run-step `skipped` status with
  `reason`, and binding provenance fields on run steps.

### Changed

- CLI: `ConfigEntry` is now a flat `{key, value}` pair with dotted
  keys (e.g. `runs.timeouts.execution`) instead of
  `{category, key, value}`. `projects clear-config` takes an optional
  `--key-prefix` instead of the previous required `--category`.
- Go SDK: `streamProjectRunEvents` is renamed to `streamProjectEvents`.
  The server stream now also carries `message_created`,
  `interaction_*`, and `span_appended` events plus
  `run`/`channel`/`interaction` filter params; `WatchProjectRuns`
  continues to subscribe with no filters and ignores non-run events
  (filter knobs are not yet plumbed through the SDK).
- Build: `datamodel-code-generator` bumped from 0.28.5 to 0.56.1 to
  handle the new `ContentBlock` ↔ `ToolResultContentBlock` circular
  reference introduced by the LLM `generate` API.

## [0.0.18] - 2026-04-29

### Added

- Go SDK: typed `Context` helpers for the remaining worker-callable
  endpoints. `Context.RunServerAction(name, params, opts)` and
  `Context.RequestInteraction(req)` mirror the existing `EmitEvent`
  shape and auto-thread project handle, job ID, and step name, so
  callers no longer have to drop down to `client.RawClient()` and
  pointer-wrap optional fields. New `RunServerActionOptions`,
  `InteractionRequest`, `InteractionTarget`, and `InteractionKind`
  types.
- Go SDK: action-catalog wrappers `Client.ListActionCatalog` and
  `Client.GetActionCatalogEntry`, exposing the `Available` /
  `Integration` fields so callers can distinguish *missing action*
  from *action exists but the required integration is not configured*.
- Go SDK: `RunEventTypeCustom` and `RunEventTypeRunStepUpdated` SSE
  constants (the server emits both; the SDK previously didn't list
  them). `RunEvent.AsCustom()` unpacks the doubly-nested custom event
  envelope. `RunEvent.JobID` lifted from the wire envelope to the
  struct.
- Go SDK: `Context.ProjectHandle()` and `Client.ProjectHandle()`
  return the project handle (e.g. `"default"`) — what `ProjectID()`
  was actually returning all along.

### Changed

- Go SDK: `Context.ProjectID()` is deprecated in favor of
  `ProjectHandle()` (kept as a source-compatible alias). The internal
  `runtimeJob.ProjectID` field is renamed to `ProjectHandle` for
  consistency.
- Go SDK: `RunEventTypeActionAppended` is marked deprecated — the
  server does not actually emit this event.

## [0.0.17] - 2026-04-29

### Fixed

- SDKs (Go, Python, TypeScript): the `system_hostname` rung of
  `worker_instance_id` auto-detect now appends a per-boot 8-char random
  suffix so two workers booted on the same host never collide and trip
  the server's 60s instance-takeover window. Platform-aware rungs above
  it (Cloud Run, K8s `HOSTNAME`, Fly machine, Railway/Render replica
  IDs) already produced unique-per-replica IDs and are unchanged.

### Changed

- `WorkerInstanceID` / `workerInstanceId` config is documented as
  opt-in for stable identity across restarts (named singleton workers);
  the auto-detected default is now unique per process.
- `InstanceConflictError` message now points at the two concrete
  remediations (set an explicit instance ID, or wait for the existing
  registration to age out).

## [0.0.16] - 2026-04-29

### Added

- `RunStep` now carries required `transition_seq` (per-run monotonic
  ledger order) and `kind` (`worker_action` / `server_action` /
  `control`) fields. New `RunStepKind` enum surfaced in all SDKs.
- `WorkflowRun` gains structured run-source fields: `source_type`
  (`api` / `trigger` / `slack` / `fork` / `tool`), `source_id`, and
  `source_label`.
- `GET /v1/projects/{project}/runs` filters: `source_type` and
  `source_id`.
- List run steps is documented as ordered by `transition_seq`
  ascending so paginated reads can replay or reconstruct the ledger.

### Changed

- Spec rename: `Job.last_error` → `Job.error_message`. Generated
  Go/Python/TypeScript types follow.
- SDKs (Go, Python, TypeScript): `ListRunsOptions.initiated_by` removed
  in favor of `source_type` + `source_id`; `forked_from` is also
  exposed alongside.

### Removed

- `GET /v1/projects/{project}/runs/{id}/action-log` and the
  `ActionLogEntry` / `ActionLogListResponse` schemas. Run history is
  served by the durable run-step endpoints added in v0.0.15.
- The `action_appended` SSE event on the run-events stream.
- `WorkflowRun.initiated_by` (replaced by `source_type` /
  `source_id` / `source_label`) and `WorkflowRun.cancel_requested`
  (use `cancel_requested_at` and `status` instead).

## [0.0.15] - 2026-04-28

### Added

- SDKs (Go, Python, TypeScript): new run-history endpoints —
  `GET /v1/projects/{project}/runs/{id}/steps`,
  `GET .../steps/{step_id}`, and `POST .../runs/{id}/forks` — for
  inspecting durable per-step execution history and forking a terminal
  run from a chosen step.
- `WorkflowRun` and `WorkflowRunDetail` now carry a required
  `step_counts` field grouping run steps by status.

### Changed

- Spec rename: `default_job_config` → `default_step_config` on run
  detail, and the `job_failed` run-error type → `step_failed`. Generated
  Go/Python/TypeScript types follow.
- CLI: `runs get --show` enum updated to accept `default_step_config`
  in place of the renamed `default_job_config`.

### Fixed

- CLI: `--profile <name>` now overrides the default profile instead of
  silently using the default. Credential resolution moved out of
  pre-parse env mutation into an `authMiddleware` that runs after flag
  parsing, exposed via `authFor(ctx)`. Generated commands and `worker`
  use a new `requireAuth()` middleware in place of
  `cli.RequireFlags("api-key")`, so a saved browser-login session
  satisfies the auth gate without a redundant `--api-key`.

## [0.0.14] - 2026-04-27

### Fixed

- Go worker: claim loop now honors the server's `Retry-After` after a
  `RateLimitError` (429) instead of sleeping a hardcoded 2s, clamped to
  `MaxClaimRateLimitSleep` (5 min). Prevents fleets from extending an
  active rate-limit window by polling through it. Python and TypeScript
  workers will mirror this behaviour in a follow-up.

### Documentation

- `docs/retries.md`: add a "Worker claim loop" section documenting how
  workers react to `RateLimitError` from claim, so SDKs in other
  languages can match the Go behaviour.

## [0.0.13] - 2026-04-27

### Added

- Worker SDKs (Go, Python, TypeScript): add `concurrency` knob to
  `WorkerConfig` (default 1) with semaphore-gated claim loop, so a single
  worker process can hold N jobs in flight under one presence row.
- Worker SDKs: generate a per-boot `worker_session_token` UUID at `Worker`
  construction and send it as the lease fence on every claim, heartbeat,
  complete, and events call.
- Worker SDKs: auto-detect `worker_instance_id` from the runtime platform
  (Cloud Run revision + metadata, `HOSTNAME`, `FLY_MACHINE_ID`,
  `RAILWAY_REPLICA_ID`, `RENDER_INSTANCE_ID`), falling back to a generated
  UUID; the source is logged once at startup.
- CLI: add `--concurrency N` (primary, default 1) and `--instance-id`
  (advanced override) flags to the `worker` subcommand. `--workers` is
  retained for the multi-instance pool case and is mutually exclusive with
  `--concurrency`.

### Changed

- Worker protocol: `worker_id` is renamed to `worker_instance_id` on the
  wire. SDKs keep a deprecated alias on `WorkerConfig` (Go `WorkerID`,
  Python `worker_id`, TypeScript `workerId`) that logs a one-time
  deprecation warning.
- Worker SDKs: a 409 `worker_instance_conflict` from claim now surfaces as
  a hard `WorkerInstanceConflictError` out of `Worker.run` with a
  remediation message, replacing the previous log-and-keep-polling
  behaviour.

## [0.0.12] - 2026-04-27

### Added

- Go SDK: add outgoing webhook helpers for HMAC signing and verification,
  generic event-envelope parsing with raw JSON event data, and signed request
  parsing.
- Go SDK: add synthetic webhook envelope and delivery helpers for local/test
  bridges that need to post Mobius-shaped signed webhook requests.
- Go SDK: add saved workflow-definition helpers for list/get/create/update,
  plus `EnsureWorkflow` and `SyncWorkflows` reconciliation helpers.
- TypeScript and Python SDKs: add parity for webhook signature verification,
  event parsing, signed request helpers, synthetic webhook delivery helpers,
  and saved workflow-definition list/get/create/update/ensure/sync helpers.
- Docs: add cross-language SDK helper documentation and TypeScript README
  examples for the new webhook and workflow helper surfaces.

## [0.0.11] - 2026-04-27

### Added

- Go, TypeScript, and Python SDKs: add high-level run-control helpers for
  starting runs, starting workflow-definition runs, getting/listing runs,
  cancelling/resuming runs, sending signals, watching run events, and waiting
  for terminal completion.
- TypeScript and Python SDKs: add run-event watching and `wait` recovery logic
  on top of the generated OpenAPI bindings.

## [0.0.10] - 2026-04-27

### Added

- Go, TypeScript, and Python SDKs: add `WorkerPool` helpers for running
  multiple single-job workers in one process, with distinct worker identities
  and shared action registration.

### Changed

- Breaking: each SDK `Worker` now executes at most one active job lease at a
  time. Scale throughput with `WorkerPool`, multiple worker instances, or the
  CLI `--workers` option instead of per-worker job concurrency.
- CLI: replace the worker `--concurrency` option with `--workers` and update
  examples to show the new pool-oriented execution model.

## [0.0.9] - 2026-04-26

### Added

- Spec: `WorkerSession` now carries an embedded `user` profile (id, email,
  first/last name, avatar URL, timestamps) for CLI-backed human worker
  sessions, so callers don't need a second lookup to display attribution.
  Absent on service-account-backed sessions or when the user record is
  unavailable.

### Changed

- Spec docs: enumerate the full SSE run-events vocabulary
  (`run_updated`, `job_updated`, `action_appended`,
  `interaction_created` / `interaction_completed` /
  `interaction_group_claimed` / `interaction_group_released`, `custom`) on
  both project-wide and per-run streams, and instruct clients to ignore
  unknown future types rather than treat the stream as malformed.
- Go SDK: rename `RunEventTypeStepProgress` to `RunEventTypeJobUpdated` so
  the constant matches the wire value (`job_updated`) emitted by the server
  and documented in the spec. Source-incompatible for callers using the old
  name.
- Regenerate Go, TypeScript, and Python SDKs from the updated OpenAPI
  contract.

### Fixed

- Go SDK: `WatchRun` and `WatchProjectRuns` now actually stream. The
  previous implementation called the generated `*WithResponse` wrappers,
  which buffered the body via `io.ReadAll` and closed it before returning,
  so the goroutine read from a closed body and emitted no events. Switched
  to the unbuffered `StreamRunEvents` / `StreamProjectRunEvents` and
  delegated frame parsing to `wonton/sse`, which handles multi-line `data:`
  fields, `\r\n` line endings, comment frames, and an 8 MiB line buffer for
  larger envelopes.
- Go SDK: `WatchRun(ctx, id, 0)` no longer sends `?since=0`; `since=0` now
  means live-only. Pass a positive seq cursor to replay durable events.

## [0.0.8] - 2026-04-26

### Added

- CLI output formatting: `--output / -o {auto,pretty,json,yaml,text}`,
  `--fields / -F` projection, `--quiet / -q`, `--var KEY=VALUE` substitution
  in `--file` and `@-` flag contents, `--dry-run`, `@path` / `@-` support,
  YAML auto-detect on JSON-typed body flags, and repeatable `--tag KEY=VALUE`
  on tag-bearing resources. Distinct exit codes for 4xx vs. 5xx.
- `mobius workflows apply` for idempotent upsert by handle, and
  `mobius workflows init` to scaffold a starter spec.
- Per-command pretty renderers via `RegisterResponseRenderer` (only fire on
  pretty + no `--fields`); `getRun` now renders a status header and a
  per-execution-path table.
- Auth login URL overrides: `--api-url` and a separate web-URL override are
  honored when constructing the device-auth flow.

### Changed

- Trim admin/billing/org/role/integration/service-account schemas out of the
  public client surface and rename permission strings to the new
  `mobius.work.execute`, `mobius.project.view`, `mobius.access.manage` set.
- Add `widget_id` path parameter and `WorkflowRunJobCounts` schema; sync
  workflow run lifecycle/status contract.
- Tighten `TagMap` cap from 50 to 8 per resource and enforce key/value
  length and `propertyNames` in schema; drop redundant tag descriptions.
- Python codegen now uses `--strict-nullable`, so required-and-nullable
  fields produce `Optional` types and fields with non-null defaults stop
  accepting `None`.
- Regenerate Go, TypeScript, and Python SDKs from the updated OpenAPI
  contract.

### Fixed

- Device auth stays on a custom API origin instead of falling back to the
  production host.

## [0.0.7] - 2026-04-24

### Added

- Cascade-aware CLI configuration flags: `mobius runs start --config`,
  `--config-file`, `mobius runs get --show`, and project config helpers for
  setting and clearing inherited configuration.
- Named CLI credential profiles with default selection, `--profile` /
  `MOBIUS_PROFILE`, `MOBIUS_CREDENTIALS_FILE`, `auth use`, and `auth remove`.

### Changed

- Regenerated the Go, TypeScript, and Python SDKs from the updated OpenAPI
  contract.
- CLI credentials now record explicit project association and use the project
  suffix format for `mbx_` and `mbc_` credentials.

### Fixed

- `mobius auth status` now verifies saved credentials against the API and no
  longer misreports injected saved credentials as shell `MOBIUS_API_KEY`
  values.

## Earlier

See git tags for history before `v0.0.8`.
