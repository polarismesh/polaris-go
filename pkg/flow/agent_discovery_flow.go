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
	"time"

	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin/localregistry"
)

// SyncDiscoverAgentServices reads the Agent catalog and waits for its first load when necessary.
func (e *Engine) SyncDiscoverAgentServices(
	ctx context.Context, req *model.DiscoverAgentServicesRequest,
) (*model.DiscoverAgentServicesResponse, error) {
	if ctx == nil {
		return nil, model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil, "Agent discovery context can not be nil")
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if _, ok := model.AgentDiscoveryTokenFromContext(ctx); ok {
		return nil, model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil,
			"Agent discovery requires global.serverConnector.token for authentication")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	cache, ok := e.registry.(localregistry.AgentDiscoveryCache)
	if !ok {
		if provider, found := e.registry.(localregistry.AgentDiscoveryCacheProvider); found {
			cache, ok = provider.GetAgentDiscoveryCache()
		}
	}
	if !ok {
		return nil, model.NewSDKError(model.ErrCodeAgentDiscoveryUnsupported, nil,
			"local registry does not support Agent discovery")
	}
	if result, err := cache.GetAgentServices(req.Namespace); err != nil {
		return nil, err
	} else if result != nil && cache.IsAgentServicesRemoteUpdated(req.Namespace) {
		return result, nil
	}

	waitCtx, cancel := context.WithTimeout(ctx, e.agentDiscoveryTimeout())
	defer cancel()
	notifier, err := cache.LoadAgentServices(req.Namespace)
	if err != nil {
		return nil, err
	}
	// A snapshot restored from the disk backup is a fallback: wait for the first remote
	// result, then prefer fresh data and fall back to the restored snapshot when the
	// server is slow or temporarily unreachable.
	restored := func() (*model.DiscoverAgentServicesResponse, error) {
		result, err := cache.GetAgentServices(req.Namespace)
		if result != nil || err != nil {
			return result, err
		}
		return nil, nil
	}
	select {
	case <-waitCtx.Done():
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if result, err := restored(); result != nil || err != nil {
			return result, err
		}
		return nil, waitCtx.Err()
	case <-cache.Done():
		return nil, model.NewSDKError(model.ErrCodeInvalidStateError, nil, "Agent discovery cache has been destroyed")
	case <-notifier.GetContext().Done():
		if waitCtx.Err() != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if result, err := restored(); result != nil || err != nil {
				return result, err
			}
			return nil, waitCtx.Err()
		}
	}
	if result, err := restored(); result != nil || err != nil {
		return result, err
	}
	if err := notifier.GetError(); err != nil {
		return nil, err
	}
	return nil, model.NewSDKError(model.ErrCodeInvalidResponse, nil, "Agent discovery cache has no initial result")
}

func (e *Engine) agentDiscoveryTimeout() time.Duration {
	if e.configuration != nil {
		if timeout := e.configuration.GetGlobal().GetAPI().GetTimeout(); timeout > 0 {
			return timeout
		}
	}
	return config.DefaultAPIInvokeTimeout
}
