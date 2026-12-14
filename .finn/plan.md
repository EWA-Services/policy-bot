# Evaluate branch-chain stacked PRs against their terminal base policy

A PR whose base branch is the head of another open PR is evaluated as `policy-bot: main` (or whichever branch ends the chain). It then gets the normal AI-then-human flow and its own reviewer request. Approval logic does not change: each layer is still evaluated on its own reviews and checks.

## Current behaviour

- `GitHubContext.Branches()` (`pull/github.go:307`) uses only native `Stack.BaseRefName`. If that is not set, it uses the direct base. #453 therefore loads the `reviewed-tables-from-30` policy and every rule is skipped.
- `Locator.IsComplete()` already reloads such PRs through GraphQL, so one extra lookup per chain level is the only new cost.
- `policyBranchesForSkip` already adds the default branch for a non-default base, so the `finn-ai-coder / review` events for #453 are not dropped. I leave it unchanged: a non-default terminal base (`develop`, `prod`) is still covered by the direct base's `.policy.yml`, which the stacked branch inherits from its parent.

## Files and changes

- `pull/stack_chain.go` (new): add `resolveChainBase(ctx, client, owner, repo, pr *v4PullRequest) string`.
  - Runs only when `pr.Stack == nil` and `BaseRefName` is not the default branch.
  - Each step queries `repository.pullRequests(headRefName: $base, states: OPEN, first: 2)` and selects `baseRefName` and `isCrossRepository`. Fork PRs are ignored.
  - Exactly one same-repo match: step to that PR's base. No match: the current branch is the terminal base.
  - Ambiguous match, a cycle (visited set), more than 10 levels, or a query error: return the direct base and log a warning. This is today's behaviour.
- `pull/github.go`:
  - In `NewGitHubContext` after `toV4` (line 171), if the resolved base differs from the direct base, set `pr.Stack = &v4PullRequestStack{BaseRefName: resolved}`. `Branches()`, the config fetch in `base.go:84`, the status context and branch predicates then use it without further changes.
  - Add `DefaultBranchRef { Name }` to the `BaseRepository` GraphQL struct (line 1211) and fill it from REST in `toV4`. This avoids a lookup for PRs that target `main` directly.
- `pull/context.go:87`: update the `Branches()` doc comment to cover branch-chain stacks.
- `pull/testdata/responses/`: add GraphQL fixtures for the chain lookups.

## Checks

Automated: `go test ./...`. New tests in `pull/github_test.go`:
- #453 shape (child, open parent PR, `main`): `Branches()` returns `main`.
- A two-level chain resolves to `main`.
- Native stack metadata wins, and no chain query runs.
- A missing, closed or merged parent keeps the direct base.
- Two open same-repo PRs with the same head keep the direct base.
- A cycle (A to B to A) keeps the direct base and stops.
- A PR that targets `main` directly makes no chain query.
- A non-stacked PR to `release-branch` keeps `release-branch` (extend `TestUnstackedBranchesKeepBase`).
- A query error keeps the direct base.

In `server/handler/eval_context_reviewers_test.go`: two evaluations of a branch-chain PR after AI review passes request exactly one reviewer and post status `policy-bot: main`.

Manual:
- Release with release-please, as in `b6213fe2`.
- Re-run `finn-ai-coder / review` on bigquery-infrastructure #453, or push to it. Confirm `policy-bot: main` is pending and one eligible human reviewer is requested.
