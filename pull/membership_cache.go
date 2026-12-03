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
	"time"

	lru "github.com/hashicorp/golang-lru"
)

// NonMemberCache remembers "not a member" organization answers for a short
// time across evaluations. Unlike GlobalCache, its values can become stale,
// so each entry expires after the TTL. A nil *NonMemberCache never hits.
type NonMemberCache struct {
	entries *lru.Cache
	ttl     time.Duration
	now     func() time.Time
}

func NewNonMemberCache(size int, ttl time.Duration) (*NonMemberCache, error) {
	entries, err := lru.New(size)
	if err != nil {
		return nil, err
	}
	return &NonMemberCache{entries: entries, ttl: ttl, now: time.Now}, nil
}

// IsNonMember returns true if the user was recently found not to be a member
// of the organization.
func (c *NonMemberCache) IsNonMember(org, user string) bool {
	if c == nil {
		return false
	}
	key := membershipKey(org, user)
	val, ok := c.entries.Get(key)
	if !ok {
		return false
	}
	expiresAt, ok := val.(time.Time)
	if !ok || !c.now().Before(expiresAt) {
		c.entries.Remove(key)
		return false
	}
	return true
}

// SetNonMember records that the user is not a member of the organization.
func (c *NonMemberCache) SetNonMember(org, user string) {
	if c == nil {
		return
	}
	c.entries.Add(membershipKey(org, user), c.now().Add(c.ttl))
}
