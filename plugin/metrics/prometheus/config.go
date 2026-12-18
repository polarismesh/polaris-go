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
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/polarismesh/polaris-go/pkg/plugin"
)

func init() {
	plugin.RegisterConfigurablePlugin(&PrometheusReporter{}, &Config{})
}

const (
	defaultReportInterval       = 1 * time.Minute
	defaultMetricPort           = 28080
	defaultPushGatewayNamespace = "Polaris"
	defaultPushGatewayService   = "polaris.pushgateway"
	// pushErrLogInterval push 失败日志收敛间隔：首次 ERROR，后续同一错误每 30s 一次 WARN
	pushErrLogInterval = 30 * time.Second
)

// Config prometheus 的配置
type Config struct {
	Type     string        `yaml:"type"`
	IP       string        `yaml:"metricHost"`
	PortStr  string        `yaml:"metricPort"`
	port     int           `yaml:"-"`
	Interval time.Duration `yaml:"interval"`
	// Address is the Pushgateway HTTP(S) base URL, optionally including a proxy path, or host:port.
	Address string `yaml:"address"`
	// pushgateway 服务发现配置：仅 push 模式 + address 为空时生效，
	// 通过 Polaris 服务发现懒解析地址。
	PushGatewayNamespace string `yaml:"pushGatewayNamespace"`
	PushGatewayService   string `yaml:"pushGatewayService"`
	// PushByInstanceType 在 v1 中为 MCP 和 Agent 同时使用 callee_instance_type
	// 和 instance（SDKContextID）作为分组标签。普通微服务、限流和熔断只按
	// instance 分组。默认关闭。
	PushByInstanceType bool `yaml:"pushByInstanceType"`
	// PushGatewayBatchSemantics 确认接收端实现 v2 批次语义：按
	// (SDKContextID, callee_instance_type, batch_id) 幂等，并按完成分钟累加。
	// reportVersion 2 的 push 模式必须显式开启；标准 Pushgateway 的 PUT 会覆盖同分组，不满足该契约。
	PushGatewayBatchSemantics bool `yaml:"pushGatewayBatchSemantics"`
	// ReportVersion 指标口径版本，缺省 1。2 表示 v2 七项服务调用指标：
	// 总耗时、4xx/5xx 和最小耗时，按窗口封存，不为空闲序列补 0。
	ReportVersion int `yaml:"reportVersion"`
}

// Verify verify config
func (c *Config) Verify() error {
	if c.ReportVersion != 0 && c.ReportVersion != 1 && c.ReportVersion != 2 {
		return fmt.Errorf("prometheus reportVersion must be 1 or 2, got %d", c.ReportVersion)
	}
	if c.Interval < 0 {
		return fmt.Errorf("prometheus interval must be positive, got %s", c.Interval)
	}
	if c.Type == _metricsPush && c.ReportVersion == 2 && !c.PushGatewayBatchSemantics {
		return fmt.Errorf("prometheus reportVersion 2 push mode requires pushGatewayBatchSemantics=true " +
			"for a Polaris Pushgateway with idempotent batch support")
	}
	if c.Type == _metricsPush && strings.TrimSpace(c.Address) != "" {
		_, err := parsePushGatewayAddress(c.Address)
		return err
	}
	return nil
}

// SetDefault Setting defaults
func (c *Config) SetDefault() {
	if c.Type == "" {
		c.Type = "pull"
	}
	if c.PortStr == "" {
		c.port = defaultMetricPort
	} else {
		port, _ := strconv.ParseInt(c.PortStr, 10, 64)
		c.port = int(port)
	}
	if c.Interval == 0 {
		c.Interval = 15 * time.Second
	}
	if c.PushGatewayNamespace == "" {
		c.PushGatewayNamespace = defaultPushGatewayNamespace
	}
	if c.PushGatewayService == "" {
		c.PushGatewayService = defaultPushGatewayService
	}
	if c.ReportVersion == 0 {
		c.ReportVersion = 1
	}
}
