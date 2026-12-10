import pytest

from kilerstack import APIError, ClientOptions, create_async_client

from .conftest import PASSWORD_FOR_USERS, create_user

pytestmark = [pytest.mark.integration]


@pytest.fixture
async def service(project):
    c = create_async_client(project.url, project.service, ClientOptions(persist_session=False))
    await c.from_("todos").delete().gte("id", 0).execute()
    yield c
    await c.aclose()


async def test_insert_select_filters_order_range(service):
    t = service.from_("todos")
    ins = await t.insert(
        [
            {"title": "alpha", "tags": ["a", "b"], "meta": {"k": 1}, "note": None},
            {"title": "beta", "done": True, "tags": ["b"], "meta": {"k": 2}},
            {"title": "gamma, with comma", "tags": [], "meta": {"k": 3}},
            {"title": "delta (x)", "note": "n"},
        ],
        default_to_null=False,
    ).execute()
    assert [r["title"] for r in ins.data] == ["alpha", "beta", "gamma, with comma", "delta (x)"]
    q = lambda: service.from_("todos").select("title")  # noqa: E731
    assert [r["title"] for r in (await q().eq("done", True).execute()).data] == ["beta"]
    assert len((await q().neq("done", True).execute()).data) == 3
    assert {r["title"] for r in (await q().in_("title", ["alpha", "gamma, with comma", "delta (x)"]).execute()).data} == {"alpha", "gamma, with comma", "delta (x)"}
    assert [r["title"] for r in (await q().is_("note", None).order("id").execute()).data][:1] == ["alpha"]
    assert [r["title"] for r in (await q().like("title", "al%").execute()).data] == ["alpha"]
    assert [r["title"] for r in (await q().ilike("title", "BET%").execute()).data] == ["beta"]
    assert [r["title"] for r in (await q().contains("tags", ["b"]).order("id").execute()).data] == ["alpha", "beta"]
    assert [r["title"] for r in (await q().contained_by("tags", ["a", "b", "c"]).order("id").execute()).data] == ["alpha", "beta", "gamma, with comma", "delta (x)"]
    assert [r["title"] for r in (await q().overlaps("tags", ["a", "z"]).execute()).data] == ["alpha"]
    assert [r["title"] for r in (await q().contains("meta", {"k": 2}).execute()).data] == ["beta"]
    assert [r["title"] for r in (await q().or_("title.eq.alpha,done.eq.true").order("id").execute()).data] == ["alpha", "beta"]
    assert [r["title"] for r in (await q().not_("title", "eq", "alpha").order("id").limit(1).execute()).data] == ["beta"]
    assert [r["title"] for r in (await q().not_("title", "in", ["alpha", "beta"]).order("id").execute()).data] == ["gamma, with comma", "delta (x)"]
    assert [r["title"] for r in (await q().match({"done": False, "title": "alpha"}).execute()).data] == ["alpha"]
    assert [r["title"] for r in (await q().gt("id", 0).lt("id", 10**9).gte("id", 0).lte("id", 10**9).order("title", desc=True).range(1, 2).execute()).data] == ["delta (x)", "beta"]
    assert [r["title"] for r in (await q().text_search("title", "alpha", config="english", type="plain").execute()).data] == ["alpha"]


async def test_count_head_single_maybe_csv(service):
    await service.from_("todos").insert([{"title": "one"}, {"title": "two"}]).execute()
    r = await service.from_("todos").select("*", count="exact").limit(1).execute()
    assert r.count == 2 and len(r.data) == 1
    h = await service.from_("todos").select("*", count="exact", head=True).execute()
    assert h.data is None and h.count == 2
    one = await service.from_("todos").select("title").eq("title", "one").single().execute()
    assert one.data == {"title": "one"}
    with pytest.raises(APIError) as e:
        await service.from_("todos").select("*").single().execute()
    assert e.value.code == "PGRST116" and e.value.status == 406
    assert (await service.from_("todos").select("*").eq("title", "nope").maybe_single().execute()).data is None
    assert (await service.from_("todos").select("title").eq("title", "two").maybe_single().execute()).data == {"title": "two"}
    with pytest.raises(APIError):
        await service.from_("todos").select("*").maybe_single().execute()
    csv = await service.from_("todos").select("title").order("title").csv().execute()
    assert csv.data.splitlines() == ["title", "one", "two"]


async def test_update_upsert_delete_and_returning(service):
    ins = (await service.from_("todos").insert({"title": "u1"}).execute()).data[0]
    up = await service.from_("todos").update({"done": True}).eq("id", ins["id"]).select("id,done").execute()
    assert up.data == [{"id": ins["id"], "done": True}]
    mn = await service.from_("todos").update({"note": "m"}, returning="minimal").eq("id", ins["id"]).execute()
    assert mn.data is None
    d = await service.from_("todos").delete(count="exact").eq("id", ins["id"]).execute()
    assert d.count == 1 and d.data[0]["title"] == "u1"


async def test_upsert_on_conflict_ignore_duplicates(service):
    await service.from_("items").delete().gte("id", 0).execute()
    await service.from_("items").insert({"id": 1, "v": "a"}).execute()
    await service.from_("items").upsert({"id": 1, "v": "b"}, on_conflict="id").execute()
    assert (await service.from_("items").select("v").eq("id", 1).single().execute()).data == {"v": "b"}
    await service.from_("items").upsert([{"id": 1, "v": "c"}, {"id": 2, "v": "d"}], on_conflict="id", ignore_duplicates=True).execute()
    got = (await service.from_("items").select("id,v").order("id").execute()).data
    assert got == [{"id": 1, "v": "b"}, {"id": 2, "v": "d"}]
    # rows with different keys: the client sends ?columns=
    await service.from_("items").insert([{"id": 3, "v": "x"}, {"id": 4}]).execute()
    assert (await service.from_("items").select("v").eq("id", 4).single().execute()).data == {"v": None}


async def test_rpc_schema_and_errors(service, project):
    assert (await service.rpc("add_numbers", {"a": 2, "b": 3}).execute()).data == 5
    assert (await service.rpc("add_numbers", {"a": 2, "b": 4}, get=True).execute()).data == 6
    await service.from_("todos").insert([{"title": "t1"}, {"title": "t2"}]).execute()
    assert (await service.rpc("list_titles").execute()).data == ["t1", "t2"]
    assert (await service.rpc("list_titles").limit(1).execute()).data == ["t1"]
    h = await service.rpc("list_titles", head=True, count="exact").execute()
    assert h.count == 2
    await service.schema("other").from_("notes").insert({"id": 1, "body": "hi"}).execute()
    assert (await service.schema("other").from_("notes").select("body").execute()).data == [{"body": "hi"}]
    with pytest.raises(APIError) as e:
        await service.from_("no_such_table").select("*").execute()
    assert e.value.code in ("PGRST205", "42P01") and e.value.status == 404
    with pytest.raises(APIError) as e2:
        await service.from_("todos").insert({"title": None}).execute()
    assert e2.value.code == "23502"


async def test_raise_on_error_false(project):
    c = create_async_client(project.url, project.service, ClientOptions(raise_on_error=False, persist_session=False))
    try:
        r = await c.from_("no_such_table").select("*").execute()
        assert r.data is None and r.error and r.error.status == 404
    finally:
        await c.aclose()


async def test_rls_follows_the_signed_in_user(project, service, uniq):
    a = create_async_client(project.url, project.anon, ClientOptions(persist_session=False))
    b = create_async_client(project.url, project.anon, ClientOptions(persist_session=False))
    try:
        for who, c in (("a", a), ("b", b)):
            create_user(project, f"{who}-{uniq}@example.com")
            await c.auth.sign_in_with_password(email=f"{who}-{uniq}@example.com", password=PASSWORD_FOR_USERS)
        await a.from_("todos").insert({"title": f"mine-{uniq}"}).execute()
        assert [r["title"] for r in (await a.from_("todos").select("title").like("title", f"mine-{uniq}").execute()).data] == [f"mine-{uniq}"]
        # b is signed in: only its own rows pass the policy, anon read does not apply to the authenticated role
        assert (await b.from_("todos").select("title").like("title", f"mine-{uniq}").execute()).data == []
        with pytest.raises(APIError):
            await b.from_("todos").insert({"title": "x", "owner": "00000000-0000-0000-0000-000000000000"}).execute()
    finally:
        await a.aclose()
        await b.aclose()
