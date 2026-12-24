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
	"errors"
	"sync"
	"sync/atomic"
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
	// Agent responses identify only the namespace, without the local scope.
	require.Nil(t, stream.takeAgentTask(model.ServiceEventKey{Type: model.EventServices}))
	// Replies without a service header are consumed in send order.
	require.Same(t, first, stream.takeHeaderlessTask(model.ServiceEventKey{Type: model.EventServices}))
	// A normal Agent response identifies only the namespace, without the local scope.
	require.Same(t, second, stream.takeAgentTask(model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "second"}, Type: model.EventServices,
	}))
	require.Empty(t, stream.getSvcUpdateTasks(nil))
}

func TestHeaderlessReplyConsumesEarliestPendingTask(t *testing.T) {
	stream := &StreamingClient{
		pendingTasks: make(map[model.ServiceEventKey]pendingDiscoverTask),
		agentTasks:   make(map[model.ServiceEventKey]*serviceUpdateTask),
	}
	ordinary := &serviceUpdateTask{ServiceEventKey: model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "first", Service: "business"},
		Type:       model.EventServices,
	}}
	agent := &serviceUpdateTask{ServiceEventKey: model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "second", Service: "local-scope"},
		Type:       model.EventAgentServices,
	}}

	available, queued := stream.queueTask(ordinary)
	require.True(t, available)
	require.True(t, queued)
	available, queued = stream.queueTask(agent)
	require.True(t, available)
	require.True(t, queued)

	// A header-less error for the ordinary request must not be attributed to the Agent task.
	require.Same(t, ordinary, stream.takeHeaderlessTask(model.ServiceEventKey{}))
	require.Same(t, agent, stream.takeHeaderlessTask(model.ServiceEventKey{Type: model.EventUnknown}))
	require.Nil(t, stream.takeHeaderlessTask(model.ServiceEventKey{}))
}

func TestDeregisteredAgentTaskIsReleasedAndNotRescheduled(t *testing.T) {
	stream := &StreamingClient{
		pendingTasks: make(map[model.ServiceEventKey]pendingDiscoverTask),
		agentTasks:   make(map[model.ServiceEventKey]*serviceUpdateTask),
	}
	connector := &DiscoverConnector{
		updateTaskSet:   &sync.Map{},
		registeredTasks: &sync.Map{},
	}
	task := &serviceUpdateTask{ServiceEventKey: model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: "Production", Service: "local-scope"},
		Type:       model.EventAgentServices,
	}}
	replacement := &serviceUpdateTask{ServiceEventKey: task.ServiceEventKey}

	available, queued := stream.queueTask(task)
	require.True(t, available)
	require.True(t, queued)
	require.Same(t, task, stream.agentTasks[task.ServiceEventKey])

	// Deregistration releases the stream reference but keeps the in-flight reply attributable.
	stream.removeTask(task)
	require.NotContains(t, stream.agentTasks, task.ServiceEventKey)
	require.Contains(t, stream.pendingTasks, task.ServiceEventKey)

	// A late reply or retry must not schedule a deregistered task again.
	atomic.StoreUint32(&task.deregistered, 1)
	available, queued = stream.queueTask(task)
	require.True(t, available)
	require.False(t, queued)
	connector.addUpdateTaskSet(task)
	connector.retryUpdateTask(task, errors.New("late retry"), false)
	connector.storeUpdateTask(task)
	_, scheduled := connector.updateTaskSet.Load(task.ServiceEventKey)
	require.False(t, scheduled)

	// Deregistering an old instance must not remove a newer instance with the same key.
	connector.storeUpdateTask(replacement)
	connector.removeScheduledTask(task, false)
	value, scheduled := connector.updateTaskSet.Load(replacement.ServiceEventKey)
	require.True(t, scheduled)
	require.Same(t, replacement, value)

	connector.removeScheduledTask(replacement, false)
	_, scheduled = connector.updateTaskSet.Load(replacement.ServiceEventKey)
	require.False(t, scheduled)

	// Without a task instance the key is removed as before.
	connector.storeUpdateTask(replacement)
	connector.removeScheduledTask(&serviceUpdateTask{ServiceEventKey: replacement.ServiceEventKey}, true)
	_, scheduled = connector.updateTaskSet.Load(replacement.ServiceEventKey)
	require.False(t, scheduled)
}
