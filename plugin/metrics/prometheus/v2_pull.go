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

// Package prometheus 实现基于 Prometheus 的指标上报插件。
package prometheus

import (
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	statcommon "github.com/polarismesh/polaris-go/plugin/metrics/common"
)

const v2PullWindowIDHeader = "X-Polaris-Metrics-Window-ID"

// v2PullExporter 把 v2 窗口快照写入 Gauge，并清理本周期缺失的序列。
type v2PullExporter struct {
	mu         sync.RWMutex
	registry   *prometheus.Registry
	metricVecs map[string]*prometheus.GaugeVec
	startedAt  int64
	generation uint64
	// exported 记录上一周期导出的序列：指标名 -> 标签键 -> 标签。
	exported map[string]map[string]map[string]string
}

func newV2PullExporter() (*v2PullExporter, error) {
	e := &v2PullExporter{
		registry:   prometheus.NewRegistry(),
		metricVecs: make(map[string]*prometheus.GaugeVec, len(statcommon.V2ServiceCallMetricNames)),
		startedAt:  time.Now().UnixNano(),
	}
	for _, name := range statcommon.V2ServiceCallMetricNames {
		vec := prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: name,
			Help: v2MetricHelp(name),
		}, statcommon.ServiceCallLabelOrder)
		if err := e.registry.Register(vec); err != nil {
			return nil, err
		}
		e.metricVecs[name] = vec
	}
	return e, nil
}

// Gather returns a single published window, including its set of label groups.
func (e *v2PullExporter) Gather() ([]*dto.MetricFamily, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.registry.Gather()
}

// apply 写入本周期快照，删除上一周期有而本周期没有的序列。
func (e *v2PullExporter) apply(groups []statcommon.V2Group) (skipped int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.generation++

	current := make(map[string]map[string]map[string]string, len(e.metricVecs))
	for _, group := range groups {
		for name, value := range group.Values() {
			vec, ok := e.metricVecs[name]
			if !ok {
				continue
			}
			labels := make(map[string]string, len(group.Labels)+1)
			for key, val := range group.Labels {
				labels[key] = val
			}
			labels[statcommon.MetricNameLabel] = name
			gauge, err := vec.GetMetricWith(labels)
			if err != nil {
				skipped++
				break
			}
			gauge.Set(value)
			if current[name] == nil {
				current[name] = map[string]map[string]string{}
			}
			current[name][statcommon.LabelsKey(labels, statcommon.ServiceCallLabelOrder)] = labels
		}
	}
	for name, exported := range e.exported {
		vec, ok := e.metricVecs[name]
		if !ok {
			continue
		}
		for key, labels := range exported {
			if _, exists := current[name][key]; !exists {
				vec.Delete(labels)
			}
		}
	}
	e.exported = current
	return skipped
}

// windowIDLocked identifies one published Pull window. The process start time
// prevents collisions after a restart, while generation changes for every
// seal even when two adjacent windows contain identical metrics.
func (e *v2PullExporter) windowIDLocked() string {
	return strconv.FormatInt(e.startedAt, 10) + "-" + strconv.FormatUint(e.generation, 10)
}
