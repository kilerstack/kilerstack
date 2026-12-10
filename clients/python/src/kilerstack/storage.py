"""Storage: ``/storage/v1``. Buckets, files, signed URLs, image transforms and resumable uploads."""

from __future__ import annotations

import base64
import builtins
import mimetypes
from collections.abc import Iterable, Mapping
from dataclasses import dataclass, field
from typing import Any, BinaryIO, Literal
from urllib.parse import parse_qs, quote, urlencode, urljoin, urlparse

from ._http import HttpClient
from .errors import KilerstackError, StorageError

Resize = Literal["cover", "contain", "fill"]
FileData = bytes | bytearray | memoryview | str | BinaryIO


@dataclass
class TransformOptions:
    """Image transform. Give ``width``, ``height`` or both. The server resizes JPEG, PNG, GIF and WebP."""

    width: int | None = None
    height: int | None = None
    resize: Resize | None = None
    quality: int | None = None
    format: Literal["origin"] | None = None

    def _d(self) -> dict[str, Any]:
        d = {"width": self.width, "height": self.height, "resize": self.resize, "quality": self.quality, "format": self.format}
        return {k: v for k, v in d.items() if v is not None}

    def query(self) -> dict[str, str]:
        """The options as URL query parameters."""
        return {k: str(v) for k, v in self._d().items()}

    def to_json(self) -> dict[str, Any]:
        """The options as the JSON object of a signed-URL request (numbers stay numbers)."""
        return self._d()


@dataclass
class Bucket:
    id: str
    name: str
    public: bool = False
    file_size_limit: int | None = None
    allowed_mime_types: list[str] | None = None
    created_at: str | None = None
    updated_at: str | None = None
    owner: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_dict(cls, d: Mapping[str, Any]) -> Bucket:
        return cls(
            id=str(d.get("id", "")),
            name=str(d.get("name", d.get("id", ""))),
            public=bool(d.get("public", False)),
            file_size_limit=d.get("file_size_limit"),
            allowed_mime_types=d.get("allowed_mime_types"),
            created_at=d.get("created_at"),
            updated_at=d.get("updated_at"),
            owner=d.get("owner"),
            raw=dict(d),
        )


@dataclass
class FileObject:
    name: str
    id: str | None = None
    bucket_id: str | None = None
    created_at: str | None = None
    updated_at: str | None = None
    last_accessed_at: str | None = None
    metadata: dict[str, Any] | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_dict(cls, d: Mapping[str, Any]) -> FileObject:
        return cls(
            name=str(d.get("name", "")),
            id=d.get("id"),
            bucket_id=d.get("bucket_id"),
            created_at=d.get("created_at"),
            updated_at=d.get("updated_at"),
            last_accessed_at=d.get("last_accessed_at"),
            metadata=d.get("metadata"),
            raw=dict(d),
        )


@dataclass
class UploadResult:
    path: str
    id: str | None
    full_path: str


@dataclass
class SignedUrl:
    path: str
    signed_url: str | None
    error: str | None = None


@dataclass
class SignedUploadUrl:
    signed_url: str
    token: str
    path: str


def _storage_error(r: Any) -> StorageError:
    msg = f"Storage request failed ({r.status_code})"
    code = None
    try:
        b = r.json()
    except ValueError:
        b = None
    if isinstance(b, dict):
        msg = b.get("message") or b.get("error") or msg
        code = b.get("error") or b.get("code")
    return StorageError(str(msg), status=r.status_code, code=str(code) if code is not None else None)


def _clean_path(path: str) -> str:
    return path.strip("/")


def _enc(path: str) -> str:
    return quote(_clean_path(path), safe="/")


def _to_bytes(data: FileData) -> bytes:
    if isinstance(data, str):
        return data.encode()
    if isinstance(data, (bytes, bytearray, memoryview)):
        return bytes(data)
    return data.read()  # type: ignore[no-any-return]


class AsyncStorage:
    """Buckets. Reach it as ``client.storage``. ``client.storage.from_("avatars")`` gives the file API."""

    _ks_proxy = True

    def __init__(self, url: str, http: HttpClient) -> None:
        self._url = url.rstrip("/")
        self._http = http

    async def _json(self, method: str, path: str, *, params: Any = None, body: Any = None) -> Any:
        kw: dict[str, Any] = {}
        if body is not None:
            kw["json"] = body
        r = await self._http.request(method, f"{self._url}{path}", params=params, **kw)
        if r.status_code >= 400:
            raise _storage_error(r)
        return r.json() if r.content else None

    def from_(self, bucket: str) -> AsyncBucket:
        return AsyncBucket(self._url, self._http, bucket)

    async def list_buckets(self, *, limit: int | None = None, offset: int | None = None, search: str | None = None) -> list[Bucket]:
        params = {k: v for k, v in {"limit": limit, "offset": offset, "search": search}.items() if v is not None}
        return [Bucket.from_dict(b) for b in await self._json("GET", "/bucket", params=params or None)]

    async def get_bucket(self, id: str) -> Bucket:
        return Bucket.from_dict(await self._json("GET", f"/bucket/{quote(id, safe='')}"))

    async def create_bucket(
        self,
        id: str,
        *,
        public: bool = False,
        file_size_limit: int | str | None = None,
        allowed_mime_types: list[str] | None = None,
    ) -> str:
        """Create a bucket. ``file_size_limit`` is in bytes, or a string such as ``"5MB"``."""
        body: dict[str, Any] = {"id": id, "name": id, "public": public}
        if file_size_limit is not None:
            body["file_size_limit"] = file_size_limit
        if allowed_mime_types is not None:
            body["allowed_mime_types"] = allowed_mime_types
        d = await self._json("POST", "/bucket", body=body)
        return str(d.get("name", id))

    async def update_bucket(
        self,
        id: str,
        *,
        public: bool | None = None,
        file_size_limit: int | str | None = None,
        allowed_mime_types: list[str] | None = None,
    ) -> None:
        body: dict[str, Any] = {"id": id, "name": id}
        if public is not None:
            body["public"] = public
        if file_size_limit is not None:
            body["file_size_limit"] = file_size_limit
        if allowed_mime_types is not None:
            body["allowed_mime_types"] = allowed_mime_types
        await self._json("PUT", f"/bucket/{quote(id, safe='')}", body=body)

    async def empty_bucket(self, id: str) -> None:
        await self._json("POST", f"/bucket/{quote(id, safe='')}/empty")

    async def delete_bucket(self, id: str) -> None:
        """Delete an empty bucket. Call :meth:`empty_bucket` first."""
        await self._json("DELETE", f"/bucket/{quote(id, safe='')}")


class AsyncBucket:
    """Files in one bucket. Get it with ``client.storage.from_("bucket")``."""

    _ks_proxy = True

    def __init__(self, url: str, http: HttpClient, bucket: str) -> None:
        self._url = url
        self._http = http
        self.bucket = bucket
        self._b = quote(bucket, safe="")

    def _headers(self, content_type: str | None = None, cache_control: str | None = None, upsert: bool | None = None) -> dict[str, str]:
        h: dict[str, str] = {}
        if content_type:
            h["Content-Type"] = content_type
        if cache_control is not None:
            h["Cache-Control"] = cache_control
        if upsert is not None:
            h["x-upsert"] = "true" if upsert else "false"
        return h

    async def _send(self, method: str, path: str, data: FileData, *, content_type: str | None, cache_control: str, upsert: bool, name: str) -> UploadResult:
        ct = content_type or mimetypes.guess_type(name)[0] or "application/octet-stream"
        r = await self._http.request(
            method,
            f"{self._url}/object/{self._b}/{path}",
            headers=self._headers(ct, f"max-age={cache_control}" if cache_control.isdigit() else cache_control, upsert),
            content=_to_bytes(data),
        )
        if r.status_code >= 400:
            raise _storage_error(r)
        d = r.json()
        key = str(d.get("Key", f"{self.bucket}/{name}"))
        return UploadResult(path=name, id=d.get("Id") or d.get("id"), full_path=key)

    async def upload(
        self,
        path: str,
        data: FileData,
        *,
        content_type: str | None = None,
        cache_control: str = "3600",
        upsert: bool = False,
    ) -> UploadResult:
        """Upload a new file. A path that exists is an error unless ``upsert=True``.

        ``cache_control`` is a number of seconds (``"3600"``) or a full header value.
        """
        name = _clean_path(path)
        return await self._send("POST", _enc(path), data, content_type=content_type, cache_control=cache_control, upsert=upsert, name=name)

    async def update(
        self, path: str, data: FileData, *, content_type: str | None = None, cache_control: str = "3600"
    ) -> UploadResult:
        """Replace the content of a file that exists."""
        name = _clean_path(path)
        return await self._send("PUT", _enc(path), data, content_type=content_type, cache_control=cache_control, upsert=False, name=name)

    async def download(self, path: str, *, transform: TransformOptions | None = None) -> bytes:
        """The file content. With ``transform`` the server sends a resized image."""
        if transform:
            url = f"{self._url}/render/image/authenticated/{self._b}/{_enc(path)}"
            params: Any = transform.query()
        else:
            url = f"{self._url}/object/authenticated/{self._b}/{_enc(path)}"
            params = None
        r = await self._http.request("GET", url, params=params)
        if r.status_code >= 400:
            raise _storage_error(r)
        return r.content

    async def exists(self, path: str) -> bool:
        r = await self._http.request("GET", f"{self._url}/object/info/{self._b}/{_enc(path)}")
        if r.status_code in (400, 404):
            return False
        if r.status_code >= 400:
            raise _storage_error(r)
        return True

    async def info(self, path: str) -> dict[str, Any]:
        r = await self._http.request("GET", f"{self._url}/object/info/{self._b}/{_enc(path)}")
        if r.status_code >= 400:
            raise _storage_error(r)
        return r.json()  # type: ignore[no-any-return]

    async def list(
        self,
        path: str = "",
        *,
        limit: int = 100,
        offset: int = 0,
        sort_by: Mapping[str, str] | None = None,
        search: str | None = None,
    ) -> builtins.list[FileObject]:
        """List the entries under a folder. ``sort_by={"column": "name", "order": "asc"}``."""
        body: dict[str, Any] = {
            "prefix": _clean_path(path),
            "limit": limit,
            "offset": offset,
            "sortBy": dict(sort_by or {"column": "name", "order": "asc"}),
        }
        if search:
            body["search"] = search
        r = await self._http.request("POST", f"{self._url}/object/list/{self._b}", json=body)
        if r.status_code >= 400:
            raise _storage_error(r)
        return [FileObject.from_dict(o) for o in r.json()]

    async def remove(self, paths: Iterable[str]) -> builtins.list[FileObject]:
        r = await self._http.request("DELETE", f"{self._url}/object/{self._b}", json={"prefixes": [_clean_path(p) for p in paths]})
        if r.status_code >= 400:
            raise _storage_error(r)
        return [FileObject.from_dict(o) for o in r.json()]

    async def move(self, source: str, destination: str, *, destination_bucket: str | None = None) -> None:
        body: dict[str, Any] = {"bucketId": self.bucket, "sourceKey": _clean_path(source), "destinationKey": _clean_path(destination)}
        if destination_bucket:
            body["destinationBucket"] = destination_bucket
        await self._post_json("/object/move", body)

    async def copy(self, source: str, destination: str, *, destination_bucket: str | None = None) -> str:
        body: dict[str, Any] = {"bucketId": self.bucket, "sourceKey": _clean_path(source), "destinationKey": _clean_path(destination)}
        if destination_bucket:
            body["destinationBucket"] = destination_bucket
        d = await self._post_json("/object/copy", body)
        return str((d or {}).get("Key", ""))

    async def _post_json(self, path: str, body: Any) -> Any:
        r = await self._http.request("POST", f"{self._url}{path}", json=body)
        if r.status_code >= 400:
            raise _storage_error(r)
        return r.json() if r.content else None

    # -- URLs --

    def get_public_url(self, path: str, *, transform: TransformOptions | None = None, download: bool | str | None = None) -> str:
        """The URL of a file in a public bucket. No request is sent."""
        q: dict[str, str] = {}
        if download:
            q["download"] = "" if download is True else str(download)
        if transform:
            q.update(transform.query())
            base = f"{self._url}/render/image/public/{self._b}/{_enc(path)}"
        else:
            base = f"{self._url}/object/public/{self._b}/{_enc(path)}"
        return base + (f"?{urlencode(q)}" if q else "")

    def _absolute(self, signed: str, download: bool | str | None) -> str:
        url = signed if signed.startswith("http") else f"{self._url}{signed}"
        if download:
            url += "&download=" + ("" if download is True else quote(str(download), safe=""))
        return url

    async def create_signed_url(
        self, path: str, expires_in: int, *, download: bool | str | None = None, transform: TransformOptions | None = None
    ) -> str:
        """A URL that works without a key for ``expires_in`` seconds."""
        body: dict[str, Any] = {"expiresIn": expires_in}
        if transform:
            body["transform"] = transform.to_json()
        d = await self._post_json(f"/object/sign/{self._b}/{_enc(path)}", body)
        return self._absolute(d["signedURL"], download)

    async def create_signed_urls(self, paths: Iterable[str], expires_in: int, *, download: bool | str | None = None) -> builtins.list[SignedUrl]:
        d = await self._post_json(f"/object/sign/{self._b}", {"expiresIn": expires_in, "paths": [_clean_path(p) for p in paths]})
        return [
            SignedUrl(path=i.get("path", ""), signed_url=self._absolute(i["signedURL"], download) if i.get("signedURL") else None, error=i.get("error"))
            for i in d
        ]

    async def create_signed_upload_url(self, path: str, *, upsert: bool = False) -> SignedUploadUrl:
        """A URL for one upload, for a client that has no key. Give it to :meth:`upload_to_signed_url`."""
        r = await self._http.request("POST", f"{self._url}/object/upload/sign/{self._b}/{_enc(path)}", headers=self._headers(upsert=upsert) if upsert else None)
        if r.status_code >= 400:
            raise _storage_error(r)
        rel = r.json()["url"]
        url = rel if rel.startswith("http") else f"{self._url}{rel}"
        token = (parse_qs(urlparse(url).query).get("token") or [""])[0]
        return SignedUploadUrl(signed_url=url, token=token, path=_clean_path(path))

    async def upload_to_signed_url(
        self, path: str, token: str, data: FileData, *, content_type: str | None = None, cache_control: str = "3600"
    ) -> UploadResult:
        name = _clean_path(path)
        ct = content_type or mimetypes.guess_type(name)[0] or "application/octet-stream"
        r = await self._http.request(
            "PUT",
            f"{self._url}/object/upload/sign/{self._b}/{_enc(path)}",
            params={"token": token},
            headers=self._headers(ct, f"max-age={cache_control}" if cache_control.isdigit() else cache_control),
            content=_to_bytes(data),
            token=False,
        )
        if r.status_code >= 400:
            raise _storage_error(r)
        d = r.json()
        return UploadResult(path=name, id=d.get("Id"), full_path=str(d.get("Key", f"{self.bucket}/{name}")))

    # -- resumable (TUS 1.0.0) --

    async def upload_resumable(
        self,
        path: str,
        data: FileData,
        *,
        content_type: str | None = None,
        cache_control: str = "3600",
        upsert: bool = False,
        chunk_size: int = 6 * 1024 * 1024,
        upload_url: str | None = None,
    ) -> str:
        """Upload in chunks with the TUS protocol. Returns the upload URL.

        Pass the ``upload_url`` of an earlier try to resume it: the call asks the server for the offset
        and sends the rest. The server keeps an unfinished upload for 24 hours. Needs ``data`` in memory
        or a seekable file object.
        """
        name = _clean_path(path)
        if isinstance(data, (str, bytes, bytearray, memoryview)):
            buf = _to_bytes(data)
            total = len(buf)

            def read_at(off: int, n: int) -> bytes:
                return buf[off : off + n]

        else:
            f = data
            f.seek(0, 2)
            total = f.tell()

            def read_at(off: int, n: int) -> bytes:
                f.seek(off)
                return f.read(n)  # type: ignore[no-any-return]

        tus = {"Tus-Resumable": "1.0.0"}
        ep = f"{self._url}/upload/resumable"
        if upload_url is None:
            ct = content_type or mimetypes.guess_type(name)[0] or "application/octet-stream"
            meta = {"bucketName": self.bucket, "objectName": name, "contentType": ct, "cacheControl": f"max-age={cache_control}" if cache_control.isdigit() else cache_control}
            md = ",".join(f"{k} {base64.b64encode(v.encode()).decode()}" for k, v in meta.items())
            h = {**tus, "Upload-Length": str(total), "Upload-Metadata": md}
            if upsert:
                h["x-upsert"] = "true"
            r = await self._http.request("POST", ep, headers=h)
            if r.status_code != 201:
                raise _storage_error(r)
            # The server sends a relative Location ("resumable/<id>"): resolve it against the URL used.
            upload_url = urljoin(ep, r.headers.get("location", ""))
            offset = 0
        else:
            r = await self._http.request("HEAD", upload_url, headers=tus)
            if r.status_code >= 400:
                raise _storage_error(r)
            offset = int(r.headers.get("upload-offset", "0"))
        while offset < total or total == 0:
            chunk = read_at(offset, chunk_size)
            r = await self._http.request(
                "PATCH",
                upload_url,
                headers={**tus, "Upload-Offset": str(offset), "Content-Type": "application/offset+octet-stream"},
                content=chunk,
            )
            if r.status_code >= 400:
                raise _storage_error(r)
            offset = int(r.headers.get("upload-offset", offset + len(chunk)))
            if total == 0:
                break
        return upload_url


__all__ = [
    "AsyncBucket",
    "AsyncStorage",
    "Bucket",
    "FileObject",
    "KilerstackError",
    "SignedUploadUrl",
    "SignedUrl",
    "TransformOptions",
    "UploadResult",
]
