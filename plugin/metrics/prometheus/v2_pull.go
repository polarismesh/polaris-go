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
	"github.com/prometheus/client_golang/prometheus"

	statcommon "github.com/polarismesh/polaris-go/plugin/metrics/common"
)

// v2PullExporter 把 v2 窗口快照写入 Gauge，并清理本周期缺失的序列。
type v2PullExporter struct {
	metricVecs map[string]*prometheus.GaugeVec
	// exported 记录上一周期导出的序列：指标名 -> 标签键 -> 标签。
	exported map[string]map[string]map[string]string
}

func newV2PullExporter(metricVecs map[string]*prometheus.GaugeVec) *v2PullExporter {
	return &v2PullExporter{metricVecs: metricVecs}
}

// apply 写入本周期快照，删除上一周期有而本周期没有的序列。
func (e *v2PullExporter) apply(groups []statcommon.V2Group) (skipped int) {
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
