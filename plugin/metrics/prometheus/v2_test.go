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
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/expfmt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	polarisconfig "github.com/polarismesh/polaris-go/pkg/config"
	polarislog "github.com/polarismesh/polaris-go/pkg/log"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin"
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
		cfg: &Config{
			Type: mode, ReportVersion: 2,
		},
		logCtx: &polarislog.ContextLogger{},
	}
	reporter.logCtx.Init()
	require.NoError(t, reporter.initServiceCallGroups())
	require.NoError(t, initSampleMapping(reporter.registry, reporter.metricVecCaches,
		statcommon.RateLimitStrategy, statcommon.RateLimitLabelOrder))
	require.NoError(t, initSampleMapping(reporter.registry, reporter.metricVecCaches,
		statcommon.CircuitBreakerStrategy, statcommon.CircuitBreakerLabelOrder))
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

func TestV2PullWindowIDChangesForIdenticalWindows(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPull)
	result := newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond)
	labels := statcommon.ConvertInsGaugeToLabels(result, reporter.clientIP)
	var windowIDs, bodies []string
	for i := 0; i < 2; i++ {
		reporter.v2Collector.Observe(result, labels, reporter.v2Partition(result))
		reporter.applyV2Pull()
		recorder := httptest.NewRecorder()
		(&publishedMetricsHandler{reporter: reporter}).ServeHTTP(
			recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		require.Equal(t, http.StatusOK, recorder.Code)
		windowIDs = append(windowIDs, recorder.Header().Get(v2PullWindowIDHeader))
		bodies = append(bodies, recorder.Body.String())
	}
	require.NotEmpty(t, windowIDs[0])
	require.NotEqual(t, windowIDs[0], windowIDs[1])
	require.Equal(t, bodies[0], bodies[1])
}

func TestV2PullContinuesAfterInvalidLabels(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPull)
	reportCall := func(service, tool string) {
		t.Helper()
		result := newSuccessCall(service, model.InstanceTypeMCP, tool, time.Millisecond)
		labels := statcommon.ConvertInsGaugeToLabels(result, reporter.clientIP)
		reporter.v2Collector.Observe(result, labels, reporter.v2Partition(result))
	}
	reportCall("expired", "search")
	reporter.applyV2Pull()

	reportCall("a-invalid", "\xff")
	reportCall("b-valid", "search")
	require.NotPanics(t, reporter.applyV2Pull)
	samples := gatherSamples(t, reporter.gatherer())
	for _, name := range statcommon.V2ServiceCallMetricNames {
		require.Len(t, samples[name], 1)
		assert.Equal(t, "b-valid", samples[name][0].labels[statcommon.CalleeService])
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
	manager.seal()
	for _, instanceType := range v2PushTypes {
		assert.True(t, manager.sendDue(context.Background(), instanceType, time.Now()).IsZero())
	}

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
	reporter.publishServiceCallGroups()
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
	manager.seal()
	retryAt := manager.sendDue(context.Background(), model.InstanceTypeMCP, time.Now())
	require.False(t, retryAt.IsZero())
	assert.Equal(t, retryAt, manager.sendDue(context.Background(), model.InstanceTypeMCP, retryAt.Add(-time.Millisecond)))

	requests := receiver.snapshot()
	require.Len(t, requests, 1)
	require.True(t, manager.sendDue(context.Background(), model.InstanceTypeMCP, retryAt).IsZero())
	requests = receiver.snapshot()
	require.Len(t, requests, 2)
	assert.Equal(t, requests[0].path, requests[1].path)
	assert.Equal(t, requests[0].headers.Get(v2HeaderBatchID), requests[1].headers.Get(v2HeaderBatchID))
	assert.Equal(t, requests[0].headers.Get(v2HeaderCompletedMinute), requests[1].headers.Get(v2HeaderCompletedMinute))
	assert.Equal(t, requests[0].body, requests[1].body)
}

type v2BatchKey struct {
	sdkContextID string
	instanceType string
	batchID      string
}

type v2BatchRecord struct {
	minute int64
	body   []byte
}

// v2BatchIdentityReceiver 按 SDKContextID、实例类型和批次号记录批次，并在同键
// 内容变化时返回冲突，用于验证 SDK 重试时保持批次身份和正文不变。
type v2BatchIdentityReceiver struct {
	mutex     sync.Mutex
	batches   map[v2BatchKey]v2BatchRecord
	order     []v2BatchKey
	loseFirst bool
	conflicts int
}

func (r *v2BatchIdentityReceiver) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	body, _ := io.ReadAll(request.Body)
	instanceType := strings.TrimPrefix(request.URL.Path, v2PushPathPrefix)
	minute, minuteErr := strconv.ParseInt(request.Header.Get(v2HeaderCompletedMinute), 10, 64)
	key := v2BatchKey{
		sdkContextID: request.Header.Get(v2HeaderSDKContextID),
		instanceType: instanceType,
		batchID:      request.Header.Get(v2HeaderBatchID),
	}
	status := http.StatusAccepted
	if instanceType == request.URL.Path || request.Header.Get(v2HeaderVersion) != "2" ||
		key.sdkContextID == "" || key.batchID == "" || minuteErr != nil {
		status = http.StatusBadRequest
	} else {
		r.mutex.Lock()
		if r.batches == nil {
			r.batches = make(map[v2BatchKey]v2BatchRecord)
		}
		if existing, ok := r.batches[key]; ok {
			if existing.minute != minute || !bytes.Equal(existing.body, body) {
				r.conflicts++
				status = http.StatusConflict
			}
		} else {
			r.batches[key] = v2BatchRecord{minute: minute, body: body}
			r.order = append(r.order, key)
			if r.loseFirst {
				r.loseFirst = false
				status = http.StatusInternalServerError
			}
		}
		r.mutex.Unlock()
	}
	writer.WriteHeader(status)
}

func TestV2PushRetryKeepsBatchIdentityAcrossSDKsAndMinutes(t *testing.T) {
	ctx := context.Background()
	minute1 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	minute2 := minute1.Add(time.Minute)
	receiver := &v2BatchIdentityReceiver{loseFirst: true}
	server := httptest.NewServer(receiver)
	t.Cleanup(server.Close)

	reporterA := newV2Reporter(t, _metricsPush)
	managerA := newV2PushManager(reporterA, "sdk-a")
	managerA.setAddress(server.URL)
	reporterB := newV2Reporter(t, _metricsPush)
	managerB := newV2PushManager(reporterB, "sdk-b")
	managerB.setAddress(server.URL)

	require.NoError(t, reporterA.ReportStat(model.ServiceStat,
		newV2Call("search-mcp", model.InstanceTypeMCP, "search", model.RetSuccess, 0, 200,
			10*time.Millisecond, minute1)))
	managerA.seal()
	retryAt := managerA.sendDue(ctx, model.InstanceTypeMCP, time.Now())
	require.False(t, retryAt.IsZero(), "接收端已落盘但响应丢失时 SDK 应保留批次")

	require.NoError(t, reporterB.ReportStat(model.ServiceStat,
		newV2Call("search-mcp", model.InstanceTypeMCP, "search", model.RetSuccess, 0, 200,
			20*time.Millisecond, minute1)))
	managerB.seal()
	require.True(t, managerB.sendDue(ctx, model.InstanceTypeMCP, time.Now()).IsZero())

	// 同一 SDK 在同一分钟产生第二个批次，并同时产生下一分钟批次。
	require.NoError(t, reporterA.ReportStat(model.ServiceStat,
		newV2Call("search-mcp", model.InstanceTypeMCP, "search", model.RetSuccess, 0, 200,
			30*time.Millisecond, minute1)))
	require.NoError(t, reporterA.ReportStat(model.ServiceStat,
		newV2Call("search-mcp", model.InstanceTypeMCP, "search", model.RetSuccess, 0, 200,
			40*time.Millisecond, minute2)))
	managerA.seal()
	require.True(t, managerA.sendDue(ctx, model.InstanceTypeMCP, retryAt).IsZero())

	receiver.mutex.Lock()
	require.Len(t, receiver.batches, 4, "跨 SDK、跨分钟和同分钟多批次都应独立保留")
	require.Zero(t, receiver.conflicts)
	totals := make(map[string]float64, 3)
	for _, key := range receiver.order {
		record := receiver.batches[key]
		for _, sample := range parseV2Body(t, record.body)[statcommon.MetricsNameUpstreamRequestTotal] {
			bucket := fmt.Sprintf("%s/%d", key.sdkContextID, record.minute)
			totals[bucket] += sample.value
		}
	}
	firstKey := receiver.order[0]
	first := receiver.batches[firstKey]
	receiver.mutex.Unlock()

	assert.Equal(t, map[string]float64{
		fmt.Sprintf("sdk-a/%d", minute1.Unix()): 2,
		fmt.Sprintf("sdk-a/%d", minute2.Unix()): 1,
		fmt.Sprintf("sdk-b/%d", minute1.Unix()): 1,
	}, totals, "重试必须保持原批次身份，接收端按批次键记录后不得重复累计")

	request, err := http.NewRequest(http.MethodPut,
		server.URL+v2PushPathPrefix+firstKey.instanceType, bytes.NewReader([]byte("changed")))
	require.NoError(t, err)
	request.Header.Set(v2HeaderVersion, "2")
	request.Header.Set(v2HeaderSDKContextID, firstKey.sdkContextID)
	request.Header.Set(v2HeaderBatchID, firstKey.batchID)
	request.Header.Set(v2HeaderCompletedMinute, strconv.FormatInt(first.minute, 10))
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	assert.Equal(t, http.StatusConflict, response.StatusCode)

	receiver.mutex.Lock()
	defer receiver.mutex.Unlock()
	assert.Equal(t, 1, receiver.conflicts)
	assert.Equal(t, first.body, receiver.batches[firstKey].body, "冲突批次不得覆盖已接收内容")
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
	manager.sendDue(ctx, model.InstanceTypeMCP, time.Now())
	assert.Empty(t, receiver.snapshot(), "已取消的关闭流程不得再发请求")
	assert.Equal(t, 1, manager.queueDepth(model.InstanceTypeMCP))
}

func TestV2PushUsesBasePathAndDoesNotFollowRedirect(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPush)
	require.NoError(t, reporter.ReportStat(model.ServiceStat,
		newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond)))

	requests := make(chan pushRequest, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- pushRequest{method: r.Method, path: r.URL.EscapedPath()}
		if r.Method == http.MethodPut {
			http.Redirect(w, r, "/other", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	manager := newV2PushManager(reporter, testSDKContextID)
	manager.setAddress(server.URL + "/proxy%2Fmonitoring/")
	manager.seal()
	next := manager.sendDue(context.Background(), model.InstanceTypeMCP, time.Now())

	require.Len(t, requests, 1)
	request := <-requests
	assert.Equal(t, http.MethodPut, request.method)
	assert.Equal(t, "/proxy%2Fmonitoring"+testMCPPushPath, request.path)
	assert.Equal(t, 1, manager.queueDepth(model.InstanceTypeMCP))
	assert.False(t, next.IsZero())
}

func TestReportStatRejectsInvalidLabels(t *testing.T) {
	for _, mode := range []string{_metricsPull, _metricsPush} {
		t.Run(mode, func(t *testing.T) {
			reporter := newV2Reporter(t, mode)
			call := newSuccessCall("search-mcp", model.InstanceTypeMCP, "\xff", time.Millisecond)
			require.ErrorContains(t, reporter.ReportStat(model.ServiceStat, call), statcommon.CalleeTool)
			call.ToolName = "search"
			call.Method = "\xfe"
			require.ErrorContains(t, reporter.ReportStat(model.ServiceStat, call), statcommon.CalleeMethod)
			assert.Zero(t, reporter.v2Collector.Len())
		})
	}
}

func TestV2PushKeepsRateLimitAndCircuitBreakerInLegacyGroup(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPush)
	var requests []pushRequest
	action := newV2PushAction(t, reporter, func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		requests = append(requests, pushRequest{method: req.Method, path: req.URL.Path, body: body})
		return acceptedPushResponse(), nil
	})
	breaker := &model.CircuitBreakGauge{
		CalleeService: &model.ServiceKey{Namespace: "Production", Service: "order-svc"},
		Level:         "SERVICE",
		CBStatus:      model.NewCircuitBreakerStatus("breaker", model.Open, time.Now()),
	}
	require.NoError(t, reporter.ReportStat(model.CircuitBreakStat, breaker))

	for i := 0; i < 2; i++ {
		require.NoError(t, reporter.ReportStat(model.RateLimitStat, &model.RateLimitGauge{
			Namespace: "Production", Service: "order-svc", Result: model.QuotaResultOk,
		}))
		require.NoError(t, action.push(context.Background()))
	}
	require.Len(t, requests, 2)
	for _, request := range requests {
		assert.Equal(t, testLegacyPushPath, request.path)
		values := legacyPushValues(t, request.body)
		assert.Equal(t, float64(1), values[statcommon.MetricsNameRateLimitRequestTotal])
		assert.Equal(t, float64(1), values[statcommon.MetricsNameCircuitBreakerOpen])
	}
}

type pushWarningLogger struct {
	v2NoopLogger
	warnings []string
}

func (l *pushWarningLogger) Warnf(format string, args ...interface{}) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

func TestV2DiagnosticsLimitFailuresByTypeAndReason(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPush)
	logger := &pushWarningLogger{}
	polarislog.SetStatReportLogger(logger)
	reporter.logCtx.Init()
	manager := newV2PushManager(reporter, testSDKContextID)
	manager.logFailure(model.InstanceTypeMCP, "retryable_http", "batch_id=first")
	manager.logFailure(model.InstanceTypeMCP, "retryable_http", "batch_id=second")
	manager.logFailure(model.InstanceTypeAgent, "retryable_http", "batch_id=third")
	manager.logFailure(model.InstanceTypeMCP, "redirect", "batch_id=fourth")
	require.Len(t, logger.warnings, 3)
	assert.NotContains(t, logger.warnings[0], "batch_id=second")

	var drops windowDropLogger
	drops.report(logger, _metricsPull, 3)
	drops.lastLog = time.Now().Add(-pushErrLogInterval)
	drops.report(logger, _metricsPull, 3)
	drops.report(logger, _metricsPull, 5)
	require.Len(t, logger.warnings, 5)
	assert.Contains(t, logger.warnings[3], "dropped_groups=3 dropped_total=3")
	assert.Contains(t, logger.warnings[4], "dropped_groups=2 dropped_total=5")
}

type pushRoundTripper func(*http.Request) (*http.Response, error)

func (f pushRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	return f(req)
}

func acceptedPushResponse() *http.Response {
	return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}
}

func TestV2ResponseLossKeepsBatchAndNewCalls(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPush)
	manager := newV2PushManager(reporter, testSDKContextID)
	manager.setAddress(testPushGateway)
	now := time.Now()
	call := newV2Call("search-mcp", model.InstanceTypeMCP, "search", model.RetSuccess, 0, 200, time.Millisecond, now)
	require.NoError(t, reporter.ReportStat(model.ServiceStat, call))
	var requests []v2PushRequest
	var failedAt time.Time
	manager.client.Transport = pushRoundTripper(func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		requests = append(requests, v2PushRequest{path: req.URL.Path, headers: req.Header.Clone(), body: body})
		if len(requests) == 1 {
			require.NoError(t, reporter.ReportStat(model.ServiceStat, call))
			failedAt = time.Now()
			return nil, io.ErrUnexpectedEOF
		}
		return acceptedPushResponse(), nil
	})
	manager.seal()
	retryAt := manager.sendDue(context.Background(), model.InstanceTypeMCP, now)
	assert.False(t, retryAt.Before(failedAt.Add(v2PushInitialBackoff)))
	manager.seal()
	require.True(t, manager.sendDue(context.Background(), model.InstanceTypeMCP, retryAt).IsZero())
	require.Len(t, requests, 3)
	assert.Equal(t, requests[0], requests[1])
	assert.NotEqual(t, requests[0].headers.Get(v2HeaderBatchID), requests[2].headers.Get(v2HeaderBatchID))
	assert.Equal(t, requests[0].body, requests[2].body)
}

func TestV2PushRequiresAnAcceptanceStatus(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusAccepted, http.StatusPartialContent, http.StatusBadRequest} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			reporter := newV2Reporter(t, _metricsPush)
			require.NoError(t, reporter.ReportStat(model.ServiceStat,
				newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond)))
			manager := newV2PushManager(reporter, testSDKContextID)
			manager.setAddress(testPushGateway)
			manager.client.Transport = pushRoundTripper(func(*http.Request) (*http.Response, error) {
				response := acceptedPushResponse()
				response.StatusCode = status
				return response, nil
			})
			manager.seal()
			next := manager.sendDue(context.Background(), model.InstanceTypeMCP, time.Now())
			if status == http.StatusPartialContent {
				assert.False(t, next.IsZero())
				assert.Equal(t, 1, manager.queueDepth(model.InstanceTypeMCP))
			} else {
				assert.True(t, next.IsZero())
				assert.Zero(t, manager.queueDepth(model.InstanceTypeMCP))
			}
		})
	}
}

func TestV2FlushSealsGroupsDeferredByFullQueue(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPush)
	manager := newV2PushManager(reporter, testSDKContextID)
	manager.setAddress(testPushGateway)
	received := make(map[string]string)
	manager.client.Transport = pushRoundTripper(func(req *http.Request) (*http.Response, error) {
		received[req.Header.Get(v2HeaderBatchID)] = req.Header.Get(v2HeaderCompletedMinute)
		return acceptedPushResponse(), nil
	})
	start := time.Now().UTC().Truncate(time.Minute)
	for i := 0; i <= v2PushQueueCapacity; i++ {
		call := newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond).
			SetCompletedAt(start.Add(time.Duration(i) * time.Minute))
		require.NoError(t, reporter.ReportStat(model.ServiceStat, call))
	}
	manager.seal()
	require.Equal(t, v2PushQueueCapacity, manager.queueDepth(model.InstanceTypeMCP))
	require.Equal(t, 1, manager.activeGroups())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	manager.flush(ctx)

	assert.Zero(t, manager.queueDepth(model.InstanceTypeMCP))
	assert.Zero(t, manager.activeGroups())
	assert.Len(t, received, v2PushQueueCapacity+1)
	minutes := make(map[string]struct{}, len(received))
	for _, minute := range received {
		minutes[minute] = struct{}{}
	}
	assert.Len(t, minutes, v2PushQueueCapacity+1)
}

func newV2PushAction(t *testing.T, reporter *PrometheusReporter, transport pushRoundTripper) *PushAction {
	t.Helper()
	reporter.cfg.Interval = 10 * time.Millisecond
	reporter.cfg.PushByInstanceType = true
	action := &PushAction{
		initCtx:  &plugin.InitContext{SDKContextID: testSDKContextID},
		reporter: reporter,
		cfg:      reporter.cfg,
		v2:       newV2PushManager(reporter, testSDKContextID),
	}
	action.buildPushers(testPushGateway)
	action.client.Transport = transport
	action.v2.client.Transport = transport
	return action
}

func waitForPushSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for push request")
	}
}

func TestSlowV2PushDoesNotBlockOtherTypesOrSealing(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPush)
	mcpStarted, agentSent, legacySent := make(chan struct{}, 4), make(chan struct{}, 4), make(chan struct{}, 4)
	action := newV2PushAction(t, reporter, func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPut {
			switch req.URL.Path {
			case testMCPPushPath:
				mcpStarted <- struct{}{}
				<-req.Context().Done()
				return nil, req.Context().Err()
			case testAgentPushPath:
				agentSent <- struct{}{}
			case testLegacyPushPath:
				legacySent <- struct{}{}
			}
		}
		return acceptedPushResponse(), nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		<-action.v2Done
		<-action.legacyDone
	}()
	mcpCall := newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond)
	require.NoError(t, reporter.ReportStat(model.ServiceStat, mcpCall))
	action.Run(ctx)
	waitForPushSignal(t, mcpStarted)

	require.NoError(t, reporter.ReportStat(model.ServiceStat, mcpCall))
	require.NoError(t, reporter.ReportStat(model.ServiceStat,
		newSuccessCall("agent-svc", model.InstanceTypeAgent, "", time.Millisecond)))
	require.NoError(t, reporter.ReportStat(model.ServiceStat,
		newSuccessCall("order-svc", model.InstanceTypeMicroservice, "", time.Millisecond)))
	waitForPushSignal(t, legacySent)
	waitForPushSignal(t, agentSent)
	require.Eventually(t, func() bool {
		return action.v2.queueDepth(model.InstanceTypeMCP) == 2
	}, time.Second, time.Millisecond)
	assert.Empty(t, mcpStarted)
}

func TestPushCloseSharesBudgetWithLegacyDeleteAndV2Flush(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPush)
	inFlight, canceled := make(chan struct{}, 3), make(chan struct{}, 3)
	deletes := make(chan string, 3)
	action := newV2PushAction(t, reporter, func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodDelete {
			deletes <- req.URL.Path
		} else if req.URL.Path == testLegacyPushPath {
			return acceptedPushResponse(), nil
		} else {
			inFlight <- struct{}{}
		}
		<-req.Context().Done()
		if req.Method == http.MethodPut {
			canceled <- struct{}{}
		}
		return nil, req.Context().Err()
	})
	for _, minute := range []time.Time{time.Now().Truncate(time.Minute), time.Now().Truncate(time.Minute).Add(-time.Minute)} {
		result := newSuccessCall("search-mcp", model.InstanceTypeMCP, "search", time.Millisecond).SetCompletedAt(minute)
		require.NoError(t, reporter.ReportStat(model.ServiceStat, result))
	}

	require.NoError(t, reporter.ReportStat(model.ServiceStat,
		newSuccessCall("order-svc", model.InstanceTypeMicroservice, "", time.Millisecond)))
	require.NoError(t, action.push(context.Background()))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	action.Run(ctx)
	waitForPushSignal(t, inFlight)
	deadline := 200 * time.Millisecond
	shutdown, stop := context.WithTimeout(context.Background(), deadline)
	defer stop()
	start := time.Now()
	action.close(shutdown)
	assert.Less(t, time.Since(start), deadline+500*time.Millisecond)
	waitForPushSignal(t, canceled)
	waitForPushSignal(t, inFlight)
	waitForPushSignal(t, canceled)
	require.Len(t, deletes, 1)
	assert.Equal(t, testLegacyPushPath, <-deletes)
	assert.Equal(t, 2, action.v2.queueDepth(model.InstanceTypeMCP))
	waitForPushSignal(t, action.v2Done)
	waitForPushSignal(t, action.legacyDone)
}

func TestConfigVerifyReportVersion(t *testing.T) {
	require.NoError(t, (&Config{ReportVersion: 1}).Verify())
	require.NoError(t, (&Config{ReportVersion: 2}).Verify())
	require.NoError(t, (&Config{Type: _metricsPush, ReportVersion: 2}).Verify())
	require.Error(t, (&Config{ReportVersion: 3}).Verify())
	require.Error(t, (&Config{Interval: -time.Second}).Verify())
}

func TestLegacyBatchSemanticsKeyIsIgnored(t *testing.T) {
	// Keep this YAML free of ${...}: LoadConfiguration expands environment variables.
	cfg, err := polarisconfig.LoadConfiguration([]byte(`
global:
  api:
    bindIP: 127.0.0.1
  serverConnector:
    addresses:
      - 127.0.0.1:8091
  statReporter:
    enable: true
    chain: [prometheus]
    plugin:
      prometheus:
        type: push
        reportVersion: 2
        address: http://127.0.0.1:9091
        pushGatewayBatchSemantics: true
`))
	require.NoError(t, err)
	prom, ok := cfg.GetGlobal().GetStatReporter().GetPluginConfig(PluginName).(*Config)
	require.True(t, ok)
	assert.Equal(t, _metricsPush, prom.Type)
	assert.Equal(t, 2, prom.ReportVersion)
	assert.Equal(t, "http://127.0.0.1:9091", prom.Address)
	assert.False(t, prom.PushByInstanceType, "legacy pushGatewayBatchSemantics must not enable v1 split push")
	assert.Equal(t, defaultPushGatewayNamespace, prom.PushGatewayNamespace)
}

func TestVerifyPushGatewayAddress(t *testing.T) {
	for _, address := range []string{"", "localhost:9091", "[::1]:9091", "https://host/gateway/", "http://host/a%2Fb"} {
		assert.NoError(t, (&Config{Type: _metricsPush, Address: address}).Verify(), address)
	}
	for _, address := range []string{"http://", "ftp://host", "http://host?mode=v2", "http://host/#a", "http://host/?"} {
		assert.Error(t, (&Config{Type: _metricsPush, Address: address}).Verify(), address)
	}
}

func TestV2PullScrapeUsesOnePublishedWindow(t *testing.T) {
	reporter := newV2Reporter(t, _metricsPull)
	windows := [2][]statcommon.V2Group{}
	for w := range windows {
		for i := 0; i < 256; i++ {
			result := newSuccessCall(fmt.Sprintf("service-%03d", i), model.InstanceTypeMCP, "lookup", time.Millisecond)
			for j := 0; j <= w; j++ {
				reporter.v2Collector.Observe(result, statcommon.ConvertInsGaugeToLabels(result, reporter.clientIP), reporter.v2Partition(result))
			}
		}
		windows[w] = reporter.v2Collector.Seal()
	}
	reporter.v2Exporter.apply(windows[0])
	gatherer := reporter.gatherer()
	stop, done := make(chan struct{}), make(chan struct{})
	defer func() {
		close(stop)
		<-done
	}()
	go func() {
		defer close(done)
		for i := 1; ; i = 1 - i {
			select {
			case <-stop:
				return
			default:
				reporter.v2Exporter.apply(windows[i])
			}
		}
	}()
	for i := 0; i < 20; i++ {
		families, err := gatherer.Gather()
		if err != nil {
			t.Fatal(err)
		}
		values := make(map[string]float64, len(windows[0]))
		for _, family := range families {
			if family.GetName() != statcommon.MetricsNameUpstreamRequestTotal &&
				family.GetName() != statcommon.MetricsNameUpstreamRequestSuccess &&
				family.GetName() != statcommon.MetricsNameUpstreamRequestTimeout {
				continue
			}
			for _, sample := range family.GetMetric() {
				for _, label := range sample.GetLabel() {
					if label.GetName() != statcommon.CalleeService {
						continue
					}
					service, value := label.GetValue(), sample.GetGauge().GetValue()
					if prev, ok := values[service]; ok && prev != value {
						t.Fatalf("same scrape #%d %s has window counts/total ms %v and %v in %s", i, service, prev, value, family.GetName())
					}
					values[service] = value
				}
			}
		}
	}
}
