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

package inmemory

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golang/protobuf/proto"
	"github.com/modern-go/reflect2"
	apimodel "github.com/polarismesh/specification/source/go/api/v1/model"
	apiservice "github.com/polarismesh/specification/source/go/api/v1/service_manage"

	"github.com/polarismesh/polaris-go/internal/agentdiscovery"
	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/log"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/model/local"
	"github.com/polarismesh/polaris-go/pkg/model/pb"
	"github.com/polarismesh/polaris-go/pkg/plugin"
	"github.com/polarismesh/polaris-go/pkg/plugin/common"
	"github.com/polarismesh/polaris-go/pkg/plugin/loadbalancer"
	"github.com/polarismesh/polaris-go/pkg/plugin/localregistry"
	"github.com/polarismesh/polaris-go/pkg/plugin/serverconnector"
	"github.com/polarismesh/polaris-go/pkg/plugin/servicerouter"
	"github.com/polarismesh/polaris-go/pkg/sdk"
	lrplug "github.com/polarismesh/polaris-go/plugin/localregistry/common"
)

const (
	name               = "inmemory"
	emptyReplaceHolder = "<empty>"
	// agentCatalogBackupMaxAge bounds persisted Agent catalogs written by other connector scopes.
	agentCatalogBackupMaxAge = 7 * 24 * time.Hour
)

// 注意：emptyInstance、emptyRule、emptyRuleInNetworkError 已迁移为 LocalCache 的实例字段，
// 在 Init 方法中使用上下文 logger 初始化，以支持日志携带客户端标识。

var (
	// 查询对象池
	svcEventPool = &sync.Pool{}
)

var _ localregistry.AgentDiscoveryCache = (*LocalCache)(nil)

// LocalCache 基于内存的本地缓存策略
type LocalCache struct {
	*plugin.PluginBase
	*common.RunContext
	// 这个锁的只有在服务新增或者删除时候触发，频率较小
	servicesMutex          *sync.RWMutex
	serviceWatchers        map[model.ServiceEventKey]int32
	serviceMap             *sync.Map
	connector              serverconnector.ServerConnector
	serviceRefreshInterval time.Duration
	serviceExpireTime      time.Duration
	persistEnable          bool
	persistDir             string
	persistTasks           *sync.Map
	persistTaskChan        chan struct{}
	persistFlushMu         sync.Mutex
	cachePersistHandler    *lrplug.CachePersistHandler
	eventToCacheHandlers   map[model.EventType]CacheHandlers
	// 系统服务集合，用于比对本地缓存
	serverServicesSet   map[model.ServiceKey]clusterAndInterval
	agentDiscoveryScope string
	// agentRegistryMu serializes catalog registration and eviction so a deregistration
	// always targets the task instance bound to the evicted cache object.
	agentRegistryMu sync.Mutex
	globalCtx       sdk.ValueContext
	// 插件工厂
	plugins plugin.Supplier
	// 主流程engine
	engine sdk.Engine
	// 服务到服务级插件映射
	svcToPluginValues map[model.ServiceKey]*pb.SvcPluginValues
	// 命名空间到服务级插件映射，比如针对Polaris命名空间下的服务，都使用元数据路由
	namespaceToPluginValues map[string]*pb.SvcPluginValues
	// 首次拉取是否使用缓存文件
	startUseFileCache bool
	// pushEmptyProtection 实例推空保护开关
	pushEmptyProtection bool
	// 缓存文件的有效时间
	cacheFromPersistAvailableInterval time.Duration
	// 上下文日志
	logCtx *log.ContextLogger
	// 空占位对象，使用上下文 logger 初始化
	emptyInstance           *pb.ServiceInstancesInProto
	emptyRule               *pb.ServiceRuleInProto
	emptyRuleInNetworkError *pb.ServiceRuleInProto
}

// 系统服务集群及刷新间隔信息
type clusterAndInterval struct {
	clsType  config.ClusterType
	interval time.Duration
}

// Type 插件类型
func (g *LocalCache) Type() common.Type {
	return common.TypeLocalRegistry
}

// Name 插件名，一个类型下插件名唯一
func (g *LocalCache) Name() string {
	return name
}

// Destroy 销毁插件
func (g *LocalCache) Destroy() error {
	err := g.PluginBase.Destroy()
	if err != nil {
		return err
	}
	err = g.RunContext.Destroy()
	if err != nil {
		return err
	}
	// Drain accepted backup writes before the context goes away.
	g.flushPersistTasks()
	return nil
}

// 构建系统服务集合
func (g *LocalCache) buildServerServiceSet(clsTypeToConfig map[config.ClusterType]config.ClusterService) {
	g.serverServicesSet = make(map[model.ServiceKey]clusterAndInterval, 0)
	for clsType, clsConfig := range clsTypeToConfig {
		g.serverServicesSet[clsConfig.ServiceKey] = clusterAndInterval{
			clsType:  clsType,
			interval: clsConfig.ClusterConfig.GetRefreshInterval(),
		}
	}
}

// Init 初始化插件
func (g *LocalCache) Init(ctx *plugin.InitContext) error {
	g.RunContext = common.NewRunContext()
	g.PluginBase = plugin.NewPluginBase(ctx)
	connectorConfig := ctx.Config.GetGlobal().GetServerConnector()
	protocol := connectorConfig.GetProtocol()
	connectorPlugin, err := ctx.Plugins.GetPlugin(common.TypeServerConnector, protocol)
	if err != nil {
		return err
	}
	g.agentDiscoveryScope = agentdiscovery.CacheScope(connectorConfig.GetToken(), protocol, connectorConfig.GetAddresses())
	g.logCtx = ctx.ValueCtx.GetContextLogger()
	// 使用上下文 logger 初始化空占位对象
	g.emptyInstance = pb.NewServiceInstancesInProto(nil, nil, nil, nil, g.logCtx.GetBaseLogger())
	g.emptyRule = pb.NewServiceRuleInProto(nil, g.logCtx.GetBaseLogger())
	g.emptyRuleInNetworkError = pb.NewServiceRuleInProtoWithInitializeStatus(nil, true, g.logCtx.GetBaseLogger())
	g.pushEmptyProtection = ctx.Config.GetConsumer().GetLocalCache().GetPushEmptyProtection()
	g.servicesMutex = &sync.RWMutex{}
	g.serviceWatchers = make(map[model.ServiceEventKey]int32, 0)
	g.serviceRefreshInterval = ctx.Config.GetConsumer().GetLocalCache().GetServiceRefreshInterval()
	g.serviceExpireTime = ctx.Config.GetConsumer().GetLocalCache().GetServiceExpireTime()
	g.persistEnable = ctx.Config.GetConsumer().GetLocalCache().IsPersistEnable()
	g.persistDir = model.ReplaceHomeVar(ctx.Config.GetConsumer().GetLocalCache().GetPersistDir())
	g.logCtx.GetBaseLogger().Infof("LocalCache Real persistDir:%s", g.persistDir)
	g.persistTasks = &sync.Map{}
	g.persistTaskChan = make(chan struct{}, 1)
	g.connector = connectorPlugin.(serverconnector.ServerConnector)
	g.serviceMap = &sync.Map{}
	g.eventToCacheHandlers = make(map[model.EventType]CacheHandlers, 0)
	g.eventToCacheHandlers[model.EventInstances] = g.newServiceCacheHandler()
	g.eventToCacheHandlers[model.EventRouting] = g.newRuleCacheHandler()
	g.eventToCacheHandlers[model.EventNearbyRouteRule] = g.newNearByRouteRuleCacheHandler()
	g.eventToCacheHandlers[model.EventRateLimiting] = g.newRateLimitCacheHandler()
	g.eventToCacheHandlers[model.EventCircuitBreaker] = g.newCircuitBreakerCacheHandler()
	g.eventToCacheHandlers[model.EventFaultDetect] = g.newFaultDetectCacheHandler()
	g.eventToCacheHandlers[model.EventLossless] = g.newLosslessCacheHandler()
	g.eventToCacheHandlers[model.EventBlockAllowRule] = g.newBlockAllowRuleCacheHandler()
	g.eventToCacheHandlers[model.EventLane] = g.newLaneCacheHandler()
	// 批量服务
	g.eventToCacheHandlers[model.EventServices] = g.newServicesHandler()
	g.eventToCacheHandlers[model.EventAgentServices] = g.agentServicesHandlers()
	g.cacheFromPersistAvailableInterval = ctx.Config.GetConsumer().GetLocalCache().GetPersistAvailableInterval()
	g.cachePersistHandler, err = lrplug.NewCachePersistHandler(
		g.persistEnable,
		g.persistDir,
		ctx.Config.GetConsumer().GetLocalCache().GetPersistMaxWriteRetry(),
		ctx.Config.GetConsumer().GetLocalCache().GetPersistMaxReadRetry(),
		ctx.Config.GetConsumer().GetLocalCache().GetPersistRetryInterval(),
		g.logCtx)
	if err != nil {
		return err
	}
	g.plugins = ctx.Plugins
	g.globalCtx = ctx.ValueCtx
	clsTypeToSvcConfigs := config.GetServerServices(ctx.Config)
	g.svcToPluginValues = make(map[model.ServiceKey]*pb.SvcPluginValues, len(clsTypeToSvcConfigs))
	for clsType, svcConfig := range clsTypeToSvcConfigs {
		g.svcToPluginValues[svcConfig.ServiceKey] = g.toPluginValues(clsType)
	}
	g.namespaceToPluginValues = make(map[string]*pb.SvcPluginValues)
	g.namespaceToPluginValues[config.ServerNamespace] = g.toNamespacePluginValues()
	g.buildServerServiceSet(clsTypeToSvcConfigs)
	g.startUseFileCache = ctx.Config.GetConsumer().GetLocalCache().GetStartUseFileCache()
	return nil
}

// 打印有问题的cacheObject
func (g *LocalCache) logServiceMap() {
	logTicker := time.NewTicker(5 * time.Minute)
	defer logTicker.Stop()
	for {
		select {
		case <-g.Done():
			g.logCtx.GetBaseLogger().Infof("logServiceMap of inmemory localRegistry has been terminated")
			return
		case <-logTicker.C:
			g.serviceMap.Range(func(k, v interface{}) bool {
				svcKey := k.(model.ServiceEventKey)
				cacheObj := v.(*CacheObject)
				if reflect2.IsNil(cacheObj.value.Load()) {
					g.logCtx.GetBaseLogger().Warnf("%s, logServiceMap: %s cacheObject has nil value, createTime, %v,"+
						" hasRegistered, %d", g.GetSDKContextID(), svcKey, cacheObj.createTime,
						atomic.LoadUint32(&cacheObj.hasRegistered))
				}
				return true
			})
		}
	}
}

// Start 启动插件
func (g *LocalCache) Start() error {
	g.loadCacheFromFiles()
	go g.eliminateExpiredCache()
	go g.logServiceMap()
	return nil
}

// GetInstances 获取服务实例列表
func (g *LocalCache) GetInstances(svcKey *model.ServiceKey, includeCache bool,
	isInternalRequest bool) model.ServiceInstances {
	eventKey := poolGetSvcEventKey(svcKey, model.EventInstances)
	value, ok := g.serviceMap.Load(*eventKey)
	poolPutSvcEventKey(eventKey)
	if !ok {
		return g.emptyInstance
	}
	cacheObj := value.(*CacheObject)
	instances := g.getInstances(cacheObj, isInternalRequest)
	if nil == instances {
		return g.emptyInstance
	}

	if atomic.LoadUint32(&cacheObj.hasRemoteUpdated) > 0 {
		return instances
	}

	if includeCache {
		return instances
	}

	if g.startUseFileCache && atomic.LoadUint32(&cacheObj.cachePersistentAvailable) > 0 {
		return instances
	}

	return g.emptyInstance
}

// 获取服务实例列表
func (g *LocalCache) getInstances(cacheObject *CacheObject, isInternalRequest bool) *pb.ServiceInstancesInProto {
	value := cacheObject.LoadValue(!isInternalRequest)
	if nil == value {
		return nil
	}
	return value.(*pb.ServiceInstancesInProto)
}

// 删除服务信息，包括从注销监听和删除本地缓存信息
func (g *LocalCache) deleteService(svcKey *model.ServiceEventKey, oldValue interface{}) {
	g.logCtx.GetBaseLogger().Infof("%s, deregister %s", g.GetSDKContextID(), svcKey)
	_ = g.connector.DeRegisterServiceHandler(svcKey)
	g.serviceMap.Delete(*svcKey)
	if g.persistEnable {
		g.queuePersistTask(lrplug.ServiceEventKeyToFileName(*svcKey), &persistTask{op: deleteCache})
	}
}

func (g *LocalCache) logResourceChanged(resp *apiservice.DiscoverResponse, status CachedStatus, oldRevision string, newRevision string) {
	if status != CacheNotChanged {
		if len(oldRevision) == 0 {
			oldRevision = emptyReplaceHolder
		}
		if len(newRevision) == 0 {
			newRevision = emptyReplaceHolder
		}
		g.logCtx.GetCacheLogger().Infof(
			"service instances %s::%s has updated, compare status %s, old revision is %s, new revision is %s, "+
				"new response is %s",
			resp.GetService().GetNamespace().GetValue(), resp.GetService().GetName().GetValue(), status,
			oldRevision, newRevision, resp.String())
	}
}

func (g *LocalCache) compareResource(instValue interface{}, newValue proto.Message) CachedStatus {
	var oldRevision string
	var resp = newValue.(*apiservice.DiscoverResponse)
	var newRevision = resp.GetService().GetRevision().GetValue()
	var status CachedStatus

	var oldNotExists bool
	if reflect2.IsNil(instValue) || instValue.(model.RegistryValue).IsNotExists() {
		oldNotExists = true
	}

	// 判断是否未变更
	if resp.GetCode().GetValue() == uint32(apimodel.Code_DataNoChange) {
		if oldNotExists {
			status = CacheEmptyButNotChanged
		} else {
			status = CacheNotChanged
		}
		g.logResourceChanged(resp, status, oldRevision, newRevision)
		return status
	}
	// 判断是否已删除
	if resp.GetCode().GetValue() == uint32(apimodel.Code_NotFoundResource) {
		if oldNotExists {
			status = CacheDeleted
		} else {
			if registryValue := instValue.(model.RegistryValue); !registryValue.IsNotExists() {
				status = CacheDeleted
			} else {
				status = CacheNotChanged
			}
		}
		g.logResourceChanged(resp, status, oldRevision, newRevision)
		return status
	}
	if oldNotExists {
		status = CacheAdded
		g.logResourceChanged(resp, status, oldRevision, newRevision)
		return status
	}
	oldResource := instValue.(model.RegistryValue)
	oldRevision = oldResource.GetRevision()
	if oldRevision != newRevision {
		status = CacheChanged
	} else {
		status = CacheNotChanged
	}
	g.logResourceChanged(resp, status, oldRevision, newRevision)
	return status
}

// CreateDefaultInstanceLocalValue 创建默认的实例本地信息
func (g *LocalCache) CreateDefaultInstanceLocalValue(instID string) local.InstanceLocalValue {
	newLocalValue := local.NewInstanceLocalValue()
	eventHandlers := g.plugins.GetEventSubscribers(common.OnInstanceLocalValueCreated)
	if len(eventHandlers) == 0 {
		return newLocalValue
	}
	event := &common.PluginEvent{
		EventType: common.OnInstanceLocalValueCreated, EventObject: newLocalValue}
	for _, handler := range eventHandlers {
		_ = handler.Callback(event)
	}
	return newLocalValue
}

// PB对象转服务实例对象
func (g *LocalCache) messageToServiceInstances(cachedValue interface{}, value proto.Message,
	svcLocalValue local.ServiceLocalValue, cacheLoaded bool) model.RegistryValue {
	respInProto := value.(*apiservice.DiscoverResponse)
	svcKey := model.ServiceKey{
		Service:   respInProto.GetService().GetName().GetValue(),
		Namespace: respInProto.GetService().GetNamespace().GetValue(),
	}
	var pluginValues *pb.SvcPluginValues
	var ok bool
	pluginValues, ok = g.svcToPluginValues[svcKey]
	if !ok {
		pluginValues, ok = g.namespaceToPluginValues[svcKey.Namespace]
	}
	if nil == pluginValues {
		pluginValues = &pb.SvcPluginValues{}
	}
	var createLocalValueFunc = g.CreateDefaultInstanceLocalValue
	if !reflect2.IsNil(cachedValue) {
		svcInsts := cachedValue.(*pb.ServiceInstancesInProto)
		createLocalValueFunc = func(instId string) local.InstanceLocalValue {
			localValue := svcInsts.GetInstanceLocalValue(instId)
			if nil != localValue {
				return localValue
			}
			newLocalValue := g.CreateDefaultInstanceLocalValue("")
			return newLocalValue
		}
	}
	svcInstances := pb.NewServiceInstancesInProto(respInProto, createLocalValueFunc, pluginValues, svcLocalValue, g.logCtx.GetBaseLogger())
	if cacheLoaded {
		svcInstances.CacheLoaded = 1
	}
	return svcInstances
}

// 转换为北极星命名空间下的插件链
func (g *LocalCache) toNamespacePluginValues() *pb.SvcPluginValues {
	values := &pb.SvcPluginValues{}
	for _, router := range config.DefaultPolarisServicesRouterChain {
		routePlugin, err := g.plugins.GetPlugin(common.TypeServiceRouter, router)
		if err != nil {
			g.logCtx.GetBaseLogger().Errorf("fail to lookup plugin %s, error %v", router, err)
			continue
		}
		if nil == values.Routers {
			values.Routers = &servicerouter.RouterChain{}
		}
		values.Routers.Chain = append(values.Routers.Chain, routePlugin.(servicerouter.ServiceRouter))
	}
	return values
}

// 转换为服务级插件链
func (g *LocalCache) toPluginValues(clsType config.ClusterType) *pb.SvcPluginValues {
	values := &pb.SvcPluginValues{}
	for _, router := range config.DefaultServerServiceRouterChain {
		routePlugin, err := g.plugins.GetPlugin(common.TypeServiceRouter, router)
		if err != nil {
			g.logCtx.GetBaseLogger().Errorf("fail to lookup plugin %s, error %v", router, err)
			continue
		}
		if nil == values.Routers {
			values.Routers = &servicerouter.RouterChain{}
		}
		values.Routers.Chain = append(values.Routers.Chain, routePlugin.(servicerouter.ServiceRouter))
	}
	if lbStr, ok := config.DefaultServerServiceToLoadBalancer[clsType]; ok {
		lbPlugin, err := g.plugins.GetPlugin(common.TypeLoadBalancer, lbStr)
		if err != nil {
			g.logCtx.GetBaseLogger().Errorf("fail to lookup plugin %s, error %v", lbStr, err)
			return values
		}
		values.Loadbalancer = lbPlugin.(loadbalancer.LoadBalancer)
	}
	return values
}

// 创建服务缓存操作回调集合
func (g *LocalCache) newServiceCacheHandler() CacheHandlers {
	return CacheHandlers{
		CompareMessage:      g.compareResource,
		MessageToCacheValue: g.messageToServiceInstances,
		OnEventDeleted:      g.deleteService,
	}
}

// LoadInstances 发起实例查询
func (g *LocalCache) LoadInstances(svcKey *model.ServiceKey) (*common.Notifier, error) {
	g.logCtx.GetBaseLogger().Debugf("LoadInstances: %s", svcKey)
	svcEvKey := &model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Service: svcKey.Service, Namespace: svcKey.Namespace},
		Type:       model.EventInstances}
	svcEvKey.Type = model.EventInstances
	return g.loadRemoteValue(svcEvKey, g.eventToCacheHandlers[svcEvKey.Type])
}

// loadRemoteValue 通用远程查询逻辑
func (g *LocalCache) loadRemoteValue(svcKey *model.ServiceEventKey, handler CacheHandlers) (*common.Notifier, error) {
	if g.IsDestroyed() {
		return nil, model.NewSDKError(model.ErrCodeInvalidStateError, nil,
			"loadRemoteValue: LocalCache %s has been destroyed", name)
	}

	var actualSvcObject *CacheObject
	value, ok := g.serviceMap.Load(*svcKey)
	if !ok {
		svcObject := NewCacheObject(handler, g, svcKey)
		actualValue, _ := g.serviceMap.LoadOrStore(*svcKey, svcObject)
		actualSvcObject = actualValue.(*CacheObject)
	} else {
		actualSvcObject = value.(*CacheObject)
	}

	// 如果cas操作失败了，那么说明原本注册就是1，或者为0的时候由另一个协程设置成功了
	// 两种情况下都不需要自身再进行注册了
	if !atomic.CompareAndSwapUint32(&actualSvcObject.hasRegistered, 0, 1) {
		return actualSvcObject.GetNotifier(), nil
	}
	// 如果类型为实例，在加入了监听和serviceSet之后，创建ServiceLocalValue
	if svcKey.Type == model.EventInstances {
		createHandlers := g.plugins.GetEventSubscribers(common.OnServiceLocalValueCreated)
		if len(createHandlers) > 0 {
			event := &common.PluginEvent{
				EventType:   common.OnServiceLocalValueCreated,
				EventObject: actualSvcObject.svcLocalValue,
			}
			for _, h := range createHandlers {
				_ = h.Callback(event)
			}
		}
	}
	// 该服务下的头一个访问的，因此他发起向connector的监听操作
	svcEventHandler := &serverconnector.ServiceEventHandler{
		ServiceEventKey: svcKey,
		Handler:         actualSvcObject,
	}
	g.enhanceServiceEventHandler(svcEventHandler)
	g.logCtx.GetBaseLogger().Infof("%s, start to register event handler for %s", g.GetSDKContextID(), svcKey)
	err := g.connector.RegisterServiceHandler(svcEventHandler)
	g.logCtx.GetBaseLogger().Infof("%s, finish register event handler for %s, err %v", g.GetSDKContextID(), svcKey, err)
	if err != nil {
		// 出错了，这时候要清理自己，并通知已经注册的成员
		sdkErr, ok := err.(model.SDKError)
		if !ok {
			sdkErr = model.NewSDKError(model.ErrCodePluginError, err, "failed to register service handler")
		}
		actualSvcObject.MakeInValid(sdkErr)
		handler.OnEventDeleted(svcKey, actualSvcObject.LoadValue(false))
		return nil, err
	}
	return actualSvcObject.GetNotifier(), nil
}

// UpdateInstances 批量更新服务实例状态，properties存放的是状态值，当前支持2个key
// 对同一个key的更新，请保持线程安全
// 1. ReadyToServe: 故障熔断标识，true or false
// 2. DynamicWeight：动态权重值
func (g *LocalCache) UpdateInstances(svcUpdateReq *localregistry.ServiceUpdateRequest) error {
	_, ok := g.serviceMap.Load(model.ServiceEventKey{
		ServiceKey: svcUpdateReq.ServiceKey,
		Type:       model.EventInstances,
	})
	if !ok {
		return model.NewSDKError(model.ErrCodeAPIInstanceNotFound, nil,
			"UpdateInstances in %s: service %s not found", g.Name(), svcUpdateReq.ServiceKey)
	}
	if g.engine == nil {
		e, _ := g.globalCtx.GetValue(sdk.ContextKeyEngine)
		g.engine = e.(sdk.Engine)
	}
	for i := 0; i < len(svcUpdateReq.Properties); i++ {
		// 更新实例的本地信息，包括熔断状态、健康检测状态
		var cbStatusUpdated bool
		property := svcUpdateReq.Properties[i]
		instances := g.GetInstances(property.Service, true, true)
		svcInstancesInProto := instances.(*pb.ServiceInstancesInProto)
		var localValuesIntf local.InstanceLocalValue
		if len(property.ID) != 0 {
			localValuesIntf = svcInstancesInProto.GetInstanceLocalValue(property.ID)
		} else {
			localValuesIntf = svcInstancesInProto.GetInstanceLocalValueByEndpoint(property.Host, property.Port)
		}
		if nil == localValuesIntf {
			g.logCtx.GetBaseLogger().Warnf(
				"instance %s for service %s has been expired, update ignored", property.ID, *property.Service)
			continue
		}
		localValues := localValuesIntf.(*local.DefaultInstanceLocalValue)
		for k, v := range property.Properties {
			switch k {
			case localregistry.PropertyCircuitBreakerStatus:
				preCBStatus := localValues.GetCircuitBreakerStatus()
				nextCBStatus := v.(model.CircuitBreakerStatus)
				localValues.SetCircuitBreakerStatus(nextCBStatus)
				cbStatusUpdated = true
				if (nil != preCBStatus && preCBStatus.GetStatus() == nextCBStatus.GetStatus()) ||
					(nil == preCBStatus && nextCBStatus.GetStatus() == model.Close) {
					cbStatusUpdated = false
				}
			case localregistry.PropertyHealthCheckStatus:
				localValues.SetActiveDetectStatus(v.(model.ActiveDetectStatus))
			}
		}
		if cbStatusUpdated {
			svcInstancesInProto.ReloadServiceClusters()
		}
	}
	return nil
}

// 归还池化查询对象
func poolPutSvcEventKey(svcEventKey *model.ServiceEventKey) {
	svcEventPool.Put(svcEventKey)
}

// 获取池化查询对象
func poolGetSvcEventKey(svcKey *model.ServiceKey, eventType model.EventType) *model.ServiceEventKey {
	var svcEventKey *model.ServiceEventKey
	value := svcEventPool.Get()
	if reflect2.IsNil(value) {
		svcEventKey = &model.ServiceEventKey{}
	} else {
		svcEventKey = value.(*model.ServiceEventKey)
	}
	svcEventKey.Service = svcKey.Service
	svcEventKey.Namespace = svcKey.Namespace
	svcEventKey.Type = eventType
	return svcEventKey
}

// GetServiceRouteRule 非阻塞获取配置信息
func (g *LocalCache) GetServiceRouteRule(key *model.ServiceKey, includeCache bool) model.ServiceRule {
	svcEventKey := poolGetSvcEventKey(key, model.EventRouting)
	svcRule := g.GetServiceRule(svcEventKey, includeCache)
	poolPutSvcEventKey(svcEventKey)
	return svcRule
}

// GetServiceNearByRouteRule 非阻塞获取就近路由信息
func (g *LocalCache) GetServiceNearByRouteRule(key *model.ServiceKey, includeCache bool) model.ServiceRule {
	svcEventKey := poolGetSvcEventKey(key, model.EventNearbyRouteRule)
	svcRule := g.GetServiceRule(svcEventKey, includeCache)
	poolPutSvcEventKey(svcEventKey)
	return svcRule
}

// GetServicesByMeta 非阻塞获取服务列表
func (g *LocalCache) GetServicesByMeta(key *model.ServiceKey, includeCache bool) model.Services {
	svcEventKey := poolGetSvcEventKey(key, model.EventServices)
	value, ok := g.serviceMap.Load(*svcEventKey)
	if !ok {
		poolPutSvcEventKey(svcEventKey)
		return pb.NewServicesProto(nil, g.logCtx.GetBaseLogger())
	}
	cacheObj := value.(*CacheObject)
	ruleValue := cacheObj.LoadValue(true)
	if reflect2.IsNil(ruleValue) {
		poolPutSvcEventKey(svcEventKey)
		return pb.NewServicesProto(nil, g.logCtx.GetBaseLogger())
	}
	// 如果includeCache为false，并且这个对象没有经过远程更新，那么不返回缓存值
	if !includeCache && atomic.LoadUint32(&cacheObj.hasRemoteUpdated) == 0 {
		poolPutSvcEventKey(svcEventKey)
		return pb.NewServicesProto(nil, g.logCtx.GetBaseLogger())
	}
	poolPutSvcEventKey(svcEventKey)
	return ruleValue.(model.Services)
}

// GetServiceRateLimitRule 非阻塞获取限流规则
func (g *LocalCache) GetServiceRateLimitRule(key *model.ServiceKey, includeCache bool) model.ServiceRule {
	svcEventKey := poolGetSvcEventKey(key, model.EventRateLimiting)
	svcRule := g.GetServiceRule(svcEventKey, includeCache)
	// fmt.Printf("rateLimit svcRule: %v", svcRule.GetValue())
	poolPutSvcEventKey(svcEventKey)
	return svcRule
}

// GetServiceRule 非阻塞获取规则信息
func (g *LocalCache) GetServiceRule(svcEventKey *model.ServiceEventKey, includeCache bool) model.ServiceRule {
	value, ok := g.serviceMap.Load(*svcEventKey)
	if !ok {
		return g.emptyRule
	}
	cacheObj := value.(*CacheObject)
	ruleValue := cacheObj.LoadValue(true)
	if reflect2.IsNil(ruleValue) {
		if atomic.LoadUint32(&cacheObj.hasRemoteError) > 0 {
			return g.emptyRuleInNetworkError
		}
		return g.emptyRule
	}

	if atomic.LoadUint32(&cacheObj.hasRemoteUpdated) > 0 {
		return ruleValue.(model.ServiceRule)
	}

	if includeCache {
		return ruleValue.(model.ServiceRule)
	}

	if g.startUseFileCache && atomic.LoadUint32(&cacheObj.cachePersistentAvailable) > 0 {
		return ruleValue.(model.ServiceRule)
	}

	return g.emptyRule
}

// 创建服务路由规则缓存操作回调集合
func (g *LocalCache) newRuleCacheHandler() CacheHandlers {
	return CacheHandlers{
		CompareMessage:      g.compareResource,
		MessageToCacheValue: g.messageToServiceRule,
		OnEventDeleted:      g.deleteRule,
	}
}

// 创建就近路由规则缓存操作回调集合
func (g *LocalCache) newNearByRouteRuleCacheHandler() CacheHandlers {
	return CacheHandlers{
		CompareMessage:      g.compareResource,
		MessageToCacheValue: g.messageToServiceRule,
		OnEventDeleted:      g.deleteRule,
	}
}

// 创建无损上下线规则缓存操作回调集合
func (g *LocalCache) newLosslessCacheHandler() CacheHandlers {
	return CacheHandlers{
		CompareMessage:      g.compareResource,
		MessageToCacheValue: g.messageToServiceRule,
		OnEventDeleted:      g.deleteRule,
	}
}

// 创建鉴权规则缓存操作回调集合
func (g *LocalCache) newBlockAllowRuleCacheHandler() CacheHandlers {
	return CacheHandlers{
		CompareMessage:      g.compareResource,
		MessageToCacheValue: g.messageToServiceRule,
		OnEventDeleted:      g.deleteRule,
	}
}

// 创建泳道规则缓存操作回调集合
func (g *LocalCache) newLaneCacheHandler() CacheHandlers {
	return CacheHandlers{
		CompareMessage:      g.compareResource,
		MessageToCacheValue: g.messageToServiceRule,
		OnEventDeleted:      g.deleteRule,
	}
}

// 创建限流规则缓存操作回调集合
func (g *LocalCache) newRateLimitCacheHandler() CacheHandlers {
	return CacheHandlers{
		CompareMessage:      g.compareResource,
		MessageToCacheValue: g.messageToServiceRule,
		OnEventDeleted:      g.deleteRule,
	}
}

// 创建熔断规则缓存操作回调集合
func (g *LocalCache) newCircuitBreakerCacheHandler() CacheHandlers {
	return CacheHandlers{
		CompareMessage:      g.compareResource,
		MessageToCacheValue: g.messageToServiceRule,
		OnEventDeleted:      g.deleteRule,
	}
}

// 创建探测规则缓存操作回调集合
func (g *LocalCache) newFaultDetectCacheHandler() CacheHandlers {
	return CacheHandlers{
		CompareMessage:      g.compareResource,
		MessageToCacheValue: g.messageToServiceRule,
		OnEventDeleted:      g.deleteRule,
	}
}

// 创建批量服务回调
func (g *LocalCache) newServicesHandler() CacheHandlers {
	return CacheHandlers{
		CompareMessage:      g.compareResource,
		MessageToCacheValue: g.messageToServices,
		OnEventDeleted:      g.deleteRule,
	}
}

// 删除服务信息，包括从注销监听和删除本地缓存信息
func (g *LocalCache) deleteRule(svcKey *model.ServiceEventKey, oldValue interface{}) {
	g.logCtx.GetBaseLogger().Infof("%s, deregister %s", g.GetSDKContextID(), svcKey)
	_ = g.connector.DeRegisterServiceHandler(svcKey)
	g.serviceMap.Delete(*svcKey)
	if g.persistEnable {
		g.queuePersistTask(lrplug.ServiceEventKeyToFileName(*svcKey), &persistTask{op: deleteCache})
	}
}

// PB对象转服务实例对象
func (g *LocalCache) messageToServiceRule(cachedValue interface{}, value proto.Message, svcLocalValue local.ServiceLocalValue, cacheLoaded bool) model.RegistryValue {
	respInProto := value.(*apiservice.DiscoverResponse)
	svcRule := pb.NewServiceRuleInProto(respInProto, g.logCtx.GetBaseLogger())
	if cacheLoaded {
		svcRule.CacheLoaded = 1
	}
	if err := svcRule.ValidateAndBuildCache(); err != nil {
		logServiceRuleValidationFailure(g.logCtx.GetBaseLogger(),
			respInProto.GetService().GetName().GetValue(),
			respInProto.GetService().GetNamespace().GetValue(),
			err)
	}
	return svcRule
}

// logServiceRuleValidationFailure 根据规则校验错误的具体类型选择合适的日志级别。
//
//   - *pb.BehaviorNotRegisteredError：限流规则中 action 引用了客户端未注册的 RateLimiter
//     插件（例如发行版专有插件名），属于"客户端能力缺失"导致的可容忍校验失败：规则数据本身
//     合法，只是当前 SDK 二进制无法构造对应限流算法。此场景以 WARN 级别记录即可，
//     避免污染 ERROR 告警。
//   - 其它类型错误：视为规则数据问题，仍以 ERROR 级别记录。
//
// 注意：无论选择 WARN 还是 ERROR，校验错误都会通过 svcRule.GetValidateError()
// 暴露给上层，限流流程依旧会因 validateError != nil 而对该服务整体跳过限流
// （参见 pkg/flow/quota/assist.go::lookupRules）。本函数只决定日志级别，不改变
// 规则处理语义。
//
// logger    用于输出日志的 base logger，不允许为 nil。
// service   规则归属的服务名，用于日志定位。
// namespace 规则归属的命名空间，用于日志定位。
// err       svcRule.ValidateAndBuildCache() 返回的非 nil 错误。
func logServiceRuleValidationFailure(logger log.Logger, service, namespace string, err error) {
	var behaviorErr *pb.BehaviorNotRegisteredError
	if errors.As(err, &behaviorErr) {
		logger.Warnf(
			"rate limit rule for service %s, namespace %s references unregistered behavior plugin %q,"+
				" this rule set will be skipped by limiter: %v",
			service, namespace, behaviorErr.Behavior, err)
		return
	}
	logger.Errorf(
		"fail to validate service rule for service %s, namespace %s, error is %v",
		service, namespace, err)
}

func (g *LocalCache) messageToServices(cachedValue interface{}, value proto.Message, svcLocalValue local.ServiceLocalValue, cacheLoaded bool) model.RegistryValue {
	respInProto := value.(*apiservice.DiscoverResponse)
	mc := pb.NewServicesProto(respInProto, g.logCtx.GetBaseLogger())
	if cacheLoaded {
		mc.CacheLoaded = 1
	}
	g.logCtx.GetBaseLogger().Debugf("messageToServices: services=%v, value=%v, revision=%s",
		respInProto.Services, mc.GetValue(), mc.GetRevision())
	return mc
}

// LoadServiceRouteRule 非阻塞发起配置加载
func (g *LocalCache) LoadServiceRouteRule(key *model.ServiceKey) (*common.Notifier, error) {
	return g.LoadServiceRule(&model.ServiceEventKey{
		ServiceKey: model.ServiceKey{
			Namespace: key.Namespace,
			Service:   key.Service,
		},
		Type: model.EventRouting,
	})
}

// GetServiceLaneRule 非阻塞获取泳道规则
func (g *LocalCache) GetServiceLaneRule(key *model.ServiceKey, includeCache bool) model.ServiceRule {
	svcEventKey := poolGetSvcEventKey(key, model.EventLane)
	svcRule := g.GetServiceRule(svcEventKey, includeCache)
	poolPutSvcEventKey(svcEventKey)
	return svcRule
}

// LoadServiceLaneRule 非阻塞发起泳道规则加载
func (g *LocalCache) LoadServiceLaneRule(key *model.ServiceKey) (*common.Notifier, error) {
	return g.LoadServiceRule(&model.ServiceEventKey{
		ServiceKey: model.ServiceKey{
			Namespace: key.Namespace,
			Service:   key.Service,
		},
		Type: model.EventLane,
	})
}

// LoadServices 非阻塞加载批量服务
func (g *LocalCache) LoadServices(key *model.ServiceKey) (*common.Notifier, error) {
	g.logCtx.GetBaseLogger().Infof("LoadServices: %s", *key)
	return g.LoadServiceRule(&model.ServiceEventKey{
		ServiceKey: model.ServiceKey{
			Namespace: key.Namespace,
			Service:   key.Service,
		},
		Type: model.EventServices,
	})
}

func (g *LocalCache) agentServicesKey(namespace string) model.ServiceEventKey {
	return model.ServiceEventKey{
		ServiceKey: model.ServiceKey{Namespace: namespace, Service: g.agentDiscoveryScope},
		Type:       model.EventAgentServices,
	}
}

// LoadAgentServices registers the catalog on the connector's background discovery stream.
func (g *LocalCache) LoadAgentServices(namespace string) (*common.Notifier, error) {
	key := g.agentServicesKey(namespace)
	g.agentRegistryMu.Lock()
	defer g.agentRegistryMu.Unlock()
	return g.loadRemoteValue(&key, g.eventToCacheHandlers[model.EventAgentServices])
}

func (g *LocalCache) agentServicesHandlers() CacheHandlers {
	return CacheHandlers{OnEventDeleted: g.deleteAgentServices}
}

// deleteAgentServices removes an expired catalog together with its background task and backup file.
func (g *LocalCache) deleteAgentServices(svcKey *model.ServiceEventKey, _ interface{}) {
	g.logCtx.GetBaseLogger().Infof("%s, deregister %s", g.GetSDKContextID(), svcKey)
	g.agentRegistryMu.Lock()
	defer g.agentRegistryMu.Unlock()
	if value, ok := g.serviceMap.Load(*svcKey); ok {
		if cacheObject, ok := value.(*CacheObject); ok {
			cacheObject.evictAgentServices()
		}
	}
	_ = g.connector.DeRegisterServiceHandler(svcKey)
	g.serviceMap.Delete(*svcKey)
	if g.persistEnable {
		g.queuePersistTask(lrplug.ServiceEventKeyToFileName(*svcKey), &persistTask{op: deleteCache})
	}
}

// GetAgentServices returns the current catalog or the error from its initial load or revocation.
func (g *LocalCache) GetAgentServices(namespace string) (*model.DiscoverAgentServicesResponse, error) {
	if g.IsDestroyed() {
		return nil, model.NewSDKError(model.ErrCodeInvalidStateError, nil, "Agent discovery cache has been destroyed")
	}
	value, ok := g.serviceMap.Load(g.agentServicesKey(namespace))
	if !ok {
		return nil, nil
	}
	cacheObject := value.(*CacheObject)
	state := cacheObject.agentServices.Load()
	if state == nil {
		return nil, nil
	}
	cacheObject.RefreshLastVisitTime()
	if state.err != nil {
		return nil, state.err
	}
	return &model.DiscoverAgentServicesResponse{
		CatalogRevision: state.catalog.GetRevision(),
		Services:        state.catalog.GetServices(),
	}, nil
}

// IsAgentServicesRemoteUpdated reports whether the catalog was updated or confirmed by the server in this context.
func (g *LocalCache) IsAgentServicesRemoteUpdated(namespace string) bool {
	value, ok := g.serviceMap.Load(g.agentServicesKey(namespace))
	if !ok {
		return false
	}
	state := value.(*CacheObject).agentServices.Load()
	return state != nil && !state.cacheLoaded
}

// LoadServiceNearByRouteRule 非阻塞发起配置加载
func (g *LocalCache) LoadServiceNearByRouteRule(key *model.ServiceKey) (*common.Notifier, error) {
	return g.LoadServiceRule(&model.ServiceEventKey{
		ServiceKey: model.ServiceKey{
			Namespace: key.Namespace,
			Service:   key.Service,
		},
		Type: model.EventNearbyRouteRule,
	})
}

// LoadServiceRateLimitRule 非阻塞发起限流规则加载
func (g *LocalCache) LoadServiceRateLimitRule(key *model.ServiceKey) (*common.Notifier, error) {
	return g.LoadServiceRule(&model.ServiceEventKey{
		ServiceKey: model.ServiceKey{
			Namespace: key.Namespace,
			Service:   key.Service,
		},
		Type: model.EventRateLimiting,
	})
}

// LoadServiceRule 非阻塞发起规则加载
func (g *LocalCache) LoadServiceRule(svcEventKey *model.ServiceEventKey) (*common.Notifier, error) {
	g.logCtx.GetBaseLogger().Debugf("LoadServiceRule: serviceEvent %s", *svcEventKey)
	return g.loadRemoteValue(svcEventKey, g.eventToCacheHandlers[svcEventKey.Type])
}

// 从持久化文件中读取缓存
func (g *LocalCache) loadCacheFromFiles() {
	timeNow := time.Now()
	persistedServices := g.cachePersistHandler.LoadPersistedServices()
	for svcKey, message := range persistedServices {
		if svcKey.Type == model.EventAgentServices {
			g.restoreAgentCatalog(svcKey, message, timeNow)
			continue
		}
		newSvcKey := &model.ServiceEventKey{
			ServiceKey: svcKey.ServiceKey,
			Type:       svcKey.Type,
		}
		newSvcObj := NewCacheObjectWithInitValue(g.eventToCacheHandlers[newSvcKey.Type], g, newSvcKey, message.Msg)
		if timeNow.Sub(message.FileInfo.ModTime()) <= g.cacheFromPersistAvailableInterval {
			newSvcObj.cachePersistentAvailable = 1
		} else {
			newSvcObj.cachePersistentAvailable = 0
		}
		g.serviceMap.Store(*newSvcKey, newSvcObj)
		g.logCtx.GetBaseLogger().Infof("cache loaded from files, key: %v, cacheObject: %v",
			newSvcKey, newSvcObj.serviceValueKey)
	}
}

// restoreAgentCatalog restores one persisted Agent catalog snapshot of the current connector scope.
// Backups of other scopes are unusable here and are only aged out so rotated credentials do not grow the directory.
func (g *LocalCache) restoreAgentCatalog(svcKey model.ServiceEventKey, message lrplug.CacheFileInfo, now time.Time) {
	if !g.persistEnable {
		return
	}
	fileName := lrplug.ServiceEventKeyToFileName(svcKey)
	if svcKey.Service != g.agentDiscoveryScope {
		if message.FileInfo != nil && now.Sub(message.FileInfo.ModTime()) >= agentCatalogBackupMaxAge {
			g.logCtx.GetBaseLogger().Infof("remove stale Agent catalog backup %s", fileName)
			g.cachePersistHandler.DeleteCacheFromFile(fileName)
		}
		return
	}
	response, ok := message.Msg.(*apiservice.DiscoverResponse)
	if !ok {
		g.logCtx.GetBaseLogger().Warnf("skip invalid Agent catalog backup %s: unexpected message %T", fileName, message.Msg)
		return
	}
	catalog, err := pb.ParseAgentServicesBackup(svcKey.Namespace, svcKey.Service, response, g.logCtx.GetCacheLogger())
	if err != nil {
		g.logCtx.GetBaseLogger().Warnf("skip invalid Agent catalog backup %s: %v", fileName, err)
		return
	}
	newSvcKey := &model.ServiceEventKey{
		ServiceKey: svcKey.ServiceKey,
		Type:       svcKey.Type,
	}
	cacheObject := NewCacheObject(g.eventToCacheHandlers[model.EventAgentServices], g, newSvcKey)
	cacheObject.restoreAgentServices(catalog)
	g.serviceMap.Store(*newSvcKey, cacheObject)
	g.logCtx.GetBaseLogger().Infof(
		"Agent catalog restored from disk backup, namespace: %s, scope: %s, revision: %s, services: %d",
		svcKey.Namespace, svcKey.Service, catalog.GetRevision(), len(catalog.GetServices()))
}

// 补充ServiceEventHandler的特殊字段
func (g *LocalCache) enhanceServiceEventHandler(svcEventHandler *serverconnector.ServiceEventHandler) {
	if svcEventHandler.Type == model.EventAgentServices {
		svcEventHandler.TargetCluster = config.DiscoverCluster
		svcEventHandler.RefreshInterval = 2 * time.Second
		return
	}
	if clsType, ok := g.serverServicesSet[svcEventHandler.ServiceKey]; ok {
		svcEventHandler.RefreshInterval = clsType.interval
		if clsType.clsType == config.DiscoverCluster {
			svcEventHandler.TargetCluster = config.BuiltinCluster
		} else {
			svcEventHandler.TargetCluster = config.DiscoverCluster
		}
	} else {
		svcEventHandler.RefreshInterval = g.serviceRefreshInterval
		svcEventHandler.TargetCluster = config.DiscoverCluster
	}
}

func (g *LocalCache) checkResourceWatched(resKey model.ServiceEventKey) bool {
	g.servicesMutex.Lock()
	defer g.servicesMutex.Unlock()
	v, ok := g.serviceWatchers[resKey]
	return ok && v > 0
}

// 淘汰过时缓存
func (g *LocalCache) eliminateExpiredCache() {
	// 用于检测服务是否过期的定时器，周期为服务过期时间一半
	checkTime := g.serviceExpireTime / 2
	if checkTime > config.DefaultMaxServiceExpireCheckTime {
		checkTime = config.DefaultMaxServiceExpireCheckTime
	}
	expireTicker := time.NewTicker(checkTime)
	defer expireTicker.Stop()
	var fileTaskTicker *time.Ticker
	var fileTaskChan <-chan time.Time
	if g.persistEnable {
		// 执行缓存文件创建和删除操作的定时器，周期为config.DefaultMinTimingInterval(100ms)
		fileTaskTicker = time.NewTicker(config.DefaultMinTimingInterval)
		defer fileTaskTicker.Stop()
		fileTaskChan = fileTaskTicker.C
	}
	for {
		select {
		case <-g.Done():
			g.logCtx.GetBaseLogger().Infof("eliminateExpiredCache of inmemory localRegistry has been terminated")
			return
		case <-expireTicker.C:
			currentTime := g.globalCtx.Now().UnixNano()
			g.serviceMap.Range(func(k, v interface{}) bool {
				svcEvKey := k.(model.ServiceEventKey)
				if !g.persistEnable && svcEvKey.Type != model.EventAgentServices {
					// 关闭持久化时保持其他缓存类型原有的不淘汰行为。
					return true
				}
				cacheObjectValue := v.(*CacheObject)
				svcKey := cacheObjectValue.serviceValueKey.ServiceKey
				if _, ok := g.serverServicesSet[svcKey]; ok {
					// 系统服务不淘汰
					return true
				}
				// 如果当前时间减去最新访问时间没有超过expireTime，那么不用淘汰，继续检查下一个服务
				lastVisitTime := atomic.LoadInt64(&cacheObjectValue.lastVisitTime)
				diffTime := currentTime - lastVisitTime
				if diffTime < 0 {
					// 时间发生倒退，则直接更新最近访问时间
					atomic.CompareAndSwapInt64(&cacheObjectValue.lastVisitTime, lastVisitTime, currentTime)
					return true
				}

				// 该服务被订阅,不能淘汰
				if g.checkResourceWatched(*cacheObjectValue.serviceValueKey) {
					g.logCtx.GetBaseLogger().Debugf("%s serviceIsWatched, can not expire", svcKey.String())
					return true
				}
				if time.Duration(diffTime) < g.serviceExpireTime {
					return true
				}
				g.logCtx.GetBaseLogger().Infof("%s expired, lastVisited: %v, serviceExpireTime：%v",
					cacheObjectValue.serviceValueKey, time.Unix(0, lastVisitTime),
					g.serviceExpireTime)
				oldValue := cacheObjectValue.LoadValue(false)
				g.eventToCacheHandlers[svcEvKey.Type].OnEventDeleted(&svcEvKey, oldValue)
				return true
			})
		case <-fileTaskChan:
			g.flushPersistTasks()
		case <-g.persistTaskChan:
			g.flushPersistTasks()
		}
	}
}

// flushPersistTasks writes every queued backup. The mutex keeps the background
// writer and Destroy from writing the same backup file at the same time.
func (g *LocalCache) flushPersistTasks() {
	if !g.persistEnable {
		return
	}
	g.persistFlushMu.Lock()
	defer g.persistFlushMu.Unlock()
	g.persistTasks.Range(func(k, v interface{}) bool {
		if _, loaded := g.persistTasks.LoadAndDelete(k); !loaded {
			return true
		}
		cacheFile := k.(string)
		task := v.(*persistTask)
		if addCache == task.op {
			g.cachePersistHandler.SaveMessageToFile(cacheFile, task.protoMsg)
		} else {
			g.cachePersistHandler.DeleteCacheFromFile(cacheFile)
		}
		return true
	})
}

// PersistMessage 对PB缓存进行持久化
func (g *LocalCache) PersistMessage(file string, message proto.Message) error {
	if g.persistEnable {
		g.queuePersistTask(file, &persistTask{
			op:       addCache,
			protoMsg: message,
		})
	}
	return nil
}

func (g *LocalCache) queuePersistTask(file string, task *persistTask) {
	g.persistTasks.Store(file, task)
	select {
	case g.persistTaskChan <- struct{}{}:
	default:
	}
}

// LoadPersistedMessage 从文件中加载PB缓存
func (g *LocalCache) LoadPersistedMessage(file string, msg proto.Message) error {
	return g.cachePersistHandler.LoadMessageFromFile(file, msg)
}

// WatchService 服务订阅
func (g *LocalCache) WatchService(svcEventKey model.ServiceEventKey) {
	g.servicesMutex.Lock()
	defer g.servicesMutex.Unlock()
	v := g.serviceWatchers[svcEventKey]
	g.serviceWatchers[svcEventKey] = v + 1
}

// UnwatchService 服务反订阅
func (g *LocalCache) UnwatchService(svcEventKey model.ServiceEventKey) {
	g.servicesMutex.Lock()
	defer g.servicesMutex.Unlock()
	v, ok := g.serviceWatchers[svcEventKey]
	if !ok {
		return
	}
	v = v - 1
	if v == 0 {
		delete(g.serviceWatchers, svcEventKey)
	} else {
		g.serviceWatchers[svcEventKey] = v
	}
}

// init 注册插件
func init() {
	plugin.RegisterPlugin(&LocalCache{})
}
