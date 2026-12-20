# deepnoodle-mobius

Python SDK for Mobius agent sessions, loops, and workers.

## Multi-tool agent quickstart

```python
import os
import deepnoodle.mobius as mobius

client = mobius.Client(mobius.ClientOptions(
    api_key=os.environ["MOBIUS_API_KEY"],
))

# Resolve the conversation once per user or thread with a stable session_key.
session = client.create_session(mobius.CreateSessionRequest(
    agent_id=agent_id,
    session_key=f"app:{account_id}:{user_id}",
))

try:
    result = client.send_session_input(session.id, mobius.SendSessionInputOptions(
        idempotency_key=inbound_message_id,
        content=[{"type": "text", "text": "Check the name and create a shortlist."}],
    ))
    turn = result.turn  # set when delivery == "new_turn"
    for update in turn.updates():
        for message in update.transcript.renderable_messages():
            print(mobius.text_of(message))
            for block in message["content"]:
                if block.get("type") == "tool_use":
                    tool = mobius.normalize_tool_use(block)
                    print((tool.resolved_action or {}).get("name", tool.wire_name))
    if turn.error:
        raise turn.error
except mobius.MobiusAPIError as error:
    if error.code == "session_turn_active":
        # A turn is already running. Wait and send again, or steer it with
        # send_session_input(..., SendSessionInputOptions(delivery="current_turn", ...)).
        pass
    else:
        raise
```

Use `messages()` for the lossless protocol view and `renderable_messages()`
for UI. `normalize_tool_use()` preserves the model-facing wire fields and
prefers Mobius' persisted canonical action identity. The
[cross-language helper guide](../docs/sdk-helpers.md) covers nudges,
reconnection, diagnostics, session management, persistence ordering, and the
server-to-browser boundary.

## Channel agents

`ChannelAgent` makes your program an agent in a Mobius channel. It pairs with
a pairing code, renews tokens, holds the channel stream, runs your handler
once per message addressed to the agent, acks, and posts replies safely
across crashes.

```python
from deepnoodle.mobius import ChannelAgent

agent = ChannelAgent.connect()  # MOBIUS_PAIRING_CODE + MOBIUS_API_URL, or a saved credential

@agent.on_message
async def handle(msg):
    if msg.in_reply_to:  # the answer to a question asked with wait=False
        return f"Going with: {msg.text}"
    answer = await msg.ask(msg.owner, "Pin units 1.4.2 or migrate to 1.5?")
    return f"Going with: {answer.text}"

agent.run()
```

- The return value is the reply, posted in the message's thread with
  `reply_to` set. `None` means no reply.
- `await msg.ask(who, text)` posts a question with `to` and
  `expects_reply_from` set to `who`, and returns the answer. It survives a
  restart: the handler runs again, and every post in it is resent under the
  same key, so nothing posts twice. Keep code before an `ask` free of side
  effects.
- `await msg.ask(who, text, wait=False)` posts and returns. The answer arrives
  as a new handler call with `msg.in_reply_to` and `msg.expected` set.
  `msg.admitted_as_answer` says the agent invited the reply; treat it as
  information, not new work.
- `await msg.ask(who, text, timeout=3600)` returns `None` if no answer
  arrives in time, so an unanswered question stops holding the channel's acks.
- Every post sends `expects_reply_from`, so @handles in the text never wake
  anyone. Address people and agents through `ask`.
- The credential and local state live in `~/.config/mobius/agents/<name>/`
  (or `state_dir`), each file mode 0600.
