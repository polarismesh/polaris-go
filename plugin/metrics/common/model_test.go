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
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/polarismesh/polaris-go/pkg/model"
)

type metricInstance struct {
	model.Instance
}

func (m *metricInstance) GetNamespace() string { return "Production" }
func (m *metricInstance) GetService() string   { return "search-mcp" }
func (m *metricInstance) GetHost() string      { return "127.0.0.1" }
func (m *metricInstance) GetPort() uint32      { return 8080 }
func (m *metricInstance) GetLogicSet() string  { return "" }

func TestNormalizeV2InstanceType(t *testing.T) {
	for _, test := range []struct {
		input    model.InstanceType
		expected model.InstanceType
	}{
		{"", model.InstanceTypeMicroservice},
		{model.InstanceTypeMCP, model.InstanceTypeMCP},
		{model.InstanceTypeA2A, model.InstanceTypeAgent},
		{model.InstanceTypeAgent, model.InstanceTypeAgent},
		{"caller-controlled", model.InstanceTypeMicroservice},
	} {
		assert.Equal(t, test.expected, NormalizeV2InstanceType(test.input), "input=%q", test.input)
	}
}

func TestConvertInsGaugeToLabelsInstanceType(t *testing.T) {
	for _, test := range []struct {
		input    model.InstanceType
		expected string
	}{
		{"", string(model.InstanceTypeMicroservice)},
		{model.InstanceTypeMCP, string(model.InstanceTypeMCP)},
		{model.InstanceTypeAgent, string(model.InstanceTypeA2A)},
		{"a2a", string(model.InstanceTypeA2A)},
		{"caller-controlled", string(model.InstanceTypeMicroservice)},
	} {
		gauge := &model.ServiceCallResult{CalledInstance: &metricInstance{}, InstanceType: test.input}
		labels := ConvertInsGaugeToLabels(gauge, "127.0.0.1")
		assert.Equal(t, test.expected, labels[CalleeInstanceType])
	}
	assert.Contains(t, ServiceCallLabelOrder, CalleeInstanceType)
}

func TestConvertInsGaugeToLabelsCalleeTool(t *testing.T) {
	for _, test := range []struct {
		name         string
		instanceType model.InstanceType
		toolName     string
		expected     string
	}{
		{"mcp tool", model.InstanceTypeMCP, "search_doc", "search_doc"},
		{"a2a empty tool", model.InstanceTypeA2A, "", ""},
		{"microservice empty tool", "", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			gauge := &model.ServiceCallResult{
				CalledInstance: &metricInstance{},
				InstanceType:   test.instanceType,
				ToolName:       test.toolName,
			}
			labels := ConvertInsGaugeToLabels(gauge, "127.0.0.1")
			// 用存在位断言标签键真实生成，缺失键读到空串不算通过
			value, ok := labels[CalleeTool]
			assert.True(t, ok, "callee_tool 标签键必须存在")
			assert.Equal(t, test.expected, value)
		})
	}
	assert.Contains(t, ServiceCallLabelOrder, CalleeTool)
	// callee_tool 紧随 callee_method，统计签名与 GaugeVec 注册顺序保持稳定
	for i := 0; i < len(ServiceCallLabelOrder)-1; i++ {
		if ServiceCallLabelOrder[i] == CalleeMethod {
			assert.Equal(t, CalleeTool, ServiceCallLabelOrder[i+1])
			return
		}
	}
	t.Fatalf("ServiceCallLabelOrder 未包含 %s", CalleeMethod)
}
