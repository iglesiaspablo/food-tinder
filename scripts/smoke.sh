#!/usr/bin/env bash
# End-to-end smoke test against a running API.
# Usage: scripts/smoke.sh <base-url>     e.g. scripts/smoke.sh http://localhost:8080
set -euo pipefail

BASE="${1:?usage: $0 <base-url>}"
BASE="${BASE%/}"
MACHINE="${FOODJI_MACHINE_URL:-https://amperoid.tenants.foodji.io/machines/4bf115ee-303a-4089-a3ea-f6e7aae0ab94}"
BODY="$(mktemp)"
trap 'rm -f "$BODY"' EXIT

# Votes must name a product on the machine, so the smoke test votes on a real
# one. Other votes on it may exist, hence the ">=" checks on the aggregates.
PRODUCT="$(curl -sSf "$MACHINE" | jq -r '.data.machineProducts[0].id // empty')"
[[ -n "$PRODUCT" ]] || { echo "FAIL: no product found at $MACHINE" >&2; exit 1; }

TOKEN=""   # sent as "Authorization: Bearer $TOKEN" once set
step=0
fail() { echo "FAIL: $*" >&2; echo "body: $(cat "$BODY")" >&2; exit 1; }

# req METHOD PATH [JSON] — writes the body to $BODY and prints the status code.
req() {
  local args=(-sS -o "$BODY" -w '%{http_code}' -X "$1" "$BASE$2")
  if [[ -n "$TOKEN" ]]; then
    args+=(-H "Authorization: Bearer $TOKEN")
  fi
  if [[ $# -ge 3 ]]; then
    args+=(-H 'Content-Type: application/json' -d "$3")
  fi
  curl "${args[@]}"
}

# check NAME WANT_STATUS METHOD PATH [JSON]
check() {
  local name="$1" want="$2"; shift 2
  step=$((step + 1))
  local got
  got="$(req "$@")"
  [[ "$got" == "$want" ]] || fail "$name: status $got, want $want"
  echo "ok $step - $name ($got)"
}

check "health" 200 GET /health

check "votes without a token" 401 GET /votes

check "create session" 201 POST /sessions
TOKEN="$(jq -r .token "$BODY")"
[[ -n "$TOKEN" && "$TOKEN" != null ]] || fail "create session: no token"

check "vote 4" 200 PUT "/votes/$PRODUCT" '{"score":4}'
[[ "$(jq .score "$BODY")" == 4 ]] || fail "vote 4: wrong score"

check "re-vote 2" 200 PUT "/votes/$PRODUCT" '{"score":2}'
[[ "$(jq .score "$BODY")" == 2 ]] || fail "re-vote 2: wrong score"

check "session votes" 200 GET /votes
[[ "$(jq '.votes | length' "$BODY")" == 1 && "$(jq '.votes[0].score' "$BODY")" == 2 ]] ||
  fail "session votes: want exactly one vote with score 2"

check "product scores" 200 GET /products/scores
[[ "$(jq --arg p "$PRODUCT" '[.scores[] | select(.productId == $p and .voteCount >= 1)] | length' "$BODY")" == 1 ]] ||
  fail "product scores: want $PRODUCT with at least one vote"

check "product score" 200 GET "/products/$PRODUCT/score"
[[ "$(jq '.voteCount >= 1 and .distribution["2"] >= 1' "$BODY")" == true ]] ||
  fail "product score: want at least one vote, one of them for score 2"

# "a#b c", URL-encoded: not on the machine, and the JSON error shows the
# request got past API Gateway to the app.
check "unknown product" 404 PUT "/votes/a%23b%20c" '{"score":3}'
[[ "$(jq -r .error.code "$BODY")" == unknown_product ]] || fail "unknown product: want error code unknown_product"

check "invalid score" 400 PUT "/votes/$PRODUCT" '{"score":9}'

# 32 zero bytes, base64url-encoded: well formed, but no session has it.
TOKEN="AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
check "unknown token" 401 GET /votes

TOKEN=""
check "CORS preflight" 204 OPTIONS "/votes/$PRODUCT"

echo "all $step smoke checks passed"
