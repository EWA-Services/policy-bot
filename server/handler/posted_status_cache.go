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
	lru "github.com/hashicorp/golang-lru"
)

const DefaultPostedStatusCacheSize = 10000

type PostedStatusKey struct {
	Owner   string
	Repo    string
	SHA     string
	Context string
}

type PostedStatus struct {
	State       string
	Description string
	TargetURL   string
}

type PostedStatusCache struct {
	entries *lru.Cache
}

func NewPostedStatusCache(size int) (*PostedStatusCache, error) {
	entries, err := lru.New(size)
	if err != nil {
		return nil, err
	}
	return &PostedStatusCache{entries: entries}, nil
}

func (c *PostedStatusCache) Get(key PostedStatusKey) (PostedStatus, bool) {
	if c == nil {
		return PostedStatus{}, false
	}

	if val, ok := c.entries.Get(key); ok {
		if status, ok := val.(PostedStatus); ok {
			return status, true
		}
	}
	return PostedStatus{}, false
}

func (c *PostedStatusCache) Set(key PostedStatusKey, status PostedStatus) {
	if c == nil {
		return
	}

	c.entries.Add(key, status)
}

func (c *PostedStatusCache) Remove(key PostedStatusKey) {
	if c == nil {
		return
	}

	c.entries.Remove(key)
}
