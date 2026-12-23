#!/usr/bin/env bash
# Assembles the static site into site/dist/: the page and the recording it shows.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
rm -rf "$root/site/dist"
mkdir -p "$root/site/dist"
cp "$root/site/index.html" "$root/docs/assets/demo.gif" "$root/site/dist/"
echo "site/dist: $(ls "$root/site/dist" | tr '\n' ' ')"
