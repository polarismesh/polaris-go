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

package polaris

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/golang/protobuf/jsonpb"
	apimodel "github.com/polarismesh/specification/source/go/api/v1/model"
	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	sdkapi "github.com/polarismesh/polaris-go/api"
	"github.com/polarismesh/polaris-go/internal/agentdiscovery"
	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin/common"
	"github.com/polarismesh/polaris-go/pkg/plugin/localregistry"
	lrplug "github.com/polarismesh/polaris-go/plugin/localregistry/common"
)

type agentDiscoveryHandler func(
	context.Context, *apiservice.DiscoverRequest, metadata.MD,
) (*apiservice.DiscoverResponse, error)

type agentDiscoveryGRPCServer struct {
	apiservice.UnimplementedPolarisGRPCServer
	handler agentDiscoveryHandler
}

func (s *agentDiscoveryGRPCServer) Discover(stream apiservice.PolarisGRPC_DiscoverServer) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	headers, _ := metadata.FromIncomingContext(stream.Context())
	resp, err := s.handler(stream.Context(), req, headers)
	if err != nil {
		return err
	}
	if resp == nil {
		return status.Error(codes.Internal, "empty test response")
	}
	return stream.Send(resp)
}

type capturedAgentDiscoveryRequest struct {
	request *apiservice.DiscoverRequest
	headers metadata.MD
}

type agentDiscoveryCallResult struct {
	token    string
	response *model.DiscoverAgentServicesResponse
	err      error
}

func startAgentDiscoveryServer(t *testing.T, server apiservice.PolarisGRPCServer) string {
	t.Helper()
	address, _ := startStoppableAgentDiscoveryServer(t, server)
	return address
}

func startStoppableAgentDiscoveryServer(
	t *testing.T, server apiservice.PolarisGRPCServer,
) (string, *grpc.Server) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	grpcServer := grpc.NewServer()
	apiservice.RegisterPolarisGRPCServer(grpcServer, server)
	go func() {
		_ = grpcServer.Serve(listener)
	}()
	t.Cleanup(func() {
		grpcServer.Stop()
		_ = listener.Close()
	})
	return listener.Addr().String(), grpcServer
}

func newAgentDiscoverySDKContext(t *testing.T, address string) sdkapi.SDKContext {
	t.Helper()
	cfg := config.NewDefaultConfiguration([]string{address})
	cfg.GetGlobal().GetAPI().SetTimeout(2 * time.Second)
	sdkContext, err := sdkapi.InitContextByConfig(cfg)
	require.NoError(t, err)
	return sdkContext
}

func newAgentDiscoveryCacheReader(
	t *testing.T, sdkContext sdkapi.SDKContext,
) localregistry.AgentDiscoveryCacheReader {
	t.Helper()
	plugin, err := sdkContext.GetPlugins().GetPlugin(common.TypeLocalRegistry, config.DefaultLocalCache)
	require.NoError(t, err)
	provider, ok := plugin.(localregistry.AgentDiscoveryCacheProvider)
	require.True(t, ok, "local registry proxy does not expose Agent discovery cache")
	cache, ok := provider.GetAgentDiscoveryCache()
	require.True(t, ok, "local registry does not support Agent discovery cache")
	reader, ok := cache.(localregistry.AgentDiscoveryCacheReader)
	require.True(t, ok, "local registry does not expose persisted Agent catalogs")
	return reader
}

func agentDiscoveryCacheScope(ctx context.Context, sdkContext sdkapi.SDKContext) string {
	connector := sdkContext.GetConfig().GetGlobal().GetServerConnector()
	return agentdiscovery.CacheScope(
		ctx, connector.GetToken(), connector.GetProtocol(), connector.GetAddresses())
}

func newAgentCatalogResponse(
	namespace, revision string, services ...*apiservice.Service,
) *apiservice.DiscoverResponse {
	header := &apiservice.Service{
		Namespace:   wrapperspb.String(namespace),
		ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
	}
	if revision != "" {
		header.Revision = wrapperspb.String(revision)
	}
	return &apiservice.DiscoverResponse{
		Code:     wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess)),
		Info:     wrapperspb.String("success"),
		Type:     apiservice.DiscoverResponse_SERVICES,
		Service:  header,
		Services: services,
	}
}

func newAgentCatalogService(namespace, name string, serviceMetadata map[string]string) *apiservice.Service {
	return &apiservice.Service{
		Namespace:   wrapperspb.String(namespace),
		Name:        wrapperspb.String(name),
		ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
		Metadata:    serviceMetadata,
	}
}

func newAgentDiscoveryCallContext(token string) context.Context {
	return model.WithAgentDiscoveryToken(context.Background(), token)
}

func TestAgentDiscoveryRootAPIQueriesTypedCatalog(t *testing.T) {
	captured := make(chan capturedAgentDiscoveryRequest, 1)
	server := &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, req *apiservice.DiscoverRequest, headers metadata.MD,
	) (*apiservice.DiscoverResponse, error) {
		captured <- capturedAgentDiscoveryRequest{request: req, headers: headers}
		return newAgentCatalogResponse("Production", "catalog-revision-1",
			newAgentCatalogService("Production", "billing-refunds", map[string]string{
				"ai-agent-card-url": "https://agent.example/card",
			}),
			newAgentCatalogService("External", "exported-agent", nil),
		), nil
	}}
	sdkContext := newAgentDiscoverySDKContext(t, startAgentDiscoveryServer(t, server))
	defer sdkContext.Destroy()

	response, err := NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
		metadata.AppendToOutgoingContext(newAgentDiscoveryCallContext("call-token"), "request-id", "caller"),
		&model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	assert.Equal(t, "catalog-revision-1", response.CatalogRevision)
	require.Len(t, response.Services, 1)
	assert.Equal(t, "Production", response.Services[0].Namespace)
	assert.Equal(t, "billing-refunds", response.Services[0].Name)
	assert.Equal(t, model.ServiceTypeAIAgent, response.Services[0].Type)
	assert.Equal(t, "https://agent.example/card",
		response.Services[0].Metadata["ai-agent-card-url"])

	request := <-captured
	assert.Equal(t, apiservice.DiscoverRequest_SERVICES, request.request.GetType())
	require.NotNil(t, request.request.GetService())
	assert.Equal(t, "Production", request.request.GetService().GetNamespace().GetValue())
	assert.Equal(t, apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
		request.request.GetService().GetServiceType())
	assert.Nil(t, request.request.GetService().GetRevision())
	assert.Equal(t, []string{"call-token"}, request.headers.Get("x-polaris-token"))
	require.Len(t, request.headers.Get("request-id"), 1)
	assert.NotEmpty(t, request.headers.Get("request-id")[0])
	assert.NotEqual(t, "caller", request.headers.Get("request-id")[0])
}

func TestAgentDiscoverySwitchesAfterTransportFailure(t *testing.T) {
	received := make(chan string, 8)
	start := func(name string) (string, *grpc.Server) {
		return startStoppableAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
			_ context.Context, req *apiservice.DiscoverRequest, _ metadata.MD,
		) (*apiservice.DiscoverResponse, error) {
			if req.GetType() != apiservice.DiscoverRequest_SERVICES {
				return nil, status.Error(codes.Unimplemented, "fixture only serves Agent discovery")
			}
			received <- name
			return newAgentCatalogResponse("Production", ""), nil
		}})
	}
	firstAddr, first := start("first")
	secondAddr, second := start("second")
	cfg := config.NewDefaultConfiguration([]string{firstAddr, secondAddr})
	cfg.GetGlobal().GetAPI().SetTimeout(500 * time.Millisecond)
	sdkContext, err := sdkapi.InitContextByConfig(cfg)
	require.NoError(t, err)
	defer sdkContext.Destroy()
	discovery := NewAgentDiscoveryAPIByContext(sdkContext)
	request := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	_, err = discovery.DiscoverAgentServices(context.Background(), request)
	require.NoError(t, err)
	active := <-received
	spare := "first"
	if active == "first" {
		first.Stop()
		spare = "second"
	} else {
		second.Stop()
	}

	var response *model.DiscoverAgentServicesResponse
	for attempt := 0; attempt < 4; attempt++ {
		response, err = discovery.DiscoverAgentServices(context.Background(), request)
		if err == nil {
			break
		}
	}
	require.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, spare, <-received)
}

func TestAgentDiscoveryKeepsConnectionOnServerUnavailable(t *testing.T) {
	addresses := make(chan string, 2)
	start := func(name string) string {
		return startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
			_ context.Context, req *apiservice.DiscoverRequest, _ metadata.MD,
		) (*apiservice.DiscoverResponse, error) {
			if req.GetType() != apiservice.DiscoverRequest_SERVICES {
				return nil, status.Error(codes.Unimplemented, "fixture only serves Agent discovery")
			}
			addresses <- name
			return nil, status.Error(codes.Unavailable, "temporary server outage")
		}})
	}
	cfg := config.NewDefaultConfiguration([]string{start("first"), start("second")})
	sdkContext, err := sdkapi.InitContextByConfig(cfg)
	require.NoError(t, err)
	defer sdkContext.Destroy()
	discovery := NewAgentDiscoveryAPIByContext(sdkContext)
	request := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	for attempt := 0; attempt < 2; attempt++ {
		_, err = discovery.DiscoverAgentServices(context.Background(), request)
		require.Equal(t, model.ErrCodeNetworkError, model.GetErrorCodeFromError(err))
	}
	assert.Equal(t, <-addresses, <-addresses)
}

func TestAgentDiscoveryIsolatesConcurrentCallCredentials(t *testing.T) {
	requestIDs := make(chan string, 64)
	server := &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, _ *apiservice.DiscoverRequest, headers metadata.MD,
	) (*apiservice.DiscoverResponse, error) {
		tokens := headers.Get("x-polaris-token")
		if len(tokens) != 1 {
			return nil, status.Error(codes.Unauthenticated, "missing call token")
		}
		ids := headers.Get("request-id")
		if len(ids) != 1 || ids[0] == "" {
			return nil, status.Error(codes.InvalidArgument, "missing request id")
		}
		requestIDs <- ids[0]
		return newAgentCatalogResponse("Production", "catalog-revision-1",
			newAgentCatalogService("Production", tokens[0], nil),
		), nil
	}}
	sdkContext := newAgentDiscoverySDKContext(t, startAgentDiscoveryServer(t, server))
	defer sdkContext.Destroy()
	discovery := NewAgentDiscoveryAPIByContext(sdkContext)

	const calls = 32
	results := make(chan agentDiscoveryCallResult, calls)
	var waitGroup sync.WaitGroup
	for index := 0; index < calls; index++ {
		token := "token-a"
		if index%2 == 1 {
			token = "token-b"
		}
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			response, err := discovery.DiscoverAgentServices(
				newAgentDiscoveryCallContext(token),
				&model.DiscoverAgentServicesRequest{Namespace: "Production"})
			results <- agentDiscoveryCallResult{token: token, response: response, err: err}
		}()
	}
	waitGroup.Wait()
	close(results)

	for result := range results {
		require.NoError(t, result.err)
		require.Len(t, result.response.Services, 1)
		assert.Equal(t, result.token, result.response.Services[0].Name)
	}
	close(requestIDs)
	uniqueRequestIDs := make(map[string]struct{}, calls)
	for requestID := range requestIDs {
		assert.NotEmpty(t, requestID)
		uniqueRequestIDs[requestID] = struct{}{}
	}
	assert.Len(t, uniqueRequestIDs, calls)
}

func TestAgentDiscoveryAllowsEmptyCatalog(t *testing.T) {
	server := &agentDiscoveryGRPCServer{handler: func(
		context.Context, *apiservice.DiscoverRequest, metadata.MD,
	) (*apiservice.DiscoverResponse, error) {
		return newAgentCatalogResponse("Production", ""), nil
	}}
	sdkContext := newAgentDiscoverySDKContext(t, startAgentDiscoveryServer(t, server))
	defer sdkContext.Destroy()

	response, err := NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	assert.Empty(t, response.CatalogRevision)
	assert.NotNil(t, response.Services)
	assert.Empty(t, response.Services)
}

func TestAgentDiscoveryPersistsValidatedCatalog(t *testing.T) {
	server := &agentDiscoveryGRPCServer{handler: func(
		context.Context, *apiservice.DiscoverRequest, metadata.MD,
	) (*apiservice.DiscoverResponse, error) {
		return newAgentCatalogResponse("Production", "catalog-revision-1",
			newAgentCatalogService("Production", "billing-refunds", map[string]string{
				"owner": "agent-team",
			}),
			newAgentCatalogService("External", "exported-agent", nil),
		), nil
	}}
	persistDir := t.TempDir()
	cfg := config.NewDefaultConfiguration([]string{startAgentDiscoveryServer(t, server)})
	cfg.GetGlobal().GetAPI().SetTimeout(2 * time.Second)
	cfg.GetConsumer().GetLocalCache().SetPersistDir(persistDir)
	sdkContext, err := sdkapi.InitContextByConfig(cfg)
	require.NoError(t, err)
	defer sdkContext.Destroy()

	ctx := newAgentDiscoveryCallContext("call-token")
	response, err := NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
		ctx, &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Len(t, response.Services, 1)

	cacheFile := filepath.Join(persistDir, lrplug.ServiceEventKeyToFileName(model.ServiceEventKey{
		ServiceKey: model.ServiceKey{
			Namespace: "Production",
			Service:   agentDiscoveryCacheScope(ctx, sdkContext),
		},
		Type: model.EventAgentServices,
	}))
	require.Eventually(t, func() bool {
		_, statErr := os.Stat(cacheFile)
		return statErr == nil
	}, 5*time.Second, 50*time.Millisecond)

	raw, err := os.ReadFile(cacheFile)
	require.NoError(t, err)
	cached := &apiservice.DiscoverResponse{}
	require.NoError(t, jsonpb.Unmarshal(bytes.NewReader(raw), cached))
	assert.Equal(t, apiservice.DiscoverResponse_SERVICES, cached.GetType())
	assert.Equal(t, "Production", cached.GetService().GetNamespace().GetValue())
	assert.Equal(t, agentDiscoveryCacheScope(ctx, sdkContext), cached.GetService().GetName().GetValue())
	assert.Equal(t, apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
		cached.GetService().GetServiceType())
	require.Len(t, cached.GetServices(), 1)
	assert.Equal(t, "Production", cached.GetServices()[0].GetNamespace().GetValue())
	assert.Equal(t, "billing-refunds", cached.GetServices()[0].GetName().GetValue())
	assert.Equal(t, apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
		cached.GetServices()[0].GetServiceType())
	assert.Equal(t, "agent-team", cached.GetServices()[0].GetMetadata()["owner"])

	response, err = NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Len(t, response.Services, 1)
	connectorCacheFile := filepath.Join(persistDir, lrplug.ServiceEventKeyToFileName(model.ServiceEventKey{
		ServiceKey: model.ServiceKey{
			Namespace: "Production",
			Service:   agentDiscoveryCacheScope(context.Background(), sdkContext),
		},
		Type: model.EventAgentServices,
	}))
	require.Eventually(t, func() bool {
		_, statErr := os.Stat(connectorCacheFile)
		return statErr == nil
	}, 5*time.Second, 50*time.Millisecond)
}

func TestAgentDiscoveryKeepsActiveCatalogBeyondTTL(t *testing.T) {
	server := &agentDiscoveryGRPCServer{handler: func(
		context.Context, *apiservice.DiscoverRequest, metadata.MD,
	) (*apiservice.DiscoverResponse, error) {
		return newAgentCatalogResponse("Production", "catalog-revision-1",
			newAgentCatalogService("Production", "billing-refunds", nil),
		), nil
	}}
	persistDir := t.TempDir()
	cfg := config.NewDefaultConfiguration([]string{startAgentDiscoveryServer(t, server)})
	cfg.GetGlobal().GetAPI().SetTimeout(2 * time.Second)
	cfg.GetConsumer().GetLocalCache().SetPersistDir(persistDir)
	cfg.GetConsumer().GetLocalCache().SetServiceExpireTime(5 * time.Second)
	sdkContext, err := sdkapi.InitContextByConfig(cfg)
	require.NoError(t, err)
	defer sdkContext.Destroy()

	ctx := newAgentDiscoveryCallContext("call-token")
	discovery := NewAgentDiscoveryAPIByContext(sdkContext)
	request := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	response, err := discovery.DiscoverAgentServices(ctx, request)
	require.NoError(t, err)
	require.Len(t, response.Services, 1)

	cacheFile := filepath.Join(persistDir, lrplug.ServiceEventKeyToFileName(model.ServiceEventKey{
		ServiceKey: model.ServiceKey{
			Namespace: "Production",
			Service:   agentDiscoveryCacheScope(ctx, sdkContext),
		},
		Type: model.EventAgentServices,
	}))
	require.Eventually(t, func() bool {
		_, statErr := os.Stat(cacheFile)
		return statErr == nil
	}, 5*time.Second, 50*time.Millisecond)

	deadline := time.Now().Add(8 * time.Second)
	nextQuery := time.Now()
	for time.Now().Before(deadline) {
		if !time.Now().Before(nextQuery) {
			response, err = discovery.DiscoverAgentServices(ctx, request)
			require.NoError(t, err)
			require.Len(t, response.Services, 1)
			nextQuery = nextQuery.Add(125 * time.Millisecond)
		}
		if _, statErr := os.Stat(cacheFile); statErr != nil {
			t.Fatalf("active Agent catalog cache file was removed: %v", statErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAgentDiscoveryReloadsPersistedCatalogByScope(t *testing.T) {
	server := &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, _ *apiservice.DiscoverRequest, headers metadata.MD,
	) (*apiservice.DiscoverResponse, error) {
		name := "connector-agent"
		revision := "connector-revision"
		if tokens := headers.Get("x-polaris-token"); len(tokens) > 0 {
			switch tokens[0] {
			case "token-a":
				name, revision = "token-a-agent", "token-a-revision"
			case "token-b":
				name, revision = "token-b-agent", "token-b-revision"
			}
		}
		return newAgentCatalogResponse("Production", revision,
			newAgentCatalogService("Production", name, nil),
		), nil
	}}
	address := startAgentDiscoveryServer(t, server)
	persistDir := t.TempDir()
	newContext := func() sdkapi.SDKContext {
		t.Helper()
		cfg := config.NewDefaultConfiguration([]string{address})
		cfg.GetGlobal().GetAPI().SetTimeout(2 * time.Second)
		cfg.GetConsumer().GetLocalCache().SetPersistDir(persistDir)
		sdkContext, err := sdkapi.InitContextByConfig(cfg)
		require.NoError(t, err)
		return sdkContext
	}

	firstContext := newContext()
	discovery := NewAgentDiscoveryAPIByContext(firstContext)
	request := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	tokenA := newAgentDiscoveryCallContext("token-a")
	tokenB := newAgentDiscoveryCallContext("token-b")
	for _, ctx := range []context.Context{tokenA, tokenB, context.Background()} {
		response, err := discovery.DiscoverAgentServices(ctx, request)
		require.NoError(t, err)
		require.Len(t, response.Services, 1)
	}
	for _, ctx := range []context.Context{tokenA, tokenB, context.Background()} {
		scope := agentDiscoveryCacheScope(ctx, firstContext)
		cacheFile := filepath.Join(persistDir, lrplug.ServiceEventKeyToFileName(model.ServiceEventKey{
			ServiceKey: model.ServiceKey{Namespace: "Production", Service: scope},
			Type:       model.EventAgentServices,
		}))
		require.Eventually(t, func() bool {
			_, statErr := os.Stat(cacheFile)
			return statErr == nil
		}, 5*time.Second, 50*time.Millisecond)
	}
	firstContext.Destroy()

	secondContext := newContext()
	defer secondContext.Destroy()
	reader := newAgentDiscoveryCacheReader(t, secondContext)
	for _, expected := range []struct {
		ctx      context.Context
		name     string
		revision string
	}{
		{ctx: tokenA, name: "token-a-agent", revision: "token-a-revision"},
		{ctx: tokenB, name: "token-b-agent", revision: "token-b-revision"},
		{ctx: context.Background(), name: "connector-agent", revision: "connector-revision"},
	} {
		cached, ok := reader.GetAgentServices(expected.ctx, "Production")
		require.True(t, ok, "persisted Agent catalog was not reloaded")
		require.Equal(t, expected.revision, cached.CatalogRevision)
		require.Len(t, cached.Services, 1)
		assert.Equal(t, expected.name, cached.Services[0].Name)
		assert.Equal(t, model.ServiceTypeAIAgent, cached.Services[0].Type)
	}
	_, ok := reader.GetAgentServices(newAgentDiscoveryCallContext("unknown-token"), "Production")
	assert.False(t, ok, "an unknown credential scope must not read another persisted catalog")
}

func TestAgentDiscoveryDoesNotReuseConnectorCatalogForAnotherConfig(t *testing.T) {
	handler := func(
		_ context.Context, _ *apiservice.DiscoverRequest, headers metadata.MD,
	) (*apiservice.DiscoverResponse, error) {
		name := "connector-agent"
		if tokens := headers.Get("x-polaris-token"); len(tokens) > 0 {
			name = tokens[0] + "-agent"
		}
		return newAgentCatalogResponse("Production", "connector-revision",
			newAgentCatalogService("Production", name, nil),
		), nil
	}
	firstAddress := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: handler})
	secondAddress := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: handler})
	persistDir := t.TempDir()
	newContext := func(address, token string) sdkapi.SDKContext {
		t.Helper()
		cfg := config.NewDefaultConfiguration([]string{address})
		cfg.GetGlobal().GetAPI().SetTimeout(2 * time.Second)
		cfg.GetGlobal().GetServerConnector().SetToken(token)
		cfg.GetConsumer().GetLocalCache().SetPersistDir(persistDir)
		sdkContext, err := sdkapi.InitContextByConfig(cfg)
		require.NoError(t, err)
		return sdkContext
	}

	firstContext := newContext(firstAddress, "connector-a")
	response, err := NewAgentDiscoveryAPIByContext(firstContext).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Len(t, response.Services, 1)
	persistedScope := agentDiscoveryCacheScope(context.Background(), firstContext)
	cacheFile := filepath.Join(persistDir, lrplug.ServiceEventKeyToFileName(model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "Production", Service: persistedScope},
		Type:       model.EventAgentServices,
	}))
	require.Eventually(t, func() bool {
		_, statErr := os.Stat(cacheFile)
		return statErr == nil
	}, 5*time.Second, 50*time.Millisecond)
	firstContext.Destroy()

	for _, test := range []struct {
		name    string
		address string
		token   string
	}{
		{name: "connector token", address: firstAddress, token: "connector-b"},
		{name: "backend address", address: secondAddress, token: "connector-a"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sdkContext := newContext(test.address, test.token)
			defer sdkContext.Destroy()
			assert.NotEqual(t, persistedScope, agentDiscoveryCacheScope(context.Background(), sdkContext))
			_, ok := newAgentDiscoveryCacheReader(t, sdkContext).GetAgentServices(
				context.Background(), "Production")
			assert.False(t, ok, "another SDK configuration must not read the persisted catalog")
		})
	}
}

func TestAgentDiscoveryEvictsInactiveCatalogWithoutPersistence(t *testing.T) {
	server := &agentDiscoveryGRPCServer{handler: func(
		context.Context, *apiservice.DiscoverRequest, metadata.MD,
	) (*apiservice.DiscoverResponse, error) {
		return newAgentCatalogResponse("Production", "catalog-revision-1",
			newAgentCatalogService("Production", "billing-refunds", nil),
		), nil
	}}
	cfg := config.NewDefaultConfiguration([]string{startAgentDiscoveryServer(t, server)})
	cfg.GetGlobal().GetAPI().SetTimeout(2 * time.Second)
	cfg.GetConsumer().GetLocalCache().SetPersistEnable(false)
	persistDir := t.TempDir()
	cfg.GetConsumer().GetLocalCache().SetPersistDir(persistDir)
	cfg.GetConsumer().GetLocalCache().SetServiceExpireTime(5 * time.Second)
	ctx := newAgentDiscoveryCallContext("call-token")
	connector := cfg.GetGlobal().GetServerConnector()
	scope := agentdiscovery.CacheScope(
		ctx, connector.GetToken(), connector.GetProtocol(), connector.GetAddresses())
	persisted := newAgentCatalogResponse("Production", "persisted-revision",
		newAgentCatalogService("Production", "persisted-agent", nil))
	persisted.Service.Name = wrapperspb.String(scope)
	raw, err := (&jsonpb.Marshaler{}).MarshalToString(persisted)
	require.NoError(t, err)
	cacheFile := filepath.Join(persistDir, lrplug.ServiceEventKeyToFileName(model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "Production", Service: scope},
		Type:       model.EventAgentServices,
	}))
	require.NoError(t, os.WriteFile(cacheFile, []byte(raw), 0600))

	sdkContext, err := sdkapi.InitContextByConfig(cfg)
	require.NoError(t, err)
	defer sdkContext.Destroy()

	reader := newAgentDiscoveryCacheReader(t, sdkContext)
	_, ok := reader.GetAgentServices(ctx, "Production")
	require.False(t, ok, "disk persistence is disabled and must not expose a persisted catalog")

	_, err = NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
		ctx, &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	_, ok = reader.GetAgentServices(ctx, "Production")
	require.True(t, ok)

	time.Sleep(8 * time.Second)
	_, ok = reader.GetAgentServices(ctx, "Production")
	assert.False(t, ok, "an inactive Agent catalog must expire without disk persistence")
}

func TestAgentDiscoveryAcceptsMergedHeaderWithoutServiceType(t *testing.T) {
	server := &agentDiscoveryGRPCServer{handler: func(
		context.Context, *apiservice.DiscoverRequest, metadata.MD,
	) (*apiservice.DiscoverResponse, error) {
		response := newAgentCatalogResponse("Production", "catalog-revision-1",
			newAgentCatalogService("Production", "billing-refunds", nil))
		response.Service.ServiceType = apiservice.ServiceType_SERVICE_TYPE_MICROSERVICE
		return response, nil
	}}
	sdkContext := newAgentDiscoverySDKContext(t, startAgentDiscoveryServer(t, server))
	defer sdkContext.Destroy()

	response, err := NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Len(t, response.Services, 1)
	assert.Equal(t, model.ServiceTypeAIAgent, response.Services[0].Type)
}

func TestAgentDiscoveryClassifiesServerResponses(t *testing.T) {
	tests := []struct {
		name     string
		server   apiservice.PolarisGRPCServer
		expected model.ErrCode
	}{
		{
			name: "legacy catalog without typed entries",
			server: &agentDiscoveryGRPCServer{handler: func(
				context.Context, *apiservice.DiscoverRequest, metadata.MD,
			) (*apiservice.DiscoverResponse, error) {
				response := newAgentCatalogResponse("Production", "catalog-revision-1",
					&apiservice.Service{
						Namespace: wrapperspb.String("Production"),
						Name:      wrapperspb.String("billing-refunds"),
					})
				response.Service.ServiceType = apiservice.ServiceType_SERVICE_TYPE_MICROSERVICE
				return response, nil
			}},
			expected: model.ErrCodeAgentDiscoveryUnsupported,
		},
		{
			name: "grpc permission denied",
			server: &agentDiscoveryGRPCServer{handler: func(
				context.Context, *apiservice.DiscoverRequest, metadata.MD,
			) (*apiservice.DiscoverResponse, error) {
				return nil, status.Error(codes.PermissionDenied, "denied")
			}},
			expected: model.ErrCodeUnauthorized,
		},
		{
			name: "grpc server deadline",
			server: &agentDiscoveryGRPCServer{handler: func(
				context.Context, *apiservice.DiscoverRequest, metadata.MD,
			) (*apiservice.DiscoverResponse, error) {
				return nil, status.Error(codes.DeadlineExceeded, "server deadline")
			}},
			expected: model.ErrCodeAPITimeoutError,
		},
		{
			name: "grpc server cancels call",
			server: &agentDiscoveryGRPCServer{handler: func(
				context.Context, *apiservice.DiscoverRequest, metadata.MD,
			) (*apiservice.DiscoverResponse, error) {
				return nil, status.Error(codes.Canceled, "server canceled")
			}},
			expected: model.ErrCodeServerUserError,
		},
		{
			name: "business access denied",
			server: &agentDiscoveryGRPCServer{handler: func(
				context.Context, *apiservice.DiscoverRequest, metadata.MD,
			) (*apiservice.DiscoverResponse, error) {
				return &apiservice.DiscoverResponse{
					Code: wrapperspb.UInt32(uint32(apimodel.Code_NotAllowedAccess)),
					Info: wrapperspb.String("denied"),
				}, nil
			}},
			expected: model.ErrCodeUnauthorized,
		},
		{
			name: "client api disabled",
			server: &agentDiscoveryGRPCServer{handler: func(
				context.Context, *apiservice.DiscoverRequest, metadata.MD,
			) (*apiservice.DiscoverResponse, error) {
				return &apiservice.DiscoverResponse{
					Code: wrapperspb.UInt32(uint32(apimodel.Code_ClientAPINotOpen)),
					Info: wrapperspb.String("disabled"),
				}, nil
			}},
			expected: model.ErrCodeAgentDiscoveryUnsupported,
		},
		{
			name: "data no change without snapshot",
			server: &agentDiscoveryGRPCServer{handler: func(
				context.Context, *apiservice.DiscoverRequest, metadata.MD,
			) (*apiservice.DiscoverResponse, error) {
				return &apiservice.DiscoverResponse{
					Code: wrapperspb.UInt32(uint32(apimodel.Code_DataNoChange)),
					Info: wrapperspb.String("no change"),
				}, nil
			}},
			expected: model.ErrCodeInvalidResponse,
		},
		{
			name:     "grpc method unimplemented",
			server:   &apiservice.UnimplementedPolarisGRPCServer{},
			expected: model.ErrCodeAgentDiscoveryUnsupported,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sdkContext := newAgentDiscoverySDKContext(t, startAgentDiscoveryServer(t, test.server))
			defer sdkContext.Destroy()
			_, err := NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
				context.Background(),
				&model.DiscoverAgentServicesRequest{Namespace: "Production"})
			require.Error(t, err)
			assert.Equal(t, test.expected, model.GetErrorCodeFromError(err))
			if test.name == "grpc server deadline" {
				assert.Equal(t, codes.DeadlineExceeded, status.Code(err))
				assert.NotErrorIs(t, err, context.DeadlineExceeded)
			}
			if test.name == "business access denied" {
				sdkErr, ok := err.(model.SDKError)
				require.True(t, ok)
				assert.Equal(t, uint32(apimodel.Code_NotAllowedAccess), sdkErr.ServerCode())
			}
		})
	}
}

func TestAgentDiscoveryPreservesCallerCancellation(t *testing.T) {
	received := make(chan struct{}, 1)
	server := &agentDiscoveryGRPCServer{handler: func(
		ctx context.Context, _ *apiservice.DiscoverRequest, _ metadata.MD,
	) (*apiservice.DiscoverResponse, error) {
		received <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	sdkContext := newAgentDiscoverySDKContext(t, startAgentDiscoveryServer(t, server))
	defer sdkContext.Destroy()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	_, err := NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
		ctx, &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	select {
	case <-received:
	default:
		t.Fatal("server did not receive the Agent discovery request")
	}
}

func TestAgentDiscoveryStopsWhenSDKContextIsDestroyed(t *testing.T) {
	received := make(chan struct{}, 1)
	server := &agentDiscoveryGRPCServer{handler: func(
		ctx context.Context, _ *apiservice.DiscoverRequest, _ metadata.MD,
	) (*apiservice.DiscoverResponse, error) {
		received <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	sdkContext := newAgentDiscoverySDKContext(t, startAgentDiscoveryServer(t, server))
	result := make(chan error, 1)
	go func() {
		_, err := NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
			context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
		result <- err
	}()

	select {
	case <-received:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive the Agent discovery request")
	}
	sdkContext.Destroy()
	select {
	case err := <-result:
		require.Error(t, err)
		assert.Equal(t, model.ErrCodeInvalidStateError, model.GetErrorCodeFromError(err))
		assert.False(t, errors.Is(err, context.Canceled))
	case <-time.After(2 * time.Second):
		t.Fatal("Agent discovery did not stop after SDK context destroy")
	}
}
