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

package pb

import (
	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"

	"github.com/polarismesh/polaris-go/pkg/log"
	"github.com/polarismesh/polaris-go/pkg/model"
)

// AgentServicesProto 是写入本地缓存的 AI Agent 服务目录。
// It deliberately does not implement model.Services so Agent catalogs cannot
// notify ordinary GetServices watchers.
type AgentServicesProto struct {
	initialized bool
	revision    string
	hashValue   uint64
	namespace   string
	services    []model.AgentServiceSummary
	// CacheLoaded 标记该目录是否从持久化文件加载。
	CacheLoaded int32
}

// NewAgentServicesProto converts a validated Agent catalog response to a cache value.
func NewAgentServicesProto(resp *apiservice.DiscoverResponse, baseLogger log.Logger) *AgentServicesProto {
	value := &AgentServicesProto{}
	if resp == nil {
		return value
	}
	value.initialized = true
	value.namespace = resp.GetService().GetNamespace().GetValue()
	value.revision = resp.GetService().GetRevision().GetValue()
	value.services = make([]model.AgentServiceSummary, 0, len(resp.GetServices()))
	for _, service := range resp.GetServices() {
		metadata := make(map[string]string, len(service.GetMetadata()))
		for key, item := range service.GetMetadata() {
			metadata[key] = item
		}
		value.services = append(value.services, model.AgentServiceSummary{
			Namespace: service.GetNamespace().GetValue(),
			Name:      service.GetName().GetValue(),
			Type:      model.ServiceTypeAIAgent,
			Metadata:  metadata,
		})
	}
	hashValue, err := model.GetCrc64Hash(value.revision)
	if err != nil {
		baseLogger.Errorf("fail to calc crc64 hash for Agent services: %v", err)
	}
	value.hashValue = hashValue
	return value
}

// GetType returns the dedicated Agent services cache event type.
func (s *AgentServicesProto) GetType() model.EventType {
	return model.EventAgentServices
}

// IsInitialized reports whether the cache value contains a catalog snapshot.
func (s *AgentServicesProto) IsInitialized() bool {
	return s.initialized
}

// IsNotExists reports whether the catalog resource was removed.
func (s *AgentServicesProto) IsNotExists() bool {
	return false
}

// GetRevision returns the server catalog revision.
func (s *AgentServicesProto) GetRevision() string {
	return s.revision
}

// GetHashValue returns the hash of the server catalog revision.
func (s *AgentServicesProto) GetHashValue() uint64 {
	return s.hashValue
}

// GetNamespace returns the catalog namespace.
func (s *AgentServicesProto) GetNamespace() string {
	return s.namespace
}

// GetServices returns an independent copy of the cached Agent summaries.
func (s *AgentServicesProto) GetServices() []model.AgentServiceSummary {
	services := make([]model.AgentServiceSummary, 0, len(s.services))
	for _, service := range s.services {
		metadata := make(map[string]string, len(service.Metadata))
		for key, value := range service.Metadata {
			metadata[key] = value
		}
		service.Metadata = metadata
		services = append(services, service)
	}
	return services
}
