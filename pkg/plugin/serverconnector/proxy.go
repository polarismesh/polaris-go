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

	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"

	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin"
	"github.com/polarismesh/polaris-go/pkg/plugin/common"
	"github.com/polarismesh/polaris-go/pkg/sdk"
)

// Proxy is a plugin that proxy requests to a remote server.
type Proxy struct {
	ServerConnector
	engine sdk.Engine
}

// SetRealPlugin 设置
func (p *Proxy) SetRealPlugin(plug plugin.Plugin, engine sdk.Engine) {
	p.ServerConnector = plug.(ServerConnector)
	p.engine = engine
}

// RegisterServiceHandler proxy ServerConnector RegisterServiceHandler
func (p *Proxy) RegisterServiceHandler(handler *ServiceEventHandler) error {
	err := p.ServerConnector.RegisterServiceHandler(handler)
	return err
}

// DeRegisterServiceHandler proxy ServerConnector DeRegisterServiceHandler
func (p *Proxy) DeRegisterServiceHandler(key *model.ServiceEventKey) error {
	err := p.ServerConnector.DeRegisterServiceHandler(key)
	return err
}

// RegisterInstance proxy ServerConnector RegisterInstance
func (p *Proxy) RegisterInstance(req *model.InstanceRegisterRequest, header map[string]string) (*model.InstanceRegisterResponse, error) {
	result, err := p.ServerConnector.RegisterInstance(req, header)
	return result, err
}

// Heartbeat proxy ServerConnector Heartbeat
func (p *Proxy) Heartbeat(instance *model.InstanceHeartbeatRequest) error {
	err := p.ServerConnector.Heartbeat(instance)
	return err
}

// ReportClient proxy ServerConnector ReportClient
func (p *Proxy) ReportClient(req *model.ReportClientRequest) (*model.ReportClientResponse, error) {
	result, err := p.ServerConnector.ReportClient(req)
	return result, err
}

// WatchClientEvents proxy ServerConnector WatchClientEvents
func (p *Proxy) WatchClientEvents() (ClientEventStream, error) {
	return p.ServerConnector.WatchClientEvents()
}

// UpdateServers proxy ServerConnector UpdateServers
func (p *Proxy) UpdateServers(key *model.ServiceEventKey) error {
	err := p.ServerConnector.UpdateServers(key)
	return err
}

// ReportServiceContract proxy ServiceContractConnector ReportServiceContract。
func (p *Proxy) ReportServiceContract(
	req *apiservice.ServiceContract, timeout time.Duration,
) (*apiservice.ServiceContract, error) {
	connector, ok := p.ServerConnector.(ServiceContractConnector)
	if !ok {
		return nil, model.NewSDKError(model.ErrCodeMCPNotConfigured, nil,
			"server connector does not support Service Contract")
	}
	return connector.ReportServiceContract(req, timeout)
}

// GetServiceContract proxy ServiceContractConnector GetServiceContract。
func (p *Proxy) GetServiceContract(
	req *apiservice.ServiceContract, timeout time.Duration,
) (*apiservice.ServiceContract, error) {
	connector, ok := p.ServerConnector.(ServiceContractConnector)
	if !ok {
		return nil, model.NewSDKError(model.ErrCodeMCPNotConfigured, nil,
			"server connector does not support Service Contract")
	}
	return connector.GetServiceContract(req, timeout)
}

// DiscoverAgent proxy AgentDiscoveryConnector DiscoverAgent。
func (p *Proxy) DiscoverAgent(
	ctx context.Context, req *apiservice.DiscoverRequest,
) (*apiservice.DiscoverResponse, error) {
	connector, ok := p.ServerConnector.(AgentDiscoveryConnector)
	if !ok {
		return nil, model.NewSDKError(model.ErrCodeAgentDiscoveryUnsupported, nil,
			"server connector does not support Agent discovery")
	}
	return connector.DiscoverAgent(ctx, req)
}

// init 注册proxy
func init() {
	plugin.RegisterPluginProxy(common.TypeServerConnector, &Proxy{})
}
