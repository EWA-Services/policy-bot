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
	"testing"

	"github.com/palantir/policy-bot/policy/common"
	"github.com/stretchr/testify/assert"
)

func TestPullRequestTrigger(t *testing.T) {
	tests := map[string]struct {
		expected common.Trigger
		handled  bool
	}{
		"opened":           {expected: common.TriggerCommit | common.TriggerPullRequest, handled: true},
		"reopened":         {expected: common.TriggerCommit | common.TriggerPullRequest, handled: true},
		"ready_for_review": {expected: common.TriggerCommit | common.TriggerPullRequest, handled: true},
		"stacked":          {expected: common.TriggerCommit | common.TriggerPullRequest, handled: true},
		"synchronize":      {expected: common.TriggerCommit, handled: true},
		"edited":           {expected: common.TriggerPullRequest, handled: true},
		"labeled":          {expected: common.TriggerLabel, handled: true},
		"unlabeled":        {expected: common.TriggerLabel, handled: true},
		"review_requested": {},
		"closed":           {},
		"unknown":          {},
	}
	for action, test := range tests {
		t.Run(action, func(t *testing.T) {
			trigger, handled := pullRequestTrigger(action)
			assert.Equal(t, test.handled, handled)
			assert.Equal(t, test.expected, trigger)
		})
	}
}
