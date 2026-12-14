// Tencent is pleased to support the open source community by making polaris-go available.
//
// Copyright (C) 2021 Tencent. All rights reserved.
//
// Licensed under the BSD 3-Clause License (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// https://opensource.org/licenses/BSD-3-Clause
//
// Unless required by applicable law or agreed to in writing, software distributed
// under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR
// CONDITIONS OF ANY KIND, either express or implied. See the License for the
// specific language governing permissions and limitations under the License.

package agentdiscovery

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/polarismesh/polaris-go/pkg/model"
)

func TestCacheScope(t *testing.T) {
	assert.Equal(t, connectorCacheScope, CacheScope(context.Background()))

	first := CacheScope(model.WithAgentDiscoveryToken(context.Background(), "token-a"))
	second := CacheScope(model.WithAgentDiscoveryToken(context.Background(), "token-b"))
	repeated := CacheScope(model.WithAgentDiscoveryToken(context.Background(), "token-a"))

	assert.NotEmpty(t, first)
	assert.NotEqual(t, first, second)
	assert.Equal(t, first, repeated)
	assert.True(t, strings.HasPrefix(first, tokenCacheScopePrefix))
	assert.NotContains(t, first, "token-a")
}
