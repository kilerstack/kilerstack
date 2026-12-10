"""Integration tests run against a real local kilerstack server.

Start one first, then set:

    KILERSTACK_TEST_ORIGIN=http://127.0.0.1:57200
    KILERSTACK_TEST_ADMIN_PASSWORD=...

The fixtures create a temporary project and delete it at the end.
"""

from __future__ import annotations

import io
import os
import tarfile
import time
import uuid
from dataclasses import dataclass

import httpx
import pytest

ORIGIN = os.environ.get("KILERSTACK_TEST_ORIGIN", "").rstrip("/")
PASSWORD = os.environ.get("KILERSTACK_TEST_ADMIN_PASSWORD", "")

SCHEMA_SQL = """
create table public.todos (
  id bigint generated always as identity primary key,
  title text not null,
  done boolean not null default false,
  owner uuid default auth.uid(),
  tags text[] not null default '{}',
  meta jsonb not null default '{}',
  note text,
  created_at timestamptz not null default now()
);
alter table public.todos enable row level security;
create policy todos_owner on public.todos for all to authenticated using (owner = auth.uid()) with check (owner = auth.uid());
create policy todos_read_anon on public.todos for select to anon using (true);
grant all on public.todos to anon, authenticated, service_role;

create function public.add_numbers(a int, b int) returns int language sql immutable as 'select a + b';
create function public.list_titles() returns setof text language sql stable as 'select title from public.todos order by id';
grant execute on all functions in schema public to anon, authenticated, service_role;

create table public.items (id int primary key, v text);
grant all on public.items to anon, authenticated, service_role;
alter publication supabase_realtime add table public.items;

create schema other;
create table other.notes (id int primary key, body text);
grant usage on schema other to anon, authenticated, service_role;
grant all on other.notes to anon, authenticated, service_role;

insert into storage.buckets (id, name, public) values ('pub-seed', 'pub-seed', true) on conflict do nothing;
create policy "auth uploads" on storage.objects for all to authenticated using (bucket_id = 'priv') with check (bucket_id = 'priv');
"""

HELLO_FN = """
Deno.serve(async (req) => {
  const url = new URL(req.url)
  if (url.pathname.endsWith('/boom')) return new Response(JSON.stringify({ error: 'boom' }), { status: 500, headers: { 'content-type': 'application/json' } })
  if (url.pathname.endsWith('/text')) return new Response('plain words', { headers: { 'content-type': 'text/plain' } })
  if (url.pathname.endsWith('/bin')) return new Response(new Uint8Array([1, 2, 3, 250]), { headers: { 'content-type': 'application/octet-stream' } })
  let body = null
  try { body = await req.json() } catch (_) {}
  return new Response(JSON.stringify({ hello: body?.name ?? 'world', method: req.method, auth: !!req.headers.get('authorization') }), { headers: { 'content-type': 'application/json' } })
})
"""


@dataclass
class Project:
    ref: str
    url: str
    anon: str
    service: str


def pytest_collection_modifyitems(config: pytest.Config, items: list[pytest.Item]) -> None:
    if ORIGIN and PASSWORD:
        return
    skip = pytest.mark.skip(reason="set KILERSTACK_TEST_ORIGIN and KILERSTACK_TEST_ADMIN_PASSWORD")
    for item in items:
        if "integration" in str(item.fspath):
            item.add_marker(skip)


class Admin:
    def __init__(self) -> None:
        self.c = httpx.Client(base_url=ORIGIN, timeout=120)
        r = self.c.post("/api/admin/login", json={"password": PASSWORD})
        r.raise_for_status()
        self.csrf = r.json()["csrf_token"]

    def req(self, method: str, path: str, **kw: object) -> httpx.Response:
        h = dict(kw.pop("headers", {}) or {})  # type: ignore[arg-type]
        h["x-csrf-token"] = self.csrf
        return self.c.request(method, f"/api/admin{path}", headers=h, **kw)  # type: ignore[arg-type]


@pytest.fixture(scope="session")
def admin() -> Admin:
    return Admin()


@pytest.fixture(scope="session")
def project(admin: Admin):  # type: ignore[no-untyped-def]
    name = f"pyclient-{int(time.time())}"
    r = admin.req("POST", "/projects?wait=true", json={"name": name})
    assert r.status_code == 201, r.text
    ref = r.json()["ref"]
    k = admin.req("GET", f"/projects/{ref}/keys?secret=true").json()
    p = Project(ref=ref, url=f"{ORIGIN}/p/{ref}", anon=k["anon_key"], service=k["service_role_key"])
    r = admin.req("POST", f"/projects/{ref}/db/push", json={"files": [{"name": "20260101000000_schema.sql", "sql": SCHEMA_SQL}]})
    assert r.status_code == 200, r.text
    # one function
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as tf:
        data = HELLO_FN.encode()
        info = tarfile.TarInfo("hello/index.ts")
        info.size = len(data)
        tf.addfile(info, io.BytesIO(data))
    r = admin.req("POST", f"/projects/{ref}/functions?no_verify_jwt=hello", content=buf.getvalue(), headers={"content-type": "application/gzip"})
    assert r.status_code in (200, 201), r.text
    r = admin.req("PUT", f"/projects/{ref}/env/rest", json={"set": {"PGRST_DB_SCHEMAS": "public,other"}})
    assert r.status_code == 204, r.text
    deadline = time.time() + 60
    while time.time() < deadline:  # PostgREST restarts once; wait until it serves the new schema
        try:
            q = httpx.get(f"{p.url}/rest/v1/notes?select=id", headers={"apikey": p.service, "Accept-Profile": "other"}, timeout=5)
            if q.status_code == 200:
                break
        except httpx.HTTPError:
            pass
        time.sleep(1)
    yield p
    admin.req("DELETE", f"/projects/{ref}?confirm={ref}")


@pytest.fixture
def uniq() -> str:
    return uuid.uuid4().hex[:10]


PASSWORD_FOR_USERS = "Passw0rd!pytest-1"


def create_user(project: Project, email: str) -> str:
    """Create a confirmed user through the admin API of the project (the sign-up limit of the gateway is 10 a minute)."""
    r = httpx.post(
        f"{project.url}/auth/v1/admin/users",
        headers={"apikey": project.service, "Authorization": f"Bearer {project.service}"},
        json={"email": email, "password": PASSWORD_FOR_USERS, "email_confirm": True},
        timeout=30,
    )
    assert r.status_code == 200, r.text
    return PASSWORD_FOR_USERS
