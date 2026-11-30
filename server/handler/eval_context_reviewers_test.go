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
	"sync"
	"testing"
	"time"

	"github.com/google/go-github/v92/github"
	"github.com/palantir/policy-bot/policy/common"
	"github.com/palantir/policy-bot/policy/reviewer"
	"github.com/palantir/policy-bot/pull"
	"github.com/palantir/policy-bot/pull/pulltest"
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

// newLandingContext mirrors FINN-Landing-App#53: author maksimb-finn, four
// other eligible approvers, and the PR creation time that seeds the pick.
func newLandingContext(results ...reviewerBlockerResult) *reviewerBlockerContext {
	prctx := newReviewerBlockerResultContext(results...)
	prctx.OwnerValue = "EWA-Services"
	prctx.RepoValue = "FINN-Landing-App"
	prctx.NumberValue = 53
	prctx.AuthorValue = "maksimb-finn"
	prctx.CreatedAtValue = time.Date(2026, 11, 27, 10, 4, 13, 0, time.UTC)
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

func TestRequestReviewsForResultRequestsOnceOnReviewAndCommentTriggers(t *testing.T) {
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

			first := newReviewerEvalContext(client, prctx)
			require.NoError(t, first.requestReviewsForResult(context.Background(), trigger, landingPendingResult()))
			assert.Equal(t, []string{landingSeededPick}, requestedUsers(requests.all()))

			// A second replica has no in-memory lease, so only GitHub state prevents a repeat.
			second := newReviewerEvalContext(client, prctx)
			require.NoError(t, second.requestReviewsForResult(context.Background(), trigger, landingPendingResult()))
			assert.Len(t, requests.all(), 1)
			assert.Equal(t, []string{testAppName + "[bot]", testAppName + "[bot]"}, prctx.appLogins)
		})
	}
}

func TestRequestReviewsRequestsNextCandidateWhenSeededPickIsBlocked(t *testing.T) {
	tests := map[string]reviewerBlockerResult{
		// FINN-Landing-App#53: Argus requested the seeded pick for the author.
		"seeded pick requested by another actor": {
			blockers: userBlockers(landingSeededPick, landingSeededPick),
		},
		// The seeded pick was requested and then removed, whether it was added
		// from the sidebar or by PolicyBot, so it is not an app request.
		"seeded pick request removed": {
			blockers: userBlockers(landingSeededPick, landingSeededPick),
		},
	}
	for name, blockers := range tests {
		t.Run(name, func(t *testing.T) {
			unblocked := newLandingContext(reviewerBlockerResult{})
			client, requests := newReviewerRequestClient(t, http.StatusCreated, http.StatusCreated)
			require.NoError(t, newReviewerEvalContext(client, unblocked).requestReviewsForResult(
				context.Background(), common.TriggerCommit, landingPendingResult()))
			require.Equal(t, []string{landingSeededPick}, requestedUsers(requests.all()), "seeded pick changed; fixture no longer mirrors #53")

			client, requests = newReviewerRequestClient(t, http.StatusCreated)
			prctx := newLandingContext(blockers)
			require.NoError(t, newReviewerEvalContext(client, prctx).requestReviewsForResult(
				context.Background(), common.TriggerCommit, landingPendingResult()))
			assert.Equal(t, []string{landingNextPick}, requestedUsers(requests.all()))
		})
	}
}

func TestRequestReviewsDoesNotFanOutAcrossEvaluations(t *testing.T) {
	afterAppRequest := map[string]reviewerBlockerResult{
		// Pending, or answered by a comment review: the app request still counts.
		"app request outstanding": {
			blockers:       userBlockers(landingSeededPick, landingSeededPick),
			requestedByApp: []string{landingSeededPick},
		},
		"author also requested another reviewer": {
			blockers:       userBlockers(landingSeededPick, landingSeededPick, "jai", "jai"),
			requestedByApp: []string{landingSeededPick},
		},
	}
	triggers := []common.Trigger{
		common.TriggerCommit,
		common.TriggerPullRequest,
		common.TriggerLabel,
		common.TriggerStatus,
		common.TriggerReview,
		common.TriggerComment,
	}
	for name, state := range afterAppRequest {
		t.Run(name, func(t *testing.T) {
			client, requests := newReviewerRequestClient(t)
			for _, trigger := range triggers {
				prctx := newLandingContext(state)
				ec := newReviewerEvalContext(client, prctx)
				require.NoError(t, ec.requestReviewsForResult(context.Background(), trigger, landingPendingResult()))
				assert.Equal(t, 1, prctx.calls)
			}
			assert.Empty(t, requests.all())
		})
	}
}

func TestEvaluateRequestsReviewerWhenPullRequestJoinsStack(t *testing.T) {
	config := parseConfig(t, `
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
`)
	prctx := newLandingContext(reviewerBlockerResult{})
	prctx.StateValue = "open"
	prctx.HeadSHAValue = "52e874d"
	prctx.BranchHeadName = "codex/feat/fe-2749"
	prctx.BranchBaseName = "codex/feat/fe-2748-rates"
	client, requests := newReviewerRequestClient(t, http.StatusCreated)

	ec := newReviewerEvalContext(client, prctx)
	ec.Options = &PullEvaluationOptions{StatusCheckContext: "policy-bot"}
	ec.Config = FetchedConfig{Config: config, Source: "EWA-Services/FINN-Landing-App@main", Path: ".policy.yml"}
	ec.SkipPostStatus = true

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
