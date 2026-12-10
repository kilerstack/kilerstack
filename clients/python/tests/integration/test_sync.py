"""The blocking client against a real server."""

import queue

import pytest

from kilerstack import APIError, ClientOptions, create_client

from .conftest import PASSWORD_FOR_USERS, create_user

pytestmark = [pytest.mark.integration]


@pytest.fixture
def client(project):
    c = create_client(project.url, project.anon, ClientOptions(persist_session=False))
    yield c
    c.close()


def test_auth_rest_storage_functions(client, project, uniq):
    create_user(project, f"sy-{uniq}@example.com")
    r = client.auth.sign_in_with_password(email=f"sy-{uniq}@example.com", password=PASSWORD_FOR_USERS)
    assert r.session and r.user.email == f"sy-{uniq}@example.com"
    assert client.auth.get_user().user.id == r.user.id
    row = client.from_("todos").insert({"title": f"sync-{uniq}"}).execute().data[0]
    assert row["title"] == f"sync-{uniq}"
    got = client.from_("todos").select("title").eq("id", row["id"]).single().execute()
    assert got.data == {"title": f"sync-{uniq}"}
    with pytest.raises(APIError):
        client.from_("nope").select("*").execute()
    assert client.functions.invoke("hello", body={"name": "sync"}).data["hello"] == "sync"
    svc = create_client(project.url, project.service, ClientOptions(persist_session=False))
    try:
        svc.storage.create_bucket(f"s-{uniq}")
        f = svc.storage.from_(f"s-{uniq}")
        f.upload("a.txt", b"sync file", content_type="text/plain")
        assert f.download("a.txt") == b"sync file"
        svc.storage.empty_bucket(f"s-{uniq}")
        svc.storage.delete_bucket(f"s-{uniq}")
    finally:
        svc.close()
    client.auth.sign_out()
    assert client.auth.get_session() is None


def test_realtime_callbacks_on_the_loop_thread(client, project):
    q: queue.Queue = queue.Queue()
    a = client.realtime.channel("sync-room", {"broadcast": {"self": True}}).on_broadcast("ping", q.put)
    a.subscribe()
    a.send_broadcast("ping", {"n": 1})
    assert q.get(timeout=8)["payload"] == {"n": 1}
    a.unsubscribe()


def test_context_manager(project):
    with create_client(project.url, project.anon) as c:
        assert c.from_("todos").select("id").limit(1).execute().data is not None
