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

package prometheus

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/polarismesh/polaris-go/pkg/model"
	statcommon "github.com/polarismesh/polaris-go/plugin/metrics/common"
)

const testCalleeMethod = "tools/call"

// testInstance 只实现服务调用标签需要的实例方法，其余方法由内嵌接口兜底。
type testInstance struct {
	model.Instance
	service string
}

func (i *testInstance) GetNamespace() string { return "Production" }
func (i *testInstance) GetService() string   { return i.service }
func (i *testInstance) GetHost() string      { return "127.0.0.1" }
func (i *testInstance) GetPort() uint32      { return 8080 }
func (i *testInstance) GetLogicSet() string  { return "" }

// newServiceCallReporter 复用插件的 GaugeVec 注册与服务调用 collector，不启动 Pull/Push action。
func newServiceCallReporter(t *testing.T) *PrometheusReporter {
	t.Helper()
	reporter := &PrometheusReporter{
		registry:        prometheus.NewRegistry(),
		metricVecCaches: map[string]*prometheus.GaugeVec{},
		insCollector:    statcommon.NewStatInfoRevisionCollector(),
		clientIP:        "127.0.0.1",
	}
	require.NoError(t, reporter.initSampleMapping(statcommon.ServiceCallStrategy, statcommon.ServiceCallLabelOrder))
	return reporter
}

// newSuccessCall 构造一次成功调用，除服务、实例类型和 Tool 外其余维度相同。
func newSuccessCall(service string, instanceType model.InstanceType, toolName string,
	delay time.Duration) *model.ServiceCallResult {
	retCode := int32(0)
	return &model.ServiceCallResult{
		CalledInstance: &testInstance{service: service},
		Method:         testCalleeMethod,
		RetStatus:      model.RetSuccess,
		RetCode:        &retCode,
		Delay:          &delay,
		InstanceType:   instanceType,
		ToolName:       toolName,
	}
}

// reportAndFlush 走与 ReportStat 相同的标签转换和聚合写入，再把当前窗口写入 GaugeVec。
func reportAndFlush(reporter *PrometheusReporter, results ...*model.ServiceCallResult) {
	for _, result := range results {
		labels := statcommon.ConvertInsGaugeToLabels(result, reporter.clientIP)
		reporter.insCollector.CollectStatInfo(result, labels, statcommon.ServiceCallStrategy,
			statcommon.ServiceCallLabelOrder)
	}
	statcommon.PutDataFromContainerInOrder(reporter.metricVecCaches, reporter.insCollector,
		reporter.insCollector.GetCurrentRevision())
}

type exportedSample struct {
	labels map[string]string
	value  float64
}

func gatherSamples(t *testing.T, reporter *PrometheusReporter) map[string][]exportedSample {
	t.Helper()
	families, err := reporter.registry.Gather()
	require.NoError(t, err)
	samples := map[string][]exportedSample{}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, pair := range metric.GetLabel() {
				labels[pair.GetName()] = pair.GetValue()
			}
			samples[family.GetName()] = append(samples[family.GetName()], exportedSample{
				labels: labels,
				value:  metric.GetGauge().GetValue(),
			})
		}
	}
	return samples
}

func findSample(t *testing.T, samples map[string][]exportedSample, metricName, service,
	instanceType, tool string) exportedSample {
	t.Helper()
	for _, sample := range samples[metricName] {
		if sample.labels[statcommon.CalleeService] != service ||
			sample.labels[statcommon.CalleeInstanceType] != instanceType {
			continue
		}
		value, ok := sample.labels[statcommon.CalleeTool]
		require.True(t, ok, "%s 样本缺少 callee_tool 标签键: %v", metricName, sample.labels)
		if value == tool {
			return sample
		}
	}
	t.Fatalf("%s 未找到 service=%s instanceType=%s tool=%q 的样本", metricName, service, instanceType, tool)
	return exportedSample{}
}

// TestServiceCallMetricsSplitByCalleeTool 验证同一聚合窗口内 Tool 名把 MCP 调用拆成独立序列，
// 不同服务的同名 Tool 互不合并，A2A 与普通微服务样本携带空串 callee_tool 标签。
func TestServiceCallMetricsSplitByCalleeTool(t *testing.T) {
	reporter := newServiceCallReporter(t)
	reportAndFlush(reporter,
		newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", 10*time.Millisecond),
		newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", 30*time.Millisecond),
		newSuccessCall("search-mcp", model.InstanceTypeMCP, "lookup", 50*time.Millisecond),
		// 另一服务的同名 Tool 独立成序列
		newSuccessCall("other-mcp", model.InstanceTypeMCP, "search", 70*time.Millisecond),
		newSuccessCall("agent-svc", model.InstanceTypeA2A, "", 90*time.Millisecond),
		newSuccessCall("order-svc", model.InstanceTypeMicroservice, "", 110*time.Millisecond),
	)
	samples := gatherSamples(t, reporter)

	metricNames := []string{
		statcommon.MetricsNameUpstreamRequestTotal,
		statcommon.MetricsNameUpstreamRequestSuccess,
		statcommon.MetricsNameUpstreamRequestTimeout,
		statcommon.MetricsNameUpstreamRequestMaxTimeout,
	}
	for _, metricName := range metricNames {
		assert.Len(t, samples[metricName], 5, "%s 应按服务、实例类型和 Tool 拆成 5 条序列", metricName)
		// 逐个样本确认标签键真实存在，非 MCP 样本的值为空串，Tool 名不进入 callee_method
		for _, sample := range samples[metricName] {
			value, ok := sample.labels[statcommon.CalleeTool]
			assert.True(t, ok, "%s 样本缺少 callee_tool 标签键: %v", metricName, sample.labels)
			assert.Equal(t, testCalleeMethod, sample.labels[statcommon.CalleeMethod])
			if sample.labels[statcommon.CalleeInstanceType] != string(model.InstanceTypeMCP) {
				assert.Equal(t, "", value, "%s 的非 MCP 样本 callee_tool 应为空串", metricName)
			}
		}
	}

	for _, test := range []struct {
		name         string
		service      string
		instanceType string
		tool         string
		total        float64
		success      float64
		avgDelay     float64
		maxDelay     float64
	}{
		{"mcp search", "search-mcp", string(model.InstanceTypeMCP), "search", 2, 2, 20, 30},
		{"mcp lookup", "search-mcp", string(model.InstanceTypeMCP), "lookup", 1, 1, 50, 50},
		{"other service same tool", "other-mcp", string(model.InstanceTypeMCP), "search", 1, 1, 70, 70},
		{"a2a empty tool", "agent-svc", string(model.InstanceTypeA2A), "", 1, 1, 90, 90},
		{"microservice empty tool", "order-svc", string(model.InstanceTypeMicroservice), "", 1, 1, 110, 110},
	} {
		t.Run(test.name, func(t *testing.T) {
			total := findSample(t, samples, statcommon.MetricsNameUpstreamRequestTotal,
				test.service, test.instanceType, test.tool)
			success := findSample(t, samples, statcommon.MetricsNameUpstreamRequestSuccess,
				test.service, test.instanceType, test.tool)
			avgDelay := findSample(t, samples, statcommon.MetricsNameUpstreamRequestTimeout,
				test.service, test.instanceType, test.tool)
			maxDelay := findSample(t, samples, statcommon.MetricsNameUpstreamRequestMaxTimeout,
				test.service, test.instanceType, test.tool)
			assert.Equal(t, test.total, total.value, "调用量")
			assert.Equal(t, test.success, success.value, "成功量")
			assert.Equal(t, test.avgDelay, avgDelay.value, "平均耗时")
			assert.Equal(t, test.maxDelay, maxDelay.value, "最大耗时")
		})
	}
}
