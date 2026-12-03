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
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-github/v92/github"
	"github.com/palantir/policy-bot/policy/common"
	"github.com/palantir/policy-bot/pull"
	"github.com/palantir/policy-bot/pull/pulltest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	postedStatusOwner   = "testorg"
	postedStatusRepo    = "testrepo"
	postedStatusSHA     = "abc123"
	postedStatusContext = "policy-bot: main"
	postedStatusURL     = "https://policy-bot.example.com/details/testorg/testrepo/42"
)

type statusServer struct {
	mu       sync.Mutex
	posts    []github.RepoStatus
	latest   map[string]github.RepoStatus
	failures int
}

func newStatusServer(t *testing.T) (*github.Client, *statusServer) {
	t.Helper()
	s := &statusServer{latest: make(map[string]github.RepoStatus)}
	server := httptest.NewServer(http.HandlerFunc(s.serveHTTP))
	t.Cleanup(server.Close)

	baseURL := server.URL + "/"
	client, err := github.NewClient(github.WithURLs(&baseURL, &baseURL))
	require.NoError(t, err)
	return client, s
}

func (s *statusServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/repos/testorg/testrepo/statuses/") {
		http.Error(w, `{"message":"unexpected request"}`, http.StatusNotFound)
		return
	}

	var status github.RepoStatus
	if err := json.NewDecoder(r.Body).Decode(&status); err != nil {
		http.Error(w, `{"message":"bad body"}`, http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.posts = append(s.posts, status)
	if s.failures > 0 {
		s.failures--
		http.Error(w, `{"message":"server error"}`, http.StatusInternalServerError)
		return
	}
	s.latest[status.GetContext()] = status

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte("{}"))
}

func (s *statusServer) postCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.posts)
}

func (s *statusServer) lastPost() *github.RepoStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	last := s.posts[len(s.posts)-1]
	return &last
}

func (s *statusServer) failNext(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = n
}

type fetchingStatusContext struct {
	*pulltest.Context
	server           *statusServer
	fetched          map[string]github.RepoStatus
	workflowRunsRead bool
}

func newFetchingStatusContext(server *statusServer) *fetchingStatusContext {
	return &fetchingStatusContext{
		Context: &pulltest.Context{
			OwnerValue:     postedStatusOwner,
			RepoValue:      postedStatusRepo,
			NumberValue:    42,
			StateValue:     "open",
			HeadSHAValue:   postedStatusSHA,
			BranchBaseName: "main",
			BranchHeadName: "feature",
		},
		server: server,
	}
}

func (c *fetchingStatusContext) LatestStatuses() (map[string]string, error) {
	c.server.mu.Lock()
	defer c.server.mu.Unlock()

	c.fetched = make(map[string]github.RepoStatus)
	statuses := map[string]string{}
	for name, s := range c.server.latest {
		c.fetched[name] = s
		statuses[name] = s.GetState()
	}
	for name, state := range c.LatestStatusesValue {
		statuses[name] = state
	}
	return statuses, nil
}

func (c *fetchingStatusContext) FetchedStatus(context string) (string, string, bool) {
	if c.fetched == nil {
		return "", "", false
	}
	s := c.fetched[context]
	return s.GetState(), s.GetDescription(), true
}

func (c *fetchingStatusContext) LatestWorkflowRuns() (map[string][]string, error) {
	c.workflowRunsRead = true
	return c.LatestWorkflowRunsValue, c.LatestWorkflowRunsError
}

func (c *fetchingStatusContext) FetchedWorkflowRuns() bool {
	return c.workflowRunsRead
}

func newPostedStatusEvalContext(client *github.Client, prctx pull.Context, cache *PostedStatusCache, trigger common.Trigger) *EvalContext {
	return &EvalContext{
		Client:           client,
		Options:          &PullEvaluationOptions{StatusCheckContext: "policy-bot"},
		PublicURL:        "https://policy-bot.example.com",
		PullContext:      prctx,
		PostedStatuses:   cache,
		ReviewerRequests: NewReviewerRequestCoordinator(),
		AppName:          testAppName,
		trigger:          trigger,
	}
}

func newTestPostedStatusCache(t *testing.T) *PostedStatusCache {
	t.Helper()
	cache, err := NewPostedStatusCache(DefaultPostedStatusCacheSize)
	require.NoError(t, err)
	return cache
}

func postedStatusKey(context string) PostedStatusKey {
	return PostedStatusKey{Owner: postedStatusOwner, Repo: postedStatusRepo, SHA: postedStatusSHA, Context: context}
}

func TestPostStatusSkipsStatusTriggeredSuccessRepeat(t *testing.T) {
	client, server := newStatusServer(t)
	cache := newTestPostedStatusCache(t)

	ec := newPostedStatusEvalContext(client, newFetchingStatusContext(server), cache, common.TriggerStatus)
	ec.PostStatus(context.Background(), "success", "Approved by alice")
	require.Equal(t, 1, server.postCount())

	ec = newPostedStatusEvalContext(client, newFetchingStatusContext(server), cache, common.TriggerStatus)
	ec.PostStatus(context.Background(), "success", "Approved by alice")
	assert.Equal(t, 1, server.postCount(), "a status-triggered success repeat must not post")
}

func TestPostStatusPostsNonSuccessRepeatWhenMemoryMayBeStale(t *testing.T) {
	for _, state := range []string{"pending", "failure", "error"} {
		t.Run(state, func(t *testing.T) {
			client, server := newStatusServer(t)
			cache := newTestPostedStatusCache(t)
			cache.Set(postedStatusKey(postedStatusContext), PostedStatus{State: state, Description: "1 approval required", TargetURL: postedStatusURL})

			ec := newPostedStatusEvalContext(client, newFetchingStatusContext(server), cache, common.TriggerStatus)
			ec.PostStatus(context.Background(), state, "1 approval required")
			require.Equal(t, 1, server.postCount(), "a remembered non-success status must not be trusted, the other replica may have posted success")
			assert.Equal(t, state, server.lastPost().GetState())
		})
	}
}

func TestPostStatusPostsChangedStatus(t *testing.T) {
	tests := map[string]struct {
		state       string
		description string
	}{
		"changed state":       {state: "pending", description: "Approved by alice"},
		"changed description": {state: "success", description: "Approved by bob"},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			client, server := newStatusServer(t)
			cache := newTestPostedStatusCache(t)

			ec := newPostedStatusEvalContext(client, newFetchingStatusContext(server), cache, common.TriggerStatus)
			ec.PostStatus(context.Background(), "success", "Approved by alice")
			require.Equal(t, 1, server.postCount())

			ec = newPostedStatusEvalContext(client, newFetchingStatusContext(server), cache, common.TriggerStatus)
			ec.PostStatus(context.Background(), test.state, test.description)
			require.Equal(t, 2, server.postCount())
			assert.Equal(t, test.state, server.lastPost().GetState())
			assert.Equal(t, test.description, server.lastPost().GetDescription())
		})
	}
}

func TestPostStatusPostsReviewTriggeredRepeat(t *testing.T) {
	client, server := newStatusServer(t)
	cache := newTestPostedStatusCache(t)
	cache.Set(postedStatusKey(postedStatusContext), PostedStatus{State: "success", Description: "Approved by alice", TargetURL: postedStatusURL})

	ec := newPostedStatusEvalContext(client, newFetchingStatusContext(server), cache, common.TriggerReview)
	ec.PostStatus(context.Background(), "success", "Approved by alice")
	assert.Equal(t, 1, server.postCount(), "a review-triggered evaluation must post even when the memory matches")
}

func TestPostStatusSkipsFetchedMatch(t *testing.T) {
	client, server := newStatusServer(t)
	prctx := newFetchingStatusContext(server)
	prctx.fetched = map[string]github.RepoStatus{
		postedStatusContext: {State: new("pending"), Description: new("1 approval required")},
	}

	ec := newPostedStatusEvalContext(client, prctx, newTestPostedStatusCache(t), common.TriggerReview)
	ec.PostStatus(context.Background(), "pending", "1 approval required")
	assert.Equal(t, 0, server.postCount(), "a status equal to the fetched status must not post")
}

func TestPostStatusPostsWhenFetchedDescriptionDiffers(t *testing.T) {
	client, server := newStatusServer(t)
	prctx := newFetchingStatusContext(server)
	prctx.fetched = map[string]github.RepoStatus{
		postedStatusContext: {State: new("pending"), Description: new("1 approval required")},
	}

	ec := newPostedStatusEvalContext(client, prctx, newTestPostedStatusCache(t), common.TriggerStatus)
	ec.PostStatus(context.Background(), "pending", "2 approvals required")
	require.Equal(t, 1, server.postCount(), "a description that differs from the fetched status must post")
	assert.Equal(t, "2 approvals required", server.lastPost().GetDescription())
}

func TestPostStatusPostsWhenFetchedStatusDiffersFromMemory(t *testing.T) {
	client, server := newStatusServer(t)
	cache := newTestPostedStatusCache(t)
	cache.Set(postedStatusKey(postedStatusContext), PostedStatus{State: "success", Description: "Approved by alice", TargetURL: postedStatusURL})

	prctx := newFetchingStatusContext(server)
	prctx.fetched = map[string]github.RepoStatus{
		postedStatusContext: {State: new("pending"), Description: new("1 approval required")},
	}

	ec := newPostedStatusEvalContext(client, prctx, cache, common.TriggerStatus)
	ec.PostStatus(context.Background(), "success", "Approved by alice")
	require.Equal(t, 1, server.postCount(), "a fetched status that differs must post even when the success memory matches")
	assert.Equal(t, "success", server.lastPost().GetState())
}

func TestPostStatusPostsWhenWorkflowRunsWereRead(t *testing.T) {
	client, server := newStatusServer(t)
	cache := newTestPostedStatusCache(t)
	cache.Set(postedStatusKey(postedStatusContext), PostedStatus{State: "success", Description: "Approved by alice", TargetURL: postedStatusURL})

	prctx := newFetchingStatusContext(server)
	_, err := prctx.LatestWorkflowRuns()
	require.NoError(t, err)

	ec := newPostedStatusEvalContext(client, prctx, cache, common.TriggerStatus)
	ec.PostStatus(context.Background(), "success", "Approved by alice")
	assert.Equal(t, 1, server.postCount(), "an evaluation that read workflow runs must post when the memory matches")
}

func TestPostStatusDoesNotRecordFailedPost(t *testing.T) {
	client, server := newStatusServer(t)
	cache := newTestPostedStatusCache(t)
	server.failNext(1)

	for range 3 {
		ec := newPostedStatusEvalContext(client, newFetchingStatusContext(server), cache, common.TriggerStatus)
		ec.PostStatus(context.Background(), "success", "Approved by alice")
	}

	assert.Equal(t, 2, server.postCount(), "the failed post is retried once, then the repeat is skipped")
}

func TestPostStatusTracksContextsSeparately(t *testing.T) {
	client, server := newStatusServer(t)
	cache := newTestPostedStatusCache(t)
	cache.Set(postedStatusKey(postedStatusContext), PostedStatus{State: "success", Description: "Approved by alice", TargetURL: postedStatusURL})

	ec := newPostedStatusEvalContext(client, newFetchingStatusContext(server), cache, common.TriggerStatus)
	ec.Options.PostInsecureStatusChecks = true
	ec.PostStatus(context.Background(), "success", "Approved by alice")

	require.Equal(t, 1, server.postCount(), "only the insecure context is missing from the memory")
	assert.Equal(t, "policy-bot", server.lastPost().GetContext())

	ec = newPostedStatusEvalContext(client, newFetchingStatusContext(server), cache, common.TriggerStatus)
	ec.Options.PostInsecureStatusChecks = true
	ec.PostStatus(context.Background(), "success", "Approved by alice")
	assert.Equal(t, 1, server.postCount(), "both contexts are now in the memory")
}

const postedStatusSequencePolicy = `
policy:
  approval:
    - ci and review
approval_rules:
  - name: ci and review
    if:
      has_status:
        statuses: ["ci"]
        conclusions: ["success"]
    requires:
      count: 1
      users: ["alice"]
`

func TestPostStatusApproveThenDismissSequence(t *testing.T) {
	client, server := newStatusServer(t)
	cache := newTestPostedStatusCache(t)
	config := FetchedConfig{Config: parseConfig(t, postedStatusSequencePolicy), Source: "testorg/testrepo@main", Path: ".policy.yml"}
	approval := &pull.Review{
		ID:        "alice-review",
		CreatedAt: time.Now(),
		Author:    "alice",
		State:     pull.ReviewApproved,
	}

	steps := []struct {
		name      string
		trigger   common.Trigger
		reviews   []*pull.Review
		wantPosts int
		wantState string
	}{
		{name: "new commit is pending", trigger: common.TriggerCommit, wantPosts: 1, wantState: "pending"},
		{name: "approval is success", trigger: common.TriggerReview, reviews: []*pull.Review{approval}, wantPosts: 2, wantState: "success"},
		{name: "dismissed approval is pending again", trigger: common.TriggerReview, wantPosts: 3, wantState: "pending"},
		{name: "status-triggered repeat is skipped", trigger: common.TriggerStatus, wantPosts: 3, wantState: "pending"},
	}

	for _, step := range steps {
		prctx := newFetchingStatusContext(server)
		prctx.LatestStatusesValue = map[string]string{"ci": "success"}
		prctx.ReviewsValue = step.reviews

		ec := newPostedStatusEvalContext(client, prctx, cache, 0)
		ec.Config = config
		require.NoError(t, ec.Evaluate(context.Background(), step.trigger), step.name)

		require.Equal(t, step.wantPosts, server.postCount(), step.name)
		assert.Equal(t, step.wantState, server.lastPost().GetState(), step.name)
		assert.Equal(t, postedStatusContext, server.lastPost().GetContext(), step.name)
	}
}

func TestStatusEventRecordsOwnStatus(t *testing.T) {
	cache := newTestPostedStatusCache(t)
	h := &Status{Base: Base{
		ClientCreator:  stubClientCreator{},
		PullOpts:       &PullEvaluationOptions{StatusCheckContext: "policy-bot"},
		PostedStatuses: cache,
		AppName:        testAppName,
	}}

	payload := []byte(`{
		"context": "policy-bot: main",
		"state": "success",
		"description": "Approved by alice",
		"target_url": "` + postedStatusURL + `",
		"commit": {"sha": "abc123"},
		"repository": {"name": "testrepo", "owner": {"login": "testorg"}},
		"sender": {"login": "` + testAppName + `[bot]"},
		"installation": {"id": 1}
	}`)
	require.NoError(t, h.Handle(context.Background(), "status", "delivery", payload))

	status, ok := cache.Get(postedStatusKey(postedStatusContext))
	require.True(t, ok, "the other replica's post must be recorded")
	assert.Equal(t, PostedStatus{State: "success", Description: "Approved by alice", TargetURL: postedStatusURL}, status)
}

func TestStatusEventFromOtherSenderForgetsRememberedStatus(t *testing.T) {
	client, server := newStatusServer(t)
	cache := newTestPostedStatusCache(t)
	cache.Set(postedStatusKey(postedStatusContext), PostedStatus{State: "success", Description: "Approved by alice", TargetURL: postedStatusURL})
	h := &Status{Base: Base{
		ClientCreator:  checkRunTestClientCreator{client: client},
		PullOpts:       &PullEvaluationOptions{StatusCheckContext: "policy-bot"},
		PostedStatuses: cache,
		AppName:        testAppName,
	}}

	server.failNext(1)
	payload := []byte(`{
		"context": "policy-bot: main",
		"state": "failure",
		"description": "forged",
		"commit": {"sha": "abc123"},
		"repository": {"name": "testrepo", "owner": {"login": "testorg"}},
		"sender": {"login": "mallory"},
		"installation": {"id": 1}
	}`)
	require.Error(t, h.Handle(context.Background(), "status", "delivery", payload), "the corrective post fails")
	_, ok := cache.Get(postedStatusKey(postedStatusContext))
	require.False(t, ok, "a status set by another sender must remove the remembered status")

	ec := newPostedStatusEvalContext(client, newFetchingStatusContext(server), cache, common.TriggerStatus)
	ec.PostStatus(context.Background(), "success", "Approved by alice")
	require.Equal(t, 2, server.postCount(), "the next status-triggered evaluation must post")
	assert.Equal(t, "success", server.lastPost().GetState())
}
