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

package pb

import (
	apimodel "github.com/polarismesh/specification/source/go/api/v1/model"
	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/polarismesh/polaris-go/pkg/log"
	"github.com/polarismesh/polaris-go/pkg/model"
)

// AgentServicesProto 是写入本地缓存的 AI Agent 服务目录。
// It deliberately does not implement model.Services so Agent catalogs cannot
// notify ordinary GetServices watchers.
type AgentServicesProto struct {
	revision  string
	hashValue uint64
	namespace string
	services  []model.AgentServiceSummary
}

// ParseAgentServices validates a full catalog response and builds an immutable cache value.
func ParseAgentServices(
	requestNamespace string, resp *apiservice.DiscoverResponse, baseLogger log.Logger,
) (*AgentServicesProto, model.SDKError) {
	if resp == nil {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery returned an empty response")
	}
	if resp.Code == nil {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery response has no business code")
	}
	header := resp.GetService()
	if header != nil && header.GetNamespace().GetValue() != requestNamespace {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery returned namespace %q for request namespace %q",
			header.GetNamespace().GetValue(), requestNamespace)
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
	if header == nil {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery response has no service header")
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
	hashValue, err := model.GetCrc64Hash(revision)
	if err != nil {
		baseLogger.Errorf("fail to calc crc64 hash for Agent services: %v", err)
	}
	return &AgentServicesProto{
		revision: revision, hashValue: hashValue, namespace: requestNamespace, services: services,
	}, nil
}

func newAgentDiscoveryBusinessError(resp *apiservice.DiscoverResponse) model.SDKError {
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

// GetType returns the dedicated Agent services cache event type.
func (s *AgentServicesProto) GetType() model.EventType {
	return model.EventAgentServices
}

// IsInitialized reports whether the cache value contains a catalog snapshot.
func (s *AgentServicesProto) IsInitialized() bool {
	return s != nil
}

// IsNotExists reports whether the catalog resource was removed.
func (s *AgentServicesProto) IsNotExists() bool {
	return false
}

// GetRevision returns the server catalog revision.
func (s *AgentServicesProto) GetRevision() string {
	return s.revision
}

// GetHashValue returns the hash of the server catalog revision.
func (s *AgentServicesProto) GetHashValue() uint64 {
	return s.hashValue
}

// GetNamespace returns the catalog namespace.
func (s *AgentServicesProto) GetNamespace() string {
	return s.namespace
}

// GetServices returns an independent copy of the cached Agent summaries.
func (s *AgentServicesProto) GetServices() []model.AgentServiceSummary {
	services := make([]model.AgentServiceSummary, 0, len(s.services))
	for _, service := range s.services {
		service.Metadata = cloneAgentDiscoveryMetadata(service.Metadata)
		services = append(services, service)
	}
	return services
}

// BuildAgentServicesResponse builds the DiscoverResponse persisted for one catalog snapshot.
// The connector scope is stored as the service name so a restored backup can be matched to its scope.
func BuildAgentServicesResponse(scope string, catalog *AgentServicesProto) *apiservice.DiscoverResponse {
	if catalog == nil {
		return nil
	}
	response := &apiservice.DiscoverResponse{
		Code: wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess)),
		Info: wrapperspb.String("execute success"),
		Type: apiservice.DiscoverResponse_SERVICES,
		Service: &apiservice.Service{
			Namespace:   wrapperspb.String(catalog.GetNamespace()),
			Name:        wrapperspb.String(scope),
			ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
			Revision:    wrapperspb.String(catalog.GetRevision()),
		},
	}
	for _, service := range catalog.GetServices() {
		response.Services = append(response.Services, &apiservice.Service{
			Namespace:   wrapperspb.String(service.Namespace),
			Name:        wrapperspb.String(service.Name),
			ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
			Metadata:    cloneAgentDiscoveryMetadata(service.Metadata),
		})
	}
	return response
}

// ParseAgentServicesBackup validates a persisted catalog snapshot written by BuildAgentServicesResponse.
func ParseAgentServicesBackup(
	namespace, scope string, response *apiservice.DiscoverResponse, baseLogger log.Logger,
) (*AgentServicesProto, model.SDKError) {
	header := response.GetService()
	if response.GetCode().GetValue() != uint32(apimodel.Code_ExecuteSuccess) ||
		response.GetType() != apiservice.DiscoverResponse_SERVICES || header == nil ||
		header.GetNamespace().GetValue() != namespace || header.GetName().GetValue() != scope ||
		header.GetServiceType() != apiservice.ServiceType_SERVICE_TYPE_AI_AGENT {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil, "Agent catalog backup header is invalid")
	}
	return ParseAgentServices(namespace, response, baseLogger)
}
