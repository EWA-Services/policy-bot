// Copyright 2026 Palantir Technologies, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package handler

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-github/v92/github"
	"github.com/palantir/policy-bot/policy/common"
	"github.com/palantir/policy-bot/policy/reviewer"
	"github.com/palantir/policy-bot/pull"
	"github.com/palantir/policy-bot/pull/pulltest"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReconcileReviewRequestsDoesNotRequestCurrentHeadReviewer(t *testing.T) {
	prctx := newReviewerBlockerContext()
	prctx.results = append(prctx.results, reviewerBlockerResult{
		blockers: []*pull.Reviewer{{Type: pull.ReviewerUser, Name: "late-approver"}},
	})
	client, requests := newReviewerRequestClient(t)

	ec := newReviewerEvalContext(client, prctx)
	err := ec.reconcileReviewRequests(context.Background(), fixedSelection(reviewer.Selection{Users: []string{"late-approver"}}))

	require.NoError(t, err)
	assert.Empty(t, requests.all())
	assert.Equal(t, 1, prctx.calls)
}

func TestReconcileReviewRequestsPostsMissingReviewers(t *testing.T) {
	prctx := newReviewerBlockerContext(nil)
	client, requests := newReviewerRequestClient(t, http.StatusCreated)

	ec := newReviewerEvalContext(client, prctx)
	err := ec.reconcileReviewRequests(context.Background(), fixedSelection(reviewer.Selection{
		Users: []string{"zoe", "amy", "amy"},
		Teams: []string{"beta", "alpha", "alpha"},
	}))

	require.NoError(t, err)
	assert.Equal(t, []recordedReviewerRequest{{
		Method: http.MethodPost,
		Path:   "/repos/pulltest/context/pulls/1/requested_reviewers",
		Body: github.ReviewersRequest{
			Reviewers:     []string{"amy", "zoe"},
			TeamReviewers: []string{"alpha", "beta"},
		},
	}}, requests.all())
}

func TestReconcileReviewRequestsUsesCoordinatorLedgerAcrossEvaluations(t *testing.T) {
	tests := map[string]struct {
		statuses         []int
		firstHasError    bool
		expectedRequests int
	}{
		"successful request": {
			statuses:         []int{http.StatusCreated},
			expectedRequests: 1,
		},
		"definite rejection": {
			statuses:         []int{http.StatusUnprocessableEntity, http.StatusCreated},
			firstHasError:    true,
			expectedRequests: 2,
		},
		"ambiguous server failure": {
			statuses:         []int{http.StatusInternalServerError},
			firstHasError:    true,
			expectedRequests: 1,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			coordinator := NewReviewerRequestCoordinator()
			client, requests := newReviewerRequestClient(t, test.statuses...)
			selection := reviewer.Selection{Users: []string{"amy"}}

			first := newReviewerEvalContext(client, newReviewerBlockerContext(nil))
			first.ReviewerRequests = coordinator
			firstError := first.reconcileReviewRequests(context.Background(), fixedSelection(selection))
			if test.firstHasError {
				require.Error(t, firstError)
			} else {
				require.NoError(t, firstError)
			}

			second := newReviewerEvalContext(client, newReviewerBlockerContext(nil))
			second.ReviewerRequests = coordinator
			require.NoError(t, second.reconcileReviewRequests(context.Background(), fixedSelection(selection)))

			assert.Len(t, requests.all(), test.expectedRequests)
		})
	}
}

func TestReconcileReviewRequestsRetainsAttemptAfterTransportFailure(t *testing.T) {
	transport := &errorRoundTripper{}
	client, err := github.NewClient(github.WithTransport(transport))
	require.NoError(t, err)
	coordinator := NewReviewerRequestCoordinator()
	selection := reviewer.Selection{Users: []string{"amy"}}

	first := newReviewerEvalContext(client, newReviewerBlockerContext(nil))
	first.ReviewerRequests = coordinator
	require.Error(t, first.reconcileReviewRequests(context.Background(), fixedSelection(selection)))

	second := newReviewerEvalContext(client, newReviewerBlockerContext(nil))
	second.ReviewerRequests = coordinator
	require.NoError(t, second.reconcileReviewRequests(context.Background(), fixedSelection(selection)))

	assert.Equal(t, 1, transport.calls)
}

func TestReconcileReviewRequestsRetainsAttemptAfterSuccessfulResponseDecodeFailure(t *testing.T) {
	requestCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"malformed"`))
	}))
	t.Cleanup(server.Close)

	baseURL := server.URL + "/"
	client, err := github.NewClient(github.WithURLs(&baseURL, &baseURL))
	require.NoError(t, err)
	coordinator := NewReviewerRequestCoordinator()
	selection := reviewer.Selection{Users: []string{"amy"}}

	first := newReviewerEvalContext(client, newReviewerBlockerContext(nil))
	first.ReviewerRequests = coordinator
	require.Error(t, first.reconcileReviewRequests(context.Background(), fixedSelection(selection)))

	second := newReviewerEvalContext(client, newReviewerBlockerContext(nil))
	second.ReviewerRequests = coordinator
	require.NoError(t, second.reconcileReviewRequests(context.Background(), fixedSelection(selection)))

	assert.Equal(t, 1, requestCount)
}

func TestReconcileReviewRequestsReturnsRequestError(t *testing.T) {
	prctx := newReviewerBlockerContext(nil)
	client, requests := newReviewerRequestClient(t, http.StatusUnprocessableEntity)

	ec := newReviewerEvalContext(client, prctx)
	err := ec.reconcileReviewRequests(context.Background(), fixedSelection(reviewer.Selection{Users: []string{"amy"}}))

	var githubError *github.ErrorResponse
	require.ErrorAs(t, err, &githubError)
	assert.Equal(t, "request failed 1", githubError.Message)
	assert.Len(t, requests.all(), 1)
	assert.Equal(t, 1, prctx.calls)
}

func TestReconcileReviewRequestsFailsClosedOnInitialReadError(t *testing.T) {
	blockersError := stderrors.New("reviewer blockers unavailable")
	prctx := newReviewerBlockerResultContext(reviewerBlockerResult{err: blockersError})
	client, requests := newReviewerRequestClient(t, http.StatusCreated)

	ec := newReviewerEvalContext(client, prctx)
	err := ec.reconcileReviewRequests(context.Background(), fixedSelection(reviewer.Selection{Users: []string{"amy"}}))

	assert.ErrorIs(t, err, blockersError)
	assert.Empty(t, requests.all())
}

func TestRequestReviewsDoesNotDriftWhenEarlierRuleCompletes(t *testing.T) {
	collaborators := []*pull.Collaborator{
		{Name: "lead-a"}, {Name: "lead-b"}, {Name: "lead-c"},
		{Name: "primary-a"}, {Name: "primary-b"},
		{Name: "second-a"}, {Name: "second-b"}, {Name: "second-c"},
	}
	leadRule := &common.Result{
		Name:     "lead approval",
		Status:   common.StatusPending,
		Requires: common.RequiresResult{Count: 1},
		ReviewRequestRule: &common.ReviewRequestRule{
			Users:          []string{"lead-a", "lead-b", "lead-c"},
			RequestedCount: 1,
			Mode:           common.RequestModeRandomUsers,
		},
	}
	primaryRule := &common.Result{
		Name:     "primary approval",
		Status:   common.StatusPending,
		Requires: common.RequiresResult{Count: 1},
		ReviewRequestRule: &common.ReviewRequestRule{
			Users:          []string{"primary-a", "primary-b"},
			RequestedCount: 1,
			Mode:           common.RequestModeRandomUsers,
		},
	}
	secondRule := &common.Result{
		Name:     "second approval",
		Status:   common.StatusPending,
		Requires: common.RequiresResult{Count: 1},
		ReviewRequestRule: &common.ReviewRequestRule{
			Users:          []string{"second-a", "second-b", "second-c"},
			RequestedCount: 1,
			Mode:           common.RequestModeRandomUsers,
		},
	}

	baseTime := time.Date(2026, 11, 23, 14, 24, 0, 0, time.UTC)
	for offset := 0; offset < 20; offset++ {
		prctx := newReviewerBlockerContext(nil)
		prctx.AuthorValue = "author"
		prctx.CreatedAtValue = baseTime.Add(time.Duration(offset) * time.Second)
		prctx.CollaboratorsValue = collaborators

		client, requests := newReviewerRequestClient(t, http.StatusCreated, http.StatusCreated)
		ec := newReviewerEvalContext(client, prctx)

		require.NoError(t, ec.requestReviews(context.Background(), []*common.Result{leadRule, primaryRule, secondRule}))
		require.Len(t, requests.all(), 1)
		initialReviewers := requests.all()[0].Body.Reviewers
		require.Len(t, initialReviewers, 3)

		blockers := make([]*pull.Reviewer, 0, len(initialReviewers))
		for _, user := range initialReviewers {
			blockers = append(blockers, &pull.Reviewer{Type: pull.ReviewerUser, Name: user})
		}
		prctx.results = append(prctx.results, reviewerBlockerResult{blockers: blockers})

		require.NoError(t, ec.requestReviews(context.Background(), []*common.Result{primaryRule, secondRule}))
		assert.Len(t, requests.all(), 1, "offset=%d: completing an earlier rule must not request additional reviewers", offset)
	}
}

const (
	testAppName       = "finn-policy-bot"
	landingRuleName   = "frontend approver approval"
	landingSeededPick = "avinashv-finn"
	landingNextPick   = "poom"
)

func newLandingContext(results ...reviewerBlockerResult) *reviewerBlockerContext {
	prctx := newReviewerBlockerResultContext(results...)
	prctx.OwnerValue = "EWA-Services"
	prctx.RepoValue = "FINN-Landing-App"
	prctx.NumberValue = 53
	prctx.AuthorValue = "maksimb-finn"
	prctx.CreatedAtValue = time.Date(2026, 11, 27, 10, 4, 13, 0, time.UTC)
	prctx.StateValue = "open"
	prctx.HeadSHAValue = "52e874d"
	prctx.BranchHeadName = "codex/feat/fe-2749"
	prctx.BranchBaseName = "main"
	prctx.CollaboratorsValue = []*pull.Collaborator{
		{Name: "AymenSakouhi"}, {Name: "avinashv-finn"}, {Name: "jai"}, {Name: "maksimb-finn"}, {Name: "poom"},
	}
	return prctx
}

func landingPendingResult() common.Result {
	return common.Result{
		Name:   "policy",
		Status: common.StatusPending,
		Children: []*common.Result{{
			Name:     landingRuleName,
			Status:   common.StatusPending,
			Requires: common.RequiresResult{Count: 1},
			ReviewRequestRule: &common.ReviewRequestRule{
				Users:          []string{"jai", "poom", "maksimb-finn", "AymenSakouhi", "avinashv-finn"},
				RequestedCount: 1,
				Mode:           common.RequestModeRandomUsers,
			},
		}},
	}
}

func userBlockers(names ...string) []*pull.Reviewer {
	reviewers := make([]*pull.Reviewer, 0, len(names))
	for _, name := range names {
		reviewers = append(reviewers, &pull.Reviewer{Type: pull.ReviewerUser, Name: name})
	}
	return reviewers
}

func requestedUsers(requests []recordedReviewerRequest) []string {
	var users []string
	for _, request := range requests {
		users = append(users, request.Body.Reviewers...)
	}
	return users
}

func TestEvaluateRequestsOnceOnReviewAndCommentTriggers(t *testing.T) {
	for name, trigger := range map[string]common.Trigger{
		"review":  common.TriggerReview,
		"comment": common.TriggerComment,
	} {
		t.Run(name, func(t *testing.T) {
			prctx := newLandingContext(
				reviewerBlockerResult{},
				reviewerBlockerResult{blockers: userBlockers(landingSeededPick), requestedByApp: []string{landingSeededPick}},
			)
			client, requests := newReviewerRequestClient(t, http.StatusCreated)

			require.NoError(t, newLandingEvalContext(t, client, prctx).Evaluate(context.Background(), trigger))
			assert.Equal(t, []string{landingSeededPick}, requestedUsers(requests.all()))

			secondReplica := newLandingEvalContext(t, client, prctx)
			require.NoError(t, secondReplica.Evaluate(context.Background(), trigger))
			assert.Len(t, requests.all(), 1)
			assert.Equal(t, []string{testAppName + "[bot]", testAppName + "[bot]"}, prctx.appLogins)
		})
	}
}

func TestRequestReviewsRequestsNextCandidateWhenSeededPickIsRequestedByAnotherActor(t *testing.T) {
	unblocked := newLandingContext(reviewerBlockerResult{})
	client, requests := newReviewerRequestClient(t, http.StatusCreated)
	require.NoError(t, newReviewerEvalContext(client, unblocked).requestReviewsForResult(context.Background(), landingPendingResult()))
	require.Equal(t, []string{landingSeededPick}, requestedUsers(requests.all()), "seeded pick changed; fixture no longer mirrors #53")

	client, requests = newReviewerRequestClient(t, http.StatusCreated)
	prctx := newLandingContext(reviewerBlockerResult{blockers: userBlockers(landingSeededPick, landingSeededPick)})
	require.NoError(t, newReviewerEvalContext(client, prctx).requestReviewsForResult(context.Background(), landingPendingResult()))
	assert.Equal(t, []string{landingNextPick}, requestedUsers(requests.all()))
}

func TestEvaluateDoesNotFanOutAcrossTriggers(t *testing.T) {
	afterAppRequest := map[string]reviewerBlockerResult{
		"app request pending or answered by a comment review": {
			blockers:       userBlockers(landingSeededPick, landingSeededPick),
			requestedByApp: []string{landingSeededPick},
		},
		"author also requested another reviewer": {
			blockers:       userBlockers(landingSeededPick, landingSeededPick, "jai", "jai"),
			requestedByApp: []string{landingSeededPick},
		},
	}
	for name, state := range afterAppRequest {
		t.Run(name, func(t *testing.T) {
			client, requests := newReviewerRequestClient(t)
			for _, trigger := range []common.Trigger{
				common.TriggerCommit,
				common.TriggerPullRequest,
				common.TriggerReview,
				common.TriggerComment,
			} {
				prctx := newLandingContext(state)
				require.NoError(t, newLandingEvalContext(t, client, prctx).Evaluate(context.Background(), trigger))
				assert.Equal(t, 1, prctx.calls, "trigger %s must evaluate reviewer requests", trigger)
			}
			assert.Empty(t, requests.all())
		})
	}
}

func TestEvaluateRequestsReviewerWhenPullRequestJoinsStack(t *testing.T) {
	prctx := newLandingContext(reviewerBlockerResult{})
	prctx.BranchBaseName = "codex/feat/fe-2748-rates"
	client, requests := newReviewerRequestClient(t, http.StatusCreated)
	ec := newLandingEvalContext(t, client, prctx)

	opened, ok := pullRequestTrigger("opened")
	require.True(t, ok)
	require.NoError(t, ec.Evaluate(context.Background(), opened))
	assert.Empty(t, requests.all(), "the rule does not apply while the PR targets another branch")
	assert.Equal(t, 0, prctx.calls)

	prctx.BranchBaseName = "main"
	stacked, ok := pullRequestTrigger("stacked")
	require.True(t, ok)
	require.NoError(t, ec.Evaluate(context.Background(), stacked))
	require.NotNil(t, ec.Status)
	assert.Equal(t, "pending", ec.Status.GetState())
	assert.Equal(t, []string{landingSeededPick}, requestedUsers(requests.all()))
}

func TestEvaluateRequestsOneReviewerOnBranchChainStack(t *testing.T) {
	prctx := &branchChainContext{
		reviewerBlockerContext: newLandingContext(
			reviewerBlockerResult{},
			reviewerBlockerResult{blockers: userBlockers(landingSeededPick), requestedByApp: []string{landingSeededPick}},
		),
		branches: newBranchChainGitHubContext(t),
	}
	prctx.LatestStatusesValue = map[string]string{"finn-ai-coder / review": "success"}
	client, requests := newReviewerRequestClient(t, http.StatusCreated)

	for range 2 {
		ec := newLandingEvalContext(t, client, prctx.reviewerBlockerContext)
		ec.PullContext = prctx
		ec.Config.Config = parseConfig(t, aiThenHumanPolicy)
		require.NoError(t, ec.Evaluate(context.Background(), common.TriggerStatus))
		require.NotNil(t, ec.Status)
		assert.Equal(t, "policy-bot: main", ec.Status.GetContext())
		assert.Equal(t, "pending", ec.Status.GetState())
	}
	assert.Equal(t, []string{landingSeededPick}, requestedUsers(requests.all()))
}

const aiThenHumanPolicy = `
policy:
  approval:
    - frontend approver approval
approval_rules:
  - name: frontend approver approval
    if:
      targets_branch:
        pattern: ^(main|master|develop|prod)$
      has_status:
        conclusions: [success]
        statuses: [finn-ai-coder / review]
    options:
      request_review:
        enabled: true
        mode: random-users
        count: 1
    requires:
      count: 1
      users: [jai, poom, maksimb-finn, AymenSakouhi, avinashv-finn]
`

type branchChainContext struct {
	*reviewerBlockerContext
	branches pull.Context
}

func (c *branchChainContext) Branches() (string, string) {
	return c.branches.Branches()
}

func newBranchChainGitHubContext(t *testing.T) pull.Context {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/repos/EWA-Services/FINN-Landing-App/branches/codex/feat/fe-2748-rates" {
			_, _ = w.Write([]byte(`{"name":"codex/feat/fe-2748-rates","protected":false}`))
			return
		}
		var body struct{ Query string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		if strings.Contains(body.Query, "pullRequests(") {
			_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequests":{"nodes":[{"baseRefName":"main","isCrossRepository":false}]}}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequest":{
			"author":{"login":"maksimb-finn"},"title":"stacked","createdAt":"2026-11-27T10:04:13Z","state":"OPEN",
			"isCrossRepository":false,"isDraft":false,"headRefOid":"52e874d","headRefName":"reviewed-tables-from-30",
			"headRepository":{"name":"FINN-Landing-App","owner":{"login":"EWA-Services"}},
			"baseRefName":"codex/feat/fe-2748-rates",
			"baseRepository":{"databaseId":1,"defaultBranchRef":{"name":"main"}},
			"stack":null,"changedFiles":1}}}}`))
	}))
	t.Cleanup(server.Close)

	baseURL := server.URL + "/"
	client, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(&baseURL, nil))
	require.NoError(t, err)

	prctx, err := pull.NewGitHubContext(context.Background(), nil, nil, client,
		githubv4.NewEnterpriseClient(server.URL, server.Client()),
		pull.Locator{Owner: "EWA-Services", Repo: "FINN-Landing-App", Number: 53})
	require.NoError(t, err)
	return prctx
}

const landingPolicy = `
policy:
  approval:
    - frontend approver approval
approval_rules:
  - name: frontend approver approval
    if:
      targets_branch:
        pattern: ^(main|master|develop)$
    options:
      request_review:
        enabled: true
        mode: random-users
        count: 1
    requires:
      count: 1
      users: [jai, poom, maksimb-finn, AymenSakouhi, avinashv-finn]
`

func newLandingEvalContext(t *testing.T, client *github.Client, prctx *reviewerBlockerContext) *EvalContext {
	ec := newReviewerEvalContext(client, prctx)
	ec.Options = &PullEvaluationOptions{StatusCheckContext: "policy-bot"}
	ec.Config = FetchedConfig{Config: parseConfig(t, landingPolicy), Source: "EWA-Services/FINN-Landing-App@main", Path: ".policy.yml"}
	ec.SkipPostStatus = true
	return ec
}

type reviewerBlockerContext struct {
	*pulltest.Context
	results   []reviewerBlockerResult
	calls     int
	appLogins []string
}

func newReviewerEvalContext(client *github.Client, prctx pull.Context) *EvalContext {
	return &EvalContext{
		Client:           client,
		PullContext:      prctx,
		ReviewerRequests: NewReviewerRequestCoordinator(),
		AppName:          testAppName,
	}
}

type reviewerBlockerResult struct {
	blockers       []*pull.Reviewer
	requestedByApp []string
	err            error
}

func fixedSelection(selection reviewer.Selection) reviewerSelector {
	return func(pull.ReviewerBlockers) (reviewer.Selection, error) {
		return selection, nil
	}
}

func newReviewerBlockerContext(blockerSets ...[]*pull.Reviewer) *reviewerBlockerContext {
	results := make([]reviewerBlockerResult, len(blockerSets))
	for i, blockers := range blockerSets {
		results[i] = reviewerBlockerResult{blockers: blockers}
	}
	return newReviewerBlockerResultContext(results...)
}

func newReviewerBlockerResultContext(results ...reviewerBlockerResult) *reviewerBlockerContext {
	return &reviewerBlockerContext{Context: &pulltest.Context{}, results: results}
}

func (c *reviewerBlockerContext) ReviewerAssignmentBlockers(appLogin string) (pull.ReviewerBlockers, error) {
	c.appLogins = append(c.appLogins, appLogin)
	if c.calls >= len(c.results) {
		return pull.ReviewerBlockers{}, stderrors.New("unexpected reviewer blocker read")
	}
	result := c.results[c.calls]
	c.calls++
	return pull.ReviewerBlockers{Blocked: result.blockers, RequestedByApp: result.requestedByApp}, result.err
}

type recordedReviewerRequest struct {
	Method string
	Path   string
	Body   github.ReviewersRequest
}

type reviewerRequestRecorder struct {
	mu       sync.Mutex
	statuses []int
	requests []recordedReviewerRequest
}

type errorRoundTripper struct {
	calls int
}

func (r *errorRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	r.calls++
	return nil, stderrors.New("connection lost")
}

func newReviewerRequestClient(t *testing.T, statuses ...int) (*github.Client, *reviewerRequestRecorder) {
	t.Helper()
	recorder := &reviewerRequestRecorder{statuses: statuses}
	server := httptest.NewServer(http.HandlerFunc(recorder.serveHTTP))
	t.Cleanup(server.Close)

	baseURL := server.URL + "/"
	client, err := github.NewClient(github.WithURLs(&baseURL, &baseURL))
	require.NoError(t, err)
	return client, recorder
}

func (r *reviewerRequestRecorder) serveHTTP(w http.ResponseWriter, request *http.Request) {
	var body github.ReviewersRequest
	decodeError := json.NewDecoder(request.Body).Decode(&body)

	r.mu.Lock()
	index := len(r.requests)
	r.requests = append(r.requests, recordedReviewerRequest{
		Method: request.Method,
		Path:   request.URL.Path,
		Body:   body,
	})
	status := http.StatusInternalServerError
	if decodeError == nil && index < len(r.statuses) {
		status = r.statuses[index]
	}
	r.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if status >= http.StatusBadRequest {
		_, _ = fmt.Fprintf(w, `{"message":"request failed %d"}`, index+1)
		return
	}
	_, _ = w.Write([]byte("{}"))
}

func (r *reviewerRequestRecorder) all() []recordedReviewerRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedReviewerRequest(nil), r.requests...)
}
