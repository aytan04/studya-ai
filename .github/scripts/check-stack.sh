#!/usr/bin/env bash
# CI's check of the whole stack (docker compose --profile app up): it uses
# the API as a user would. It asks GET /health, signs up a new user, makes a
# workspace, uploads a small text file and waits for its text to be
# extracted. So the image, the migrations, Postgres, Redis and the upload
# folder all work together. It needs curl and jq, and it leaves the user and
# the file behind (in CI the database is thrown away).
#
#   .github/scripts/check-stack.sh [base URL]     (default http://localhost:3000)
#
# With VERSION set, GET /health must show that version.
set -euo pipefail
base=${1:-http://localhost:3000}

echo "GET /health"
health=$(curl -fsS "$base/health")
echo "$health" | jq -e '.success and .data.status == "ok"' >/dev/null
echo "  version $(jq -r .data.version <<<"$health"), env $(jq -r .data.env <<<"$health")"
if [ -n "${VERSION:-}" ]; then
  jq -e --arg v "$VERSION" '.data.version == $v' <<<"$health" >/dev/null
fi

echo "POST /api/v1/auth/register"
email="stack-check-$(date +%s)-$RANDOM@example.com"
token=$(curl -fsS -X POST "$base/api/v1/auth/register" -H 'Content-Type: application/json' \
  -d "$(jq -n --arg email "$email" '{email: $email, password: "stack-check-password", name: "Stack check"}')" |
  jq -er .data.tokens.accessToken)

echo "POST /api/v1/workspaces"
workspace=$(curl -fsS -X POST "$base/api/v1/workspaces" -H "Authorization: Bearer $token" \
  -H 'Content-Type: application/json' -d '{"name": "Stack check"}' | jq -er .data.id)

echo "POST /api/v1/resources/upload"
dir=$(mktemp -d)
printf 'Mitochondria make the energy of the cell.\n' >"$dir/cells.txt"
resource=$(curl -fsS -X POST "$base/api/v1/resources/upload?workspaceId=$workspace" \
  -H "Authorization: Bearer $token" -F "file=@$dir/cells.txt" | jq -er .data.id)
rm -r "$dir"

echo "GET /api/v1/resources/$resource/content, until its text is extracted"
for _ in $(seq 30); do
  content=$(curl -fsS "$base/api/v1/resources/$resource/content" -H "Authorization: Bearer $token")
  case $(jq -r .data.extractionStatus <<<"$content") in
  done)
    jq -e '.data.html | contains("Mitochondria")' <<<"$content" >/dev/null
    echo "  done: the whole stack works"
    exit 0
    ;;
  failed)
    echo "  the extraction failed: $content"
    exit 1
    ;;
  esac
  sleep 1
done
echo "  the file was not processed in 30 seconds: $content"
exit 1
