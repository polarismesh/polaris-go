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
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang/protobuf/jsonpb"
	apimodel "github.com/polarismesh/specification/source/go/api/v1/model"
	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	sdkapi "github.com/polarismesh/polaris-go/api"
	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/model"
)

type agentDiscoveryGRPCServer struct {
	apiservice.UnimplementedPolarisGRPCServer
	handler func(context.Context, *apiservice.DiscoverRequest) (*apiservice.DiscoverResponse, error)
}

func (s *agentDiscoveryGRPCServer) Discover(stream apiservice.PolarisGRPC_DiscoverServer) error {
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		var resp *apiservice.DiscoverResponse
		switch req.GetType() {
		case apiservice.DiscoverRequest_SERVICES:
			resp, err = s.handler(stream.Context(), req)
		case apiservice.DiscoverRequest_INSTANCE:
			resp = &apiservice.DiscoverResponse{
				Code: wrapperspb.UInt32(uint32(apimodel.Code_NotFoundResource)),
				Type: apiservice.DiscoverResponse_INSTANCE, Service: req.GetService(),
			}
		case apiservice.DiscoverRequest_ROUTING:
			resp = &apiservice.DiscoverResponse{
				Code: wrapperspb.UInt32(uint32(apimodel.Code_NotFoundResource)),
				Type: apiservice.DiscoverResponse_ROUTING, Service: req.GetService(),
			}
		default:
			return status.Errorf(codes.Unimplemented, "mock Discover request %v", req.GetType())
		}
		if err != nil {
			return err
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
}

func startAgentDiscoveryServer(t *testing.T, server *agentDiscoveryGRPCServer) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	grpcServer := grpc.NewServer()
	apiservice.RegisterPolarisGRPCServer(grpcServer, server)
	go func() { _ = grpcServer.Serve(listener) }()
	t.Cleanup(grpcServer.Stop)
	return listener.Addr().String()
}

func newAgentDiscoveryTestContext(
	t *testing.T, address, token, persistDir string, persistEnable bool, timeout time.Duration,
) sdkapi.SDKContext {
	t.Helper()
	cfg := config.NewDefaultConfiguration([]string{address})
	cfg.GetGlobal().GetServerConnector().SetToken(token)
	cfg.GetGlobal().GetAPI().SetTimeout(timeout)
	cfg.GetGlobal().GetStatReporter().SetEnable(false)
	cfg.GetConsumer().GetLocalCache().SetPersistEnable(persistEnable)
	if persistDir != "" {
		cfg.GetConsumer().GetLocalCache().SetPersistDir(persistDir)
	}
	sdkContext, err := sdkapi.InitContextByConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(sdkContext.Destroy)
	return sdkContext
}

func startAgentDiscoveryTestContext(t *testing.T, server *agentDiscoveryGRPCServer, token string) sdkapi.SDKContext {
	t.Helper()
	address := startAgentDiscoveryServer(t, server)
	return newAgentDiscoveryTestContext(t, address, token, filepath.Join(t.TempDir(), "cache"), true, 5*time.Second)
}

func agentCatalogBackupFiles(persistDir string) []string {
	files, _ := filepath.Glob(filepath.Join(persistDir, "svc#*#*#agent_services.json"))
	return files
}

func waitForAgentCatalogBackup(t *testing.T, persistDir string, match func(*apiservice.DiscoverResponse) bool) (string, *apiservice.DiscoverResponse) {
	t.Helper()
	var backupPath string
	var backup *apiservice.DiscoverResponse
	require.Eventually(t, func() bool {
		for _, file := range agentCatalogBackupFiles(persistDir) {
			content, err := os.ReadFile(file)
			if err != nil {
				return false
			}
			response := &apiservice.DiscoverResponse{}
			if err := jsonpb.Unmarshal(bytes.NewReader(content), response); err != nil {
				return false
			}
			if match == nil || match(response) {
				backupPath, backup = file, response
				return true
			}
		}
		return false
	}, 3*time.Second, 20*time.Millisecond, "persisted Agent catalog backup was not written to %s", persistDir)
	return backupPath, backup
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

type agentCatalogFrame struct {
	request *apiservice.DiscoverRequest
	headers metadata.MD
	at      time.Time
}

func nextAgentCatalogFrame(t *testing.T, frames <-chan agentCatalogFrame) agentCatalogFrame {
	t.Helper()
	select {
	case frame := <-frames:
		return frame
	case <-time.After(6 * time.Second):
		t.Fatal("no catalog request arrived")
		return agentCatalogFrame{}
	}
}

func TestAgentDiscoveryRefreshesOnSharedStream(t *testing.T) {
	frames := make(chan agentCatalogFrame, 16)
	ordinary := make(chan metadata.MD, 8)
	var polls atomic.Int32
	server := &agentDiscoveryGRPCServer{handler: func(
		ctx context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		header, _ := metadata.FromIncomingContext(ctx)
		namespace := req.GetService().GetNamespace().GetValue()
		if req.GetService().GetServiceType() != apiservice.ServiceType_SERVICE_TYPE_AI_AGENT {
			ordinary <- header
			resp := newAgentCatalogResponse(namespace, "microservice-r1", &apiservice.Service{
				Namespace: wrapperspb.String(namespace), Name: wrapperspb.String("plain-service"),
			})
			resp.Service = req.GetService()
			resp.Service.Revision = wrapperspb.String("microservice-r1")
			return resp, nil
		}
		frames <- agentCatalogFrame{req, header, time.Now()}
		switch polls.Add(1) {
		case 1:
			return newAgentCatalogResponse(namespace, "r1", newAgentCatalogService(namespace, "first", map[string]string{"version": "one"})), nil
		case 2:
			resp := newAgentCatalogResponse(namespace, "r1")
			resp.Code = wrapperspb.UInt32(uint32(apimodel.Code_DataNoChange))
			return resp, nil
		case 3:
			return newAgentCatalogResponse(namespace, "r2", newAgentCatalogService(namespace, "second", nil)), nil
		default:
			// An empty catalog may carry the request's revision when all entries were removed.
			return newAgentCatalogResponse(namespace, "r2"), nil
		}
	}}
	sdkContext := startAgentDiscoveryTestContext(t, server, "connector-token")
	discovery := NewAgentDiscoveryAPIByContext(sdkContext)
	req := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	caller := metadata.AppendToOutgoingContext(context.Background(), "x-polaris-token", "ignored", "request-id", "caller")

	// Use both public APIs against the same namespace and concurrently initialize the catalog.
	var wg sync.WaitGroup
	const readers = 6
	type callResult struct {
		response *model.DiscoverAgentServicesResponse
		err      error
	}
	results := make(chan callResult, readers)
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			response, err := discovery.DiscoverAgentServices(caller, req)
			results <- callResult{response, err}
		}()
	}
	consumer := NewConsumerAPIByContext(sdkContext)
	services, err := consumer.GetServices(&GetServicesRequest{
		GetServicesRequest: model.GetServicesRequest{Namespace: req.Namespace},
	})
	require.NoError(t, err)
	require.Equal(t, []*model.ServiceKey{{Namespace: req.Namespace, Service: "plain-service"}}, services.Value)
	wg.Wait()
	for i := 0; i < readers; i++ {
		result := <-results
		require.NoError(t, result.err)
		require.Len(t, result.response.Services, 1)
		require.Equal(t, "first", result.response.Services[0].Name)
		result.response.Services[0].Metadata["version"] = "mutated"
	}

	first := nextAgentCatalogFrame(t, frames)
	require.Equal(t, req.Namespace, first.request.GetService().GetNamespace().GetValue())
	require.Nil(t, first.request.GetService().GetName())
	require.Nil(t, first.request.GetService().GetRevision())
	require.Equal(t, []string{"connector-token"}, first.headers.Get("x-polaris-token"))
	require.NotEmpty(t, first.headers.Get("request-id"))
	require.Equal(t, first.headers.Get("request-id"), (<-ordinary).Get("request-id"))

	for i := 0; i < 30; i++ {
		response, err := discovery.DiscoverAgentServices(caller, req)
		require.NoError(t, err)
		require.Equal(t, "one", response.Services[0].Metadata["version"])
	}
	require.EqualValues(t, 1, polls.Load(), "cache hits must not add Discover requests")
	second := nextAgentCatalogFrame(t, frames)
	require.Equal(t, "r1", second.request.GetService().GetRevision().GetValue())
	require.Equal(t, first.headers.Get("request-id"), second.headers.Get("request-id"))
	require.GreaterOrEqual(t, second.at.Sub(first.at), 1900*time.Millisecond)
	require.Less(t, second.at.Sub(first.at), 3*time.Second)
	response, err := discovery.DiscoverAgentServices(caller, req)
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	require.Len(t, response.Services, 1)
	require.Equal(t, "first", response.Services[0].Name)
	require.Equal(t, "r1", nextAgentCatalogFrame(t, frames).request.GetService().GetRevision().GetValue())
	require.Eventually(t, func() bool {
		result, err := discovery.DiscoverAgentServices(caller, req)
		return err == nil && result.CatalogRevision == "r2" && len(result.Services) == 1 && result.Services[0].Name == "second"
	}, time.Second, 10*time.Millisecond)
	require.Equal(t, "r2", nextAgentCatalogFrame(t, frames).request.GetService().GetRevision().GetValue())
	require.Eventually(t, func() bool {
		result, err := discovery.DiscoverAgentServices(caller, req)
		return err == nil && result.Services != nil && len(result.Services) == 0
	}, time.Second, 10*time.Millisecond)

	// The latest catalog snapshot is persisted to the LocalCache backup directory.
	backupPath, backup := waitForAgentCatalogBackup(t, sdkContext.GetConfig().GetConsumer().GetLocalCache().GetPersistDir(),
		func(response *apiservice.DiscoverResponse) bool {
			return response.GetService().GetRevision().GetValue() == "r2" && len(response.GetServices()) == 0
		})
	scope := backup.GetService().GetName().GetValue()
	require.True(t, strings.HasPrefix(scope, "connector-sha256-"))
	require.Equal(t, "svc#Production#"+scope+"#agent_services.json", filepath.Base(backupPath))
	require.NotContains(t, backupPath, "connector-token")
	require.Equal(t, uint32(apimodel.Code_ExecuteSuccess), backup.GetCode().GetValue())
	require.Equal(t, apiservice.DiscoverResponse_SERVICES, backup.GetType())
	require.Equal(t, "Production", backup.GetService().GetNamespace().GetValue())
	require.Equal(t, apiservice.ServiceType_SERVICE_TYPE_AI_AGENT, backup.GetService().GetServiceType())
}

func TestAgentDiscoveryAuthorizationAndNetworkFailures(t *testing.T) {
	frames := make(chan agentCatalogFrame, 16)
	var calls atomic.Int32
	server := &agentDiscoveryGRPCServer{handler: func(
		ctx context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		header, _ := metadata.FromIncomingContext(ctx)
		frames <- agentCatalogFrame{req, header, time.Now()}
		namespace := req.GetService().GetNamespace().GetValue()
		switch calls.Add(1) {
		case 1:
			return newAgentCatalogResponse(namespace, "initial", newAgentCatalogService(namespace, "one", nil)), nil
		case 2:
			return nil, status.Error(codes.Unavailable, "network interrupted")
		case 3:
			return &apiservice.DiscoverResponse{Type: apiservice.DiscoverResponse_SERVICES,
				Code: wrapperspb.UInt32(uint32(apimodel.Code_AuthTokenForbidden))}, nil
		case 4:
			return nil, status.Error(codes.PermissionDenied, "permission denied on stream")
		default:
			return newAgentCatalogResponse(namespace, "recovered", newAgentCatalogService(namespace, "two", nil)), nil
		}
	}}
	discovery := NewAgentDiscoveryAPIByContext(startAgentDiscoveryTestContext(t, server, ""))
	req := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	ctx := context.Background()
	_, err := discovery.DiscoverAgentServices(ctx, req)
	require.NoError(t, err)
	for _, token := range nextAgentCatalogFrame(t, frames).headers.Get("x-polaris-token") {
		require.Empty(t, token)
	}
	require.Equal(t, "initial", nextAgentCatalogFrame(t, frames).request.GetService().GetRevision().GetValue())
	result, err := discovery.DiscoverAgentServices(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "initial", result.CatalogRevision)

	require.Equal(t, "initial", nextAgentCatalogFrame(t, frames).request.GetService().GetRevision().GetValue())
	require.Eventually(t, func() bool {
		_, err := discovery.DiscoverAgentServices(ctx, req)
		sdkErr, ok := err.(model.SDKError)
		return ok && sdkErr.ErrorCode() == model.ErrCodeUnauthorized && sdkErr.ServerCode() == uint32(apimodel.Code_AuthTokenForbidden)
	}, time.Second, 10*time.Millisecond)
	require.Nil(t, nextAgentCatalogFrame(t, frames).request.GetService().GetRevision())
	require.Eventually(t, func() bool {
		_, err := discovery.DiscoverAgentServices(ctx, req)
		sdkErr, ok := err.(model.SDKError)
		return ok && sdkErr.ErrorCode() == model.ErrCodeUnauthorized && sdkErr.ServerCode() == 0
	}, time.Second, 10*time.Millisecond)
	require.Nil(t, nextAgentCatalogFrame(t, frames).request.GetService().GetRevision())
	require.Eventually(t, func() bool {
		result, err := discovery.DiscoverAgentServices(ctx, req)
		return err == nil && result != nil && result.CatalogRevision == "recovered"
	}, time.Second, 10*time.Millisecond)
}

func TestAgentDiscoveryCallerCancellationDoesNotCancelLoad(t *testing.T) {
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	server := &agentDiscoveryGRPCServer{handler: func(
		ctx context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		select {
		case arrived <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return newAgentCatalogResponse(req.GetService().GetNamespace().GetValue(), ""), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	sdkContext := startAgentDiscoveryTestContext(t, server, "")
	discovery := NewAgentDiscoveryAPIByContext(sdkContext)
	req := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	asynchronousCall := func(ctx context.Context) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := discovery.DiscoverAgentServices(ctx, req)
			done <- err
		}()
		return done
	}
	first := asynchronousCall(ctx)
	select {
	case <-arrived:
	case <-time.After(4 * time.Second):
		t.Fatal("first load never reached the server")
	}
	cancel()
	require.ErrorIs(t, <-first, context.Canceled)

	// The background request belongs to the SDKContext and can complete after a caller exits.
	close(release)
	result, err := discovery.DiscoverAgentServices(context.Background(), req)
	require.NoError(t, err)
	require.NotNil(t, result.Services)
	require.Empty(t, result.Services)
}

func TestAgentDiscoveryDestroyReleasesWaitingCaller(t *testing.T) {
	arrived := make(chan struct{}, 1)
	server := &agentDiscoveryGRPCServer{handler: func(
		ctx context.Context, _ *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		select {
		case arrived <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	sdkContext := startAgentDiscoveryTestContext(t, server, "")
	discovery := NewAgentDiscoveryAPIByContext(sdkContext)
	result := make(chan error, 1)
	go func() {
		_, err := discovery.DiscoverAgentServices(context.Background(),
			&model.DiscoverAgentServicesRequest{Namespace: "Production"})
		result <- err
	}()
	select {
	case <-arrived:
	case <-time.After(4 * time.Second):
		t.Fatal("first load did not reach the server")
	}
	sdkContext.Destroy()
	select {
	case err := <-result:
		require.Equal(t, model.ErrCodeInvalidStateError, model.GetErrorCodeFromError(err))
	case <-time.After(time.Second):
		t.Fatal("Destroy did not wake the catalog caller")
	}
}

func TestAgentDiscoveryPersistsCatalogAndRestoresOnRestart(t *testing.T) {
	frames := make(chan *apiservice.DiscoverRequest, 16)
	var updated atomic.Bool
	address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		if !updated.Load() {
			return newAgentCatalogResponse("Production", "r1",
				newAgentCatalogService("Production", "first", map[string]string{"version": "one"})), nil
		}
		frames <- req
		return newAgentCatalogResponse("Production", "r2",
			newAgentCatalogService("Production", "second", map[string]string{"version": "two"})), nil
	}})
	persistDir := filepath.Join(t.TempDir(), "cache")

	first := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	response, err := NewAgentDiscoveryAPIByContext(first).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	require.Len(t, response.Services, 1)
	require.Equal(t, "first", response.Services[0].Name)

	backupPath, backup := waitForAgentCatalogBackup(t, persistDir, nil)
	scope := backup.GetService().GetName().GetValue()
	require.True(t, strings.HasPrefix(scope, "connector-sha256-"))
	require.Equal(t, "svc#Production#"+scope+"#agent_services.json", filepath.Base(backupPath))
	require.NotContains(t, backupPath, "connector-token")
	require.Equal(t, uint32(apimodel.Code_ExecuteSuccess), backup.GetCode().GetValue())
	require.Equal(t, apiservice.DiscoverResponse_SERVICES, backup.GetType())
	require.Equal(t, "Production", backup.GetService().GetNamespace().GetValue())
	require.Equal(t, apiservice.ServiceType_SERVICE_TYPE_AI_AGENT, backup.GetService().GetServiceType())
	require.Equal(t, "r1", backup.GetService().GetRevision().GetValue())
	require.Len(t, backup.GetServices(), 1)
	require.Equal(t, "first", backup.GetServices()[0].GetName().GetValue())
	require.Equal(t, apiservice.ServiceType_SERVICE_TYPE_AI_AGENT, backup.GetServices()[0].GetServiceType())
	require.Equal(t, map[string]string{"version": "one"}, backup.GetServices()[0].GetMetadata())

	// Restart: the restored revision becomes the base of the first request and fresh data replaces the backup.
	first.Destroy()
	updated.Store(true)
	second := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	response, err = NewAgentDiscoveryAPIByContext(second).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Equal(t, "r2", response.CatalogRevision)
	require.Len(t, response.Services, 1)
	require.Equal(t, "second", response.Services[0].Name)
	select {
	case req := <-frames:
		require.Equal(t, "r1", req.GetService().GetRevision().GetValue())
		require.Equal(t, apiservice.ServiceType_SERVICE_TYPE_AI_AGENT, req.GetService().GetServiceType())
	default:
		t.Fatal("restored context did not send a Discover request")
	}
	_, refreshed := waitForAgentCatalogBackup(t, persistDir, func(response *apiservice.DiscoverResponse) bool {
		return response.GetService().GetRevision().GetValue() == "r2" && len(response.GetServices()) == 1 &&
			response.GetServices()[0].GetName().GetValue() == "second"
	})
	require.Equal(t, "r2", refreshed.GetService().GetRevision().GetValue())
}

func TestAgentDiscoveryRestoredCatalogConfirmedOnDataNoChange(t *testing.T) {
	frames := make(chan *apiservice.DiscoverRequest, 16)
	var restored atomic.Bool
	address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		if !restored.Load() {
			return newAgentCatalogResponse("Production", "r1",
				newAgentCatalogService("Production", "first", map[string]string{"version": "one"})), nil
		}
		frames <- req
		response := newAgentCatalogResponse("Production", "r1")
		response.Code = wrapperspb.UInt32(uint32(apimodel.Code_DataNoChange))
		response.Service.Revision = req.GetService().GetRevision()
		return response, nil
	}})
	persistDir := filepath.Join(t.TempDir(), "cache")
	first := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	_, err := NewAgentDiscoveryAPIByContext(first).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	_, _ = waitForAgentCatalogBackup(t, persistDir, nil)
	first.Destroy()

	restored.Store(true)
	second := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	response, err := NewAgentDiscoveryAPIByContext(second).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	require.Len(t, response.Services, 1)
	require.Equal(t, "first", response.Services[0].Name)
	select {
	case req := <-frames:
		require.Equal(t, "r1", req.GetService().GetRevision().GetValue())
	default:
		t.Fatal("restored context did not send a Discover request")
	}
}

func TestAgentDiscoveryRestoredCatalogFallsBackWhenRefreshFails(t *testing.T) {
	frames := make(chan *apiservice.DiscoverRequest, 16)
	var restored atomic.Bool
	address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		if !restored.Load() {
			return newAgentCatalogResponse("Production", "r1",
				newAgentCatalogService("Production", "first", map[string]string{"version": "one"})), nil
		}
		frames <- req
		return nil, status.Error(codes.Unavailable, "network interrupted")
	}})
	persistDir := filepath.Join(t.TempDir(), "cache")
	first := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	_, err := NewAgentDiscoveryAPIByContext(first).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	_, _ = waitForAgentCatalogBackup(t, persistDir, nil)
	first.Destroy()

	restored.Store(true)
	second := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	started := time.Now()
	response, err := NewAgentDiscoveryAPIByContext(second).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Less(t, time.Since(started), 3*time.Second, "restored snapshot should be served without waiting for the API timeout")
	require.Equal(t, "r1", response.CatalogRevision)
	require.Len(t, response.Services, 1)
	require.Equal(t, "first", response.Services[0].Name)
	select {
	case req := <-frames:
		require.Equal(t, "r1", req.GetService().GetRevision().GetValue())
	default:
		t.Fatal("restored context did not send a Discover request")
	}
}

func TestAgentDiscoveryRestoredCatalogRejectedWhenUnauthorized(t *testing.T) {
	var phase atomic.Int32
	address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		switch phase.Load() {
		case 0:
			return newAgentCatalogResponse("Production", "r1",
				newAgentCatalogService("Production", "first", nil)), nil
		case 1:
			return &apiservice.DiscoverResponse{
				Code:    wrapperspb.UInt32(uint32(apimodel.Code_AuthTokenForbidden)),
				Info:    wrapperspb.String("token forbidden"),
				Type:    apiservice.DiscoverResponse_SERVICES,
				Service: req.GetService(),
			}, nil
		default:
			return nil, status.Error(codes.Unavailable, "network interrupted")
		}
	}})
	persistDir := filepath.Join(t.TempDir(), "cache")
	first := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	_, err := NewAgentDiscoveryAPIByContext(first).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	_, _ = waitForAgentCatalogBackup(t, persistDir, nil)
	first.Destroy()

	// A rejected credential clears the catalog and its persisted backup.
	phase.Store(1)
	second := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	_, err = NewAgentDiscoveryAPIByContext(second).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.Equal(t, model.ErrCodeUnauthorized, model.GetErrorCodeFromError(err))
	_, err = NewAgentDiscoveryAPIByContext(second).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.Equal(t, model.ErrCodeUnauthorized, model.GetErrorCodeFromError(err))
	require.Eventually(t, func() bool {
		return len(agentCatalogBackupFiles(persistDir)) == 0
	}, 3*time.Second, 20*time.Millisecond, "rejected Agent catalog backup was not removed")
	second.Destroy()

	// A later restart that cannot reach the server must fail instead of serving the rejected catalog.
	phase.Store(2)
	third := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 3*time.Second)
	_, err = NewAgentDiscoveryAPIByContext(third).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.Equal(t, model.ErrCodeNetworkError, model.GetErrorCodeFromError(err))
}

func TestAgentDiscoveryRestoredCatalogRejectedOnProtocolErrors(t *testing.T) {
	for _, test := range []struct {
		name     string
		response func() *apiservice.DiscoverResponse
		code     model.ErrCode
	}{
		{
			name: "non agent entry",
			response: func() *apiservice.DiscoverResponse {
				return newAgentCatalogResponse("Production", "r2", &apiservice.Service{
					Namespace: wrapperspb.String("Production"),
					Name:      wrapperspb.String("plain-service"),
				})
			},
			code: model.ErrCodeAgentDiscoveryUnsupported,
		},
		{
			name: "conflicting metadata",
			response: func() *apiservice.DiscoverResponse {
				return newAgentCatalogResponse("Production", "r2",
					newAgentCatalogService("Production", "first", map[string]string{"version": "one"}),
					newAgentCatalogService("Production", "first", map[string]string{"version": "two"}))
			},
			code: model.ErrCodeInvalidResponse,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var restored atomic.Bool
			address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
				_ context.Context, _ *apiservice.DiscoverRequest,
			) (*apiservice.DiscoverResponse, error) {
				if !restored.Load() {
					return newAgentCatalogResponse("Production", "r1",
						newAgentCatalogService("Production", "first", nil)), nil
				}
				return test.response(), nil
			}})
			persistDir := filepath.Join(t.TempDir(), "cache")
			first := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
			_, err := NewAgentDiscoveryAPIByContext(first).DiscoverAgentServices(
				context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
			require.NoError(t, err)
			_, _ = waitForAgentCatalogBackup(t, persistDir, nil)
			first.Destroy()

			// Protocol and data errors reach the caller instead of the unconfirmed snapshot.
			restored.Store(true)
			second := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
			_, err = NewAgentDiscoveryAPIByContext(second).DiscoverAgentServices(
				context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
			require.Equal(t, test.code, model.GetErrorCodeFromError(err))
			_, err = NewAgentDiscoveryAPIByContext(second).DiscoverAgentServices(
				context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
			require.Equal(t, test.code, model.GetErrorCodeFromError(err))
		})
	}
}

func TestAgentDiscoveryConfirmedCatalogToleratesInvalidRefresh(t *testing.T) {
	frames := make(chan *apiservice.DiscoverRequest, 16)
	var invalid atomic.Bool
	address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		frames <- req
		if invalid.Load() {
			return newAgentCatalogResponse("Production", "r2", &apiservice.Service{
				Namespace: wrapperspb.String("Production"),
				Name:      wrapperspb.String("plain-service"),
			}), nil
		}
		return newAgentCatalogResponse("Production", "r1",
			newAgentCatalogService("Production", "first", nil)), nil
	}})
	sdkContext := newAgentDiscoveryTestContext(t, address, "connector-token", filepath.Join(t.TempDir(), "cache"), true, 5*time.Second)

	discovery := NewAgentDiscoveryAPIByContext(sdkContext)
	req := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	response, err := discovery.DiscoverAgentServices(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	for len(frames) > 0 {
		<-frames
	}

	// Once the server starts sending invalid frames the confirmed snapshot stays readable.
	invalid.Store(true)
	for i := 0; i < 2; i++ {
		select {
		case <-frames:
		case <-time.After(6 * time.Second):
			t.Fatal("no refresh request arrived")
		}
	}
	response, err = discovery.DiscoverAgentServices(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	require.Len(t, response.Services, 1)
	require.Equal(t, "first", response.Services[0].Name)
}

func TestAgentDiscoveryRestoredCatalogFallsBackOnTimeout(t *testing.T) {
	var restored atomic.Bool
	address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
		ctx context.Context, _ *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		if !restored.Load() {
			return newAgentCatalogResponse("Production", "r1",
				newAgentCatalogService("Production", "first", nil)), nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	persistDir := filepath.Join(t.TempDir(), "cache")
	first := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	_, err := NewAgentDiscoveryAPIByContext(first).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	_, _ = waitForAgentCatalogBackup(t, persistDir, nil)
	first.Destroy()

	restored.Store(true)
	second := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 500*time.Millisecond)
	response, err := NewAgentDiscoveryAPIByContext(second).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	require.Len(t, response.Services, 1)
	require.Equal(t, "first", response.Services[0].Name)
}

func TestAgentDiscoveryPersistDisabledSkipsBackupAndRestore(t *testing.T) {
	var restored atomic.Bool
	address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		if restored.Load() {
			return nil, status.Error(codes.Unavailable, "network interrupted")
		}
		return newAgentCatalogResponse("Production", "r1",
			newAgentCatalogService("Production", "first", nil)), nil
	}})
	persistDir := filepath.Join(t.TempDir(), "cache")

	disabled := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, false, 5*time.Second)
	response, err := NewAgentDiscoveryAPIByContext(disabled).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	time.Sleep(300 * time.Millisecond)
	require.Empty(t, agentCatalogBackupFiles(persistDir))
	disabled.Destroy()

	enabled := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	_, err = NewAgentDiscoveryAPIByContext(enabled).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	_, _ = waitForAgentCatalogBackup(t, persistDir, nil)
	enabled.Destroy()

	restored.Store(true)
	disabledAgain := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, false, 3*time.Second)
	_, err = NewAgentDiscoveryAPIByContext(disabledAgain).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.Equal(t, model.ErrCodeNetworkError, model.GetErrorCodeFromError(err))
}

func TestAgentDiscoveryRestoreDropsStaleOtherScopeBackups(t *testing.T) {
	address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, _ *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		return newAgentCatalogResponse("Production", "r1",
			newAgentCatalogService("Production", "first", nil)), nil
	}})
	persistDir := filepath.Join(t.TempDir(), "cache")
	first := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	_, err := NewAgentDiscoveryAPIByContext(first).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	backupPath, _ := waitForAgentCatalogBackup(t, persistDir, nil)
	payload, err := os.ReadFile(backupPath)
	require.NoError(t, err)
	first.Destroy()

	fresh := filepath.Join(persistDir, "svc#Production#connector-sha256-other#agent_services.json")
	stale := filepath.Join(persistDir, "svc#Production#connector-sha256-stale#agent_services.json")
	require.NoError(t, os.WriteFile(fresh, payload, 0o600))
	require.NoError(t, os.WriteFile(stale, payload, 0o600))
	old := time.Now().Add(-30 * 24 * time.Hour)
	require.NoError(t, os.Chtimes(stale, old, old))

	restarted := newAgentDiscoveryTestContext(t, address, "connector-token", persistDir, true, 5*time.Second)
	response, err := NewAgentDiscoveryAPIByContext(restarted).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	require.FileExists(t, fresh)
	require.NoFileExists(t, stale)
	require.FileExists(t, backupPath)
}

func TestAgentDiscoveryCatalogExpiresLikeOtherCaches(t *testing.T) {
	frames := make(chan *apiservice.DiscoverRequest, 32)
	address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		frames <- req
		return newAgentCatalogResponse("Production", "r1",
			newAgentCatalogService("Production", "first", nil)), nil
	}})
	persistDir := filepath.Join(t.TempDir(), "cache")
	cfg := config.NewDefaultConfiguration([]string{address})
	cfg.GetGlobal().GetServerConnector().SetToken("connector-token")
	cfg.GetGlobal().GetAPI().SetTimeout(5 * time.Second)
	cfg.GetGlobal().GetStatReporter().SetEnable(false)
	cfg.GetConsumer().GetLocalCache().SetPersistEnable(true)
	cfg.GetConsumer().GetLocalCache().SetPersistDir(persistDir)
	cfg.GetConsumer().GetLocalCache().SetServiceExpireTime(config.DefaultMinServiceExpireTime)
	sdkContext, err := sdkapi.InitContextByConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(sdkContext.Destroy)

	discovery := NewAgentDiscoveryAPIByContext(sdkContext)
	req := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	response, err := discovery.DiscoverAgentServices(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	waitForAgentCatalogBackup(t, persistDir, nil)

	// Without reads the catalog expires after serviceExpireTime: the memory entry,
	// its background task and the persisted backup are removed like other caches.
	require.Eventually(t, func() bool {
		return len(agentCatalogBackupFiles(persistDir)) == 0
	}, 15*time.Second, 100*time.Millisecond, "expired Agent catalog backup was not removed")
	// A refresh frame already in flight must not recreate the removed backup.
	time.Sleep(2500 * time.Millisecond)
	require.Empty(t, agentCatalogBackupFiles(persistDir), "late refresh frame recreated the expired Agent catalog backup")

	// A later query reloads the catalog from scratch with an empty revision.
	for len(frames) > 0 {
		<-frames
	}
	response, err = discovery.DiscoverAgentServices(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	require.Len(t, response.Services, 1)
	require.Equal(t, "first", response.Services[0].Name)
	timeout := time.After(3 * time.Second)
reload:
	for {
		select {
		case frame := <-frames:
			if frame.GetService().GetRevision().GetValue() == "" {
				// The reloaded catalog starts from an empty revision.
				break reload
			}
		case <-timeout:
			t.Fatal("expired catalog was not reloaded from the server")
		}
	}
	_, _ = waitForAgentCatalogBackup(t, persistDir, nil)
}

func TestAgentDiscoveryCatalogExpiresWithoutPersistence(t *testing.T) {
	frames := make(chan *apiservice.DiscoverRequest, 32)
	address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		frames <- req
		return newAgentCatalogResponse("Production", "r1",
			newAgentCatalogService("Production", "first", nil)), nil
	}})
	persistDir := filepath.Join(t.TempDir(), "cache")
	cfg := config.NewDefaultConfiguration([]string{address})
	cfg.GetGlobal().GetServerConnector().SetToken("connector-token")
	cfg.GetGlobal().GetAPI().SetTimeout(5 * time.Second)
	cfg.GetGlobal().GetStatReporter().SetEnable(false)
	cfg.GetConsumer().GetLocalCache().SetPersistEnable(false)
	cfg.GetConsumer().GetLocalCache().SetPersistDir(persistDir)
	cfg.GetConsumer().GetLocalCache().SetServiceExpireTime(config.DefaultMinServiceExpireTime)
	sdkContext, err := sdkapi.InitContextByConfig(cfg)
	require.NoError(t, err)
	t.Cleanup(sdkContext.Destroy)

	discovery := NewAgentDiscoveryAPIByContext(sdkContext)
	req := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	response, err := discovery.DiscoverAgentServices(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	require.Empty(t, agentCatalogBackupFiles(persistDir))

	// Without persistence the memory entry and its refresh task still expire.
	time.Sleep(9 * time.Second)
	for len(frames) > 0 {
		<-frames
	}
	time.Sleep(3 * time.Second)
	require.Empty(t, frames, "expired catalog must stop refreshing without persistence")

	// A later query reloads the catalog from scratch with an empty revision.
	response, err = discovery.DiscoverAgentServices(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	select {
	case frame := <-frames:
		require.Empty(t, frame.GetService().GetRevision().GetValue())
	case <-time.After(6 * time.Second):
		t.Fatal("expired catalog was not reloaded from the server")
	}
}

func TestAgentDiscoverySurvivesHeaderlessOrdinaryError(t *testing.T) {
	ordinaryArrived := make(chan struct{}, 1)
	address := startAgentDiscoveryServer(t, &agentDiscoveryGRPCServer{handler: func(
		_ context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error) {
		if req.GetService().GetServiceType() != apiservice.ServiceType_SERVICE_TYPE_AI_AGENT {
			select {
			case ordinaryArrived <- struct{}{}:
			default:
			}
			// Polaris may answer an ordinary Discover without a service header.
			return &apiservice.DiscoverResponse{
				Code: wrapperspb.UInt32(uint32(apimodel.Code_AuthTokenForbidden)),
				Info: wrapperspb.String("token forbidden"),
			}, nil
		}
		return newAgentCatalogResponse("Production", "r1",
			newAgentCatalogService("Production", "first", nil)), nil
	}})
	sdkContext := newAgentDiscoveryTestContext(t, address, "connector-token", filepath.Join(t.TempDir(), "cache"), true, 5*time.Second)

	ordinaryDone := make(chan error, 1)
	go func() {
		consumer := NewConsumerAPIByContext(sdkContext)
		_, err := consumer.GetServices(&GetServicesRequest{
			GetServicesRequest: model.GetServicesRequest{Namespace: "Production"},
		})
		ordinaryDone <- err
	}()
	select {
	case <-ordinaryArrived:
	case <-time.After(4 * time.Second):
		t.Fatal("ordinary GetServices request never reached the server")
	}

	// The header-less ordinary error must not end the shared stream before the Agent
	// catalog receives its own reply.
	response, err := NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	require.NoError(t, err)
	require.Equal(t, "r1", response.CatalogRevision)
	require.Len(t, response.Services, 1)
	require.Equal(t, "first", response.Services[0].Name)
	select {
	case <-ordinaryDone:
	case <-time.After(4 * time.Second):
		t.Fatal("ordinary GetServices call did not return")
	}
}
