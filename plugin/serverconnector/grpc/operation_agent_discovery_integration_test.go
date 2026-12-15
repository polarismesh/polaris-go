//go:build integration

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

package grpc_test

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	polaris "github.com/polarismesh/polaris-go"
	"github.com/polarismesh/polaris-go/api"
	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/stretchr/testify/require"
)

func TestAgentDiscoveryRealServer(t *testing.T) {
	server := strings.TrimSpace(os.Getenv("POLARIS_SERVER"))
	if server == "" {
		t.Skip("POLARIS_SERVER is required for the real Agent discovery integration test")
	}
	port := 8091
	if value := strings.TrimSpace(os.Getenv("POLARIS_GRPC_PORT")); value != "" {
		parsed, err := strconv.Atoi(value)
		require.NoError(t, err)
		port = parsed
	}
	timeout := 30 * time.Second
	if value := strings.TrimSpace(os.Getenv("POLARIS_E2E_TIMEOUT")); value != "" {
		parsed, err := time.ParseDuration(value)
		require.NoError(t, err)
		timeout = parsed
	}
	namespace := strings.TrimSpace(os.Getenv("POLARIS_AGENT_DISCOVERY_NAMESPACE"))
	if namespace == "" {
		namespace = "go-agent-naming-e2e"
	}

	cfg := config.NewDefaultConfiguration([]string{server + ":" + strconv.Itoa(port)})
	cfg.GetGlobal().GetAPI().SetTimeout(timeout)
	cfg.GetGlobal().GetAPI().SetMaxRetryTimes(0)
	cfg.GetGlobal().GetServerConnector().SetConnectTimeout(timeout)
	cfg.GetGlobal().GetServerConnector().SetMessageTimeout(timeout)
	cfg.GetGlobal().GetAdmin().SetPort(0)
	cfg.GetGlobal().GetStatReporter().SetEnable(false)
	cfg.GetConsumer().GetLocalCache().SetPersistEnable(false)
	if token := strings.TrimSpace(os.Getenv("POLARIS_TOKEN")); token != "" {
		cfg.GetGlobal().GetServerConnector().SetToken(token)
	}
	sdkContext, err := api.InitContextByConfig(cfg)
	require.NoError(t, err)
	defer sdkContext.Destroy()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	response, err := polaris.NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
		ctx, &model.DiscoverAgentServicesRequest{Namespace: namespace})
	require.NoError(t, err)
	require.NotNil(t, response)
	if len(response.Services) > 0 {
		require.NotEmpty(t, response.CatalogRevision)
	}

	actual := make(map[string]struct{}, len(response.Services))
	for _, service := range response.Services {
		require.Equal(t, namespace, service.Namespace)
		require.Equal(t, model.ServiceTypeAIAgent, service.Type)
		require.NotEmpty(t, service.Name)
		actual[service.Name] = struct{}{}
	}
	for _, expected := range strings.Split(os.Getenv("POLARIS_AGENT_DISCOVERY_EXPECT_SERVICES"), ",") {
		expected = strings.TrimSpace(expected)
		if expected == "" {
			continue
		}
		_, exists := actual[expected]
		require.True(t, exists, "Agent service %s is not visible in namespace %s", expected, namespace)
	}
	t.Logf("Agent discovery returned %d service(s) from namespace %s", len(response.Services), namespace)
}
