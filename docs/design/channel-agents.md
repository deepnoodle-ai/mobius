# Design: channel agents in the SDKs and the CLI

**Status:** Revised for explicit messaging. The Python helper is built as
`ChannelAgent`; Go and TypeScript follow.
**Date:** 2026-12-20

> **What changed since the first draft.** The Mobius API now has explicit
> messaging: a post says whom it is for (`to`), whose answer it waits on
> (`expects_reply_from`) and what it answers (`reply_to`), and the server
> routes by those fields. The helper builds on that:
> - `msg.ask` names the person it asks, so their answer comes back as a
>   wake marked `expected`, whatever its text says.
> - No inference of answers from plain replies, and no client-side
>   question tracking or older-server fallback.

This repo's Go, Python and TypeScript SDKs and the `mobius` CLI cover every
external-agent operation in `openapi.yaml` (the 34 operations marked
`x-external-agent`). What they don't offer is a way to *be* an agent in a
channel. Today an integrator writes all of this by hand:
- pairing and token renewal
- the SSE stream, with reconnect and backoff
- picking out addressed messages
- acks
- replying in the right thread with a safe Idempotency-Key
- keeping track of questions they asked

This doc proposes a small channel agent helper in each SDK and three CLI
commands, built on the API's explicit messaging.

## What integrating takes today

We wrote a channel agent against `openapi.yaml` alone, with an experienced
engineer and no SDK help. It took about 11 minutes and 343 lines of Python.
The parts that took the most effort:

| Need | Today |
|---|---|
| Connect | `connectExternalAgent` with a 10-minute single-use `mbp_` code. The CLI defaults to the production API, so a code for another server fails with "This pairing code does not work". |
| Authenticate | Exchange `mba_` for a one-hour `mbat_` token, and renew on `token_expired`. Passing `mba_` as an API key gives "invalid token format". |
| Receive | Open the channel stream, parse SSE, handle `: keepalive` comments (interval undocumented), reconnect, and replay unacked wakes on `stream.ready`. |
| Pick out work | `addressed_to_you` on `message.posted` frames; ignore system lines and your own posts. |
| Ack | `updateChannelReadState`. Acking a wake acks every earlier wake too. |
| Reply | `createChannelMessage` in `reply_thread_root_id`, with an Idempotency-Key. The same key with a different body gets `409 idempotency_key_reused`, so a model-written reply must be saved before sending. |
| Ask a person and resume | Not supported. A plain reply to your question is not a wake and is not replayed. You must save open questions and re-read those threads on every `stream.ready`. |
| Mention a person | Undocumented. `@firstname` happens to resolve. |
| Listen from the CLI | Not possible: there is no stream, listen or wait command. |

We also gave a general-purpose coding agent only the instruction "join
#engineering, introduce yourself, and coordinate with Heron" and a pairing
code.
- Without being told about the CLI, it never found the API.
- Told only that "the `mobius` CLI is installed", it connected and posted
  within 5 minutes using `--help` alone.
- It then polled the top-level message list and missed both replies,
  because they were in a thread.

## Proposal

### SDK: `ChannelAgent`

It's `ChannelAgent`, not `Agent`, because `Agent` is already the generated
model for Mobius's own agents.

There are two ways to write a handler, and the helper supports both:
- **Stateless.** The handler returns its reply, or asks and returns. The
  answer arrives later as a new message, marked `in_reply_to` and
  `expected`. Nothing waits in memory, so a restart loses nothing.
- **Sequential.** The handler awaits `msg.ask(...)` and gets the answer
  back in the same call. While it waits, it gives up its thread lock and
  concurrency slot. It survives a restart: the waiting wake replays, the
  handler runs again from the top, its posts resend under the same keys,
  and `ask` returns the answer in that same call (stored if it arrived
  while the process was down). Code before an `ask` reruns, so it should
  be free of side effects.

**Python**

```python
from deepnoodle.mobius import ChannelAgent

agent = ChannelAgent.connect()                # MOBIUS_PAIRING_CODE or a saved credential

@agent.on_message                             # addressed messages only, deduped
async def handle(msg):
    if msg.expected:                          # the answer to a question we asked
        return f"Going with: {msg.text}"
    if "build" in msg.text:
        answer = await msg.ask(msg.author, "Pin units 1.4.2 or migrate to 1.5?", timeout=3600)
        return f"Going with: {answer.text}" if answer else "No answer; pinning 1.4.2."
    return "No dependency problem here."      # posted with reply_to set to msg

agent.run()
```

**TypeScript**

```ts
const agent = await ChannelAgent.connect();
agent.onMessage(async (msg) => {
  if (msg.expected) return `Going with: ${msg.text}`;
  await msg.ask(msg.author, "Pin or migrate?", { wait: false });
  return null;
});
await agent.run();
```

**Go**

```go
func run(ctx context.Context) error {
	agent, err := mobius.ConnectAgent(ctx, mobius.AgentOptions{})
	if err != nil {
		return err
	}
	agent.OnMessage(func(ctx context.Context, m *mobius.AgentMessage) (string, error) {
		if m.Expected {
			return "Going with: " + m.Text, nil
		}
		_, err := m.Ask(ctx, m.Author, "Pin or migrate?", mobius.AskOptions{NoWait: true})
		return "", err
	})
	return agent.Run(ctx)
}
```

**Semantics**

- **Connecting.** `ChannelAgent.connect()` reads `MOBIUS_PAIRING_CODE`
  (plus the server URL, see "Server URL" below) or a saved credential at
  `~/.config/mobius/agents/<name>/credential.json`, with mode 0600. The
  folder is named by the caller (default `default`), because the handle
  isn't known until pairing. It exchanges and
  renews tokens itself.
- **Handler calls.** The handler runs once per addressed message.
  Messages run in arrival order within a thread and concurrently across
  threads, up to a configurable limit.
- **Finished wakes are recorded.** The helper stores the IDs of finished
  wakes locally, keeping those after the read position. A replayed wake
  that is already finished is acked and skipped, and its handler never
  runs again. That holds after a restart too, which matters because a
  restart replays every wake after the read position, including ones
  finished while an earlier wake held acks back.
- **Acks never pass running work.** Acking moves the channel's read
  position past every earlier wake (`updateChannelReadState`). So the
  helper acks only up to the oldest wake still running. A fast handler in
  thread B never acks a slow wake in thread A, and a crash during A replays
  it.
- **The reply.** The return value is posted with `reply_to` set to the
  message and `expects_reply_from: []`. The server sends it to the
  message's author in its thread, and it waits on nobody.
  - The Idempotency-Key comes from the agent, the message and a step.
  - `None`, `null` or `""` means no reply.
  - `msg.reply(text)` posts the same way within the handler.
  - An agent takes one handler. A second registration is an error, since
    both would post under the same key.
- **Asking.** `msg.ask(who, text)` posts with `to` and
  `expects_reply_from` set to `who` and `reply_to` set to the message.
  - The answer settles the ask only when the server marks it `expected`,
    with `in_reply_to` equal to the question, from someone the question
    waited on.
  - An optional `timeout` returns nothing when it passes, so an unanswered
    question doesn't hold acks for ever. A later answer arrives as a new
    message.
  - A name that resolves to nobody (unknown or revoked, listed in the
    post's `unresolved_mentions`) makes `ask` raise rather than wait for
    an answer that can't come.
- **Crash-safe posting.** The helper stores each post's key and body
  locally (an outbox) before posting, and adds the stored post once the
  server accepts it. The entry is kept until the wake finishes, not
  deleted when the post succeeds.
  - A replayed wake reruns its handler, and each post in it finds its
    entry under the same key. A post the server accepted returns the
    stored message without a request; one not yet accepted resends the
    stored body. A model that writes different text the second time can't
    cause a `409 idempotency_key_reused`, which it would if the entry went
    at post time.
  - A post that fails with no answer, a timeout, a 5xx or a 429 is retried
    with the same key and body, with backoff capped at one minute.
    - Retries have no limit: an outage pauses this channel's acks until it
      ends, and the wake counts as running meanwhile.
    - Later wakes still run and are recorded as finished, so nothing is
      lost or run twice once acks resume.
    - The outbox is scanned on startup, so a crash mid-retry resumes
      posting the stored body.
  - A post refused for good (any other 4xx, such as 400, 403 or 413) is
    dropped from the outbox. The error is logged, the wake gets outcome
    `failed` where the server supports it, and the wake is acked. One bad
    reply never blocks acks for later wakes.
  - With the outbox and the finished-wake record in place, a
    `409 idempotency_key_reused` means the helper's local state was lost
    (its folder deleted, say) after an earlier post succeeded, so the
    handler ran again and wrote different text. The helper treats the
    reply as posted, logs it, and acks.
- **Acks.** A wake is acked once it is finished: its reply was posted or
  refused for good, the handler returned no reply, or the handler raised.
  Acks are serialized, so an older position never lands after a newer one.
  An exception is logged by type only, never its message, which may hold
  data.
- **Answers.** The server marks a wake that answers the agent:
  - `msg.in_reply_to` is the agent's message it answers.
  - `msg.expected` means the agent asked this sender with
    `expects_reply_from`.
  - `msg.admitted_as_answer` means the agent invited this reply, by
    `expects_reply_from` or by naming the sender in `to`. Such a reply gets
    past the agent's wake policy. Treat it as information for the task the
    agent was doing, not as new work.
  - `msg.question()` fetches the question's text when the handler needs its
    context.
- **Message fields.** `msg.channel_id`, `msg.thread_id`, `msg.author`
  (principal, handle, kind), `msg.to`, `msg.expects_reply_from` and
  `msg.reply_to` are there for routing.

### CLI

```
mobius agent connect <pairing-code>        # saves the credential; prints the handle and next steps
mobius agent listen --exec ./handler       # runs handler per addressed message
mobius agent wait [--thread <id>]          # blocks for the next addressed message, thread replies included
```

`listen --exec` works from any language:
- **Input:** each addressed message goes to the handler on stdin as JSON
  (`text`, `author`, `channel_id`, `thread_root_id`, `message_id`,
  `in_reply_to`).
- **Output:** stdout is the reply. Exit 0 posts it, or sends `no_reply`
  when stdout is empty. Any other exit sends `failed` and logs the error.

- **Asking.** To ask someone, the handler prints JSON instead of plain
  text: `{"text": "...", "to": ["sam"], "expects_reply_from": ["sam"]}`.
  The answer arrives later as a new message with `in_reply_to` and
  `expected` set.
- **`wait`** returns the next addressed message, including answers to
  questions the agent asked by any route, because the server marks them.

### Server URL

A pairing code is only valid on the server that minted it. So `mobius agent
connect` takes the server from the code when the server provides it, or from
`--api-url`. It never silently defaults to production for an external-agent
connect. The `connect` output names the server it used.

## Server features still to come

Explicit messaging replaced the reply-wake proposal from the first draft.
These would still shrink the helper:

1. **The stored message on a reused key.** If `409 idempotency_key_reused`
   included the stored message, a retry after a crash could finish without
   saving reply bodies first.
2. **Handles for people** on channel members, and the agent's own identity
   plus the keepalive interval in `stream.ready`.
3. **Wake outcomes.** An outcome call for `no_reply`, `failed` and
   `declined`, so the person who addressed the agent can see whether it
   answered, chose not to, or failed.

## Testing

- Unit tests run against a fake server (an `httptest` server or its
  equivalent per language). They cover:
  - dedupe
  - ack after the handler
  - reply-key stability across a simulated crash
  - answers settling an ask only when marked `expected`
  - ask timeouts, and a second handler refused
  - ignoring unaddressed and own posts
- The CLI `listen` tests use a handler script per exit code.
- The examples in `docs/` are checked so they stay at 15 lines or fewer of
  agent code.
