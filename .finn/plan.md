# Skip PolicyBot status posts that would not change the commit

When the commit already shows the same `policy-bot: <branch>` state and description, PolicyBot does not post the status again. It still posts every changed status. Reviewer requests and review dismissal (`RunPostEvaluateActions`) still run after every evaluation.

## Current behaviour

- `EvalContext.PostStatus` (`server/handler/eval_context.go:186`) calls `CreateStatus` on every evaluation. With insecure checks on, it posts twice.
- The FINN policies synced from EWA-Actions use `has_status`, so evaluations often read commit statuses already (`pull/github.go:848`). That read keeps the state but drops the description.
- A per-pod memory alone can leave a wrong status. Pod A posts `pending`, pod B posts `success`, a CI rerun follows, and pod A computes `pending` again. Its memory says `pending` is set, so it skips, and the commit stays `success`.

## How a post is skipped

Each context (secure and insecure) is checked separately. PolicyBot skips the post when one of these holds:

1. The evaluation already read the commit statuses, and GitHub's state and description for this context equal the new values. This is correct on either replica.
2. The evaluation did not read statuses, the trigger is `common.TriggerStatus`, and the pod's memory for owner/repo/sha/context equals the new state, description and target URL. Without a status predicate, a CI event cannot change the result. Review, comment and PR triggers always post.

Otherwise PolicyBot posts. It records the value only after `CreateStatus` succeeds and logs each skip at debug level.

## Files and changes

- `server/handler/posted_status_cache.go` (new): `PostedStatusCache` on `hashicorp/golang-lru`, 10,000 entries. A nil cache is safe to call, as in `SeenPolicyCache`.
- `server/handler/eval_context.go`: add a `PostedStatuses` field and an unexported trigger field that `ParseConfig` sets. Apply the rules above in `PostStatus`.
- `pull/github.go:848`: `getStatuses` also keeps each description. Add `FetchedStatus(context) (state, desc string, ok bool)`, with `ok=false` until `LatestStatuses` has run. The handler uses a type assertion, so `pull.Context` and its mocks do not change.
- `server/handler/status.go:71`: for PolicyBot's own status events, record the event in the cache before returning. A pod then learns about posts from the other replica.
- `server/handler/base.go:33,85` and `server/server.go:175`: create one cache and pass it into each `EvalContext`, as with `ReviewerRequests`.

```go
type PostedStatusKey struct{ Owner, Repo, SHA, Context string }
type PostedStatus struct{ State, Description, TargetURL string }
```

## Checks

Automated: `./godelw verify` and `go test ./server/... ./pull/...`. New tests in `server/handler/posted_status_test.go` use an `httptest` server that counts `POST /statuses`:
- A status-triggered repeat with a matching memory entry sends no POST.
- A changed state or description is posted.
- A review-triggered evaluation posts even when the memory matches.
- A fetched status equal to the new one is skipped. A different fetched status is posted even when the memory matches (cross-replica case).
- A failed POST is not recorded, so the next evaluation posts again.
- The secure and insecure contexts are tracked separately.
- `pull/github_test.go`: `FetchedStatus` returns the description after `LatestStatuses`, and `ok=false` before.

Manual:
- Release with the fix PR, then `release: policy-bot <version>`, then the image tag change in `helm-charts/finn-policy-bot/values-base.yaml`. Confirm `/api/health` shows the new version.
- Run the ticket's Loki queries for an hour with at least 300 evaluations. Status POSTs divided by distinct `Setting ... status` lines must be 1.3 or less.
- On a test PR, approve and then dismiss the approval. The status goes `pending`, then `success`, then `pending`.
