"""Realtime against a fake Phoenix server (websockets), no kilerstack needed."""

from __future__ import annotations

import asyncio
import json
import socket
from collections.abc import Callable
from typing import Any

import httpx
import pytest
from websockets.asyncio.server import serve

from kilerstack import RealtimeClient, RealtimeError

from .conftest import KEY


def free_port() -> int:
    for port in range(57380, 57400):
        with socket.socket() as s:
            if s.connect_ex(("127.0.0.1", port)) != 0:
                return port
    raise RuntimeError("no free port in 57380-57399")


class FakePhoenix:
    def __init__(self) -> None:
        self.conns: list[Any] = []
        self.queries: list[str] = []
        self.received: list[dict[str, Any]] = []
        self.join_reply: Callable[[dict[str, Any]], dict[str, Any] | None] | None = None
        self.mute_heartbeat = False
        self.pg_ids: list[int] | None = None
        self.server: Any = None
        self.port = free_port()

    async def start(self) -> None:
        self.server = await serve(self._handler, "127.0.0.1", self.port)

    async def stop(self) -> None:
        self.server.close()
        await self.server.wait_closed()

    async def drop(self) -> None:
        for c in list(self.conns):
            await c.close()

    def of(self, event: str) -> list[dict[str, Any]]:
        return [m for m in self.received if m["event"] == event]

    async def push(self, topic: str, event: str, payload: Any, conn: Any = None) -> None:
        for c in [conn] if conn else list(self.conns):
            await c.send(json.dumps({"topic": topic, "event": event, "payload": payload, "ref": None, "join_ref": None}))

    async def _reply(self, c: Any, m: dict[str, Any], status: str = "ok", response: Any = None) -> None:
        await c.send(json.dumps({"topic": m["topic"], "event": "phx_reply", "ref": m["ref"], "join_ref": m.get("join_ref"), "payload": {"status": status, "response": response or {}}}))

    async def _handler(self, ws: Any) -> None:
        self.conns.append(ws)
        self.queries.append(ws.request.path)
        try:
            async for raw in ws:
                m = json.loads(raw)
                self.received.append(m)
                ev = m["event"]
                if ev == "heartbeat":
                    if not self.mute_heartbeat:
                        await self._reply(ws, m)
                elif ev == "phx_join":
                    if self.join_reply:
                        r = self.join_reply(m)
                        if r is None:
                            continue  # never answer: the client times out
                        await ws.send(json.dumps({"topic": m["topic"], "event": "phx_reply", "ref": m["ref"], "payload": r}))
                        continue
                    pgs = m["payload"]["config"]["postgres_changes"]
                    ids = self.pg_ids or [100 + i for i in range(len(pgs))]
                    await self._reply(ws, m, response={"postgres_changes": [{"id": i, **p} for i, p in zip(ids, pgs, strict=False)]})
                elif ev == "broadcast":
                    if m["payload"].get("type") == "broadcast":
                        if m["ref"] is not None:
                            await self._reply(ws, m)
                elif ev == "presence":
                    await self._reply(ws, m)
                elif ev == "phx_leave":
                    await self._reply(ws, m)
                    await ws.send(json.dumps({"topic": m["topic"], "event": "phx_close", "payload": {}, "ref": None}))
        finally:
            self.conns.remove(ws)


@pytest.fixture
async def phoenix():
    p = FakePhoenix()
    await p.start()
    yield p
    await p.stop()


@pytest.fixture
async def rt(phoenix):
    made: list[RealtimeClient] = []

    def make(**kw: Any) -> RealtimeClient:
        c = RealtimeClient(f"http://127.0.0.1:{phoenix.port}", KEY, reconnect_delays=(0.05,), timeout=2.0, **kw)
        made.append(c)
        return c

    yield make
    for c in made:
        await c.close()


async def until(pred: Callable[[], Any], timeout: float = 5.0) -> None:
    end = asyncio.get_running_loop().time() + timeout
    while asyncio.get_running_loop().time() < end:
        if pred():
            return
        await asyncio.sleep(0.01)
    raise AssertionError("timed out")


async def test_join_payload_and_status(phoenix, rt):
    c = rt()
    status = []
    ch = (
        c.channel("room", {"broadcast": {"self": True, "ack": True}, "presence": {"key": "me"}, "private": True})
        .on_broadcast("x", lambda p: None)
        .on_presence("sync", lambda: None)
        .on_postgres_changes("INSERT", lambda p: None, table="t", filter="id=eq.1")
        .on_postgres_changes("*", lambda p: None, schema="app", table="u")
    )
    await ch.subscribe(lambda s, e: status.append((s, e)))
    assert status == [("SUBSCRIBED", None)] and ch.state == "joined"
    assert "apikey=" + KEY in phoenix.queries[0] and "vsn=1.0.0" in phoenix.queries[0] and phoenix.queries[0].startswith("/websocket")
    j = phoenix.of("phx_join")[0]
    assert j["topic"] == "realtime:room" and j["payload"]["access_token"] == KEY and j["join_ref"] == j["ref"]
    assert j["payload"]["config"] == {
        "broadcast": {"ack": True, "self": True},
        "presence": {"key": "me", "enabled": True},
        "postgres_changes": [
            {"event": "INSERT", "schema": "public", "table": "t", "filter": "id=eq.1"},
            {"event": "*", "schema": "app", "table": "u"},
        ],
        "private": True,
    }
    with pytest.raises(RealtimeError):
        await ch.subscribe()


async def test_presence_disabled_without_listeners(phoenix, rt):
    c = rt()
    await c.channel("quiet").subscribe()
    assert phoenix.of("phx_join")[0]["payload"]["config"]["presence"] == {"key": "", "enabled": False}


async def test_broadcast_dispatch(phoenix, rt):
    c = rt()
    got_x, got_all, got_async = [], [], []

    async def acb(p):
        got_async.append(p)

    def bad(p):
        raise RuntimeError("callback bug")

    ch = c.channel("b").on_broadcast("x", got_x.append).on_broadcast("*", got_all.append).on_broadcast("x", acb).on_broadcast("x", bad)
    await ch.subscribe()
    msg = {"type": "broadcast", "event": "x", "payload": {"n": 1}}
    await phoenix.push("realtime:b", "broadcast", msg)
    await phoenix.push("realtime:b", "broadcast", {"type": "broadcast", "event": "y", "payload": {}})
    await phoenix.push("realtime:other", "broadcast", msg)
    await until(lambda: len(got_all) == 2 and got_async)
    assert got_x == [msg] and got_async == [msg] and got_all[1]["event"] == "y"
    await phoenix.push("realtime:b", "broadcast", msg)  # the loop survived the bad callback
    await until(lambda: len(got_x) == 2)


async def test_postgres_changes_dispatch_by_server_ids(phoenix, rt):
    c = rt()
    phoenix.pg_ids = [11, 12, 13]
    all_, ins, other_table = [], [], []
    ch = (
        c.channel("pg")
        .on_postgres_changes("*", all_.append, table="t")
        .on_postgres_changes("INSERT", ins.append, table="t", filter="id=eq.1")
        .on_postgres_changes("UPDATE", other_table.append, table="u")
    )
    await ch.subscribe()
    data = {"schema": "public", "table": "t", "commit_timestamp": "2026-01-01T00:00:00Z", "type": "INSERT", "record": {"id": 1}, "columns": [], "errors": None}
    await phoenix.push("realtime:pg", "postgres_changes", {"ids": [11, 12], "data": data})
    await phoenix.push("realtime:pg", "postgres_changes", {"ids": [11], "data": {**data, "type": "DELETE", "record": None, "old_record": {"id": 1}}})
    await phoenix.push("realtime:pg", "postgres_changes", {"ids": [12, 13], "data": {**data, "type": "DELETE", "old_record": {"id": 1}}})  # id 12 wants INSERT only
    await until(lambda: len(all_) == 2)
    assert [e["eventType"] for e in all_] == ["INSERT", "DELETE"]
    assert all_[0] == {"schema": "public", "table": "t", "commit_timestamp": "2026-01-01T00:00:00Z", "eventType": "INSERT", "new": {"id": 1}, "old": {}, "errors": None}
    assert all_[1]["old"] == {"id": 1} and all_[1]["new"] == {}
    await asyncio.sleep(0.1)
    assert len(ins) == 1 and other_table == []


async def test_join_failures(phoenix, rt):
    c = rt()
    status = []
    phoenix.join_reply = lambda m: {"status": "error", "response": {"reason": "InvalidJWTToken: Token has expired 5 seconds ago"}}
    with pytest.raises(RealtimeError, match="Token has expired"):
        await c.channel("e1").subscribe(lambda s, e: status.append(s))
    assert status == ["CHANNEL_ERROR"]
    phoenix.join_reply = lambda m: None
    c.timeout = 0.2
    st2 = []
    with pytest.raises(RealtimeError, match="timed out"):
        await c.channel("e2").subscribe(lambda s, e: st2.append(s))
    assert st2 == ["TIMED_OUT"]
    phoenix.join_reply = lambda m: {"status": "ok", "response": {"postgres_changes": []}}  # the client asked for one binding
    with pytest.raises(RealtimeError, match="do not match"):
        await c.channel("e3").on_postgres_changes("*", lambda p: None, table="t").subscribe()


async def test_listeners_after_subscribe_are_refused(phoenix, rt):
    c = rt()
    ch = c.channel("late")
    await ch.subscribe()
    with pytest.raises(RealtimeError):
        ch.on_broadcast("x", lambda p: None)


async def test_presence_state_and_diff(phoenix, rt):
    c = rt()
    sync, joins, leaves = [], [], []
    ch = c.channel("p").on_presence("sync", lambda: sync.append(ch.presence_state())).on_presence("join", joins.append).on_presence("leave", leaves.append)
    await ch.subscribe()
    meta = lambda ref, **kw: {"phx_ref": ref, **kw}  # noqa: E731
    await phoenix.push("realtime:p", "presence_state", {"alice": {"metas": [meta("r1", status="on")]}})
    await until(lambda: sync)
    assert sync[0] == {"alice": [{"status": "on", "presence_ref": "r1"}]}
    assert joins[0]["key"] == "alice" and joins[0]["new_presences"][0]["status"] == "on"
    await phoenix.push("realtime:p", "presence_diff", {"joins": {"bob": {"metas": [meta("r2", n=1)]}, "alice": {"metas": [meta("r3", status="away", phx_ref_prev="r1")]}}, "leaves": {"alice": {"metas": [meta("r1")]}}})
    await until(lambda: len(sync) == 2)
    st = ch.presence_state()
    assert st["bob"] == [{"n": 1, "presence_ref": "r2"}] and st["alice"] == [{"status": "away", "presence_ref": "r3"}]
    assert {j["key"] for j in joins} == {"alice", "bob"} and leaves[0]["key"] == "alice" and leaves[0]["left_presences"][0]["presence_ref"] == "r1"
    await phoenix.push("realtime:p", "presence_diff", {"joins": {}, "leaves": {"bob": {"metas": [meta("r2")]}}})
    await until(lambda: "bob" not in ch.presence_state())
    # a new full state replaces everything and reports who left
    await phoenix.push("realtime:p", "presence_state", {})
    await until(lambda: ch.presence_state() == {})
    assert {x["key"] for x in leaves} == {"alice", "bob"}


async def test_track_untrack_and_broadcast_send(phoenix, rt):
    c = rt()
    ch = c.channel("t", {"broadcast": {"ack": True}})
    with pytest.raises(RealtimeError):
        await ch.track({"a": 1})
    await ch.subscribe()
    await ch.track({"status": "on"})
    pres = phoenix.of("presence")[-1]["payload"]
    assert pres == {"type": "presence", "event": "track", "payload": {"status": "on"}}
    await ch.untrack()
    assert phoenix.of("presence")[-1]["payload"] == {"type": "presence", "event": "untrack"}
    assert await ch.send_broadcast("hi", {"a": 1}) is True
    b = phoenix.of("broadcast")[-1]
    assert b["topic"] == "realtime:t" and b["payload"] == {"type": "broadcast", "event": "hi", "payload": {"a": 1}} and b["ref"]
    noack = c.channel("n")
    await noack.subscribe()
    assert await noack.send_broadcast("hi", {}) is None


async def test_http_broadcast_when_not_joined(phoenix):
    seen = []

    def handler(r: httpx.Request) -> httpx.Response:
        seen.append((str(r.url), r.headers["authorization"], json.loads(r.content)))
        return httpx.Response(202)

    from kilerstack._http import HttpClient

    async def tp() -> str:
        return "tok"

    http = HttpClient(key=KEY, token_provider=tp, client=httpx.AsyncClient(transport=httpx.MockTransport(handler)))
    c = RealtimeClient("https://p.example.com/realtime/v1", KEY, http=http, token="tok")
    ch = c.channel("room", {"private": True})
    assert await ch.send_broadcast("e", {"a": 1}) is None
    assert seen == [("https://p.example.com/realtime/v1/api/broadcast", "Bearer tok", {"messages": [{"topic": "room", "event": "e", "payload": {"a": 1}, "private": True}]})]
    assert c.endpoint == "wss://p.example.com/realtime/v1/websocket"
    with pytest.raises(RealtimeError):
        await RealtimeClient("https://x", KEY).send_broadcast("t", "e", {})


async def test_set_auth_pushes_token_and_provider_is_used_on_join(phoenix, rt):
    tokens = ["first"]

    async def provider() -> str:
        return tokens[-1]

    c = rt(token_provider=provider)
    ch = c.channel("a")
    await ch.subscribe()
    assert phoenix.of("phx_join")[0]["payload"]["access_token"] == "first"
    await c.set_auth("second")
    await until(lambda: phoenix.of("access_token"))
    m = phoenix.of("access_token")[0]
    assert m["topic"] == "realtime:a" and m["payload"] == {"access_token": "second"}
    await c.set_auth(None)
    await until(lambda: len(phoenix.of("access_token")) == 2)
    assert phoenix.of("access_token")[1]["payload"] == {"access_token": KEY}


async def test_unsubscribe_and_remove(phoenix, rt):
    c = rt()
    status = []
    ch = c.channel("u").on_broadcast("x", lambda p: None)
    await ch.subscribe(lambda s, e: status.append(s))
    await ch.track({"a": 1})
    await ch.unsubscribe()
    assert phoenix.of("phx_leave")[0]["topic"] == "realtime:u" and ch.state == "closed" and status == ["SUBSCRIBED", "CLOSED"]
    await ch.subscribe()  # listeners stay; the same channel can join again
    assert ch.state == "joined"
    await c.remove_channel(ch)
    assert c.get_channels() == [] and c.channel("u") is not ch
    a, b = c.channel("x1"), c.channel("x2")
    await a.subscribe()
    await b.subscribe()
    await c.remove_all_channels()
    assert c.get_channels() == [] and len(phoenix.of("phx_leave")) == 4


async def test_heartbeat_and_dead_socket_reconnect(phoenix, rt):
    c = rt(heartbeat_interval=0.1)
    ch = c.channel("hb").on_broadcast("x", lambda p: None)
    await ch.subscribe()
    await until(lambda: len(phoenix.of("heartbeat")) >= 2)  # answered: the socket stays
    assert len(phoenix.queries) == 1
    phoenix.mute_heartbeat = True
    await until(lambda: len(phoenix.queries) >= 2, timeout=5)  # unanswered: the client closes and reconnects
    phoenix.mute_heartbeat = False
    await until(lambda: len(phoenix.of("phx_join")) >= 2)


async def test_reconnect_rejoins_and_tracks_again(phoenix, rt):
    c = rt()
    status = []
    ch = c.channel("rc")
    await ch.subscribe(lambda s, e: status.append(s))
    await ch.track({"who": "me"})
    await phoenix.drop()
    await until(lambda: status.count("SUBSCRIBED") == 2)
    assert "CHANNEL_ERROR" in status and len(phoenix.queries) == 2
    await until(lambda: len([m for m in phoenix.of("presence") if m["payload"]["event"] == "track"]) == 2)
    assert phoenix.of("phx_join")[1]["join_ref"] != phoenix.of("phx_join")[0]["join_ref"]


async def test_disconnect_stops_reconnecting(phoenix, rt):
    c = rt()
    ch = c.channel("d")
    status = []
    await ch.subscribe(lambda s, e: status.append(s))
    await c.disconnect()
    await asyncio.sleep(0.3)
    assert len(phoenix.queries) == 1 and not c.connected and status[-1] == "CLOSED"
    c2 = rt(auto_reconnect=False)
    await c2.channel("e").subscribe()
    await phoenix.drop()
    await asyncio.sleep(0.3)
    assert len(phoenix.queries) == 2 and not c2.connected


async def test_server_side_channel_events(phoenix, rt):
    c = rt()
    status, sysmsgs = [], []
    ch = c.channel("s").on_system(sysmsgs.append)
    await ch.subscribe(lambda s, e: status.append((s, str(e) if e else None)))
    await phoenix.push("realtime:s", "system", {"status": "ok", "extension": "postgres_changes", "message": "Subscribed to PostgreSQL"})
    await phoenix.push("realtime:s", "system", {"status": "error", "extension": "postgres_changes", "message": "Unable to subscribe"})
    await until(lambda: ("CHANNEL_ERROR", "Unable to subscribe") in status)
    assert len(sysmsgs) == 2
    await phoenix.push("realtime:s", "phx_error", {})
    await until(lambda: len(phoenix.of("phx_join")) == 2 and ch.state == "joined")  # a crashed channel joins again
    await phoenix.push("realtime:s", "phx_close", {})
    await until(lambda: ch.state == "closed")
    assert status[-1] == ("CLOSED", None)


async def test_connect_failure(rt):
    c = RealtimeClient("http://127.0.0.1:9", KEY, timeout=1.0)
    with pytest.raises(RealtimeError):
        await c.connect()
