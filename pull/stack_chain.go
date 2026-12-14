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

	"github.com/google/go-github/v92/github"
	"github.com/pkg/errors"
	"github.com/rs/zerolog"
	"github.com/shurcooL/githubv4"
)

const maxStackChainDepth = 10

type v4StackParentPullRequest struct {
	BaseRefName       string
	IsCrossRepository bool
}

type branchProtectionLookup func(ctx context.Context, branch string) (bool, error)

func resolveChainBase(ctx context.Context, client *githubv4.Client, isProtected branchProtectionLookup, owner, repo string, pr *v4PullRequest) string {
	directBase := pr.BaseRefName
	defaultBranch := pr.BaseRepository.DefaultBranchRef.Name
	if pr.Stack != nil || directBase == defaultBranch {
		return directBase
	}

	logger := zerolog.Ctx(ctx).With().Str("base_branch", directBase).Logger()
	visited := make(map[string]bool)
	if !pr.IsCrossRepository {
		visited[pr.HeadRefName] = true
	}

	branch := directBase
	for depth := 0; branch != defaultBranch; depth++ {
		if visited[branch] {
			logger.Warn().Str("branch", branch).Msg("Branch chain stack contains a cycle, using the direct base branch")
			return directBase
		}
		if depth == maxStackChainDepth {
			logger.Warn().Int("max_depth", maxStackChainDepth).Msg("Branch chain stack is too deep, using the direct base branch")
			return directBase
		}
		visited[branch] = true

		protected, err := isProtected(ctx, branch)
		if err != nil {
			logger.Warn().Err(err).Str("branch", branch).Msg("Failed to load branch protection, using the direct base branch")
			return directBase
		}
		if protected {
			return branch
		}

		parents, err := openStackParentPullRequests(ctx, client, owner, repo, branch)
		if err != nil {
			logger.Warn().Err(err).Str("branch", branch).Msg("Failed to load branch chain stack, using the direct base branch")
			return directBase
		}
		switch len(parents) {
		case 0:
			return directBase
		case 1:
			branch = parents[0].BaseRefName
		default:
			logger.Warn().Str("branch", branch).Int("parents", len(parents)).Msg("Branch chain stack is ambiguous, using the direct base branch")
			return directBase
		}
	}
	return branch
}

func restBranchProtectionLookup(client *github.Client, owner, repo string) branchProtectionLookup {
	return func(ctx context.Context, branch string) (bool, error) {
		b, _, err := client.Repositories.GetBranch(ctx, owner, repo, branch, 0)
		if err != nil {
			return false, errors.Wrapf(err, "failed to load branch %q", branch)
		}
		return b.GetProtected(), nil
	}
}

func openStackParentPullRequests(ctx context.Context, client *githubv4.Client, owner, repo, headBranch string) ([]v4StackParentPullRequest, error) {
	var q struct {
		Repository struct {
			PullRequests struct {
				Nodes []v4StackParentPullRequest
			} `graphql:"pullRequests(headRefName: $head, states: [OPEN], first: 10)"`
		} `graphql:"repository(owner: $owner, name: $name)"`
	}
	qvars := map[string]any{
		"owner": githubv4.String(owner),
		"name":  githubv4.String(repo),
		"head":  githubv4.String(headBranch),
	}
	if err := client.Query(ctx, &q, qvars); err != nil {
		return nil, errors.Wrap(err, "failed to load stack parent pull requests")
	}

	var parents []v4StackParentPullRequest
	for _, parent := range q.Repository.PullRequests.Nodes {
		if !parent.IsCrossRepository {
			parents = append(parents, parent)
		}
	}
	return parents, nil
}
