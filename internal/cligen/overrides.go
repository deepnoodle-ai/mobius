package main

// Override lets maintainers adjust, rename, or suppress the CLI command the
// generator would emit for a given OpenAPI operation.
//
//   - Skip=true drops the operation entirely. Use this when the command is
//     hand-written elsewhere in the mobius command package.
//   - Group overrides the subcommand group (default: the operation's first
//     OpenAPI tag).
//   - Command overrides the leaf command name (default: derived from the
//     operationId, e.g. `listSkills` -> `list`, `getSkill` -> `get`).
//   - Description overrides the short help string (default: the OpenAPI
//     operation summary).
//   - AllowEmptyBody lets the command send an empty body when every body
//     field is optional. By default such a command requires at least one
//     flag or --file, so that a bare `update` does not silently no-op. Set it
//     when the empty body is a real request.
//   - EmptyStringFields names required string body fields, by wire name,
//     whose empty string is a real value. The required check then fails only
//     when neither the flag nor --file supplies the key, so `--x ""` passes.
//   - ServerCheckedFields names required body fields, by wire name, whose
//     rule depends on other fields, such as a message body that may be empty
//     when files are attached. The command does not check them and leaves
//     the rule to the server.
//   - PathFlags turns path parameters, by wire name, into optional flags and
//     gives the value sent when the flag is absent. Use it when the API takes
//     a wildcard in the path, so the common call stays short.
//   - ArgDefaults makes a path parameter, by wire name, an optional argument
//     and gives the value sent when the user leaves it out. Only the last
//     argument can be optional.
type Override struct {
	Skip                bool
	Group               string
	Command             string
	Description         string
	AllowEmptyBody      bool
	EmptyStringFields   []string
	ServerCheckedFields []string
	PathFlags           map[string]string
	ArgDefaults         map[string]string
}

// overrides is the generator's override table, keyed by operationId.
//
// Add an entry here when:
//   - You need to hand-write a command (set Skip: true and implement it in
//     the mobius command package).
//   - The auto-derived group, command name, or description is awkward.
//
// The recurring rename is the redundant resource token: the auto-derivation
// only strips the resource word for verbs it recognises, so operations like
// `pauseRoutine` or `respondToInteraction` keep a noun the group name already
// carries. Strip it so every leaf in a group reads verb-first.
//
// Entries are grouped by command group so the file mirrors how a user reads
// `mobius --help`.
var overrides = map[string]Override{
	// --- actions ----------------------------------------------------------
	"invokeAction": {Command: "invoke"},
	// Hand-written: create and rotate reveal one-time secret material, so the
	// commands require an explicit sink (--secret-file or --show-secret)
	// instead of printing the signing secret by default.
	"createAction":       {Skip: true},
	"rotateActionSecret": {Skip: true},

	// --- agents -----------------------------------------------------------
	"provisionAgentInbox":          {Command: "provision-inbox"},
	"saveAgentMessagingBinding":    {Command: "save-messaging-binding"},
	"saveAgentMemoryEntry":         {Command: "save-memory-entry"},
	"promoteAgentMemoryEntry":      {Command: "promote-memory-entry"},
	"revertAgentMemoryPromotion":   {Command: "revert-memory-promotion"},
	"replaceAgentSkillAssignments": {Command: "replace-skill-assignments"},
	// Lists deleted agents. The default `list-agents` reads as the live list
	// next to `agents list`.
	"listDeletedAgents": {Command: "list-deleted"},
	// `name` is optional: a bare restore keeps the old name.
	"restoreAgent": {AllowEmptyBody: true},
	// Desktop agent turns: match the derived `list-turns` / `get-turn`
	// instead of repeating "agent" in each leaf.
	"createLocalAgentTurn":    {Command: "create-turn"},
	"acceptAgentTurn":         {Command: "accept-turn"},
	"declineAgentTurn":        {Command: "decline-turn"},
	"holdAgentTurn":           {Command: "hold-turn"},
	"completeAgentTurn":       {Command: "complete-turn"},
	"failAgentTurn":           {Command: "fail-turn"},
	"upsertAgentTurnMessages": {Command: "upsert-turn-messages"},

	// --- principals -------------------------------------------------------
	// Hand-written so `principals create NAME --role Operator --with-key`
	// can perform the common role-bearing onboarding sequence in one command.
	"createPrincipal": {Skip: true},

	// --- skills -----------------------------------------------------------
	// Hand-written so `skills import PATH|-` takes the skill document itself
	// (a Claude Code / Dive-style markdown file) instead of a JSON request
	// body wrapping it.
	"importSkill": {Skip: true},

	// --- interactions -----------------------------------------------------
	"respondToInteraction": {Command: "respond"},

	// --- api-keys ---------------------------------------------------------
	// Drop the redundant `key` token; the group name already carries it.
	"createAPIKey": {Command: "create"},
	"listAPIKeys":  {Command: "list"},
	"deleteAPIKey": {Command: "delete"},

	// --- organizations ------------------------------------------------------
	// Reads default to the caller's own organization, so `organizations get`
	// says which one a credential is signed in to. Writes name theirs.
	"getOrg":        {ArgDefaults: map[string]string{"org_id": "current"}},
	"getOrgContext": {ArgDefaults: map[string]string{"org_id": "current"}},
	// Pairs with `get-context`, which derives cleanly.
	"replaceOrgContext": {Command: "replace-context"},
	// Pairs with `get-deletion` / `cancel-deletion`, which derive cleanly.
	"scheduleOrgDeletion": {Command: "schedule-deletion"},

	// --- permissions ------------------------------------------------------
	"listOrgPermissions": {Command: "list"},

	// --- artifacts --------------------------------------------------------
	// Multipart upload: the generated client exposes it only in raw-body
	// form, so `artifacts upload` is hand-written in artifacts.go.
	"createArtifact": {Skip: true},

	// --- jobs -------------------------------------------------------------
	// The worker socket is a WebSocket transport endpoint, not a normal JSON
	// request/response operation. The hand-written `mobius worker` command is
	// the public CLI entrypoint for this path.
	"openWorkerSocket": {Skip: true},

	// --- library ----------------------------------------------------------
	// Hand-written so the command writes the file, not a link to it.
	"getLibraryFileContent": {Skip: true},
	// `moveLibraryFile` would derive to `move-library-file`. `updateLibraryFile`
	// only renames a file within its place, so it reads as `rename`; moving
	// between places (sharing a file or taking it back) is `move`.
	"moveLibraryFile":   {Command: "move", Description: "Move a file to the team's files or a person's own"},
	"updateLibraryFile": {Command: "rename", Description: "Rename or refile a file within its place"},
	// The old `artifacts rmdir` refused a non-empty folder. This one trashes
	// everything under it, so the help line says so.
	"deleteLibraryFolder": {Description: "Move a folder and every file under it to the trash (preview with --dry-run)"},
	// An empty `new_path` with `to_place` moves the contents to the top of
	// the destination place.
	"moveLibraryFolder":  {Command: "move-folder", EmptyStringFields: []string{"new_path"}},
	"restoreLibraryFile": {Command: "restore", Description: "Restore a file from the trash"},
	// `copyLibraryFile` would derive to `copy-library-file`; pair with move.
	"copyLibraryFile":   {Command: "copy", Description: "Copy a file to another place"},
	"copyLibraryFolder": {Command: "copy-folder", Description: "Copy a folder and every file under it"},

	// --- routines ---------------------------------------------------------
	"runRoutineNow":               {Command: "run-now"},
	"pauseRoutine":                {Command: "pause"},
	"resumeRoutine":               {Command: "resume"},
	"approveRoutineProposal":      {Command: "approve-proposal"},
	"dismissRoutineProposal":      {Command: "dismiss-proposal"},
	"updateRoutineReadState":      {Command: "mark-read"},
	"acceptRoutineResponsibility": {Command: "accept"},
	// `-` means any routine, so both commands work without naming one.
	"listRoutineOccurrences": {PathFlags: map[string]string{"routine_id": "-"}},
	"getRoutineOccurrence":   {PathFlags: map[string]string{"routine_id": "-"}},

	// --- sessions ---------------------------------------------------------
	// `cancelTurn` and `cancelSession` both auto-derive to `cancel` (the
	// trailing resource word is stripped), so one would land as `cancel-2`.
	// Name the turn-scoped op explicitly so it joins the turn family
	// (`get-turn`/`list-turns`/`delete-turn`); `cancelSession` keeps `cancel`.
	"cancelTurn":             {Command: "cancel-turn"},
	"updateSessionReadState": {Command: "mark-read"},
	// Without an override, `cancelNudge` steals the existing `cancel` leaf
	// from `cancelSession`. `sendSessionInput` derives to `send-input`.
	"cancelNudge":             {Command: "cancel-nudge"},
	"compactSession":          {Command: "compact"},
	"streamSessionTranscript": {Command: "stream-transcript"},
	// Multipart upload: the generated client exposes it only in raw-body
	// form, so `sessions attach` is hand-written in session_attachments.go.
	"createSessionAttachment": {Skip: true},

	// --- tables -----------------------------------------------------------
	// Row operations use verbs the auto-derivation doesn't recognise
	// (query/search/upsert) or produce an awkward leaf when combined with the
	// `Table` resource word (bulkCreateTableRows → bulk-table-rows). Spell out
	// the leaf names so every command reads as `<verb>-row(s)`.
	"upsertTableRow":      {Command: "upsert-row"},
	"queryTableRows":      {Command: "query-rows"},
	"searchTableRows":     {Command: "search-rows"},
	"bulkCreateTableRows": {Command: "bulk-create-rows"},

	// --- monitors -----------------------------------------------------------
	"listMonitorUpdates": {Description: "List what a monitor found: new items and changed values"},

	// --- projects -----------------------------------------------------------
	"createProjectAppVersion": {Skip: true}, // projects push-app reads a local directory.
	// `search` is not an auto-derived verb, so the leaf would repeat the
	// group (projects search-project).
	"searchProject": {Command: "search"},

	// --- channels and external agents --------------------------------------
	// The spec splits external agent operations across the `channels` and
	// `external-agent` tags, and the derived leaves repeat the resource word
	// (external-agent connect-external-agent). Keep every operation on one
	// external agent under `external-agents`, and the channel operations
	// under `channels` with short verbs.
	"connectExternalAgent":         {Group: "external-agents", Command: "connect"},
	"exchangeExternalAgentToken":   {Group: "external-agents", Command: "token"},
	"getExternalAgent":             {Group: "external-agents", Command: "get"},
	"deleteExternalAgent":          {Group: "external-agents", Command: "delete"},
	"setExternalAgentStatus":       {Group: "external-agents", Command: "set-status"},
	"replaceProjectExternalAgents": {Group: "external-agents", Command: "replace-agents"},
	"replaceChannelExternalAgents": {Command: "replace-external-agents"},
	"findChannelMessages":          {Command: "find-messages"},
	"setChannelLiveReply":          {Command: "set-live-reply"},
	"declineChannelWake":           {Command: "decline-wake"},
	// The body may be empty when upload_ids names a file, and Mobius writes
	// it from the view's button for a widget_submission.
	"createChannelMessage": {ServerCheckedFields: []string{"body"}},
	// Multipart upload: the generated client exposes it only in raw-body
	// form. Not in the CLI yet.
	"createChannelUpload": {Skip: true},
	// The generated command reads the whole SSE body before printing, so a
	// live stream never prints. Leave it out until the CLI streams.
	"streamChannels": {Skip: true},
}

// groupDescriptions is an opt-in table of subcommand group descriptions,
// keyed by group name (i.e. the kebab-case tag or explicit Override.Group).
//
// Descriptions should be short noun phrases (roughly 4–8 words) that read
// well when listed vertically in `mobius --help`. Prefer consistent
// grammatical shape across entries. Every group the generator emits should
// have one — `mobius --help` prints a bare group name otherwise.
var groupDescriptions = map[string]string{
	"actions":         "Actions that agents and workers invoke",
	"agents":          "Agent identities, memory, and lifecycle",
	"api-keys":        "API keys scoped to the org",
	"artifacts":       "Stored files, uploads, and storage quota",
	"billing":         "Recorded usage events for the org",
	"catalog":         "Available actions, events, and models",
	"channels":        "Shared channels, messages, and members",
	"external-agents": "Agents outside Mobius that join channels",
	"interactions":    "Information, approval, and review requests between users and agents",
	"library":         "The company's, people's, and projects' files",
	"monitors":        "What a project's monitors follow, and what changed",
	"organizations":   "Organization settings and control plane",
	"permissions":     "Assignable org permission catalog",
	"principals":      "Machine identities and their roles",
	"projects":        "Projects and searches of their files",
	"roles":           "Org roles and assignments",
	"routines":        "Scheduled routines, occurrences, and rosters",
	"sessions":        "Conversation sessions, transcripts, and turns",
	"skills":          "Skill templates that shape agent behavior and tool access",
	"streams":         "Live data sent to Mobius",
	"tables":          "Org-scoped tables and rows",
}
