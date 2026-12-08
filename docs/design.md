# Food Tinder Backend — Design notes

## Intent

A REST backend for a "food Tinder" web app (Foodji backend challenge, see `challenge.txt`).
Users swipe/vote on products that the web app fetches directly from Foodji's machine endpoint;
this backend only handles sessions and votes.

The challenge asks for a "well set up project using best practices", "well written and documented
code", an "error resilient design", a README with run instructions, and extra credit for a cloud
deployment. Code should be idiomatic, standard-library first, and easy to read.

## Goals

- `POST` create a session → returns the session's secret token, used as a bearer credential.
- Store/update a vote for a product within a session (one vote per session+product; re-voting overwrites).
- Retrieve all votes for a session.
- Retrieve average score per product across all sessions.
- Persist sessions and votes: MongoDB in Docker locally, **MongoDB Atlas free tier (M0)** in the cloud.
- Same codebase runs as a local HTTP server and as an AWS Lambda behind a public API.
- AWS infrastructure fully defined in CloudFormation; deployable and destroyable with one command each.
  The Atlas cluster is created by hand once (steps under Infrastructure below).

## Non-goals

- Users/accounts, login, token revocation or rotation. (The session token is the only credential.)
- Session expiry/TTL, vote deletion, pagination.
- Multi-environment setup, CI/CD pipeline.
- Managing Atlas as code.

## Anti-goals

- Lambda-only code that can't be run/tested locally without AWS tooling.
- Over-engineering (DI frameworks, generic repositories, hexagonal ceremony) that obscures idiomatic Go.
- Any cost: everything must stay within the AWS free plan and Atlas free tier.

## Constraints

- Go 1.23, AWS CLI v2 (installed). No Terraform, no SAM CLI — deploys use only the AWS CLI.
- **The AWS account is on the AWS "free plan".** An AWS-managed organization policy (SCP) on it:
  - allows only region **`us-east-2` (Ohio)** for Lambda, API Gateway, EC2/VPC, etc.;
  - **denies DocumentDB** (`rds:CreateDBCluster` with engine `docdb`) — verified with
    `aws iam simulate-principal-policy`. This is why DocumentDB was dropped.
  - allows everything the templates use in `us-east-2`: CloudFormation, S3, IAM roles, Lambda,
    API Gateway, CloudWatch Logs, Budgets.
- **Atlas M0 is not offered in `us-east-2`.** M0 on AWS is only in `us-east-1`, `us-west-2`,
  `ca-central-1`, `eu-west-1` → cluster goes in **`US_EAST_1`** (≈10–15 ms from Ohio).
- Atlas M0 limits (all far above review needs): 0.5 GB storage, 500 connections, 100 ops/s,
  MongoDB 8.0, one M0 per Atlas project, auto-pauses after 30 days with no connections.
  `$group/$avg` aggregation is supported.
- Lambda outbound IPs aren't fixed → Atlas IP access list must be `0.0.0.0/0` (set by hand in Atlas). Protection is a
  dedicated DB user with a strong random password + TLS (always on in Atlas). See Known limitations.

## Approaches considered

**Database**
- *MongoDB Atlas free tier* (chosen): $0 permanently, same driver/code as local Mongo, no VPC on
  the AWS side, aggregation fits the "average score" requirement in one query.
- *DocumentDB*: originally chosen; blocked by the AWS free-plan SCP. Would require upgrading the
  account to the paid plan (~$2/day) plus a VPC for Lambda.
- *DynamoDB*: allowed and free, but averages need hand-maintained running sums/counts with
  correction on vote changes, and no Mongo locally.

**Product validation**
- *Accept product ids as given* (the first decision): simplest; the frontend already gets its
  products from Foodji, and an outside call in the vote path costs latency and availability. We
  considered validation out of scope at first.
- *Validate against the Foodji machine endpoint* (chosen later): we added it so stored votes stay
  tied to the actual business data, not any string a client sends. `vote.Service` depends on a
  `Catalog` interface; `internal/foodji` implements it with the machine's product ids cached in
  memory:
  - refreshed lazily during a vote once older than `CATALOG_TTL` (15 min), never by a background
    timer, since a Lambda is frozen between requests;
  - an id missing from the list triggers one refetch, in case Foodji just added it;
  - Foodji is called at most once a minute per instance, so junk ids or an outage can't make
    every vote wait on it; each call has a 5 s timeout and the body is capped at 4 MiB;
    a non-200, malformed JSON or an answer with no products counts as a failed fetch;
  - concurrent votes on a cold instance share one fetch (a mutex is held across it);
  - if Foodji fails, the last list keeps being used; with no list ever loaded the vote fails fast
    with `503 unavailable`;
  - the check runs after input validation, so a bad score or id never reaches the network;
  - reads (`/votes`, `/products/...`) are not checked: they only return validated votes.
  Considered and dropped: a cache in MongoDB shared by all instances (more moving parts for a
  list that one GET returns), and calling Foodji on every vote (adds its latency and outages to
  every vote).

**How the client identifies its session**
- *Session token as a bearer credential* (chosen): `POST /sessions` returns a random token that
  the client sends as `Authorization: Bearer <token>`; routes are `/votes` and
  `/votes/{productId}`. Holding the token is what lets someone read and change a session's votes,
  so it is handled as one: 256 bits from `crypto/rand`, kept out of URLs (which end up in access
  logs, browser history and proxies), returned once with `Cache-Control: no-store`, never echoed
  back, and stored only as its SHA-256. Every failure is the same `401` with
  `WWW-Authenticate: Bearer`, checked before the request body.
- *Session id in the path* (`/sessions/{id}/votes/...`, the first version): a plain REST resource
  layout, easy to try with `curl`. But a UUID v4 in a URL is a credential that leaks wherever URLs
  are logged, and an unknown id answered `404`, which tells apart ids that exist.

**Infrastructure as code**
- *CloudFormation (SAM transform) for AWS; Atlas M0 created by hand* (chosen): AWS-native, state
  managed by AWS (no local state file holding secrets), only the AWS CLI required; Atlas M0 is a
  ~3-minute one-time setup (steps under Infrastructure below).
- *CloudFormation for everything*: MongoDB's `MongoDB::Atlas::*` registry types exist and support
  M0, but need activating per account, an execution role, and the Atlas API key in Secrets Manager
  — the most fragile part of the setup.
- *Terraform*: one tool covers AWS + Atlas cleanly, but adds a tool and a local state file with the
  DB password.

**Application shape**
- *A. Standard library `net/http` (Go 1.22+ pattern routing) + Lambda proxy adapter* (chosen):
  one `http.Handler` served by `ListenAndServe` locally and wrapped by
  `github.com/awslabs/aws-lambda-go-api-proxy` (`httpadapter.NewV2`) on Lambda. Plain `curl`
  locally, idiomatic Go for learning and review.
- *B. Native Lambda event handlers*: Lambda-coupled, needs SAM/emulator locally, awkward to test.
- *C. Framework (Gin/Echo/Chi) + adapter*: less code, but teaches the framework rather than Go;
  the stdlib router covers this API.

## Decided "how"

- Go, stdlib `net/http` + `log/slog`; official MongoDB Go driver (one major version, consistently).
- Two entrypoints sharing one handler: `cmd/api` (local server) and `cmd/lambda` (Lambda).
- MongoDB in Docker Compose locally; Atlas M0 in the cloud. The app only knows `MONGO_URI` — no
  Atlas- or Lambda-specific code paths in storage.
- **CloudFormation** for all AWS resources, with the SAM transform (`AWS::Serverless-2016-10-31`)
  for the Lambda + HTTP API. Deployed with `aws cloudformation package` / `deploy` (no SAM CLI).
  Atlas is not managed as code.
- Public API via **API Gateway HTTP API** (payload format 2.0).
- Lambda runtime `provided.al2023`, `arm64`, binary named `bootstrap`, **not in a VPC**.
- Mongo connection string passed to the stack as a `NoEcho` parameter and set as a Lambda
  environment variable. A review-only shortcut (production would use Secrets Manager / SSM; the
  value is still visible in the Lambda console).
- The Makefile passes `--profile` and `--region` explicitly (Make variables `PROFILE` / `REGION`)
  instead of inheriting `AWS_PROFILE` / `AWS_REGION` from the shell, so a deploy never lands in
  another account by accident.

## API

| Method | Path | Body | Success | Notes |
|---|---|---|---|---|
| `POST` | `/sessions` | — | `201 {"token","createdAt"}` | token = 32 random bytes, base64url (43 chars); `Cache-Control: no-store` |
| `PUT` | `/votes/{productId}` | `{"score": int}` | `200` with stored vote | bearer token; upsert; `400` if score invalid; `404 unknown_product` if not on the Foodji machine; `503` if the product list never loaded |
| `GET` | `/votes` | — | `200 {"votes":[{productId,score,updatedAt}]}` | bearer token; empty list if no votes |
| `GET` | `/products/scores` | — | `200 {"scores":[{productId,averageScore,voteCount}]}` | only products with ≥1 vote; sorted by productId |
| `GET` | `/products/{productId}/score` | — | `200 {productId,averageScore,voteCount,distribution}` | counts per score 1–5, never individual votes; no votes → `averageScore: null` |
| `GET` | `/health` | — | `200 {"status":"ok"}` | pings DB; `503` if unreachable |

- **Score scale: integer 1–5.** ("Average score" implies a numeric scale; it is kept as
  a single constant so it's trivial to change.)
- Errors are always JSON: `{"error": {"code": "unauthorized", "message": "..."}}`.
- The `/votes` routes need `Authorization: Bearer <token>` (scheme case-insensitive). A missing,
  malformed or unknown token → `401` with `WWW-Authenticate: Bearer`, before the body is read.
  Responses never contain the token or the session id.
- `productId` is any non-empty string ≤ 128 chars. A vote's product must also be listed by the
  Foodji machine; reads accept any id.
- Unknown routes → `404`, wrong method → `405` (stdlib mux does this).

## Data model

- `sessions`: `{ _id: <hex SHA-256 of the token>, createdAt }`. The token itself is never stored,
  so a database dump holds no usable credentials. A plain SHA-256 is enough because the token is
  256 random bits: there is nothing to brute-force.
- `votes`: `{ _id: ObjectId, sessionId, productId, score, createdAt, updatedAt }` (`sessionId` is
  the token hash above)
  - unique index `{sessionId: 1, productId: 1}` → guarantees one vote per pair; upsert via
    `FindOneAndUpdate(filter, {$set: {score, updatedAt}, $setOnInsert: {createdAt}}, upsert=true,
    returnDocument=after)`, which returns the stored vote in the same round trip.
  - index `{productId: 1}` for the aggregation.
- Indexes created idempotently at startup (`CreateMany` is a no-op if they exist); if the database
  is unreachable then, startup continues and creation is retried before the first vote write.

## Project structure

```
cmd/api/main.go           local HTTP server, graceful shutdown on SIGINT/SIGTERM
cmd/lambda/main.go        Lambda entrypoint (httpadapter.NewV2)
internal/config/          env-based config (MONGO_URI, MONGO_DB, PORT, timeouts, FOODJI_MACHINE_URL, CATALOG_TTL)
internal/vote/            domain types, validation, sentinel errors, Service (business logic),
                          Repository and Catalog interfaces
internal/foodji/          Catalog backed by the Foodji machine's product list (in-memory cache)
internal/storage/mongo/   Repository implementation, index setup
internal/httpapi/         router, handlers, JSON helpers, middleware (recover, request log, request id)
deploy/cloudformation/bootstrap.yaml  long-lived: AWS Budget + email alerts, S3 artifacts bucket
deploy/cloudformation/app.yaml        SAM template: Lambda, HTTP API, IAM role, log group
docs/openapi.yaml         API description
docker-compose.yml        Mongo for local dev
Makefile                  run, test, test-integration, build-lambda, bootstrap, deploy, destroy
README.md
```

Dependencies flow one way: `httpapi → vote → (Repository interface) ← storage/mongo`. `cmd/*` wire them.

## Error resilience

- Mongo client created once at init and reused across Lambda invocations (cold start only);
  small pool (`maxPoolSize` ≈ 5) to stay well under the M0 500-connection cap.
- Every DB call bounded by a context timeout derived from the request context.
- Panic-recovery middleware → `500` JSON, logged with request id.
- Structured JSON logs via `slog` (request id, method, path, status, duration).
- Input validation before any DB access; domain errors mapped to HTTP status in one place.
- Request body size limit and `DisallowUnknownFields` on JSON decoding.
- Foodji product list: cached, refetched at most once a minute, 5 s timeout; a Foodji outage
  falls back to the last list, and only a never-loaded list fails votes (fast `503`).
- Votes are idempotent (upsert + unique index), so client retries are safe.
- Local server: `http.Server` read/write timeouts and graceful shutdown.
- API Gateway stage throttling set low (rate 20 rps / burst 50) to cap abuse and stay under M0's 100 ops/s.

## Infrastructure

All AWS resources in `us-east-2`, deployed with the AWS CLI from the Makefile.

**Atlas (manual, one time)**
- Free Atlas account → project → **M0 cluster on AWS `us-east-1`** → database user with a strong
  generated password and `readWrite` on the app database only → Network Access `0.0.0.0/0`
  → copy the `mongodb+srv://` connection string.
- It is exported as `MONGO_URI` in the shell for `make deploy`; it is never committed.

**Bootstrap stack — `deploy/cloudformation/bootstrap.yaml`** (stack `food-tinder-bootstrap`)
- Long-lived; deployed once, first, and not removed by `make destroy`, so alerts survive app teardown.
- `AWS::Budgets::Budget`: monthly COST budget, limit **$10**, `CostTypes`
  with **`IncludeCredit: false`** — otherwise the $100 credits net spend to $0 and alerts never fire.
  Email subscriber (`ALERT_EMAIL`): actual > 50%, actual > 100%, forecasted > 100%.
  (Budget email subscribers are notified directly; there is no confirmation step.)
- `AWS::S3::Bucket` for Lambda deployment artifacts (private, public access blocked, lifecycle rule
  expiring old objects). Output: bucket name, used by `aws cloudformation package`.
  `make destroy-all` empties the bucket and removes this stack too.

**App stack — `deploy/cloudformation/app.yaml`** (stack `food-tinder-app`, SAM transform)
- Parameters: `MongoUri` (`NoEcho: true`), `MongoDatabase` (default `foodtinder`).
- `AWS::Serverless::Function`: `CodeUri` pointing at the build dir containing `bootstrap`,
  `Runtime: provided.al2023`, `Architectures: [arm64]`, `Handler: bootstrap`, modest memory
  (e.g. 128–256 MB) and a 15 s timeout (room for a 5 s Foodji fetch plus the database calls),
  env vars `MONGO_URI`/`MONGO_DB`, not in a VPC (it needs internet access to reach Foodji).
  SAM creates the execution role with basic logging permissions.
- Explicit `AWS::Logs::LogGroup` `/aws/lambda/<function>` with 7-day retention, so logs are removed
  with the stack (an implicit group would outlive it and keep logs forever).
- `AWS::Serverless::HttpApi`: catch-all route (`$default` / `/{proxy+}` `ANY`) → the function
  (payload format 2.0), default stage auto-deploy, throttling (rate 20 / burst 50),
  CORS allowing any origin, `GET, POST, PUT, OPTIONS` and the `Authorization` header.
- Output: API base URL.
- Deploy: `go build` (`GOOS=linux GOARCH=arm64 CGO_ENABLED=0`, `-tags lambda.norpc`) →
  `aws cloudformation package --s3-bucket <bootstrap bucket>` → `aws cloudformation deploy
  --capabilities CAPABILITY_IAM CAPABILITY_AUTO_EXPAND --parameter-overrides MongoUri=$MONGO_URI`.
- Destroy: `aws cloudformation delete-stack` + wait.

## Deployment flow

1. Build and test everything locally (Docker Mongo).
2. `make bootstrap` (budget alerts + artifacts bucket).
3. Create the Atlas M0 cluster (see Infrastructure above), then export `MONGO_URI`.
4. `make deploy`, then `make smoke URL=...`: the same end-to-end `curl` checks run against the
   local server and the live API.
5. It can stay running at $0. `make destroy` removes it. If no requests reach it for 30 days,
   Atlas pauses the cluster (resume in the Atlas UI).

## Testing

- Unit tests: `vote` service with an in-memory repository; `httpapi` handlers with `httptest`
  (status codes, error JSON, validation, database failures); `foodji` against a fake machine
  served by `httptest`, with a manual clock. No unit test calls the real Foodji endpoint.
- Integration tests for `storage/mongo` and `app` against Docker Compose Mongo, skipped unless
  `MONGO_TEST_URI` is set.
- `go vet` and `gofmt` clean; `make test` runs unit tests only.

## Known limitations

Shortcuts acceptable for a review deployment, with what production would do instead:

- Atlas IP access list is `0.0.0.0/0`; production would use a NAT gateway (fixed IP) or Atlas
  private endpoints.
- The connection string is a Lambda environment variable; production would use Secrets Manager
  or SSM Parameter Store.
- A session token is the only credential: a leaked token gives access to that session's votes,
  and tokens can't be revoked or rotated.
- Sessions never expire (a TTL index on `createdAt` would fix it).
- Unknown routes and wrong methods get the router's plain-text 404/405 instead of JSON.
- Atlas pauses an M0 cluster after 30 days without connections; resume it in the Atlas UI.
