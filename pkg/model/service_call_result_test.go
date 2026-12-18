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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestServiceCallResult_SetTimestamp 测试场景：SetTimestamp 链式设置时间戳，GetTimestamp 取回原值。
// 前置条件：构造空 ServiceCallResult。
// 预期结果：SetTimestamp 返回自身指针，GetTimestamp 返回设置的值。
func TestServiceCallResult_SetTimestamp(t *testing.T) {
	r := &ServiceCallResult{}
	now := time.Date(2026, 7, 17, 15, 30, 0, 0, time.UTC)
	got := r.SetTimestamp(now)
	assert.Same(t, r, got, "SetTimestamp should return receiver for chaining")
	assert.Equal(t, now, r.GetTimestamp())
	// 默认零值
	assert.True(t, (&ServiceCallResult{}).GetTimestamp().IsZero())
}

// TestServiceCallResult_SetCalledIP 测试场景：SetCalledIP 链式设置主调 IP，复用 CalledIP 字段。
// 前置条件：构造空 ServiceCallResult。
// 预期结果：SetCalledIP 返回自身指针，CalledIP 字段被正确设置。
func TestServiceCallResult_SetCalledIP(t *testing.T) {
	r := &ServiceCallResult{}
	got := r.SetCalledIP("10.0.1.5")
	assert.Same(t, r, got, "SetCalledIP should return receiver for chaining")
	assert.Equal(t, "10.0.1.5", r.CalledIP)
}

// TestServiceCallResult_SetCallerService 测试场景：SetCallerService 复用 SourceService 字段，
// GetCallerService/GetCallerNamespace 能正确读取。
// 前置条件：构造空 ServiceCallResult。
// 预期结果：SetCallerService 返回自身指针；设置后 GetCallerService/GetCallerNamespace 返回主调信息；
// 未设置时两者返回空串。
func TestServiceCallResult_SetCallerService(t *testing.T) {
	r := &ServiceCallResult{}
	info := &ServiceInfo{Namespace: "Production", Service: "order-service"}
	got := r.SetCallerService(info)
	assert.Same(t, r, got, "SetCallerService should return receiver for chaining")
	assert.Same(t, info, r.SourceService)
	assert.Equal(t, "order-service", r.GetCallerService())
	assert.Equal(t, "Production", r.GetCallerNamespace())

	// 未设置 SourceService 时返回空串，不 panic
	empty := &ServiceCallResult{}
	assert.Equal(t, "", empty.GetCallerService())
	assert.Equal(t, "", empty.GetCallerNamespace())
}

// TestServiceCallResult_ToolName 测试场景：ToolName 的初始值、读写、清空、链式返回和 nil 接收者。
// 前置条件：构造空 ServiceCallResult，以及 nil 接收者。
// 预期结果：未设置时返回空串；SetToolName 返回自身指针并按原值写入；清空后回到空串；
// nil 接收者读取返回空串、写入返回 nil 且不 panic。
func TestServiceCallResult_ToolName(t *testing.T) {
	r := &ServiceCallResult{}
	assert.Equal(t, "", r.GetToolName(), "未设置时应返回空串")

	got := r.SetToolName("search_doc")
	assert.Same(t, r, got, "SetToolName should return receiver for chaining")
	assert.Equal(t, "search_doc", r.GetToolName())
	assert.Equal(t, "search_doc", r.ToolName)

	// 清空后回到零值
	assert.Same(t, r, r.SetToolName(""))
	assert.Equal(t, "", r.GetToolName())

	// nil 接收者不 panic
	var nilResult *ServiceCallResult
	assert.Equal(t, "", nilResult.GetToolName())
	assert.Nil(t, nilResult.SetToolName("search_doc"))
}

// TestServiceCallResult_HTTPStatusAndCompletedAt 测试场景：HTTPStatus 与 CompletedAt 的零值、读写和 nil 接收者。
// 前置条件：构造空 ServiceCallResult 与 nil 接收者。
// 预期结果：未设置时分别为 0 和零值时间；setter 返回自身指针并写入原值；nil 接收者不 panic。
func TestServiceCallResult_HTTPStatusAndCompletedAt(t *testing.T) {
	r := &ServiceCallResult{}
	assert.Equal(t, 0, r.GetHTTPStatus())
	assert.True(t, r.GetCompletedAt().IsZero())

	completedAt := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	assert.Same(t, r, r.SetHTTPStatus(503))
	assert.Same(t, r, r.SetCompletedAt(completedAt))
	assert.Equal(t, 503, r.GetHTTPStatus())
	assert.Equal(t, completedAt, r.GetCompletedAt())

	// 未知状态回到 0
	assert.Equal(t, 0, r.SetHTTPStatus(0).GetHTTPStatus())

	var nilResult *ServiceCallResult
	assert.Equal(t, 0, nilResult.GetHTTPStatus())
	assert.True(t, nilResult.GetCompletedAt().IsZero())
	assert.Nil(t, nilResult.SetHTTPStatus(500))
	assert.Nil(t, nilResult.SetCompletedAt(completedAt))
}
