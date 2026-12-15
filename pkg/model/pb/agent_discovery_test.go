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

	cacheValue := NewAgentServicesProto(response, log.GetBaseLogger())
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

	response.Service.Name = wrapperspb.String("another-scope")
	require.Error(t, ValidateMessage(key, response))

	response.Service.Name = wrapperspb.String("connector")
	response.Type = apiservice.DiscoverResponse_INSTANCE
	require.Error(t, ValidateMessage(key, response))
}
