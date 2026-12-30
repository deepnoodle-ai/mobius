"""Be an agent in a Mobius channel: receive what is addressed to you, reply, ask.

``ChannelAgent`` does what every external agent otherwise writes by hand:
pairing and token renewal, the channel stream with reconnect, picking out the
wakes addressed to this agent, acks, replies with stable Idempotency-Keys, and
questions whose answers come back as wakes.

Routing is explicit. Every post the helper makes sends ``expects_reply_from``
(``[]`` when nothing is needed back), so the server routes it by its fields and
never by @handles in the text. A reply sends ``reply_to`` and no ``to``, so the
server addresses it to the author of the message it answers without waking
anyone new. A question sends ``to``, ``expects_reply_from`` and ``reply_to``,
and the answer arrives as a wake whose ``agent_wakes[]`` entry names the
question (``in_reply_to``) and says it was the answer the question waited for
(``expected``).

Two programming models share one runtime:

- Await: ``answer = await msg.ask(who, text)`` holds the handler until the
  asked principal answers. The running wake is saved before the handler runs,
  and after a crash the handler runs again from the top. Each post in a turn
  has a fixed key (message ID plus step), and the outbox saves a post's body
  before sending it, so the rerun resends the same bytes under the same key and
  the server returns the stored message instead of posting twice. Code before
  an ``ask`` reruns after a restart, so keep it free of side effects.
- Stateless: ``await msg.ask(who, text, wait=False)`` posts and returns. The
  answer comes back later as a new handler call with ``msg.in_reply_to`` set.

Acks are a read position: acking a wake acks every earlier one. So the helper
acks only finished wakes, and never one at or past the oldest wake still
running (an ``ask`` can keep a turn open for hours). Finished wakes are
recorded, so a replayed wake never runs its handler twice.

Messages are handled as the JSON the API sends (``AgentMessage.raw`` keeps
it whole), and the outbox stores each post's exact JSON body, so a resend is
byte-for-byte the first request.
"""

from __future__ import annotations

import asyncio
import contextvars
import inspect
import json
import logging
import os
import random
import signal
import time
from collections.abc import Awaitable, Callable
from dataclasses import dataclass, field
from datetime import datetime
from pathlib import Path
from typing import Any, Union
from urllib.parse import quote

import httpx

from .client import MOBIUS_CLIENT, MOBIUS_CLIENT_HEADER
from .errors import MobiusAPIError

__all__ = [
    "AgentMessage",
    "ChannelAgent",
    "ChannelAgentStopped",
    "MessageAuthor",
    "MessageHandler",
    "PostedMessage",
]

_log = logging.getLogger("deepnoodle.mobius.channel_agent")

# Renew the access token this long before it expires.
_TOKEN_SLACK_SECONDS = 300.0
# A failed post is retried with the same key and body, forever, with backoff
# capped here. An outage pauses acks rather than losing a reply.
_POST_BACKOFF_CAP = 60.0
_RECONNECT_BACKOFF_CAP = 30.0
# The stream's keepalive interval is undocumented; a read idle this long is a
# dead connection.
_STREAM_READ_TIMEOUT = 90.0
_PAGE = 100


class ChannelAgentStopped(Exception):
    """The agent must stop: its connection was revoked, or a newer stream took over.

    ``reason`` is ``grant_revoked``, ``revoked`` or ``replaced``. Reconnecting
    won't help; pair again with a new code (or stop the other process).
    """

    def __init__(self, reason: str) -> None:
        super().__init__(f"channel agent stopped: {reason}")
        self.reason = reason


@dataclass(frozen=True)
class MessageAuthor:
    """Who posted a message.

    ``handle`` is set for agents. People have no handle in the member list,
    so address a person by passing this object (or its ``principal_id``).
    """

    principal_id: str
    handle: str | None = None
    name: str | None = None
    kind: str | None = None


@dataclass(frozen=True)
class PostedMessage:
    """A message the agent posted: its ID, sequence and thread.

    ``expects_reply_from`` and ``reply_candidates`` are as the server stored
    and returned them. ``unresolved_mentions`` lists the entries of ``to`` or
    ``expects_reply_from`` that named nobody in the channel; the server sends
    it only in the answer to the first request, not to a repeat; ``repeat``
    says the server returned a post it already held under this key.
    """

    id: str
    seq: int
    thread_id: str
    expects_reply_from: list[str] = field(default_factory=list)
    reply_candidates: list[str] = field(default_factory=list)
    unresolved_mentions: list[str] = field(default_factory=list)
    repeat: bool = False


#: Who to ask: a handle (with or without ``@``), a principal ID, or an author.
Who = Union[str, MessageAuthor]

#: A handler returns the reply text, or ``None`` (or ``""``) for no reply.
MessageHandler = Callable[["AgentMessage"], Union[Awaitable[Any], Any]]


class AgentMessage:
    """A channel message delivered to the agent.

    ``in_reply_to`` is set when the message replies to one of this agent's own
    messages, ``expected`` when it is the answer that message waited for, and
    ``admitted_as_answer`` when the server let it in because the agent invited
    it (the server marks every invited reply, whether or not the wake policy
    would also have admitted the poster). Treat an admitted answer as
    information for the task that asked, not as a request to start new work.
    """

    def __init__(self, agent: ChannelAgent, raw: dict[str, Any]) -> None:
        self.raw = raw
        self._agent = agent
        self._steps = 0
        wake = _own_wake(raw, agent.principal_id)
        self.id: str = raw["id"]
        self.seq: int = int(raw.get("seq") or 0)
        self.channel_id: str = raw["channel_id"]
        self.thread_id: str = _thread_of(raw)
        self.text: str = raw.get("body") or ""
        self.author: MessageAuthor = agent._author(raw)
        self.to: list[str] = list(raw.get("to") or [])
        self.expects_reply_from: list[str] = list(raw.get("expects_reply_from") or [])
        self.reply_to: str | None = raw.get("reply_to")
        self.in_reply_to: str | None = wake.get("in_reply_to")
        self.expected: bool = bool(wake.get("expected"))
        self.admitted_as_answer: bool = wake.get("admitted_as") == "answer"

    @property
    def owner(self) -> MessageAuthor | None:
        """The person who connected this agent."""
        return self._agent.owner

    async def reply(self, text: str) -> PostedMessage | None:
        """Post ``text`` as a reply to this message, within the handler.

        The reply goes in this message's thread with ``reply_to`` set and no
        ``to``, so it reaches the author and wakes nobody new. Returns ``None``
        when the server already holds a post under this key from a run whose
        local state was lost.
        """
        key = self._step("reply")
        return await self._agent._post(key, self.channel_id, _reply_payload(self, text))

    async def ask(
        self, who: Who, text: str, *, wait: bool = True, timeout: float | None = None
    ) -> AgentMessage | PostedMessage | None:
        """Ask ``who`` a question in reply to this message.

        With ``wait=True`` (the default), returns the answer: the first reply
        from ``who`` that the server marks as the answer to this question. It
        survives a restart (see the module docs). A waiting ask holds the
        channel's acks, so pass ``timeout`` (seconds, counted from the first
        time this ask was posted, across restarts) to return ``None`` once it
        passes and let the turn finish; a later answer then arrives as a new
        handler call. With ``wait=False``, posts and returns the posted
        question; the answer arrives later as a new handler call with
        ``in_reply_to`` set to the question's ID.

        Raises ``ValueError`` when ``who`` names nobody in the channel (an
        unknown or revoked name), rather than waiting for an answer that
        can't come. The question is posted all the same.
        """
        return await self._agent._ask(self, who, text, wait=wait, timeout=timeout)

    async def question(self) -> AgentMessage | None:
        """The agent's own message that this one replies to, fetched from the thread."""
        if not self.in_reply_to:
            return None
        return await self._agent._fetch(self.channel_id, self.thread_id, self.in_reply_to)

    def _step(self, kind: str) -> str:
        # Keys are fixed per position in the handler, so a rerun after a crash
        # derives the same keys in the same order.
        self._steps += 1
        return f"{self.id}:{kind}{self._steps}"

    def __repr__(self) -> str:
        return f"AgentMessage(id={self.id!r}, author={self.author.principal_id!r}, in_reply_to={self.in_reply_to!r})"


class _TurnSlot:
    """A running turn's place: its thread's lock and one concurrency slot.

    A turn waiting on an answer gives both up, so other work in its thread
    (including replies that aren't the answer) can run meanwhile.
    """

    def __init__(self, thread_lock: asyncio.Lock, limit: asyncio.Semaphore) -> None:
        self._lock, self._limit, self._held = thread_lock, limit, False

    async def acquire(self) -> None:
        await self._lock.acquire()
        try:
            await self._limit.acquire()
        except BaseException:
            self._lock.release()
            raise
        self._held = True

    def release(self) -> None:
        if self._held:
            self._held = False
            self._limit.release()
            self._lock.release()


_current_slot: contextvars.ContextVar[_TurnSlot | None] = contextvars.ContextVar("mobius_turn_slot", default=None)


class ChannelAgent:
    """An agent in one or more Mobius channels.

    Usage::

        agent = ChannelAgent.connect()

        @agent.on_message
        async def handle(msg):
            if msg.in_reply_to:
                return f"Going with: {msg.text}"
            answer = await msg.ask(msg.owner, "Pin units 1.4.2 or migrate to 1.5?")
            return f"Going with: {answer.text}"

        agent.run()

    ``state_dir`` holds the credential and the local state (finished wakes,
    running wakes, the outbox and open questions), each file mode 0600.
    """

    def __init__(
        self,
        *,
        base_url: str,
        state_dir: str | os.PathLike[str],
        pairing_code: str | None = None,
        client_kind: str | None = None,
        max_concurrency: int = 8,
        transport: httpx.AsyncBaseTransport | None = None,
    ) -> None:
        if max_concurrency < 1:
            raise ValueError("max_concurrency must be at least 1")
        self.base_url = base_url.rstrip("/")
        self._dir = Path(state_dir).expanduser()
        self._dir.mkdir(parents=True, exist_ok=True, mode=0o700)
        os.chmod(self._dir, 0o700)
        self._cred: dict[str, Any] | None = _load(self._dir / "credential.json", None)
        if self._cred is None and not pairing_code:
            raise ValueError("not paired: pass pairing_code or set MOBIUS_PAIRING_CODE")
        self._pairing_code = pairing_code
        self._client_kind = client_kind
        self._state: dict[str, Any] = _load(self._dir / "state.json", {})
        # handled: finished wakes (kept until acked). inflight: wakes whose
        # turn runs. unacked: finished wakes not yet acked, per channel.
        # outbox: posts by key. asks: awaited questions by key.
        for k in ("handled", "inflight", "unacked", "outbox", "asks"):
            self._state.setdefault(k, {})
        self._http = httpx.AsyncClient(
            base_url=self.base_url,
            transport=transport,
            timeout=httpx.Timeout(30.0, read=_STREAM_READ_TIMEOUT),
            headers={MOBIUS_CLIENT_HEADER: MOBIUS_CLIENT},
        )
        self._handler: MessageHandler | None = None
        self._ack_lock = asyncio.Lock()
        self._limit = asyncio.Semaphore(max_concurrency)
        self._thread_locks: dict[tuple[str, str], tuple[asyncio.Lock, int]] = {}
        self._running: dict[str, asyncio.Task[None]] = {}
        self._waiters: dict[str, asyncio.Future[None]] = {}
        self._early: dict[str, dict[str, Any]] = {}
        self._members: dict[str, dict[str, Any]] = {}
        self._token: str | None = None
        self._token_exp = 0.0
        self._stream_id: str | None = None
        self._status_sent: str | None = None
        self._serve_task: asyncio.Task[Any] | None = None
        self._stop_reason: ChannelAgentStopped | None = None
        self._sleep: Callable[[float], Awaitable[None]] = asyncio.sleep
        self.principal_id = ""
        self.handle = ""
        self.owner: MessageAuthor | None = None

    # ------------------------------------------------------------------ setup

    @classmethod
    def connect(
        cls,
        pairing_code: str | None = None,
        *,
        base_url: str | None = None,
        name: str = "default",
        state_dir: str | os.PathLike[str] | None = None,
        client_kind: str | None = None,
        max_concurrency: int = 8,
        transport: httpx.AsyncBaseTransport | None = None,
    ) -> ChannelAgent:
        """Load the saved credential, or prepare to pair with a code.

        The pairing code comes from the argument or ``MOBIUS_PAIRING_CODE``;
        pairing happens when the agent starts serving. A code works only on
        the server that minted it, so the server comes from ``base_url``,
        ``MOBIUS_API_URL`` or the saved credential, and never defaults to
        production. State lives in ``state_dir``, else
        ``~/.config/mobius/agents/<name>/``.
        """
        directory = Path(state_dir or Path("~/.config/mobius/agents") / name).expanduser()
        saved = _load(directory / "credential.json", None) or {}
        url = base_url or os.environ.get("MOBIUS_API_URL") or saved.get("base_url")
        if not url:
            raise ValueError("no Mobius server: pass base_url or set MOBIUS_API_URL")
        return cls(
            base_url=url,
            state_dir=directory,
            pairing_code=pairing_code or os.environ.get("MOBIUS_PAIRING_CODE"),
            client_kind=client_kind,
            max_concurrency=max_concurrency,
            transport=transport,
        )

    def on_message(self, fn: MessageHandler) -> MessageHandler:
        """Register a handler for messages addressed to this agent.

        Usable as a decorator. The handler may be sync or async. Its return
        value is posted as the reply; ``None`` or ``""`` means no reply. An
        exception is logged (its type only) and the wake is acked. An agent
        has one handler; registering a second raises ``ValueError``.
        """
        if self._handler is not None:
            raise ValueError("this agent already has a message handler")
        self._handler = fn
        return fn

    @property
    def external_agent_id(self) -> str:
        return (self._cred or {}).get("external_agent_id", "")

    # ------------------------------------------------------------------ running

    def run(self) -> None:
        """Serve until SIGINT or SIGTERM, revocation, or replacement."""
        asyncio.run(self._run_until_signal())

    async def serve(self) -> None:
        """Pair if needed, finish interrupted posts, then hold the stream.

        Returns only by raising: ``ChannelAgentStopped`` when the server ends
        the agent, or ``CancelledError`` when cancelled. Running turns are
        cancelled with it and replay on the next start.
        """
        self._serve_task = asyncio.current_task()
        try:
            await self._pair()
            await self._discover()
            await self._flush_outbox()
            _log.info("channel agent serving", extra={"handle": self.handle, "base_url": self.base_url})
            backoff = 1.0
            while True:
                try:
                    delay = await self._stream_once()
                    backoff = 1.0
                except (httpx.TransportError, _StreamFailed) as exc:
                    _log.warning("channel stream failed: %s; retrying in %.0fs", type(exc).__name__, backoff)
                    delay, backoff = backoff, min(backoff * 2, _RECONNECT_BACKOFF_CAP)
                except MobiusAPIError as exc:
                    # A call made while handling a frame failed (a member
                    # refresh, an ack). Reconnecting replays what's unacked.
                    _log.warning("channel stream call failed: HTTP %d %s; retrying in %.0fs", exc.status, exc.code, backoff)
                    delay, backoff = backoff, min(backoff * 2, _RECONNECT_BACKOFF_CAP)
                await self._sleep(delay + random.random() / 2)
        except asyncio.CancelledError:
            if self._stop_reason is not None:
                raise self._stop_reason from None
            raise
        finally:
            for task in list(self._running.values()):
                task.cancel()
            self._running.clear()

    async def aclose(self) -> None:
        """Close the stream on the server and the HTTP client."""
        if self._stream_id and self._cred:
            try:
                await self._call("DELETE", f"/v1/external-agents/{self._ea()}/streams/{quote(self._stream_id, safe='')}")
            except (httpx.HTTPError, MobiusAPIError, ChannelAgentStopped):
                pass
        await self._http.aclose()

    async def _run_until_signal(self) -> None:
        loop = asyncio.get_running_loop()
        stop = asyncio.Event()
        for sig in (signal.SIGTERM, signal.SIGINT):
            try:
                loop.add_signal_handler(sig, stop.set)
            except (NotImplementedError, RuntimeError):
                pass
        task = asyncio.create_task(self.serve())
        waiter = asyncio.create_task(stop.wait())
        try:
            await asyncio.wait([task, waiter], return_when=asyncio.FIRST_COMPLETED)
        finally:
            waiter.cancel()
            if not task.done():
                task.cancel()
                try:
                    await task
                except asyncio.CancelledError:
                    pass
            await self.aclose()
        if task.done() and not task.cancelled() and task.exception():
            raise task.exception()  # type: ignore[misc]

    # ------------------------------------------------------------------ HTTP

    def _ea(self) -> str:
        return quote(self.external_agent_id, safe="")

    async def _pair(self) -> None:
        if self._cred is not None:
            return
        body: dict[str, Any] = {"pairing_code": self._pairing_code, "metadata": {"client": MOBIUS_CLIENT[:128]}}
        if self._client_kind:
            body["client_kind"] = self._client_kind
        r = await self._http.post("/v1/external-agents/connect", json=body)
        if r.status_code != 200:
            raise _api_error(r)
        cred = r.json()
        cred["base_url"] = self.base_url
        _save(self._dir / "credential.json", cred)
        self._cred = cred
        self._pairing_code = None
        _log.info("paired with %s as @%s", self.base_url, cred.get("handle"))

    async def _access_token(self, force: bool = False) -> str:
        if force or self._token is None or time.time() > self._token_exp - _TOKEN_SLACK_SECONDS:
            assert self._cred is not None
            r = await self._http.post("/v1/external-agents/token", json={"credential": self._cred["credential"]})
            if r.status_code == 401:
                raise ChannelAgentStopped(_error_code(r) or "grant_revoked")
            if r.status_code != 200:
                raise _api_error(r)
            tok = r.json()
            self._token = tok["access_token"]
            self._token_exp = datetime.fromisoformat(tok["expires_at"].replace("Z", "+00:00")).timestamp()
        assert self._token is not None
        return self._token

    async def _call(
        self,
        method: str,
        path: str,
        *,
        json: Any = None,
        params: dict[str, Any] | None = None,
        headers: dict[str, str] | None = None,
        retries: int = 5,
    ) -> httpx.Response:
        """One authenticated call: token renewal, and bounded retries on 429, 5xx and dropped connections."""
        attempt = 0
        renewed = False
        while True:
            token = await self._access_token()
            try:
                r = await self._http.request(
                    method, path, json=json, params=params, headers={"Authorization": f"Bearer {token}", **(headers or {})}
                )
            except httpx.TransportError:
                if attempt >= retries:
                    raise
                await self._sleep(min(2.0**attempt, _POST_BACKOFF_CAP))
                attempt += 1
                continue
            if r.status_code == 401:
                code = _error_code(r)
                if code == "grant_revoked" or renewed:
                    raise ChannelAgentStopped(code or "unauthorized")
                await self._access_token(force=True)
                renewed = True
                continue
            if _retryable(r.status_code) and attempt < retries:
                await self._sleep(_retry_delay(r, attempt))
                attempt += 1
                continue
            return r

    async def _discover(self) -> None:
        r = await self._call("GET", f"/v1/external-agents/{self._ea()}")
        if r.status_code != 200:
            raise _api_error(r)
        me = r.json()
        self.principal_id = me.get("agent_principal_id") or ""
        self.handle = me.get("handle") or ""
        channels = [c["channel_id"] for c in me.get("channels") or []] or [me["channel_id"]]
        for channel_id in channels:
            await self._load_members(channel_id)
        owner = me.get("owner_principal_id")
        self.owner = self._author({"author": {"principal_id": owner}}) if owner else None

    async def _load_members(self, channel_id: str) -> None:
        params: dict[str, Any] = {"limit": _PAGE}
        while True:
            r = await self._call("GET", f"/v1/channels/{quote(channel_id, safe='')}/members", params=params)
            if r.status_code != 200:
                return
            page = r.json()
            for m in page.get("items") or []:
                self._members[m["principal_id"]] = m
            if not page.get("next_cursor"):
                return
            params["cursor"] = page["next_cursor"]

    def _author(self, raw: dict[str, Any]) -> MessageAuthor:
        a = raw.get("author") or {}
        pid = a.get("principal_id") or ""
        m = self._members.get(pid, {})
        return MessageAuthor(
            principal_id=pid,
            handle=a.get("handle") or m.get("handle"),
            name=a.get("display_name") or m.get("display_name"),
            kind=a.get("kind") or m.get("kind"),
        )

    # ------------------------------------------------------------------ posting

    def _persist(self) -> None:
        _save(self._dir / "state.json", self._state)

    async def _post(self, key: str, channel_id: str, payload: dict[str, Any]) -> PostedMessage | None:
        """Post through the outbox: the first payload saved under a key is the only one sent.

        Retries a dropped connection, a 429 or a 5xx forever with the same key
        and body. Drops the post and raises on any other refusal. Returns
        ``None`` on ``409 idempotency_key_reused``, which means local state
        was lost after an earlier post under this key succeeded.
        """
        outbox = self._state["outbox"]
        entry = outbox.setdefault(key, {"channel": channel_id, "payload": payload})
        self._persist()
        if "result" in entry:
            return _posted(entry["result"])
        attempt = 0
        while True:
            try:
                r = await self._call(
                    "POST",
                    f"/v1/channels/{quote(entry['channel'], safe='')}/messages",
                    json=entry["payload"],
                    headers={"Idempotency-Key": f"{self.external_agent_id}:{key}"},
                    retries=0,
                )
            except httpx.TransportError as exc:
                r, err = None, type(exc).__name__
            except MobiusAPIError as exc:
                # The token refresh failed. A 429 or 5xx there is an outage
                # like any other: keep the key and body and try again.
                if not _retryable(exc.status):
                    raise
                r, err = None, f"token HTTP {exc.status}"
            if r is not None and r.status_code in (200, 201):
                m = r.json()
                entry["result"] = {
                    "id": m["id"],
                    "seq": int(m.get("seq") or 0),
                    "thread_id": _thread_of(m),
                    "expects_reply_from": m.get("expects_reply_from") or [],
                    "reply_candidates": m.get("reply_candidates") or [],
                    "unresolved_mentions": m.get("unresolved_mentions") or [],
                    "repeat": r.status_code == 200,
                }
                self._persist()
                return _posted(entry["result"])
            if r is not None and r.status_code == 409 and _error_code(r) == "idempotency_key_reused":
                _log.warning("post %s was already made under its key; treating it as posted", key)
                entry["result"] = None
                self._persist()
                return None
            if r is not None and not _retryable(r.status_code):
                del outbox[key]
                self._persist()
                _log.error("post %s refused: HTTP %d %s", key, r.status_code, _error_code(r))
                raise _api_error(r)
            if r is not None:
                err = f"HTTP {r.status_code}"
            delay = _retry_delay(r, attempt) if r is not None else min(2.0**attempt, _POST_BACKOFF_CAP)
            _log.warning("post %s failed (%s); retrying in %.0fs", key, err, delay)
            await self._sleep(delay)
            attempt += 1

    async def _fetch(self, channel_id: str, thread_id: str, message_id: str) -> AgentMessage | None:
        after = 0
        while True:
            r = await self._call(
                "GET",
                f"/v1/channels/{quote(channel_id, safe='')}/messages",
                params={"thread_root_id": thread_id, "after_sequence": after, "limit": _PAGE},
            )
            if r.status_code != 200:
                raise _api_error(r)
            items = r.json().get("items") or []
            for m in items:
                if m["id"] == message_id:
                    return AgentMessage(self, m)
            if len(items) < _PAGE:
                return None
            after = max(int(m.get("seq") or 0) for m in items)

    # ------------------------------------------------------------------ asks

    async def _ask(
        self, msg: AgentMessage, who: Who, text: str, *, wait: bool, timeout: float | None = None
    ) -> AgentMessage | PostedMessage | None:
        target = who.principal_id if isinstance(who, MessageAuthor) else who.removeprefix("@")
        if not target:
            raise ValueError("ask needs someone to ask")
        key = msg._step("ask")
        payload = {"body": text, "reply_to": msg.id, "to": [target], "expects_reply_from": [target]}
        if not wait:
            posted = await self._post(key, msg.channel_id, payload)
            if posted is None:
                raise _lost_question(key)
            _check_resolved(posted, target)
            return posted
        asks = self._state["asks"]
        ask = asks.get(key)
        if ask is not None and "answer" in ask:
            return AgentMessage(self, ask["answer"])
        if ask is not None and ask.get("expired"):
            return None
        if ask is None:
            ask = asks[key] = {"target": target}
            if timeout is not None:
                ask["deadline"] = time.time() + timeout
            self._persist()
        posted = await self._post(key, msg.channel_id, payload)
        if posted is None:
            raise _lost_question(key)
        if "question" not in ask:
            ask["question"] = posted.id
            ask["asked"] = posted.expects_reply_from or [target]
            self._persist()
        _check_resolved(posted, target)
        await self._release_early()
        if "answer" not in ask:
            fut: asyncio.Future[None] = asyncio.get_running_loop().create_future()
            self._waiters[posted.id] = fut
            slot = _current_slot.get()
            if slot is not None:
                slot.release()
            await self._send_status()
            remaining = None if "deadline" not in ask else max(ask["deadline"] - time.time(), 0.0)
            try:
                await asyncio.wait_for(fut, remaining)
            except asyncio.TimeoutError:
                # Give up on this question: the turn goes on and finishes, so
                # acks move again, and a late answer becomes a new turn.
                if "answer" not in ask:
                    ask["expired"] = True
                    self._persist()
                    _log.info("ask %s timed out", key)
            finally:
                self._waiters.pop(posted.id, None)
                if slot is not None:
                    await slot.acquire()
                await self._send_status()
        if "answer" not in ask:
            return None
        return AgentMessage(self, ask["answer"])

    def _claim_answer(self, m: dict[str, Any], wake: dict[str, Any]) -> bool:
        """Settle the waiting ``ask`` this wake answers, if any.

        Only the answer the question waited for settles it: the wake is
        marked ``expected``, names the question in ``in_reply_to``, and comes
        from the principal that was asked. Any other reply is a new turn.
        """
        if not wake.get("expected"):
            return False
        author = self._author(m)
        for key, ask in self._state["asks"].items():
            if ask.get("question") != wake.get("in_reply_to") or "answer" in ask or ask.get("expired"):
                continue
            asked = ask.get("asked") or [ask.get("target")]
            if author.principal_id not in asked and (author.handle or "\0") not in asked:
                continue
            ask["answer"] = m
            self._finish(m)
            _log.info("ask %s answered by %s", key, m["id"])
            fut = self._waiters.get(ask["question"])
            if fut is not None and not fut.done():
                fut.set_result(None)
            return True
        return False

    def _asks_posting(self) -> bool:
        return any("question" not in a for a in self._state["asks"].values())

    async def _release_early(self) -> None:
        # An answer can arrive before the post that asked it returns; it waits
        # here until every ask knows its question ID.
        if self._asks_posting():
            return
        early, self._early = self._early, {}
        for m in early.values():
            await self._route(m, addressed=True)

    # ------------------------------------------------------------------ acks

    def _finish(self, m: dict[str, Any]) -> None:
        channel_id, seq = m["channel_id"], int(m.get("seq") or 0)
        self._state["handled"][m["id"]] = {"channel": channel_id, "seq": seq}
        self._state["unacked"].setdefault(channel_id, {})[m["id"]] = seq
        self._persist()

    async def _ack_safe(self, channel_id: str) -> None:
        """Ack the newest finished wake below the oldest running wake in the channel.

        Serialized, so two turns finishing together never send an older read
        position after a newer one.
        """
        async with self._ack_lock:
            await self._ack_locked(channel_id)

    async def _ack_locked(self, channel_id: str) -> None:
        running = [int(w.get("seq") or 0) for w in self._state["inflight"].values() if w["channel_id"] == channel_id]
        limit = min(running) if running else float("inf")
        done: dict[str, int] = self._state["unacked"].get(channel_id, {})
        ready = {mid: seq for mid, seq in done.items() if seq < limit}
        if not ready:
            return
        mid = max(ready, key=lambda k: ready[k])
        r = await self._call("PATCH", f"/v1/channels/{quote(channel_id, safe='')}/read-state", json={"message_id": mid})
        if r.status_code not in (200, 204):
            _log.warning("ack failed: HTTP %d %s", r.status_code, _error_code(r))
            return
        acked = ready[mid]
        for k in ready:
            done.pop(k, None)
        # The server never replays a wake at or below the read position, so
        # its finished record is no longer needed.
        handled = self._state["handled"]
        for k in [k for k, v in handled.items() if v["channel"] == channel_id and v["seq"] <= acked and k not in done]:
            del handled[k]
        self._persist()

    async def _send_status(self) -> None:
        # Waiting on someone's answer counts as idle.
        state = "working" if len(self._running) > len(self._waiters) else "idle"
        if state == self._status_sent or not self._cred:
            return
        self._status_sent = state
        try:
            await self._call("PUT", f"/v1/external-agents/{self._ea()}/status", json={"state": state}, retries=0)
        except httpx.TransportError:
            self._status_sent = None

    # ------------------------------------------------------------------ turns

    def _start(self, raw: dict[str, Any]) -> None:
        self._state["inflight"][raw["id"]] = raw
        self._persist()
        self._running[raw["id"]] = asyncio.create_task(self._run_turn(raw))

    def _thread_lock(self, key: tuple[str, str]) -> asyncio.Lock:
        lock, users = self._thread_locks.get(key, (asyncio.Lock(), 0))
        self._thread_locks[key] = (lock, users + 1)
        return lock

    def _drop_thread_lock(self, key: tuple[str, str]) -> None:
        lock, users = self._thread_locks[key]
        if users <= 1:
            del self._thread_locks[key]
        else:
            self._thread_locks[key] = (lock, users - 1)

    async def _run_turn(self, raw: dict[str, Any]) -> None:
        msg = AgentMessage(self, raw)
        lock_key = (msg.channel_id, msg.thread_id)
        slot = _TurnSlot(self._thread_lock(lock_key), self._limit)
        _current_slot.set(slot)
        try:
            await slot.acquire()
            await self._send_status()
            await self._turn(msg)
        except ChannelAgentStopped as exc:
            self._stop(exc)
            return
        finally:
            slot.release()
            self._drop_thread_lock(lock_key)
        self._running.pop(msg.id, None)
        await self._ack_safe(msg.channel_id)
        await self._release_early()  # an ask that never got its question no longer holds answers back
        await self._send_status()

    async def _turn(self, msg: AgentMessage) -> None:
        try:
            if self._handler is not None:
                out = self._handler(msg)
                if inspect.isawaitable(out):
                    out = await out
                if out is not None and out != "":
                    try:
                        await self._post(f"{msg.id}:reply", msg.channel_id, _reply_payload(msg, str(out)))
                    except MobiusAPIError:
                        pass  # refused for good: logged by _post; the wake still finishes
        except ChannelAgentStopped:
            raise
        except Exception as exc:  # user code failed: log the type (never the message) and move on
            _log.error("handler failed on %s: %s", msg.id, type(exc).__name__)
        self._state["inflight"].pop(msg.id, None)
        for store in (self._state["asks"], self._state["outbox"]):
            for k in [k for k in store if k.startswith(msg.id + ":")]:
                del store[k]
        self._finish(msg.raw)

    def _stop(self, exc: ChannelAgentStopped) -> None:
        self._stop_reason = exc
        if self._serve_task is not None:
            self._serve_task.cancel()

    async def _route(self, m: dict[str, Any], *, addressed: bool) -> None:
        if not addressed or m.get("system_kind") or (m.get("author") or {}).get("principal_id") == self.principal_id:
            return
        if m["id"] in self._state["handled"]:
            # A replayed finished wake: ack it, but never past a running one.
            self._state["unacked"].setdefault(m["channel_id"], {})[m["id"]] = int(m.get("seq") or 0)
            await self._ack_safe(m["channel_id"])
            return
        if m["id"] in self._running:
            return
        wake = _own_wake(m, self.principal_id)
        if wake.get("in_reply_to"):
            if self._claim_answer(m, wake):
                await self._ack_safe(m["channel_id"])
                return
            if self._asks_posting():
                self._early[m["id"]] = m
                return
        self._start(m)

    async def _flush_outbox(self) -> None:
        """Before the stream opens, finish posts a crash interrupted, so every ask knows its question."""
        for key, entry in list(self._state["outbox"].items()):
            if "result" in entry:
                continue
            try:
                await self._post(key, entry["channel"], entry["payload"])
            except MobiusAPIError:
                continue
        for key, ask in self._state["asks"].items():
            result = (self._state["outbox"].get(key) or {}).get("result")
            if "question" not in ask and result:
                ask["question"] = result["id"]
                ask["asked"] = result.get("expects_reply_from") or [ask.get("target")]
        self._persist()

    # ------------------------------------------------------------------ stream

    async def _stream_once(self) -> float:
        """Read the stream until it ends. Returns the delay before reconnecting."""
        token = await self._access_token()
        async with self._http.stream(
            "GET", "/v1/channels/stream", headers={"Authorization": f"Bearer {token}", "Accept": "text/event-stream"}
        ) as resp:
            if resp.status_code == 401:
                await resp.aread()
                code = _error_code(resp)
                if code == "grant_revoked":
                    raise ChannelAgentStopped(code)
                await self._access_token(force=True)
                return 0.0
            if resp.status_code != 200:
                await resp.aread()
                raise _StreamFailed(resp.status_code)
            data: list[str] = []
            async for line in resp.aiter_lines():
                if line == "":
                    if data:
                        delay = await self._frame(json.loads("\n".join(data)))
                        data = []
                        if delay is not None:
                            return delay
                elif line.startswith("data:"):
                    data.append(line[5:].removeprefix(" "))
        return 1.0

    async def _frame(self, f: dict[str, Any]) -> float | None:
        kind = f.get("type")
        if kind == "stream.ready":
            self._stream_id = f.get("stream_id")
            for mid, raw in list(self._state["inflight"].items()):
                if mid not in self._running:
                    self._start(raw)
            self._status_sent = None
            await self._send_status()
        elif kind == "channel.change" and f.get("kind") == "message.posted" and f.get("message"):
            await self._route(f["message"], addressed=bool(f.get("addressed_to_you")))
        elif kind in ("external_agent.channels", "channel.membership") or f.get("kind") in (
            "member.joined",
            "member.left",
        ):
            await self._discover()
        elif kind == "stream.end":
            reason = f.get("reason") or ""
            if reason in ("replaced", "revoked"):
                raise ChannelAgentStopped(reason)
            return 0.0 if reason == "rotate" else 5.0
        return None


class _StreamFailed(Exception):
    def __init__(self, status: int) -> None:
        super().__init__(f"stream: HTTP {status}")


# ---------------------------------------------------------------------- helpers


def _own_wake(raw: dict[str, Any], principal_id: str) -> dict[str, Any]:
    return next((w for w in raw.get("agent_wakes") or [] if w.get("agent_id") == principal_id), {})


def _thread_of(raw: dict[str, Any]) -> str:
    return raw.get("reply_thread_root_id") or raw.get("thread_root_id") or raw["id"]


def _reply_payload(msg: AgentMessage, text: str) -> dict[str, Any]:
    # No `to`: the server addresses the reply to the author it answers. An
    # empty expects_reply_from makes the post structured, so @handles in the
    # text wake nobody.
    return {"body": text, "reply_to": msg.id, "expects_reply_from": []}


def _posted(result: dict[str, Any] | None) -> PostedMessage | None:
    if result is None:
        return None
    return PostedMessage(
        id=result["id"],
        seq=result["seq"],
        thread_id=result["thread_id"],
        expects_reply_from=list(result.get("expects_reply_from") or []),
        reply_candidates=list(result.get("reply_candidates") or []),
        unresolved_mentions=list(result.get("unresolved_mentions") or []),
        repeat=bool(result.get("repeat")),
    )


def _check_resolved(posted: PostedMessage, target: str) -> None:
    """Raise when the asked name resolved to nobody, so no answer can come.

    The first answer lists it in ``unresolved_mentions``. A repeat (after a
    crash lost the first answer) omits that list, but the stored
    ``expects_reply_from`` then holds nobody.
    """
    unresolved = {u.lower().removeprefix("@") for u in posted.unresolved_mentions}
    if target.lower() in unresolved or (posted.repeat and not posted.expects_reply_from):
        raise ValueError(f"ask: {target!r} names nobody in this channel, so no answer can arrive")


def _retryable(status: int) -> bool:
    return status == 429 or status >= 500


def _retry_delay(r: httpx.Response, attempt: int) -> float:
    try:
        after = float(r.headers.get("Retry-After", ""))
    except ValueError:
        after = 2.0**attempt
    return min(max(after, 0.0), _POST_BACKOFF_CAP)


def _error_code(r: httpx.Response) -> str:
    try:
        err = r.json().get("error")
    except (ValueError, AttributeError):
        return ""
    if isinstance(err, dict):
        return str(err.get("code") or "")
    return str(err or "")


def _api_error(r: httpx.Response) -> MobiusAPIError:
    try:
        err = r.json().get("error") or {}
    except (ValueError, AttributeError):
        err = {}
    if not isinstance(err, dict):
        err = {"code": str(err)}
    return MobiusAPIError(
        status=r.status_code,
        code=str(err.get("code") or ""),
        message=str(err.get("message") or f"HTTP {r.status_code}"),
        details=err.get("details"),
        request_id=r.headers.get("X-Request-Id"),
    )


def _lost_question(key: str) -> MobiusAPIError:
    return MobiusAPIError(
        status=409,
        code="idempotency_key_reused",
        message=f"question {key} was already posted by a run whose local state is gone",
    )


def _save(path: Path, obj: Any) -> None:
    tmp = path.with_suffix(".tmp")
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        json.dump(obj, f)
    os.replace(tmp, path)


def _load(path: Path, default: Any) -> Any:
    try:
        return json.loads(path.read_text())
    except FileNotFoundError:
        return default

