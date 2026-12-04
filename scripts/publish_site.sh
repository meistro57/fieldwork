#!/usr/bin/env bash
# Bounded, coalesced publication of the FIELDWORK research library.
#
# Safe to call after any successful ingest: concurrent invocations serialise on
# a lock (only one regeneration runs at a time), an unchanged catalog produces
# no commit, and a failed run never replaces the last good papers.json (the
# generator writes atomically and only after the whole build succeeds).
#
#   scripts/publish_site.sh            # regenerate + validate, leave the change staged
#   scripts/publish_site.sh --commit   # ... and commit it
#   scripts/publish_site.sh --commit --push   # ... and push it
#
# Requires a reachable Qdrant (FIELDWORK_QDRANT_URL) and Redis
# (FIELDWORK_REDIS_URL). Validation and the render test run offline.
set -euo pipefail

cd "$(dirname "$0")/.."
exec 9>"${FIELDWORK_PUBLISH_LOCK:-.site-publish.lock}"
if ! flock -w 300 9; then
  echo "publish: another publication run is still holding the lock; giving up" >&2
  exit 1
fi

commit=0
push=0
for arg in "$@"; do
  case "$arg" in
    --commit) commit=1 ;;
    --push) commit=1; push=1 ;;
    -h|--help) sed -n '2,17p' "$0"; exit 0 ;;
    *) echo "publish: unknown argument $arg" >&2; exit 2 ;;
  esac
done

echo "publish: regenerating catalog from verified ingests"
python3 scripts/gen_catalog.py

echo "publish: validating catalog"
python3 scripts/gen_catalog.py --check

echo "publish: render check"
node scripts/test_render.mjs

git add site/papers.json
if git diff --cached --quiet -- site/papers.json; then
  echo "publish: catalog unchanged; nothing to commit"
  exit 0
fi

echo "publish: catalog changed"
git diff --cached --stat -- site/papers.json

if [ "$commit" -eq 0 ]; then
  echo "publish: staged only (re-run with --commit to record it)"
  exit 0
fi

papers=$(python3 -c 'import json;print(len(json.load(open("site/papers.json"))))')
git commit -m "site: publish verified research library ($papers papers)"
echo "publish: committed $papers paper(s)"

if [ "$push" -eq 1 ]; then
  git push
  echo "publish: pushed; GitHub Pages deploys from main"
else
  echo "publish: not pushed (re-run with --commit --push to deploy)"
fi
