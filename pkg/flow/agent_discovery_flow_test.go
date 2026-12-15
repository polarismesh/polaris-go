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

package flow

import (
	"context"
	"errors"
	"testing"
	"time"

	apimodel "github.com/polarismesh/specification/source/go/api/v1/model"
	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/polarismesh/polaris-go/internal/agentdiscovery"
	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin/localregistry"
)

type fakeAgentDiscoveryConnector struct {
	request  *apiservice.DiscoverRequest
	ctx      context.Context
	response *apiservice.DiscoverResponse
	err      error
	delay    time.Duration
	onCall   func()
}

type fakeAgentDiscoveryCache struct {
	localregistry.LocalRegistry
	namespace string
	scope     string
	response  *apiservice.DiscoverResponse
	calls     int
	err       error
}

func (f *fakeAgentDiscoveryCache) UpdateAgentServices(
	namespace, scope string, response *apiservice.DiscoverResponse,
) error {
	f.calls++
	f.namespace = namespace
	f.scope = scope
	f.response = response
	return f.err
}

func (f *fakeAgentDiscoveryConnector) DiscoverAgent(
	ctx context.Context, req *apiservice.DiscoverRequest,
) (*apiservice.DiscoverResponse, error) {
	f.ctx = ctx
	f.request = req
	if f.onCall != nil {
		f.onCall()
	}
	if f.delay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(f.delay):
		}
	}
	return f.response, f.err
}

func newAgentDiscoveryTestEngine(
	connector *fakeAgentDiscoveryConnector,
) *Engine {
	cfg := config.NewDefaultConfiguration([]string{"127.0.0.1:8091"})
	return &Engine{configuration: cfg, agentDiscoveryConnector: connector}
}

func newAgentDiscoveryTestResponse(services ...*apiservice.Service) *apiservice.DiscoverResponse {
	response := &apiservice.DiscoverResponse{
		Code: wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess)),
		Info: wrapperspb.String("success"),
		Type: apiservice.DiscoverResponse_SERVICES,
		Service: &apiservice.Service{
			Namespace:   wrapperspb.String("Production"),
			ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
		},
		Services: services,
	}
	if len(services) > 0 {
		response.Service.Revision = wrapperspb.String("catalog-revision-1")
	}
	return response
}

func newAgentDiscoveryTestService(namespace, name string, metadata map[string]string) *apiservice.Service {
	return &apiservice.Service{
		Namespace:   wrapperspb.String(namespace),
		Name:        wrapperspb.String(name),
		ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
		Metadata:    metadata,
	}
}

func TestAgentDiscoveryBuildsTypedServicesRequest(t *testing.T) {
	connector := &fakeAgentDiscoveryConnector{response: newAgentDiscoveryTestResponse()}
	engine := newAgentDiscoveryTestEngine(connector)

	response, err := engine.SyncDiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.NotNil(t, response)
	require.NotNil(t, connector.request)
	assert.Equal(t, apiservice.DiscoverRequest_SERVICES, connector.request.GetType())
	require.NotNil(t, connector.request.GetService())
	assert.Equal(t, "Production", connector.request.GetService().GetNamespace().GetValue())
	assert.Equal(t, apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
		connector.request.GetService().GetServiceType())
	assert.Nil(t, connector.request.GetService().GetRevision())
	assert.Empty(t, response.Services)
	assert.NotNil(t, response.Services)
}

func TestAgentDiscoveryCachesValidatedCatalog(t *testing.T) {
	connector := &fakeAgentDiscoveryConnector{response: newAgentDiscoveryTestResponse(
		newAgentDiscoveryTestService("Production", "billing-refunds", map[string]string{"owner": "agent-team"}),
		newAgentDiscoveryTestService("External", "exported-agent", nil),
	)}
	cache := &fakeAgentDiscoveryCache{}
	engine := newAgentDiscoveryTestEngine(connector)
	engine.registry = cache

	response, err := engine.SyncDiscoverAgentServices(
		model.WithAgentDiscoveryToken(context.Background(), "call-token"),
		&model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Len(t, response.Services, 1)
	require.Equal(t, 1, cache.calls)
	assert.Equal(t, "Production", cache.namespace)
	assert.NotEmpty(t, cache.scope)
	require.NotNil(t, cache.response)
	require.Len(t, cache.response.GetServices(), 1)
	assert.Equal(t, "Production", cache.response.GetServices()[0].GetNamespace().GetValue())
	assert.Equal(t, "billing-refunds", cache.response.GetServices()[0].GetName().GetValue())
	assert.Equal(t, apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
		cache.response.GetServices()[0].GetServiceType())
	assert.Equal(t, "agent-team", cache.response.GetServices()[0].GetMetadata()["owner"])
}

func TestAgentDiscoverySkipsCacheForInvalidCatalog(t *testing.T) {
	response := newAgentDiscoveryTestResponse(&apiservice.Service{
		Namespace:   wrapperspb.String("Production"),
		Name:        wrapperspb.String("billing-refunds"),
		ServiceType: apiservice.ServiceType_SERVICE_TYPE_MCP_SERVER,
	})
	cache := &fakeAgentDiscoveryCache{}
	engine := newAgentDiscoveryTestEngine(&fakeAgentDiscoveryConnector{response: response})
	engine.registry = cache

	_, err := engine.SyncDiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.Error(t, err)
	assert.Equal(t, model.ErrCodeAgentDiscoveryUnsupported, model.GetErrorCodeFromError(err))
	assert.Zero(t, cache.calls)
}

func TestAgentDiscoveryCacheFailureDoesNotFailQuery(t *testing.T) {
	cache := &fakeAgentDiscoveryCache{err: errors.New("cache failed")}
	engine := newAgentDiscoveryTestEngine(
		&fakeAgentDiscoveryConnector{response: newAgentDiscoveryTestResponse()})
	engine.registry = cache

	response, err := engine.SyncDiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, 1, cache.calls)
	connector := engine.configuration.GetGlobal().GetServerConnector()
	assert.Equal(t, agentdiscovery.CacheScope(
		context.Background(), connector.GetToken(), connector.GetProtocol(), connector.GetAddresses()),
		cache.scope)
}

func TestAgentDiscoveryCacheScopeFollowsConnectorConfig(t *testing.T) {
	connector := &fakeAgentDiscoveryConnector{response: newAgentDiscoveryTestResponse()}
	cache := &fakeAgentDiscoveryCache{}
	engine := newAgentDiscoveryTestEngine(connector)
	engine.registry = cache
	serverConnector := engine.configuration.GetGlobal().GetServerConnector()
	serverConnector.SetToken("connector-a")
	serverConnector.SetAddresses([]string{"127.0.0.1:8091"})

	_, err := engine.SyncDiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	firstScope := cache.scope

	serverConnector.SetToken("connector-b")
	serverConnector.SetAddresses([]string{"127.0.0.1:18091"})
	_, err = engine.SyncDiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)

	assert.Equal(t, 2, cache.calls)
	assert.NotEqual(t, firstScope, cache.scope)
}

func TestAgentDiscoveryFiltersDeduplicatesAndCopiesServices(t *testing.T) {
	metadata := map[string]string{"ai-agent-card-url": "https://agent.example/card"}
	connector := &fakeAgentDiscoveryConnector{response: newAgentDiscoveryTestResponse(
		newAgentDiscoveryTestService("Production", "billing-refunds", metadata),
		newAgentDiscoveryTestService("Production", "billing-refunds", map[string]string{
			"ai-agent-card-url": "https://agent.example/card",
		}),
		newAgentDiscoveryTestService("External", "exported-agent", nil),
		newAgentDiscoveryTestService("Production", "order-support", nil),
	)}
	engine := newAgentDiscoveryTestEngine(connector)

	response, err := engine.SyncDiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	assert.Equal(t, "catalog-revision-1", response.CatalogRevision)
	require.Len(t, response.Services, 2)
	assert.Equal(t, "billing-refunds", response.Services[0].Name)
	assert.Equal(t, model.ServiceTypeAIAgent, response.Services[0].Type)
	assert.Equal(t, "order-support", response.Services[1].Name)
	assert.NotNil(t, response.Services[1].Metadata)

	metadata["ai-agent-card-url"] = "https://changed.example/card"
	assert.Equal(t, "https://agent.example/card",
		response.Services[0].Metadata["ai-agent-card-url"])
}

func TestAgentDiscoveryAcceptsMergedHeaderWithoutServiceType(t *testing.T) {
	response := newAgentDiscoveryTestResponse(
		newAgentDiscoveryTestService("Production", "billing-refunds", nil),
	)
	response.Service.ServiceType = apiservice.ServiceType_SERVICE_TYPE_MICROSERVICE
	engine := newAgentDiscoveryTestEngine(&fakeAgentDiscoveryConnector{response: response})

	result, err := engine.SyncDiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Len(t, result.Services, 1)
	assert.Equal(t, model.ServiceTypeAIAgent, result.Services[0].Type)
}

func TestAgentDiscoveryRejectsInvalidResponses(t *testing.T) {
	tests := []struct {
		name     string
		response *apiservice.DiscoverResponse
		code     model.ErrCode
	}{
		{name: "nil response", code: model.ErrCodeInvalidResponse},
		{
			name: "missing business code",
			response: &apiservice.DiscoverResponse{
				Type:    apiservice.DiscoverResponse_SERVICES,
				Service: &apiservice.Service{Namespace: wrapperspb.String("Production")},
			},
			code: model.ErrCodeInvalidResponse,
		},
		{
			name: "data no change",
			response: &apiservice.DiscoverResponse{
				Code: wrapperspb.UInt32(uint32(apimodel.Code_DataNoChange)),
				Type: apiservice.DiscoverResponse_SERVICES,
			},
			code: model.ErrCodeInvalidResponse,
		},
		{
			name: "unknown response type",
			response: &apiservice.DiscoverResponse{
				Code: wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess)),
				Service: &apiservice.Service{
					Namespace:   wrapperspb.String("Production"),
					ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
				},
			},
			code: model.ErrCodeAgentDiscoveryUnsupported,
		},
		{
			name: "wrong response type",
			response: &apiservice.DiscoverResponse{
				Code: wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess)),
				Type: apiservice.DiscoverResponse_INSTANCE,
				Service: &apiservice.Service{
					Namespace:   wrapperspb.String("Production"),
					ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
				},
			},
			code: model.ErrCodeInvalidResponse,
		},
		{
			name: "missing header",
			response: &apiservice.DiscoverResponse{
				Code: wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess)),
				Type: apiservice.DiscoverResponse_SERVICES,
			},
			code: model.ErrCodeInvalidResponse,
		},
		{
			name: "header namespace mismatch",
			response: &apiservice.DiscoverResponse{
				Code: wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess)),
				Type: apiservice.DiscoverResponse_SERVICES,
				Service: &apiservice.Service{
					Namespace:   wrapperspb.String("Other"),
					ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
				},
			},
			code: model.ErrCodeInvalidResponse,
		},
		{
			name: "non-empty catalog without revision",
			response: &apiservice.DiscoverResponse{
				Code: wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess)),
				Type: apiservice.DiscoverResponse_SERVICES,
				Service: &apiservice.Service{
					Namespace:   wrapperspb.String("Production"),
					ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
				},
				Services: []*apiservice.Service{
					newAgentDiscoveryTestService("Production", "billing-refunds", nil),
				},
			},
			code: model.ErrCodeInvalidResponse,
		},
		{
			name:     "empty service entry",
			response: newAgentDiscoveryTestResponse(nil),
			code:     model.ErrCodeInvalidResponse,
		},
		{
			name: "wrong service entry type",
			response: newAgentDiscoveryTestResponse(&apiservice.Service{
				Namespace:   wrapperspb.String("Production"),
				Name:        wrapperspb.String("billing-refunds"),
				ServiceType: apiservice.ServiceType_SERVICE_TYPE_MCP_SERVER,
			}),
			code: model.ErrCodeAgentDiscoveryUnsupported,
		},
		{
			name: "missing service identity",
			response: newAgentDiscoveryTestResponse(&apiservice.Service{
				Namespace:   wrapperspb.String("Production"),
				ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
			}),
			code: model.ErrCodeInvalidResponse,
		},
		{
			name: "conflicting duplicate metadata",
			response: newAgentDiscoveryTestResponse(
				newAgentDiscoveryTestService("Production", "billing-refunds", map[string]string{"a": "1"}),
				newAgentDiscoveryTestService("Production", "billing-refunds", map[string]string{"a": "2"}),
			),
			code: model.ErrCodeInvalidResponse,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine := newAgentDiscoveryTestEngine(
				&fakeAgentDiscoveryConnector{response: test.response})
			_, err := engine.SyncDiscoverAgentServices(
				context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
			require.Error(t, err)
			assert.Equal(t, test.code, model.GetErrorCodeFromError(err))
		})
	}
}

func TestAgentDiscoveryMapsBusinessErrorsAndPreservesServerCode(t *testing.T) {
	tests := []struct {
		name       string
		serverCode apimodel.Code
		code       model.ErrCode
	}{
		{name: "api disabled", serverCode: apimodel.Code_ClientAPINotOpen,
			code: model.ErrCodeAgentDiscoveryUnsupported},
		{name: "unauthorized", serverCode: apimodel.Code_Unauthorized,
			code: model.ErrCodeUnauthorized},
		{name: "access denied", serverCode: apimodel.Code_NotAllowedAccess,
			code: model.ErrCodeUnauthorized},
		{name: "rate limited", serverCode: apimodel.Code_APIRateLimit,
			code: model.ErrCodeRequestLimit},
		{name: "server exception", serverCode: apimodel.Code_ExecuteException,
			code: model.ErrCodeServerException},
		{name: "user error", serverCode: apimodel.Code_InvalidParameter,
			code: model.ErrCodeServerUserError},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := &apiservice.DiscoverResponse{
				Code: wrapperspb.UInt32(uint32(test.serverCode)),
				Info: wrapperspb.String("server message"),
			}
			engine := newAgentDiscoveryTestEngine(
				&fakeAgentDiscoveryConnector{response: response})
			_, err := engine.SyncDiscoverAgentServices(
				context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
			require.Error(t, err)
			assert.Equal(t, test.code, model.GetErrorCodeFromError(err))
			sdkErr, ok := err.(model.SDKError)
			require.True(t, ok)
			assert.Equal(t, uint32(test.serverCode), sdkErr.ServerCode())
			assert.Equal(t, "server message", sdkErr.ServerInfo())
		})
	}
}

func TestAgentDiscoveryUsesShortestRequestBudget(t *testing.T) {
	t.Run("sdk timeout", func(t *testing.T) {
		connector := &fakeAgentDiscoveryConnector{delay: time.Second}
		engine := newAgentDiscoveryTestEngine(connector)
		engine.configuration.GetGlobal().GetAPI().SetTimeout(20 * time.Millisecond)
		_, err := engine.SyncDiscoverAgentServices(
			context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("caller deadline", func(t *testing.T) {
		connector := &fakeAgentDiscoveryConnector{delay: time.Second}
		engine := newAgentDiscoveryTestEngine(connector)
		engine.configuration.GetGlobal().GetAPI().SetTimeout(time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err := engine.SyncDiscoverAgentServices(
			ctx, &model.DiscoverAgentServicesRequest{Namespace: "Production"})
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("caller cancellation", func(t *testing.T) {
		connector := &fakeAgentDiscoveryConnector{delay: time.Second}
		engine := newAgentDiscoveryTestEngine(connector)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := engine.SyncDiscoverAgentServices(
			ctx, &model.DiscoverAgentServicesRequest{Namespace: "Production"})
		require.ErrorIs(t, err, context.Canceled)
		assert.Nil(t, connector.request)
	})

	t.Run("caller canceled during connector error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		connector := &fakeAgentDiscoveryConnector{
			onCall: cancel,
			err:    model.NewSDKError(model.ErrCodeNetworkError, nil, "connector failed"),
		}
		engine := newAgentDiscoveryTestEngine(connector)
		_, err := engine.SyncDiscoverAgentServices(
			ctx, &model.DiscoverAgentServicesRequest{Namespace: "Production"})
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestAgentDiscoveryRequiresConnectorAndValidRequest(t *testing.T) {
	engine := &Engine{configuration: config.NewDefaultConfiguration([]string{"127.0.0.1:8091"})}
	_, err := engine.SyncDiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	assert.Equal(t, model.ErrCodeAgentDiscoveryUnsupported, model.GetErrorCodeFromError(err))

	engine = newAgentDiscoveryTestEngine(&fakeAgentDiscoveryConnector{})
	_, err = engine.SyncDiscoverAgentServices(nil,
		&model.DiscoverAgentServicesRequest{Namespace: "Production"})
	assert.Equal(t, model.ErrCodeAPIInvalidArgument, model.GetErrorCodeFromError(err))

	_, err = engine.SyncDiscoverAgentServices(context.Background(), nil)
	assert.Equal(t, model.ErrCodeAPIInvalidArgument, model.GetErrorCodeFromError(err))

	connectorErr := errors.New("connector failed")
	engine = newAgentDiscoveryTestEngine(&fakeAgentDiscoveryConnector{err: connectorErr})
	_, err = engine.SyncDiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.ErrorIs(t, err, connectorErr)
}
