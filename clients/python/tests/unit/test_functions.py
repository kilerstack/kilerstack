import httpx
import pytest

from kilerstack import FunctionsFetchError, FunctionsHttpError, FunctionsRelayError


async def test_json_body_and_response(client, rec):
    rec.handler = lambda r: httpx.Response(200, json={"ok": 1}, headers={"content-type": "application/json; charset=utf-8"})
    r = await client.functions.invoke("hello", body={"a": [1, "é"]}, headers={"x-extra": "1"})
    assert r.data == {"ok": 1} and r.status_code == 200
    req = rec.last
    assert str(req.url) == "https://proj.example.com/functions/v1/hello" and req.method == "POST"
    assert req.headers["content-type"] == "application/json" and req.headers["x-extra"] == "1"
    assert req.headers["authorization"] == "Bearer anon-key-for-tests"
    assert rec.json() == {"a": [1, "é"]}


async def test_text_binary_get_and_overrides(client, rec):
    rec.handler = lambda r: httpx.Response(200, text="hi", headers={"content-type": "text/plain"})
    assert (await client.functions.invoke("f", body="raw text")).data == "hi"
    assert rec.last.headers["content-type"] == "text/plain" and rec.last.content == b"raw text"
    rec.handler = lambda r: httpx.Response(200, content=b"\x00\x01", headers={"content-type": "image/png"})
    assert (await client.functions.invoke("f", body=b"\xff")).data == b"\x00\x01"
    assert rec.last.headers["content-type"] == "application/octet-stream"
    await client.functions.invoke("f", body="{}", headers={"Content-Type": "application/json"})
    assert rec.last.headers["content-type"] == "application/json"
    await client.functions.invoke("f", method="get")
    assert rec.last.method == "GET" and rec.last.content == b""
    rec.handler = lambda r: httpx.Response(200)
    assert (await client.functions.invoke("f/sub/path")).data is None


async def test_errors(client, rec):
    rec.handler = lambda r: httpx.Response(418, json={"error": "teapot"})
    with pytest.raises(FunctionsHttpError) as e:
        await client.functions.invoke("f")
    assert e.value.status == 418 and e.value.body == {"error": "teapot"} and str(e.value) == "teapot"
    rec.handler = lambda r: httpx.Response(500, text="oops", headers={"content-type": "text/plain"})
    with pytest.raises(FunctionsHttpError) as e2:
        await client.functions.invoke("f")
    assert e2.value.body == "oops"
    rec.handler = lambda r: httpx.Response(503, json={"msg": "no worker"}, headers={"x-relay-error": "true"})
    with pytest.raises(FunctionsRelayError) as e3:
        await client.functions.invoke("f")
    assert e3.value.status == 503

    def boom(r):
        raise httpx.ConnectError("refused")

    rec.handler = boom
    with pytest.raises(FunctionsFetchError):
        await client.functions.invoke("f")
