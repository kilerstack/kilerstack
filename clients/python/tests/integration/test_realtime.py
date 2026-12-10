import asyncio

import pytest

from kilerstack import ClientOptions, RealtimeError, create_async_client

from .conftest import PASSWORD_FOR_USERS, create_user

pytestmark = [pytest.mark.integration]


async def get(q: asyncio.Queue, timeout: float = 8.0):
    return await asyncio.wait_for(q.get(), timeout)


async def eventually(pred, timeout: float = 10.0):
    end = asyncio.get_running_loop().time() + timeout
    while asyncio.get_running_loop().time() < end:
        if pred():
            return
        await asyncio.sleep(0.05)
    raise AssertionError("condition not met in time")


@pytest.fixture
async def make(project):
    made = []

    def _make(key=None, **opts):
        c = create_async_client(project.url, key or project.anon, ClientOptions(persist_session=False, **opts))
        made.append(c)
        return c

    yield _make
    for c in made:
        await c.aclose()


async def test_broadcast_self_ack_and_others(make):
    a, b = make(), make()
    got_a, got_b = asyncio.Queue(), asyncio.Queue()
    ca = a.realtime.channel("room-bc", {"broadcast": {"self": True, "ack": True}}).on_broadcast("ping", got_a.put_nowait)
    cb = b.realtime.channel("room-bc").on_broadcast("*", got_b.put_nowait)
    await cb.subscribe()
    await ca.subscribe()
    assert await ca.send_broadcast("ping", {"n": 1, "text": "ü"}) is True
    m = await get(got_b)
    assert m == {"type": "broadcast", "event": "ping", "payload": {"n": 1, "text": "ü"}}
    assert (await get(got_a))["payload"]["n"] == 1
    assert await cb.send_broadcast("other", {"x": 1}) is None  # no ack on this channel
    await asyncio.sleep(0.3)
    assert got_a.empty()  # "other" has no listener on a


async def test_status_callback_and_unsubscribe(make):
    c = make()
    states = []
    ch = c.realtime.channel("room-status")
    await ch.subscribe(lambda s, e: states.append(s))
    assert ch.state == "joined" and states == ["SUBSCRIBED"]
    await ch.unsubscribe()
    assert ch.state == "closed" and states == ["SUBSCRIBED", "CLOSED"]
    await c.realtime.remove_channel(ch)
    assert c.realtime.get_channels() == []


async def test_presence_sync_join_leave(make):
    a, b = make(), make()
    sync_b, joins, leaves = asyncio.Queue(), asyncio.Queue(), asyncio.Queue()
    ca = a.realtime.channel("room-pr", {"presence": {"key": "alice"}})
    cb = b.realtime.channel("room-pr", {"presence": {"key": "bob"}})
    cb.on_presence("sync", lambda: sync_b.put_nowait(cb.presence_state()))
    cb.on_presence("join", joins.put_nowait)
    cb.on_presence("leave", leaves.put_nowait)
    await cb.subscribe()
    await ca.subscribe()
    await ca.track({"status": "online"})
    j = await get(joins)
    while j["key"] != "alice":
        j = await get(joins)
    assert j["new_presences"][0]["status"] == "online" and j["new_presences"][0]["presence_ref"]
    await eventually(lambda: "alice" in cb.presence_state())
    assert cb.presence_state()["alice"][0]["status"] == "online"
    await ca.track({"status": "away"})  # replaces the earlier state
    await eventually(lambda: cb.presence_state().get("alice", [{}])[0].get("status") == "away")
    await ca.untrack()
    lv = await get(leaves)
    assert lv["key"] == "alice"
    await eventually(lambda: "alice" not in cb.presence_state())
    assert not sync_b.empty()


async def test_postgres_changes_with_filter(make, project):
    svc = make(project.service)
    watcher = make()
    everything, only7 = asyncio.Queue(), asyncio.Queue()
    ch = (
        watcher.realtime.channel("room-pg")
        .on_postgres_changes("*", everything.put_nowait, schema="public", table="items")
        .on_postgres_changes("INSERT", only7.put_nowait, schema="public", table="items", filter="id=eq.7")
    )
    await ch.subscribe()
    await svc.from_("items").delete().gte("id", 0).execute()
    while not everything.empty():
        everything.get_nowait()
    await svc.from_("items").insert({"id": 7, "v": "seven"}).execute()
    await svc.from_("items").update({"v": "seven!"}).eq("id", 7).execute()
    await svc.from_("items").delete().eq("id", 7).execute()
    seen = [await get(everything) for _ in range(3)]
    assert [e["eventType"] for e in seen] == ["INSERT", "UPDATE", "DELETE"]
    assert seen[0]["new"] == {"id": 7, "v": "seven"} and seen[0]["table"] == "items" and seen[0]["schema"] == "public"
    assert seen[1]["new"]["v"] == "seven!" and seen[1]["old"] == {"id": 7}
    assert seen[2]["old"] == {"id": 7} and seen[2]["new"] == {}
    assert (await get(only7))["new"]["id"] == 7
    assert only7.empty()


async def test_postgres_changes_on_unpublished_table_reports_error(make):
    c = make()
    errors, status = asyncio.Queue(), []
    ch = c.realtime.channel("room-bad").on_postgres_changes("*", lambda p: None, schema="public", table="no_such_table").on_system(errors.put_nowait)
    await ch.subscribe(lambda s, e: status.append((s, str(e) if e else None)))
    msg = await get(errors)
    assert msg["status"] == "error" and msg["extension"] == "postgres_changes"
    await eventually(lambda: any(s == "CHANNEL_ERROR" for s, _ in status))


async def test_http_broadcast_without_channel(make):
    a, b = make(), make()
    q = asyncio.Queue()
    ch = b.realtime.channel("room-http").on_broadcast("note", q.put_nowait)
    await ch.subscribe()
    await a.realtime.send_broadcast("room-http", "note", {"via": "http"})
    assert (await get(q))["payload"] == {"via": "http"}
    # a channel that is not joined sends over HTTP too
    other = a.realtime.channel("room-http")
    assert await other.send_broadcast("note", {"via": "channel-http"}) is None
    assert (await get(q))["payload"] == {"via": "channel-http"}


async def test_reconnect_rejoins_and_keeps_listeners(make):
    c = make()
    c.realtime.reconnect_delays = (0.2,)
    q, status = asyncio.Queue(), []
    ch = c.realtime.channel("room-rc").on_broadcast("hi", q.put_nowait)
    await ch.subscribe(lambda s, e: status.append(s))
    await c.realtime._ws.close()  # the network breaks
    await eventually(lambda: status.count("SUBSCRIBED") == 2, timeout=15)
    assert "CHANNEL_ERROR" in status
    other = make()
    await other.realtime.send_broadcast("room-rc", "hi", {"again": True})
    assert (await get(q))["payload"] == {"again": True}


async def test_session_token_reaches_the_channel(make, project, uniq):
    c = make()
    create_user(project, f"rt-{uniq}@example.com")
    await c.auth.sign_in_with_password(email=f"rt-{uniq}@example.com", password=PASSWORD_FOR_USERS)
    ch = c.realtime.channel("room-auth")
    await ch.subscribe()
    assert c.realtime._token == (await c.auth.get_session()).access_token
    await c.auth.sign_out()
    await eventually(lambda: c.realtime._token == c._http.key)


async def test_bad_key_cannot_connect(project):
    c = create_async_client(project.url, "not-a-key", ClientOptions(persist_session=False))
    try:
        with pytest.raises(RealtimeError):
            await c.realtime.channel("x").subscribe()
    finally:
        await c.aclose()
