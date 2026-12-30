"""ChannelAgent against an in-process fake of the channel API.

The fake implements the parts of explicit messaging the helper relies on:
posts with ``to`` / ``expects_reply_from`` / ``reply_to`` and Idempotency-Key
replay (409 on a changed body), open questions and reply inference for plain
thread posts, ``agent_wakes[]`` with ``in_reply_to`` / ``expected`` /
``admitted_as``, thread listing, the SSE stream (replay of unacked wakes, then
``stream.ready``, then live frames), the read-state ack and the member list.
One external agent (wren) is live; tests post as people directly.
"""

from __future__ import annotations

import asyncio
import json
import re
import stat
from pathlib import Path
from typing import Any, Callable

import httpx
import pytest
import pytest_asyncio

from deepnoodle.mobius import AgentMessage, ChannelAgent, MobiusAPIError

CH = "ch_build"
WREN, SAM, DUCK, KIT = "p_wren", "p_sam", "p_duck", "p_kit"
MEMBERS = [
    {"principal_id": WREN, "handle": "wren", "display_name": "Wren", "kind": "external_agent"},
    {"principal_id": SAM, "display_name": "Sam Lee", "kind": "person"},
    {"principal_id": DUCK, "handle": "duck", "display_name": "Duck", "kind": "agent"},
    {"principal_id": KIT, "display_name": "Kit Park", "kind": "person"},
]
PEOPLE = {SAM, KIT}
BASE = "https://mobius.test"


class Crash(BaseException):
    """Dies like a kill: past every ``except Exception`` in the helper."""


class FakeMobius:
    def __init__(self) -> None:
        self.msgs: list[dict[str, Any]] = []
        self.seq = 0
        self.keys: dict[str, tuple[str, dict[str, Any]]] = {}
        self.post_log: list[tuple[str, int]] = []
        self.post_bodies: list[dict[str, Any]] = []
        self.acks: list[tuple[str, int]] = []
        self.read_pos = 0
        self.streams: list[asyncio.Queue[dict[str, Any] | None]] = []
        self.policy_admits: Callable[[str], bool] = lambda author: True
        self.crash_after_key: str | None = None
        self.post_failures: list[int] = []  # statuses to return before storing, in order
        self.token_failures: list[int] = []  # statuses the token endpoint returns first, in order
        self.token_calls = 0
        self.agent_get_status = 200
        self.paired = False

    # ------------------------------------------------------------ rule engine
    def by_id(self, mid: str) -> dict[str, Any]:
        return next(m for m in self.msgs if m["id"] == mid)

    def resolve(self, refs: list[str] | None) -> list[str]:
        out = []
        for r in refs or []:
            h = r.lstrip("@").lower()
            for m in MEMBERS:
                if r == m["principal_id"] or h == (m.get("handle") or m["display_name"].split()[0]).lower():
                    out.append(m["principal_id"])
        return out

    def _open_for(self, author: str, thread: str) -> list[dict[str, Any]]:
        qs = [m for m in self.msgs if m["reply_thread_root_id"] == thread and author in m.get("expects_reply_from", [])]
        return [
            q
            for q in qs
            if not any(p["author"]["principal_id"] == author and p.get("reply_to") == q["id"] for p in self.msgs)
        ]

    def create(
        self,
        author: str,
        body: str,
        *,
        thread: str | None = None,
        reply_to: str | None = None,
        to: list[str] | None = None,
        expects: list[str] | None = None,
        structured: bool = False,
    ) -> tuple[dict[str, Any], list[str] | None]:
        to_ids, expects_ids = self.resolve(to), self.resolve(expects)
        inferred, candidates = False, None
        if reply_to:
            thread = self.by_id(reply_to)["reply_thread_root_id"]
        elif thread:
            open_qs = self._open_for(author, thread)
            if len(open_qs) == 1:
                reply_to, inferred = open_qs[0]["id"], True
            elif len(open_qs) > 1:
                candidates = [q["id"] for q in open_qs]
        wake: dict[str, Any] | None = None
        if author != WREN:
            named = WREN in to_ids + expects_ids if structured else re.search(r"(?<![\w@])@wren\b", body) is not None
            if named and self.policy_admits(author):
                wake = {"agent_id": WREN, "handle": "wren", "woken": True}
            q = self.by_id(reply_to) if reply_to else None
            if q and q["author"]["principal_id"] == WREN:
                base = wake or {"agent_id": WREN, "handle": "wren", "woken": True}
                if author in q.get("expects_reply_from", []):
                    # Every invited reply is admitted as an answer, whether
                    # or not the wake policy also admits the poster.
                    wake = {**base, "in_reply_to": q["id"], "expected": True, "admitted_as": "answer"}
                elif author in PEOPLE and self.policy_admits(author):
                    wake = {**base, "in_reply_to": q["id"]}
        self.seq += 1
        mid = f"m{self.seq}"
        m: dict[str, Any] = {
            "id": mid,
            "seq": self.seq,
            "channel_id": CH,
            "body": body,
            "author": {"principal_id": author},
            "reply_thread_root_id": thread or mid,
        }
        if thread:
            m["thread_root_id"] = thread
        if structured:
            m["to"] = to_ids or ([self.by_id(reply_to)["author"]["principal_id"]] if reply_to else [])
            m["expects_reply_from"] = expects_ids
        if reply_to:
            m["reply_to"] = reply_to
        if inferred:
            m["reply_inferred"] = True
        if wake:
            m["agent_wakes"] = [wake]
        self.msgs.append(m)
        frame: dict[str, Any] = {"type": "channel.change", "kind": "message.posted", "channel_id": CH, "message": m}
        if wake:
            frame["addressed_to_you"] = True
        for s in self.streams:
            s.put_nowait(frame)
        return m, candidates

    def posts_by(self, author: str) -> list[dict[str, Any]]:
        return [m for m in self.msgs if m["author"]["principal_id"] == author]

    def drop_streams(self) -> None:
        for s in self.streams:
            s.put_nowait(None)
        self.streams = []

    # ------------------------------------------------------------ HTTP
    async def handle(self, request: httpx.Request) -> httpx.Response:
        path, method = request.url.path, request.method
        body = json.loads(request.content) if request.content else {}
        if path == "/v1/external-agents/connect":
            if body.get("pairing_code") != "mbp_good":
                return httpx.Response(401, json={"error": {"code": "unauthorized"}})
            self.paired = True
            return httpx.Response(
                200, json={"credential": "mba_x", "external_agent_id": "ea_wren", "handle": "wren", "channel_id": CH}
            )
        if path == "/v1/external-agents/token":
            self.token_calls += 1
            if self.token_failures:
                return httpx.Response(self.token_failures.pop(0), json={"error": {"code": "unavailable"}})
            return httpx.Response(200, json={"access_token": "tok", "expires_at": "2099-01-01T00:00:00Z", "scope": "bridge"})
        if request.headers.get("Authorization") != "Bearer tok":
            return httpx.Response(401, json={"error": {"code": "token_expired"}})
        if path == "/v1/external-agents/ea_wren" and self.agent_get_status != 200:
            return httpx.Response(self.agent_get_status, json={"error": {"code": "forbidden"}})
        if path == "/v1/external-agents/ea_wren":
            return httpx.Response(
                200,
                json={
                    "agent_principal_id": WREN,
                    "handle": "wren",
                    "owner_principal_id": SAM,
                    "channel_id": CH,
                    "channels": [{"channel_id": CH}],
                },
            )
        if path == f"/v1/channels/{CH}/members":
            at = int(request.url.params.get("cursor", 0))  # one member a page
            more = at + 1 < len(MEMBERS)
            return httpx.Response(
                200, json={"items": MEMBERS[at : at + 1], "has_more": more, "next_cursor": str(at + 1) if more else None}
            )
        if path == "/v1/channels/stream":
            return self._stream()
        if path == f"/v1/channels/{CH}/messages" and method == "GET":
            t, after = request.url.params.get("thread_root_id"), int(request.url.params.get("after_sequence", 0))
            items = [m for m in self.msgs if (m["id"] == t or m.get("thread_root_id") == t) and m["seq"] > after]
            return httpx.Response(200, json={"items": items[: int(request.url.params.get("limit", 100))]})
        if path == f"/v1/channels/{CH}/messages" and method == "POST":
            return self._post(request.headers["Idempotency-Key"], body)
        if path == f"/v1/channels/{CH}/read-state":
            m = self.by_id(body["message_id"])
            self.acks.append((m["id"], m["seq"]))
            if m.get("agent_wakes"):
                self.read_pos = max(self.read_pos, m["seq"])
            return httpx.Response(200, json={"last_read_seq": self.read_pos})
        if method in ("PUT", "DELETE"):
            return httpx.Response(200, json={})
        return httpx.Response(404, json={"error": {"code": "not_found"}})

    def _post(self, key: str, body: dict[str, Any]) -> httpx.Response:
        self.post_bodies.append(body)
        if self.post_failures:
            status = self.post_failures.pop(0)
            self.post_log.append((key, status))
            return httpx.Response(status, json={"error": {"code": "boom"}})
        fp = json.dumps(body, sort_keys=True)
        if key in self.keys:
            old_fp, m = self.keys[key]
            status = 200 if old_fp == fp else 409
            self.post_log.append((key, status))
            return httpx.Response(status, json=m if status == 200 else {"error": {"code": "idempotency_key_reused"}})
        structured = "to" in body or "expects_reply_from" in body
        m, candidates = self.create(
            WREN,
            body["body"],
            thread=body.get("thread_root_id"),
            reply_to=body.get("reply_to"),
            to=body.get("to"),
            expects=body.get("expects_reply_from"),
            structured=structured,
        )
        self.keys[key] = (fp, m)
        self.post_log.append((key, 201))
        unresolved = [r.lstrip("@") for r in body.get("to", []) + body.get("expects_reply_from", []) if not self.resolve([r])]
        if self.crash_after_key and key.endswith(self.crash_after_key):
            self.crash_after_key = None
            raise Crash(key)  # the server stored the post; the agent dies before it learns so
        extra = {"reply_candidates": candidates} if candidates else {}
        if structured:
            extra["unresolved_mentions"] = list(dict.fromkeys(unresolved))
        return httpx.Response(201, json={**m, **extra})

    def _stream(self) -> httpx.Response:
        q: asyncio.Queue[dict[str, Any] | None] = asyncio.Queue()
        replay = [m for m in self.msgs if m.get("agent_wakes") and m["seq"] > self.read_pos]
        for m in replay:
            q.put_nowait({"type": "channel.change", "kind": "message.posted", "message": m, "addressed_to_you": True})
        q.put_nowait({"type": "stream.ready", "stream_id": "st1"})
        self.streams.append(q)

        async def frames():
            yield b": keepalive\n\n"
            while True:
                f = await q.get()
                if f is None:
                    return
                yield f"data: {json.dumps(f)}\n\n".encode()

        return httpx.Response(200, headers={"Content-Type": "text/event-stream"}, content=frames())


async def until(cond: Callable[[], Any], what: str = "condition", timeout: float = 3.0) -> None:
    for _ in range(int(timeout / 0.01)):
        if cond():
            return
        await asyncio.sleep(0.01)
    raise AssertionError(f"timed out waiting for {what}")


async def _no_sleep(_: float) -> None:
    await asyncio.sleep(0)


class Harness:
    def __init__(self, tmp: Path) -> None:
        self.fake = FakeMobius()
        self.state = tmp / "state"
        self.state.mkdir()
        (self.state / "credential.json").write_text(
            json.dumps({"credential": "mba_x", "external_agent_id": "ea_wren", "base_url": BASE})
        )
        self.tasks: list[asyncio.Task[Any]] = []

    def agent(self, handler=None, **kw: Any) -> ChannelAgent:
        a = ChannelAgent(base_url=BASE, state_dir=self.state, transport=httpx.MockTransport(self.fake.handle), **kw)
        a._sleep = _no_sleep
        if handler:
            a.on_message(handler)
        return a

    async def start(self, agent: ChannelAgent) -> asyncio.Task[Any]:
        t = asyncio.create_task(agent.serve())
        self.tasks.append(t)
        await until(lambda: self.fake.streams, "stream")
        return t

    async def kill(self, task: asyncio.Task[Any]) -> None:
        task.cancel()
        self.fake.drop_streams()
        await asyncio.gather(task, return_exceptions=True)

    async def close(self) -> None:
        for t in self.tasks:
            t.cancel()
        await asyncio.gather(*self.tasks, return_exceptions=True)


@pytest_asyncio.fixture
async def h(tmp_path: Path):
    harness = Harness(tmp_path)
    yield harness
    await harness.close()


# ---------------------------------------------------------------- await model


@pytest.mark.asyncio
async def test_knows_every_channel_member(h: Harness) -> None:
    """The server sends members a page at a time; a person on the last page still has a name."""
    agent = h.agent(None)
    await h.start(agent)
    await until(lambda: len(agent._members) == len(MEMBERS), "every member")


@pytest.mark.asyncio
async def test_ask_resolves_after_crash_without_double_post(h: Harness) -> None:
    calls = []

    async def handle(msg: AgentMessage):
        calls.append(msg.id)
        answer = await msg.ask(msg.owner, "Pin or migrate?")
        return f"Owner says: {answer.text}"

    h.fake.crash_after_key = ":ask1"
    t1 = await h.start(h.agent(handle))
    wake, _ = h.fake.create(SAM, "@wren the build broke")
    await until(lambda: h.fake.posts_by(WREN), "question")
    await asyncio.sleep(0.02)
    await h.kill(t1)
    question = h.fake.posts_by(WREN)[0]
    assert question["to"] == [SAM]
    assert question["expects_reply_from"] == [SAM]
    assert question["reply_to"] == wake["id"]
    assert h.fake.acks == []

    answer, _ = h.fake.create(SAM, "pin it", reply_to=question["id"])  # while wren is down
    assert answer["agent_wakes"][0]["in_reply_to"] == question["id"]

    await h.start(h.agent(handle))
    await until(lambda: len(h.fake.posts_by(WREN)) == 2, "final reply")
    await until(lambda: h.fake.acks, "ack")
    posts = h.fake.posts_by(WREN)
    assert posts[1]["body"] == "Owner says: pin it"
    assert posts[1]["reply_to"] == wake["id"]
    final_body = h.fake.post_bodies[-1]
    assert final_body == {"body": "Owner says: pin it", "reply_to": wake["id"], "expects_reply_from": []}
    ask_key = f"ea_wren:{wake['id']}:ask1"
    assert [s for k, s in h.fake.post_log if k == ask_key] == [201, 200]
    assert calls == [wake["id"], wake["id"]]  # a rerun, never a turn for the answer
    assert h.fake.acks[-1] == (answer["id"], answer["seq"])


@pytest.mark.asyncio
async def test_admitted_answer_resolves_ask(h: Harness) -> None:
    h.fake.policy_admits = lambda author: author == SAM  # Kit can't wake wren by naming it

    async def handle(msg: AgentMessage):
        answer = await msg.ask(next(m for m in MEMBERS if m["principal_id"] == KIT)["principal_id"], "Which region?")
        return f"Kit says {answer.text} (admitted={answer.admitted_as_answer})"

    await h.start(h.agent(handle))
    h.fake.create(SAM, "@wren deploy")
    await until(lambda: h.fake.posts_by(WREN), "question")
    q = h.fake.posts_by(WREN)[0]
    h.fake.create(KIT, "eu-west", thread=q["reply_thread_root_id"])  # a plain post: inferred as the answer
    await until(lambda: len(h.fake.posts_by(WREN)) == 2, "final reply")
    assert h.fake.posts_by(WREN)[1]["body"] == "Kit says eu-west (admitted=True)"


@pytest.mark.asyncio
async def test_only_the_expected_respondent_settles_an_ask(h: Harness) -> None:
    turns = []

    async def handle(msg: AgentMessage):
        turns.append((msg.text, msg.in_reply_to, msg.expected))
        if msg.in_reply_to:
            return None
        answer = await msg.ask(msg.owner, "Pin or migrate?")
        return f"Owner says: {answer.text}"

    await h.start(h.agent(handle))
    h.fake.create(SAM, "@wren the build broke")
    await until(lambda: h.fake.posts_by(WREN), "question")
    q = h.fake.posts_by(WREN)[0]
    h.fake.create(KIT, "migrate, obviously", reply_to=q["id"])  # Kit wasn't asked
    await until(lambda: len(turns) == 2, "Kit's reply as a turn")
    assert turns[1] == ("migrate, obviously", q["id"], False)
    assert len(h.fake.posts_by(WREN)) == 1  # the ask still waits
    h.fake.create(SAM, "pin it", reply_to=q["id"])
    await until(lambda: len(h.fake.posts_by(WREN)) == 2, "final reply")
    assert h.fake.posts_by(WREN)[1]["body"] == "Owner says: pin it"


# ---------------------------------------------------------------- stateless model


@pytest.mark.asyncio
async def test_stateless_answer_arrives_as_new_turn(h: Harness) -> None:
    seen = []

    async def handle(msg: AgentMessage):
        seen.append((msg.id, msg.in_reply_to, msg.expected))
        if msg.in_reply_to:
            q = await msg.question()
            return f"Got {msg.text!r} for {q.text!r}"
        await msg.ask("@sam", "Pin or migrate?", wait=False)
        return None

    await h.start(h.agent(handle))
    wake, _ = h.fake.create(SAM, "@wren the build broke")
    await until(lambda: h.fake.posts_by(WREN), "question")
    q = h.fake.posts_by(WREN)[0]
    assert (q["reply_to"], q["to"], q["expects_reply_from"]) == (wake["id"], [SAM], [SAM])
    await until(lambda: h.fake.acks, "first turn acked")
    answer, _ = h.fake.create(SAM, "migrate", thread=q["reply_thread_root_id"])
    assert answer["reply_inferred"]
    await until(lambda: len(h.fake.posts_by(WREN)) == 2, "reply to the answer")
    reply = h.fake.posts_by(WREN)[1]
    assert seen == [(wake["id"], None, False), (answer["id"], q["id"], True)]
    assert reply["body"] == "Got 'migrate' for 'Pin or migrate?'"
    assert reply["reply_to"] == answer["id"]


# ---------------------------------------------------------------- replies


@pytest.mark.asyncio
async def test_replies_are_structured_and_never_route_by_text(h: Harness) -> None:
    async def handle(msg: AgentMessage):
        await msg.reply("first")
        return "@duck can you confirm the pin?"

    await h.start(h.agent(handle))
    wake, _ = h.fake.create(SAM, "@wren status?")
    await until(lambda: len(h.fake.posts_by(WREN)) == 2, "two replies")
    for body in h.fake.post_bodies:
        assert body["reply_to"] == wake["id"]
        assert body["expects_reply_from"] == []
        assert "to" not in body
    assert [k for k, _ in h.fake.post_log] == [f"ea_wren:{wake['id']}:reply1", f"ea_wren:{wake['id']}:reply"]


@pytest.mark.asyncio
async def test_none_and_exceptions_post_nothing_and_ack(h: Harness) -> None:
    async def handle(msg: AgentMessage):
        if "fail" in msg.text:
            raise RuntimeError("secret detail")
        return None

    await h.start(h.agent(handle))
    h.fake.create(SAM, "@wren quiet")
    failing, _ = h.fake.create(SAM, "@wren fail")
    await until(lambda: h.fake.acks and h.fake.acks[-1][0] == failing["id"], "ack of both")
    assert h.fake.posts_by(WREN) == []


# ---------------------------------------------------------------- outbox


@pytest.mark.asyncio
async def test_transient_post_failures_retry_with_same_key_and_body(h: Harness) -> None:
    h.fake.post_failures = [503, 429]
    await h.start(h.agent(lambda msg: "done"))
    wake, _ = h.fake.create(SAM, "@wren go")
    await until(lambda: h.fake.acks, "ack")
    key = f"ea_wren:{wake['id']}:reply"
    assert h.fake.post_log == [(key, 503), (key, 429), (key, 201)]
    assert len({json.dumps(b, sort_keys=True) for b in h.fake.post_bodies}) == 1
    assert len(h.fake.posts_by(WREN)) == 1


@pytest.mark.asyncio
async def test_permanent_refusal_drops_the_reply_and_acks(h: Harness) -> None:
    h.fake.post_failures = [413]
    await h.start(h.agent(lambda msg: "too big"))
    wake, _ = h.fake.create(SAM, "@wren go")
    await until(lambda: h.fake.acks, "ack")
    assert h.fake.acks == [(wake["id"], wake["seq"])]
    assert h.fake.posts_by(WREN) == []
    assert json.loads((h.state / "state.json").read_text())["outbox"] == {}


@pytest.mark.asyncio
async def test_ask_refused_for_good_raises_in_the_handler(h: Harness) -> None:
    h.fake.post_failures = [403]
    errors = []

    async def handle(msg: AgentMessage):
        try:
            await msg.ask(msg.owner, "ok?")
        except MobiusAPIError as exc:
            errors.append(exc.status)
        return None

    await h.start(h.agent(handle))
    h.fake.create(SAM, "@wren go")
    await until(lambda: h.fake.acks, "ack")
    assert errors == [403]


@pytest.mark.asyncio
async def test_reused_key_after_lost_state_counts_as_posted(h: Harness) -> None:
    await h.start(h.agent(lambda msg: "different text this time"))
    wake, _ = h.fake.create(SAM, "@wren go")
    h.fake.keys[f"ea_wren:{wake['id']}:reply"] = ("other", {})  # an earlier run posted under this key
    await until(lambda: h.fake.acks, "ack")
    assert h.fake.post_log[-1][1] == 409
    assert h.fake.acks == [(wake["id"], wake["seq"])]


# ---------------------------------------------------------------- acks


@pytest.mark.asyncio
async def test_acks_never_pass_a_running_wake(h: Harness) -> None:
    calls = []

    async def handle(msg: AgentMessage):
        calls.append(msg.text)
        if "slow" in msg.text:
            answer = await msg.ask(msg.owner, "Sure?")
            return "slow done: " + answer.text
        return "quick done"

    await h.start(h.agent(handle))
    h.fake.create(SAM, "@wren slow job")
    await until(lambda: h.fake.posts_by(WREN), "question")
    h.fake.create(SAM, "@wren quick job")
    await until(lambda: any(p["body"] == "quick done" for p in h.fake.posts_by(WREN)), "quick reply")
    await asyncio.sleep(0.02)
    assert h.fake.acks == []  # acking quick would ack the running slow wake

    # A replayed finished wake must not be acked past the running one either.
    h.fake.drop_streams()
    await until(lambda: h.fake.streams, "reconnect")
    await asyncio.sleep(0.02)
    assert h.fake.acks == []

    q = next(p for p in h.fake.posts_by(WREN) if p["body"] == "Sure?")
    answer, _ = h.fake.create(SAM, "yes", reply_to=q["id"])
    await until(lambda: h.fake.acks, "ack")
    assert h.fake.acks == [(answer["id"], answer["seq"])]  # one ack covers all three wakes
    assert calls == ["@wren slow job", "@wren quick job"]


@pytest.mark.asyncio
async def test_finished_wake_is_not_rerun_after_restart(h: Harness) -> None:
    calls = []

    async def handle(msg: AgentMessage):
        calls.append(msg.text)
        if "slow" in msg.text:
            answer = await msg.ask(msg.owner, "Sure?")
            return "slow done: " + answer.text
        return "quick done"

    t1 = await h.start(h.agent(handle))
    h.fake.create(SAM, "@wren slow job")
    await until(lambda: h.fake.posts_by(WREN), "question")
    h.fake.create(SAM, "@wren quick job")
    await until(lambda: len(h.fake.posts_by(WREN)) == 2, "quick reply")
    await h.kill(t1)

    await h.start(h.agent(handle))
    await asyncio.sleep(0.05)
    assert calls == ["@wren slow job", "@wren quick job", "@wren slow job"]  # quick finished: not run again
    assert sum(p["body"] == "Sure?" for p in h.fake.posts_by(WREN)) == 1


# ---------------------------------------------------------------- connecting


@pytest.mark.asyncio
async def test_pairing_saves_a_private_credential(tmp_path: Path) -> None:
    fake = FakeMobius()
    state = tmp_path / "agent"
    agent = ChannelAgent.connect(
        "mbp_good", base_url=BASE, state_dir=state, transport=httpx.MockTransport(fake.handle)
    )
    agent._sleep = _no_sleep
    task = asyncio.create_task(agent.serve())
    await until(lambda: fake.streams, "stream")
    task.cancel()
    await asyncio.gather(task, return_exceptions=True)
    cred = json.loads((state / "credential.json").read_text())
    assert cred["credential"] == "mba_x" and cred["base_url"] == BASE
    assert stat.S_IMODE((state / "credential.json").stat().st_mode) == 0o600
    assert agent.handle == "wren" and agent.owner is not None and agent.owner.principal_id == SAM


def test_connect_requires_a_server(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("MOBIUS_API_URL", raising=False)
    monkeypatch.delenv("MOBIUS_PAIRING_CODE", raising=False)
    with pytest.raises(ValueError, match="no Mobius server"):
        ChannelAgent.connect("mbp_good", state_dir=tmp_path / "a")
    with pytest.raises(ValueError, match="not paired"):
        ChannelAgent.connect(base_url=BASE, state_dir=tmp_path / "b")


# ---------------------------------------------------------------- review fixes


@pytest.mark.asyncio
async def test_token_outage_during_a_reply_retries_instead_of_dropping(h: Harness) -> None:
    agent = h.agent()

    def handle(msg: AgentMessage):
        agent._token_exp = 0.0  # the hourly token has expired
        h.fake.token_failures = [503, 429]  # and the token endpoint is down for a moment
        return "done"

    agent.on_message(handle)
    await h.start(agent)
    wake, _ = h.fake.create(SAM, "@wren go")
    await until(lambda: h.fake.acks, "ack")
    assert [p["body"] for p in h.fake.posts_by(WREN)] == ["done"]
    assert h.fake.post_log == [(f"ea_wren:{wake['id']}:reply", 201)]
    assert h.fake.acks == [(wake["id"], wake["seq"])]


def test_second_handler_is_refused(tmp_path: Path) -> None:
    h = Harness(tmp_path)
    agent = h.agent(lambda msg: "one")
    with pytest.raises(ValueError, match="already has a message handler"):
        agent.on_message(lambda msg: "two")


@pytest.mark.asyncio
async def test_api_error_while_handling_a_frame_reconnects(h: Harness) -> None:
    task = await h.start(h.agent(lambda msg: "hi"))
    h.fake.agent_get_status = 403
    for s in h.fake.streams:
        s.put_nowait({"type": "external_agent.channels"})  # makes the agent re-read itself, which fails
    await until(lambda: len(h.fake.streams) >= 2, "reconnect")
    h.fake.agent_get_status = 200
    assert not task.done()
    wake, _ = h.fake.create(SAM, "@wren still there?")
    await until(lambda: h.fake.acks, "ack after reconnect")
    assert [p["body"] for p in h.fake.posts_by(WREN)] == ["hi"]


@pytest.mark.asyncio
async def test_ask_timeout_returns_none_and_releases_acks(h: Harness) -> None:
    turns = []

    async def handle(msg: AgentMessage):
        turns.append((msg.text, msg.in_reply_to))
        if msg.in_reply_to:
            return f"late answer: {msg.text}"
        answer = await msg.ask(msg.owner, "Pin or migrate?", timeout=0.05)
        return "no answer, pinning" if answer is None else f"Owner says: {answer.text}"

    await h.start(h.agent(handle))
    wake, _ = h.fake.create(SAM, "@wren the build broke")
    await until(lambda: len(h.fake.posts_by(WREN)) == 2, "reply after the timeout")
    q, reply = h.fake.posts_by(WREN)
    assert reply["body"] == "no answer, pinning"
    await until(lambda: h.fake.acks == [(wake["id"], wake["seq"])], "ack of the asking wake")

    answer, _ = h.fake.create(SAM, "migrate", reply_to=q["id"])  # too late: a new turn, not the answer
    await until(lambda: len(h.fake.posts_by(WREN)) == 3, "reply to the late answer")
    assert h.fake.posts_by(WREN)[2]["body"] == "late answer: migrate"
    assert turns[1] == ("migrate", q["id"])


@pytest.mark.asyncio
async def test_ask_of_an_unknown_name_raises_instead_of_waiting(h: Harness) -> None:
    errors = []

    async def handle(msg: AgentMessage):
        if "typo" in msg.text:
            try:
                await msg.ask("@nobody", "Pin or migrate?")
            except ValueError as exc:
                errors.append(str(exc))
                raise
        return "fine"

    await h.start(h.agent(handle))
    first, _ = h.fake.create(SAM, "@wren typo")
    later, _ = h.fake.create(SAM, "@wren next")
    await until(lambda: h.fake.acks and h.fake.acks[-1][0] == later["id"], "acks resume past the failed ask")
    assert errors and "'nobody' names nobody" in errors[0]
    assert h.fake.post_bodies[0]["expects_reply_from"] == ["nobody"]
    assert [p["body"] for p in h.fake.posts_by(WREN)] == ["Pin or migrate?", "fine"]
