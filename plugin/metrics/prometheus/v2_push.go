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
	"strconv"
	"strings"
	"sync"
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
	v2HeaderAcceptedBatchID = "X-Polaris-Metrics-Accepted-Batch-ID"

	v2PushQueueCapacity  = 64
	v2PushInitialBackoff = time.Second
	v2PushMaxBackoff     = 30 * time.Second
	v2PushContentType    = "text/plain; version=0.0.4; charset=utf-8"
	v2PushPathPrefix     = "/metrics/v2/job/" + _defaultJobName + "/" + statcommon.CalleeInstanceType + "/"
)

var v2PushTypes = [...]model.InstanceType{model.InstanceTypeMCP, model.InstanceTypeAgent}

// v2PushBatch 是一个已封存且内容固定的 v2 推送批次。
type v2PushBatch struct {
	instanceType model.InstanceType
	minute       int64
	id           string
	body         []byte
	attempts     int
	nextAttempt  time.Time
}

// v2PushManager 负责 v2 批次封存、按类型排队、发送和原批次重试。
type v2PushManager struct {
	reporter     *PrometheusReporter
	sdkContextID string
	client       *http.Client
	discovery    *pushGatewayDiscovery
	startedAt    int64
	sequence     uint64 // owned by the sealer

	mutex   sync.Mutex
	address string
	queues  map[model.InstanceType][]*v2PushBatch
	wake    map[model.InstanceType]chan struct{}

	logMutex    sync.Mutex
	failureLogs map[v2PushFailure]time.Time
	drops       windowDropLogger
}

type v2PushFailure struct {
	instanceType model.InstanceType
	reason       string
}

func newV2PushManager(reporter *PrometheusReporter, sdkContextID string) *v2PushManager {
	m := &v2PushManager{
		reporter:     reporter,
		sdkContextID: sdkContextID,
		client: &http.Client{
			Timeout: pushRequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		startedAt:   time.Now().UnixNano(),
		queues:      make(map[model.InstanceType][]*v2PushBatch, len(v2PushTypes)),
		wake:        make(map[model.InstanceType]chan struct{}, len(v2PushTypes)),
		failureLogs: make(map[v2PushFailure]time.Time),
	}
	for _, instanceType := range v2PushTypes {
		m.wake[instanceType] = make(chan struct{}, 1)
	}
	return m
}

func (m *v2PushManager) setAddress(address string) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.address = address
}

// run seals on the reporting interval independently of network I/O.
func (m *v2PushManager) run(ctx context.Context, interval time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		wait := m.startSenders(ctx, false)
		defer wait()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if ctx.Err() != nil {
					return
				}
				m.seal()
			}
		}
	}()
	return done
}

// flush runs after the normal senders have stopped. It also seals groups that
// could not previously be queued because a type's queue was full.
func (m *v2PushManager) flush(ctx context.Context) {
	for ctx.Err() == nil {
		m.seal()
		wait := m.startSenders(ctx, true)
		wait()
		if m.activeGroups() == 0 {
			return
		}
	}
}

func (m *v2PushManager) startSenders(ctx context.Context, drain bool) func() {
	var group sync.WaitGroup
	for _, instanceType := range v2PushTypes {
		group.Add(1)
		go func(instanceType model.InstanceType) {
			defer group.Done()
			m.runSender(ctx, instanceType, drain)
		}(instanceType)
	}
	return group.Wait
}

func (m *v2PushManager) runSender(ctx context.Context, instanceType model.InstanceType, drain bool) {
	wake := m.wake[instanceType]
	for ctx.Err() == nil {
		next := m.sendDue(ctx, instanceType, time.Now())
		if next.IsZero() {
			if drain {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-wake:
			}
			continue
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
		case <-wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (m *v2PushManager) activeGroups() int {
	if m.reporter != nil && m.reporter.v2Collector != nil {
		return m.reporter.v2Collector.Len()
	}
	return 0
}

func (m *v2PushManager) logRemaining() {
	if m.reporter == nil {
		return
	}
	mcp, agent := m.queueDepth(model.InstanceTypeMCP), m.queueDepth(model.InstanceTypeAgent)
	active := m.activeGroups()
	if mcp+agent+active > 0 {
		m.reporter.logCtx.GetStatReportLogger().Warnf(
			"[metrics][push][v2] closing with unsent metrics, mcp_batches=%d agent_batches=%d active_groups=%d",
			mcp, agent, active)
	}
}

func (m *v2PushManager) logWindowDrops() {
	if m.reporter != nil && m.reporter.v2Collector != nil {
		m.drops.report(m.reporter.logCtx.GetStatReportLogger(), _metricsPush, m.reporter.v2Collector.Dropped())
	}
}

// seal is owned by the ticker until shutdown, then by flush.
func (m *v2PushManager) seal() {
	if m.reporter == nil || m.reporter.v2Collector == nil {
		return
	}
	collector := m.reporter.v2Collector
	defer m.logWindowDrops()

	groups := collector.Seal()
	byPartition := map[statcommon.V2Partition][]statcommon.V2Group{}
	var partitions []statcommon.V2Partition
	for _, group := range groups {
		partition := group.Partition
		instanceType := model.NormalizeInstanceType(model.InstanceType(partition.InstanceType))
		if instanceType == model.InstanceTypeMicroservice {
			continue
		}
		partition.InstanceType = string(instanceType)
		if len(byPartition[partition]) == 0 {
			partitions = append(partitions, partition)
		}
		byPartition[partition] = append(byPartition[partition], group)
	}
	for _, partition := range partitions {
		partitionGroups := byPartition[partition]
		instanceType := model.InstanceType(partition.InstanceType)
		if m.queueDepth(instanceType) >= v2PushQueueCapacity {
			collector.Merge(partitionGroups, statcommon.DefaultV2WindowCapacity)
			m.logFailure(instanceType, "queue_full", fmt.Sprintf("deferred_groups=%d", len(partitionGroups)))
			continue
		}
		body, err := encodeV2Batch(partitionGroups)
		if err != nil {
			m.logFailure(instanceType, "encode", err.Error())
			continue
		}
		m.enqueue(&v2PushBatch{
			instanceType: instanceType,
			minute:       partition.Minute,
			id:           m.nextBatchID(),
			body:         body,
		})
	}
}

func (m *v2PushManager) nextBatchID() string {
	m.sequence++
	return strconv.FormatInt(m.startedAt, 10) + "-" + strconv.FormatUint(m.sequence, 10)
}

func (m *v2PushManager) queueDepth(instanceType model.InstanceType) int {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	return len(m.queues[instanceType])
}

func (m *v2PushManager) enqueue(batch *v2PushBatch) {
	m.mutex.Lock()
	m.queues[batch.instanceType] = append(m.queues[batch.instanceType], batch)
	m.mutex.Unlock()
	select {
	case m.wake[batch.instanceType] <- struct{}{}:
	default:
	}
}

// sendDue is called by the sole sender for this type and returns the earliest retry time.
func (m *v2PushManager) sendDue(ctx context.Context, instanceType model.InstanceType, now time.Time) (next time.Time) {
	m.mutex.Lock()
	address := m.address
	queue := append([]*v2PushBatch(nil), m.queues[instanceType]...)
	m.mutex.Unlock()

	for _, batch := range queue {
		if ctx.Err() != nil {
			return time.Time{}
		}
		attempt := batch.nextAttempt
		if !attempt.After(now) {
			attempt = m.attemptBatch(ctx, address, batch)
		}
		if !attempt.IsZero() && (next.IsZero() || attempt.Before(next)) {
			next = attempt
		}
	}
	return next
}

func (m *v2PushManager) attemptBatch(ctx context.Context, address string, batch *v2PushBatch) time.Time {
	var target *discoveredPushGateway
	var err error
	if m.discovery != nil {
		target, err = m.discovery.get(ctx)
		if target != nil {
			address = target.address
		}
	}
	if err != nil || address == "" {
		detail := "gateway address unavailable"
		if err != nil {
			detail = err.Error()
		}
		if ctx.Err() != nil {
			return time.Time{}
		}
		m.logFailure(batch.instanceType, "discovery", detail)
		batch.nextAttempt = time.Now().Add(v2PushInitialBackoff)
		return batch.nextAttempt
	}
	status, err := m.sendBatch(ctx, address, batch)
	instanceType := batch.instanceType
	if err == nil && (status == http.StatusOK || status == http.StatusAccepted) {
		m.removeBatch(batch)
		return time.Time{}
	}
	if ctx.Err() != nil {
		return time.Time{}
	}
	if target != nil && (err != nil || status >= http.StatusInternalServerError ||
		status == http.StatusNotFound || status == http.StatusMethodNotAllowed) {
		m.discovery.invalidate(target)
	}

	var category, detail string
	switch {
	case err != nil:
		category, detail = "transport", err.Error()
	case isRetryableV2Status(status):
		category, detail = "retryable_http", strconv.Itoa(status)
	case status >= http.StatusMultipleChoices && status < http.StatusBadRequest:
		category, detail = "redirect", strconv.Itoa(status)
	case status >= http.StatusBadRequest && status < http.StatusInternalServerError:
		m.removeBatch(batch)
		m.logFailure(instanceType, "rejected", fmt.Sprintf("batch_id=%s http_status=%d", batch.id, status))
		return time.Time{}
	default:
		category, detail = "unexpected_status", strconv.Itoa(status)
	}
	batch.attempts++
	backoff := v2Backoff(batch.attempts)
	batch.nextAttempt = time.Now().Add(backoff)
	m.logFailure(instanceType, category, fmt.Sprintf("batch_id=%s attempts=%d retry_in=%s response=%s",
		batch.id, batch.attempts, backoff, detail))
	return batch.nextAttempt
}

func (m *v2PushManager) removeBatch(batch *v2PushBatch) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	queue := m.queues[batch.instanceType]
	for i, pending := range queue {
		if pending == batch {
			copy(queue[i:], queue[i+1:])
			queue[len(queue)-1] = nil
			m.queues[batch.instanceType] = queue[:len(queue)-1]
			return
		}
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
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	if (response.StatusCode == http.StatusOK || response.StatusCode == http.StatusAccepted) &&
		response.Header.Get(v2HeaderAcceptedBatchID) != batch.id {
		return response.StatusCode, fmt.Errorf("pushgateway did not confirm durable acceptance")
	}
	return response.StatusCode, nil
}

func v2PushURL(address string, instanceType model.InstanceType) (string, error) {
	target, err := parsePushGatewayAddress(address)
	if err != nil {
		return "", err
	}
	suffix := v2PushPathPrefix + string(model.NormalizeInstanceType(instanceType))
	base := strings.TrimSuffix(target.EscapedPath(), "/")
	target.RawPath = base + suffix
	target.Path, err = url.PathUnescape(target.RawPath)
	if err != nil {
		return "", fmt.Errorf("parse pushgateway base path: %w", err)
	}
	return target.String(), nil
}

func parsePushGatewayAddress(address string) (*url.URL, error) {
	address = strings.TrimSpace(address)
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	target, err := url.Parse(address)
	if err != nil {
		return nil, fmt.Errorf("parse pushgateway address: %w", err)
	}
	if (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" {
		return nil, fmt.Errorf("pushgateway address must specify an HTTP or HTTPS host")
	}
	if target.RawQuery != "" || target.ForceQuery || strings.Contains(address, "#") {
		return nil, fmt.Errorf("pushgateway address must not contain a query or fragment")
	}
	return target, nil
}

func isRetryableV2Status(status int) bool {
	return status == http.StatusNotFound || status == http.StatusMethodNotAllowed ||
		status == http.StatusRequestTimeout || status == http.StatusTooEarly ||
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

func (m *v2PushManager) logFailure(instanceType model.InstanceType, reason, detail string) {
	if m.reporter == nil {
		return
	}
	key := v2PushFailure{instanceType: instanceType, reason: reason}
	m.logMutex.Lock()
	now := time.Now()
	if now.Sub(m.failureLogs[key]) < pushErrLogInterval {
		m.logMutex.Unlock()
		return
	}
	m.failureLogs[key] = now
	m.logMutex.Unlock()
	m.reporter.logCtx.GetStatReportLogger().Warnf("[metrics][push][v2] type=%s reason=%s queue_depth=%d %s",
		instanceType, reason, m.queueDepth(instanceType), detail)
}

// encodeV2Batch 生成 Prometheus 0.0.4 Gauge 文本。
// URL 已携带实例类型，因此正文移除 callee_instance_type 和 metric_name。
func encodeV2Batch(groups []statcommon.V2Group) ([]byte, error) {
	labelOrder := v2BodyLabelOrder()
	groupValues := make([]map[string]float64, len(groups))
	groupLabels := make([][]*dto.LabelPair, len(groups))
	for i, group := range groups {
		groupValues[i] = group.Values()
		labels := make([]*dto.LabelPair, 0, len(labelOrder))
		for _, name := range labelOrder {
			labelName, labelValue := name, group.Labels[name]
			labels = append(labels, &dto.LabelPair{Name: &labelName, Value: &labelValue})
		}
		groupLabels[i] = labels
	}
	families := make([]*dto.MetricFamily, 0, len(statcommon.V2ServiceCallMetricNames))
	for _, metricName := range statcommon.V2ServiceCallMetricNames {
		family := &dto.MetricFamily{}
		familyName := metricName
		familyHelp := v2MetricHelp(metricName)
		familyType := dto.MetricType_GAUGE
		family.Name = &familyName
		family.Help = &familyHelp
		family.Type = &familyType
		for i, values := range groupValues {
			value, ok := values[metricName]
			if !ok {
				continue
			}
			family.Metric = append(family.Metric, &dto.Metric{
				Label: groupLabels[i],
				Gauge: &dto.Gauge{Value: &value},
			})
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
