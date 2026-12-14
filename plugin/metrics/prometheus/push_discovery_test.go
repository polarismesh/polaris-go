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

package prometheus

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin"
	"github.com/polarismesh/polaris-go/pkg/sdk"
)

type discoveredGatewayInstance struct {
	model.Instance
	host string
	port uint32
}

func (i discoveredGatewayInstance) GetHost() string { return i.host }
func (i discoveredGatewayInstance) GetPort() uint32 { return i.port }

type testGatewayDiscovery struct {
	sdk.Engine
	lookup func(*model.GetOneInstanceRequest) (model.Instance, error)
}

func (e testGatewayDiscovery) SyncGetOneInstance(req *model.GetOneInstanceRequest) (*model.OneInstanceResponse, error) {
	inst, err := e.lookup(req)
	if err != nil {
		return nil, err
	}
	return &model.OneInstanceResponse{InstancesResponse: model.InstancesResponse{Instances: []model.Instance{inst}}}, nil
}

func gatewayInstance(t *testing.T, s *httptest.Server) model.Instance {
	t.Helper()
	host, raw, err := net.SplitHostPort(s.Listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.ParseUint(raw, 10, 32)
	require.NoError(t, err)
	return discoveredGatewayInstance{host: host, port: uint32(port)}
}

func discoveryAction(t *testing.T, lookup func(*model.GetOneInstanceRequest) (model.Instance, error)) *PushAction {
	t.Helper()
	reporter := newV2Reporter(t, _metricsPush)
	reporter.cfg.Interval = 15 * time.Second
	reporter.cfg.PushByInstanceType = true
	valueCtx := sdk.NewValueContext()
	valueCtx.SetValue(sdk.ContextKeyEngine, testGatewayDiscovery{lookup: lookup})
	return &PushAction{
		initCtx:  &plugin.InitContext{ValueCtx: valueCtx, SDKContextID: testSDKContextID},
		reporter: reporter, cfg: reporter.cfg, v2: newV2PushManager(reporter, testSDKContextID),
	}
}

func TestV2ShutdownDiscoversGatewayBeforeFirstTick(t *testing.T) {
	receiver := &v2PushReceiver{}
	server := httptest.NewServer(receiver)
	defer server.Close()
	instance := gatewayInstance(t, server)
	action := discoveryAction(t, func(*model.GetOneInstanceRequest) (model.Instance, error) { return instance, nil })
	action.Run(context.Background())
	require.NoError(t, action.reporter.ReportStat(model.ServiceStat, newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond)))
	action.Close()
	requests := receiver.snapshot()
	require.Len(t, requests, 1)
	assert.Equal(t, testMCPPushPath, requests[0].path)
	assert.Equal(t, 0, action.v2.queueDepth(model.InstanceTypeMCP))
}

func TestV2GatewayDiscoveryRespectsShutdownDeadline(t *testing.T) {
	lookup := make(chan time.Duration, 1)
	release := make(chan struct{})
	defer close(release)
	action := discoveryAction(t, func(req *model.GetOneInstanceRequest) (model.Instance, error) {
		lookup <- *req.GetTimeoutPtr()
		<-release
		return nil, errors.New("server unavailable")
	})
	action.Run(context.Background())
	require.NoError(t, action.reporter.ReportStat(model.ServiceStat, newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond)))
	const budget = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	start := time.Now()
	action.close(ctx)
	assert.Less(t, time.Since(start), budget+500*time.Millisecond)
	require.Len(t, lookup, 1)
	assert.LessOrEqual(t, <-lookup, budget)
}

func TestV2RediscoversGatewayAndRetriesOriginalBatch(t *testing.T) {
	first := &v2PushReceiver{status: map[string][]int{testMCPPushPath: {http.StatusServiceUnavailable}}}
	second := &v2PushReceiver{}
	unavailable, healthy := httptest.NewServer(first), httptest.NewServer(second)
	defer unavailable.Close()
	defer healthy.Close()
	instances := []model.Instance{gatewayInstance(t, unavailable), gatewayInstance(t, healthy)}
	lookups := 0 // The discovery cache permits one lookup at a time.
	action := discoveryAction(t, func(*model.GetOneInstanceRequest) (model.Instance, error) {
		instance := instances[lookups]
		if lookups < len(instances)-1 {
			lookups++
		}
		return instance, nil
	})
	action.cfg.Interval = 20 * time.Millisecond
	action.Run(context.Background())
	defer action.Close()
	require.NoError(t, action.reporter.ReportStat(model.ServiceStat, newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond)))
	require.Eventually(t, func() bool { return len(second.snapshot()) == 1 }, 4*time.Second, 20*time.Millisecond)
	failed := first.snapshot()
	require.Len(t, failed, 1)
	assert.Equal(t, failed[0], second.snapshot()[0])
}

func TestLegacySplitCloseDeletesOnlyWrittenSDKGroup(t *testing.T) {
	var mu sync.Mutex
	put := make(map[string]bool)
	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			put[canonicalLegacyTestPath(r.URL.Path)] = true
		case http.MethodDelete:
			deleted = append(deleted, canonicalLegacyTestPath(r.URL.Path))
			delete(put, canonicalLegacyTestPath(r.URL.Path))
		}
		w.Header().Set(v2HeaderAcceptedBatchID, r.Header.Get(v2HeaderBatchID))
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	legacy := func(id string) *PushAction {
		reporter := newServiceCallReporter(t)
		action := &PushAction{
			initCtx: &plugin.InitContext{SDKContextID: id}, reporter: reporter,
			cfg: &Config{Type: _metricsPush, ReportVersion: 1, PushByInstanceType: true},
		}
		action.buildPushers(server.URL)
		return action
	}
	active, idle := legacy(testSDKContextID), legacy("idle-sdk")
	report(active.reporter, newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond))
	require.NoError(t, active.push(context.Background()))
	v2 := newV2Reporter(t, _metricsPush)
	manager := newV2PushManager(v2, "another-sdk")
	manager.setAddress(server.URL)
	require.NoError(t, v2.ReportStat(model.ServiceStat, newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond)))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	manager.flush(ctx)
	idle.Close()
	mu.Lock()
	assert.True(t, put[testLegacyMCPPushPath])
	assert.Empty(t, deleted)
	mu.Unlock()
	active.Close()
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{testLegacyMCPPushPath}, deleted)
	assert.Equal(t, map[string]bool{testMCPPushPath: true}, put)
}

func TestV2PushRetriesUntilMatchingDurableReceipt(t *testing.T) {
	for _, status := range []int{http.StatusAccepted, http.StatusNotFound} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			reporter := newV2Reporter(t, _metricsPush)
			manager := newV2PushManager(reporter, testSDKContextID)
			manager.setAddress(testPushGateway)
			require.NoError(t, reporter.ReportStat(model.ServiceStat, newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond)))
			var requests []v2PushRequest
			manager.client.Transport = pushRoundTripper(func(req *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				requests = append(requests, v2PushRequest{path: req.URL.Path, headers: req.Header.Clone(), body: body})
				if len(requests) == 1 {
					return &http.Response{StatusCode: status, Header: make(http.Header), Body: http.NoBody}, nil
				}
				return acceptedPushResponse(req), nil
			})
			manager.seal()
			next := manager.sendDue(context.Background(), model.InstanceTypeMCP, time.Now())
			require.False(t, next.IsZero())
			require.Equal(t, 1, manager.queueDepth(model.InstanceTypeMCP))
			assert.True(t, manager.sendDue(context.Background(), model.InstanceTypeMCP, next).IsZero())
			require.Len(t, requests, 2)
			assert.Equal(t, requests[0], requests[1])
		})
	}
}
