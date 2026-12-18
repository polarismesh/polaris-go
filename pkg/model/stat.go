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

package model

import (
	"strings"
	"time"
)

// InstanceType 是被调实例的受限类型维度。
type InstanceType string

const (
	// InstanceTypeMicroservice 是普通微服务实例。
	InstanceTypeMicroservice InstanceType = "microservice"
	// InstanceTypeMCP 是 MCP Server 实例。
	InstanceTypeMCP InstanceType = "mcp"
	// InstanceTypeAgent 是 A2A Agent 实例，v2 指标维度取值为 agent。
	InstanceTypeAgent InstanceType = "agent"
	// InstanceTypeA2A 是 A2A Agent 实例的 v1 指标维度取值。
	InstanceTypeA2A InstanceType = "a2a"
)

// NormalizeInstanceType 将任意输入收敛到公开模型支持的有限类型，零值和未知值均视为 microservice。
// a2a 与 agent 保留各自的公开取值，v2 指标边界再统一为 agent。
func NormalizeInstanceType(value InstanceType) InstanceType {
	switch InstanceType(strings.ToLower(strings.TrimSpace(string(value)))) {
	case InstanceTypeMCP:
		return InstanceTypeMCP
	case InstanceTypeAgent:
		return InstanceTypeAgent
	case InstanceTypeA2A:
		return InstanceTypeA2A
	default:
		return InstanceTypeMicroservice
	}
}

// NormalizeLegacyInstanceType 将任意输入收敛到 v1 指标和审计维度。
// agent 与 a2a 都保留为 a2a，避免 reportVersion 1 的既有序列发生标签迁移。
func NormalizeLegacyInstanceType(value InstanceType) InstanceType {
	switch InstanceType(strings.ToLower(strings.TrimSpace(string(value)))) {
	case InstanceTypeMCP:
		return InstanceTypeMCP
	case InstanceTypeAgent, InstanceTypeA2A:
		return InstanceTypeA2A
	default:
		return InstanceTypeMicroservice
	}
}

// InstanceTypeGauge 是可选的 InstanceType 指标能力。
// 独立接口避免给既有 InstanceGauge 实现增加必选方法。
type InstanceTypeGauge interface {
	GetInstanceType() InstanceType
}

// InstanceGauge 针对单个实例的单次评估指标.
type InstanceGauge interface {
	// GetNamespace 获取服务的命名空间
	GetNamespace() string
	// GetService 获取服务名
	GetService() string
	// GetAPI 获取调用api
	GetAPI() ApiOperation
	// GetHost 实例的节点信息
	GetHost() string
	// GetPort 实例的端口信息
	GetPort() int
	// GetRetStatus 实例的调用返回状态
	GetRetStatus() RetStatus
	// GetCircuitBreakerStatus 实例的熔断状态
	GetCircuitBreakerStatus() CircuitBreakerStatus
	// GetRetCodeValue 实例的返回码
	GetRetCodeValue() int32
	// GetDelay 调用时延
	GetDelay() *time.Duration
	// GetDelayRange 调用时延
	GetDelayRange() ApiDelayRange
	// GetCalledInstance 获取被调节点
	GetCalledInstance() Instance
	// Validate 检测指标是否合法
	Validate() error
}

// MetricType 统计类型.
type MetricType int

const (
	SDKAPIStat MetricType = iota
	ServiceStat
	InstanceStat
	SDKCfgStat
	CircuitBreakStat
	PluginAPIStat
	LoadBalanceStat
	RateLimitStat
	RouteStat
)

func DescMetricType(t MetricType) string {
	switch t {
	case SDKAPIStat:
		return "SDKAPIStat"
	case ServiceStat:
		return "ServiceStat"
	case InstanceStat:
		return "InstanceStat"
	case SDKCfgStat:
		return "SDKCfgStat"
	case CircuitBreakStat:
		return "CircuitBreakStat"
	case PluginAPIStat:
		return "PluginAPIStat"
	case LoadBalanceStat:
		return "LoadBalanceStat"
	case RateLimitStat:
		return "RateLimitStat"
	case RouteStat:
		return "RouteStat"
	default:
		return "Unknown"
	}
}

var metricTypes = HashSet{}

// ValidMetircType 检测是不是合法的统计类型.
func ValidMetircType(t MetricType) bool {
	return metricTypes.Contains(t)
}

// EmptyInstanceGauge instangeGauge的空实现.
type EmptyInstanceGauge struct{}

// GetNamespace 获取服务的命名空间
func (e EmptyInstanceGauge) GetNamespace() string {
	return ""
}

// GetService 获取服务名
func (e EmptyInstanceGauge) GetService() string {
	return ""
}

// GetHost 实例的节点信息
func (e EmptyInstanceGauge) GetHost() string {
	return ""
}

// GetPort 实例的端口信息
func (e EmptyInstanceGauge) GetPort() int {
	return -1
}

// GetRetStatus 实例的调用返回状态
func (e EmptyInstanceGauge) GetRetStatus() RetStatus {
	return RetFail
}

// GetCircuitBreakerStatus 实例的熔断状态
func (e EmptyInstanceGauge) GetCircuitBreakerStatus() CircuitBreakerStatus {
	return nil
}

// GetRetCodeValue 实例的返回码 ret code.
func (e EmptyInstanceGauge) GetRetCodeValue() int32 {
	return 0
}

// GetDelay 调用时延 delay.
func (e EmptyInstanceGauge) GetDelay() *time.Duration {
	return nil
}

// GetAPI api.
func (e EmptyInstanceGauge) GetAPI() ApiOperation {
	return ApiOperationMax
}

// Validate 校验.
func (e EmptyInstanceGauge) Validate() error {
	return nil
}

// GetCalledInstance 获取被调节点.
func (e EmptyInstanceGauge) GetCalledInstance() Instance {
	return nil
}

// GetDelayRange 调用时延.
func (e EmptyInstanceGauge) GetDelayRange() ApiDelayRange {
	return ApiDelayMax
}

// GetInstanceType 返回微服务零值。
func (e EmptyInstanceGauge) GetInstanceType() InstanceType {
	return InstanceTypeMicroservice
}

// ApiOperation 命名类型，标识具体的API类型.
type ApiOperation int

// String ToString方法.
func (a ApiOperation) String() string {
	return apiOperationPresents[a]
}

// API标识.
const (
	ApiGetOneInstance ApiOperation = iota
	ApiGetInstances
	ApiGetRouteRule
	ApiRegister
	ApiDeregister
	ApiHeartbeat
	ApiGetQuota
	ApiGetAllInstances
	ApiUpdateServiceCallResult
	ApiServices
	ApiInitCalleeServices
	ApiProcessRouters
	ApiProcessLoadBalance
	// ApiOperationMax 这个必须在最下面
	ApiOperationMax
	// 新增 API 调用标识
	ApiGetCircuitBreakerRule
	ApiGetRateLimitRule
	ApiGetNearbyRouteRule
	ApiGetLosslessRule
	ApiGetBlockAllowRule
	ApiGetLane
)

// API标识到别名.
var (
	apiOperationPresents = map[ApiOperation]string{
		ApiGetOneInstance:          "Consumer::GetOneInstance",
		ApiGetInstances:            "Consumer::GetInstances",
		ApiGetRouteRule:            "Consumer::GetRouteRule",
		ApiGetAllInstances:         "Consumer::GetAllInstances",
		ApiRegister:                "Provider::Register",
		ApiDeregister:              "Provider::Deregister",
		ApiHeartbeat:               "Provider::Heartbeat",
		ApiGetQuota:                "Limit::GetQuota",
		ApiUpdateServiceCallResult: "Consumer::UpdateServiceCallResult",
		ApiServices:                "Consumer::GetServices",
		ApiInitCalleeServices:      "Consumer::InitCalleeServices",
		ApiProcessRouters:          "Router::ProcessRouters",
		ApiProcessLoadBalance:      "Router::ProcessLoadBalance",
		ApiGetCircuitBreakerRule:   "Consumer::GetCircuitBreakerRule",
		ApiGetRateLimitRule:        "Consumer::GetRateLimitRule",
		ApiGetNearbyRouteRule:      "Consumer::GetNearbyRouteRule",
		ApiGetLosslessRule:         "Consumer::GetLosslessRule",
		ApiGetBlockAllowRule:       "Consumer::GetBlockAllowRule",
		ApiGetLane:                 "Consumer::GetLane",
	}
)

// ApiDelayRange API延时范围.
type ApiDelayRange int

// API延时范围常量.
const (
	ApiDelayBelow50 ApiDelayRange = iota
	ApiDelayBelow100
	ApiDelayBelow150
	ApiDelayBelow200
	ApiDelayOver200
	ApiDelayMax
)

var apiDelayPresents = map[ApiDelayRange]string{
	ApiDelayBelow50:  "[0ms,50ms)",
	ApiDelayBelow100: "[50ms,100ms)",
	ApiDelayBelow150: "[100ms,150ms)",
	ApiDelayBelow200: "[150ms,200ms)",
	ApiDelayOver200:  "[200ms,)",
}

// String ToString方法.
func (a ApiDelayRange) String() string {
	return apiDelayPresents[a]
}

const (
	timeRange    = 50 * time.Millisecond
	maxTimeRange = 200 * time.Millisecond
)

// GetApiDelayRange 获取api时延范围.
func GetApiDelayRange(delay time.Duration) ApiDelayRange {
	if delay > maxTimeRange {
		delay = maxTimeRange
	}
	diff := delay.Nanoseconds() / timeRange.Nanoseconds()
	return ApiDelayRange(diff)
}

// init 初始化.
func init() {
	metricTypes.Add(SDKAPIStat)
	metricTypes.Add(ServiceStat)
	metricTypes.Add(SDKCfgStat)
	metricTypes.Add(InstanceStat)
	metricTypes.Add(CircuitBreakStat)
	metricTypes.Add(PluginAPIStat)
	metricTypes.Add(LoadBalanceStat)
	metricTypes.Add(RateLimitStat)
	metricTypes.Add(RouteStat)
}
