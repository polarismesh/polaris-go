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

package api

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/sdk"
)

type agentDiscoveryAPITestEngine struct {
	sdk.Engine
	request *model.DiscoverAgentServicesRequest
	result  *model.DiscoverAgentServicesResponse
	err     error
}

func (e *agentDiscoveryAPITestEngine) SyncDiscoverAgentServices(
	_ context.Context, req *model.DiscoverAgentServicesRequest,
) (*model.DiscoverAgentServicesResponse, error) {
	e.request = req
	return e.result, e.err
}

type agentDiscoveryAPITestContext struct {
	SDKContext
	engine    sdk.Engine
	destroyed bool
}

func (c *agentDiscoveryAPITestContext) Destroy()              { c.destroyed = true }
func (c *agentDiscoveryAPITestContext) IsDestroyed() bool     { return c.destroyed }
func (c *agentDiscoveryAPITestContext) GetEngine() sdk.Engine { return c.engine }

func TestAgentDiscoveryAPIRejectsInvalidRequests(t *testing.T) {
	engine := &agentDiscoveryAPITestEngine{}
	sdkContext := &agentDiscoveryAPITestContext{engine: engine}
	discovery := NewAgentDiscoveryAPIByContext(sdkContext)

	_, err := NewAgentDiscoveryAPIByContext(nil).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	requireSDKErrorCode(t, err, model.ErrCodeAPIInvalidArgument)

	_, err = NewAgentDiscoveryAPIByContext((*agentDiscoveryAPITestContext)(nil)).DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	requireSDKErrorCode(t, err, model.ErrCodeAPIInvalidArgument)

	_, err = discovery.DiscoverAgentServices(nil, &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	requireSDKErrorCode(t, err, model.ErrCodeAPIInvalidArgument)

	_, err = discovery.DiscoverAgentServices(context.Background(), nil)
	requireSDKErrorCode(t, err, model.ErrCodeAPIInvalidArgument)

	_, err = discovery.DiscoverAgentServices(context.Background(), &model.DiscoverAgentServicesRequest{})
	requireSDKErrorCode(t, err, model.ErrCodeAPIInvalidArgument)

	sdkContext.destroyed = true
	_, err = discovery.DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	requireSDKErrorCode(t, err, model.ErrCodeInvalidStateError)
}

func TestAgentDiscoveryAPIDelegatesToOptionalEngine(t *testing.T) {
	engine := &agentDiscoveryAPITestEngine{
		result: &model.DiscoverAgentServicesResponse{
			CatalogRevision: "revision-1",
			Services: []model.AgentServiceSummary{{
				Namespace: "Production",
				Name:      "billing-refunds",
				Type:      model.ServiceTypeAIAgent,
			}},
		},
	}
	sdkContext := &agentDiscoveryAPITestContext{engine: engine}
	request := &model.DiscoverAgentServicesRequest{Namespace: "Production"}

	response, err := NewAgentDiscoveryAPIByContext(sdkContext).DiscoverAgentServices(
		context.Background(), request)
	require.NoError(t, err)
	assert.Same(t, request, engine.request)
	assert.Equal(t, "revision-1", response.CatalogRevision)
	require.Len(t, response.Services, 1)
	assert.Equal(t, "billing-refunds", response.Services[0].Name)
}

func TestAgentDiscoveryAPIRequiresOptionalEngineAndResponse(t *testing.T) {
	unsupported := NewAgentDiscoveryAPIByContext(
		&agentDiscoveryAPITestContext{engine: &unsupportedEngine{}})
	_, err := unsupported.DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	requireSDKErrorCode(t, err, model.ErrCodeAgentDiscoveryUnsupported)

	emptyResponse := NewAgentDiscoveryAPIByContext(
		&agentDiscoveryAPITestContext{engine: &agentDiscoveryAPITestEngine{}})
	_, err = emptyResponse.DiscoverAgentServices(
		context.Background(), &model.DiscoverAgentServicesRequest{Namespace: "Production"})
	requireSDKErrorCode(t, err, model.ErrCodeInvalidResponse)
}
