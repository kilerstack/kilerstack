#!/bin/sh
# Build the builtin Edge Functions image from this checkout (no registry needed).
# The tag is the one internal/config/config.go pins, so KILERSTACK_FUNCTIONS=builtin finds it locally.
# Usage: scripts/build-functions-image.sh [extra docker build args]
set -eu
cd "$(dirname "$0")/.."
tag="$(sed -n 's/.*ImageFunctions *= *"\(.*\)".*/\1/p' internal/config/config.go)"
[ -n "$tag" ] || { echo "ImageFunctions not found in internal/config/config.go" >&2; exit 1; }
exec docker build -f images/functions/Dockerfile -t "$tag" "$@" .
