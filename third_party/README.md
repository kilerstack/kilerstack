# Third-party code

kilerstack keeps its dependencies small. This file lists code that is taken or adapted from other
projects, or shipped inside a kilerstack-built image. Each entry gives source, version and licence.
Files that carry adapted code keep the licence header of their source.

## Shipped inside images that kilerstack builds

| What | Source | Version | Licence | Where |
|---|---|---|---|---|
| Deno runtime | https://github.com/denoland/deno (image `denoland/deno`) | 2.5.6 (`debian-2.5.6`) | MIT | `images/functions/Dockerfile`, image `ghcr.io/kilerstack/functions` |

The `kilerstack-fnd` supervisor and its Deno worker script (`internal/functions/runner`) are original
kilerstack code under the Apache License 2.0. They contain no code from Supabase Edge Runtime.

## Pulled at run time (not redistributed)

See `NOTICE`: supabase/postgres, supabase/gotrue, postgrest/postgrest, supabase/realtime, supabase/edge-runtime.
