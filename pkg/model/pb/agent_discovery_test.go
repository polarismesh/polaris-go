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
	"testing"

	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/polarismesh/polaris-go/pkg/log"
	"github.com/polarismesh/polaris-go/pkg/model"
)

func TestAgentServicesProtoCopiesCatalog(t *testing.T) {
	response := &apiservice.DiscoverResponse{
		Type: apiservice.DiscoverResponse_SERVICES,
		Service: &apiservice.Service{
			Namespace: wrapperspb.String("Production"),
			Revision:  wrapperspb.String("catalog-revision-1"),
		},
		Services: []*apiservice.Service{{
			Namespace:   wrapperspb.String("Production"),
			Name:        wrapperspb.String("billing-refunds"),
			ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
			Metadata:    map[string]string{"owner": "agent-team"},
		}},
	}

	response.Code = wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess))
	response.Type = apiservice.DiscoverResponse_SERVICES
	cacheValue, err := ParseAgentServices("Production", response, log.GetBaseLogger())
	require.NoError(t, err)
	assert.Equal(t, model.EventAgentServices, cacheValue.GetType())
	assert.True(t, cacheValue.IsInitialized())
	assert.False(t, cacheValue.IsNotExists())
	assert.Equal(t, "Production", cacheValue.GetNamespace())
	assert.Equal(t, "catalog-revision-1", cacheValue.GetRevision())
	require.Len(t, cacheValue.GetServices(), 1)
	assert.Equal(t, model.ServiceTypeAIAgent, cacheValue.GetServices()[0].Type)

	response.Services[0].Metadata["owner"] = "changed"
	services := cacheValue.GetServices()
	assert.Equal(t, "agent-team", services[0].Metadata["owner"])
	services[0].Metadata["owner"] = "changed-again"
	assert.Equal(t, "agent-team", cacheValue.GetServices()[0].Metadata["owner"])

	_, ok := interface{}(cacheValue).(model.Services)
	assert.False(t, ok)
}

func TestValidateAgentServicesMessage(t *testing.T) {
	response := &apiservice.DiscoverResponse{
		Code: wrapperspb.UInt32(200),
		Type: apiservice.DiscoverResponse_SERVICES,
		Service: &apiservice.Service{
			Namespace: wrapperspb.String("Production"),
			Name:      wrapperspb.String("connector"),
			Revision:  wrapperspb.String("catalog-revision-1"),
		},
	}
	key := &model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "Production", Service: "connector"},
		Type:       model.EventAgentServices,
	}

	require.NoError(t, ValidateMessage(key, response))

	response.Service.Name = nil
	require.NoError(t, ValidateMessage(key, response))
	response.Service.Namespace = wrapperspb.String("Other")
	require.Error(t, ValidateMessage(key, response))
	response.Service.Namespace = wrapperspb.String("Production")

	response.Service.Name = wrapperspb.String("connector")
	response.Type = apiservice.DiscoverResponse_INSTANCE
	require.Error(t, ValidateMessage(key, response))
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

func TestAgentDiscoveryFiltersDeduplicatesAndCopiesServices(t *testing.T) {
	metadata := map[string]string{"ai-agent-card-url": "https://agent.example/card"}
	response := newAgentDiscoveryTestResponse(
		newAgentDiscoveryTestService("Production", "billing-refunds", metadata),
		newAgentDiscoveryTestService("Production", "billing-refunds", map[string]string{
			"ai-agent-card-url": "https://agent.example/card",
		}),
		newAgentDiscoveryTestService("External", "exported-agent", nil),
		newAgentDiscoveryTestService("Production", "order-support", nil),
	)
	value, err := ParseAgentServices("Production", response, log.GetBaseLogger())
	require.NoError(t, err)
	result := value.GetServices()
	require.NoError(t, err)
	assert.Equal(t, "catalog-revision-1", value.GetRevision())
	require.Len(t, result, 2)
	assert.Equal(t, "billing-refunds", result[0].Name)
	assert.Equal(t, model.ServiceTypeAIAgent, result[0].Type)
	assert.Equal(t, "order-support", result[1].Name)
	assert.NotNil(t, result[1].Metadata)

	metadata["ai-agent-card-url"] = "https://changed.example/card"
	assert.Equal(t, "https://agent.example/card",
		result[0].Metadata["ai-agent-card-url"])
}

func TestAgentDiscoveryAcceptsMergedHeaderWithoutServiceType(t *testing.T) {
	response := newAgentDiscoveryTestResponse(
		newAgentDiscoveryTestService("Production", "billing-refunds", nil),
	)
	response.Service.ServiceType = apiservice.ServiceType_SERVICE_TYPE_MICROSERVICE
	value, err := ParseAgentServices("Production", response, log.GetBaseLogger())
	require.NoError(t, err)
	services := value.GetServices()
	require.Len(t, services, 1)
	assert.Equal(t, model.ServiceTypeAIAgent, services[0].Type)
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
			_, err := ParseAgentServices("Production", test.response, log.GetBaseLogger())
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
			_, err := ParseAgentServices("Production", response, log.GetBaseLogger())
			require.Error(t, err)
			assert.Equal(t, test.code, model.GetErrorCodeFromError(err))
			assert.Equal(t, uint32(test.serverCode), err.ServerCode())
			assert.Equal(t, "server message", err.ServerInfo())
		})
	}
}

func TestAgentServicesBackupRoundTrip(t *testing.T) {
	response := &apiservice.DiscoverResponse{
		Code: wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess)),
		Type: apiservice.DiscoverResponse_SERVICES,
		Service: &apiservice.Service{
			Namespace: wrapperspb.String("Production"),
			Revision:  wrapperspb.String("catalog-revision-1"),
		},
		Services: []*apiservice.Service{{
			Namespace:   wrapperspb.String("Production"),
			Name:        wrapperspb.String("billing-refunds"),
			ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
			Metadata:    map[string]string{"owner": "agent-team"},
		}},
	}
	catalog, err := ParseAgentServices("Production", response, log.GetBaseLogger())
	require.NoError(t, err)

	backup := BuildAgentServicesResponse("connector-sha256-scope", catalog)
	require.NotNil(t, backup)
	assert.Equal(t, uint32(apimodel.Code_ExecuteSuccess), backup.GetCode().GetValue())
	assert.Equal(t, apiservice.DiscoverResponse_SERVICES, backup.GetType())
	assert.Equal(t, "Production", backup.GetService().GetNamespace().GetValue())
	assert.Equal(t, "connector-sha256-scope", backup.GetService().GetName().GetValue())
	assert.Equal(t, apiservice.ServiceType_SERVICE_TYPE_AI_AGENT, backup.GetService().GetServiceType())
	assert.Equal(t, "catalog-revision-1", backup.GetService().GetRevision().GetValue())
	require.Len(t, backup.GetServices(), 1)
	assert.Equal(t, "billing-refunds", backup.GetServices()[0].GetName().GetValue())
	assert.Equal(t, apiservice.ServiceType_SERVICE_TYPE_AI_AGENT, backup.GetServices()[0].GetServiceType())

	restored, restoreErr := ParseAgentServicesBackup("Production", "connector-sha256-scope", backup, log.GetBaseLogger())
	require.NoError(t, restoreErr)
	assert.Equal(t, "catalog-revision-1", restored.GetRevision())
	require.Len(t, restored.GetServices(), 1)
	assert.Equal(t, "billing-refunds", restored.GetServices()[0].Name)
	assert.Equal(t, "agent-team", restored.GetServices()[0].Metadata["owner"])

	// The stored copy is independent of later edits to the source catalog response.
	response.Services[0].Metadata["owner"] = "changed"
	assert.Equal(t, "agent-team", backup.GetServices()[0].GetMetadata()["owner"])

	assert.Nil(t, BuildAgentServicesResponse("connector-sha256-scope", nil))
}

func TestParseAgentServicesBackupRejectsInvalidHeader(t *testing.T) {
	newValid := func() *apiservice.DiscoverResponse {
		return &apiservice.DiscoverResponse{
			Code: wrapperspb.UInt32(uint32(apimodel.Code_ExecuteSuccess)),
			Type: apiservice.DiscoverResponse_SERVICES,
			Service: &apiservice.Service{
				Namespace:   wrapperspb.String("Production"),
				Name:        wrapperspb.String("connector-sha256-scope"),
				ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
				Revision:    wrapperspb.String("catalog-revision-1"),
			},
			Services: []*apiservice.Service{{
				Namespace:   wrapperspb.String("Production"),
				Name:        wrapperspb.String("billing-refunds"),
				ServiceType: apiservice.ServiceType_SERVICE_TYPE_AI_AGENT,
			}},
		}
	}
	tests := []struct {
		name   string
		scope  string
		mutate func(*apiservice.DiscoverResponse) *apiservice.DiscoverResponse
		code   model.ErrCode
	}{
		{name: "nil response", scope: "connector-sha256-scope", mutate: func(*apiservice.DiscoverResponse) *apiservice.DiscoverResponse {
			return nil
		}, code: model.ErrCodeInvalidResponse},
		{name: "wrong scope", scope: "connector-sha256-other", mutate: func(r *apiservice.DiscoverResponse) *apiservice.DiscoverResponse {
			return r
		}, code: model.ErrCodeInvalidResponse},
		{name: "missing header name", scope: "connector-sha256-scope", mutate: func(r *apiservice.DiscoverResponse) *apiservice.DiscoverResponse {
			r.Service.Name = nil
			return r
		}, code: model.ErrCodeInvalidResponse},
		{name: "wrong header type", scope: "connector-sha256-scope", mutate: func(r *apiservice.DiscoverResponse) *apiservice.DiscoverResponse {
			r.Service.ServiceType = apiservice.ServiceType_SERVICE_TYPE_MICROSERVICE
			return r
		}, code: model.ErrCodeInvalidResponse},
		{name: "wrong response type", scope: "connector-sha256-scope", mutate: func(r *apiservice.DiscoverResponse) *apiservice.DiscoverResponse {
			r.Type = apiservice.DiscoverResponse_INSTANCE
			return r
		}, code: model.ErrCodeInvalidResponse},
		{name: "non agent entry", scope: "connector-sha256-scope", mutate: func(r *apiservice.DiscoverResponse) *apiservice.DiscoverResponse {
			r.Services = []*apiservice.Service{{
				Namespace: wrapperspb.String("Production"), Name: wrapperspb.String("plain"),
			}}
			return r
		}, code: model.ErrCodeAgentDiscoveryUnsupported},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseAgentServicesBackup("Production", test.scope, test.mutate(newValid()), log.GetBaseLogger())
			require.Error(t, err)
			assert.Equal(t, test.code, model.GetErrorCodeFromError(err))
		})
	}
	_, err := ParseAgentServicesBackup("Other", "connector-sha256-scope", newValid(), log.GetBaseLogger())
	require.Error(t, err)
	assert.Equal(t, model.ErrCodeInvalidResponse, model.GetErrorCodeFromError(err))
}
