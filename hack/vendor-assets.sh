#!/usr/bin/env bash
# Re-vendor every third-party web asset into internal/web/static/vendor and
# rebuild internal/web/static/app.css. Run this when bumping a version below;
# commit the result. This script is never part of `go build` itself, so a plain
# `go build` / `go install` stays offline and reproducible.
#
# To bump a library: change its version here, run `make assets`, then update the
# matching /vendor/<name>@<version>/ paths in static/index.html, ui/terminal.js
# (xterm and its addons) and ui/settings.js (yaml). The versioned directory
# makes the old/new swap obvious in the diff.
set -euo pipefail

# --- pinned versions ---------------------------------------------------------
ALPINE=3.17.6
SORTABLE=1.15.7
MARKED=18.4.1
DOMPURIFY=3.5.1
XTERM=6.0.0
ADDON_FIT=0.11.0
ADDON_UNICODE11=0.9.0
ADDON_WEBGL=0.19.0
YAML=2.9.1
# fonts: DM Sans 400..600 + JetBrains Mono 400..700, latin + latin-ext subsets.
# Tailwind CLI version lives in hack/build-css.sh.

root="$(cd "$(dirname "$0")/.." && pwd)"
vendor="$root/internal/web/static/vendor"
jsd="https://cdn.jsdelivr.net/npm"

fetch() { mkdir -p "$(dirname "$2")"; echo "  $2"; curl -fsSL "$1" -o "$2"; }

fetch_xterm_module() {
  local name="$1" version="$2" dir="$vendor/$1@$2"
  local url="$jsd/@xterm/$name@$version"
  fetch "$url/LICENSE" "$dir/LICENSE"
  echo "  $dir/$name.mjs"
  # The npm modules are self-contained. Their source maps are not embedded.
  curl -fsSL "$url/lib/$name.mjs" | awk '!/^\/\/# sourceMappingURL=/' > "$dir/$name.mjs"
}

echo "vendoring js/css libs..."
fetch "$jsd/alpinejs@$ALPINE/dist/cdn.min.js"             "$vendor/alpinejs@$ALPINE/cdn.min.js"
fetch "$jsd/sortablejs@$SORTABLE/Sortable.min.js"         "$vendor/sortablejs@$SORTABLE/Sortable.min.js"
fetch "$jsd/marked@$MARKED/lib/marked.umd.js"             "$vendor/marked@$MARKED/marked.umd.js"
fetch "$jsd/dompurify@$DOMPURIFY/dist/purify.min.js"      "$vendor/dompurify@$DOMPURIFY/purify.min.js"
fetch "$jsd/@xterm/xterm@$XTERM/css/xterm.css"            "$vendor/xterm@$XTERM/xterm.css"
fetch_xterm_module xterm "$XTERM"
fetch_xterm_module addon-fit "$ADDON_FIT"
fetch_xterm_module addon-unicode11 "$ADDON_UNICODE11"
fetch_xterm_module addon-webgl "$ADDON_WEBGL"
fetch "$jsd/yaml@$YAML/+esm"                              "$vendor/yaml@$YAML/yaml.mjs"
fetch "$jsd/yaml@$YAML/LICENSE"                           "$root/LICENSES/yaml.txt"

echo "vendoring fonts..."
mkdir -p "$vendor/fonts"
raw="$(mktemp)"
ua='Mozilla/5.0 AppleWebKit/537.36 Chrome/124.0 Safari/537.36'
curl -fsSL -A "$ua" -G \
  --data-urlencode 'family=DM Sans:wght@400..600' \
  --data-urlencode 'family=JetBrains Mono:wght@400..700' \
  --data-urlencode 'display=swap' \
  'https://fonts.googleapis.com/css2' -o "$raw"
python3 "$root/hack/build_fonts.py" "$raw" "$vendor/fonts"
rm -f "$raw"

echo "building app.css..."
"$root/hack/build-css.sh"

echo "done. review changes with: git status internal/web/static"
