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
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin"
	statcommon "github.com/polarismesh/polaris-go/plugin/metrics/common"
)

const testCalleeMethod = "tools/call"

const (
	testSDKContextID      = "sdk-1"
	testPushGateway       = "http://pushgateway.test"
	testLegacyPushPath    = "/metrics/job/polaris-client/instance/" + testSDKContextID
	testMCPPushPath       = "/metrics/job/polaris-client/callee_instance_type/mcp"
	testLegacyMCPPushPath = testLegacyPushPath + "/callee_instance_type/mcp"
	testAgentPushPath     = "/metrics/job/polaris-client/callee_instance_type/agent"
	testLegacyA2APushPath = testLegacyPushPath + "/callee_instance_type/a2a"
)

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
		registry:                prometheus.NewRegistry(),
		metricVecCaches:         map[string]*prometheus.GaugeVec{},
		insCollector:            statcommon.NewStatInfoRevisionCollector(),
		rateLimitCollector:      statcommon.NewStatInfoRevisionCollector(),
		circuitBreakerCollector: statcommon.NewStatInfoStatefulCollector(),
		clientIP:                "127.0.0.1",
	}
	require.NoError(t, reporter.initServiceCallGroups())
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

// report 走与 ReportStat 相同的标签转换，按实例类型写入对应分组的 collector。
func report(reporter *PrometheusReporter, results ...*model.ServiceCallResult) {
	for _, result := range results {
		labels := statcommon.ConvertInsGaugeToLabels(result, reporter.clientIP)
		group := reporter.serviceCallGroupFor(result.GetInstanceType())
		group.insCollector.CollectStatInfo(result, labels, statcommon.ServiceCallStrategy,
			statcommon.ServiceCallLabelOrder)
	}
}

type exportedSample struct {
	labels map[string]string
	value  float64
}

func gatherSamples(t *testing.T, gatherer prometheus.Gatherer) map[string][]exportedSample {
	t.Helper()
	families, err := gatherer.Gather()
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
	report(reporter,
		newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", 10*time.Millisecond),
		newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", 30*time.Millisecond),
		newSuccessCall("search-mcp", model.InstanceTypeMCP, "lookup", 50*time.Millisecond),
		// 另一服务的同名 Tool 独立成序列
		newSuccessCall("other-mcp", model.InstanceTypeMCP, "search", 70*time.Millisecond),
		newSuccessCall("agent-svc", model.InstanceTypeA2A, "", 90*time.Millisecond),
		newSuccessCall("order-svc", model.InstanceTypeMicroservice, "", 110*time.Millisecond),
	)
	reporter.publishServiceCallGroups()
	samples := gatherSamples(t, reporter.gatherer())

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

// TestServiceCallGroupsIsolateInstanceTypes 验证各实例类型分组只包含本类型的序列，合并 gatherer 包含全部。
func TestServiceCallGroupsIsolateInstanceTypes(t *testing.T) {
	reporter := newServiceCallReporter(t)
	report(reporter,
		newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", 10*time.Millisecond),
		newSuccessCall("agent-svc", model.InstanceTypeA2A, "", 20*time.Millisecond),
		newSuccessCall("order-svc", model.InstanceTypeMicroservice, "", 30*time.Millisecond),
	)
	reporter.publishServiceCallGroups()

	for _, test := range []struct {
		name         string
		instanceType model.InstanceType
		service      string
	}{
		{"mcp", model.InstanceTypeMCP, "search-mcp"},
		{"a2a", model.InstanceTypeA2A, "agent-svc"},
		{"microservice", model.InstanceTypeMicroservice, "order-svc"},
	} {
		t.Run(test.name, func(t *testing.T) {
			group := reporter.serviceCallGroupFor(test.instanceType)
			samples := gatherSamples(t, group.registry)
			require.Len(t, samples[statcommon.MetricsNameUpstreamRequestTotal], 1)
			sample := samples[statcommon.MetricsNameUpstreamRequestTotal][0]
			assert.Equal(t, test.service, sample.labels[statcommon.CalleeService])
			assert.Equal(t, string(test.instanceType), sample.labels[statcommon.CalleeInstanceType])
		})
	}

	merged := gatherSamples(t, reporter.gatherer())
	assert.Len(t, merged[statcommon.MetricsNameUpstreamRequestTotal], 3)
}

type pushRequest struct {
	method string
	path   string
	body   []byte
}

// fakePushClient 记录推送请求并按路径返回预设状态码，不依赖真实端口。
type fakePushClient struct {
	mu       sync.Mutex
	requests []pushRequest
	status   map[string]int
	onPush   func()
}

// Do 实现 push.HTTPDoer。
func (c *fakePushClient) Do(req *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	c.mu.Lock()
	c.requests = append(c.requests, pushRequest{method: req.Method, path: canonicalLegacyTestPath(req.URL.Path), body: body})
	c.mu.Unlock()
	if c.onPush != nil {
		c.onPush()
	}
	status := http.StatusAccepted
	if code, ok := c.status[canonicalLegacyTestPath(req.URL.Path)]; ok {
		status = code
	}
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(bytes.NewReader(nil)),
		Header:     make(http.Header),
	}, nil
}

// Grouping labels may appear in either order in the Prometheus client URL.
func canonicalLegacyTestPath(path string) string {
	for _, typ := range []string{"mcp", "a2a"} {
		prefix := "/metrics/job/polaris-client/callee_instance_type/" + typ
		prefix += "/instance/"
		if strings.HasPrefix(path, prefix) {
			return "/metrics/job/polaris-client/instance/" + strings.TrimPrefix(path, prefix) + "/callee_instance_type/" + typ
		}
	}
	return path
}

func (c *fakePushClient) snapshot() []pushRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]pushRequest(nil), c.requests...)
}

func (c *fakePushClient) countByPath(path string) int {
	count := 0
	for _, req := range c.snapshot() {
		if req.path == path {
			count++
		}
	}
	return count
}

// newPushAction 构造 Push action 并把 pusher 的 HTTP 客户端换成假客户端。
func newPushAction(t *testing.T, reporter *PrometheusReporter, client *fakePushClient,
	byInstanceType bool) *PushAction {
	t.Helper()
	action := &PushAction{
		initCtx:  &plugin.InitContext{SDKContextID: testSDKContextID},
		reporter: reporter,
		cfg:      &Config{Type: _metricsPush, Address: testPushGateway, PushByInstanceType: byInstanceType},
	}
	action.buildPushers(testPushGateway)
	return useFakePushClient(action, client)
}

func useFakePushClient(action *PushAction, client *fakePushClient) *PushAction {
	if action.pusher != nil {
		action.pusher.Client(client)
	}
	for _, tp := range action.typePushers {
		tp.pusher.Client(client)
	}
	return action
}

func findTypePusher(t *testing.T, action *PushAction, instanceType model.InstanceType) *typePusher {
	t.Helper()
	for _, tp := range action.typePushers {
		if tp.instanceType == instanceType {
			return tp
		}
	}
	t.Fatalf("未找到 %s 的 typePusher", instanceType)
	return nil
}

func reportAllTypes(reporter *PrometheusReporter) {
	report(reporter,
		newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", 10*time.Millisecond),
		newSuccessCall("agent-svc", model.InstanceTypeA2A, "", 20*time.Millisecond),
		newSuccessCall("order-svc", model.InstanceTypeMicroservice, "", 30*time.Millisecond),
	)
}

// TestPushByInstanceTypeGrouping 验证开启拆分后三条推送路径各自只带本类型样本，
// 类型推送的样本上不再携带 callee_instance_type 分组标签。
func TestPushByInstanceTypeGrouping(t *testing.T) {
	reporter := newServiceCallReporter(t)
	reportAllTypes(reporter)
	client := &fakePushClient{}
	action := newPushAction(t, reporter, client, true)
	require.NoError(t, action.push(context.Background()))

	requests := client.snapshot()
	require.Len(t, requests, 3)
	byPath := map[string]pushRequest{}
	for _, req := range requests {
		assert.Equal(t, http.MethodPut, req.method)
		byPath[req.path] = req
	}
	require.Contains(t, byPath, testLegacyPushPath)
	require.Contains(t, byPath, testLegacyMCPPushPath)
	require.Contains(t, byPath, testLegacyA2APushPath)

	mcpBody := string(byPath[testLegacyMCPPushPath].body)
	assert.Contains(t, mcpBody, "search-mcp")
	assert.NotContains(t, mcpBody, "agent-svc")
	assert.NotContains(t, mcpBody, "order-svc")
	assert.NotContains(t, mcpBody, statcommon.CalleeInstanceType)

	agentBody := string(byPath[testLegacyA2APushPath].body)
	assert.Contains(t, agentBody, "agent-svc")
	assert.NotContains(t, agentBody, "search-mcp")
	assert.NotContains(t, agentBody, "order-svc")
	assert.NotContains(t, agentBody, statcommon.CalleeInstanceType)

	legacyBody := string(byPath[testLegacyPushPath].body)
	assert.Contains(t, legacyBody, "order-svc")
	assert.NotContains(t, legacyBody, "search-mcp")
	assert.NotContains(t, legacyBody, "agent-svc")
	assert.Contains(t, legacyBody, statcommon.CalleeInstanceType)

	for _, tp := range action.typePushers {
		assert.False(t, tp.pending, "%s 分组应已推送", tp.instanceType)
		assert.Equal(t, int64(1), tp.group.insCollector.GetCurrentRevision())
	}
}

// TestPushWithoutInstanceTypeGrouping 验证未开启拆分时仍只有一次旧路径推送，包含三种类型。
func TestPushWithoutInstanceTypeGrouping(t *testing.T) {
	reporter := newServiceCallReporter(t)
	reportAllTypes(reporter)
	client := &fakePushClient{}
	action := newPushAction(t, reporter, client, false)
	require.NoError(t, action.push(context.Background()))

	requests := client.snapshot()
	require.Len(t, requests, 1)
	assert.Equal(t, testLegacyPushPath, requests[0].path)
	body := string(requests[0].body)
	assert.Contains(t, body, "search-mcp")
	assert.Contains(t, body, "agent-svc")
	assert.Contains(t, body, "order-svc")
	assert.Contains(t, body, statcommon.CalleeInstanceType)
}

// TestPushByInstanceTypePartialFailure 验证单个类型推送失败时只有它保持 pending，
// 其他分组仍按窗口变化推送，包括首次空闲归零。
func TestPushByInstanceTypePartialFailure(t *testing.T) {
	reporter := newServiceCallReporter(t)
	reportAllTypes(reporter)
	client := &fakePushClient{status: map[string]int{testLegacyMCPPushPath: http.StatusInternalServerError}}
	action := newPushAction(t, reporter, client, true)
	require.Error(t, action.push(context.Background()))
	assert.Equal(t, 1, client.countByPath(testLegacyPushPath))
	assert.Equal(t, 1, client.countByPath(testLegacyA2APushPath))
	assert.Equal(t, 1, client.countByPath(testLegacyMCPPushPath))
	assert.False(t, findTypePusher(t, action, model.InstanceTypeMicroservice).pending)
	assert.False(t, findTypePusher(t, action, model.InstanceTypeA2A).pending)
	assert.True(t, findTypePusher(t, action, model.InstanceTypeMCP).pending)
	assert.Equal(t, int64(1), reporter.serviceCallGroupFor(model.InstanceTypeMicroservice).insCollector.GetCurrentRevision())
	assert.Equal(t, int64(1), reporter.serviceCallGroupFor(model.InstanceTypeA2A).insCollector.GetCurrentRevision())
	assert.Equal(t, int64(1), reporter.serviceCallGroupFor(model.InstanceTypeMCP).insCollector.GetCurrentRevision())

	report(reporter, newSuccessCall("order-svc", model.InstanceTypeMicroservice, "", time.Millisecond))
	require.Error(t, action.push(context.Background()))
	assert.Equal(t, 2, client.countByPath(testLegacyPushPath))
	assert.Equal(t, 2, client.countByPath(testLegacyA2APushPath))
	assert.Equal(t, 2, client.countByPath(testLegacyMCPPushPath))

	delete(client.status, testLegacyMCPPushPath)
	require.NoError(t, action.push(context.Background()))
	assert.Equal(t, 3, client.countByPath(testLegacyMCPPushPath))
	assert.Equal(t, 3, client.countByPath(testLegacyPushPath))
	assert.Equal(t, 2, client.countByPath(testLegacyA2APushPath))
}

// TestPushSkipsEmptyGroups 验证没有样本的分组不产生空推送，revision 同样推进。
func TestPushSkipsEmptyGroups(t *testing.T) {
	reporter := newServiceCallReporter(t)
	report(reporter, newSuccessCall("order-svc", model.InstanceTypeMicroservice, "", 30*time.Millisecond))
	client := &fakePushClient{}
	action := newPushAction(t, reporter, client, true)
	require.NoError(t, action.push(context.Background()))

	requests := client.snapshot()
	require.Len(t, requests, 1)
	assert.Equal(t, testLegacyPushPath, requests[0].path)
	assert.Equal(t, int64(1), reporter.serviceCallGroupFor(model.InstanceTypeMCP).insCollector.GetCurrentRevision())
	assert.Equal(t, int64(1), reporter.serviceCallGroupFor(model.InstanceTypeA2A).insCollector.GetCurrentRevision())
}

// TestPushByInstanceTypeSyncsIdleAndDeletion 验证已发布分组在首次空闲时归零，
// 连续空闲不重复推送，序列删除时再同步一次，从未有样本的分组仍然跳过。
func TestPushByInstanceTypeSyncsIdleAndDeletion(t *testing.T) {
	reporter := newServiceCallReporter(t)
	report(reporter, newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", 10*time.Millisecond))
	client := &fakePushClient{}
	action := newPushAction(t, reporter, client, true)

	require.NoError(t, action.push(context.Background()))
	require.NoError(t, action.push(context.Background()))
	require.NoError(t, action.push(context.Background()))
	require.NoError(t, action.push(context.Background()))

	requests := client.snapshot()
	require.Len(t, requests, 3)
	for _, request := range requests {
		assert.Equal(t, testLegacyMCPPushPath, request.path)
	}
	total := statcommon.MetricsNameUpstreamRequestTotal
	assert.Equal(t, float64(1), legacyPushValues(t, requests[0].body)[total])
	assert.Equal(t, float64(0), legacyPushValues(t, requests[1].body)[total])
	assert.Empty(t, legacyPushValues(t, requests[2].body), "序列删除后的 PUT 不应携带旧指标")
}

func TestPushByInstanceTypeReportsEachWindow(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			reporter := newV2Reporter(t, _metricsPush)
			reporter.cfg.ReportVersion = version
			if version == 1 {
				reporter.v2Collector = nil
			}
			client := &fakePushClient{}
			action := &PushAction{
				initCtx:  &plugin.InitContext{SDKContextID: testSDKContextID},
				reporter: reporter,
				cfg:      reporter.cfg,
			}
			action.cfg.PushByInstanceType = true
			if version == 2 {
				action.v2 = newV2PushManager(reporter, testSDKContextID)
			}
			action.buildPushers(testPushGateway)
			useFakePushClient(action, client)
			for _, delays := range [][]time.Duration{nil, {10 * time.Millisecond, 30 * time.Millisecond}, {5 * time.Millisecond}} {
				for _, delay := range delays {
					require.NoError(t, reporter.ReportStat(model.ServiceStat,
						newSuccessCall("order-svc", model.InstanceTypeMicroservice, "", delay)))
				}
				require.NoError(t, action.push(context.Background()))
			}

			requests := client.snapshot()
			require.Len(t, requests, 2)
			for i, want := range []struct{ total, avg, max float64 }{{2, 20, 30}, {1, 5, 5}} {
				assert.Equal(t, testLegacyPushPath, requests[i].path)
				values := legacyPushValues(t, requests[i].body)
				assert.Equal(t, want.total, values[statcommon.MetricsNameUpstreamRequestTotal])
				assert.Equal(t, want.avg, values[statcommon.MetricsNameUpstreamRequestTimeout])
				assert.Equal(t, want.max, values[statcommon.MetricsNameUpstreamRequestMaxTimeout])
			}
		})
	}
}

func TestLegacyPushRetainsCallsArrivingInFlight(t *testing.T) {
	for _, split := range []bool{false, true} {
		t.Run(fmt.Sprintf("split=%t", split), func(t *testing.T) {
			reporter := newServiceCallReporter(t)
			call := newSuccessCall("order-svc", model.InstanceTypeMicroservice, "", time.Millisecond)
			report(reporter, call)
			client := &fakePushClient{status: map[string]int{testLegacyPushPath: http.StatusServiceUnavailable}}
			client.onPush = func() {
				report(reporter, call, call)
				client.onPush = nil
			}
			action := newPushAction(t, reporter, client, split)

			require.Error(t, action.push(context.Background()))
			delete(client.status, testLegacyPushPath)
			require.NoError(t, action.push(context.Background()))
			require.NoError(t, action.push(context.Background()))

			requests := client.snapshot()
			require.Len(t, requests, 3)
			assert.Equal(t, requests[0].body, requests[1].body)
			total := statcommon.MetricsNameUpstreamRequestTotal
			assert.Equal(t, float64(1), legacyPushValues(t, requests[0].body)[total])
			assert.Equal(t, float64(2), legacyPushValues(t, requests[2].body)[total])
		})
	}
}

func TestLegacySplitPushSealsAllGroupsBeforeSending(t *testing.T) {
	reporter := newServiceCallReporter(t)
	reportAllTypes(reporter)
	client := &fakePushClient{}
	client.onPush = func() {
		report(reporter, newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond))
		client.onPush = nil
	}
	action := newPushAction(t, reporter, client, true)
	require.NoError(t, action.push(context.Background()))
	require.NoError(t, action.push(context.Background()))

	requests := client.snapshot()
	require.Len(t, requests, 6)
	for _, request := range []pushRequest{requests[1], requests[4]} {
		assert.Equal(t, testLegacyMCPPushPath, request.path)
		assert.Equal(t, float64(1), legacyPushValues(t, request.body)[statcommon.MetricsNameUpstreamRequestTotal])
	}
	total := statcommon.MetricsNameUpstreamRequestTotal
	assert.Equal(t, testLegacyPushPath, requests[3].path)
	assert.Equal(t, float64(0), legacyPushValues(t, requests[3].body)[total])
	assert.Equal(t, testLegacyA2APushPath, requests[5].path)
	assert.Equal(t, float64(0), legacyPushValues(t, requests[5].body)[total])
}

func legacyPushValues(t *testing.T, body []byte) map[string]float64 {
	t.Helper()
	decoder := expfmt.NewDecoder(bytes.NewReader(body), expfmt.FmtProtoDelim)
	values := map[string]float64{}
	for {
		var family dto.MetricFamily
		if err := decoder.Decode(&family); err == io.EOF {
			return values
		} else {
			require.NoError(t, err)
		}
		require.Len(t, family.GetMetric(), 1)
		values[family.GetName()] = family.GetMetric()[0].GetGauge().GetValue()
	}
}
