import pytest

from kilerstack import (
    ClientOptions,
    FunctionsFetchError,
    FunctionsHttpError,
    create_async_client,
)

pytestmark = [pytest.mark.integration]


@pytest.fixture
async def client(project):
    c = create_async_client(project.url, project.anon, ClientOptions(persist_session=False))
    yield c
    await c.aclose()


async def test_invoke_json_text_binary(client):
    r = await client.functions.invoke("hello", body={"name": "py"})
    assert r.status_code == 200 and r.data == {"hello": "py", "method": "POST", "auth": True}
    assert (await client.functions.invoke("hello", method="GET")).data["method"] == "GET"
    t = await client.functions.invoke("hello/text", method="GET")
    assert t.data == "plain words"
    b = await client.functions.invoke("hello/bin", method="GET")
    assert b.data == bytes([1, 2, 3, 250])


async def test_http_error_and_missing_function(client):
    with pytest.raises(FunctionsHttpError) as e:
        await client.functions.invoke("hello/boom")
    assert e.value.status == 500 and e.value.body == {"error": "boom"} and str(e.value) == "boom"
    with pytest.raises(FunctionsHttpError) as e2:
        await client.functions.invoke("does-not-exist")
    assert e2.value.status == 404


async def test_fetch_error(project):
    c = create_async_client("http://127.0.0.1:9/p/none", project.anon, ClientOptions(persist_session=False))
    try:
        with pytest.raises(FunctionsFetchError):
            await c.functions.invoke("hello")
    finally:
        await c.aclose()
