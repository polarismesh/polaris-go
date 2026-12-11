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
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"

	"github.com/polarismesh/polaris-go/pkg/model"
	statcommon "github.com/polarismesh/polaris-go/plugin/metrics/common"
)

const (
	v2HeaderVersion         = "X-Polaris-Metrics-Version"
	v2HeaderSDKContextID    = "X-Polaris-Metrics-SDK-Context-ID"
	v2HeaderBatchID         = "X-Polaris-Metrics-Batch-ID"
	v2HeaderCompletedMinute = "X-Polaris-Metrics-Completed-Minute"

	v2PushQueueCapacity       = 64
	v2ActiveWindowCapacity    = 1024
	v2PushRequestTimeout      = 5 * time.Second
	v2PushInitialBackoff      = time.Second
	v2PushMaxBackoff          = 30 * time.Second
	v2PushErrorLogInterval    = 30 * time.Second
	v2PushContentType         = "text/plain; version=0.0.4; charset=utf-8"
	v2PushPathPrefix          = "/metrics/job/polaris-client/callee_instance_type/"
	v2PushCloseAttemptTimeout = 5 * time.Second
)

// v2PushBatch 是一个已封存且内容固定的 v2 推送批次。
type v2PushBatch struct {
	instanceType model.InstanceType
	minute       int64
	id           string
	body         []byte
	groups       []statcommon.V2Group
	attempts     int
	nextAttempt  time.Time
}

// v2PushManager 负责 v2 批次封存、按类型排队、发送和原批次重试。
type v2PushManager struct {
	reporter     *PrometheusReporter
	sdkContextID string
	client       *http.Client
	startedAt    int64
	sequence     atomic.Uint64

	mutex   sync.Mutex
	address string
	queues  map[model.InstanceType][]*v2PushBatch

	sendMutex sync.Mutex
	logMutex  sync.Mutex

	lastErr    string
	lastErrLog time.Time

	lastDropped    uint64
	lastDroppedLog time.Time
	droppedMutex   sync.Mutex
}

func newV2PushManager(reporter *PrometheusReporter, sdkContextID string) *v2PushManager {
	return &v2PushManager{
		reporter:     reporter,
		sdkContextID: sdkContextID,
		client:       &http.Client{Timeout: v2PushRequestTimeout},
		startedAt:    time.Now().UnixNano(),
		queues:       map[model.InstanceType][]*v2PushBatch{},
	}
}

func (m *v2PushManager) setAddress(address string) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.address = address
}

func (m *v2PushManager) hasAddress() bool {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	return m.address != ""
}

// tick 封存当前窗口并发送到期批次。地址未就绪时不封存，数据继续留在活动窗口。
func (m *v2PushManager) tick() {
	if !m.hasAddress() {
		return
	}
	m.seal()
	m.sendDue(context.Background(), time.Now(), false)
}

// close 在限定时间内尝试发送全部已封存和待重试批次。
func (m *v2PushManager) close() {
	if !m.hasAddress() {
		return
	}
	m.seal()
	ctx, cancel := context.WithTimeout(context.Background(), v2PushCloseAttemptTimeout)
	defer cancel()
	for {
		if m.sendDue(ctx, time.Now(), false) {
			return
		}
		if ctx.Err() != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (m *v2PushManager) seal() {
	if m.reporter == nil || m.reporter.v2Collector == nil {
		return
	}
	m.droppedMutex.Lock()
	dropped := m.reporter.v2Collector.Dropped()
	if dropped > m.lastDropped && time.Since(m.lastDroppedLog) >= v2PushErrorLogInterval &&
		m.reporter.logCtx != nil {
		m.reporter.logCtx.GetStatReportLogger().Errorf(
			"[metrics][push][v2] active window capacity reached, dropped %d new label groups", dropped)
		m.lastDropped = dropped
		m.lastDroppedLog = time.Now()
	}
	m.droppedMutex.Unlock()
	groups := m.reporter.v2Collector.Seal()
	if len(groups) == 0 {
		return
	}
	byPartition := map[string][]statcommon.V2Group{}
	for _, group := range groups {
		instanceType := model.NormalizeInstanceType(model.InstanceType(group.Partition.InstanceType))
		if instanceType == model.InstanceTypeMicroservice {
			// v2 Push 只承载 MCP 和 Agent，普通微服务继续走 v1。
			continue
		}
		key := string(instanceType) + "\x1f" + strconv.FormatInt(group.Partition.Minute, 10)
		byPartition[key] = append(byPartition[key], group)
	}
	keys := make([]string, 0, len(byPartition))
	for key := range byPartition {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		partitionGroups := byPartition[key]
		sort.SliceStable(partitionGroups, func(i, j int) bool {
			return statcommon.LabelsKey(partitionGroups[i].Labels, statcommon.ServiceCallLabelOrder) <
				statcommon.LabelsKey(partitionGroups[j].Labels, statcommon.ServiceCallLabelOrder)
		})
		instanceType := model.NormalizeInstanceType(model.InstanceType(partitionGroups[0].Partition.InstanceType))
		body, err := encodeV2Batch(partitionGroups)
		if err != nil {
			m.logError(fmt.Errorf("encode v2 batch: %w", err))
			m.reporter.v2Collector.Merge(partitionGroups, v2ActiveWindowCapacity)
			continue
		}
		batch := &v2PushBatch{
			instanceType: instanceType,
			minute:       partitionGroups[0].Partition.Minute,
			id:           m.nextBatchID(),
			body:         body,
			groups:       partitionGroups,
		}
		m.enqueue(batch)
	}
}

func (m *v2PushManager) nextBatchID() string {
	return strconv.FormatInt(m.startedAt, 10) + "-" + strconv.FormatUint(m.sequence.Add(1), 10)
}

func (m *v2PushManager) enqueue(batch *v2PushBatch) {
	m.mutex.Lock()
	queue := m.queues[batch.instanceType]
	if len(queue) < v2PushQueueCapacity {
		m.queues[batch.instanceType] = append(queue, batch)
		m.mutex.Unlock()
		return
	}
	m.mutex.Unlock()

	// 队列满时把尚未发送的数据合并回有界活动窗口，下一周期重新封存。
	dropped := m.reporter.v2Collector.Merge(batch.groups, v2ActiveWindowCapacity)
	if len(dropped) > 0 {
		m.logError(fmt.Errorf("v2 active window capacity reached, dropped %d groups for %s",
			len(dropped), batch.instanceType))
	}
}

// sendDue 发送所有到期批次。force 为 true 时忽略退避时间。
// 返回 true 表示当前没有待发送或待重试批次。
func (m *v2PushManager) sendDue(ctx context.Context, now time.Time, force bool) bool {
	m.sendMutex.Lock()
	defer m.sendMutex.Unlock()

	m.mutex.Lock()
	address := m.address
	queues := make(map[model.InstanceType][]*v2PushBatch, len(m.queues))
	for instanceType, queue := range m.queues {
		queues[instanceType] = append([]*v2PushBatch(nil), queue...)
	}
	m.mutex.Unlock()
	if address == "" {
		return false
	}

	allDone := true
	for instanceType, queue := range queues {
		for _, batch := range queue {
			if ctx.Err() != nil {
				return false
			}
			if !force && !batch.nextAttempt.IsZero() && now.Before(batch.nextAttempt) {
				allDone = false
				continue
			}
			status, err := m.sendBatch(ctx, address, batch)
			switch {
			case err == nil && status >= http.StatusOK && status < http.StatusMultipleChoices:
				m.removeBatch(instanceType, batch.id)
			case err != nil || isRetryableV2Status(status):
				batch.attempts++
				batch.nextAttempt = now.Add(v2Backoff(batch.attempts))
				allDone = false
				if err != nil {
					m.logError(fmt.Errorf("send v2 batch %s: %w", batch.id, err))
				} else {
					m.logError(fmt.Errorf("send v2 batch %s: HTTP %d", batch.id, status))
				}
			default:
				m.removeBatch(instanceType, batch.id)
				m.logError(fmt.Errorf("drop v2 batch %s: permanent HTTP %d", batch.id, status))
			}
		}
	}
	return allDone
}

func (m *v2PushManager) removeBatch(instanceType model.InstanceType, batchID string) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	queue := m.queues[instanceType]
	for i, batch := range queue {
		if batch.id != batchID {
			continue
		}
		m.queues[instanceType] = append(queue[:i], queue[i+1:]...)
		return
	}
}

func (m *v2PushManager) sendBatch(ctx context.Context, address string, batch *v2PushBatch) (int, error) {
	target, err := v2PushURL(address, batch.instanceType)
	if err != nil {
		return 0, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(batch.body))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Content-Type", v2PushContentType)
	request.Header.Set(v2HeaderVersion, strconv.Itoa(2))
	request.Header.Set(v2HeaderSDKContextID, m.sdkContextID)
	request.Header.Set(v2HeaderBatchID, batch.id)
	request.Header.Set(v2HeaderCompletedMinute, strconv.FormatInt(batch.minute, 10))
	response, err := m.client.Do(request)
	if err != nil {
		return 0, err
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode, nil
}

func v2PushURL(address string, instanceType model.InstanceType) (string, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return "", fmt.Errorf("v2 pushgateway address is empty")
	}
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	target, err := url.Parse(address)
	if err != nil {
		return "", fmt.Errorf("parse v2 pushgateway address: %w", err)
	}
	target.Path = v2PushPathPrefix + string(model.NormalizeInstanceType(instanceType))
	target.RawQuery = ""
	return target.String(), nil
}

func isRetryableV2Status(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooEarly ||
		status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

func v2Backoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	backoff := v2PushInitialBackoff
	for i := 1; i < attempts && backoff < v2PushMaxBackoff; i++ {
		backoff *= 2
	}
	if backoff > v2PushMaxBackoff {
		return v2PushMaxBackoff
	}
	return backoff
}

func (m *v2PushManager) logError(err error) {
	if err == nil || m.reporter == nil || m.reporter.logCtx == nil {
		return
	}
	m.logMutex.Lock()
	defer m.logMutex.Unlock()
	message := err.Error()
	now := time.Now()
	if message == m.lastErr && now.Sub(m.lastErrLog) < v2PushErrorLogInterval {
		return
	}
	if m.lastErr == "" {
		m.reporter.logCtx.GetStatReportLogger().Errorf("[metrics][push][v2] %s", message)
	} else {
		m.reporter.logCtx.GetStatReportLogger().Warnf("[metrics][push][v2] %s", message)
	}
	m.lastErr = message
	m.lastErrLog = now
}

// encodeV2Batch 生成 Prometheus 0.0.4 Gauge 文本。
// URL 已携带实例类型，因此正文移除 callee_instance_type 和 metric_name。
func encodeV2Batch(groups []statcommon.V2Group) ([]byte, error) {
	labelOrder := v2BodyLabelOrder()
	families := make([]*dto.MetricFamily, 0, len(statcommon.V2ServiceCallMetricNames))
	for _, metricName := range statcommon.V2ServiceCallMetricNames {
		family := &dto.MetricFamily{}
		familyName := metricName
		familyHelp := v2MetricHelp(metricName)
		familyType := dto.MetricType_GAUGE
		family.Name = &familyName
		family.Help = &familyHelp
		family.Type = &familyType
		for _, group := range groups {
			value, ok := group.Values()[metricName]
			if !ok {
				continue
			}
			metric := &dto.Metric{}
			for _, labelName := range labelOrder {
				labelKey := labelName
				labelValue := group.Labels[labelName]
				metric.Label = append(metric.Label, &dto.LabelPair{Name: &labelKey, Value: &labelValue})
			}
			gaugeValue := value
			metric.Gauge = &dto.Gauge{Value: &gaugeValue}
			family.Metric = append(family.Metric, metric)
		}
		if len(family.Metric) == 0 {
			continue
		}
		families = append(families, family)
	}
	var buffer bytes.Buffer
	for _, family := range families {
		if _, err := expfmt.MetricFamilyToText(&buffer, family); err != nil {
			return nil, err
		}
	}
	return buffer.Bytes(), nil
}

func v2BodyLabelOrder() []string {
	order := make([]string, 0, len(statcommon.ServiceCallLabelOrder))
	for _, name := range statcommon.ServiceCallLabelOrder {
		if name == statcommon.MetricNameLabel || name == statcommon.CalleeInstanceType {
			continue
		}
		order = append(order, name)
	}
	return order
}
