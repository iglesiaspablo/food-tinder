# Food Tinder — vote backend

A Go REST API for the Foodji backend challenge ([challenge.txt](challenge.txt)): users swipe
through products in a web app and score them, and this service stores those votes. It can:

- create a voting session and hand out its secret token;
- store or update a product vote for a session, for products on the Foodji machine;
- return a session's votes;
- return the average score of every product across all sessions;
- return one product's average and how many votes each score got.

Votes are persisted in MongoDB: a Docker container locally, MongoDB Atlas (free M0) in the cloud.
The same code runs as a local HTTP server and on AWS Lambda behind API Gateway.

**Live API:** <https://tawvbwp0qk.execute-api.us-east-2.amazonaws.com>. Try
`curl https://tawvbwp0qk.execute-api.us-east-2.amazonaws.com/health`, or run the smoke test
against it with `make smoke URL=https://tawvbwp0qk.execute-api.us-east-2.amazonaws.com`. Each
run leaves one vote (score 2) on the machine's first product, since votes must name a real one.

**API spec:** [docs/openapi.yaml](docs/openapi.yaml) (OpenAPI 3.0). It lists both the live and
the local server, so it can be loaded into <https://editor.swagger.io> to try requests.

## API

Scores are integers from **1 to 5**. Product ids are taken as they come from the Foodji endpoint
(any string up to 128 bytes; URL-encode it in the path). On AWS, ids containing `/`, `?` or `%`
can't be used: API Gateway decodes the path before routing and then splits, truncates or rejects
it. Foodji ids are UUIDs, so this doesn't come up. A vote must name a product listed by the
Foodji machine (`404 unknown_product` otherwise); reads accept any id.

| Method | Path                           | Token | Body           | Success                    |
|--------|--------------------------------|-------|----------------|----------------------------|
| POST   | `/sessions`                    | —     | —              | `201` `{token, createdAt}` |
| PUT    | `/votes/{productId}`           | yes   | `{"score": 4}` | `200` the stored vote      |
| GET    | `/votes`                       | yes   | —              | `200` `{votes: [...]}`     |
| GET    | `/products/scores`             | —     | —              | `200` `{scores: [...]}`    |
| GET    | `/products/{productId}/score`  | —     | —              | `200` `{productId, averageScore, voteCount, distribution}` |
| GET    | `/health`                      | —     | —              | `200` `{status: "ok"}`     |

A session is identified by its **token**, which works as a bearer credential: the client creates
a session once and sends `Authorization: Bearer <token>` on every `/votes` call. The token is
returned only by `POST /sessions` and never appears in a URL or in any other response.

Voting again on the same product replaces the score, so `PUT` is idempotent and safe to retry.
Errors share one shape, `{"error": {"code": "...", "message": "..."}}`, with codes
`invalid_request` (400), `unauthorized` (401, missing, malformed or unknown token),
`unknown_product` (404, the product is not on the machine), `internal` (500) and `unavailable`
(503: the health check, or a vote when the machine's product list could not be loaded). Every
response has an `X-Request-Id` header that also appears in the logs.

```sh
BASE=http://localhost:8080   # or the live API URL above
PRODUCT=$(curl -s https://amperoid.tenants.foodji.io/machines/4bf115ee-303a-4089-a3ea-f6e7aae0ab94 |
  jq -r '.data.machineProducts[0].id')
TOKEN=$(curl -s -X POST $BASE/sessions | jq -r .token)
curl -s -X PUT $BASE/votes/$PRODUCT -H "Authorization: Bearer $TOKEN" -d '{"score":4}'
curl -s $BASE/votes -H "Authorization: Bearer $TOKEN"
curl -s $BASE/products/scores
curl -s $BASE/products/$PRODUCT/score
```

## Run locally

Prerequisites: Go 1.23+, Docker (for MongoDB), and `curl` + `jq` for the smoke test.

```sh
make run                 # starts MongoDB in Docker, then the API on :8080
make smoke               # in another terminal: end-to-end checks against the running API
make test                # unit tests (no database needed)
make test-integration    # all tests, including the MongoDB ones, against the Docker database
make lint                # gofmt + go vet
make db-down             # stop MongoDB (data is kept in a Docker volume)
```

Configuration comes from environment variables: `MONGO_URI` (required; `make run` sets it to the
local container), `MONGO_DB` (default `foodtinder`), `PORT` (default `8080`), `DB_TIMEOUT`
(per-database-call timeout, default `5s`), `FOODJI_MACHINE_URL` (the machine whose products can
be voted on, default the challenge's machine) and `CATALOG_TTL` (how long its product list is
reused, default `15m`).

## Project layout

```
cmd/api/                  local HTTP server with graceful shutdown
cmd/lambda/               AWS Lambda entrypoint (same handler, via an API Gateway adapter)
internal/config/          environment configuration
internal/app/             wiring: Mongo client → repository → service → HTTP handler
internal/vote/            domain types, validation rules, the Repository and Catalog interfaces, the service
internal/foodji/          Catalog backed by the Foodji machine's product list, cached in memory
internal/httpapi/         routes, JSON encoding/decoding, error mapping, middleware
internal/storage/mongo/   Repository on MongoDB
internal/storage/memory/  Repository in memory, used by the HTTP tests
deploy/cloudformation/    AWS stacks (bootstrap: budget + artifacts bucket; app: API + Lambda)
scripts/smoke.sh          end-to-end smoke test for any base URL
docs/openapi.yaml         API description
docs/design.md            design notes: goals, constraints, approaches considered
```

Dependencies point inwards: `httpapi → vote → Repository ← storage/mongo`. The `vote` package
knows nothing about HTTP or MongoDB, so business rules are tested without either.

## Design decisions and resilience

- **Standard library HTTP.** Go 1.22's `net/http` router handles methods and path parameters,
  so no web framework is needed. Logging uses `log/slog` (JSON).
- **The session is a bearer token, not an id in the URL.** Whoever holds it can act as the
  session, so it is treated like a credential: 256 random bits (`crypto/rand`), sent in the
  `Authorization` header (URLs end up in logs, browser history and proxies), returned once with
  `Cache-Control: no-store`, and never echoed back. Only its SHA-256 is stored, as the session's
  id, so reading the database doesn't give out working tokens. A missing, malformed or unknown
  token gets the same 401, and the token is checked before the request body is looked at. See
  [docs/design.md](docs/design.md) for the alternative considered.
- **Idempotent votes.** A vote is an upsert keyed by a unique `(sessionId, productId)` index, so
  client retries and double taps never create duplicates.
- **Input validated before the database**: token format, product id length, score range.
  Bodies are limited to 1 KiB, unknown fields and trailing data are rejected.
- **Votes are checked against the Foodji machine.** At first we left product validation out:
  the web app already gets its products from Foodji, so it only sends real ids, and calling an
  outside service on every vote costs latency and availability. We then added it, so the stored
  votes stay tied to the actual business data instead of accepting any string. To keep the cost
  small, the machine's product ids are cached in memory for 15 minutes and refreshed lazily,
  during a vote (a Lambda is frozen between requests, so a background timer wouldn't run). An
  id that isn't in the list triggers one refetch, in case Foodji just added it, but Foodji is
  called at most once a minute per instance, whatever the reason. If Foodji fails, votes keep
  using the last list; only when no list was ever loaded do they get a fast 503. Reads don't
  check the catalog: they only return what was already validated.
- **Errors mapped in one place.** Domain errors become 400/401/404; anything unexpected is logged
  with the request id and returned as a generic 500, so internal details never leak.
- **Every database call has a timeout**, derived from the request context.
- **Panics are recovered** into a logged 500 JSON response.
- **One log line per request** with request id, method, path, status and duration.
- **Starts without the database.** If MongoDB is unreachable at startup (e.g. a paused Atlas
  cluster), the API still starts: `/health` returns 503 and other routes return JSON 500s until
  it's back. Indexes are retried before the first vote, so they're never missing when votes are
  written.
- **Connections are reused.** The Mongo client is created once per Lambda cold start, with a
  small pool (5) to stay far below the Atlas free tier's 500-connection limit.
- **Local server hardening:** read/write/idle timeouts and graceful shutdown on Ctrl-C / SIGTERM.
- **Throttling** at API Gateway (20 req/s, burst 50) caps abuse and cost.

## Infrastructure

```
client → API Gateway HTTP API ─→ Lambda (Go, arm64) ─→ MongoDB Atlas M0
         (us-east-2)              (us-east-2)           (AWS us-east-1)
```

The AWS side (API Gateway, Lambda, logs, a budget alert and the artifacts bucket) is defined in
CloudFormation under `deploy/cloudformation/`. The MongoDB server is a free Atlas M0 cluster
created by hand. Everything runs from the Makefile:

```sh
make bootstrap   # once: budget alert + bucket for the Lambda code (needs ALERT_EMAIL)
make deploy      # build the Lambda and deploy the API stack (needs MONGO_URI)
make destroy     # delete the API stack (make destroy-all also removes the bootstrap stack)
```
