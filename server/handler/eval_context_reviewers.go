// Copyright 2022 Palantir Technologies, Inc.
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
	"net/http"
	"slices"

	"github.com/google/go-github/v92/github"
	"github.com/palantir/policy-bot/policy/common"
	"github.com/palantir/policy-bot/policy/reviewer"
	"github.com/palantir/policy-bot/pull"
	"github.com/pkg/errors"
	"github.com/rs/zerolog"
)

func (ec *EvalContext) requestReviewsForResult(ctx context.Context, trigger common.Trigger, result common.Result) error {
	logger := zerolog.Ctx(ctx)

	if ec.PullContext.IsDraft() || result.Status != common.StatusPending {
		return nil
	}

	if reqs := reviewer.FindRequests(&result); len(reqs) > 0 {
		logger.Debug().Msgf("Found %d pending rules with review requests enabled", len(reqs))
		return ec.requestReviews(ctx, reqs)
	}

	logger.Debug().Msg("No pending rules need additional reviewers, skipping reviewer assignment")
	return nil
}

func (ec *EvalContext) requestReviews(ctx context.Context, reqs []*common.Result) error {
	seed := ec.PullContext.CreatedAt().UnixNano()
	return ec.reconcileReviewRequests(ctx, func(blockers pull.ReviewerBlockers) (reviewer.Selection, error) {
		selection, err := reviewer.SelectReviewers(ctx, ec.PullContext, reqs, seed, blockers)
		return selection, errors.Wrap(err, "failed to select reviewers")
	})
}

type reviewerSelector func(pull.ReviewerBlockers) (reviewer.Selection, error)

func (ec *EvalContext) reconcileReviewRequests(ctx context.Context, selectReviewers reviewerSelector) error {
	logger := zerolog.Ctx(ctx)
	if ec.ReviewerRequests == nil {
		return errors.New("reviewer request coordinator is not configured")
	}

	lease := ec.ReviewerRequests.Lock(
		ec.PullContext.RepositoryOwner(),
		ec.PullContext.RepositoryName(),
		ec.PullContext.Number(),
	)
	defer lease.Unlock()

	blockers, err := ec.PullContext.ReviewerAssignmentBlockers(ec.AppName + "[bot]")
	if err != nil {
		return errors.Wrap(err, "failed to read reviewer assignment blockers")
	}
	for _, assigned := range lease.Blockers() {
		blockers.Blocked = append(blockers.Blocked, assigned)
		if assigned.Type == pull.ReviewerUser {
			blockers.RequestedByApp = append(blockers.RequestedByApp, assigned.Name)
		}
	}

	selection, err := selectReviewers(blockers)
	if err != nil {
		return err
	}

	missing := selection.Difference(blockers.Blocked)
	if missing.IsEmpty() {
		logger.Debug().Msg("No eligible reviewers left to request")
		return nil
	}

	response, err := ec.requestReviewers(ctx, missing)
	if shouldRetainReviewerRequestAttempt(response) {
		lease.MarkAssigned(missing)
	}
	if err != nil {
		return errors.Wrap(err, "failed to request reviewers")
	}
	return nil
}

func (ec *EvalContext) requestReviewers(ctx context.Context, selection reviewer.Selection) (*github.Response, error) {
	req := selectionToReviewersRequest(selection)
	zerolog.Ctx(ctx).Debug().
		Strs("users", req.Reviewers).
		Strs("teams", req.TeamReviewers).
		Msgf("Requesting reviews from %d users and %d teams", len(req.Reviewers), len(req.TeamReviewers))

	_, response, err := ec.Client.PullRequests.RequestReviewers(
		ctx,
		ec.PullContext.RepositoryOwner(),
		ec.PullContext.RepositoryName(),
		ec.PullContext.Number(),
		req,
	)
	return response, err
}

func shouldRetainReviewerRequestAttempt(response *github.Response) bool {
	return response == nil ||
		(response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices) ||
		response.StatusCode >= http.StatusInternalServerError
}

func selectionToReviewersRequest(s reviewer.Selection) github.ReviewersRequest {
	req := github.ReviewersRequest{}

	if len(s.Users) > 0 {
		req.Reviewers = slices.Clone(s.Users)
	} else {
		req.Reviewers = []string{}
	}

	if len(s.Teams) > 0 {
		req.TeamReviewers = slices.Clone(s.Teams)
	} else {
		req.TeamReviewers = []string{}
	}

	// Order the reviewers and remove any duplicates because the Github API will error on duplicates as of Oct 2024
	slices.Sort(req.Reviewers)
	req.Reviewers = slices.Compact(req.Reviewers)
	slices.Sort(req.TeamReviewers)
	req.TeamReviewers = slices.Compact(req.TeamReviewers)

	return req
}
