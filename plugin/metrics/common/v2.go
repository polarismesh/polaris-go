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

// Package common 提供指标标签、聚合策略和 v2 窗口聚合器。
package common

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/polarismesh/polaris-go/pkg/model"
)

// DefaultV2WindowCapacity limits active groups per instance type in one SDK context.
const DefaultV2WindowCapacity = 1024

// V2ServiceCallMetricNames v2 七项服务调用指标名，顺序固定。
var V2ServiceCallMetricNames = []string{
	MetricsNameUpstreamRequestTotal,
	MetricsNameUpstreamRequestSuccess,
	MetricsNameUpstreamRequest4xx,
	MetricsNameUpstreamRequest5xx,
	MetricsNameUpstreamRequestTimeout,
	MetricsNameUpstreamRequestMaxTimeout,
	MetricsNameUpstreamRequestMinTimeout,
}

// V2Partition v2 窗口分区：归一化实例类型和 UTC 完成分钟。
type V2Partition struct {
	InstanceType string
	// Minute 是 UTC 完成分钟起点的 Unix 秒；不按分钟分区时为 0。
	Minute int64
}

// V2Group 一个标签组在一个窗口内的聚合结果。
type V2Group struct {
	Partition V2Partition
	// Labels 是服务调用标签，不含 metric_name。
	Labels    map[string]string
	Total     int64
	Success   int64
	Status4xx int64
	Status5xx int64
	// DurationCount 是有效耗时样本数；耗时样本要求 Delay 非空且非负。
	DurationCount int64
	SumNS         int64
	MaxNS         int64
	MinNS         int64
}

// Values 返回该分组在当前窗口要导出的指标值，耗时按小数毫秒换算。
// 没有有效耗时样本时不返回 max 和 min。
func (g V2Group) Values() map[string]float64 {
	values := map[string]float64{
		MetricsNameUpstreamRequestTotal:   float64(g.Total),
		MetricsNameUpstreamRequestSuccess: float64(g.Success),
		MetricsNameUpstreamRequest4xx:     float64(g.Status4xx),
		MetricsNameUpstreamRequest5xx:     float64(g.Status5xx),
		MetricsNameUpstreamRequestTimeout: v2Millis(g.SumNS),
	}
	if g.DurationCount > 0 {
		values[MetricsNameUpstreamRequestMaxTimeout] = v2Millis(g.MaxNS)
		values[MetricsNameUpstreamRequestMinTimeout] = v2Millis(g.MinNS)
	}
	return values
}

func v2Millis(ns int64) float64 {
	return float64(ns) / float64(time.Millisecond)
}

// V2Collector 按窗口聚合 v2 七项服务调用指标。
// 状态独立于 v1 的 revision collector：封存即取走并重置，不为空闲序列补 0。
type V2Collector struct {
	mutex       sync.Mutex
	windows     map[string]*V2Group
	windowCount map[string]int
	capacity    int
	dropped     atomic.Uint64
}

// NewV2Collector 创建 v2 聚合器。
func NewV2Collector() *V2Collector {
	return &V2Collector{
		windows:     map[string]*V2Group{},
		windowCount: map[string]int{},
		capacity:    DefaultV2WindowCapacity,
	}
}

// Dropped 返回因活动窗口达到容量上限而丢弃的新标签组数量。
func (c *V2Collector) Dropped() uint64 {
	return c.dropped.Load()
}

// Len returns the number of active groups.
func (c *V2Collector) Len() int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return len(c.windows)
}

// Observe 记录一次逻辑调用。labels 为 ConvertInsGaugeToLabels 的结果。
func (c *V2Collector) Observe(result *model.ServiceCallResult, labels map[string]string, partition V2Partition) {
	if result == nil {
		return
	}
	partition, labels = normalizeV2Observation(result, labels, partition)
	key := v2WindowKey(partition, labels)
	c.mutex.Lock()
	defer c.mutex.Unlock()
	group := c.windowLocked(key, partition, labels, c.capacity)
	if group == nil {
		c.dropped.Add(1)
		return
	}
	group.Total++
	if result.GetRetStatus() == model.RetSuccess {
		group.Success++
	}
	switch status := result.GetHTTPStatus(); {
	case status >= 400 && status <= 499:
		group.Status4xx++
	case status >= 500 && status <= 599:
		group.Status5xx++
	}
	delay := result.GetDelay()
	if delay == nil || *delay < 0 {
		return
	}
	ns := delay.Nanoseconds()
	if group.DurationCount == 0 {
		group.MaxNS, group.MinNS = ns, ns
	} else {
		if ns > group.MaxNS {
			group.MaxNS = ns
		}
		if ns < group.MinNS {
			group.MinNS = ns
		}
	}
	group.DurationCount++
	group.SumNS += ns
}

func normalizeV2Observation(result *model.ServiceCallResult, labels map[string]string,
	partition V2Partition) (V2Partition, map[string]string) {
	instanceType := model.InstanceType(partition.InstanceType)
	if instanceType == "" {
		instanceType = result.GetInstanceType()
	}
	partition.InstanceType = string(model.NormalizeInstanceType(instanceType))
	normalized := copyLabels(labels)
	normalized[CalleeInstanceType] = partition.InstanceType
	return partition, normalized
}

// Seal 取走当前所有窗口并重置，返回顺序稳定的结果。
func (c *V2Collector) Seal() []V2Group {
	c.mutex.Lock()
	windows := c.windows
	if len(windows) == 0 {
		c.mutex.Unlock()
		return nil
	}
	c.windows = map[string]*V2Group{}
	c.windowCount = map[string]int{}
	c.mutex.Unlock()

	keys := make([]string, 0, len(windows))
	for key := range windows {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	groups := make([]V2Group, 0, len(keys))
	for _, key := range keys {
		groups = append(groups, *windows[key])
	}
	return groups
}

// Merge 把已封存的数据合并回活动窗口。
// 新增窗口会占用该实例类型的容量，capacityPerType 大于 0 且同类型窗口数达到上限时返回被丢弃的分组。
func (c *V2Collector) Merge(groups []V2Group, capacityPerType int) (dropped []V2Group) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	for _, incoming := range groups {
		key := v2WindowKey(incoming.Partition, incoming.Labels)
		group := c.windowLocked(key, incoming.Partition, incoming.Labels, capacityPerType)
		if group == nil {
			dropped = append(dropped, incoming)
			continue
		}
		group.Total += incoming.Total
		group.Success += incoming.Success
		group.Status4xx += incoming.Status4xx
		group.Status5xx += incoming.Status5xx
		if group.DurationCount == 0 {
			group.MaxNS, group.MinNS = incoming.MaxNS, incoming.MinNS
		} else if incoming.DurationCount > 0 {
			if incoming.MaxNS > group.MaxNS {
				group.MaxNS = incoming.MaxNS
			}
			if incoming.MinNS < group.MinNS {
				group.MinNS = incoming.MinNS
			}
		}
		group.DurationCount += incoming.DurationCount
		group.SumNS += incoming.SumNS
	}
	c.dropped.Add(uint64(len(dropped)))
	return dropped
}

// windowLocked 返回分区和标签对应的窗口，不存在时按该实例类型的容量上限创建。
func (c *V2Collector) windowLocked(key string, partition V2Partition, labels map[string]string,
	capacityPerType int) *V2Group {
	group := c.windows[key]
	if group != nil {
		return group
	}
	if capacityPerType > 0 && c.windowCount[partition.InstanceType] >= capacityPerType {
		return nil
	}
	group = &V2Group{Partition: partition, Labels: copyLabels(labels)}
	c.windows[key] = group
	c.windowCount[partition.InstanceType]++
	return group
}

func v2WindowKey(partition V2Partition, labels map[string]string) string {
	return partition.InstanceType + "\x1f" + strconv.FormatInt(partition.Minute, 10) +
		"\x1f" + LabelsKey(labels, ServiceCallLabelOrder)
}

// LabelsKey 按 order 顺序生成稳定的标签键，名字和值都加引号，避免分隔符冲突。
func LabelsKey(labels map[string]string, order []string) string {
	var builder strings.Builder
	for i, name := range order {
		if i > 0 {
			builder.WriteByte(',')
		}
		builder.WriteString(strconv.Quote(name))
		builder.WriteByte('=')
		builder.WriteString(strconv.Quote(labels[name]))
	}
	return builder.String()
}
