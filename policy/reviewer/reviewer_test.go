// Copyright 2019 Palantir Technologies, Inc.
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

package reviewer

import (
	"context"
	"errors"
	"math/rand"
	"testing"

	"github.com/palantir/policy-bot/policy/common"
	"github.com/palantir/policy-bot/pull"
	"github.com/palantir/policy-bot/pull/pulltest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type repeatingSource struct {
	repeats int
	next    int64
}

func (s *repeatingSource) Int63() int64 {
	if s.repeats > 0 {
		s.repeats--
		return 0
	}
	value := s.next
	s.next++
	return value << 32
}

func (s *repeatingSource) Seed(seed int64) {
	s.repeats = int(seed)
	s.next = 1
}

func TestFindRequests(t *testing.T) {
	result := &common.Result{
		Name:   "Parent",
		Status: common.StatusPending,
		Children: []*common.Result{
			{
				Name:              "One",
				Status:            common.StatusPending,
				Requires:          common.RequiresResult{Count: 1},
				ReviewRequestRule: &common.ReviewRequestRule{},
			},
			{
				Name:              "Skipped",
				Status:            common.StatusSkipped,
				ReviewRequestRule: &common.ReviewRequestRule{},
			},
			{
				Name:              "Error",
				Status:            common.StatusPending,
				Error:             errors.New("failed"),
				ReviewRequestRule: &common.ReviewRequestRule{},
			},
			{
				Name:              "Disapproved",
				Status:            common.StatusDisapproved,
				ReviewRequestRule: &common.ReviewRequestRule{},
			},
			{
				Name:   "Two",
				Status: common.StatusPending,
				Children: []*common.Result{
					{
						Name:   "Three",
						Status: common.StatusPending,
						Requires: common.RequiresResult{
							Count: 2,
							Approvers: []*common.Candidate{
								{User: "jai"},
							},
						},
						ReviewRequestRule: &common.ReviewRequestRule{},
					},
				},
			},
			{
				Name:   "Approval complete, conditions pending",
				Status: common.StatusPending,
				Requires: common.RequiresResult{
					Count: 1,
					Approvers: []*common.Candidate{
						{User: "jai"},
					},
				},
				ReviewRequestRule: &common.ReviewRequestRule{},
			},
		},
	}
	actualResults := FindRequests(result)
	require.Len(t, actualResults, 2, "incorrect number of leaf results")
	assert.ElementsMatch(t, []string{"One", "Three"}, []string{
		actualResults[0].Name,
		actualResults[1].Name,
	})
}

func TestSelectionDifference(t *testing.T) {
	tests := map[string]struct {
		Input     Selection
		Reviewers []*pull.Reviewer
		Output    Selection
	}{
		"users": {
			Input: Selection{
				Users: []string{"a", "b", "c"},
			},
			Reviewers: []*pull.Reviewer{
				{
					Type: pull.ReviewerUser,
					Name: "a",
				},
				{
					Type: pull.ReviewerUser,
					Name: "c",
				},
				{
					Type: pull.ReviewerTeam,
					Name: "team-a",
				},
			},
			Output: Selection{
				Users: []string{"b"},
			},
		},
		"teams": {
			Input: Selection{
				Teams: []string{"team-a", "team-b", "team-c"},
			},
			Reviewers: []*pull.Reviewer{
				{
					Type: pull.ReviewerUser,
					Name: "a",
				},
				{
					Type: pull.ReviewerUser,
					Name: "c",
				},
				{
					Type: pull.ReviewerTeam,
					Name: "team-a",
				},
			},
			Output: Selection{
				Teams: []string{"team-b", "team-c"},
			},
		},
		"historicalUsers": {
			Input: Selection{
				Users: []string{"a", "b", "c"},
			},
			Reviewers: []*pull.Reviewer{
				{Type: pull.ReviewerUser, Name: "a"},
				{
					Type: pull.ReviewerUser,
					Name: "c",
				},
			},
			Output: Selection{
				Users: []string{"b"},
			},
		},
		"historicalTeams": {
			Input: Selection{
				Teams: []string{"team-a", "team-b", "team-c"},
			},
			Reviewers: []*pull.Reviewer{
				{
					Type: pull.ReviewerTeam,
					Name: "team-a",
				},
				{Type: pull.ReviewerTeam, Name: "team-c"},
			},
			Output: Selection{
				Teams: []string{"team-b"},
			},
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			out := test.Input.Difference(test.Reviewers)
			assert.Equal(t, test.Output.Users, out.Users, "incorrect users in difference")
			assert.Equal(t, test.Output.Teams, out.Teams, "incorrect users in difference")
		})
	}
}

func TestRandomlyOrderUsers(t *testing.T) {
	assert.Empty(t, randomlyOrderUsers(nil, rand.New(rand.NewSource(42))))
	assert.Equal(t, []string{"a"}, randomlyOrderUsers([]string{"a"}, rand.New(rand.NewSource(42))))

	users := []string{"a", "b", "c", "d", "e"}
	ordered := randomlyOrderUsers(users, rand.New(rand.NewSource(42)))
	assert.ElementsMatch(t, users, ordered)
	assert.Equal(t, []string{"a", "c", "d", "b", "e"}, ordered)

	repeating := &repeatingSource{}
	repeating.Seed(600)
	assert.NotPanics(t, func() {
		assert.ElementsMatch(t, users, randomlyOrderUsers(users, rand.New(repeating)))
	})
}

func TestSelectReviewers(t *testing.T) {
	results := []*common.Result{
		{
			Name:   "users",
			Status: common.StatusPending,
			ReviewRequestRule: &common.ReviewRequestRule{
				Users:          []string{"mhaypenny", "review-approver", "contributor-committer"},
				RequestedCount: 2,
				Mode:           common.RequestModeRandomUsers,
			},
		},
		{
			Name:   "admin-users",
			Status: common.StatusPending,
			ReviewRequestRule: &common.ReviewRequestRule{
				Permissions:    []pull.Permission{pull.PermissionAdmin},
				RequestedCount: 1,
				Mode:           common.RequestModeRandomUsers,
			},
		},
	}

	prctx := makeContext()

	selection, err := SelectReviewers(context.Background(), prctx, results, 42, pull.ReviewerBlockers{})
	require.NoError(t, err)
	require.Len(t, selection.Users, 3, "policy should request three people")
	require.Contains(t, selection.Users, "review-approver", "at least review-approver must be selected")
	require.NotContains(t, selection.Users, "mhaypenny", "the author cannot be requested")
	require.NotContains(t, selection.Users, "not-a-collaborator", "a non collaborator cannot be requested")
	require.NotContains(t, selection.Users, "org-owner", "org-owner should not be requested")
}

func TestSelectRequestedReviewers(t *testing.T) {
	results := []*common.Result{
		{
			Name:   "users",
			Status: common.StatusPending,
			ReviewRequestRule: &common.ReviewRequestRule{
				Users:          []string{"mhaypenny", "review-approver", "contributor-committer"},
				RequestedCount: 2,
				Mode:           common.RequestModeRandomUsers,
			},
		},
	}

	prctx := makeContext()

	selection, err := SelectReviewers(context.Background(), prctx, results, 42, pull.ReviewerBlockers{})
	require.NoError(t, err)
	require.Len(t, selection.Users, 2, "policy should request two people")
	require.Contains(t, selection.Users, "review-approver", "at least review-approver must be selected")
	require.NotContains(t, selection.Users, "mhaypenny", "the author cannot be requested")
	require.NotContains(t, selection.Users, "not-a-collaborator", "a non collaborator cannot be requested")
	require.NotContains(t, selection.Users, "org-owner", "org-owner should not be requested")
}

func TestSelectReviewersAccountsForMaintainedApprovals(t *testing.T) {
	users := []string{"review-approver", "contributor-committer", "maintainer", "triager", "org-owner-team-maintainer"}
	tests := map[string]struct {
		RequiredCount  int
		RequestedCount int
		Approvers      []string
		ExpectedCount  int
	}{
		"required count": {
			RequiredCount:  3,
			RequestedCount: 3,
			Approvers:      []string{"review-approver"},
			ExpectedCount:  2,
		},
		"requested count below required count": {
			RequiredCount:  3,
			RequestedCount: 2,
			Approvers:      []string{"review-approver", "contributor-committer"},
			ExpectedCount:  1,
		},
		"requested count above required count": {
			RequiredCount:  2,
			RequestedCount: 4,
			Approvers:      []string{"review-approver"},
			ExpectedCount:  3,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			approvers := make([]*common.Candidate, 0, len(test.Approvers))
			for _, user := range test.Approvers {
				approvers = append(approvers, &common.Candidate{User: user})
			}
			results := []*common.Result{
				{
					Name:   "partially approved users",
					Status: common.StatusPending,
					Requires: common.RequiresResult{
						Count:     test.RequiredCount,
						Approvers: approvers,
					},
					ReviewRequestRule: &common.ReviewRequestRule{
						Users:          users,
						RequestedCount: test.RequestedCount,
						Mode:           common.RequestModeRandomUsers,
					},
				},
			}

			selection, err := SelectReviewers(context.Background(), makeContext(), results, 42, pull.ReviewerBlockers{})
			require.NoError(t, err)
			assert.Len(t, selection.Users, test.ExpectedCount)
			for _, approver := range test.Approvers {
				assert.NotContains(t, selection.Users, approver)
			}
		})
	}
}

func TestSelectReviewersKeepsSeededSelectionAfterApproval(t *testing.T) {
	users := []string{"review-approver", "contributor-committer", "maintainer", "triager"}
	result := &common.Result{
		Name:     "partially approved users",
		Status:   common.StatusPending,
		Requires: common.RequiresResult{Count: 2},
		ReviewRequestRule: &common.ReviewRequestRule{
			Users:          users,
			RequestedCount: 2,
			Mode:           common.RequestModeRandomUsers,
		},
	}

	first, err := SelectReviewers(context.Background(), makeContext(), []*common.Result{result}, 42, pull.ReviewerBlockers{})
	require.NoError(t, err)
	require.Len(t, first.Users, 2)

	for approvedIndex := range first.Users {
		result.Requires.Approvers = []*common.Candidate{{User: first.Users[approvedIndex]}}
		second, err := SelectReviewers(context.Background(), makeContext(), []*common.Result{result}, 42, pull.ReviewerBlockers{})
		require.NoError(t, err)
		assert.Equal(t, []string{first.Users[1-approvedIndex]}, second.Users)
	}
}

func TestSelectReviewersKeepsPerRuleSelectionWhenEarlierRuleCompletes(t *testing.T) {
	leadRule := &common.Result{
		Name:     "lead approval",
		Status:   common.StatusPending,
		Requires: common.RequiresResult{Count: 1},
		ReviewRequestRule: &common.ReviewRequestRule{
			Users:          []string{"review-approver", "contributor-committer", "maintainer"},
			RequestedCount: 1,
			Mode:           common.RequestModeRandomUsers,
		},
	}
	primaryRule := &common.Result{
		Name:     "primary approval",
		Status:   common.StatusPending,
		Requires: common.RequiresResult{Count: 1},
		ReviewRequestRule: &common.ReviewRequestRule{
			Users:          []string{"triager", "org-owner-team-maintainer", "direct-write-team-maintainer"},
			RequestedCount: 1,
			Mode:           common.RequestModeRandomUsers,
		},
	}
	secondaryRule := &common.Result{
		Name:     "secondary approval",
		Status:   common.StatusPending,
		Requires: common.RequiresResult{Count: 1},
		ReviewRequestRule: &common.ReviewRequestRule{
			Users:          []string{"comment-approver", "contributor-author", "user-team-write"},
			RequestedCount: 1,
			Mode:           common.RequestModeRandomUsers,
		},
	}

	prctx := makeContext()
	for seed := int64(1); seed <= 25; seed++ {
		all, err := SelectReviewers(context.Background(), prctx, []*common.Result{leadRule, primaryRule, secondaryRule}, seed, pull.ReviewerBlockers{})
		require.NoError(t, err)
		require.Len(t, all.Users, 3)

		afterLeadComplete, err := SelectReviewers(context.Background(), prctx, []*common.Result{primaryRule, secondaryRule}, seed, pull.ReviewerBlockers{})
		require.NoError(t, err)
		assert.Equal(t, all.Users[1:], afterLeadComplete.Users, "seed=%d: primary and secondary picks must not drift when lead drops out", seed)

		onlySecondary, err := SelectReviewers(context.Background(), prctx, []*common.Result{secondaryRule}, seed, pull.ReviewerBlockers{})
		require.NoError(t, err)
		assert.Equal(t, all.Users[2:], onlySecondary.Users, "seed=%d: secondary pick must not drift when lead and primary drop out", seed)
	}
}

func TestSelectRandomUsersSkipsBlockedUsersInSeededOrder(t *testing.T) {
	users := []string{"review-approver", "contributor-committer", "maintainer", "triager"}
	result := &common.Result{
		Name:     "blocked users",
		Status:   common.StatusPending,
		Requires: common.RequiresResult{Count: 1},
		ReviewRequestRule: &common.ReviewRequestRule{
			Users:          users,
			RequestedCount: 1,
			Mode:           common.RequestModeRandomUsers,
		},
	}
	prctx := makeContext()

	for seed := int64(1); seed <= 25; seed++ {
		possible := getPossibleReviewers(prctx, toSet(users), mustCollaborators(t, prctx))
		order := randomlyOrderUsers(possible, ruleRand(seed, result.Name))
		require.Len(t, order, len(users))

		blockers := pull.ReviewerBlockers{Blocked: []*pull.Reviewer{
			{Type: pull.ReviewerUser, Name: order[0]},
			{Type: pull.ReviewerUser, Name: order[1]},
		}}
		selection, err := SelectReviewers(context.Background(), prctx, []*common.Result{result}, seed, blockers)
		require.NoError(t, err)
		assert.Equal(t, []string{order[2]}, selection.Users, "seed=%d: must take the first unblocked user in seeded order", seed)
	}
}

func TestSelectRandomUsersLowersCountByAppRequests(t *testing.T) {
	users := []string{"review-approver", "contributor-committer", "maintainer", "triager"}
	newResult := func(approvers ...string) *common.Result {
		result := &common.Result{
			Name:     "app requests",
			Status:   common.StatusPending,
			Requires: common.RequiresResult{Count: 2},
			ReviewRequestRule: &common.ReviewRequestRule{
				Users:          users,
				RequestedCount: 2,
				Mode:           common.RequestModeRandomUsers,
			},
		}
		for _, approver := range approvers {
			result.Requires.Approvers = append(result.Requires.Approvers, &common.Candidate{User: approver})
		}
		return result
	}
	blocked := func(names ...string) []*pull.Reviewer {
		var reviewers []*pull.Reviewer
		for _, name := range names {
			reviewers = append(reviewers, &pull.Reviewer{Type: pull.ReviewerUser, Name: name})
		}
		return reviewers
	}

	tests := map[string]struct {
		result        *common.Result
		blockers      pull.ReviewerBlockers
		expectedCount int
	}{
		"one app request leaves one to request": {
			result:        newResult(),
			blockers:      pull.ReviewerBlockers{Blocked: blocked("maintainer"), RequestedByApp: []string{"maintainer"}},
			expectedCount: 1,
		},
		"all app requests outstanding": {
			result:        newResult(),
			blockers:      pull.ReviewerBlockers{Blocked: blocked("maintainer", "triager"), RequestedByApp: []string{"maintainer", "triager"}},
			expectedCount: 0,
		},
		"request by another actor does not count": {
			result:        newResult(),
			blockers:      pull.ReviewerBlockers{Blocked: blocked("maintainer")},
			expectedCount: 2,
		},
		"app request for a user outside the rule does not count": {
			result:        newResult(),
			blockers:      pull.ReviewerBlockers{Blocked: blocked("org-owner"), RequestedByApp: []string{"org-owner"}},
			expectedCount: 2,
		},
		"app-requested approver is not counted twice": {
			result:        newResult("maintainer"),
			blockers:      pull.ReviewerBlockers{Blocked: blocked("maintainer"), RequestedByApp: []string{"maintainer"}},
			expectedCount: 1,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			selection, err := SelectReviewers(context.Background(), makeContext(), []*common.Result{test.result}, 42, test.blockers)
			require.NoError(t, err)
			assert.Len(t, selection.Users, test.expectedCount)
			for _, b := range test.blockers.Blocked {
				assert.NotContains(t, selection.Users, b.Name)
			}
		})
	}
}

func toSet(users []string) map[string]struct{} {
	set := make(map[string]struct{}, len(users))
	for _, user := range users {
		set[user] = struct{}{}
	}
	return set
}

func mustCollaborators(t *testing.T, prctx pull.Context) []*pull.Collaborator {
	t.Helper()
	collaborators, err := prctx.RepositoryCollaborators(pull.PermissionNone)
	require.NoError(t, err)
	return collaborators
}

func TestSelectAllUsersExcludesMaintainedApprovers(t *testing.T) {
	result := &common.Result{
		Name:   "partially approved users",
		Status: common.StatusPending,
		Requires: common.RequiresResult{
			Count:     2,
			Approvers: []*common.Candidate{{User: "review-approver"}},
		},
		ReviewRequestRule: &common.ReviewRequestRule{
			Users: []string{"review-approver", "contributor-committer"},
			Mode:  common.RequestModeAllUsers,
		},
	}

	selection, err := SelectReviewers(context.Background(), makeContext(), []*common.Result{result}, 42, pull.ReviewerBlockers{})
	require.NoError(t, err)
	assert.Equal(t, []string{"contributor-committer"}, selection.Users)
}

func TestSelectTeamReviewersKeepsEligibleTeamForRemainingApprovals(t *testing.T) {
	results := []*common.Result{
		{
			Name:   "partially approved teams",
			Status: common.StatusPending,
			Requires: common.RequiresResult{
				Count: 2,
				Approvers: []*common.Candidate{
					{User: "review-approver"},
				},
			},
			ReviewRequestRule: &common.ReviewRequestRule{
				Teams: []string{"everyone/team-write"},
				Mode:  common.RequestModeTeams,
			},
		},
	}

	selection, err := SelectReviewers(context.Background(), makeContext(), results, 42, pull.ReviewerBlockers{})
	require.NoError(t, err)
	assert.Equal(t, []string{"team-write"}, selection.Teams)
}

func TestSelectReviewers_UserPermission(t *testing.T) {
	results := []*common.Result{
		{
			Name:   "user-permissions",
			Status: common.StatusPending,
			ReviewRequestRule: &common.ReviewRequestRule{
				Permissions:    []pull.Permission{pull.PermissionTriage, pull.PermissionMaintain},
				RequestedCount: 2,
				Mode:           common.RequestModeAllUsers,
			},
		},
	}

	prctx := makeContext()

	selection, err := SelectReviewers(context.Background(), prctx, results, 42, pull.ReviewerBlockers{})
	require.NoError(t, err)
	require.Len(t, selection.Teams, 0, "policy should request no teams")

	require.Len(t, selection.Users, 4, "policy should request two users")
	require.Contains(t, selection.Users, "maintainer", "maintainer selected")
	require.Contains(t, selection.Users, "triager", "triager selected")
	require.Contains(t, selection.Users, "org-owner-team-maintainer", "triager selected")
	require.Contains(t, selection.Users, "direct-write-team-maintainer", "triager selected")
}

func TestSelectReviewers_TeamPermission(t *testing.T) {
	results := []*common.Result{
		{
			Name:   "team-permissions",
			Status: common.StatusPending,
			ReviewRequestRule: &common.ReviewRequestRule{
				Permissions: []pull.Permission{pull.PermissionAdmin, pull.PermissionMaintain},
				Mode:        common.RequestModeTeams,
			},
		},
	}

	prctx := makeContext()

	selection, err := SelectReviewers(context.Background(), prctx, results, 42, pull.ReviewerBlockers{})
	require.NoError(t, err)
	require.Len(t, selection.Teams, 2, "policy should request two teams")
	require.Contains(t, selection.Teams, "team-admin", "admin team seleted")
	require.Contains(t, selection.Teams, "team-maintain", "maintainer team seleted")

	require.Len(t, selection.Users, 0, "policy should request no people")
}

func TestSelectReviewers_TeamMembers(t *testing.T) {
	results := []*common.Result{
		{
			Name:   "team-users",
			Status: common.StatusPending,
			ReviewRequestRule: &common.ReviewRequestRule{
				Teams:          []string{"everyone/team-write"},
				RequestedCount: 1,
				Mode:           common.RequestModeRandomUsers,
			},
		},
	}

	prctx := makeContext()
	selection, err := SelectReviewers(context.Background(), prctx, results, 42, pull.ReviewerBlockers{})
	require.NoError(t, err)
	require.Empty(t, selection.Teams, "no teams should be returned")
	require.Len(t, selection.Users, 1, "policy should request one reviewer")
	require.Contains(t, selection.Users, "user-team-write", "user-team-write must be selected")
}

func TestSelectReviewers_Team(t *testing.T) {
	results := []*common.Result{
		{
			Name:   "Team",
			Status: common.StatusPending,
			ReviewRequestRule: &common.ReviewRequestRule{
				Teams: []string{"everyone/team-write", "everyone/team-not-collaborators"},
				Users: []string{"user-team-write"},
				Mode:  common.RequestModeTeams,
			},
		},
	}

	prctx := makeContext()
	selection, err := SelectReviewers(context.Background(), prctx, results, 42, pull.ReviewerBlockers{})
	require.NoError(t, err)
	require.Len(t, selection.Teams, 1, "one team should be returned")
	require.Contains(t, selection.Teams, "team-write", "team-write should be selected")
	require.Len(t, selection.Users, 0, "policy should request 0 users")
}

func TestSelectReviewers_TeamNotCollaborator(t *testing.T) {
	results := []*common.Result{
		{
			Name:   "not-collaborators",
			Status: common.StatusPending,
			ReviewRequestRule: &common.ReviewRequestRule{
				Teams: []string{"everyone/team-not-collaborators"},
				Users: []string{"user-team-write"},
				Mode:  common.RequestModeTeams,
			},
		},
	}

	prctx := makeContext()
	selection, err := SelectReviewers(context.Background(), prctx, results, 42, pull.ReviewerBlockers{})
	require.NoError(t, err)
	require.Empty(t, selection.Teams, "no team should be returned")
	require.Len(t, selection.Users, 0, "policy should request no people")
}

func TestSelectReviewers_Org(t *testing.T) {
	results := []*common.Result{
		{
			Name:   "org",
			Status: common.StatusPending,
			ReviewRequestRule: &common.ReviewRequestRule{
				Organizations:  []string{"everyone"},
				RequestedCount: 1,
				Mode:           common.RequestModeRandomUsers,
			},
		},
	}

	prctx := makeContext()
	selection, err := SelectReviewers(context.Background(), prctx, results, 42, pull.ReviewerBlockers{})
	require.NoError(t, err)
	require.Len(t, selection.Users, 1, "policy should request one person")
	require.Contains(t, selection.Users, "review-approver", "review-approver must be selected")
}

func makeContext() pull.Context {
	return &pulltest.Context{
		OwnerValue: "everyone",

		AuthorValue:   "mhaypenny",
		CommentsValue: []*pull.Comment{},
		ReviewsValue:  []*pull.Review{},

		OrgMemberships: map[string][]string{
			"mhaypenny":             {"everyone"},
			"contributor-author":    {"everyone"},
			"contributor-committer": {"everyone"},
			"comment-approver":      {"everyone", "cool-org"},
			"review-approver":       {"everyone", "even-cooler-org"},
		},
		CollaboratorsValue: []*pull.Collaborator{
			{
				Name: "mhaypenny",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionAdmin},
				},
			},
			{
				Name: "org-owner",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionAdmin},
				},
			},
			{
				Name: "user-team-admin",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionAdmin, ViaRepo: true},
				},
			},
			{
				Name: "user-direct-admin",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionAdmin, ViaRepo: true},
				},
			},
			{
				Name: "user-team-write",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionWrite, ViaRepo: true},
				},
			},
			{
				Name: "contributor-committer",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionWrite},
				},
			},
			{
				Name: "contributor-author",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionWrite},
				},
			},
			{
				Name: "review-approver",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionWrite},
				},
			},
			{
				Name: "maintainer",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionMaintain, ViaRepo: true},
				},
			},
			{
				// note: currently not possible in GitHub
				Name: "indirect-maintainer",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionMaintain},
				},
			},
			{
				Name: "triager",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionTriage, ViaRepo: true},
				},
			},
			{
				// note: currently not possible in GitHub
				Name: "indirect-triager",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionTriage},
				},
			},
			{
				Name: "org-owner-team-maintainer",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionAdmin, ViaRepo: false},
					{Permission: pull.PermissionMaintain, ViaRepo: true},
				},
			},
			{
				Name: "direct-write-team-maintainer",
				Permissions: []pull.CollaboratorPermission{
					{Permission: pull.PermissionMaintain, ViaRepo: true},
					{Permission: pull.PermissionWrite, ViaRepo: true},
				},
			},
		},
		TeamsValue: map[string]pull.Permission{
			"team-write":    pull.PermissionWrite,
			"team-admin":    pull.PermissionAdmin,
			"team-maintain": pull.PermissionMaintain,
		},
		TeamMemberships: map[string][]string{
			"user-team-admin":    {"everyone/team-admin"},
			"user-team-write":    {"everyone/team-write"},
			"maintainer":         {"everyone/team-maintain"},
			"not-a-collaborator": {"everyone/team-not-collaborators"},
		},
	}
}
