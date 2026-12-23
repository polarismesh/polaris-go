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

	"github.com/modern-go/reflect2"

	"github.com/polarismesh/polaris-go/pkg/model"
)

// AgentDiscoveryAPI 提供 AI Agent 服务目录查询能力。
type AgentDiscoveryAPI interface {
	// DiscoverAgentServices 查询单个命名空间内的 AI Agent 服务目录。
	// 首次查询等待后台加载，其后读取本地缓存。鉴权复用 global.serverConnector.token。
	DiscoverAgentServices(
		ctx context.Context, req *model.DiscoverAgentServicesRequest,
	) (*model.DiscoverAgentServicesResponse, error)
}

type agentDiscoveryEngine interface {
	SyncDiscoverAgentServices(
		ctx context.Context, req *model.DiscoverAgentServicesRequest,
	) (*model.DiscoverAgentServicesResponse, error)
}

type agentDiscoveryAPI struct {
	context SDKContext
}

// NewAgentDiscoveryAPIByContext 通过已有 SDKContext 创建 AgentDiscoveryAPI。
// 返回的 API 借用 Context 生命周期，不会销毁 Context。
func NewAgentDiscoveryAPIByContext(sdkContext SDKContext) AgentDiscoveryAPI {
	return &agentDiscoveryAPI{context: sdkContext}
}

// SDKContext 获取 SDK 上下文。
func (a *agentDiscoveryAPI) SDKContext() SDKContext {
	if a == nil {
		return nil
	}
	return a.context
}

// DiscoverAgentServices 查询单个命名空间内的 AI Agent 服务目录。
func (a *agentDiscoveryAPI) DiscoverAgentServices(
	ctx context.Context, req *model.DiscoverAgentServicesRequest,
) (*model.DiscoverAgentServicesResponse, error) {
	if a == nil || reflect2.IsNil(a.context) {
		return nil, model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil,
			"AgentDiscoveryAPI can not be nil")
	}
	if err := checkAvailable(a); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil,
			"Agent discovery context can not be nil")
	}
	if req == nil {
		return nil, model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil,
			"DiscoverAgentServicesRequest can not be nil")
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	engine, ok := a.context.GetEngine().(agentDiscoveryEngine)
	if !ok || reflect2.IsNil(engine) {
		return nil, model.NewSDKError(model.ErrCodeAgentDiscoveryUnsupported, nil,
			"SDK engine does not support Agent discovery")
	}
	resp, err := engine.SyncDiscoverAgentServices(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil,
			"Agent discovery engine returned an empty response")
	}
	return resp, nil
}
