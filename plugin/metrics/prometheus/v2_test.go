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
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/expfmt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	polarislog "github.com/polarismesh/polaris-go/pkg/log"
	"github.com/polarismesh/polaris-go/pkg/model"
	statcommon "github.com/polarismesh/polaris-go/plugin/metrics/common"
)

type v2NoopLogger struct{}

func (v2NoopLogger) Tracef(string, ...interface{}) {}
func (v2NoopLogger) Debugf(string, ...interface{}) {}
func (v2NoopLogger) Infof(string, ...interface{})  {}
func (v2NoopLogger) Warnf(string, ...interface{})  {}
func (v2NoopLogger) Errorf(string, ...interface{}) {}
func (v2NoopLogger) Fatalf(string, ...interface{}) {}
func (v2NoopLogger) IsLevelEnabled(int) bool       { return false }
func (v2NoopLogger) SetLogLevel(int) error         { return nil }

func newV2Reporter(t *testing.T, mode string) *PrometheusReporter {
	t.Helper()
	previousLogger := polarislog.GetStatReportLogger()
	polarislog.SetStatReportLogger(v2NoopLogger{})
	t.Cleanup(func() { polarislog.SetStatReportLogger(previousLogger) })
	reporter := &PrometheusReporter{
		registry:                prometheus.NewRegistry(),
		metricVecCaches:         map[string]*prometheus.GaugeVec{},
		insCollector:            statcommon.NewStatInfoRevisionCollector(),
		rateLimitCollector:      statcommon.NewStatInfoRevisionCollector(),
		circuitBreakerCollector: statcommon.NewStatInfoStatefulCollector(),
		clientIP:                "127.0.0.1",
		cfg:                     &Config{Type: mode, ReportVersion: 2},
		logCtx:                  &polarislog.ContextLogger{},
	}
	reporter.logCtx.Init()
	require.NoError(t, reporter.initServiceCallGroups())
	require.NoError(t, reporter.initV2())
	// 避免 ReportStat 启动真实 Pull/Push action。
	reporter.once.Do(func() {})
	return reporter
}

func newV2Call(service string, instanceType model.InstanceType, tool string, retStatus model.RetStatus,
	retCode, httpStatus int, delay time.Duration, completedAt time.Time) *model.ServiceCallResult {
	code := int32(retCode)
	return &model.ServiceCallResult{
		CalledInstance: &testInstance{service: service},
		Method:         testCalleeMethod,
		ToolName:       tool,
		RetStatus:      retStatus,
		RetCode:        &code,
		HTTPStatus:     httpStatus,
		Delay:          &delay,
		InstanceType:   instanceType,
		CompletedAt:    completedAt,
	}
}

func TestV2PullExportsSevenMetricsAndClearsMissingSeries(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPull)
	completedAt := time.Date(2026, 12, 11, 9, 30, 10, 0, time.UTC)
	for _, result := range []*model.ServiceCallResult{
		newV2Call("search-mcp", model.InstanceTypeMCP, "search", model.RetFail, -1, 403,
			250*time.Microsecond, completedAt),
		newV2Call("search-mcp", model.InstanceTypeMCP, "search", model.RetFail, -1, 503,
			750*time.Microsecond, completedAt),
	} {
		labels := statcommon.ConvertInsGaugeToLabels(result, reporter.clientIP)
		reporter.v2Collector.Observe(result, labels, reporter.v2Partition(result))
	}
	reporter.applyV2Pull()

	samples := gatherSamples(t, reporter.gatherer())
	for _, metricName := range statcommon.V2ServiceCallMetricNames {
		sample := findSample(t, samples, metricName, "search-mcp", string(model.InstanceTypeMCP), "search")
		_, ok := sample.labels[statcommon.CalleeTool]
		require.True(t, ok, "%s 样本缺少 callee_tool 标签键", metricName)
		assert.Equal(t, string(model.InstanceTypeMCP), sample.labels[statcommon.CalleeInstanceType])
	}
	assert.Equal(t, float64(2), findSample(t, samples, statcommon.MetricsNameUpstreamRequestTotal,
		"search-mcp", string(model.InstanceTypeMCP), "search").value)
	assert.Equal(t, float64(0), findSample(t, samples, statcommon.MetricsNameUpstreamRequestSuccess,
		"search-mcp", string(model.InstanceTypeMCP), "search").value)
	assert.Equal(t, float64(1), findSample(t, samples, statcommon.MetricsNameUpstreamRequest4xx,
		"search-mcp", string(model.InstanceTypeMCP), "search").value)
	assert.Equal(t, float64(1), findSample(t, samples, statcommon.MetricsNameUpstreamRequest5xx,
		"search-mcp", string(model.InstanceTypeMCP), "search").value)
	assert.InDelta(t, 1.0, findSample(t, samples, statcommon.MetricsNameUpstreamRequestTimeout,
		"search-mcp", string(model.InstanceTypeMCP), "search").value, 1e-9)
	assert.InDelta(t, 0.75, findSample(t, samples, statcommon.MetricsNameUpstreamRequestMaxTimeout,
		"search-mcp", string(model.InstanceTypeMCP), "search").value, 1e-9)
	assert.InDelta(t, 0.25, findSample(t, samples, statcommon.MetricsNameUpstreamRequestMinTimeout,
		"search-mcp", string(model.InstanceTypeMCP), "search").value, 1e-9)

	// 下一周期没有调用时删除旧序列，不保留空闲 0。
	reporter.applyV2Pull()
	samples = gatherSamples(t, reporter.gatherer())
	for _, metricName := range statcommon.V2ServiceCallMetricNames {
		assert.Empty(t, samples[metricName], "%s 应清理上一周期序列", metricName)
	}
}

type v2PushRequest struct {
	path    string
	headers http.Header
	body    []byte
}

type v2PushReceiver struct {
	mutex    sync.Mutex
	requests []v2PushRequest
	status   map[string][]int
}

func (r *v2PushReceiver) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	body, _ := io.ReadAll(request.Body)
	r.mutex.Lock()
	r.requests = append(r.requests, v2PushRequest{
		path: request.URL.Path, headers: request.Header.Clone(), body: body,
	})
	statuses := r.status[request.URL.Path]
	status := http.StatusAccepted
	if len(statuses) > 0 {
		status = statuses[0]
		r.status[request.URL.Path] = statuses[1:]
	}
	r.mutex.Unlock()
	writer.WriteHeader(status)
}

func (r *v2PushReceiver) snapshot() []v2PushRequest {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	return append([]v2PushRequest(nil), r.requests...)
}

func parseV2Body(t *testing.T, body []byte) map[string][]exportedSample {
	t.Helper()
	var parser expfmt.TextParser
	families, err := parser.TextToMetricFamilies(bytes.NewReader(body))
	require.NoError(t, err)
	samples := map[string][]exportedSample{}
	for name, family := range families {
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, pair := range metric.GetLabel() {
				labels[pair.GetName()] = pair.GetValue()
			}
			samples[name] = append(samples[name], exportedSample{labels: labels, value: metric.GetGauge().GetValue()})
		}
	}
	return samples
}

func TestV2PushSeparatesTypesAndKeepsBatchMetadata(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPush)
	completedAt := time.Date(2026, 12, 11, 9, 30, 10, 0, time.UTC)
	require.NoError(t, reporter.ReportStat(model.ServiceStat,
		newV2Call("search-mcp", model.InstanceTypeMCP, "search", model.RetSuccess, 0, 200,
			10*time.Millisecond, completedAt)))
	require.NoError(t, reporter.ReportStat(model.ServiceStat,
		newV2Call("agent-svc", model.InstanceTypeA2A, "", model.RetFail, -1, 503,
			20*time.Millisecond, completedAt)))
	require.NoError(t, reporter.ReportStat(model.ServiceStat,
		newV2Call("order-svc", model.InstanceTypeMicroservice, "", model.RetSuccess, 0, 200,
			30*time.Millisecond, completedAt)))

	receiver := &v2PushReceiver{}
	server := httptest.NewServer(receiver)
	t.Cleanup(server.Close)
	manager := newV2PushManager(reporter, testSDKContextID)
	manager.setAddress(server.URL)
	manager.tick()

	requests := receiver.snapshot()
	require.Len(t, requests, 2, "MCP 和 Agent 各一个 v2 批次，普通微服务不进入 v2")
	byPath := map[string]v2PushRequest{}
	for _, request := range requests {
		byPath[request.path] = request
		assert.Equal(t, "2", request.headers.Get(v2HeaderVersion))
		assert.Equal(t, testSDKContextID, request.headers.Get(v2HeaderSDKContextID))
		assert.NotEmpty(t, request.headers.Get(v2HeaderBatchID))
		assert.Equal(t, strconv.FormatInt(completedAt.UTC().Truncate(time.Minute).Unix(), 10),
			request.headers.Get(v2HeaderCompletedMinute))
		assert.Contains(t, string(request.body), "# TYPE upstream_rq_total gauge")
	}
	require.Contains(t, byPath, testMCPPushPath)
	require.Contains(t, byPath, testAgentPushPath)

	mcpSamples := parseV2Body(t, byPath[testMCPPushPath].body)
	require.Len(t, mcpSamples[statcommon.MetricsNameUpstreamRequestTotal], 1)
	for _, metricName := range statcommon.V2ServiceCallMetricNames {
		require.Len(t, mcpSamples[metricName], 1, metricName)
		sample := mcpSamples[metricName][0]
		assert.Equal(t, "search", sample.labels[statcommon.CalleeTool])
		assert.NotContains(t, sample.labels, statcommon.CalleeInstanceType)
		assert.NotContains(t, sample.labels, statcommon.MetricNameLabel)
	}
	assert.Equal(t, float64(1), mcpSamples[statcommon.MetricsNameUpstreamRequestTotal][0].value)
	assert.Equal(t, float64(0), mcpSamples[statcommon.MetricsNameUpstreamRequest4xx][0].value)
	assert.Equal(t, float64(0), mcpSamples[statcommon.MetricsNameUpstreamRequest5xx][0].value)

	agentSamples := parseV2Body(t, byPath[testAgentPushPath].body)
	assert.Equal(t, float64(1), agentSamples[statcommon.MetricsNameUpstreamRequest5xx][0].value)
	assert.Equal(t, "", agentSamples[statcommon.MetricsNameUpstreamRequestTotal][0].labels[statcommon.CalleeTool])

	// 普通微服务仍进入 v1 collector。
	reporter.aggregateServiceCallGroups()
	legacy := gatherSamples(t, reporter.serviceCallGroupFor(model.InstanceTypeMicroservice).registry)
	require.Len(t, legacy[statcommon.MetricsNameUpstreamRequestTotal], 1)
	assert.Equal(t, "order-svc", legacy[statcommon.MetricsNameUpstreamRequestTotal][0].labels[statcommon.CalleeService])
}

func TestV2PushRetriesSameBatch(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPush)
	completedAt := time.Date(2026, 12, 11, 9, 30, 10, 0, time.UTC)
	require.NoError(t, reporter.ReportStat(model.ServiceStat,
		newV2Call("search-mcp", model.InstanceTypeMCP, "search", model.RetSuccess, 0, 200,
			10*time.Millisecond, completedAt)))

	receiver := &v2PushReceiver{status: map[string][]int{
		testMCPPushPath: {http.StatusInternalServerError, http.StatusAccepted},
	}}
	server := httptest.NewServer(receiver)
	t.Cleanup(server.Close)
	manager := newV2PushManager(reporter, testSDKContextID)
	manager.setAddress(server.URL)
	manager.tick()
	require.False(t, manager.sendDue(context.Background(), time.Now(), false), "退避期内不应立即重试")

	requests := receiver.snapshot()
	require.Len(t, requests, 1)
	require.True(t, manager.sendDue(context.Background(), time.Now().Add(2*time.Second), false))
	requests = receiver.snapshot()
	require.Len(t, requests, 2)
	assert.Equal(t, requests[0].path, requests[1].path)
	assert.Equal(t, requests[0].headers.Get(v2HeaderBatchID), requests[1].headers.Get(v2HeaderBatchID))
	assert.Equal(t, requests[0].headers.Get(v2HeaderCompletedMinute), requests[1].headers.Get(v2HeaderCompletedMinute))
	assert.Equal(t, requests[0].body, requests[1].body)
}

func TestV2PushHonorsCanceledContext(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPush)
	require.NoError(t, reporter.ReportStat(model.ServiceStat,
		newV2Call("search-mcp", model.InstanceTypeMCP, "search", model.RetSuccess, 0, 200,
			10*time.Millisecond, time.Now())))
	receiver := &v2PushReceiver{}
	server := httptest.NewServer(receiver)
	t.Cleanup(server.Close)
	manager := newV2PushManager(reporter, testSDKContextID)
	manager.setAddress(server.URL)
	manager.seal()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.False(t, manager.sendDue(ctx, time.Now(), false))
	assert.Empty(t, receiver.snapshot(), "已取消的关闭流程不得再发请求")
}

func TestConfigVerifyReportVersion(t *testing.T) {
	require.NoError(t, (&Config{ReportVersion: 1}).Verify())
	require.NoError(t, (&Config{ReportVersion: 2}).Verify())
	require.Error(t, (&Config{ReportVersion: 3}).Verify())
}
