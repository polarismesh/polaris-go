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

package serverconnector

import (
	"context"
	"time"

	"github.com/golang/protobuf/proto"
	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"

	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin"
	"github.com/polarismesh/polaris-go/pkg/plugin/common"
)

// ServiceEvent 事件对象
type ServiceEvent struct {
	// 服务
	model.ServiceEventKey
	// 事件对象值
	Value proto.Message
	// 服务错误
	Error model.SDKError
}

// EventHandler 事件回调handler
type EventHandler interface {
	// OnServiceUpdate 回调函数接口
	// 返回缓存值是否已经被清理(对于服务被剔除，或者首次服务拉取失败，会返回true)
	OnServiceUpdate(*ServiceEvent)
	// GetRevision 获取缓存版本号
	GetRevision() string
	// GetBusiness 获取业务
	GetBusiness() string
}

// ServiceEventHandler 服务事件回调结构
type ServiceEventHandler struct {
	*model.ServiceEventKey
	// 目标发现集群，对于系统服务，需要使用默认集群来进行发现
	TargetCluster config.ClusterType
	// 服务的定期刷新时间，默认1s
	RefreshInterval time.Duration
	// 服务事件处理句柄
	Handler EventHandler
}

// MessageCallBack stream模式的PB消息回调
type MessageCallBack interface {
	// OnResponse 收到应答后回调
	OnResponse(proto.Message)
}

// ServerConnector 【扩展点接口】server代理，封装了server对接的逻辑
type ServerConnector interface {
	plugin.Plugin
	// RegisterServiceHandler 注册服务监听器
	// 异常场景：当key不合法或者sdk已经退出过程中，则返回error
	RegisterServiceHandler(*ServiceEventHandler) error
	// DeRegisterServiceHandler 反注册事件监听器
	// 异常场景：当sdk已经退出过程中，则返回error
	DeRegisterServiceHandler(*model.ServiceEventKey) error
	// RegisterInstance 同步注册服务
	RegisterInstance(req *model.InstanceRegisterRequest, header map[string]string) (*model.InstanceRegisterResponse, error)
	// DeregisterInstance 同步反注册服务
	DeregisterInstance(instance *model.InstanceDeRegisterRequest) error
	// Heartbeat 心跳上报
	Heartbeat(instance *model.InstanceHeartbeatRequest) error
	// ReportClient 上报客户端信息
	// 异常场景：当sdk已经退出过程中，则返回error
	// 异常场景：当服务端不可用或者上报失败，则返回error，调用者需进行重试
	ReportClient(*model.ReportClientRequest) (*model.ReportClientResponse, error)
	// UpdateServers 更新服务端地址
	// 异常场景：当地址列表为空，或者地址全部连接失败，则返回error，调用者需进行重试
	UpdateServers(key *model.ServiceEventKey) error
	// WatchClientEvents 建立 WatchClientEvents 双向流，用于接收服务端 PUSH 查询并回 ACK。
	// 返回的流由调用方持有，用完后必须调用 Close 释放底层连接；流建立失败返回 error。
	WatchClientEvents() (ClientEventStream, error)
}

// ServiceContractConnector 是支持 Service Contract 读写的可选 ServerConnector 能力。
// 独立扩展接口避免破坏已有第三方 ServerConnector 实现。
type ServiceContractConnector interface {
	// ReportServiceContract 创建或更新 Service Contract。
	ReportServiceContract(
		req *apiservice.ServiceContract, timeout time.Duration,
	) (*apiservice.ServiceContract, error)
	// GetServiceContract 查询 Service Contract。
	GetServiceContract(
		req *apiservice.ServiceContract, timeout time.Duration,
	) (*apiservice.ServiceContract, error)
}

// AgentDiscoveryConnector 是支持 Agent 服务目录查询的可选 ServerConnector 能力。
// 独立扩展接口避免破坏已有第三方 ServerConnector 实现。
type AgentDiscoveryConnector interface {
	// DiscoverAgent 使用调用方 Context 发起一次独立的 Agent 服务目录查询。
	DiscoverAgent(
		ctx context.Context, req *apiservice.DiscoverRequest,
	) (*apiservice.DiscoverResponse, error)
}

// ClientEventStream WatchClientEvents 双向流封装。
// 调用方持有并在用完后调用 Close 释放底层连接，避免连接泄漏。
type ClientEventStream interface {
	// Send 上行 ClientEvent（WATCH 首帧或 ACK）
	Send(*apiservice.ClientEvent) error
	// Recv 接收服务端下行的 PUSH 事件，流关闭或出错时返回 error
	Recv() (*apiservice.ClientEvent, error)
	// Close 关闭双向流并释放底层连接与上下文
	Close() error
}

// 初始化
func init() {
	plugin.RegisterPluginInterface(common.TypeServerConnector, new(ServerConnector))
}
