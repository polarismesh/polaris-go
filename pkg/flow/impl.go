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

package flow

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/modern-go/reflect2"

	"github.com/polarismesh/polaris-go/pkg/config"
	"github.com/polarismesh/polaris-go/pkg/flow/configuration"
	"github.com/polarismesh/polaris-go/pkg/flow/data"
	"github.com/polarismesh/polaris-go/pkg/flow/quota"
	"github.com/polarismesh/polaris-go/pkg/flow/registerstate"
	"github.com/polarismesh/polaris-go/pkg/flow/schedule"
	skillflow "github.com/polarismesh/polaris-go/pkg/flow/skill"
	"github.com/polarismesh/polaris-go/pkg/flow/startup"
	"github.com/polarismesh/polaris-go/pkg/log"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/model/pb"
	"github.com/polarismesh/polaris-go/pkg/plugin"
	"github.com/polarismesh/polaris-go/pkg/plugin/authenticator"
	"github.com/polarismesh/polaris-go/pkg/plugin/common"
	"github.com/polarismesh/polaris-go/pkg/plugin/configconnector"
	"github.com/polarismesh/polaris-go/pkg/plugin/configfilter"
	"github.com/polarismesh/polaris-go/pkg/plugin/events"
	"github.com/polarismesh/polaris-go/pkg/plugin/loadbalancer"
	"github.com/polarismesh/polaris-go/pkg/plugin/localregistry"
	"github.com/polarismesh/polaris-go/pkg/plugin/location"
	"github.com/polarismesh/polaris-go/pkg/plugin/lossless"
	statreporter "github.com/polarismesh/polaris-go/pkg/plugin/metrics"
	"github.com/polarismesh/polaris-go/pkg/plugin/serverconnector"
	"github.com/polarismesh/polaris-go/pkg/plugin/servicerouter"
	"github.com/polarismesh/polaris-go/pkg/plugin/skillconnector"
	"github.com/polarismesh/polaris-go/pkg/plugin/weightadjuster"
	"github.com/polarismesh/polaris-go/pkg/sdk"
)

// Engine 编排调度引擎，API相关逻辑在这里执行
type Engine struct {
	// 服务端连接器
	connector serverconnector.ServerConnector
	// 配置中心连接器
	configConnector configconnector.ConfigConnector
	// Skill Registry 连接器
	skillConnector skillconnector.SkillConnector
	// Service Contract 可选连接能力
	contractConnector serverconnector.ServiceContractConnector
	// Agent 服务目录可选连接能力
	agentDiscoveryConnector serverconnector.AgentDiscoveryConnector
	// Skill 编排流程
	skillFlow *skillflow.Flow
	// 服务本地缓存
	registry localregistry.LocalRegistry
	// 全局配置
	configuration config.Configuration
	// 只做过滤的服务路由插件实例
	finalRouterPlugin servicerouter.ServiceRouter
	// 服务路由责任链
	routerChain *servicerouter.RouterChain
	// 上报插件链
	reporterChain []statreporter.StatReporter
	// 事件插件链
	eventChain []events.EventReporter
	// 无损上下线插件
	lossless lossless.Lossless
	// 负载均衡器
	loadbalancer loadbalancer.LoadBalancer
	// 限流处理协助辅助类
	flowQuotaAssistant *quota.FlowQuotaAssistant
	// 全局上下文，在reportclient
	globalCtx sdk.ValueContext
	// 系统服务列表
	serverServices config.ServerServices
	// 插件仓库
	plugins plugin.Supplier
	// 任务调度协程
	taskRoutines []schedule.TaskRoutine
	// 熔断引擎
	circuitBreakerFlow *CircuitBreakerFlow
	// 修改消息订阅插件链
	subscribe *subscribeChannel
	// 配置中心门面类
	configFlow *configuration.ConfigFlow
	// 注册状态管理器
	registerStates *registerstate.RegisterStateManager
	// watchEngine .
	watchEngine *WatchEngine
	// clientEventWatcher WatchClientEvents 长连接监听器，接收服务端配置生效查询
	clientEventWatcher *startup.ClientEventWatcher
	// 配置过滤链
	configFilterChain configfilter.Chain
	logCtx            *log.ContextLogger
	// weightAdjuster .
	weightAdjuster []weightadjuster.WeightAdjuster
	// 鉴权插件链（按 chain 顺序），任一返回 Forbidden 即短路
	authenticators []authenticator.Authenticator
	// 本端已注册实例的 metadata 表，用于鉴权 CALLEE_METADATA 取值
	localMetadata *localMetadataStore
}

// getConfigFileFlow 返回配置文件流，配置中心未启用时返回 nil。
func (e *Engine) getConfigFileFlow() *configuration.ConfigFileFlow {
	if e.configFlow == nil {
		return nil
	}
	return e.configFlow.ConfigFileFlow
}

// InitFlowEngine 初始化flowEngine实例
func InitFlowEngine(flowEngine *Engine, initContext plugin.InitContext) (err error) {
	defer cleanupSkillFlowOnInitError(flowEngine, &err)
	flowEngine.logCtx = initContext.ValueCtx.GetContextLogger()
	cfg, plugins, globalCtx := initContext.Config, initContext.Plugins, initContext.ValueCtx
	flowEngine.configuration = cfg
	flowEngine.plugins = plugins
	// 加载服务端连接器
	flowEngine.connector, err = data.GetServerConnector(cfg, plugins)
	if err != nil {
		return err
	}
	flowEngine.contractConnector, _ = flowEngine.connector.(serverconnector.ServiceContractConnector)
	flowEngine.agentDiscoveryConnector, _ = flowEngine.connector.(serverconnector.AgentDiscoveryConnector)
	flowEngine.serverServices = config.GetServerServices(cfg)
	// 加载本地缓存插件
	flowEngine.registry, err = data.GetRegistry(cfg, plugins)
	if err != nil {
		return err
	}
	if cfg.GetGlobal().GetStatReporter().IsEnable() {
		flowEngine.reporterChain, err = data.GetStatReporterChain(cfg, plugins)
		if err != nil {
			return err
		}
	}

	// 加载配置中心连接器
	if len(cfg.GetConfigFile().GetConfigConnectorConfig().GetAddresses()) > 0 {
		flowEngine.configConnector, err = data.GetConfigConnector(cfg, plugins)
		if err != nil {
			return err
		}
	}
	if cfg.GetSkill().IsEnable() {
		if err = flowEngine.initSkillFlow(cfg, plugins, globalCtx.GetContextLogger()); err != nil {
			return err
		}
	}
	// 加载配置过滤链
	if cfg.GetConfigFile().GetConfigFilterConfig().IsEnable() {
		flowEngine.configFilterChain, err = data.GetConfigFilterChain(cfg, plugins)
		if err != nil {
			return err
		}
	}
	flowEngine.eventChain, err = data.GetEventReporterChain(cfg, plugins)
	if err != nil {
		return err
	}
	flowEngine.lossless, err = data.GetLossless(cfg, plugins)
	if err != nil {
		return err
	}
	flowEngine.weightAdjuster, err = data.GetWeightAdjuster(cfg, plugins)
	if err != nil {
		return err
	}

	// 加载服务路由链插件
	err = flowEngine.LoadFlowRouteChain()
	if err != nil {
		return err
	}
	// 加载全局上下文
	flowEngine.globalCtx = globalCtx
	// 初始化本端实例 metadata 表（按 SDKContext 维度隔离）
	flowEngine.localMetadata = newLocalMetadataStore()
	// 初始化限流缓存
	flowEngine.flowQuotaAssistant = &quota.FlowQuotaAssistant{}
	if err = flowEngine.flowQuotaAssistant.Init(flowEngine, flowEngine.configuration, flowEngine.plugins); err != nil {
		return err
	}
	// 加载熔断器插件
	if enable := cfg.GetConsumer().GetCircuitBreaker().IsEnable(); enable {
		breakers, err := data.GetCircuitBreakers(cfg, flowEngine.plugins)
		if err != nil {
			return err
		}
		if len(breakers) == 0 {
			return fmt.Errorf("consumer.circuitBreaker.chain not set")
		}
		flowEngine.circuitBreakerFlow = newCircuitBreakerFlow(flowEngine, breakers[0])
	}
	flowEngine.watchEngine = NewWatchEngine(flowEngine.registry, flowEngine.logCtx)
	flowEngine.subscribe = &subscribeChannel{
		registerServices: []model.ServiceKey{},
		eventChannelMap:  make(map[model.ServiceKey]chan model.SubScribeEvent),
		logCtx:           flowEngine.logCtx,
	}
	callbackHandler := common.PluginEventHandler{
		Callback: flowEngine.ServiceEventCallback,
	}
	initContext.Plugins.RegisterEventSubscriber(common.OnServiceAdded, callbackHandler)
	initContext.Plugins.RegisterEventSubscriber(common.OnServiceUpdated, callbackHandler)
	globalCtx.SetValue(sdk.ContextKeyEngine, flowEngine)

	// 初始化配置中心服务
	if cfg.GetConfigFile().IsEnable() {
		configFlow, err := configuration.NewConfigFlow(globalCtx, flowEngine.configConnector,
			flowEngine.configFilterChain, flowEngine.configuration, flowEngine.eventChain)
		if err != nil {
			return err
		}
		flowEngine.configFlow = configFlow
	}

	// 初始注册状态管理器
	flowEngine.registerStates = registerstate.NewRegisterStateManager(flowEngine.configuration.GetProvider().GetMinRegisterInterval(), flowEngine.logCtx)

	// 加载鉴权插件链：仅当 enable=true 且 chain 非空时加载，否则 authenticators 为空，
	// SyncAuthenticate 将直接放行以保证零开销
	if err = flowEngine.loadAuthenticators(); err != nil {
		return err
	}
	return nil
}

func cleanupSkillFlowOnInitError(engine *Engine, err *error) {
	if err != nil && *err != nil && engine.skillFlow != nil {
		engine.skillFlow.Destroy()
	}
}

func (e *Engine) initSkillFlow(
	cfg config.Configuration, plugins plugin.Supplier, logCtx *log.ContextLogger,
) error {
	connector, err := data.GetSkillConnector(cfg, plugins)
	if err != nil {
		return err
	}
	flow, err := skillflow.NewFlowWithOptions(connector, skillflow.Options{
		PersistEnable:        cfg.GetSkill().IsPersistEnable(),
		PersistDir:           cfg.GetSkill().GetPersistDir(),
		PersistMaxWriteRetry: cfg.GetSkill().GetPersistMaxWriteRetry(),
		PersistMaxReadRetry:  cfg.GetSkill().GetPersistMaxReadRetry(),
		PersistRetryInterval: cfg.GetSkill().GetPersistRetryInterval(),
		FallbackToLocalCache: cfg.GetSkill().IsFallbackToLocalCache(),
		LogCtx:               logCtx,
	})
	if err != nil {
		return err
	}
	e.skillConnector = connector
	e.skillFlow = flow
	return nil
}

// loadAuthenticators 加载鉴权插件链
func (e *Engine) loadAuthenticators() error {
	authCfg := e.configuration.GetProvider().GetAuth()
	if authCfg == nil || !authCfg.IsEnable() {
		return nil
	}
	chain := authCfg.GetChain()
	if len(chain) == 0 {
		return nil
	}
	authenticators := make([]authenticator.Authenticator, 0, len(chain))
	for _, name := range chain {
		plug, err := e.plugins.GetPlugin(common.TypeAuthenticator, name)
		if err != nil {
			return fmt.Errorf("fail to load authenticator plugin %s: %w", name, err)
		}
		auth, ok := plug.(authenticator.Authenticator)
		if !ok {
			return fmt.Errorf("plugin %s is not an Authenticator", name)
		}
		authenticators = append(authenticators, auth)
	}
	e.authenticators = authenticators
	return nil
}

// LoadFlowRouteChain 加载服务路由链插件
func (e *Engine) LoadFlowRouteChain() error {
	var err error
	e.routerChain, err = data.GetServiceRouterChain(e.configuration, e.plugins)
	if err != nil {
		return err
	}

	// SDK 日志系统已就绪，将 SetDefault 阶段累积的链配置告警补打一条到 baseLogger。
	// 这样即便用户在容器里没重定向 stderr，告警也能经由 SDK 日志管道落盘。
	if routerCfg, ok := e.configuration.GetConsumer().GetServiceRouter().(*config.ServiceRouterConfigImpl); ok {
		routerCfg.FlushChainWarnings(e.logCtx.GetBaseLogger())
	}

	afterChain := e.configuration.GetConsumer().GetServiceRouter().GetAfterChain()
	lastRouterName := config.DefaultServiceRouterFilterOnly
	for i := range afterChain {
		if afterChain[i] == config.DefaultServiceRouterFilterOnly {
			lastRouterName = config.DefaultServiceRouterFilterOnly
		}
		if afterChain[i] == config.DefaultServiceRouterZeroProtect {
			lastRouterName = config.DefaultServiceRouterZeroProtect
		}
	}

	finalRouterPlugin, err := e.plugins.GetPlugin(common.TypeServiceRouter, lastRouterName)
	if err != nil {
		return err
	}
	e.finalRouterPlugin = finalRouterPlugin.(servicerouter.ServiceRouter)
	// 加载负载均衡插件
	e.loadbalancer, err = data.GetLoadBalancer(e.configuration, e.plugins)
	if err != nil {
		return err
	}
	return nil
}

// FlowQuotaAssistant 获取流程辅助类
func (e *Engine) FlowQuotaAssistant() *quota.FlowQuotaAssistant {
	return e.flowQuotaAssistant
}

// PluginSupplier 获取插件工厂
func (e *Engine) PluginSupplier() plugin.Supplier {
	return e.plugins
}

// WatchService watch service
func (e *Engine) WatchService(req *model.WatchServiceRequest) (*model.WatchServiceResponse, error) {
	allInsReq := &model.GetAllInstancesRequest{}
	allInsReq.Namespace = req.Key.Namespace
	allInsReq.Service = req.Key.Service
	allInsRsp, err := e.SyncGetAllInstances(allInsReq)
	if err != nil {
		return nil, err
	}
	ch, err := e.subscribe.WatchService(req.Key)
	if err != nil {
		e.logCtx.GetBaseLogger().Errorf("watch service %s %s error:%s", req.Key.Namespace, req.Key.Service,
			err.Error())
		return nil, err
	}
	watchResp := &model.WatchServiceResponse{}
	watchResp.EventChannel = ch
	watchResp.GetAllInstancesResp = allInsRsp
	return watchResp, nil
}

// GetContext 获取上下文
func (e *Engine) GetContext() sdk.ValueContext {
	return e.globalCtx
}

func (e *Engine) CircuitBreakerFlow() *CircuitBreakerFlow {
	return e.circuitBreakerFlow
}

func (e *Engine) GetRegisterState() sdk.RegisterState {
	return e.registerStates
}

// currentPID 取当前 SDKContext 的 PID（来自 SDKToken）。当 globalCtx 不可用时退回 0。
func (e *Engine) currentPID() int32 {
	if e.globalCtx == nil {
		return 0
	}
	v, ok := e.globalCtx.GetValue(sdk.ContextKeyToken)
	if !ok {
		return 0
	}
	token, ok := v.(sdk.SDKToken)
	if !ok {
		return 0
	}
	return token.PID
}

// RegisterLocalInstanceMetadata 在本地登记实例 metadata，供本端鉴权 CALLEE_METADATA 取值。
// 由 doSyncRegister 在成功分支回调；req/instanceID 任一为空则忽略。
//
// 日志策略（避免泄漏敏感字段）：
//   - Info：打印 metadata 的 key 列表与 size，便于运维感知"什么 key 被注册了"，但拿不到 value
//   - Debug：完整打印 metadata 的 key+value，需要排查时把 base log level 切到 debug
//
// 这里走 baseLogger 而不是 authLogger：本函数在注册成功后调用，本质是 Provider 注册流程的
// 一部分，与"鉴权决策"无关；放在 base 日志里和 Register 行为日志同源更利于运维定位。
func (e *Engine) RegisterLocalInstanceMetadata(req *model.InstanceRegisterRequest, instanceID string) {
	if req == nil || instanceID == "" || e.localMetadata == nil {
		return
	}
	pid := e.currentPID()
	e.localMetadata.Register(req.Namespace, req.Service, pid, instanceID, req.Host, req.Port, req.Metadata)
	if e.logCtx == nil {
		return
	}
	baseLogger := e.logCtx.GetBaseLogger()
	baseLogger.Infof(
		"[LocalMetadata] register: namespace=%s service=%s pid=%d instanceID=%s host=%s port=%d metadata_size=%d metadata_keys=%v",
		req.Namespace, req.Service, pid, instanceID, req.Host, req.Port,
		len(req.Metadata), metadataKeys(req.Metadata))
	if baseLogger.IsLevelEnabled(log.DebugLog) {
		baseLogger.Debugf(
			"[LocalMetadata] register metadata detail: namespace=%s service=%s instanceID=%s metadata=%v",
			req.Namespace, req.Service, instanceID, req.Metadata)
	}
}

// DeregisterLocalInstanceMetadata 在本地移除实例 metadata 记录。
// 由 SyncDeregister 在成功分支回调；req 为空则忽略。
func (e *Engine) DeregisterLocalInstanceMetadata(req *model.InstanceDeRegisterRequest) {
	if req == nil || e.localMetadata == nil {
		return
	}
	pid := e.currentPID()
	e.localMetadata.Deregister(req.Namespace, req.Service, pid, req.InstanceID, req.Host, req.Port)
	if e.logCtx != nil {
		// 与 RegisterLocalInstanceMetadata 同理：Deregister 行为属于注册流程的反向操作，
		// 与鉴权无关，走 baseLogger
		e.logCtx.GetBaseLogger().Infof(
			"[LocalMetadata] deregister: namespace=%s service=%s pid=%d instanceID=%s host=%s port=%d",
			req.Namespace, req.Service, pid, req.InstanceID, req.Host, req.Port)
	}
}

// metadataKeys 返回 metadata 的 key 列表（不含 value），用于敏感场景下的脱敏审计日志。
// 顺序不稳定（map 迭代序），但运维场景看 key 集合即可，不要求顺序。
func metadataKeys(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// GetLocalInstanceMetadata 返回 (namespace, service) 下所有已注册实例的 metadata 副本。
func (e *Engine) GetLocalInstanceMetadata(namespace, service string) []map[string]string {
	if e.localMetadata == nil {
		return nil
	}
	return e.localMetadata.Get(namespace, service)
}

// GetEventReportChain 获取事件上报插件链
func (e *Engine) GetEventReportChain() interface{} {
	return e.eventChain
}

// GetAdmin 获取管理接口
func (e *Engine) GetAdmin() sdk.Admin {
	adminType := e.configuration.GetGlobal().GetAdmin().GetType()
	targetPlugin, err := e.plugins.GetPlugin(common.TypeAdmin, adminType)
	if err != nil {
		return nil
	}
	if adminPlugin, ok := targetPlugin.(sdk.Admin); ok {
		return adminPlugin
	}
	return nil
}

// ServiceEventCallback serviceUpdate消息订阅回调
func (e *Engine) ServiceEventCallback(event *common.PluginEvent) error {
	if e.subscribe != nil {
		if err := e.subscribe.DoSubScribe(event); err != nil {
			e.logCtx.GetBaseLogger().Errorf("subscribePlugin.DoSubScribe error:%s", err.Error())
		}
	}
	return e.watchEngine.ServiceEventCallback(event)
}

// Start 启动引擎
func (e *Engine) Start() error {
	// 获取SDK自身所在地理位置信息
	e.loadLocation()
	// 添加客户端定期上报任务
	clientReportTaskValues, err := e.addClientReportTask()
	if err != nil {
		return err
	}
	// 添加获取系统服务的任务
	serverServiceTaskValues, err := e.addLoadServerServiceTask()
	if err != nil {
		return err
	}
	// 添加上报sdk配置任务
	configReportTaskValues := e.addSDKConfigReportTask()
	// 启动协程
	discoverSvc := e.serverServices.GetClusterService(config.DiscoverCluster)
	if nil != discoverSvc {
		schedule.StartTask(
			taskServerService, serverServiceTaskValues, map[interface{}]model.TaskValue{
				keyDiscoverService: &data.ServiceKeyComparable{SvcKey: discoverSvc.ServiceKey}}, e.logCtx)
	}
	schedule.StartTask(
		taskClientReport, clientReportTaskValues, map[interface{}]model.TaskValue{
			taskClientReport: &data.AllEqualsComparable{}}, e.logCtx)
	schedule.StartTask(
		taskConfigReport, configReportTaskValues, map[interface{}]model.TaskValue{
			taskConfigReport: &data.AllEqualsComparable{}}, e.logCtx)
	// 启动 WatchClientEvents 长连接监听服务端配置生效查询（非致命，失败不影响核心功能）
	e.addClientEventWatcher()
	return nil
}

// getRouterChain 根据服务获取路由链
func (e *Engine) getRouterChain(svcInstances model.ServiceInstances) *servicerouter.RouterChain {
	svcInstancesProto, ok := svcInstances.(*pb.ServiceInstancesInProto)
	if ok {
		routerChain := svcInstancesProto.GetServiceRouterChain()
		if nil != routerChain {
			return routerChain
		}
	}
	return e.routerChain
}

// getLoadBalancer 根据服务获取负载均衡器
// 优先使用被调配置的负载均衡算法，其次选择用户选择的算法
func (e *Engine) getLoadBalancer(svcInstances model.ServiceInstances, chooseAlgorithm string) (
	loadbalancer.LoadBalancer, error) {
	svcInstancesProto, ok := svcInstances.(*pb.ServiceInstancesInProto)
	if ok {
		svcLoadbalancer := svcInstancesProto.GetServiceLoadbalancer()
		if !reflect2.IsNil(svcLoadbalancer) {
			return svcLoadbalancer, nil
		}
	}
	if chooseAlgorithm == "" {
		return e.loadbalancer, nil
	}
	return data.GetLoadBalancerByLbType(chooseAlgorithm, e.plugins)
}

// Destroy 销毁流程引擎
func (e *Engine) Destroy() error {
	// 先关闭 WatchClientEvents 长连接，避免 watcher 在 configFlow 销毁后访问
	if e.clientEventWatcher != nil {
		e.clientEventWatcher.Close()
	}
	if len(e.taskRoutines) > 0 {
		for _, routine := range e.taskRoutines {
			routine.Destroy()
		}
	}
	if e.flowQuotaAssistant != nil {
		e.flowQuotaAssistant.Destroy()
	}
	if e.configFlow != nil {
		e.configFlow.Destroy()
	}
	if e.skillFlow != nil {
		e.skillFlow.Destroy()
	}
	if e.registerStates != nil {
		e.registerStates.Destroy()
	}
	return nil
}

// SyncReportStat 上报统计数据到统计插件中
func (e *Engine) SyncReportStat(typ model.MetricType, stat model.InstanceGauge) error {
	if !model.ValidMetircType(typ) {
		return model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil, "invalid report metric type")
	}
	if len(e.reporterChain) > 0 {
		for _, reporter := range e.reporterChain {
			if err := reporter.ReportStat(typ, stat); err != nil {
				return err
			}
		}
	}
	return nil
}

// reportAPIStat 上报api数据
func (e *Engine) reportAPIStat(result *model.APICallResult) error {
	// TODO: SDK 本身和北极星 server 的服务调用监控数据不能和用户的监控数据混合在一起，这里可以打印在本地日志中
	// return e.SyncReportStat(model.SDKAPIStat, result)
	return nil
}

// reportSvcStat 上报服务数据
func (e *Engine) reportSvcStat(result *model.ServiceCallResult) error {
	return e.SyncReportStat(model.ServiceStat, result)
}

// loadLocation 上报服务数据
func (e *Engine) loadLocation() {
	providers := e.configuration.GetGlobal().GetLocation().GetProviders()
	if len(providers) == 0 {
		return
	}
	locationProvider, err := e.plugins.GetPlugin(common.TypeLocationProvider, location.ProviderName)
	if err != nil {
		e.logCtx.GetBaseLogger().Errorf("get location provider plugin fail, error:%v", err)
		return
	}
	loc, err := locationProvider.(location.Provider).GetLocation()
	if err != nil {
		e.logCtx.GetBaseLogger().Errorf("location provider get location fail, error:%v", err)
		return
	}

	e.logCtx.GetBaseLogger().Infof("location provider get location result: %v", loc)
	e.globalCtx.SetCurrentLocation(&model.Location{
		Region: loc.Region,
		Zone:   loc.Zone,
		Campus: loc.Campus,
	}, nil)
}

func pushToBufferChannel(event model.SubScribeEvent, ch chan model.SubScribeEvent) error {
	select {
	case ch <- event:
		return nil
	default:
		return errors.New("buffer full")
	}
}

type subscribeChannel struct {
	registerServices []model.ServiceKey
	eventChannelMap  map[model.ServiceKey]chan model.SubScribeEvent
	lock             sync.RWMutex
	logCtx           *log.ContextLogger
}

var (
	subscriberWatchEventType = map[common.PluginEventType]struct{}{
		common.OnServiceUpdated: {},
		common.OnServiceAdded:   {},
	}
)

// DoSubScribe is called when a new subscription is created
func (s *subscribeChannel) DoSubScribe(event *common.PluginEvent) error {
	if _, ok := subscriberWatchEventType[event.EventType]; !ok {
		return nil
	}
	serviceEvent := event.EventObject.(*common.ServiceEventObject)
	if serviceEvent.SvcEventKey.Type != model.EventInstances {
		return nil
	}
	s.lock.RLock()
	channel, ok := s.eventChannelMap[serviceEvent.SvcEventKey.ServiceKey]
	s.lock.RUnlock()
	if !ok {
		s.logCtx.GetBaseLogger().Debugf("%s %s not watch", serviceEvent.SvcEventKey.ServiceKey.Namespace,
			serviceEvent.SvcEventKey.ServiceKey.Service)
		return nil
	}

	insEvent := &model.InstanceEvent{}
	insEvent.AddEvent = data.CheckAddInstances(serviceEvent)
	insEvent.UpdateEvent = data.CheckUpdateInstances(serviceEvent)
	insEvent.DeleteEvent = data.CheckDeleteInstances(serviceEvent)

	var err error
	for i := 0; i < 2; i++ {
		if err = pushToBufferChannel(insEvent, channel); err == nil {
			break
		} else {
			time.Sleep(time.Millisecond * 10)
		}
	}
	if err != nil {
		s.logCtx.GetBaseLogger().Errorf("DoSubScribe %s %s pushToBufferChannel err:%s",
			serviceEvent.SvcEventKey.ServiceKey.Namespace, serviceEvent.SvcEventKey.ServiceKey.Service, err.Error())
	}
	return err
}

// WatchService is called when a new service is added
func (s *subscribeChannel) WatchService(key model.ServiceKey) (<-chan model.SubScribeEvent, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	value, ok := s.eventChannelMap[key]
	if !ok {
		ch := make(chan model.SubScribeEvent, 64)
		s.eventChannelMap[key] = ch
		return ch, nil
	}
	return value, nil
}
