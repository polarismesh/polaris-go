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
	"sync"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
)

type StatCollector interface {
	// CollectStatInfo
	CollectStatInfo(info interface{}, metricLabels map[string]string,
		strategies []MetricValueAggregationStrategy, order []string)
	// CollectValues
	CollectValues() []StatMetric
	// RemoveStatMetric
	RemoveStatMetric(signature int64)
}

func NewStatInfoCollector() *StatInfoCollector {
	return &StatInfoCollector{
		metricContainer: &MarkedContainer{
			data: map[int64]StatMetric{},
		},
	}
}

type StatInfoCollector struct {
	metricContainer *MarkedContainer
}

func (sc *StatInfoCollector) GetSignature(metricsName string, labels map[string]string, order []string) int64 {
	labels[MetricNameLabel] = metricsName
	return labelsToSignature(labels, order)
}

// CollectValues
func (sc *StatInfoCollector) CollectValues() []StatMetric {
	return sc.metricContainer.GetValues()
}

// RemoveStatMetric
func (sc *StatInfoCollector) RemoveStatMetric(signature int64) {
	sc.metricContainer.DelValue(signature)
}

func NewStatInfoStatefulCollector() *StatInfoStatefulCollector {
	return &StatInfoStatefulCollector{
		StatInfoCollector: NewStatInfoCollector(),
	}
}

type StatInfoStatefulCollector struct {
	*StatInfoCollector
	mutex sync.RWMutex
}

func (src *StatInfoStatefulCollector) CollectStatInfo(info interface{}, metricLabels map[string]string,
	strategies []MetricValueAggregationStrategy, order []string) {
	if len(strategies) == 0 {
		return
	}
	src.mutex.Lock()
	defer src.mutex.Unlock()

	for i := range strategies {
		strategy := strategies[i]
		metricsName := strategy.GetStrategyName()
		labels := copyLabels(metricLabels)
		signature := src.GetSignature(metricsName, labels, order)

		signatureValue := src.metricContainer.GetValue(signature)
		if signatureValue == nil {
			stateMetric := NewStatStatefulMetric(metricsName, labels, signature)
			stateMetric.Set(int64(strategy.InitMetricValue(info)))
			src.metricContainer.PutValue(signature, stateMetric)
			continue
		}

		revisionMetrics, ok := signatureValue.(*StatStatefulMetric)
		if !ok {
			continue
		}
		strategy.UpdateMetricValue(revisionMetrics, info)
	}
}

func NewStatInfoRevisionCollector() *StatInfoRevisionCollector {
	return &StatInfoRevisionCollector{
		StatInfoCollector: NewStatInfoCollector(),
		currentRevision:   0,
	}
}

type StatInfoRevisionCollector struct {
	*StatInfoCollector
	mutex           sync.RWMutex
	currentRevision int64
}

func (src *StatInfoRevisionCollector) IncRevision() int64 {
	return atomic.AddInt64(&src.currentRevision, 1)
}

func (src *StatInfoRevisionCollector) GetCurrentRevision() int64 {
	return atomic.LoadInt64(&src.currentRevision)
}

// PublishAndAdvance takes a snapshot, opens the next window, and publishes the snapshot.
// It reports whether the published revision had new samples.
func (src *StatInfoRevisionCollector) PublishAndAdvance(metricVecCaches map[string]*prometheus.GaugeVec) bool {
	hasData, _ := src.PublishAndAdvanceWithChange(metricVecCaches)
	return hasData
}

// PublishAndAdvanceWithChange takes a snapshot, opens the next window, and publishes the snapshot.
// hasData reports whether the revision had new samples. changed reports whether the published
// state differs from the previous window: new samples, the first idle zeroing, or series deletion.
func (src *StatInfoRevisionCollector) PublishAndAdvanceWithChange(
	metricVecCaches map[string]*prometheus.GaugeVec) (hasData, changed bool) {
	src.mutex.Lock()
	revision := src.IncRevision() - 1
	values := src.CollectValues()
	for _, metric := range values {
		if metricRevision, ok := metric.(*StatRevisionMetric); ok && metricRevision.GetRevision() < revision-RevisionMaxScope {
			src.RemoveStatMetric(metric.GetSignature())
		}
	}
	src.mutex.Unlock()
	// Collection replaces metrics from older revisions, so these values can
	// be published without holding the collection lock.
	return publishStatValuesWithChange(metricVecCaches, values, revision, nil)
}

func (src *StatInfoRevisionCollector) CollectStatInfo(info interface{}, metricLabels map[string]string,
	strategies []MetricValueAggregationStrategy, order []string) {
	if len(strategies) == 0 {
		return
	}
	src.mutex.Lock()
	defer src.mutex.Unlock()

	revision := src.GetCurrentRevision()
	for i := range strategies {
		strategy := strategies[i]
		metricsName := strategy.GetStrategyName()
		labels := copyLabels(metricLabels)
		signature := src.GetSignature(metricsName, labels, order)
		_, useAvg := strategy.(AvgMetricValueAggregationStrategy)

		signatureValue := src.metricContainer.GetValue(signature)
		revisionMetric, ok := signatureValue.(*StatRevisionMetric)
		if signatureValue == nil || (ok && revisionMetric.GetRevision() != revision) {
			stateMetric := NewStatRevisionMetric(metricsName, labels, signature, revision)
			if useAvg {
				stateMetric = NewAvgStatRevisionMetric(metricsName, labels, signature, revision)
			}
			initVal := int64(strategy.InitMetricValue(info))
			stateMetric.Set(initVal)
			src.metricContainer.PutValue(signature, stateMetric)
			continue
		}

		if ok {
			strategy.UpdateMetricValue(revisionMetric, info)
		}
	}
}

func copyLabels(labels map[string]string) map[string]string {
	ret := map[string]string{}
	for k, v := range labels {
		ret[k] = v
	}
	return ret
}

const (
	RevisionMaxScope = 2
)

func PutDataFromContainerInOrder(metricVecCaches map[string]*prometheus.GaugeVec, collector StatCollector,
	currentRevision int64) {
	publishStatValues(metricVecCaches, collector.CollectValues(), currentRevision, collector.RemoveStatMetric)
}

func publishStatValues(metricVecCaches map[string]*prometheus.GaugeVec, values []StatMetric,
	currentRevision int64, removeExpired func(int64)) (hasData bool) {
	hasData, _ = publishStatValuesWithChange(metricVecCaches, values, currentRevision, removeExpired)
	return hasData
}

func publishStatValuesWithChange(metricVecCaches map[string]*prometheus.GaugeVec, values []StatMetric,
	currentRevision int64, removeExpired func(int64)) (hasData, changed bool) {
	for _, metricValue := range values {
		vec, ok := metricVecCaches[metricValue.MetricName()]
		if !ok {
			continue
		}
		stale := false
		if rs, ok := metricValue.(*StatRevisionMetric); ok && currentRevision > 0 {
			revision := rs.GetRevision()
			if revision < currentRevision-RevisionMaxScope {
				vec.Delete(rs.GetLabels())
				if removeExpired != nil {
					removeExpired(rs.GetSignature())
				}
				changed = true
				continue
			}
			stale = revision < currentRevision
		}
		gauge, err := vec.GetMetricWith(metricValue.GetLabels())
		if err != nil {
			continue
		}
		if stale {
			gauge.Set(0)
			if rs, ok := metricValue.(*StatRevisionMetric); ok && rs.GetRevision() == currentRevision-1 {
				changed = true
			}
			continue
		}
		gauge.Set(metricValue.GetValue())
		hasData = true
		changed = true
	}
	return hasData, changed
}
