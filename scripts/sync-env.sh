#!/usr/bin/env bash
# Create or update .env from .env.example.
#
# - No .env yet: copies the template.
# - Existing .env: rewrites it in the template's layout, keeping every value
#   you already set. Keys you added yourself are kept at the bottom.
#   Retired keys (GEMINI_*) are dropped. The old file is saved as
#   .env.bak.<timestamp>.
#
# Usage: scripts/sync-env.sh [template] [target]
set -euo pipefail

template="${1:-.env.example}"
target="${2:-.env}"

[[ -f "$template" ]] || { echo "template $template not found" >&2; exit 1; }

if [[ ! -f "$target" ]]; then
  cp "$template" "$target"
  echo "created $target from $template"
  echo "fill in: OPENROUTER_API_KEY"
  exit 0
fi

retired_re='^(GEMINI_API_KEY|GEMINI_EMBEDDING_MODEL|GEMINI_EMBEDDING_DIMENSIONS)$'

# Read current values: KEY=VALUE (first '=' splits; value kept verbatim).
declare -A current=()
declare -a current_order=()
while IFS= read -r line || [[ -n "$line" ]]; do
  [[ "$line" =~ ^[[:space:]]*# ]] && continue
  [[ "$line" =~ ^[[:space:]]*(export[[:space:]]+)?([A-Za-z_][A-Za-z0-9_]*)=(.*)$ ]] || continue
  key="${BASH_REMATCH[2]}"
  [[ -z "${current[$key]+x}" ]] && current_order+=("$key")
  current[$key]="${BASH_REMATCH[3]}"
done < "$target"

declare -A in_template=()
tmp="$(mktemp)"
kept=0 added=0
while IFS= read -r line || [[ -n "$line" ]]; do
  if [[ "$line" =~ ^([A-Za-z_][A-Za-z0-9_]*)=(.*)$ ]]; then
    key="${BASH_REMATCH[1]}"
    in_template[$key]=1
    if [[ -n "${current[$key]+x}" ]]; then
      printf '%s=%s\n' "$key" "${current[$key]}" >> "$tmp"
      kept=$((kept + 1))
    else
      printf '%s\n' "$line" >> "$tmp"
      added=$((added + 1))
      echo "  new: $line"
    fi
  else
    printf '%s\n' "$line" >> "$tmp"
  fi
done < "$template"

extra=()
dropped=()
for key in "${current_order[@]}"; do
  [[ -n "${in_template[$key]+x}" ]] && continue
  if [[ "$key" =~ $retired_re ]]; then
    dropped+=("$key")
  else
    extra+=("$key")
  fi
done

if (( ${#extra[@]} )); then
  {
    printf '\n\n# -----------------------------------------------------------------------------\n'
    printf '# Your own settings (not in .env.example)\n'
    printf '# -----------------------------------------------------------------------------\n\n'
    for key in "${extra[@]}"; do printf '%s=%s\n' "$key" "${current[$key]}"; done
  } >> "$tmp"
fi

if cmp -s "$tmp" "$target"; then
  rm -f "$tmp"
  echo "$target already matches $template (nothing changed)"
else
  backup="$target.bak.$(date +%Y%m%d-%H%M%S)"
  n=1
  while [[ -e "$backup" ]]; do backup="$target.bak.$(date +%Y%m%d-%H%M%S).$n"; n=$((n + 1)); done
  cp -p "$target" "$backup"
  mv "$tmp" "$target"
  echo "updated $target  (kept $kept values, added $added defaults, backup: $backup)"
fi
(( ${#extra[@]} ))   && echo "  kept your extra keys: ${extra[*]}"
(( ${#dropped[@]} )) && echo "  dropped retired keys: ${dropped[*]}"

# Point out required values that are still empty.
missing=()
for key in OPENROUTER_API_KEY; do
  val="$(grep -E "^$key=" "$target" | head -1 | cut -d= -f2-)"
  [[ -z "${val//[\"\' ]/}" ]] && missing+=("$key")
done
(( ${#missing[@]} )) && echo "fill in: ${missing[*]}"
exit 0
