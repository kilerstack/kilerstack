"""Realtime: Phoenix channels over a WebSocket at ``/realtime/v1/websocket``.

Broadcast, presence and Postgres changes. The socket reconnects with a back-off and joins its channels again.
"""

from __future__ import annotations

import asyncio
import inspect
import json
import logging
from collections.abc import Awaitable, Callable, Mapping
from typing import Any, Literal
from urllib.parse import quote, urlencode

from ._http import HttpClient
from .errors import KilerstackError, RealtimeError

log = logging.getLogger("kilerstack.realtime")

ChannelStatus = Literal["SUBSCRIBED", "TIMED_OUT", "CHANNEL_ERROR", "CLOSED"]
StatusCallback = Callable[[str, "Exception | None"], Awaitable[None] | None]
Callback = Callable[..., Awaitable[None] | None]
PgEvent = Literal["INSERT", "UPDATE", "DELETE", "*"]

HEARTBEAT_INTERVAL = 25.0
JOIN_TIMEOUT = 10.0
RECONNECT_DELAYS = (1.0, 2.0, 5.0, 10.0)


def _ws_url(url: str) -> str:
    u = url.rstrip("/")
    if u.startswith("https://"):
        return "wss://" + u[8:]
    if u.startswith("http://"):
        return "ws://" + u[7:]
    return u


class RealtimeClient:
    """The socket and its channels. Reach it as ``client.realtime``."""

    _ks_proxy = True

    def __init__(
        self,
        url: str,
        key: str,
        *,
        http: HttpClient | None = None,
        token: str | None = None,
        heartbeat_interval: float = HEARTBEAT_INTERVAL,
        timeout: float = JOIN_TIMEOUT,
        reconnect_delays: tuple[float, ...] = RECONNECT_DELAYS,
        auto_reconnect: bool = True,
        params: Mapping[str, str] | None = None,
        token_provider: Callable[[], Awaitable[str]] | None = None,
    ) -> None:
        self._http_url = url.rstrip("/")
        self._key = key
        self._http = http
        self._token = token or key
        self._token_provider = token_provider
        self.heartbeat_interval = heartbeat_interval
        self.timeout = timeout
        self.reconnect_delays = reconnect_delays
        self.auto_reconnect = auto_reconnect
        self._params = dict(params or {})
        self._ws: Any = None
        self._ref = 0
        self._pending: dict[str, asyncio.Future[dict[str, Any]]] = {}
        self._channels: dict[str, RealtimeChannel] = {}
        self._read_task: asyncio.Task[None] | None = None
        self._hb_task: asyncio.Task[None] | None = None
        self._reconnect_task: asyncio.Task[None] | None = None
        self._connect_lock = asyncio.Lock()
        self._closing = False
        self._hb_ref: str | None = None
        self._tasks: set[asyncio.Task[Any]] = set()

    # -- state --

    @property
    def connected(self) -> bool:
        return self._ws is not None and self._read_task is not None and not self._read_task.done()

    @property
    def endpoint(self) -> str:
        """The WebSocket URL without the key."""
        return f"{_ws_url(self._http_url)}/websocket"

    def _next_ref(self) -> str:
        self._ref += 1
        return str(self._ref)

    # -- connection --

    async def connect(self) -> None:
        """Open the socket. ``channel(...).subscribe()`` does this for you."""
        async with self._connect_lock:
            if self.connected:
                return
            self._closing = False
            await self._open()

    async def _open(self) -> None:
        from websockets.asyncio.client import connect as ws_connect

        q = urlencode({"apikey": self._key, "vsn": "1.0.0", **self._params})
        try:
            self._ws = await ws_connect(f"{self.endpoint}?{q}", open_timeout=self.timeout, max_size=None, ping_interval=None)
        except Exception as e:
            raise RealtimeError(f"Could not open the realtime socket: {type(e).__name__}") from e
        self._hb_ref = None
        self._read_task = asyncio.create_task(self._read_loop(self._ws))
        self._hb_task = asyncio.create_task(self._heartbeat_loop())

    async def disconnect(self) -> None:
        """Close the socket and stop reconnecting. Channels stay registered."""
        self._closing = True
        for t in (self._reconnect_task, self._hb_task):
            if t and not t.done():
                t.cancel()
        ws, self._ws = self._ws, None
        if ws is not None:
            try:
                await ws.close()
            except Exception:
                pass
        if self._read_task and not self._read_task.done():
            self._read_task.cancel()
        self._fail_pending(RealtimeError("The socket closed"))
        for ch in self._channels.values():
            ch._on_socket_closed(intentional=True)

    def _fail_pending(self, err: Exception) -> None:
        pending, self._pending = self._pending, {}
        for f in pending.values():
            if not f.done():
                f.set_exception(err)

    async def _read_loop(self, ws: Any) -> None:
        try:
            async for raw in ws:
                try:
                    msg = json.loads(raw)
                except (ValueError, TypeError):
                    continue
                if isinstance(msg, dict):
                    self._handle(msg)
        except asyncio.CancelledError:
            raise
        except Exception as e:
            log.debug("realtime socket ended: %s", type(e).__name__)
        finally:
            if self._ws is ws:
                self._ws = None
                self._fail_pending(RealtimeError("The socket closed"))
                for ch in self._channels.values():
                    ch._on_socket_closed(intentional=self._closing)
                if not self._closing and self.auto_reconnect:
                    self._reconnect_task = asyncio.create_task(self._reconnect())

    async def _heartbeat_loop(self) -> None:
        try:
            while True:
                await asyncio.sleep(self.heartbeat_interval)
                if self._hb_ref is not None:
                    log.debug("heartbeat not answered: closing the socket")
                    ws = self._ws
                    if ws is not None:
                        await ws.close()
                    return
                self._hb_ref = self._next_ref()
                await self._send_raw({"topic": "phoenix", "event": "heartbeat", "payload": {}, "ref": self._hb_ref})
        except asyncio.CancelledError:
            raise
        except Exception:
            log.debug("heartbeat stopped", exc_info=True)

    async def _reconnect(self) -> None:
        attempt = 0
        while not self._closing:
            delay = self.reconnect_delays[min(attempt, len(self.reconnect_delays) - 1)]
            await asyncio.sleep(delay)
            attempt += 1
            try:
                async with self._connect_lock:
                    if self._closing:
                        return
                    await self._open()
            except RealtimeError:
                continue
            for ch in list(self._channels.values()):
                if ch._wants_join:
                    self._spawn(ch._rejoin())
            return

    def _spawn(self, coro: Awaitable[Any]) -> None:
        t = asyncio.ensure_future(coro)
        self._tasks.add(t)
        t.add_done_callback(self._tasks.discard)

    # -- sending --

    async def _send_raw(self, msg: dict[str, Any]) -> None:
        ws = self._ws
        if ws is None:
            raise RealtimeError("The realtime socket is not open")
        await ws.send(json.dumps(msg, separators=(",", ":")))

    async def _push(
        self,
        topic: str,
        event: str,
        payload: Any,
        *,
        join_ref: str | None = None,
        wait: bool = True,
        timeout: float | None = None,
        ref: str | None = None,
    ) -> dict[str, Any] | None:
        ref = ref or self._next_ref()
        fut: asyncio.Future[dict[str, Any]] | None = None
        if wait:
            fut = asyncio.get_running_loop().create_future()
            self._pending[ref] = fut
        msg: dict[str, Any] = {"topic": topic, "event": event, "payload": payload, "ref": ref}
        if join_ref is not None:
            msg["join_ref"] = join_ref
        try:
            await self._send_raw(msg)
            if fut is None:
                return None
            return await asyncio.wait_for(fut, timeout or self.timeout)
        finally:
            self._pending.pop(ref, None)

    # -- receiving --

    def _handle(self, msg: dict[str, Any]) -> None:
        topic, event, ref = msg.get("topic"), msg.get("event"), msg.get("ref")
        payload = msg.get("payload")
        if topic == "phoenix":
            if event == "phx_reply" and ref == self._hb_ref:
                self._hb_ref = None
            return
        if event == "phx_reply" and ref is not None:
            f = self._pending.get(str(ref))
            if f and not f.done():
                f.set_result(payload if isinstance(payload, dict) else {})
            return
        ch = self._channels.get(str(topic))
        if ch is not None:
            ch._handle(str(event), payload if payload is not None else {})

    # -- channels --

    def channel(self, name: str, config: Mapping[str, Any] | None = None) -> RealtimeChannel:
        """Get or create channel ``name``.

        ``config`` keys: ``broadcast`` (``{"self": bool, "ack": bool}``), ``presence`` (``{"key": str}``) and
        ``private`` (bool). A private channel checks the policies on ``realtime.messages``.
        """
        topic = f"realtime:{name}"
        ch = self._channels.get(topic)
        if ch is None:
            ch = RealtimeChannel(self, name, config or {})
            self._channels[topic] = ch
        return ch

    def get_channels(self) -> list[RealtimeChannel]:
        return list(self._channels.values())

    async def remove_channel(self, channel: RealtimeChannel) -> None:
        await channel.unsubscribe()
        self._channels.pop(channel.topic, None)

    async def remove_all_channels(self) -> None:
        for ch in list(self._channels.values()):
            await self.remove_channel(ch)

    async def set_auth(self, token: str | None = None) -> None:
        """Use ``token`` for the socket and push it to every joined channel. ``None`` goes back to the project key."""
        self._token = token or self._key
        for ch in list(self._channels.values()):
            if ch.state == "joined":
                try:
                    await self._push(ch.topic, "access_token", {"access_token": self._token}, join_ref=ch._join_ref, wait=False)
                except RealtimeError:
                    pass

    async def send_broadcast(self, topic: str, event: str, payload: Mapping[str, Any], *, private: bool = False) -> None:
        """Send one broadcast message over HTTP, without a channel and without a socket."""
        if self._http is None:
            raise RealtimeError("This realtime client has no HTTP client")
        r = await self._http.request(
            "POST",
            f"{self._http_url}/api/broadcast",
            json={"messages": [{"topic": topic, "event": event, "payload": dict(payload), "private": private}]},
            token=self._token,
        )
        if r.status_code >= 400:
            raise RealtimeError(f"Broadcast over HTTP failed ({r.status_code})")

    async def close(self) -> None:
        await self.remove_all_channels()
        await self.disconnect()
        if self._tasks:
            for t in list(self._tasks):
                t.cancel()


async def _call(cb: Callable[..., Any], *args: Any) -> None:
    try:
        res = cb(*args)
        if inspect.isawaitable(res):
            await res
    except Exception:
        log.exception("realtime callback failed")


class RealtimeChannel:
    """One channel. Add listeners, then ``await channel.subscribe()``."""

    _ks_proxy = True

    def __init__(self, client: RealtimeClient, name: str, config: Mapping[str, Any]) -> None:
        self._c = client
        self.name = name
        self.topic = f"realtime:{name}"
        self._config = {k: dict(v) if isinstance(v, Mapping) else v for k, v in config.items()}
        self.state: Literal["closed", "joining", "joined", "leaving", "errored"] = "closed"
        self._join_ref = "0"
        self._wants_join = False
        self._bindings: list[tuple[str, dict[str, Any], Callback]] = []
        self._pg_ids: dict[int, list[int]] = {}  # server id -> indexes of bindings
        self._presence: dict[str, list[dict[str, Any]]] = {}
        self._tracked: Any = None
        self._status_cb: StatusCallback | None = None
        self._outcome: asyncio.Future[None] | None = None
        self._rejoin_task: asyncio.Task[None] | None = None

    def __repr__(self) -> str:
        return f"<RealtimeChannel {self.topic} {self.state}>"

    # -- listeners --

    def on(self, type: Literal["broadcast", "presence", "postgres_changes", "system"], filter: Mapping[str, Any], callback: Callback) -> RealtimeChannel:
        """Add a listener before ``subscribe``. The helpers below are easier to read."""
        if self.state in ("joined", "joining"):
            raise RealtimeError("Add listeners before subscribe()")
        self._bindings.append((type, {k: v for k, v in dict(filter).items()}, callback))
        return self

    def on_broadcast(self, event: str, callback: Callback) -> RealtimeChannel:
        """``callback({"type": "broadcast", "event": ..., "payload": ...})``. ``event="*"`` matches all."""
        return self.on("broadcast", {"event": event}, callback)

    def on_presence(self, event: Literal["sync", "join", "leave"], callback: Callback) -> RealtimeChannel:
        """``sync`` calls ``callback()``. ``join`` and ``leave`` call ``callback({"key", "current_presences", "new_presences"|"left_presences"})``."""
        return self.on("presence", {"event": event}, callback)

    def on_postgres_changes(
        self,
        event: PgEvent,
        callback: Callback,
        *,
        schema: str = "public",
        table: str | None = None,
        filter: str | None = None,
    ) -> RealtimeChannel:
        """``callback({"schema","table","commit_timestamp","eventType","new","old","errors"})``.

        ``filter`` uses the PostgREST syntax of one column, for example ``"id=eq.5"``.
        """
        f: dict[str, Any] = {"event": event, "schema": schema}
        if table:
            f["table"] = table
        if filter:
            f["filter"] = filter
        return self.on("postgres_changes", f, callback)

    def on_system(self, callback: Callback) -> RealtimeChannel:
        """Server notices such as ``{"status": "ok", "extension": "postgres_changes", "message": ...}``."""
        return self.on("system", {}, callback)

    # -- join --

    def _join_payload(self) -> dict[str, Any]:
        cfg = self._config
        bc = {"ack": False, "self": False, **(cfg.get("broadcast") or {})}
        has_presence = any(t == "presence" for t, _, _ in self._bindings)
        pr = {"key": "", **(cfg.get("presence") or {})}
        pr["enabled"] = bool(pr.get("enabled", has_presence))
        pg = [
            {k: v for k, v in f.items() if k in ("event", "schema", "table", "filter")}
            for t, f, _ in self._bindings
            if t == "postgres_changes"
        ]
        config: dict[str, Any] = {"broadcast": bc, "presence": pr, "postgres_changes": pg, "private": bool(cfg.get("private", False))}
        return {"config": config, "access_token": self._c._token}

    async def subscribe(self, callback: StatusCallback | None = None, *, timeout: float | None = None) -> RealtimeChannel:
        """Join the channel. Returns when the server accepts it.

        Raises :class:`RealtimeError` on an error or on a time-out. ``callback(status, error)`` is also called
        with ``SUBSCRIBED``, ``TIMED_OUT``, ``CHANNEL_ERROR`` and ``CLOSED``, now and after a reconnect.
        """
        if self.state in ("joined", "joining"):
            raise RealtimeError("Already subscribed")
        self._status_cb = callback
        self._wants_join = True
        await self._c.connect()
        await self._join(timeout)
        return self

    async def _join(self, timeout: float | None = None) -> None:
        self.state = "joining"
        self._join_ref = self._c._next_ref()
        self._outcome = asyncio.get_running_loop().create_future()
        if self._c._token_provider is not None:
            try:
                self._c._token = await self._c._token_provider()
            except KilerstackError:
                pass
        payload = self._join_payload()
        t = timeout or self._c.timeout
        try:
            reply = await self._c._push(self.topic, "phx_join", payload, join_ref=self._join_ref, ref=self._join_ref, timeout=t)
        except asyncio.TimeoutError:
            self.state = "errored"
            err = RealtimeError(f"Joining {self.topic} timed out")
            await self._status("TIMED_OUT", err)
            raise err from None
        except RealtimeError as e:
            self.state = "errored"
            await self._status("CHANNEL_ERROR", e)
            raise
        assert reply is not None
        if reply.get("status") != "ok":
            self.state = "errored"
            self._wants_join = False
            resp = reply.get("response") or {}
            err = RealtimeError(str(resp.get("reason") or resp.get("message") or "The server refused the join"))
            await self._status("CHANNEL_ERROR", err)
            raise err
        server_pg = (reply.get("response") or {}).get("postgres_changes") or []
        mine = [i for i, (t_, _, _) in enumerate(self._bindings) if t_ == "postgres_changes"]
        self._pg_ids = {}
        if len(server_pg) != len(mine):
            self.state = "errored"
            err = RealtimeError("The bindings of the server and of the client do not match")
            await self._status("CHANNEL_ERROR", err)
            raise err
        for sp, idx in zip(server_pg, mine, strict=True):
            self._pg_ids.setdefault(int(sp["id"]), []).append(idx)
        self.state = "joined"
        if self._tracked is not None:
            await self._c._push(self.topic, "presence", {"type": "presence", "event": "track", "payload": self._tracked}, join_ref=self._join_ref, wait=False)
        await self._status("SUBSCRIBED", None)

    async def _rejoin(self) -> None:
        try:
            await self._join()
        except (RealtimeError, asyncio.TimeoutError):
            if self._wants_join and not self._c._closing:
                self._rejoin_task = asyncio.create_task(self._rejoin_later())

    async def _rejoin_later(self) -> None:
        await asyncio.sleep(self._c.reconnect_delays[-1])
        if self._wants_join and self._c.connected and self.state != "joined":
            await self._rejoin()

    async def _status(self, status: str, err: Exception | None) -> None:
        if self._outcome is not None and not self._outcome.done():
            self._outcome.set_result(None)
        if self._status_cb is not None:
            await _call(self._status_cb, status, err)

    def _on_socket_closed(self, *, intentional: bool) -> None:
        if self.state in ("joined", "joining"):
            self.state = "closed" if intentional else "errored"
            if self._status_cb is not None:
                self._c._spawn(_call(self._status_cb, "CLOSED" if intentional else "CHANNEL_ERROR", None if intentional else RealtimeError("The socket closed")))

    async def unsubscribe(self) -> None:
        """Leave the channel. The listeners stay."""
        self._wants_join = False
        if self._rejoin_task and not self._rejoin_task.done():
            self._rejoin_task.cancel()
        active = self.state in ("joined", "joining", "errored")
        if self.state == "joined" and self._c.connected:
            self.state = "leaving"
            try:
                await self._c._push(self.topic, "phx_leave", {}, join_ref=self._join_ref, timeout=2.0)
            except (RealtimeError, asyncio.TimeoutError):
                pass
        self.state = "closed"
        self._presence = {}
        self._tracked = None
        if active and self._status_cb is not None:
            await _call(self._status_cb, "CLOSED", None)

    # -- sending --

    async def send_broadcast(self, event: str, payload: Any = None) -> bool | None:
        """Send a message to the other members.

        On a joined channel it goes over the socket and the call waits for the server only when the channel was
        created with ``broadcast.ack``. Then it returns ``True`` or ``False``. Without a join it goes over HTTP.
        """
        if self.state != "joined":
            await self._c.send_broadcast(self.name, event, payload if isinstance(payload, Mapping) else {"value": payload}, private=bool(self._config.get("private")))
            return None
        ack = bool((self._config.get("broadcast") or {}).get("ack"))
        body = {"type": "broadcast", "event": event, "payload": payload if payload is not None else {}}
        reply = await self._c._push(self.topic, "broadcast", body, join_ref=self._join_ref, wait=ack)
        if not ack:
            return None
        return bool(reply and reply.get("status") == "ok")

    async def track(self, payload: Mapping[str, Any]) -> None:
        """Share your state with the channel. Calling it again replaces the earlier state."""
        if self.state != "joined":
            raise RealtimeError("Subscribe before track()")
        self._tracked = dict(payload)
        reply = await self._c._push(self.topic, "presence", {"type": "presence", "event": "track", "payload": self._tracked}, join_ref=self._join_ref)
        if reply is None or reply.get("status") != "ok":
            raise RealtimeError("The server refused track()")

    async def untrack(self) -> None:
        if self.state != "joined":
            return
        self._tracked = None
        await self._c._push(self.topic, "presence", {"type": "presence", "event": "untrack"}, join_ref=self._join_ref)

    def presence_state(self) -> dict[str, list[dict[str, Any]]]:
        """``{key: [state, ...]}`` for everyone on the channel. Each state has ``presence_ref``."""
        return {k: [dict(m) for m in v] for k, v in self._presence.items()}

    # -- incoming --

    def _handle(self, event: str, payload: Any) -> None:
        c = self._c
        if event == "broadcast":
            ev = payload.get("event")
            for t, f, cb in self._bindings:
                if t == "broadcast" and f.get("event") in ("*", ev):
                    c._spawn(_call(cb, payload))
        elif event == "postgres_changes":
            data = payload.get("data") or {}
            shaped = {
                "schema": data.get("schema"),
                "table": data.get("table"),
                "commit_timestamp": data.get("commit_timestamp"),
                "eventType": data.get("type"),
                "new": data.get("record") or {},
                "old": data.get("old_record") or {},
                "errors": data.get("errors"),
            }
            seen: set[int] = set()
            for sid in payload.get("ids") or []:
                for idx in self._pg_ids.get(int(sid), []):
                    if idx in seen:
                        continue
                    seen.add(idx)
                    _, f, cb = self._bindings[idx]
                    if f.get("event") in ("*", data.get("type")):
                        c._spawn(_call(cb, shaped))
        elif event == "presence_state":
            self._presence_state(payload)
        elif event == "presence_diff":
            self._presence_diff(payload.get("joins") or {}, payload.get("leaves") or {})
        elif event == "system":
            for t, _, cb in self._bindings:
                if t == "system":
                    c._spawn(_call(cb, payload))
            if payload.get("status") == "error" and self._status_cb is not None:
                c._spawn(_call(self._status_cb, "CHANNEL_ERROR", RealtimeError(str(payload.get("message", "")))))
        elif event == "phx_error":
            self.state = "errored"
            if self._status_cb is not None:
                c._spawn(_call(self._status_cb, "CHANNEL_ERROR", RealtimeError("The channel crashed")))
            if self._wants_join:
                c._spawn(self._rejoin())
        elif event == "phx_close":
            was = self.state
            self.state = "closed"
            if was in ("joined", "joining") and self._status_cb is not None:
                c._spawn(_call(self._status_cb, "CLOSED", None))

    @staticmethod
    def _metas(entry: Any) -> list[dict[str, Any]]:
        out = []
        for m in (entry or {}).get("metas", []):
            m = dict(m)
            ref = m.pop("phx_ref", None)
            m.pop("phx_ref_prev", None)
            m["presence_ref"] = ref
            out.append(m)
        return out

    def _presence_state(self, state: Mapping[str, Any]) -> None:
        new = {k: self._metas(v) for k, v in state.items()}
        old = self._presence
        joins = {k: [m for m in v if m["presence_ref"] not in {x["presence_ref"] for x in old.get(k, [])}] for k, v in new.items()}
        leaves = {k: [m for m in v if m["presence_ref"] not in {x["presence_ref"] for x in new.get(k, [])}] for k, v in old.items()}
        self._presence = new
        self._fire_presence({k: v for k, v in joins.items() if v}, {k: v for k, v in leaves.items() if v})

    def _presence_diff(self, joins_raw: Mapping[str, Any], leaves_raw: Mapping[str, Any]) -> None:
        joins = {k: self._metas(v) for k, v in joins_raw.items()}
        leaves = {k: self._metas(v) for k, v in leaves_raw.items()}
        before = {k: list(v) for k, v in self._presence.items()}
        for k, ms in leaves.items():
            gone = {m["presence_ref"] for m in ms}
            rest = [m for m in self._presence.get(k, []) if m["presence_ref"] not in gone]
            if rest:
                self._presence[k] = rest
            else:
                self._presence.pop(k, None)
        for k, ms in joins.items():
            cur = self._presence.setdefault(k, [])
            have = {m["presence_ref"] for m in cur}
            cur.extend(m for m in ms if m["presence_ref"] not in have)
        self._fire_presence(joins, leaves, before)

    def _fire_presence(self, joins: dict[str, list[dict[str, Any]]], leaves: dict[str, list[dict[str, Any]]], before: dict[str, list[dict[str, Any]]] | None = None) -> None:
        c = self._c
        for t, f, cb in self._bindings:
            if t != "presence":
                continue
            ev = f.get("event")
            if ev == "join":
                for k, ms in joins.items():
                    c._spawn(_call(cb, {"key": k, "current_presences": list((before or {}).get(k, [])), "new_presences": ms}))
            elif ev == "leave":
                for k, ms in leaves.items():
                    c._spawn(_call(cb, {"key": k, "current_presences": list(self._presence.get(k, [])), "left_presences": ms}))
            elif ev == "sync":
                c._spawn(_call(cb))


__all__ = ["KilerstackError", "RealtimeChannel", "RealtimeClient", "RealtimeError", "quote"]
