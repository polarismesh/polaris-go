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
	addresses := []string{"127.0.0.1:8091", "127.0.0.1:8092"}
	connectorA := CacheScope(context.Background(), "connector-a", "grpc", addresses)
	connectorB := CacheScope(context.Background(), "connector-b", "grpc", addresses)
	connectorOtherBackend := CacheScope(
		context.Background(), "connector-a", "grpc", []string{"127.0.0.1:18091"})
	connectorReordered := CacheScope(
		context.Background(), "connector-a", "grpc", []string{"127.0.0.1:8092", "127.0.0.1:8091"})
	connectorDuplicated := CacheScope(
		context.Background(), "connector-a", "grpc",
		[]string{"127.0.0.1:8091", "127.0.0.1:8092", "127.0.0.1:8091"})
	connectorOtherProtocol := CacheScope(
		context.Background(), "connector-a", "https", addresses)

	assert.NotEmpty(t, connectorA)
	assert.NotEqual(t, connectorA, connectorB)
	assert.NotEqual(t, connectorA, connectorOtherBackend)
	assert.NotEqual(t, connectorA, connectorOtherProtocol)
	assert.Equal(t, connectorA, connectorReordered)
	assert.Equal(t, connectorA, connectorDuplicated)
	assert.True(t, strings.HasPrefix(connectorA, connectorCacheScopePrefix))
	assert.NotContains(t, connectorA, "connector-a")

	first := CacheScope(
		model.WithAgentDiscoveryToken(context.Background(), "token-a"), "connector-a", "grpc", addresses)
	second := CacheScope(
		model.WithAgentDiscoveryToken(context.Background(), "token-b"), "connector-a", "grpc", addresses)
	repeated := CacheScope(
		model.WithAgentDiscoveryToken(context.Background(), "token-a"), "connector-a", "grpc", addresses)
	otherBackend := CacheScope(
		model.WithAgentDiscoveryToken(context.Background(), "token-a"), "connector-a", "grpc",
		[]string{"127.0.0.1:18091"})
	otherConnectorToken := CacheScope(
		model.WithAgentDiscoveryToken(context.Background(), "token-a"), "connector-b", "grpc", addresses)

	assert.NotEmpty(t, first)
	assert.NotEqual(t, first, second)
	assert.NotEqual(t, first, otherBackend)
	assert.Equal(t, first, repeated)
	assert.Equal(t, first, otherConnectorToken)
	assert.True(t, strings.HasPrefix(first, tokenCacheScopePrefix))
	assert.NotContains(t, first, "token-a")
}
