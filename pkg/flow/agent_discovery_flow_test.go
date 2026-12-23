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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin/common"
	"github.com/polarismesh/polaris-go/pkg/plugin/localregistry"
)

type waitingAgentCache struct {
	localregistry.LocalRegistry
	notifier *common.Notifier
}

func (c waitingAgentCache) GetAgentServices(string) (*model.DiscoverAgentServicesResponse, error) {
	return nil, nil
}

func (c waitingAgentCache) LoadAgentServices(string) (*common.Notifier, error) {
	return c.notifier, nil
}

func (c waitingAgentCache) IsAgentServicesRemoteUpdated(string) bool {
	return false
}

func (c waitingAgentCache) Done() <-chan struct{} {
	return nil
}

func TestAgentDiscoveryUsesShortestRequestBudget(t *testing.T) {
	req := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	for _, test := range []struct {
		name                      string
		sdkTimeout, callerTimeout time.Duration
	}{
		{name: "SDK timeout", sdkTimeout: 20 * time.Millisecond, callerTimeout: time.Second},
		{name: "caller timeout", sdkTimeout: time.Second, callerTimeout: 20 * time.Millisecond},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.NewDefaultConfiguration(nil)
			cfg.GetGlobal().GetAPI().SetTimeout(test.sdkTimeout)
			engine := &Engine{
				configuration: cfg,
				registry:      waitingAgentCache{notifier: common.NewNotifier()},
			}
			ctx, cancel := context.WithTimeout(context.Background(), test.callerTimeout)
			defer cancel()
			_, err := engine.SyncDiscoverAgentServices(ctx, req)
			require.ErrorIs(t, err, context.DeadlineExceeded)
		})
	}
}

func TestAgentDiscoveryRequiresCacheAndValidRequest(t *testing.T) {
	engine := &Engine{}
	req := &model.DiscoverAgentServicesRequest{Namespace: "Production"}
	_, err := engine.SyncDiscoverAgentServices(context.Background(), req)
	require.Equal(t, model.ErrCodeAgentDiscoveryUnsupported, model.GetErrorCodeFromError(err))

	_, err = engine.SyncDiscoverAgentServices(nil, req)
	require.Equal(t, model.ErrCodeAPIInvalidArgument, model.GetErrorCodeFromError(err))

	_, err = engine.SyncDiscoverAgentServices(context.Background(), nil)
	require.Equal(t, model.ErrCodeAPIInvalidArgument, model.GetErrorCodeFromError(err))

	for _, token := range []string{"per-call", ""} {
		_, err = engine.SyncDiscoverAgentServices(model.WithAgentDiscoveryToken(context.Background(), token), req)
		require.Equal(t, model.ErrCodeAPIInvalidArgument, model.GetErrorCodeFromError(err))
	}
}
