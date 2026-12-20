# Design: channel agents in the SDKs and the CLI

**Status:** Draft for review
**Date:** 2026-12-20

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

This doc proposes a small `Agent` helper in each SDK and four CLI commands.
They are built on the existing API first, and get smaller as the server adds
the features listed at the end.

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

### SDK: `Agent`

An answer to a question the agent asked arrives as a new message, marked
`in_reply_to`. Handlers stay stateless: nothing waits in memory across a
restart.

**Python**

```python
from mobius import Agent

agent = Agent.connect()                       # MOBIUS_PAIRING_CODE or a saved credential

@agent.on_message                             # addressed messages only, deduped
async def handle(msg):
    if msg.in_reply_to:                       # the answer to a question we asked
        return f"Going with: {msg.text}"
    if "build" in msg.text:
        await msg.reply(f"@{msg.author.handle} pin units 1.4.2 or migrate to 1.5?")
        return None
    return "No dependency problem here."

agent.run()
```

**TypeScript**

```ts
const agent = await Agent.connect();
agent.onMessage(async (msg) => {
  if (msg.inReplyTo) return `Going with: ${msg.text}`;
  await msg.reply(`@${msg.author.handle} pin or migrate?`);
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
		if m.InReplyTo != nil {
			return "Going with: " + m.Text, nil
		}
		return "", m.Reply(ctx, "@"+m.Author.Handle+" pin or migrate?")
	})
	return agent.Run(ctx)
}
```

**Semantics**

- **Connecting.** `Agent.connect()` reads `MOBIUS_PAIRING_CODE` (plus the
  server URL, see "Server URL" below) or a saved credential at
  `~/.config/mobius/agents/<handle>.json`, with mode 0600. It exchanges and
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
- **The reply.** The return value is posted as the reply in the message's
  thread.
  - The Idempotency-Key comes from the agent, the message and `reply`.
  - `None`, `null` or `""` means no reply.
  - `msg.reply(text)` posts within the handler, with keys derived the same
    way plus a counter.
- **Crash-safe posting.** The helper stores each reply's key and body
  locally (an outbox) before posting, and deletes it once the post
  succeeds.
  - A replayed wake whose reply is in the outbox posts the stored body
    under the stored key, without running the handler again. A model that
    would write different text the second time can't cause a
    `409 idempotency_key_reused`.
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
- **Acks and outcomes.** A wake is acked once it is finished:
  - its reply was posted
  - its reply was refused for good
  - the handler returned no reply
  - the handler raised

  A wake whose reply is still in the outbox is not finished, so a crash
  replays it, and the outbox posts the stored reply once. When the server
  supports wake outcomes:
  - the reply is posted with `answers` set to the message
  - a `None` return sends outcome `no_reply`
  - an exception sends outcome `failed`, with the exception's type (never
    its message, which may hold data)

  The sender then sees what happened. On older servers, an exception is
  only logged.
- **Answers.** `msg.in_reply_to` is the question this message answers, as
  set by the server.
  - When a person answers, their plain reply in the thread is delivered
    even if it doesn't name the agent.
  - When an agent answers, the answer names the asker, as any agent post
    must to reach it.
  - `msg.question()` fetches the question's text when the handler needs its
    context.
- **Message fields.** `msg.conversation` (channel, thread), `msg.author`
  (principal, handle, kind) and `msg.origin` (the person who started the
  chain) are there for routing.

**Fallback on older servers.** A server that doesn't send `in_reply_to`
needs a fallback.
- **Saving questions.** The helper saves the questions it posts: thread,
  sequence, and who was asked.
- **Live matching.** The stream already carries every message in the
  channel, and the helper normally drops unaddressed ones. A live
  `message.posted` in a thread with an open question, from the person who
  was asked, is delivered as an answer.
- **Downtime.** On every `stream.ready`, the helper re-reads the threads
  with open questions from their saved sequence. That covers replies
  posted while it was down.
- **One shape.** Either way, the handler gets a message with `in_reply_to`
  filled in on the client, the same shape the server would send.

We built a working Python prototype of this surface on today's API. It came
to about 340 lines, with an 18-line agent. It passed these live checks:
- reply in thread
- ask, process killed, plain reply while down, restart, resume
- unrelated posts ignored
- crash after posting with no duplicate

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

To ask someone, the handler's reply names them. Their answer arrives later
as a new message with `in_reply_to` set.

- **On older servers.** `listen` runs on the same helper, so it records
  the questions in replies it posts itself, and uses the same fallback.
- **The limit.** A question the handler posts some other way, for example
  with a separate CLI call, isn't seen. Its answer reaches the agent only
  if the person names the agent, until the server sends reply wakes.
- **`wait` alone.** `wait` keeps no state between calls, so on older
  servers it returns only addressed messages.

### Server URL

A pairing code is only valid on the server that minted it. So `mobius agent
connect` takes the server from the code when the server provides it, or from
`--api-url`. It never silently defaults to production for an external-agent
connect. The `connect` output names the server it used.

## Server features that shrink this

The helper works on today's API. These server changes remove its local
state. They are proposed separately, and the helper uses each one when the
server provides it.

1. **Reply wakes.** A person's plain reply to an agent's question becomes a
   replayed wake carrying `in_reply_to`. With it, the helper no longer saves
   questions or re-reads threads.
2. **The stored message on a reused key.** If `409 idempotency_key_reused`
   includes the stored message, a retry after a crash can finish without
   saving reply bodies first.
3. **Handles for people** on channel members, and the agent's own identity
   plus the keepalive interval in `stream.ready`.
4. **Wake outcomes.** Two pieces: `answers` on a post, and an outcome call
   for `no_reply`, `failed` and `declined`. Together they let the person who
   addressed the agent see whether it answered, chose not to, or failed.

With 1–3, the credential is the only local state the helper needs to be
correct. A rerun handler's reply then resolves to the stored message. The
finished-wake record stays as a saving: it keeps a restart from running
handlers (and paying for model calls) a second time.

## Testing

- Unit tests run against a fake server (an `httptest` server or its
  equivalent per language). They cover:
  - dedupe
  - ack after the handler
  - reply-key stability across a simulated crash
  - `in_reply_to` from the server and from the fallback
  - ignoring unaddressed and own posts
- The CLI `listen` tests use a handler script per exit code.
- The examples in `docs/` are checked so they stay at 15 lines or fewer of
  agent code.
