import httpx
import pytest

from kilerstack import APIError, AsyncClient, ClientOptions
from kilerstack.rest import _clean_columns, _item

from .conftest import KEY, URL


def build(b):
    m, url, params, headers, body = b.build()
    return m, url, params, headers, body


def test_select_and_filters(client):
    q = client.from_("t").select("id, name , owner(id , name)").eq("a", 1).neq("b", "x y").gt("c", 3).gte("d", 4).lt("e", 5).lte("f", 6)
    q.like("g", "a%").ilike("h", "B%").is_("i", None).is_("j", True).in_("k", [1, "two", "th,ree", 'q"uote', "a b"]).contains("l", ["x", "y"])
    q.contained_by("m", {"a": 1}).overlaps("n", [1, 2]).not_("o", "eq", False).or_("p.eq.1,q.eq.2").match({"r": None, "s": "v"})
    q.text_search("u", "cat & dog", config="english", type="websearch").filter("v", "adj", "[1,2)")
    m, url, params, headers, body = build(q)
    assert (m, url, body) == ("GET", "https://proj.example.com/rest/v1/t", None)
    assert ("select", "id,name,owner(id,name)") in params
    got = dict(params)
    assert got["a"] == "eq.1" and got["b"] == "neq.x y" and got["c"] == "gt.3" and got["f"] == "lte.6"
    assert got["i"] == "is.null" and got["j"] == "is.true"
    assert got["k"] == 'in.(1,two,"th,ree","q\\"uote","a b")'
    assert got["l"] == "cs.{x,y}" and got["m"] == 'cd.{"a":1}' and got["n"] == "ov.{1,2}"
    assert got["o"] == "not.eq.false" and got["or"] == "(p.eq.1,q.eq.2)"
    assert got["r"] == "eq.null" and got["s"] == "eq.v"
    assert got["u"] == "wfts(english).cat & dog" and got["v"] == "adj.[1,2)"
    assert headers == {}


def test_same_column_twice_and_not_in():
    from kilerstack.rest import QueryBuilder

    class H: ...

    b = QueryBuilder(H(), "http://x/t", schema=None, raise_on_error=True)  # type: ignore[arg-type]
    b.gte("age", 18).lt("age", 65).not_("id", "in", [1, 2]).not_("tags", "cs", ["a"])
    params = build(b)[2]
    assert [p for p in params if p[0] == "age"] == [("age", "gte.18"), ("age", "lt.65")]
    assert ("id", "not.in.(1,2)") in params and ("tags", "not.cs.{a}") in params


def test_order_limit_range(client):
    q = client.from_("t").select().order("a").order("b", desc=True, nulls_first=True).order("c", referenced_table="rel").limit(5).limit(7, referenced_table="rel")
    params = build(q)[2]
    assert ("order", "a.asc,b.desc.nullsfirst") in params and ("rel.order", "c.asc") in params
    assert ("limit", "5") in params and ("rel.limit", "7") in params
    r = build(client.from_("t").select().range(10, 19))[2]
    assert ("offset", "10") in r and ("limit", "10") in r
    r2 = build(client.from_("t").select().limit(3).range(0, 1))[2]
    assert [p for p in r2 if p[0] == "limit"] == [("limit", "2")]


def test_modes_and_prefer(client):
    ins = build(client.from_("t").insert({"a": 1}, count="exact"))
    assert ins[0] == "POST" and ins[3]["Prefer"] == "return=representation,count=exact" and ins[4] == {"a": 1}
    assert build(client.from_("t").insert({"a": 1}, returning="minimal", default_to_null=False))[3]["Prefer"] == "return=minimal,missing=default"
    rows = build(client.from_("t").insert([{"a": 1}, {"b": 2}]))
    assert ("columns", '"a","b"') in rows[2]
    assert not [p for p in build(client.from_("t").insert([{"a": 1}, {"a": 2}]))[2] if p[0] == "columns"]
    up = build(client.from_("t").upsert({"a": 1}, on_conflict="a", ignore_duplicates=True))
    assert up[3]["Prefer"] == "return=representation,resolution=ignore-duplicates" and ("on_conflict", "a") in up[2]
    assert build(client.from_("t").upsert({"a": 1}))[3]["Prefer"].endswith("resolution=merge-duplicates")
    u = build(client.from_("t").update({"a": 1}).eq("id", 1).select("id"))
    assert u[0] == "PATCH" and ("select", "id") in u[2] and u[3]["Prefer"] == "return=representation"
    d = build(client.from_("t").delete(returning="minimal").eq("id", 1))
    assert d[0] == "DELETE" and d[3]["Prefer"] == "return=minimal"
    h = build(client.from_("t").select("*", count="planned", head=True))
    assert h[0] == "HEAD" and h[3]["Prefer"] == "count=planned"
    assert build(client.from_("t").select().single())[3]["Accept"] == "application/vnd.pgrst.object+json"
    assert build(client.from_("t").select().csv())[3]["Accept"] == "text/csv"


def test_schema_headers(client):
    assert build(client.schema("other").from_("t").select())[3]["Accept-Profile"] == "other"
    assert build(client.schema("other").from_("t").insert({"a": 1}))[3]["Content-Profile"] == "other"
    c = AsyncClient("https://x.example.com", "k", ClientOptions(schema="app"))
    assert build(c.from_("t").select())[3]["Accept-Profile"] == "app"
    assert "Accept-Profile" not in build(client.from_("t").select())[3]


def test_rpc_building(client):
    post = build(client.rpc("f", {"a": 1, "b": [1, 2]}))
    assert post[0] == "POST" and post[1].endswith("/rest/v1/rpc/f") and post[4] == {"a": 1, "b": [1, 2]}
    get = build(client.rpc("f", {"a": 1, "b": [1, "x y"], "c": None}, get=True))
    assert get[0] == "GET" and dict(get[2]) == {"a": "1", "b": '{1,"x y"}', "c": "null"}
    assert build(client.rpc("f", head=True, count="exact"))[0] == "HEAD"
    assert build(client.rpc("f"))[4] == {}


def test_helpers():
    assert _clean_columns('a, "b c" , d( e )') == 'a,"b c",d(e)'
    assert _item("plain") == "plain" and _item("a,b") == '"a,b"' and _item("") == '""' and _item(True) == "true" and _item(None) == "null"


async def test_execute_results(client, rec):
    rec.handler = lambda r: httpx.Response(200, json=[{"id": 1}], headers={"content-range": "0-0/42"})
    r = await client.from_("t").select("*", count="exact").execute()
    assert r.data == [{"id": 1}] and r.count == 42
    assert rec.last.headers["apikey"] == "anon-key-for-tests" and rec.last.headers["authorization"] == "Bearer anon-key-for-tests"
    assert rec.last.headers["x-client-info"].startswith("kilerstack-py/")
    rec.handler = lambda r: httpx.Response(200, json=[{"id": 1}], headers={"content-range": "0-0/*"})
    assert (await client.from_("t").select().execute()).count is None
    rec.handler = lambda r: httpx.Response(204)
    assert (await client.from_("t").update({"a": 1}).eq("id", 1).execute()).data is None
    rec.handler = lambda r: httpx.Response(200, text="a,b\n1,2\n", headers={"content-type": "text/csv"})
    assert (await client.from_("t").select().csv().execute()).data == "a,b\n1,2\n"
    rec.handler = lambda r: httpx.Response(200, json=[])
    assert (await client.from_("t").select().maybe_single().execute()).data is None
    rec.handler = lambda r: httpx.Response(200, json=[{"id": 1}])
    assert (await client.from_("t").select().maybe_single().execute()).data == {"id": 1}
    rec.handler = lambda r: httpx.Response(200, json=[{"id": 1}, {"id": 2}])
    with pytest.raises(APIError) as e:
        await client.from_("t").select().maybe_single().execute()
    assert e.value.code == "PGRST116"
    sent = []
    rec.handler = lambda r: (sent.append(r.content), httpx.Response(201, json=[]))[1]
    import datetime
    import uuid

    await client.from_("t").insert({"when": datetime.datetime(2026, 1, 2, 3, 4, 5), "id": uuid.UUID(int=1), "s": {1, 2}}).execute()
    assert b'"when":"2026-01-02T03:04:05"' in sent[0] and b"00000000-0000-0000-0000-000000000001" in sent[0]


async def test_errors(client, rec, ):
    rec.handler = lambda r: httpx.Response(400, json={"message": "bad", "code": "22P02", "details": "d", "hint": "h"})
    with pytest.raises(APIError) as e:
        await client.from_("t").select().execute()
    assert (e.value.message, e.value.code, e.value.details, e.value.hint, e.value.status) == ("bad", "22P02", "d", "h", 400)
    assert e.value.to_dict() == {"message": "bad", "code": "22P02", "details": "d", "hint": "h"}
    rec.handler = lambda r: httpx.Response(502, text="Bad gateway")
    with pytest.raises(APIError) as e2:
        await client.from_("t").select().execute()
    assert e2.value.message == "Bad gateway" and e2.value.status == 502
    c = AsyncClient(URL, KEY, ClientOptions(raise_on_error=False, http_client=httpx.AsyncClient(transport=httpx.MockTransport(rec))))
    rec.handler = lambda r: httpx.Response(404, json={"message": "nope", "code": "PGRST205"})
    res = await c.from_("t").select().execute()
    assert res.data is None and res.error and res.error.code == "PGRST205"
