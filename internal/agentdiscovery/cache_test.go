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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCacheScope(t *testing.T) {
	addresses := []string{"127.0.0.1:8091", "127.0.0.1:8092"}
	connectorA := CacheScope("connector-a", "grpc", addresses)
	connectorB := CacheScope("connector-b", "grpc", addresses)
	connectorOtherBackend := CacheScope(
		"connector-a", "grpc", []string{"127.0.0.1:18091"})
	connectorReordered := CacheScope(
		"connector-a", "grpc", []string{"127.0.0.1:8092", "127.0.0.1:8091"})
	connectorDuplicated := CacheScope(
		"connector-a", "grpc",
		[]string{"127.0.0.1:8091", "127.0.0.1:8092", "127.0.0.1:8091"})
	connectorOtherProtocol := CacheScope(
		"connector-a", "https", addresses)

	assert.NotEmpty(t, connectorA)
	assert.NotEqual(t, connectorA, connectorB)
	assert.NotEqual(t, connectorA, connectorOtherBackend)
	assert.NotEqual(t, connectorA, connectorOtherProtocol)
	assert.Equal(t, connectorA, connectorReordered)
	assert.Equal(t, connectorA, connectorDuplicated)
	assert.True(t, strings.HasPrefix(connectorA, "connector-sha256-"))
	assert.NotContains(t, connectorA, "connector-a")
}
