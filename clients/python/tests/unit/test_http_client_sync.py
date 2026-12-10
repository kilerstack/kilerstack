import asyncio
import threading

import httpx
import pytest

from kilerstack import AsyncClient, Client, ClientOptions, NetworkError, create_client

from .conftest import KEY, URL, Recorder


def test_client_validation():
    for url, key in (("", "k"), ("http://x", ""), ("ftp://x", "k"), ("not a url", "k")):
        with pytest.raises(ValueError):
            AsyncClient(url, key)
    assert AsyncClient("https://x.example.com/p/abc/", "k").url == "https://x.example.com/p/abc"


async def test_headers_and_token(client, rec):
    c = AsyncClient(URL, KEY, ClientOptions(headers={"x-app": "demo"}, http_client=httpx.AsyncClient(transport=httpx.MockTransport(rec))))
    await c.from_("t").select().execute()
    assert rec.last.headers["x-app"] == "demo" and rec.last.headers["apikey"] == KEY
    assert str(rec.last.url).startswith("https://proj.example.com/rest/v1/t?")


async def test_network_errors_and_url_redaction(rec):
    def boom(r):
        raise httpx.ConnectTimeout("slow")

    rec.handler = boom
    c = AsyncClient(URL, KEY, ClientOptions(http_client=httpx.AsyncClient(transport=httpx.MockTransport(rec))))
    with pytest.raises(NetworkError) as e:
        await c.storage.from_("b").create_signed_url("a", 1)
    assert "timed out" in str(e.value) and KEY not in str(e.value)

    def refuse(r):
        raise httpx.ConnectError("no route")

    rec.handler = refuse
    with pytest.raises(NetworkError) as e2:
        await c.from_("t").select("secret").execute()
    assert "?" not in str(e2.value) and "secret" not in str(e2.value)


def test_sync_client_blocks_and_chains():
    rec = Recorder()
    rec.handler = lambda r: httpx.Response(200, json=[{"id": 1}], headers={"content-range": "0-0/9"})
    c = create_client(URL, KEY, ClientOptions(http_client=httpx.AsyncClient(transport=httpx.MockTransport(rec)), persist_session=False))
    try:
        r = c.from_("t").select("id", count="exact").eq("a", 1).order("id").execute()
        assert r.data == [{"id": 1}] and r.count == 9
        assert c.url == URL
        assert isinstance(c, Client)
        rec.handler = lambda r: httpx.Response(200, json={"access_token": "e30.e30.s", "refresh_token": "r", "expires_in": 3600, "user": {"id": "u"}})
        assert c.auth.sign_in_with_password(email="a@example.com", password="pw").user.id == "u"
        sub = c.auth.on_auth_state_change(lambda e, s: None)
        sub.unsubscribe()
    finally:
        c.close()


def test_sync_errors_propagate_and_loop_thread_guard():
    rec = Recorder()
    rec.handler = lambda r: httpx.Response(400, json={"message": "bad", "code": "X"})
    c = create_client(URL, KEY, ClientOptions(http_client=httpx.AsyncClient(transport=httpx.MockTransport(rec)), persist_session=False))
    try:
        from kilerstack import APIError

        with pytest.raises(APIError):
            c.from_("t").select().execute()
        seen = []
        done = threading.Event()

        def cb(e, s):  # runs on the loop thread
            try:
                c.from_("t").select().execute()
            except RuntimeError as err:
                seen.append(str(err))
            done.set()

        rec.handler = lambda r: httpx.Response(200, json={"access_token": "e30.e30.s", "refresh_token": "r", "expires_in": 3600, "user": {"id": "u"}})
        c.auth.on_auth_state_change(cb)
        c.auth.sign_in_with_password(email="a@example.com", password="pw")
        assert done.wait(5) and "loop thread" in seen[0]
    finally:
        c.close()
    assert not c._runner.thread.is_alive()


def test_sync_context_manager_and_threads_do_not_leak():
    before = {t.name for t in threading.enumerate()}
    with create_client(URL, KEY, ClientOptions(persist_session=False)) as c:
        assert c.url == URL
    assert {t.name for t in threading.enumerate()} - before == set()
    asyncio.run(asyncio.sleep(0))
