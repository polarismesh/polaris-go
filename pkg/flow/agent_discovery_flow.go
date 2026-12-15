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
	"time"

	apimodel "github.com/polarismesh/specification/source/go/api/v1/model"
	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/polarismesh/polaris-go/internal/agentdiscovery"
	"github.com/polarismesh/polaris-go/pkg/clock"
	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin/localregistry"
)

// SyncDiscoverAgentServices 查询单个命名空间内的 AI Agent 服务目录。
func (e *Engine) SyncDiscoverAgentServices(
	ctx context.Context, req *model.DiscoverAgentServicesRequest,
) (result *model.DiscoverAgentServicesResponse, err error) {
	if ctx == nil {
		return nil, model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil,
			"Agent discovery context can not be nil")
	}
	if validateErr := req.Validate(); validateErr != nil {
		return nil, validateErr
	}
	if e.agentDiscoveryConnector == nil {
		return nil, model.NewSDKError(model.ErrCodeAgentDiscoveryUnsupported, nil,
			"server connector does not support Agent discovery")
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}

	requestCtx, cancel := context.WithTimeout(ctx, e.agentDiscoveryTimeout())
	defer cancel()
	requestCtx, requestID := agentdiscovery.WithRequestID(requestCtx)
	start := clock.GetClock().Now()
	var serverCode uint32
	defer func() { e.logAgentDiscoveryResult(requestID, serverCode, result, err, start) }()

	protoReq := &apiservice.DiscoverRequest{
		Type: apiservice.DiscoverRequest_SERVICES,
		Service: &apiservice.Service{
			Namespace:   wrapperspb.String(req.Namespace),
			ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
		},
	}
	resp, err := e.agentDiscoveryConnector.DiscoverAgent(requestCtx, protoReq)
	serverCode = resp.GetCode().GetValue()
	if ctxErr := requestCtx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, err
	}
	result, err = newAgentDiscoveryResponse(req.Namespace, resp)
	if ctxErr := requestCtx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err == nil {
		e.cacheAgentDiscoveryResponse(requestCtx, req.Namespace, result)
	}
	return result, err
}

func (e *Engine) cacheAgentDiscoveryResponse(
	ctx context.Context, namespace string, result *model.DiscoverAgentServicesResponse,
) {
	if e.registry == nil || result == nil || e.configuration == nil {
		return
	}
	connector := e.configuration.GetGlobal().GetServerConnector()
	if connector == nil {
		return
	}
	cache, ok := e.registry.(localregistry.AgentDiscoveryCache)
	if !ok {
		provider, providerOK := e.registry.(localregistry.AgentDiscoveryCacheProvider)
		if !providerOK {
			return
		}
		cache, ok = provider.GetAgentDiscoveryCache()
		if !ok {
			return
		}
	}
	scope := agentdiscovery.CacheScope(
		ctx, connector.GetToken(), connector.GetProtocol(), connector.GetAddresses())
	if err := cache.UpdateAgentServices(
		namespace, scope, newAgentDiscoveryCacheResponse(namespace, scope, result),
	); err != nil && e.logCtx != nil {
		e.logCtx.GetBaseLogger().Warnf(
			"[AgentDiscovery] stage=cache namespace=%s result_code=%d", namespace,
			model.GetErrorCodeFromError(err))
	}
}

func newAgentDiscoveryCacheResponse(
	namespace, scope string, result *model.DiscoverAgentServicesResponse,
) *apiservice.DiscoverResponse {
	response := &apiservice.DiscoverResponse{
		Code: wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess)),
		Info: wrapperspb.String("execute success"),
		Type: apiservice.DiscoverResponse_SERVICES,
		Service: &apiservice.Service{
			Namespace:   wrapperspb.String(namespace),
			Name:        wrapperspb.String(scope),
			ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
			Revision:    wrapperspb.String(result.CatalogRevision),
		},
		Services: make([]*apiservice.Service, 0, len(result.Services)),
	}
	for _, service := range result.Services {
		metadata := make(map[string]string, len(service.Metadata))
		for key, value := range service.Metadata {
			metadata[key] = value
		}
		response.Services = append(response.Services, &apiservice.Service{
			Namespace:   wrapperspb.String(service.Namespace),
			Name:        wrapperspb.String(service.Name),
			ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
			Metadata:    metadata,
		})
	}
	return response
}

func (e *Engine) logAgentDiscoveryResult(
	requestID string, serverCode uint32, result *model.DiscoverAgentServicesResponse, err error, start time.Time,
) {
	if e.logCtx == nil {
		return
	}
	code := model.ErrCodeSuccess
	outcome := "success"
	if err != nil {
		outcome = "error"
		var sdkErr model.SDKError
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			code = model.ErrCodeAPITimeoutError
			outcome = "deadline_exceeded"
		case errors.Is(err, context.Canceled):
			code = model.ErrCodeUnknown
			outcome = "canceled"
		case errors.As(err, &sdkErr):
			code = sdkErr.ErrorCode()
		default:
			code = model.ErrCodeUnknown
		}
	}
	count := 0
	if result != nil {
		count = len(result.Services)
	}
	logger := e.logCtx.GetBaseLogger()
	logResult := logger.Infof
	if code == model.ErrCodeInvalidResponse || code == model.ErrCodeAgentDiscoveryUnsupported {
		logResult = logger.Warnf
	}
	logResult(
		"[AgentDiscovery] stage=complete request_id=%s outcome=%s result_code=%d server_code=%d services=%d elapsed=%s",
		requestID, outcome, code, serverCode, count, clock.GetClock().Now().Sub(start))
}

func (e *Engine) agentDiscoveryTimeout() time.Duration {
	if e.configuration != nil {
		if timeout := e.configuration.GetGlobal().GetAPI().GetTimeout(); timeout > 0 {
			return timeout
		}
	}
	return config.DefaultAPIInvokeTimeout
}

func newAgentDiscoveryResponse(
	requestNamespace string, resp *apiservice.DiscoverResponse,
) (*model.DiscoverAgentServicesResponse, error) {
	if resp == nil {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery returned an empty response")
	}
	if resp.Code == nil {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery response has no business code")
	}
	if resp.GetCode().GetValue() != uint32(apimodel.Code_ExecuteSuccess) {
		return nil, newAgentDiscoveryBusinessError(resp)
	}
	if resp.GetType() == apiservice.DiscoverResponse_UNKNOWN {
		return nil, model.NewSDKError(model.ErrCodeAgentDiscoveryUnsupported, nil,
			"server did not return an Agent discovery response type")
	}
	if resp.GetType() != apiservice.DiscoverResponse_SERVICES {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery returned response type %s", resp.GetType())
	}
	header := resp.GetService()
	if header == nil {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery response has no service header")
	}
	if header.GetNamespace().GetValue() != requestNamespace {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery returned namespace %q for request namespace %q",
			header.GetNamespace().GetValue(), requestNamespace)
	}

	revision := header.GetRevision().GetValue()
	if len(resp.GetServices()) > 0 && revision == "" {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery returned services without a catalog revision")
	}
	services := make([]model.AgentServiceSummary, 0, len(resp.GetServices()))
	seen := make(map[string]int, len(resp.GetServices()))
	for _, service := range resp.GetServices() {
		if service == nil {
			return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
				"Agent discovery returned an empty service entry")
		}
		// 多注册中心合并响应会重建 Service 包头并丢失请求类型，
		// 因此类型以每个服务条目为准，不能用包头判断目录是否支持 Agent。
		if service.GetServiceType() != apiservice.ServiceType_SERVICE_TYPE_AI_AGENT {
			return nil, model.NewSDKError(model.ErrCodeAgentDiscoveryUnsupported, nil,
				"Agent discovery returned service %q with type %s",
				service.GetName().GetValue(), service.GetServiceType())
		}
		namespace := service.GetNamespace().GetValue()
		name := service.GetName().GetValue()
		if namespace == "" || name == "" {
			return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
				"Agent discovery returned a service entry without namespace or name")
		}
		if namespace != requestNamespace {
			continue
		}
		metadata := cloneAgentDiscoveryMetadata(service.GetMetadata())
		key := namespace + "\x00" + name
		if index, ok := seen[key]; ok {
			if !equalAgentDiscoveryMetadata(services[index].Metadata, metadata) {
				return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
					"Agent discovery returned conflicting metadata for service %s/%s", namespace, name)
			}
			continue
		}
		seen[key] = len(services)
		services = append(services, model.AgentServiceSummary{
			Namespace: namespace,
			Name:      name,
			Type:      model.ServiceTypeAIAgent,
			Metadata:  metadata,
		})
	}
	return &model.DiscoverAgentServicesResponse{
		CatalogRevision: revision,
		Services:        services,
	}, nil
}

func newAgentDiscoveryBusinessError(resp *apiservice.DiscoverResponse) error {
	code := resp.GetCode().GetValue()
	info := resp.GetInfo().GetValue()
	message := "Agent discovery server returned an error"
	switch {
	case code == uint32(apimodel.Code_ClientAPINotOpen):
		return model.NewSDKErrorWithServerInfo(model.ErrCodeAgentDiscoveryUnsupported, nil,
			code, info, "server does not enable Agent discovery")
	case code == uint32(apimodel.Code_DataNoChange):
		return model.NewSDKErrorWithServerInfo(model.ErrCodeInvalidResponse, nil,
			code, info, "Agent discovery returned DataNoChange without a catalog snapshot")
	case code/1000 == 401,
		code == uint32(apimodel.Code_AuthTokenForbidden),
		code == uint32(apimodel.Code_OperationRoleForbidden):
		return model.NewSDKErrorWithServerInfo(model.ErrCodeUnauthorized, nil,
			code, info, "Agent discovery is not authorized")
	case code == uint32(apimodel.Code_BatchSizeOverLimit),
		code == uint32(apimodel.Code_MaximumCapacityExceeded),
		code == uint32(apimodel.Code_APIRateLimit),
		code == uint32(apimodel.Code_InstanceTooManyRequests),
		code == uint32(apimodel.Code_IPRateLimit):
		return model.NewSDKErrorWithServerInfo(model.ErrCodeRequestLimit, nil,
			code, info, "Agent discovery request exceeded the server limit")
	case model.IsServerException(code):
		return model.NewSDKErrorWithServerInfo(model.ErrCodeServerException, nil,
			code, info, message)
	case code/100000 == 4:
		return model.NewSDKErrorWithServerInfo(model.ErrCodeServerUserError, nil,
			code, info, message)
	default:
		return model.NewSDKErrorWithServerInfo(model.ErrCodeInvalidResponse, nil,
			code, info, "Agent discovery returned an unexpected business code")
	}
}

func cloneAgentDiscoveryMetadata(metadata map[string]string) map[string]string {
	result := make(map[string]string, len(metadata))
	for key, value := range metadata {
		result[key] = value
	}
	return result
}

func equalAgentDiscoveryMetadata(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if other, ok := right[key]; !ok || other != value {
			return false
		}
	}
	return true
}
