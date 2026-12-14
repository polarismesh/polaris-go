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
	"time"

	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/polarismesh/polaris-go/internal/agentdiscovery"
	"github.com/polarismesh/polaris-go/pkg/clock"
	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/log"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/network"
	connector "github.com/polarismesh/polaris-go/plugin/serverconnector/common"
)

const (
	agentDiscoveryTokenHeader     = "x-polaris-token"
	agentDiscoveryRequestIDHeader = "request-id"
	// Agent 目录是单次快照查询，使用通用 gRPC 默认上限作为本调用的硬上限，
	// 避免全局调大接收窗口后由目录响应放大单次内存占用。
	agentDiscoveryMaxRecvMsgSize = DefaultMaxCallRecvMsgSize
)

type agentDiscoveryTimeoutError struct {
	model.SDKError
	cause error
}

func (e agentDiscoveryTimeoutError) Unwrap() error { return e.cause }

type agentDiscoveryStream interface {
	Send(*apiservice.DiscoverRequest) error
	Recv() (*apiservice.DiscoverResponse, error)
}

type agentDiscoveryConnectionResult struct {
	conn *network.Connection
	err  error
}

type agentDiscoveryConnectionGetter func() (*network.Connection, error)

type agentDiscoveryConnectionReleaser func(*network.Connection)

// DiscoverAgent 使用调用方 Context 发起一次独立的 Agent 服务目录查询。
func (g *Connector) DiscoverAgent(
	ctx context.Context, req *apiservice.DiscoverRequest,
) (*apiservice.DiscoverResponse, error) {
	if ctx == nil {
		return nil, model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil,
			"Agent discovery context can not be nil")
	}
	if req == nil {
		return nil, model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil,
			"Agent discovery request can not be nil")
	}

	start := clock.GetClock().Now()
	reqID := agentdiscovery.RequestID(ctx)
	if err := agentDiscoveryContextError(ctx, g.agentDiscoveryDone()); err != nil {
		g.logAgentDiscoveryError("ready", reqID, err, start)
		return nil, err
	}
	headers, err := agentDiscoveryHeaders(ctx, g.token)
	if err != nil {
		g.logAgentDiscoveryError("headers", reqID, err, start)
		return nil, err
	}
	headers.Set(agentDiscoveryRequestIDHeader, reqID)
	if err = g.waitAgentDiscoveryReady(ctx); err != nil {
		g.logAgentDiscoveryError("ready", reqID, err, start)
		return nil, err
	}

	conn, err := g.getAgentDiscoveryConnection(ctx)
	if err != nil {
		g.logAgentDiscoveryError("connection", reqID, err, start)
		return nil, err
	}
	defer conn.Release(connector.OpKeyAgentDiscovery)

	if err = agentDiscoveryContextError(ctx, g.agentDiscoveryDone()); err != nil {
		g.logAgentDiscoveryError("connection", reqID, err, start)
		return nil, err
	}

	streamCtx, streamCancel := context.WithCancel(ctx)
	stopWatching := watchAgentDiscoveryDone(g.agentDiscoveryDone(), streamCancel)
	defer stopWatching()
	defer streamCancel()
	streamCtx = metadata.NewOutgoingContext(streamCtx, headers)

	client := apiservice.NewPolarisGRPCClient(network.ToGRPCConn(conn.Conn))
	stream, err := client.Discover(streamCtx,
		grpc.MaxCallRecvMsgSize(g.agentDiscoveryMaxRecvMsgSize()))
	if err != nil {
		return nil, g.handleAgentDiscoveryStreamError(
			conn, ctx, "open", reqID, err, start)
	}

	resp, stage, err := exchangeAgentDiscovery(stream, req)
	if err != nil {
		return nil, g.handleAgentDiscoveryStreamError(conn, ctx, stage, reqID, err, start)
	}
	if err = agentDiscoveryContextError(ctx, g.agentDiscoveryDone()); err != nil {
		g.logAgentDiscoveryError(stage, reqID, err, start)
		return nil, err
	}
	if resp == nil {
		err = model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery returned an empty response")
		g.connManager.ReportSuccess(conn.ConnID, int32(model.ErrCodeInvalidResponse),
			clock.GetClock().Now().Sub(start))
		g.logAgentDiscoveryError(stage, reqID, err, start)
		return nil, err
	}

	g.connManager.ReportSuccess(conn.ConnID, int32(model.ErrCodeSuccess),
		clock.GetClock().Now().Sub(start))
	return resp, nil
}

func agentDiscoveryHeaders(ctx context.Context, configuredToken string) (metadata.MD, error) {
	headers, ok := metadata.FromOutgoingContext(ctx)
	if !ok {
		headers = metadata.MD{}
	}
	// grpc-go normalizes raw MD before returning it and can discard
	// differently cased duplicates. Accept credentials only via the typed entry.
	if _, found := headers[agentDiscoveryTokenHeader]; found {
		return nil, model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil,
			"set Agent discovery credentials with model.WithAgentDiscoveryToken")
	}
	headers.Delete(agentDiscoveryRequestIDHeader)

	token, perCall := model.AgentDiscoveryTokenFromContext(ctx)
	if !perCall {
		token = configuredToken
	}
	if perCall && token == "" {
		return nil, model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil,
			"Agent discovery caller token must not be empty")
	}
	if token != "" {
		for i := 0; i < len(token); i++ {
			if token[i] <= ' ' || token[i] >= 0x7f {
				return nil, model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil,
					"Agent discovery token must contain only visible ASCII characters")
			}
		}
		headers.Set(agentDiscoveryTokenHeader, token)
	}
	return headers, nil
}

func (g *Connector) waitAgentDiscoveryReady(ctx context.Context) error {
	if err := agentDiscoveryContextError(ctx, g.agentDiscoveryDone()); err != nil {
		return err
	}
	if g.connManager.IsReady() {
		return nil
	}
	ticker := time.NewTicker(clock.TimeStep())
	defer ticker.Stop()
	for {
		select {
		case <-g.agentDiscoveryDone():
			return agentDiscoveryDestroyedError()
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if g.connManager.IsReady() {
				return nil
			}
		}
	}
}

func (g *Connector) getAgentDiscoveryConnection(ctx context.Context) (*network.Connection, error) {
	return waitAgentDiscoveryConnection(
		ctx,
		g.agentDiscoveryDone(),
		g.agentDiscoveryConnectionSlot(),
		func() (*network.Connection, error) {
			return g.connManager.GetConnection(connector.OpKeyAgentDiscovery, config.DiscoverCluster)
		},
		func(conn *network.Connection) {
			conn.Release(connector.OpKeyAgentDiscovery)
		},
	)
}

func (g *Connector) agentDiscoveryConnectionSlot() chan struct{} {
	g.agentDiscoveryConnOnce.Do(func() {
		g.agentDiscoveryConnSlot = make(chan struct{}, 1)
	})
	return g.agentDiscoveryConnSlot
}

func waitAgentDiscoveryConnection(
	ctx context.Context,
	done <-chan struct{},
	slot chan struct{},
	getConnection agentDiscoveryConnectionGetter,
	releaseConnection agentDiscoveryConnectionReleaser,
) (*network.Connection, error) {
	if err := agentDiscoveryContextError(ctx, done); err != nil {
		return nil, err
	}
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-done:
		return nil, agentDiscoveryDestroyedError()
	}

	resultCh := make(chan agentDiscoveryConnectionResult)
	go func() {
		if err := agentDiscoveryContextError(ctx, done); err != nil {
			<-slot
			return
		}
		conn, err := getConnection()
		result := agentDiscoveryConnectionResult{conn: conn, err: err}
		select {
		case resultCh <- result:
		case <-ctx.Done():
			if conn != nil {
				releaseConnection(conn)
			}
		case <-done:
			if conn != nil {
				releaseConnection(conn)
			}
		}
		<-slot
	}()

	select {
	case result := <-resultCh:
		if err := agentDiscoveryContextError(ctx, done); err != nil {
			if result.conn != nil {
				releaseConnection(result.conn)
			}
			return nil, err
		}
		if result.err != nil {
			if result.conn != nil {
				releaseConnection(result.conn)
			}
			return nil, model.NewSDKError(model.ErrCodeNetworkError, result.err,
				"fail to get Agent discovery connection")
		}
		if result.conn == nil {
			return nil, model.NewSDKError(model.ErrCodeNetworkError, nil,
				"Agent discovery connection manager returned an empty connection")
		}
		return result.conn, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-done:
		return nil, agentDiscoveryDestroyedError()
	}
}

func exchangeAgentDiscovery(
	stream agentDiscoveryStream, req *apiservice.DiscoverRequest,
) (*apiservice.DiscoverResponse, string, error) {
	if err := stream.Send(req); err != nil && err != io.EOF {
		return nil, "send", err
	}
	resp, err := stream.Recv()
	return resp, "recv", err
}

func (g *Connector) handleAgentDiscoveryStreamError(
	conn *network.Connection,
	ctx context.Context,
	stage string,
	reqID string,
	err error,
	start time.Time,
) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		g.logAgentDiscoveryError(stage, reqID, ctxErr, start)
		return ctxErr
	}
	if g.agentDiscoveryIsDestroyed() {
		destroyedErr := agentDiscoveryDestroyedError()
		g.logAgentDiscoveryError(stage, reqID, destroyedErr, start)
		return destroyedErr
	}

	sdkErr := agentDiscoveryStreamSDKError(err)
	g.reportAgentDiscoveryStreamResult(conn, err, sdkErr, start)
	g.logAgentDiscoveryError(stage, reqID, sdkErr, start)
	return sdkErr
}

func agentDiscoveryStreamSDKError(err error) model.SDKError {
	if err == io.EOF {
		return model.NewSDKError(model.ErrCodeInvalidResponse, err,
			"Agent discovery stream closed before returning a response")
	}
	if _, ok := status.FromError(err); !ok {
		return model.NewSDKError(model.ErrCodeNetworkError, err,
			"Agent discovery stream failed")
	}
	switch status.Code(err) {
	case codes.Unimplemented:
		return model.NewSDKError(model.ErrCodeAgentDiscoveryUnsupported, err,
			"server does not support Agent discovery")
	case codes.Unauthenticated, codes.PermissionDenied:
		return model.NewSDKError(model.ErrCodeUnauthorized, err,
			"Agent discovery is not authorized")
	case codes.ResourceExhausted:
		return model.NewSDKError(model.ErrCodeRequestLimit, err,
			"Agent discovery request exceeded the server limit")
	case codes.InvalidArgument, codes.OutOfRange, codes.FailedPrecondition:
		return model.NewSDKError(model.ErrCodeAPIInvalidArgument, err,
			"Agent discovery request was rejected")
	case codes.DeadlineExceeded:
		return agentDiscoveryTimeoutError{
			SDKError: model.NewSDKError(model.ErrCodeAPITimeoutError, nil, "Agent discovery server timed out"),
			cause:    err,
		}
	case codes.Canceled:
		return model.NewSDKError(model.ErrCodeServerUserError, err,
			"Agent discovery was canceled by the server")
	case codes.Unavailable:
		return model.NewSDKError(model.ErrCodeNetworkError, err,
			"Agent discovery stream was interrupted")
	default:
		return model.NewSDKError(model.ErrCodeServerException, err,
			"Agent discovery server returned an error")
	}
}

func (g *Connector) reportAgentDiscoveryStreamResult(
	conn *network.Connection, streamErr error, sdkErr model.SDKError, start time.Time,
) {
	if conn == nil || g.connManager == nil {
		return
	}
	elapsed := clock.GetClock().Now().Sub(start)
	if streamErr == io.EOF {
		// EOF 只能说明对端提前结束本次流，不能证明共享连接已经故障。
		g.connManager.ReportSuccess(conn.ConnID, int32(sdkErr.ErrorCode()), elapsed)
		return
	}
	if _, ok := status.FromError(streamErr); !ok || status.Code(streamErr) == codes.Unavailable {
		if grpcConn, ok := conn.Conn.(*grpc.ClientConn); ok && grpcConn != nil {
			switch grpcConn.GetState() {
			case connectivity.Idle, connectivity.Connecting, connectivity.TransientFailure, connectivity.Shutdown:
				// Polaris dials a single address in blocking mode. A non-ready
				// connection following a failed stream allows the pool to switch.
				g.connManager.ReportConnectionDown(conn.ConnID)
				return
			}
		}
		g.connManager.ReportFail(conn.ConnID, int32(sdkErr.ErrorCode()), elapsed)
		return
	}
	g.connManager.ReportSuccess(conn.ConnID, int32(sdkErr.ErrorCode()), elapsed)
}

func (g *Connector) agentDiscoveryMaxRecvMsgSize() int {
	limit := agentDiscoveryMaxRecvMsgSize
	if g.cfg != nil && g.cfg.MaxCallRecvMsgSize > 0 {
		if g.cfg.MaxCallRecvMsgSize < limit {
			return g.cfg.MaxCallRecvMsgSize
		}
	}
	return limit
}

func (g *Connector) agentDiscoveryDone() <-chan struct{} {
	if g == nil || g.RunContext == nil {
		return nil
	}
	return g.Done()
}

func (g *Connector) agentDiscoveryIsDestroyed() bool {
	done := g.agentDiscoveryDone()
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func agentDiscoveryContextError(ctx context.Context, done <-chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-done:
		return agentDiscoveryDestroyedError()
	default:
		return nil
	}
}

func agentDiscoveryDestroyedError() error {
	return model.NewSDKError(model.ErrCodeInvalidStateError, nil, "SDK context has destroyed")
}

func watchAgentDiscoveryDone(done <-chan struct{}, cancel context.CancelFunc) func() {
	stop := make(chan struct{})
	go func() {
		select {
		case <-done:
			cancel()
		case <-stop:
		}
	}()
	return func() {
		close(stop)
	}
}

func (g *Connector) logAgentDiscoveryError(stage, reqID string, err error, start time.Time) {
	logger := g.agentDiscoveryLogger()
	if logger == nil {
		return
	}
	message := "[AgentDiscovery] stage=%s request_id=%s result_code=%d elapsed=%s"
	code := model.GetErrorCodeFromError(err)
	args := []interface{}{stage, reqID, code, clock.GetClock().Now().Sub(start)}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		logger.Infof(message, args...)
		return
	}
	switch code {
	case model.ErrCodeAPIInvalidArgument,
		model.ErrCodeUnauthorized,
		model.ErrCodeAgentDiscoveryUnsupported,
		model.ErrCodeInvalidStateError,
		model.ErrCodeRequestLimit,
		model.ErrCodeAPITimeoutError,
		model.ErrCodeNetworkError:
		logger.Warnf(message, args...)
	default:
		logger.Errorf(message, args...)
	}
}

func (g *Connector) agentDiscoveryLogger() log.Logger {
	if g == nil {
		return nil
	}
	return g.logCtx.GetBaseLogger()
}
