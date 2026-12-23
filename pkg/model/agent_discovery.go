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

package model

import (
	"context"
	"strings"
)

type agentDiscoveryTokenKey struct{}

// WithAgentDiscoveryToken marks a context as carrying a per-call Agent discovery token.
//
// Deprecated: Configure global.serverConnector.token on the SDKContext.
// DiscoverAgentServices rejects a context carrying a per-call token.
func WithAgentDiscoveryToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, agentDiscoveryTokenKey{}, token)
}

// AgentDiscoveryTokenFromContext 获取为本次 Agent 目录查询设置的调用方凭证。
func AgentDiscoveryTokenFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	token, ok := ctx.Value(agentDiscoveryTokenKey{}).(string)
	return token, ok
}

// DiscoverAgentServicesRequest 是查询单个命名空间内 AI Agent 服务目录的请求。
type DiscoverAgentServicesRequest struct {
	// Namespace 是待查询的命名空间。
	Namespace string
}

// Validate 校验 Agent 服务目录查询请求。
func (r *DiscoverAgentServicesRequest) Validate() error {
	if r == nil {
		return NewSDKError(ErrCodeAPIInvalidArgument, nil,
			"DiscoverAgentServicesRequest can not be nil")
	}
	if strings.TrimSpace(r.Namespace) == "" {
		return NewSDKError(ErrCodeAPIInvalidArgument, nil,
			"DiscoverAgentServicesRequest namespace must not be empty")
	}
	return nil
}

// AgentServiceSummary 是 Agent 服务目录中的单条服务摘要。
type AgentServiceSummary struct {
	// Namespace 是服务真实归属的命名空间。
	Namespace string
	// Name 是服务名。
	Name string
	// Type 是服务端返回的服务类型。
	Type ServiceType
	// Metadata 是服务 metadata 的独立副本。
	Metadata map[string]string
}

// DiscoverAgentServicesResponse 是单个命名空间的 Agent 服务目录快照。
type DiscoverAgentServicesResponse struct {
	// CatalogRevision 是服务端生成的目录快照版本；空目录允许为空。
	CatalogRevision string
	// Services 是当前命名空间内的 Agent 服务摘要。
	Services []AgentServiceSummary
}
