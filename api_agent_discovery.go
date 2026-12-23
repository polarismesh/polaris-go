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
	"context"

	"github.com/polarismesh/polaris-go/api"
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

type agentDiscoveryAPI struct {
	rawAPI api.AgentDiscoveryAPI
}

// DiscoverAgentServices 查询单个命名空间内的 AI Agent 服务目录。
func (a *agentDiscoveryAPI) DiscoverAgentServices(
	ctx context.Context, req *model.DiscoverAgentServicesRequest,
) (*model.DiscoverAgentServicesResponse, error) {
	return a.rawAPI.DiscoverAgentServices(ctx, req)
}

// NewAgentDiscoveryAPIByContext 通过已有 SDKContext 创建 AgentDiscoveryAPI。
// 返回的 API 借用 Context 生命周期，不会销毁 Context。
func NewAgentDiscoveryAPIByContext(sdkContext api.SDKContext) AgentDiscoveryAPI {
	return &agentDiscoveryAPI{rawAPI: api.NewAgentDiscoveryAPIByContext(sdkContext)}
}
