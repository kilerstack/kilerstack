import io
import struct
import zlib

import httpx
import pytest

from kilerstack import (
    ClientOptions,
    StorageError,
    TransformOptions,
    create_async_client,
)

from .conftest import PASSWORD_FOR_USERS, create_user

pytestmark = [pytest.mark.integration]


def png(w: int, h: int) -> bytes:
    rows = []
    for y in range(h):
        rows.append(b"\x00" + b"".join(bytes([(x * 4) % 256, (y * 4) % 256, 200]) for x in range(w)))
    raw = b"".join(rows)

    def chunk(t: bytes, d: bytes) -> bytes:
        c = struct.pack(">I", len(d)) + t + d
        return c + struct.pack(">I", zlib.crc32(t + d) & 0xFFFFFFFF)

    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b"")


def png_size(b: bytes) -> tuple[int, int]:
    return struct.unpack(">II", b[16:24])


@pytest.fixture
async def service(project):
    c = create_async_client(project.url, project.service, ClientOptions(persist_session=False))
    yield c
    await c.aclose()


async def test_bucket_lifecycle(service, uniq):
    s = service.storage
    bid = f"b-{uniq}"
    assert await s.create_bucket(bid, public=True, file_size_limit=1024 * 1024, allowed_mime_types=["image/png", "text/plain"]) == bid
    b = await s.get_bucket(bid)
    assert b.public and b.file_size_limit == 1024 * 1024 and b.allowed_mime_types == ["image/png", "text/plain"]
    assert bid in [x.id for x in await s.list_buckets()]
    await s.update_bucket(bid, public=False)
    assert not (await s.get_bucket(bid)).public
    await s.from_(bid).upload("a.txt", b"hi", content_type="text/plain")
    with pytest.raises(StorageError):
        await s.delete_bucket(bid)  # not empty
    await s.empty_bucket(bid)
    await s.delete_bucket(bid)
    with pytest.raises(StorageError) as e:
        await s.get_bucket(bid)
    assert e.value.status == 404


async def test_files_roundtrip(service, uniq):
    bid = f"f-{uniq}"
    await service.storage.create_bucket(bid)
    f = service.storage.from_(bid)
    r = await f.upload("dir/one.txt", b"hello", content_type="text/plain")
    assert r.path == "dir/one.txt" and r.full_path == f"{bid}/dir/one.txt" and r.id
    with pytest.raises(StorageError) as e:
        await f.upload("dir/one.txt", b"again", content_type="text/plain")
    assert e.value.status in (400, 409)
    await f.upload("dir/one.txt", b"again", content_type="text/plain", upsert=True)
    assert await f.download("dir/one.txt") == b"again"
    await f.update("dir/one.txt", b"third", content_type="text/plain")
    assert await f.download("dir/one.txt") == b"third"
    await f.upload("dir/två ü.txt", io.BytesIO(b"utf"), content_type="text/plain")
    assert await f.download("dir/två ü.txt") == b"utf"
    names = {o.name for o in await f.list("dir")}
    assert names == {"one.txt", "två ü.txt"}
    assert [o.name for o in await f.list("dir", search="one")] == ["one.txt"]
    first = [o.name for o in await f.list("dir", limit=1, sort_by={"column": "name", "order": "asc"})]
    last = [o.name for o in await f.list("dir", limit=1, sort_by={"column": "name", "order": "desc"})]
    assert len(first) == len(last) == 1 and first != last
    assert [o.name for o in await f.list("")] == ["dir"]
    assert await f.exists("dir/one.txt") and not await f.exists("dir/none.txt")
    await f.move("dir/one.txt", "dir/two.txt")
    assert await f.copy("dir/two.txt", "dir/three.txt") == f"{bid}/dir/three.txt"
    assert {o.name for o in await f.list("dir")} == {"three.txt", "two.txt", "två ü.txt"}
    gone = await f.remove(["dir/two.txt", "dir/three.txt"])
    assert {o.name for o in gone} == {"dir/two.txt", "dir/three.txt"}
    with pytest.raises(StorageError) as e:
        await f.download("dir/two.txt")
    assert e.value.status == 404
    await service.storage.empty_bucket(bid)
    await service.storage.delete_bucket(bid)


async def test_limits_and_mime(service, uniq):
    bid = f"l-{uniq}"
    await service.storage.create_bucket(bid, file_size_limit=10, allowed_mime_types=["text/plain"])
    f = service.storage.from_(bid)
    with pytest.raises(StorageError):
        await f.upload("big.txt", b"x" * 100, content_type="text/plain")
    with pytest.raises(StorageError):
        await f.upload("a.png", b"x", content_type="image/png")
    await f.upload("ok.txt", b"small", content_type="text/plain")
    await service.storage.empty_bucket(bid)
    await service.storage.delete_bucket(bid)


async def test_public_and_signed_urls(service, uniq):
    bid = f"p-{uniq}"
    await service.storage.create_bucket(bid, public=True)
    f = service.storage.from_(bid)
    await f.upload("a.txt", b"public text", content_type="text/plain")
    pub = f.get_public_url("a.txt")
    assert pub == f"{service.url}/storage/v1/object/public/{bid}/a.txt"
    async with httpx.AsyncClient() as h:
        assert (await h.get(pub)).content == b"public text"  # no key at all
        assert "download=x.txt" in f.get_public_url("a.txt", download="x.txt")
        signed = await f.create_signed_url("a.txt", 60, download="out.txt")
        r = await h.get(signed)
        assert r.status_code == 200 and r.content == b"public text" and "out.txt" in r.headers.get("content-disposition", "")
        many = await f.create_signed_urls(["a.txt", "missing.txt"], 60)
        assert many[0].signed_url and many[0].error is None
        assert many[1].signed_url is None and many[1].error
        up = await f.create_signed_upload_url("signed/up.txt")
        assert up.token and up.path == "signed/up.txt"
    res = await f.upload_to_signed_url("signed/up.txt", up.token, b"via token", content_type="text/plain")
    assert res.full_path == f"{bid}/signed/up.txt"
    assert await f.download("signed/up.txt") == b"via token"
    await service.storage.empty_bucket(bid)
    await service.storage.delete_bucket(bid)


async def test_image_transform(service, uniq):
    bid = f"i-{uniq}"
    await service.storage.create_bucket(bid, public=True)
    f = service.storage.from_(bid)
    await f.upload("pic.png", png(64, 32), content_type="image/png")
    small = await f.download("pic.png", transform=TransformOptions(width=16, height=16, resize="fill"))
    assert png_size(small) == (16, 16)
    contain = await f.download("pic.png", transform=TransformOptions(width=32, height=32, resize="contain"))
    assert png_size(contain) == (32, 16)
    async with httpx.AsyncClient() as h:
        url = f.get_public_url("pic.png", transform=TransformOptions(width=8, height=8, resize="fill"))
        assert "render/image/public" in url
        assert png_size((await h.get(url)).content) == (8, 8)
        signed = await f.create_signed_url("pic.png", 60, transform=TransformOptions(width=20, height=10, resize="fill"))
        assert "render/image/sign" in signed
        assert png_size((await h.get(signed)).content) == (20, 10)
    with pytest.raises(StorageError) as e:
        await f.download("pic.png", transform=TransformOptions(width=0))
    assert e.value.status == 400
    await service.storage.empty_bucket(bid)
    await service.storage.delete_bucket(bid)


async def test_resumable_upload_and_resume(service, uniq):
    bid = f"t-{uniq}"
    await service.storage.create_bucket(bid)
    f = service.storage.from_(bid)
    data = bytes(range(256)) * 1024  # 256 KiB
    url = await f.upload_resumable("big/tus.bin", data, content_type="application/octet-stream", chunk_size=64 * 1024)
    assert (await f.download("big/tus.bin")) == data
    # start an upload, send one chunk by hand, then resume it with the helper
    import base64

    md = ",".join(f"{k} {base64.b64encode(v.encode()).decode()}" for k, v in {"bucketName": bid, "objectName": "big/half.bin", "contentType": "application/octet-stream"}.items())
    r = await service._http.request("POST", f"{service.url}/storage/v1/upload/resumable", headers={"Tus-Resumable": "1.0.0", "Upload-Length": str(len(data)), "Upload-Metadata": md})
    assert r.status_code == 201, r.text
    from urllib.parse import urljoin

    full = urljoin(f"{service.url}/storage/v1/upload/resumable", r.headers["location"])
    p = await service._http.request("PATCH", full, headers={"Tus-Resumable": "1.0.0", "Upload-Offset": "0", "Content-Type": "application/offset+octet-stream"}, content=data[:65536])
    assert p.status_code == 204, (p.status_code, p.text)
    assert not await f.exists("big/half.bin")
    await f.upload_resumable("big/half.bin", data, upload_url=full, chunk_size=64 * 1024)
    assert (await f.download("big/half.bin")) == data
    assert url
    await service.storage.empty_bucket(bid)
    await service.storage.delete_bucket(bid)


async def test_policies_apply_to_a_user(project, service, uniq):
    await service.storage.create_bucket("priv") if "priv" not in [b.id for b in await service.storage.list_buckets()] else None
    u = create_async_client(project.url, project.anon, ClientOptions(persist_session=False))
    anon = create_async_client(project.url, project.anon, ClientOptions(persist_session=False))
    try:
        create_user(project, f"st-{uniq}@example.com")
        await u.auth.sign_in_with_password(email=f"st-{uniq}@example.com", password=PASSWORD_FOR_USERS)
        await u.storage.from_("priv").upload(f"{uniq}.txt", b"mine", content_type="text/plain")
        assert await u.storage.from_("priv").download(f"{uniq}.txt") == b"mine"
        with pytest.raises(StorageError) as e:
            await anon.storage.from_("priv").upload(f"{uniq}-anon.txt", b"x", content_type="text/plain")
        assert e.value.status in (400, 401, 403)
    finally:
        await u.aclose()
        await anon.aclose()
