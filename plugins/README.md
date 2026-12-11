# Plugin catalog

This directory is the catalog that ships inside the kilerstack binary. The panel page
"Plugins > Catalog" and `POST /api/admin/projects/{ref}/plugins/install-from-catalog` read it.
The standard is in [docs/plugins.md](../docs/plugins.md).

Layout:

```
plugins/
  index.json        generated: id, name, version, summary, permissions, sha256, size per plugin
  <id>/             one directory per plugin, with the package layout of the standard
```

Add or change a plugin:

1. Put the package in `plugins/<id>/` (the directory name is the plugin id).
2. Check it: `kilerstack plugin lint plugins/<id>`.
3. Write the index again: `kilerstack plugin index plugins`.
4. Commit the directory and `index.json` together.

`go test ./internal/plugin` fails when `index.json` does not match the directories. The SHA-256 is the hash of
the deterministic `.tar.gz` that `kilerstack plugin pack plugins/<id>` writes.

A plugin in this catalog follows the quality bar of the standard: a README with every permission and why, a
health check when it depends on an outside service, and an e2e test.
