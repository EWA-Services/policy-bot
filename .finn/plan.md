# Skip bot logins and cache "not a member" answers in PolicyBot org checks

After this change, PolicyBot sends no org-membership request for `[bot]` logins. It also reuses a "not a member" answer for 10 minutes across events, so it no longer asks again on every event for the same PR.

## Decisions needed

- What to cache: only "not a member" answers, for 10 minutes. Errors are never cached. Positive answers stay per evaluation as today, so a user removed from the org stops counting at once, and a new member counts within 10 minutes. Recommendation: approve. The alternative is to also cache positive answers for 10 minutes.

## Current behaviour

- `NewGitHubMembershipContext` (`pull/github_membership.go:34`) creates the `membership` map again for each evaluation. `server/handler/cross_org.go:44` and `:66` call it once per org per evaluation, so no answer survives to the next event.
- `pull.GlobalCache` (`pull/global_cache.go:24`) is documented as holding only values that cannot go stale. Membership can go stale, so this plan adds a separate cache and does not extend `GlobalCache`.

## Files and changes

- `pull/membership_cache.go` (new): `NonMemberCache` wraps the `hashicorp/golang-lru` v1 cache that the repo already uses. Entries are keyed `org:user` and store an expiry time. It has an injectable `now` for tests, and a nil cache never hits.
  ```go
  func NewNonMemberCache(size int, ttl time.Duration) (*NonMemberCache, error)
  func (c *NonMemberCache) IsNonMember(org, user string) bool
  func (c *NonMemberCache) SetNonMember(org, user string)
  ```
- `pull/github_membership.go`:
  - Add a `nonMembers *NonMemberCache` argument to `NewGitHubMembershipContext`.
  - In `IsOrgMember` (`:80`), return `false, nil` with no request when `user` ends in `[bot]`.
  - Then check the shared cache, and call `SetNonMember` after a `false` answer with no error.
  - `IsTeamMember` is not changed, because the ticket measures only org calls.
- `server/handler/cross_org.go`: add a `nonMembers` argument to `NewCrossOrgMembershipContext` and pass it to both `NewGitHubMembershipContext` calls.
- `server/handler/base.go:33`: add a `NonMemberCache *pull.NonMemberCache` field. Pass it at `:73`. `Simulate` embeds `Base`, so `simulate.go:170` only needs the extra argument.
- `server/server.go:149`: create the cache once per process with `DefaultNonMemberCacheTTL = 10 * time.Minute` and `DefaultNonMemberCacheSize = 10_000`, then set it on `handler.Base`. No new config keys.
- `pull/github_test.go:887`: pass `nil` for the new argument.

## Checks

Automated: `./godelw verify --apply=false` and `go test ./...`. New tests in `pull/github_membership_test.go` use a request-counting `http.RoundTripper`:
- `github-actions[bot]` returns not a member and makes no HTTP request.
- A "not a member" answer is reused by a second `GitHubMembershipContext` within the TTL, and fetched again after the clock passes the TTL.
- A "member" answer is not reused by a second context.
- A 500 response is not cached, and the next call makes a request.

Manual, after the release path from ENG-3566 (fix PR, release-please PR, Infrastructure PR that bumps the image tag in `helm-charts/finn-policy-bot/values-base.yaml`):
- `https://policybot.finn-app.com/api/health` shows the new version.
- Loki `{namespace="policybot", container="generic-app"} |= "/members/"` shows no `[bot]` logins. In an hour with at least 300 evaluations, it shows at most about 600 calls (70% below the ~2,000 on 30 Nov, 08:00 to 09:00 UTC).
- On a PR whose rule requires org membership, an approval from an org member still satisfies the rule.
