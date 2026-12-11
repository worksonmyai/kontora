#!/usr/bin/env bash
# Rebuild internal/web/static/app.css from the current templates with the pinned
# Tailwind CLI. Run after changing Tailwind classes in index.html or ui/*.js.
# The generated file is committed and is what `go build` embeds, so the browser
# never compiles CSS at runtime.
set -euo pipefail

TAILWIND_VERSION=4.3.5

root="$(cd "$(dirname "$0")/.." && pwd)"
"$root/hack/get-tailwind.sh" "$TAILWIND_VERSION"
"$root/bin/tailwindcss-$TAILWIND_VERSION" \
  -i "$root/hack/tailwind.css" \
  -o "$root/internal/web/static/app.css" \
  --minify
echo "wrote internal/web/static/app.css"
