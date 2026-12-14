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

package grpc

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/network"
	plugincommon "github.com/polarismesh/polaris-go/pkg/plugin/common"
)

type agentDiscoveryTestConnectionManager struct {
	network.ConnectionManager
	ready      bool
	getCalls   int32
	getDelay   time.Duration
	connection *network.Connection
	getErr     error
}

type agentDiscoveryTrackingConnectionManager struct {
	network.ConnectionManager
	failCalls    int32
	successCalls int32
	downCalls    int32
}

func (m *agentDiscoveryTrackingConnectionManager) ReportConnectionDown(network.ConnID) {
	atomic.AddInt32(&m.downCalls, 1)
}

func (m *agentDiscoveryTrackingConnectionManager) ReportSuccess(
	network.ConnID, int32, time.Duration,
) {
	atomic.AddInt32(&m.successCalls, 1)
}

func (m *agentDiscoveryTrackingConnectionManager) ReportFail(
	network.ConnID, int32, time.Duration,
) {
	atomic.AddInt32(&m.failCalls, 1)
}

func (m *agentDiscoveryTestConnectionManager) IsReady() bool {
	return m.ready
}

func (m *agentDiscoveryTestConnectionManager) GetConnection(
	string, config.ClusterType,
) (*network.Connection, error) {
	atomic.AddInt32(&m.getCalls, 1)
	if m.getDelay > 0 {
		time.Sleep(m.getDelay)
	}
	return m.connection, m.getErr
}

type agentDiscoveryTestStream struct {
	sendErr   error
	response  *apiservice.DiscoverResponse
	recvErr   error
	sendCalls int
	recvCalls int
}

func (s *agentDiscoveryTestStream) Send(*apiservice.DiscoverRequest) error {
	s.sendCalls++
	return s.sendErr
}

func (s *agentDiscoveryTestStream) Recv() (*apiservice.DiscoverResponse, error) {
	s.recvCalls++
	return s.response, s.recvErr
}

func TestAgentDiscoveryHeadersUsePerCallToken(t *testing.T) {
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.MD{
		"Request-Id": []string{"caller-request-id"},
		"X-Caller":   []string{"caller"},
	})
	ctx = model.WithAgentDiscoveryToken(ctx, "call-token")

	headers, err := agentDiscoveryHeaders(ctx, "configured-token")
	require.NoError(t, err)
	assert.Equal(t, []string{"call-token"}, headers.Get(agentDiscoveryTokenHeader))
	assert.Equal(t, []string{"caller"}, headers.Get("x-caller"))
	assert.Empty(t, headers.Get(agentDiscoveryRequestIDHeader))

	configured, err := agentDiscoveryHeaders(context.Background(), "configured-token")
	require.NoError(t, err)
	assert.Equal(t, []string{"configured-token"}, configured.Get(agentDiscoveryTokenHeader))
}

func TestAgentDiscoveryHeadersRejectInvalidTokens(t *testing.T) {
	tests := []metadata.MD{
		{agentDiscoveryTokenHeader: []string{"one"}},
		{agentDiscoveryTokenHeader: []string{"", "second"}},
		{agentDiscoveryTokenHeader: []string{" "}},
		{agentDiscoveryTokenHeader: []string{}},
		{"X-Polaris-Token": []string{"first"}, agentDiscoveryTokenHeader: []string{"second"}},
	}
	for _, outgoing := range tests {
		ctx := metadata.NewOutgoingContext(context.Background(), outgoing)
		for _, caller := range []context.Context{ctx, model.WithAgentDiscoveryToken(ctx, "explicit")} {
			_, err := agentDiscoveryHeaders(caller, "configured-token")
			require.Error(t, err)
			assert.Equal(t, model.ErrCodeAPIInvalidArgument, model.GetErrorCodeFromError(err))
		}
	}
	_, err := agentDiscoveryHeaders(context.Background(), " ")
	require.Error(t, err)
	assert.Equal(t, model.ErrCodeAPIInvalidArgument, model.GetErrorCodeFromError(err))
}

func TestAgentDiscoveryValidatesHeadersBeforeBorrowingConnection(t *testing.T) {
	manager := &agentDiscoveryTestConnectionManager{ready: true}
	connector := &Connector{
		RunContext:  plugincommon.NewRunContext(),
		connManager: manager,
	}
	for _, token := range []string{"", " ", "fixture\nmetadata", "令牌", "a\x7f"} {
		ctx := model.WithAgentDiscoveryToken(context.Background(), token)
		_, err := connector.DiscoverAgent(ctx, &apiservice.DiscoverRequest{})
		require.Error(t, err)
		assert.Equal(t, model.ErrCodeAPIInvalidArgument, model.GetErrorCodeFromError(err))
		assert.NotContains(t, err.Error(), "fixture")
	}
	assert.Equal(t, int32(0), atomic.LoadInt32(&manager.getCalls))
}

func TestExchangeAgentDiscoveryReadsStatusAfterSendEOF(t *testing.T) {
	stream := &agentDiscoveryTestStream{
		sendErr: io.EOF,
		recvErr: status.Error(codes.PermissionDenied, "denied"),
	}

	resp, stage, err := exchangeAgentDiscovery(stream, &apiservice.DiscoverRequest{})
	require.Error(t, err)
	assert.Nil(t, resp)
	assert.Equal(t, "recv", stage)
	assert.Equal(t, 1, stream.sendCalls)
	assert.Equal(t, 1, stream.recvCalls)
	assert.Equal(t, model.ErrCodeUnauthorized,
		model.GetErrorCodeFromError(agentDiscoveryStreamSDKError(err)))
}

func TestExchangeAgentDiscoveryDoesNotReceiveAfterSendFailure(t *testing.T) {
	stream := &agentDiscoveryTestStream{sendErr: errors.New("send failed")}

	resp, stage, err := exchangeAgentDiscovery(stream, &apiservice.DiscoverRequest{})
	require.Error(t, err)
	assert.Nil(t, resp)
	assert.Equal(t, "send", stage)
	assert.Equal(t, 1, stream.sendCalls)
	assert.Equal(t, 0, stream.recvCalls)
}

func TestWaitAgentDiscoveryConnectionReleasesLateConnection(t *testing.T) {
	slot := make(chan struct{}, 1)
	releaseCalls := make(chan struct{}, 1)
	getStarted := make(chan struct{})
	conn := &network.Connection{}
	getConnection := func() (*network.Connection, error) {
		close(getStarted)
		time.Sleep(100 * time.Millisecond)
		return conn, nil
	}
	releaseConnection := func(*network.Connection) {
		releaseCalls <- struct{}{}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	result, err := waitAgentDiscoveryConnection(
		ctx, nil, slot, getConnection, releaseConnection)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Nil(t, result)
	select {
	case <-getStarted:
	case <-time.After(time.Second):
		t.Fatal("connection getter was not started")
	}
	select {
	case <-releaseCalls:
	case <-time.After(time.Second):
		t.Fatal("late connection was not released")
	}

	secondConn := &network.Connection{}
	result, err = waitAgentDiscoveryConnection(
		context.Background(), nil, slot,
		func() (*network.Connection, error) { return secondConn, nil },
		releaseConnection,
	)
	require.NoError(t, err)
	assert.Same(t, secondConn, result)
}

func TestWaitAgentDiscoveryConnectionStopsOnDestroy(t *testing.T) {
	slot := make(chan struct{}, 1)
	done := make(chan struct{})
	close(done)
	getCalls := int32(0)

	conn, err := waitAgentDiscoveryConnection(
		context.Background(), done, slot,
		func() (*network.Connection, error) {
			atomic.AddInt32(&getCalls, 1)
			return &network.Connection{}, nil
		},
		func(*network.Connection) {},
	)
	require.Error(t, err)
	assert.Nil(t, conn)
	assert.Equal(t, model.ErrCodeInvalidStateError, model.GetErrorCodeFromError(err))
	assert.Equal(t, int32(0), atomic.LoadInt32(&getCalls))
}

func TestWaitAgentDiscoveryConnectionReleasesConnectionReturnedWithError(t *testing.T) {
	slot := make(chan struct{}, 1)
	releaseCalls := int32(0)
	conn := &network.Connection{}

	result, err := waitAgentDiscoveryConnection(
		context.Background(), nil, slot,
		func() (*network.Connection, error) { return conn, errors.New("dial failed") },
		func(*network.Connection) { atomic.AddInt32(&releaseCalls, 1) },
	)
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Equal(t, model.ErrCodeNetworkError, model.GetErrorCodeFromError(err))
	assert.Equal(t, int32(1), atomic.LoadInt32(&releaseCalls))
}

func TestAgentDiscoveryDoesNotRemoveSharedConnectionForRequestErrors(t *testing.T) {
	manager := &agentDiscoveryTrackingConnectionManager{}
	connector := &Connector{connManager: manager}
	conn := &network.Connection{}

	permissionErr := status.Error(codes.PermissionDenied, "denied")
	connector.reportAgentDiscoveryStreamResult(
		conn, permissionErr, agentDiscoveryStreamSDKError(permissionErr), time.Now())
	assert.Equal(t, int32(1), atomic.LoadInt32(&manager.successCalls))
	assert.Equal(t, int32(0), atomic.LoadInt32(&manager.failCalls))
	assert.Equal(t, int32(0), atomic.LoadInt32(&manager.downCalls))

	unavailableErr := status.Error(codes.Unavailable, "unavailable")
	connector.reportAgentDiscoveryStreamResult(
		conn, unavailableErr, agentDiscoveryStreamSDKError(unavailableErr), time.Now())
	assert.Equal(t, int32(1), atomic.LoadInt32(&manager.failCalls))
	assert.Equal(t, int32(0), atomic.LoadInt32(&manager.downCalls))

	connector.reportAgentDiscoveryStreamResult(
		conn, io.EOF, agentDiscoveryStreamSDKError(io.EOF), time.Now())
	assert.Equal(t, int32(2), atomic.LoadInt32(&manager.successCalls))
	assert.Equal(t, int32(1), atomic.LoadInt32(&manager.failCalls))
	assert.Equal(t, int32(0), atomic.LoadInt32(&manager.downCalls))

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	err := connector.handleAgentDiscoveryStreamError(
		conn, canceledCtx, "recv", "request-id", status.Error(codes.Canceled, "canceled"), time.Now())
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(2), atomic.LoadInt32(&manager.successCalls))
	assert.Equal(t, int32(1), atomic.LoadInt32(&manager.failCalls))
	assert.Equal(t, int32(0), atomic.LoadInt32(&manager.downCalls))
}

func TestAgentDiscoveryCapsReceiveMessageSize(t *testing.T) {
	connector := &Connector{}
	assert.Equal(t, agentDiscoveryMaxRecvMsgSize, connector.agentDiscoveryMaxRecvMsgSize())

	connector.cfg = &networkConfig{MaxCallRecvMsgSize: agentDiscoveryMaxRecvMsgSize + 1}
	assert.Equal(t, agentDiscoveryMaxRecvMsgSize, connector.agentDiscoveryMaxRecvMsgSize())

	connector.cfg = &networkConfig{MaxCallRecvMsgSize: 1024}
	assert.Equal(t, 1024, connector.agentDiscoveryMaxRecvMsgSize())
}

func TestAgentDiscoveryReadyHonorsCancellationAndDestroy(t *testing.T) {
	t.Run("cancellation", func(t *testing.T) {
		connector := &Connector{
			RunContext:  plugincommon.NewRunContext(),
			connManager: &agentDiscoveryTestConnectionManager{},
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		err := connector.waitAgentDiscoveryReady(ctx)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("destroy", func(t *testing.T) {
		connector := &Connector{
			RunContext:  plugincommon.NewRunContext(),
			connManager: &agentDiscoveryTestConnectionManager{},
		}
		result := make(chan error, 1)
		go func() {
			result <- connector.waitAgentDiscoveryReady(context.Background())
		}()
		require.NoError(t, connector.RunContext.Destroy())
		select {
		case err := <-result:
			require.Error(t, err)
			assert.Equal(t, model.ErrCodeInvalidStateError, model.GetErrorCodeFromError(err))
		case <-time.After(time.Second):
			t.Fatal("ready wait did not stop after SDK destroy")
		}
	})
}
