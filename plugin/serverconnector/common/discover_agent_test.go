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

package common

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/polarismesh/polaris-go/pkg/model"
)

func TestAgentCatalogResponseRouting(t *testing.T) {
	stream := &StreamingClient{
		pendingTasks: make(map[model.ServiceEventKey]pendingDiscoverTask),
		agentTasks:   make(map[model.ServiceEventKey]*serviceUpdateTask),
	}
	first := &serviceUpdateTask{ServiceEventKey: model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "first", Service: "local-scope"},
		Type:       model.EventAgentServices,
	}}
	second := &serviceUpdateTask{ServiceEventKey: model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "second", Service: "local-scope"},
		Type:       model.EventAgentServices,
	}}
	ordinary := &serviceUpdateTask{ServiceEventKey: model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "second", Service: "business"},
		Type:       model.EventServices,
	}}

	available, queued := stream.queueTask(first)
	require.True(t, available)
	require.True(t, queued)

	available, queued = stream.queueTask(ordinary)
	require.True(t, available)
	require.True(t, queued)

	available, queued = stream.queueTask(second)
	require.True(t, available)
	require.False(t, queued, "two SERVICES requests for the same namespace must not overlap")

	require.Nil(t, stream.takeAgentTask(ordinary.ServiceEventKey))
	require.Equal(t, []*serviceUpdateTask{ordinary}, stream.getSvcUpdateTasks(&ordinary.ServiceEventKey))

	available, queued = stream.queueTask(second)
	require.True(t, available)
	require.True(t, queued)
	require.Nil(t, stream.takeAgentTask(model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "unexpected"}, Type: model.EventServices,
	}))
	// Auth errors may have no service header.
	require.Same(t, first, stream.takeAgentTask(model.ServiceEventKey{Type: model.EventServices}))
	// A normal Agent response identifies only the namespace, without the local scope.
	require.Same(t, second, stream.takeAgentTask(model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "second"}, Type: model.EventServices,
	}))
	require.Empty(t, stream.getSvcUpdateTasks(nil))
}
