import base64

import httpx
import pytest

from kilerstack import StorageError, TransformOptions

from .conftest import URL

S = f"{URL}/storage/v1"


async def test_buckets(client, rec):
    rec.handler = lambda r: httpx.Response(200, json=[{"id": "a", "name": "a", "public": True, "file_size_limit": 5, "allowed_mime_types": ["x/y"]}])
    b = (await client.storage.list_buckets(limit=2, search="a"))[0]
    assert (b.id, b.public, b.file_size_limit, b.allowed_mime_types) == ("a", True, 5, ["x/y"]) and dict(rec.last.url.params) == {"limit": "2", "search": "a"}
    rec.handler = lambda r: httpx.Response(200, json={"name": "new"})
    assert await client.storage.create_bucket("new", public=True, file_size_limit="5MB", allowed_mime_types=["image/png"]) == "new"
    assert rec.json() == {"id": "new", "name": "new", "public": True, "file_size_limit": "5MB", "allowed_mime_types": ["image/png"]}
    await client.storage.update_bucket("new", public=False)
    assert rec.last.method == "PUT" and rec.json() == {"id": "new", "name": "new", "public": False}
    await client.storage.empty_bucket("a b")
    assert str(rec.last.url) == f"{S}/bucket/a%20b/empty" and rec.last.method == "POST"
    await client.storage.delete_bucket("new")
    assert rec.last.method == "DELETE"


async def test_error_mapping(client, rec):
    rec.handler = lambda r: httpx.Response(404, json={"statusCode": "404", "error": "Bucket not found", "message": "Bucket not found"})
    with pytest.raises(StorageError) as e:
        await client.storage.get_bucket("x")
    assert e.value.status == 404 and e.value.message == "Bucket not found"
    rec.handler = lambda r: httpx.Response(502, text="gateway")
    with pytest.raises(StorageError) as e2:
        await client.storage.get_bucket("x")
    assert e2.value.status == 502


async def test_upload_headers_and_paths(client, rec):
    rec.handler = lambda r: httpx.Response(200, json={"Id": "id1", "Key": "b/dir/a b.png"})
    r = await client.storage.from_("b").upload("/dir/a b.png", b"data", upsert=True)
    req = rec.last
    assert req.method == "POST" and str(req.url) == f"{S}/object/b/dir/a%20b.png" and req.content == b"data"
    assert req.headers["x-upsert"] == "true" and req.headers["cache-control"] == "max-age=3600" and req.headers["content-type"] == "image/png"
    assert (r.path, r.id, r.full_path) == ("dir/a b.png", "id1", "b/dir/a b.png")
    await client.storage.from_("b").upload("x", "text", content_type="text/plain", cache_control="no-cache")
    assert rec.last.headers["cache-control"] == "no-cache" and rec.last.headers["x-upsert"] == "false" and rec.last.content == b"text"
    assert rec.last.headers["authorization"] == "Bearer anon-key-for-tests"
    await client.storage.from_("b").update("x", b"2")
    assert rec.last.method == "PUT"
    import io

    await client.storage.from_("b").upload("y", io.BytesIO(b"filelike"))
    assert rec.last.content == b"filelike" and rec.last.headers["content-type"] == "application/octet-stream"


async def test_download_list_move_copy_remove(client, rec):
    rec.handler = lambda r: httpx.Response(200, content=b"bytes")
    assert await client.storage.from_("b").download("p/q.png") == b"bytes" and str(rec.last.url) == f"{S}/object/authenticated/b/p/q.png"
    await client.storage.from_("b").download("p/q.png", transform=TransformOptions(width=10, height=20, resize="contain", quality=50))
    assert rec.last.url.path.endswith("/render/image/authenticated/b/p/q.png") and dict(rec.last.url.params) == {"width": "10", "height": "20", "resize": "contain", "quality": "50"}
    rec.handler = lambda r: httpx.Response(200, json=[{"name": "a.txt", "id": "1", "metadata": {"size": 3}}])
    out = await client.storage.from_("b").list("/folder/", limit=5, offset=2, sort_by={"column": "created_at", "order": "desc"}, search="a")
    assert out[0].name == "a.txt" and out[0].metadata == {"size": 3}
    assert rec.json() == {"prefix": "folder", "limit": 5, "offset": 2, "sortBy": {"column": "created_at", "order": "desc"}, "search": "a"}
    rec.handler = lambda r: httpx.Response(200, json={"message": "ok", "Key": "b2/new.txt"})
    await client.storage.from_("b").move("a.txt", "c.txt", destination_bucket="b2")
    assert rec.last.url.path == "/storage/v1/object/move" and rec.json() == {"bucketId": "b", "sourceKey": "a.txt", "destinationKey": "c.txt", "destinationBucket": "b2"}
    assert await client.storage.from_("b").copy("a.txt", "new.txt") == "b2/new.txt"
    rec.handler = lambda r: httpx.Response(200, json=[{"name": "a.txt"}])
    await client.storage.from_("b").remove(["a.txt", "/d/e.txt"])
    assert rec.last.method == "DELETE" and rec.json() == {"prefixes": ["a.txt", "d/e.txt"]}


async def test_exists(client, rec):
    rec.handler = lambda r: httpx.Response(200, json={"name": "a"})
    assert await client.storage.from_("b").exists("a")
    rec.handler = lambda r: httpx.Response(404, json={"message": "Object not found"})
    assert not await client.storage.from_("b").exists("a")
    rec.handler = lambda r: httpx.Response(500, text="x")
    with pytest.raises(StorageError):
        await client.storage.from_("b").exists("a")


def test_public_urls(client):
    f = client.storage.from_("pics")
    assert f.get_public_url("a b/c.png") == f"{S}/object/public/pics/a%20b/c.png"
    assert f.get_public_url("c.png", download=True) == f"{S}/object/public/pics/c.png?download="
    assert f.get_public_url("c.png", download="n.png") == f"{S}/object/public/pics/c.png?download=n.png"
    u = f.get_public_url("c.png", transform=TransformOptions(width=100, resize="cover"))
    assert u == f"{S}/render/image/public/pics/c.png?width=100&resize=cover"


async def test_signed_urls(client, rec):
    rec.handler = lambda r: httpx.Response(200, json={"signedURL": "/object/sign/b/a.png?token=T"})
    assert await client.storage.from_("b").create_signed_url("a.png", 60) == f"{S}/object/sign/b/a.png?token=T"
    assert rec.json() == {"expiresIn": 60}
    u = await client.storage.from_("b").create_signed_url("a.png", 60, download="my file.png")
    assert u.endswith("?token=T&download=my%20file.png")
    rec.handler = lambda r: httpx.Response(200, json={"signedURL": "/render/image/sign/b/a.png?token=T"})
    await client.storage.from_("b").create_signed_url("a.png", 60, transform=TransformOptions(width=10, height=5, resize="fill"))
    assert rec.json() == {"expiresIn": 60, "transform": {"width": 10, "height": 5, "resize": "fill"}}
    rec.handler = lambda r: httpx.Response(200, json=[{"path": "a", "signedURL": "/object/sign/b/a?token=1", "error": None}, {"path": "m", "signedURL": None, "error": "gone"}])
    many = await client.storage.from_("b").create_signed_urls(["a", "m"], 30)
    assert rec.last.url.path == "/storage/v1/object/sign/b" and rec.json() == {"expiresIn": 30, "paths": ["a", "m"]}
    assert many[0].signed_url == f"{S}/object/sign/b/a?token=1" and many[1].signed_url is None and many[1].error == "gone"


async def test_signed_upload(client, rec):
    rec.handler = lambda r: httpx.Response(200, json={"url": "/object/upload/sign/b/dir/x.txt?token=TOK%2F1"})
    up = await client.storage.from_("b").create_signed_upload_url("dir/x.txt", upsert=True)
    assert up.token == "TOK/1" and up.path == "dir/x.txt" and rec.last.headers["x-upsert"] == "true"
    rec.handler = lambda r: httpx.Response(200, json={"Key": "b/dir/x.txt", "Id": "i"})
    res = await client.storage.from_("b").upload_to_signed_url("dir/x.txt", up.token, b"hi", content_type="text/plain")
    assert rec.last.method == "PUT" and rec.last.url.params["token"] == "TOK/1" and res.full_path == "b/dir/x.txt"
    assert "authorization" not in rec.last.headers


class FakeTus:
    """A TUS server that keeps the upload in memory."""

    def __init__(self):
        self.data = b""
        self.length = 0
        self.meta = {}
        self.calls = []

    def __call__(self, r: httpx.Request) -> httpx.Response:
        self.calls.append((r.method, r.url.path, r.headers.get("upload-offset")))
        assert r.headers["tus-resumable"] == "1.0.0"
        if r.method == "POST":
            self.length = int(r.headers["upload-length"])
            for kv in r.headers["upload-metadata"].split(","):
                k, v = kv.split(" ")
                self.meta[k] = base64.b64decode(v).decode()
            return httpx.Response(201, headers={"Location": "resumable/abc"})
        if r.method == "HEAD":
            return httpx.Response(200, headers={"Upload-Offset": str(len(self.data))})
        assert r.method == "PATCH" and int(r.headers["upload-offset"]) == len(self.data)
        self.data += r.content
        return httpx.Response(204, headers={"Upload-Offset": str(len(self.data))})


async def test_tus_upload_in_chunks_and_resume(client, rec):
    tus = FakeTus()
    rec.handler = tus
    payload = bytes(range(250)) * 4  # 1000 bytes
    url = await client.storage.from_("b").upload_resumable("d/f.bin", payload, content_type="application/x-bin", upsert=True, chunk_size=300)
    assert url == f"{S}/upload/resumable/abc"
    assert tus.data == payload and tus.meta["bucketName"] == "b" and tus.meta["objectName"] == "d/f.bin" and tus.meta["contentType"] == "application/x-bin"
    assert tus.meta["cacheControl"] == "max-age=3600"
    assert [c[2] for c in tus.calls if c[0] == "PATCH"] == ["0", "300", "600", "900"]
    assert rec.requests[0].headers["x-upsert"] == "true"
    # resume: the server has 500 bytes, the helper asks with HEAD and sends the rest
    tus2 = FakeTus()
    tus2.data = payload[:500]
    rec.handler = tus2
    await client.storage.from_("b").upload_resumable("d/f.bin", payload, upload_url=url, chunk_size=300)
    assert tus2.data == payload and [c[0] for c in tus2.calls] == ["HEAD", "PATCH", "PATCH"]


async def test_tus_file_object_and_error(client, rec):
    import io

    tus = FakeTus()
    rec.handler = tus
    await client.storage.from_("b").upload_resumable("f", io.BytesIO(b"abcdef"), chunk_size=4)
    assert tus.data == b"abcdef"
    rec.handler = lambda r: httpx.Response(403, json={"message": "denied"})
    with pytest.raises(StorageError) as e:
        await client.storage.from_("b").upload_resumable("f", b"x")
    assert e.value.status == 403
