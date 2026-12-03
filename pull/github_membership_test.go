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

package pull

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/go-github/v92/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingTransport answers every request with a fixed status code and
// counts the requests per URL path.
type countingTransport struct {
	mu     sync.Mutex
	status int
	calls  map[string]int
}

func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.calls == nil {
		t.calls = make(map[string]int)
	}
	t.calls[req.URL.Path]++
	return &http.Response{
		StatusCode: t.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       http.NoBody,
		Request:    req,
	}, nil
}

func (t *countingTransport) count(path string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls[path]
}

func (t *countingTransport) total() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, c := range t.calls {
		n += c
	}
	return n
}

func newCountingClient(t *testing.T, rt *countingTransport) *github.Client {
	baseURL := "http://github.localhost/"
	client, err := github.NewClient(
		github.WithHTTPClient(&http.Client{Transport: rt}),
		github.WithURLs(&baseURL, nil),
	)
	require.NoError(t, err)
	return client
}

func newTestNonMemberCache(t *testing.T, now *time.Time) *NonMemberCache {
	cache, err := NewNonMemberCache(10, 10*time.Minute)
	require.NoError(t, err)
	cache.now = func() time.Time { return *now }
	return cache
}

func TestIsOrgMemberSkipsBotLogins(t *testing.T) {
	rt := &countingTransport{status: http.StatusNoContent}
	mc := NewGitHubMembershipContext(context.Background(), newCountingClient(t, rt), nil)

	isMember, err := mc.IsOrgMember("testorg", "github-actions[bot]")

	require.NoError(t, err)
	assert.False(t, isMember)
	assert.Equal(t, 0, rt.total(), "a [bot] login must not cause an org-membership request")
}

func TestIsOrgMemberReusesNonMemberAnswerWithinTTL(t *testing.T) {
	now := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	cache := newTestNonMemberCache(t, &now)
	rt := &countingTransport{status: http.StatusNotFound}
	client := newCountingClient(t, rt)
	path := "/orgs/testorg/members/outsider"

	first := NewGitHubMembershipContext(context.Background(), client, cache)
	isMember, err := first.IsOrgMember("testorg", "outsider")
	require.NoError(t, err)
	assert.False(t, isMember)
	assert.Equal(t, 1, rt.count(path))

	now = now.Add(9 * time.Minute)
	second := NewGitHubMembershipContext(context.Background(), client, cache)
	isMember, err = second.IsOrgMember("testorg", "outsider")
	require.NoError(t, err)
	assert.False(t, isMember)
	assert.Equal(t, 1, rt.count(path), "a new context within the TTL must reuse the cached answer")

	now = now.Add(2 * time.Minute)
	third := NewGitHubMembershipContext(context.Background(), client, cache)
	isMember, err = third.IsOrgMember("testorg", "outsider")
	require.NoError(t, err)
	assert.False(t, isMember)
	assert.Equal(t, 2, rt.count(path), "a new context after the TTL must ask GitHub again")
}

func TestIsOrgMemberDoesNotReuseMemberAnswerAcrossContexts(t *testing.T) {
	now := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	cache := newTestNonMemberCache(t, &now)
	rt := &countingTransport{status: http.StatusNoContent}
	client := newCountingClient(t, rt)
	path := "/orgs/testorg/members/member"

	first := NewGitHubMembershipContext(context.Background(), client, cache)
	isMember, err := first.IsOrgMember("testorg", "member")
	require.NoError(t, err)
	assert.True(t, isMember)

	second := NewGitHubMembershipContext(context.Background(), client, cache)
	isMember, err = second.IsOrgMember("testorg", "member")
	require.NoError(t, err)
	assert.True(t, isMember)

	assert.Equal(t, 2, rt.count(path), "a member answer must not be shared across contexts")
}

func TestIsOrgMemberDoesNotCacheErrors(t *testing.T) {
	now := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	cache := newTestNonMemberCache(t, &now)
	rt := &countingTransport{status: http.StatusInternalServerError}
	client := newCountingClient(t, rt)
	path := "/orgs/testorg/members/someone"

	first := NewGitHubMembershipContext(context.Background(), client, cache)
	_, err := first.IsOrgMember("testorg", "someone")
	require.Error(t, err)

	second := NewGitHubMembershipContext(context.Background(), client, cache)
	_, err = second.IsOrgMember("testorg", "someone")
	require.Error(t, err)

	assert.Equal(t, 2, rt.count(path), "an error must not be cached")
}
