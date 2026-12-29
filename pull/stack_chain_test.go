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
	"testing"

	"github.com/google/go-github/v92/github"
	"github.com/stretchr/testify/assert"
)

func branchChainTestPR() *github.PullRequest {
	pr := defaultTestPR()
	pr.Base.Ref = new("parent-branch")
	pr.Base.Repo.DefaultBranch = new("main")
	return pr
}

func addBranchProtectionRules(rp *ResponsePlayer) {
	for _, branch := range []string{"parent-branch", "middle-branch"} {
		rp.AddRule(ExactPathMatcher("/repos/testorg/testrepo/branches/"+branch), "testdata/responses/branch_unprotected.yml")
	}
	rp.AddRule(ExactPathMatcher("/repos/testorg/testrepo/branches/develop"), "testdata/responses/branch_protected.yml")
}

func TestBranchChainStackUsesTerminalBase(t *testing.T) {
	for name, tc := range map[string]struct {
		fixture string
		base    string
		lookups int
	}{
		"parent targets main":              {fixture: "testdata/responses/stack_parent_targets_main.yml", base: "main", lookups: 1},
		"two levels to main":               {fixture: "testdata/responses/stack_parent_two_levels.yml", base: "main", lookups: 2},
		"parent targets protected develop": {fixture: "testdata/responses/stack_parent_targets_develop.yml", base: "develop", lookups: 1},
	} {
		t.Run(name, func(t *testing.T) {
			rp := &ResponsePlayer{}
			rp.AddRule(GraphQLNodePrefixMatcher("repository.pullRequest.stack"), "testdata/responses/pull_branch_chain.yml")
			addBranchProtectionRules(rp)
			parentRule := rp.AddRule(GraphQLNodePrefixMatcher("repository.pullRequests"), tc.fixture)

			ctx := makeContext(t, rp, branchChainTestPR(), nil)

			base, head := ctx.Branches()
			assert.Equal(t, tc.base, base)
			assert.Equal(t, "test-branch", head)
			assert.Equal(t, tc.lookups, parentRule.Count)
		})
	}
}

func TestBranchChainStackKeepsDirectBase(t *testing.T) {
	for name, tc := range map[string]struct {
		fixture string
		lookups int
	}{
		"missing, closed or merged parent":    {fixture: "testdata/responses/stack_parent_none.yml", lookups: 1},
		"only a fork pull request":            {fixture: "testdata/responses/stack_parent_fork_only.yml", lookups: 1},
		"ambiguous parents":                   {fixture: "testdata/responses/stack_parent_ambiguous.yml", lookups: 1},
		"cycle":                               {fixture: "testdata/responses/stack_parent_cycle.yml", lookups: 1},
		"lookup error":                        {fixture: "testdata/responses/stack_parent_error.yml", lookups: 1},
		"lookup error in the middle":          {fixture: "testdata/responses/stack_parent_error_mid_chain.yml", lookups: 2},
		"chain ends on an unprotected branch": {fixture: "testdata/responses/stack_parent_ends_unprotected.yml", lookups: 2},
	} {
		t.Run(name, func(t *testing.T) {
			rp := &ResponsePlayer{}
			rp.AddRule(GraphQLNodePrefixMatcher("repository.pullRequest.stack"), "testdata/responses/pull_branch_chain.yml")
			addBranchProtectionRules(rp)
			parentRule := rp.AddRule(GraphQLNodePrefixMatcher("repository.pullRequests"), tc.fixture)

			ctx := makeContext(t, rp, branchChainTestPR(), nil)

			base, _ := ctx.Branches()
			assert.Equal(t, "parent-branch", base)
			assert.Equal(t, tc.lookups, parentRule.Count)
		})
	}
}

func TestProtectedDirectBaseKeepsBase(t *testing.T) {
	rp := &ResponsePlayer{}
	rp.AddRule(GraphQLNodePrefixMatcher("repository.pullRequest.stack"), "testdata/responses/pull_targets_develop.yml")
	addBranchProtectionRules(rp)
	parentRule := rp.AddRule(GraphQLNodePrefixMatcher("repository.pullRequests"), "testdata/responses/stack_parent_targets_main.yml")

	developPr := branchChainTestPR()
	developPr.Base.Ref = new("develop")

	ctx := makeContext(t, rp, developPr, nil)

	base, _ := ctx.Branches()
	assert.Equal(t, "develop", base)
	assert.Equal(t, 0, parentRule.Count)
}

func TestBranchProtectionErrorKeepsDirectBase(t *testing.T) {
	rp := &ResponsePlayer{}
	rp.AddRule(GraphQLNodePrefixMatcher("repository.pullRequest.stack"), "testdata/responses/pull_branch_chain.yml")
	rp.AddRule(ExactPathMatcher("/repos/testorg/testrepo/branches/parent-branch"), "testdata/responses/stack_parent_error.yml")
	parentRule := rp.AddRule(GraphQLNodePrefixMatcher("repository.pullRequests"), "testdata/responses/stack_parent_targets_main.yml")

	ctx := makeContext(t, rp, branchChainTestPR(), nil)

	base, _ := ctx.Branches()
	assert.Equal(t, "parent-branch", base)
	assert.Equal(t, 0, parentRule.Count)
}

func TestNativeStackSkipsBranchChainLookup(t *testing.T) {
	rp := &ResponsePlayer{}
	parentRule := rp.AddRule(GraphQLNodePrefixMatcher("repository.pullRequests"), "testdata/responses/stack_parent_targets_main.yml")

	stackedPr := branchChainTestPR()
	stackedPr.Stack = &github.PullRequestStack{
		Base: &github.PullRequestStackBase{Ref: "develop"},
	}

	ctx := makeContext(t, rp, stackedPr, nil)

	base, _ := ctx.Branches()
	assert.Equal(t, "develop", base)
	assert.Equal(t, 0, parentRule.Count)
}

func TestDefaultBranchTargetSkipsBranchChainLookup(t *testing.T) {
	rp := &ResponsePlayer{}
	loadRule := rp.AddRule(GraphQLNodePrefixMatcher("repository.pullRequest.stack"), "testdata/responses/pull_targets_default.yml")
	parentRule := rp.AddRule(GraphQLNodePrefixMatcher("repository.pullRequests"), "testdata/responses/stack_parent_targets_main.yml")

	incompletePr := branchChainTestPR()
	incompletePr.Base.Ref = new("main")
	incompletePr.ChangedFiles = nil

	ctx := makeContext(t, rp, incompletePr, nil)

	base, _ := ctx.Branches()
	assert.Equal(t, "main", base)
	assert.Equal(t, 1, loadRule.Count)
	assert.Equal(t, 0, parentRule.Count)
}
