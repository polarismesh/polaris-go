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
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/polarismesh/polaris-go/pkg/model"
)

func v2Labels(service, tool string) map[string]string {
	return map[string]string{
		CalleeNamespace:    "default",
		CalleeService:      service,
		CalleeMethod:       "tools/call",
		CalleeTool:         tool,
		CalleeInstance:     "10.0.0.1:8080",
		CalleeInstanceType: string(model.InstanceTypeMCP),
		CalleeResult:       string(model.RetSuccess),
	}
}

func v2Call(retStatus model.RetStatus, httpStatus int, delay *time.Duration, retCode int32) *model.ServiceCallResult {
	return &model.ServiceCallResult{
		RetStatus:  retStatus,
		RetCode:    &retCode,
		Delay:      delay,
		HTTPStatus: httpStatus,
	}
}

func v2Delay(d time.Duration) *time.Duration {
	return &d
}

// TestV2CollectorStatusClassification 验证 4xx/5xx 只按实际 HTTP 状态分类，边界为 400、499、500、599。
func TestV2CollectorStatusClassification(t *testing.T) {
	for _, test := range []struct {
		name       string
		retStatus  model.RetStatus
		httpStatus int
		retCode    int32
		expected4  float64
		expected5  float64
	}{
		{"399 不计入", model.RetSuccess, 399, 0, 0, 0},
		{"400 计入 4xx", model.RetFail, 400, 400, 1, 0},
		{"499 计入 4xx", model.RetFail, 499, 499, 1, 0},
		{"500 计入 5xx", model.RetFail, 500, 500, 0, 1},
		{"599 计入 5xx", model.RetFail, 599, 599, 0, 1},
		{"600 不计入", model.RetFail, 600, 600, 0, 0},
		{"无响应", model.RetTimeout, 0, -1, 0, 0},
		{"HTTP 200 业务失败", model.RetFail, 200, -1, 0, 0},
		{"SSE 202 后工具错误", model.RetFail, 202, -1, 0, 0},
		{"仅有业务 RetCode 403", model.RetFail, 0, 403, 0, 0},
		{"仅有业务 RetCode 503", model.RetFail, 0, 503, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			collector := NewV2Collector()
			collector.Observe(v2Call(test.retStatus, test.httpStatus, v2Delay(time.Millisecond), test.retCode),
				v2Labels("mcp-service", "search_doc"), V2Partition{InstanceType: string(model.InstanceTypeMCP)})
			groups := collector.Seal()
			require.Len(t, groups, 1)
			values := groups[0].Values()
			assert.Equal(t, float64(1), values[MetricsNameUpstreamRequestTotal])
			assert.Equal(t, test.expected4, values[MetricsNameUpstreamRequest4xx])
			assert.Equal(t, test.expected5, values[MetricsNameUpstreamRequest5xx])
		})
	}
}

// TestV2CollectorDurationPrecision 验证耗时按纳秒累计和比较，导出为小数毫秒，窗口之间互不影响。
func TestV2CollectorDurationPrecision(t *testing.T) {
	collector := NewV2Collector()
	labels := v2Labels("mcp-service", "search_doc")
	partition := V2Partition{InstanceType: string(model.InstanceTypeMCP)}
	collector.Observe(v2Call(model.RetSuccess, 200, v2Delay(250*time.Microsecond), 0), labels, partition)
	// 失败调用同样计入耗时
	collector.Observe(v2Call(model.RetFail, 500, v2Delay(750*time.Microsecond), 500), labels, partition)

	groups := collector.Seal()
	require.Len(t, groups, 1)
	values := groups[0].Values()
	assert.Equal(t, float64(2), values[MetricsNameUpstreamRequestTotal])
	assert.Equal(t, float64(1), values[MetricsNameUpstreamRequestSuccess])
	assert.InDelta(t, 1.0, values[MetricsNameUpstreamRequestTimeout], 1e-9)
	assert.InDelta(t, 0.75, values[MetricsNameUpstreamRequestMaxTimeout], 1e-9)
	assert.InDelta(t, 0.25, values[MetricsNameUpstreamRequestMinTimeout], 1e-9)

	// 下一窗口只报告 600 µs，min 和总耗时都是 0.6 ms
	collector.Observe(v2Call(model.RetSuccess, 200, v2Delay(600*time.Microsecond), 0), labels, partition)
	groups = collector.Seal()
	require.Len(t, groups, 1)
	values = groups[0].Values()
	assert.InDelta(t, 0.6, values[MetricsNameUpstreamRequestTimeout], 1e-9)
	assert.InDelta(t, 0.6, values[MetricsNameUpstreamRequestMinTimeout], 1e-9)
	assert.InDelta(t, 0.6, values[MetricsNameUpstreamRequestMaxTimeout], 1e-9)
}

// TestV2CollectorDurationValidity 验证空窗口、有调用但无有效耗时、显式 0 耗时三种情况。
func TestV2CollectorDurationValidity(t *testing.T) {
	labels := v2Labels("mcp-service", "search_doc")
	partition := V2Partition{InstanceType: string(model.InstanceTypeMCP)}

	// 空窗口没有分组
	assert.Empty(t, NewV2Collector().Seal())

	// 有调用但没有有效耗时：输出五项，不含 max 和 min
	collector := NewV2Collector()
	collector.Observe(v2Call(model.RetSuccess, 200, nil, 0), labels, partition)
	collector.Observe(v2Call(model.RetSuccess, 200, v2Delay(-time.Millisecond), 0), labels, partition)
	groups := collector.Seal()
	require.Len(t, groups, 1)
	values := groups[0].Values()
	assert.Equal(t, float64(2), values[MetricsNameUpstreamRequestTotal])
	assert.Equal(t, float64(0), values[MetricsNameUpstreamRequestTimeout])
	assert.NotContains(t, values, MetricsNameUpstreamRequestMaxTimeout)
	assert.NotContains(t, values, MetricsNameUpstreamRequestMinTimeout)

	// 显式 0 耗时是有效值
	collector.Observe(v2Call(model.RetSuccess, 200, v2Delay(0), 0), labels, partition)
	groups = collector.Seal()
	require.Len(t, groups, 1)
	values = groups[0].Values()
	assert.Equal(t, float64(0), values[MetricsNameUpstreamRequestTimeout])
	assert.Equal(t, float64(0), values[MetricsNameUpstreamRequestMaxTimeout])
	assert.Equal(t, float64(0), values[MetricsNameUpstreamRequestMinTimeout])
}

// TestV2CollectorPartitions 验证分区和标签组各自独立，封存后状态清空，合并按窗口累加。
func TestV2CollectorPartitions(t *testing.T) {
	collector := NewV2Collector()
	labels := v2Labels("mcp-service", "search_doc")
	otherService := v2Labels("other-mcp", "search_doc")
	collector.Observe(v2Call(model.RetSuccess, 200, v2Delay(time.Millisecond), 0), labels,
		V2Partition{InstanceType: string(model.InstanceTypeMCP), Minute: 100})
	collector.Observe(v2Call(model.RetSuccess, 200, v2Delay(2*time.Millisecond), 0), labels,
		V2Partition{InstanceType: string(model.InstanceTypeMCP), Minute: 200})
	collector.Observe(v2Call(model.RetSuccess, 200, v2Delay(3*time.Millisecond), 0), labels,
		V2Partition{InstanceType: string(model.InstanceTypeAgent), Minute: 100})
	collector.Observe(v2Call(model.RetSuccess, 200, v2Delay(4*time.Millisecond), 0), otherService,
		V2Partition{InstanceType: string(model.InstanceTypeMCP), Minute: 100})

	groups := collector.Seal()
	require.Len(t, groups, 4)
	// 封存后没有残留窗口
	assert.Empty(t, collector.Seal())

	find := func(instanceType string, minute int64, service string) V2Group {
		t.Helper()
		for _, group := range groups {
			if group.Partition.InstanceType == instanceType && group.Partition.Minute == minute &&
				group.Labels[CalleeService] == service {
				return group
			}
		}
		t.Fatalf("未找到 instanceType=%s minute=%d service=%s 的分组", instanceType, minute, service)
		return V2Group{}
	}
	mcpMinute100 := find(string(model.InstanceTypeMCP), 100, "mcp-service")

	// 合并回同一窗口：次数和总耗时累加，min 取最小，max 取最大
	merged := NewV2Collector()
	assert.Empty(t, merged.Merge(groups[:1], 0))
	dropped := merged.Merge([]V2Group{groups[1]}, 0)
	assert.Empty(t, dropped)
	sealed := merged.Seal()
	require.Len(t, sealed, 2)

	same := NewV2Collector()
	same.Merge([]V2Group{mcpMinute100}, 0)
	same.Merge([]V2Group{{
		Partition:     mcpMinute100.Partition,
		Labels:        mcpMinute100.Labels,
		Total:         1,
		DurationCount: 1,
		SumNS:         int64(500 * time.Microsecond),
		MaxNS:         int64(500 * time.Microsecond),
		MinNS:         int64(500 * time.Microsecond),
	}}, 0)
	sealed = same.Seal()
	require.Len(t, sealed, 1)
	values := sealed[0].Values()
	assert.Equal(t, float64(2), values[MetricsNameUpstreamRequestTotal])
	assert.InDelta(t, 1.5, values[MetricsNameUpstreamRequestTimeout], 1e-9)
	assert.InDelta(t, 1.0, values[MetricsNameUpstreamRequestMaxTimeout], 1e-9)
	assert.InDelta(t, 0.5, values[MetricsNameUpstreamRequestMinTimeout], 1e-9)

	// 容量上限按实例类型计数：同类型已有窗口时新增窗口会被丢弃，其他类型不受影响
	mcpMinute200 := find(string(model.InstanceTypeMCP), 200, "mcp-service")
	agentMinute100 := find(string(model.InstanceTypeAgent), 100, "mcp-service")
	capped := NewV2Collector()
	capped.Merge([]V2Group{mcpMinute100}, 1)
	dropped = capped.Merge([]V2Group{mcpMinute200}, 1)
	require.Len(t, dropped, 1)
	assert.Equal(t, mcpMinute200.Partition, dropped[0].Partition)
	assert.Empty(t, capped.Merge([]V2Group{agentMinute100}, 1))
}

// TestV2CollectorObserveCapacity 验证活动窗口达到上限后不再为新标签组分配内存，并记录丢弃数。
func TestV2CollectorObserveCapacity(t *testing.T) {
	collector := NewV2Collector()
	for i := 0; i < DefaultV2WindowCapacity+1; i++ {
		labels := v2Labels("mcp-service", "tool-"+strconv.Itoa(i))
		collector.Observe(v2Call(model.RetSuccess, 200, v2Delay(time.Millisecond), 0), labels,
			V2Partition{InstanceType: string(model.InstanceTypeMCP)})
	}
	assert.Equal(t, uint64(1), collector.Dropped())
	require.Len(t, collector.Seal(), DefaultV2WindowCapacity)
}
