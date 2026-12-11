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
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/client_golang/prometheus/push"
	dto "github.com/prometheus/client_model/go"
	"go.uber.org/zap"

	"github.com/polarismesh/polaris-go/pkg/log"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin"
	"github.com/polarismesh/polaris-go/pkg/plugin/admin"
	"github.com/polarismesh/polaris-go/pkg/plugin/common"
	statreporter "github.com/polarismesh/polaris-go/pkg/plugin/metrics"
	"github.com/polarismesh/polaris-go/pkg/sdk"
	statcommon "github.com/polarismesh/polaris-go/plugin/metrics/common"
)

const (
	// PluginName is the name of the plugin.
	PluginName          = "prometheus"
	_metricsPull        = "pull"
	_metricsPush        = "push"
	_defaultJobName     = "polaris-client"
	_defaultJobInstance = "instance"
)

var _ statreporter.StatReporter = (*PrometheusReporter)(nil)

// init 注册插件.
func init() {
	plugin.RegisterPlugin(&PrometheusReporter{})
}

type metricsHandler interface {
	io.Closer
	init(ctx *plugin.InitContext) error
	reportStat(metricsType model.MetricType, metricsVal model.InstanceGauge) error
	info() model.StatInfo
}

// PrometheusReporter is a prometheus reporter.
type PrometheusReporter struct {
	*plugin.PluginBase
	*common.RunContext
	// 本插件的配置
	cfg *Config
	// 全局上下文
	globalCtx sdk.ValueContext
	// sdk加载的插件
	sdkPlugins string
	// 插件工厂
	plugins         plugin.Supplier
	once            sync.Once
	metricVecCaches map[string]*prometheus.GaugeVec

	clientIP string
	bindIP   string

	initCtx *plugin.InitContext

	// registry metrics registry
	registry *prometheus.Registry

	action ReportAction

	insCollector            *statcommon.StatInfoRevisionCollector
	rateLimitCollector      *statcommon.StatInfoRevisionCollector
	circuitBreakerCollector *statcommon.StatInfoStatefulCollector
	// serviceCallGroups 按被调实例类型拆分的服务调用分组。
	// microservice 分组复用 registry、metricVecCaches 和 insCollector，并承载限流、熔断指标。
	serviceCallGroups map[model.InstanceType]*serviceCallGroup
	// v2Collector 在 reportVersion 为 2 时启用，按窗口聚合 v2 七项指标。
	v2Collector *statcommon.V2Collector
	// v2Registry 承载 v2 Pull 的 GaugeVec。v2 与 v1 有同名指标，必须分开注册。
	v2Registry *prometheus.Registry
	// v2MetricVecs 是 v2 Pull 导出用的 GaugeVec，键为指标名。
	v2MetricVecs map[string]*prometheus.GaugeVec
	// v2Exporter 负责 v2 Pull 的快照写入和缺失序列清理。
	v2Exporter *v2PullExporter
	// v2DroppedLogTime 控制活动窗口丢弃日志的输出频率。
	v2DroppedLogTime time.Time

	cancel context.CancelFunc
	// 上下文日志
	logCtx *log.ContextLogger
}

// Type 插件类型.
func (s *PrometheusReporter) Type() common.Type {
	return common.TypeStatReporter
}

// Name 插件名，一个类型下插件名唯一.
func (s *PrometheusReporter) Name() string {
	return PluginName
}

// Init 初始化插件.
func (s *PrometheusReporter) Init(ctx *plugin.InitContext) error {
	s.initCtx = ctx
	s.RunContext = common.NewRunContext()
	s.globalCtx = ctx.ValueCtx
	s.plugins = ctx.Plugins
	s.PluginBase = plugin.NewPluginBase(ctx)
	s.logCtx = ctx.ValueCtx.GetContextLogger()
	s.clientIP = ctx.Config.GetGlobal().GetAPI().GetBindIP()
	s.bindIP = ctx.Config.GetGlobal().GetAPI().GetBindIP()
	cfgValue := ctx.Config.GetGlobal().GetStatReporter().GetPluginConfig(PluginName)
	if cfgValue != nil {
		s.cfg = cfgValue.(*Config)
	}
	s.metricVecCaches = map[string]*prometheus.GaugeVec{}
	s.registry = prometheus.NewRegistry()
	s.insCollector = statcommon.NewStatInfoRevisionCollector()
	s.rateLimitCollector = statcommon.NewStatInfoRevisionCollector()
	s.circuitBreakerCollector = statcommon.NewStatInfoStatefulCollector()
	if err := s.initServiceCallGroups(); err != nil {
		return err
	}
	if err := initSampleMapping(s.registry, s.metricVecCaches,
		statcommon.RateLimitStrategy, statcommon.RateLimitLabelOrder); err != nil {
		return err
	}
	if err := initSampleMapping(s.registry, s.metricVecCaches,
		statcommon.CircuitBreakerStrategy, statcommon.CircuitBreakerLabelOrder); err != nil {
		return err
	}
	if err := s.initV2(); err != nil {
		return err
	}
	log.GetBaseLogger().Infof("[metrics]init action, cfg:%v", model.JSONString(s.cfg))
	if s.cfg.Type == _metricsPull {
		log.GetBaseLogger().Infof("[metrics]init: pull mode, metricHost=%s metricPort=%d", s.cfg.IP, s.cfg.port)
		// 如果拉模式，且端口和admin端口一致，则注册metrics路径到admin的http插件
		adminPort := ctx.Config.GetGlobal().GetAdmin().GetPort()
		if s.cfg.port == adminPort {
			log.GetBaseLogger().Infof("[metrics]init action, pull port is same as admin port, register metrics path")
			mh := &metricsHttpHandler{
				handler: promhttp.HandlerFor(s.gatherer(), promhttp.HandlerOpts{}),
			}
			s.initCtx.Config.GetGlobal().GetAdmin().RegisterPath(model.AdminHandler{
				Path:        "/metrics",
				HandlerFunc: mh.ServeHTTP,
			})
		}
	}
	return nil
}

// ReportStat 报告统计数据.
func (s *PrometheusReporter) ReportStat(metricsType model.MetricType, metricsVal model.InstanceGauge) error {
	s.prepare()
	switch metricsType {
	case model.ServiceStat:
		val, ok := metricsVal.(*model.ServiceCallResult)
		if ok {
			if val == nil {
				return nil
			}
			labels := statcommon.ConvertInsGaugeToLabels(val, s.clientIP)
			s.logCtx.GetStatReportLogger().Debugf("[metrics][report] ServiceStat received: ns=%s svc=%s method=%s retCode=%v labels=%v",
				val.GetNamespace(), val.GetService(), val.Method, val.GetRetCode(), labels)
			if s.useV2(val) {
				s.v2Collector.Observe(val, labels, s.v2Partition(val))
				return nil
			}
			group := s.serviceCallGroupFor(val.GetInstanceType())
			if group.insCollector == nil {
				return nil
			}
			group.insCollector.CollectStatInfo(val, labels, statcommon.ServiceCallStrategy,
				statcommon.ServiceCallLabelOrder)
		}
	case model.RateLimitStat:
		val, ok := metricsVal.(*model.RateLimitGauge)
		if ok {
			if s.rateLimitCollector == nil || val == nil {
				return nil
			}
			labels := statcommon.ConvertRateLimitGaugeToLabels(val)
			s.logCtx.GetStatReportLogger().Debugf("[metrics][report] RateLimitStat received: ns=%s svc=%s method=%s result=%d ruleName=%q labels=%q metricLabels=%v",
				val.Namespace, val.Service, val.Method, val.Result, val.RuleName, val.Labels, labels)
			s.rateLimitCollector.CollectStatInfo(val, labels, statcommon.RateLimitStrategy,
				statcommon.RateLimitLabelOrder)
		}
	case model.CircuitBreakStat:
		val, ok := metricsVal.(*model.CircuitBreakGauge)
		if ok {
			if s.circuitBreakerCollector == nil || val == nil {
				return nil
			}
			labels := statcommon.ConvertCircuitBreakGaugeToLabels(val, s.bindIP)
			s.logCtx.GetStatReportLogger().Debugf("[metrics][report] CircuitBreakStat received: method=%s status=%s labels=%v",
				val.Method, val.CBStatus.GetStatus(), labels)
			s.circuitBreakerCollector.CollectStatInfo(val, labels, statcommon.CircuitBreakerStrategy,
				statcommon.CircuitBreakerLabelOrder)
		}
	}
	return nil
}

// initSampleMapping 按策略在指定 registry 上注册 GaugeVec。
func initSampleMapping(registry *prometheus.Registry, caches map[string]*prometheus.GaugeVec,
	strategies []statcommon.MetricValueAggregationStrategy, order []string) error {
	for i := range strategies {
		strategy := strategies[i]
		guageVec := prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: strategy.GetStrategyName(),
			Help: strategy.GetStrategyDescription(),
		}, order)
		caches[strategy.GetStrategyName()] = guageVec
		if err := registry.Register(guageVec); err != nil {
			return err
		}
	}
	return nil
}

// serviceCallGroup 一组按被调实例类型拆分的服务调用指标。
// 每个分组有独立的 registry、GaugeVec 和 collector，revision 独立推进。
type serviceCallGroup struct {
	registry        *prometheus.Registry
	metricVecCaches map[string]*prometheus.GaugeVec
	insCollector    *statcommon.StatInfoRevisionCollector
}

// initServiceCallGroups 初始化三个实例类型的服务调用分组。
// microservice 分组复用主 registry，主 registry 同时承载限流和熔断指标。
func (s *PrometheusReporter) initServiceCallGroups() error {
	microserviceGroup := &serviceCallGroup{
		registry:        s.registry,
		metricVecCaches: s.metricVecCaches,
		insCollector:    s.insCollector,
	}
	if err := initSampleMapping(microserviceGroup.registry, microserviceGroup.metricVecCaches,
		statcommon.ServiceCallStrategy, statcommon.ServiceCallLabelOrder); err != nil {
		return err
	}
	s.serviceCallGroups = map[model.InstanceType]*serviceCallGroup{
		model.InstanceTypeMicroservice: microserviceGroup,
	}
	for _, instanceType := range []model.InstanceType{model.InstanceTypeMCP, model.InstanceTypeA2A} {
		group := &serviceCallGroup{
			registry:        prometheus.NewRegistry(),
			metricVecCaches: map[string]*prometheus.GaugeVec{},
			insCollector:    statcommon.NewStatInfoRevisionCollector(),
		}
		if err := initSampleMapping(group.registry, group.metricVecCaches,
			statcommon.ServiceCallStrategy, statcommon.ServiceCallLabelOrder); err != nil {
			return err
		}
		s.serviceCallGroups[instanceType] = group
	}
	return nil
}

// serviceCallGroupFor 返回实例类型对应的分组；未初始化分组时回退到主 registry。
func (s *PrometheusReporter) serviceCallGroupFor(instanceType model.InstanceType) *serviceCallGroup {
	if group, ok := s.serviceCallGroups[model.NormalizeInstanceType(instanceType)]; ok {
		return group
	}
	return &serviceCallGroup{
		registry:        s.registry,
		metricVecCaches: s.metricVecCaches,
		insCollector:    s.insCollector,
	}
}

// aggregateServiceCallGroups 把各分组当前 revision 的数据写入各自的 GaugeVec。
func (s *PrometheusReporter) aggregateServiceCallGroups() {
	if len(s.serviceCallGroups) == 0 {
		statcommon.PutDataFromContainerInOrder(s.metricVecCaches, s.insCollector,
			s.insCollector.GetCurrentRevision())
		return
	}
	for _, group := range s.serviceCallGroups {
		statcommon.PutDataFromContainerInOrder(group.metricVecCaches, group.insCollector,
			group.insCollector.GetCurrentRevision())
	}
}

// incServiceCallRevisions 推进各分组的 revision。
func (s *PrometheusReporter) incServiceCallRevisions() {
	if len(s.serviceCallGroups) == 0 {
		s.insCollector.IncRevision()
		return
	}
	for _, group := range s.serviceCallGroups {
		group.insCollector.IncRevision()
	}
}

// gatherer 合并各分组的 registry，Pull 和未拆分推送共用。
// 各分组指标名、help 和类型一致，序列按 callee_instance_type 互不重叠。
func (s *PrometheusReporter) gatherer() prometheus.Gatherer {
	if len(s.serviceCallGroups) == 0 {
		if s.v2Registry == nil || s.cfg == nil || s.cfg.Type != _metricsPull {
			return s.registry
		}
		return prometheus.Gatherers{s.registry, s.v2Registry}
	}
	gatherers := make(prometheus.Gatherers, 0, len(s.serviceCallGroups))
	for _, group := range s.serviceCallGroups {
		gatherers = append(gatherers, group.registry)
	}
	if s.v2Registry != nil && s.cfg != nil && s.cfg.Type == _metricsPull {
		gatherers = append(gatherers, s.v2Registry)
	}
	return gatherers
}

// initV2 在 reportVersion 为 2 时初始化 v2 采集器和 Pull 导出用的 GaugeVec。
func (s *PrometheusReporter) initV2() error {
	if s.cfg == nil || s.cfg.ReportVersion != 2 {
		return nil
	}
	s.v2Collector = statcommon.NewV2Collector()
	s.v2MetricVecs = map[string]*prometheus.GaugeVec{}
	s.v2Registry = prometheus.NewRegistry()
	for _, name := range statcommon.V2ServiceCallMetricNames {
		vec := prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: name,
			Help: v2MetricHelp(name),
		}, statcommon.ServiceCallLabelOrder)
		s.v2MetricVecs[name] = vec
		if err := s.v2Registry.Register(vec); err != nil {
			return err
		}
	}
	s.v2Exporter = newV2PullExporter(s.v2MetricVecs)
	return nil
}

// useV2 判断本次调用是否进入 v2 采集。
// Pull 模式全部服务调用走 v2；Push 模式只有 MCP 和 Agent 走 v2，普通微服务继续走 v1。
func (s *PrometheusReporter) useV2(val *model.ServiceCallResult) bool {
	if s.v2Collector == nil || s.cfg == nil {
		return false
	}
	if s.cfg.Type != _metricsPush {
		return true
	}
	return model.NormalizeInstanceType(val.GetInstanceType()) != model.InstanceTypeMicroservice
}

// v2Partition 返回 v2 窗口分区。Push 模式按 UTC 完成分钟划分，完成时间未填时用收到结果的时刻。
func (s *PrometheusReporter) v2Partition(val *model.ServiceCallResult) statcommon.V2Partition {
	partition := statcommon.V2Partition{
		InstanceType: string(model.NormalizeInstanceType(val.GetInstanceType())),
	}
	if s.cfg != nil && s.cfg.Type == _metricsPush {
		completedAt := val.GetCompletedAt()
		if completedAt.IsZero() {
			completedAt = time.Now()
		}
		partition.Minute = completedAt.UTC().Truncate(time.Minute).Unix()
	}
	return partition
}

// applyV2Pull 把本周期封存的 v2 快照写入 Gauge，并清理本周期缺失的序列。
func (s *PrometheusReporter) applyV2Pull() {
	if s.v2Exporter == nil || s.v2Collector == nil {
		return
	}
	if dropped := s.v2Collector.Dropped(); dropped > 0 &&
		time.Since(s.v2DroppedLogTime) >= pushErrLogInterval {
		s.logCtx.GetStatReportLogger().Errorf(
			"[metrics][pull][v2] active window capacity reached, dropped %d new label groups", dropped)
		s.v2DroppedLogTime = time.Now()
	}
	s.v2Exporter.apply(s.v2Collector.Seal())
}

func v2MetricHelp(name string) string {
	switch name {
	case statcommon.MetricsNameUpstreamRequestTotal:
		return "total of request per window"
	case statcommon.MetricsNameUpstreamRequestSuccess:
		return "total of success request per window"
	case statcommon.MetricsNameUpstreamRequest4xx:
		return "total of request with HTTP status 400-499 per window"
	case statcommon.MetricsNameUpstreamRequest5xx:
		return "total of request with HTTP status 500-599 per window"
	case statcommon.MetricsNameUpstreamRequestTimeout:
		return "total of request delay per window"
	case statcommon.MetricsNameUpstreamRequestMaxTimeout:
		return "maximum request delay per window"
	case statcommon.MetricsNameUpstreamRequestMinTimeout:
		return "minimum request delay per window"
	default:
		return name
	}
}

func (s *PrometheusReporter) prepare() {
	s.once.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		s.cancel = cancel
		switch s.cfg.Type {
		case _metricsPush:
			s.action = &PushAction{
				initCtx:  s.initCtx,
				reporter: s,
				cfg:      s.cfg,
			}
		default:
			s.action = &PullAction{
				initCtx:  s.initCtx,
				reporter: s,
				cfg:      s.cfg,
			}
		}
		s.action.Init(s.initCtx, s)
		s.action.Run(ctx)
	})
}

// Info 插件信息.
func (s *PrometheusReporter) Info() model.StatInfo {
	s.prepare() // 确保 action 已初始化，避免并发读写竞态
	if s.action == nil {
		return model.StatInfo{}
	}
	return s.action.Info()
}

// Destroy .销毁插件.
func (s *PrometheusReporter) Destroy() error {
	if s.PluginBase != nil {
		if err := s.PluginBase.Destroy(); err != nil {
			return err
		}
	}
	if s.RunContext != nil {
		if err := s.RunContext.Destroy(); err != nil {
			return err
		}
	}
	if s.cancel != nil {
		s.cancel()
	}
	if s.action != nil {
		s.action.Close()
	}
	return nil
}

type metricsHttpHandler struct {
	handler http.Handler
	lock    sync.RWMutex
}

// ServeHTTP 提供 prometheus http 服务.
func (p *metricsHttpHandler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	p.lock.RLock()
	defer p.lock.RUnlock()
	p.handler.ServeHTTP(writer, request)
}

type ReportAction interface {
	Init(initCtx *plugin.InitContext, reporter *PrometheusReporter)
	Run(ctx context.Context)
	Info() model.StatInfo
	Close()
}

type PullAction struct {
	initCtx  *plugin.InitContext
	reporter *PrometheusReporter
	cfg      *Config
	clientIP string
	bindIP   string
	bindPort atomic.Int32 // 使用 atomic 保证并发安全
	ln       net.Listener
}

func (pa *PullAction) Init(initCtx *plugin.InitContext, reporter *PrometheusReporter) {
	pa.clientIP = initCtx.Config.GetGlobal().GetAPI().GetBindIP()
	pa.bindIP = initCtx.Config.GetGlobal().GetAPI().GetBindIP()
	cfgValue := initCtx.Config.GetGlobal().GetStatReporter().GetPluginConfig(PluginName)
	if cfgValue == nil {
		return
	}
	pa.cfg = cfgValue.(*Config)
	if len(pa.cfg.IP) != 0 {
		pa.bindIP = pa.cfg.IP
	}
	pa.bindPort.Store(int32(pa.cfg.port))
}

func (pa *PullAction) Close() {
	if pa.ln != nil {
		_ = pa.ln.Close()
	}
}

func (pa *PullAction) doAggregation(ctx context.Context) {
	ticker := time.NewTicker(pa.cfg.Interval)
	lastRevisionLogTime := time.Time{}

	action := func() {
		defer func() {
			if err := recover(); err != nil {
				pa.reporter.logCtx.GetStatReportLogger().Errorf("[metrics][pull] stat metrics prometheus panic", zap.Any("error", err))
			}
		}()
		pa.reporter.logCtx.GetStatReportLogger().Debugf("[metrics][pull] start aggregation stat metrics prometheus")

		pa.reporter.aggregateServiceCallGroups()
		statcommon.PutDataFromContainerInOrder(pa.reporter.metricVecCaches, pa.reporter.circuitBreakerCollector, 0)
		statcommon.PutDataFromContainerInOrder(pa.reporter.metricVecCaches, pa.reporter.rateLimitCollector,
			pa.reporter.rateLimitCollector.GetCurrentRevision())
		pa.reporter.applyV2Pull()

		pa.reporter.incServiceCallRevisions()
		insRevision := pa.reporter.insCollector.GetCurrentRevision()
		rateLimitRevision := pa.reporter.rateLimitCollector.IncRevision()

		insCount := len(pa.reporter.insCollector.CollectValues())
		rlCount := len(pa.reporter.rateLimitCollector.CollectValues())
		pa.reporter.logCtx.GetStatReportLogger().Debugf(
			"[metrics][pull] aggregation done: insMetrics=%d rateLimitMetrics=%d insRevision=%d rateLimitRevision=%d",
			insCount, rlCount, insRevision, rateLimitRevision)

		if time.Since(lastRevisionLogTime) >= 30*time.Minute {
			pa.reporter.logCtx.GetStatReportLogger().Infof("[metrics][pull] revision collector inc current revision to %d", insRevision)
			pa.reporter.logCtx.GetStatReportLogger().Infof("[metrics][pull] collector inc current revision to %d", rateLimitRevision)
			lastRevisionLogTime = time.Now()
		}
	}

	for {
		select {
		case <-ticker.C:
			action()
		case <-ctx.Done():
			ticker.Stop()
			return
		}
	}
}

// registerToAdmin 将 metrics handler 注册到 admin 服务
func (pa *PullAction) serveOnAdmin() {
	adminType := pa.initCtx.Config.GetGlobal().GetAdmin().GetType()
	targetPlugin, err := pa.initCtx.Plugins.GetPlugin(common.TypeAdmin, adminType)
	if err != nil {
		log.GetBaseLogger().Errorf("[metrics][pull] get admin plugin fail: %v", err)
		return
	}
	adminPlugin := targetPlugin.(admin.Admin)
	adminPlugin.Run()
	log.GetBaseLogger().Infof("[metrics][pull] registered metrics handler to admin on port %d", pa.bindPort.Load())
}

func (pa *PullAction) Run(ctx context.Context) {
	if pa.bindPort.Load() < 0 {
		pa.reporter.logCtx.GetStatReportLogger().Warnf("[metrics][pull] metricPort < 0, metrics http-server disabled")
		return
	}
	go pa.doAggregation(ctx)
	// 当 bindPort 等于 admin的端口 时，注册到 admin
	if int(pa.bindPort.Load()) == pa.initCtx.Config.GetGlobal().GetAdmin().GetPort() {
		pa.serveOnAdmin()
		return
	}
	go func() {
		ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", pa.bindIP, pa.bindPort.Load()))
		if err != nil {
			pa.reporter.logCtx.GetStatReportLogger().Errorf("[metrics][pull] start metrics http-server fail: %v", err)
			pa.bindPort.Store(-1)
			return
		}
		pa.ln = ln
		pa.bindPort.Store(int32(ln.Addr().(*net.TCPAddr).Port))
		handler := metricsHttpHandler{
			handler: promhttp.HandlerFor(pa.reporter.gatherer(), promhttp.HandlerOpts{}),
		}

		pa.reporter.logCtx.GetStatReportLogger().Infof("[metrics][pull] start metrics http-server address : %s", fmt.Sprintf("%s:%d", pa.bindIP, pa.bindPort.Load()))
		if err := http.Serve(ln, &handler); err != nil {
			pa.reporter.logCtx.GetStatReportLogger().Errorf("[metrics][pull] start metrics http-server fail : %s", err)
			return
		}
	}()
}

// Info 插件信息.
func (pa *PullAction) Info() model.StatInfo {
	port := pa.bindPort.Load()
	if port <= 0 {
		return model.StatInfo{}
	}
	return model.StatInfo{
		Target:   PluginName,
		Port:     uint32(port),
		Path:     "/metrics",
		Protocol: "http",
	}
}

type PushAction struct {
	initCtx  *plugin.InitContext
	reporter *PrometheusReporter
	cfg      *Config
	pusher   *push.Pusher
	// v2 在 reportVersion 为 2 时负责 MCP 和 Agent 的封存、发送和重试。
	v2 *v2PushManager
	// typePushers 按实例类型拆分推送时的 pusher 列表；未开启拆分时为空。
	typePushers []*typePusher
	// resolvedAddress 解析后的 pushgateway 地址：优先使用 cfg.Address，
	// 为空时通过 Polaris 服务发现获取，避免 Init 时机过早导致的超时
	resolvedAddress string
	// push 失败日志收敛字段：首次 ERROR，后续同一错误每 30s 一次 WARN
	lastPushErr    string
	lastPushErrLog time.Time
}

// typePusher 按实例类型拆分推送的一个 pusher。
type typePusher struct {
	pusher *push.Pusher
	group  *serviceCallGroup
	// instanceType 是该 pusher 承载的实例类型。
	instanceType model.InstanceType
	// pending 为 true 表示当前 revision 的数据尚未成功推送。
	pending bool
}

func (pa *PushAction) Init(initCtx *plugin.InitContext, reporter *PrometheusReporter) {
	pa.initCtx = initCtx
	pa.reporter = reporter
	cfgValue := initCtx.Config.GetGlobal().GetStatReporter().GetPluginConfig(PluginName)
	if cfgValue == nil {
		return
	}
	pa.cfg = cfgValue.(*Config)
	if pa.cfg.ReportVersion == 2 {
		pa.v2 = newV2PushManager(reporter, initCtx.SDKContextID)
	}
	// address 非空直接创建 pusher；为空则推迟到首轮 push 周期时通过服务发现解析地址，
	// 避免 Init 时 SDK 尚未完全就绪导致 SyncGetOneInstance 超时。
	if pa.cfg.Address != "" {
		pa.resolvedAddress = pa.cfg.Address
		reporter.logCtx.GetStatReportLogger().Infof(
			"[metrics][push] pushgateway address from config: %s", pa.resolvedAddress)
		pa.buildPushers(pa.resolvedAddress)
	}
}

func (pa *PushAction) Close() {
	if pa.v2 != nil {
		pa.v2.close()
	}
	if pa.pusher != nil {
		pa.pusher.Delete()
	}
	for _, tp := range pa.typePushers {
		if tp.pusher != nil {
			_ = tp.pusher.Delete()
		}
	}
}

// hasPushers 判断 pusher 是否已创建。
func (pa *PushAction) hasPushers() bool {
	return pa.pusher != nil || len(pa.typePushers) > 0
}

// buildPushers 按配置创建 pusher：未开启拆分时沿用单 pusher，开启后按实例类型拆分。
func (pa *PushAction) buildPushers(address string) {
	sdkContextID := ""
	if pa.initCtx != nil {
		sdkContextID = pa.initCtx.SDKContextID
	}
	if pa.v2 != nil {
		pa.v2.setAddress(address)
	}
	if !pa.cfg.PushByInstanceType {
		pa.pusher = push.
			New(address, _defaultJobName).
			Gatherer(pa.reporter.gatherer()).
			Grouping(_defaultJobInstance, sdkContextID)
		return
	}
	pa.typePushers = nil
	for _, spec := range []struct {
		instanceType  model.InstanceType
		groupingName  string
		groupingValue string
	}{
		{model.InstanceTypeMicroservice, _defaultJobInstance, sdkContextID},
		{model.InstanceTypeMCP, statcommon.CalleeInstanceType, string(model.InstanceTypeMCP)},
		{model.InstanceTypeA2A, statcommon.CalleeInstanceType, string(model.InstanceTypeA2A)},
	} {
		group := pa.reporter.serviceCallGroupFor(spec.instanceType)
		gatherer := prometheus.Gatherer(group.registry)
		if spec.groupingName == statcommon.CalleeInstanceType {
			gatherer = &instanceTypeGatherer{gatherer: group.registry, label: spec.groupingName}
		}
		pa.typePushers = append(pa.typePushers, &typePusher{
			pusher: push.
				New(address, _defaultJobName).
				Gatherer(gatherer).
				Grouping(spec.groupingName, spec.groupingValue),
			group:        group,
			instanceType: spec.instanceType,
			pending:      true,
		})
	}
}

// aggregate 把各分组和限流、熔断的当前 revision 数据写入 GaugeVec。
func (pa *PushAction) aggregate() {
	pa.reporter.aggregateServiceCallGroups()
	statcommon.PutDataFromContainerInOrder(pa.reporter.metricVecCaches, pa.reporter.circuitBreakerCollector, 0)
	statcommon.PutDataFromContainerInOrder(pa.reporter.metricVecCaches, pa.reporter.rateLimitCollector,
		pa.reporter.rateLimitCollector.GetCurrentRevision())
}

// push 推送当前 revision 的数据。拆分推送时各分组独立推进 revision，
// 失败的分組保持 pending，下一周期只重推失败的分組。
func (pa *PushAction) push() error {
	if len(pa.typePushers) == 0 {
		if err := pa.pusher.Push(); err != nil {
			return err
		}
		pa.reporter.incServiceCallRevisions()
		pa.reporter.rateLimitCollector.IncRevision()
		return nil
	}
	var pushErr error
	for _, tp := range pa.typePushers {
		if !tp.pending {
			continue
		}
		if pa.hasData(tp) {
			if err := tp.pusher.Push(); err != nil {
				if pushErr == nil {
					pushErr = err
				}
				continue
			}
		}
		// 没有样本时跳过空推送，同样推进 revision。
		pa.markPushed(tp)
	}
	return pushErr
}

// markPushed 标记分组当前 revision 已推送并推进 revision。
func (pa *PushAction) markPushed(tp *typePusher) {
	tp.pending = false
	tp.group.insCollector.IncRevision()
	if tp.instanceType == model.InstanceTypeMicroservice {
		pa.reporter.rateLimitCollector.IncRevision()
	}
}

// hasData 判断分组当前 revision 是否有可推送的样本。
func (pa *PushAction) hasData(tp *typePusher) bool {
	if len(tp.group.insCollector.CollectValues()) > 0 {
		return true
	}
	if tp.instanceType != model.InstanceTypeMicroservice {
		return false
	}
	return len(pa.reporter.rateLimitCollector.CollectValues()) > 0 ||
		len(pa.reporter.circuitBreakerCollector.CollectValues()) > 0
}

// instanceTypeGatherer 推送前剥离样本上的分组标签。
// client_golang 的 Pusher 拒绝携带分组标签的样本，而网关只读 URL 分组标签，
// 样本上的同名标签不影响 Barad 维度。
type instanceTypeGatherer struct {
	gatherer prometheus.Gatherer
	label    string
}

// Gather 实现 prometheus.Gatherer。registry.Gather 每次返回新的 MetricFamily 和 Metric，
// 但 Metric 的 Label 切片与 GaugeVec 内部共享，所以只替换切片，不原地裁剪。
func (g *instanceTypeGatherer) Gather() ([]*dto.MetricFamily, error) {
	families, err := g.gatherer.Gather()
	if err != nil {
		return nil, err
	}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			labels := metric.GetLabel()
			// GaugeVec 的 Write 会把内部 labelPairs 切片直接赋给导出的 Metric，
			// 原地裁剪会污染 gauge 自身的标签，必须新建切片。
			kept := make([]*dto.LabelPair, 0, len(labels))
			for _, pair := range labels {
				if pair.GetName() == g.label {
					continue
				}
				kept = append(kept, pair)
			}
			metric.Label = kept
		}
	}
	return families, nil
}

func (pa *PushAction) Run(ctx context.Context) {
	go func() {
		pushTicker := time.NewTicker(pa.cfg.Interval)
		lastRevisionLogTime := time.Time{}

		action := func() {
			defer func() {
				if err := recover(); err != nil {
					pa.reporter.logCtx.GetStatReportLogger().Errorf("[metrics][push] stat metrics to pushgateway panic", zap.Any("error", err))
				}
			}()

			// 首次 push 时若 pusher 尚未创建（address 为空且 Init 时未创建），
			// 通过 Polaris 服务发现懒解析地址。此时 SDK 已运行一段时间，
			// 服务发现连接已就绪，避免 Init 时机过早导致的超时。
			if !pa.hasPushers() {
				addr, err := resolvePushAddress(pa.initCtx, pa.cfg)
				if err != nil {
					pa.reporter.logCtx.GetStatReportLogger().Debugf(
						"[metrics][push] pushgateway service discovery pending: %v, will retry next cycle", err)
					return
				}
				pa.resolvedAddress = addr
				pa.reporter.logCtx.GetStatReportLogger().Infof(
					"[metrics][push] pushgateway address resolved via service discovery (%s/%s): %s",
					pa.cfg.PushGatewayNamespace, pa.cfg.PushGatewayService, pa.resolvedAddress)
				pa.buildPushers(pa.resolvedAddress)
			}

			pa.reporter.logCtx.GetStatReportLogger().Debugf("[metrics][push] start push stat metrics to pushgateway")

			if pa.v2 != nil {
				pa.v2.tick()
			}
			pa.aggregate()

			insCount := len(pa.reporter.insCollector.CollectValues())
			rlCount := len(pa.reporter.rateLimitCollector.CollectValues())
			// 若地址由服务发现解析，日志中打印实际地址；否则与 old 行为一致
			addr := pa.cfg.Address
			if addr == "" {
				addr = pa.resolvedAddress
			}
			pa.reporter.logCtx.GetStatReportLogger().Debugf(
				"[metrics][push] aggregation done: insMetrics=%d rateLimitMetrics=%d, pushing to %s",
				insCount, rlCount, addr)

			if err := pa.push(); err != nil {
				pa.logPushError(err)
				return
			}

			// push 成功：若之前有失败记录，输出恢复 INFO 级别日志（首次恢复，事件级）
			if pa.lastPushErr != "" {
				pa.reporter.logCtx.GetStatReportLogger().Infof(
					"[metrics][push] push metrics to pushgateway recovered (was failing: %s)", pa.lastPushErr)
				pa.lastPushErr = ""
			}

			if time.Since(lastRevisionLogTime) >= 30*time.Minute {
				pa.reporter.logCtx.GetStatReportLogger().Infof("[metrics][push] revision collector inc current revision to %d",
					pa.reporter.insCollector.GetCurrentRevision())
				pa.reporter.logCtx.GetStatReportLogger().Infof("[metrics][push] collector inc current revision to %d",
					pa.reporter.rateLimitCollector.GetCurrentRevision())
				lastRevisionLogTime = time.Now()
			}
		}

		for {
			select {
			case <-pushTicker.C:
				action()
			case <-ctx.Done():
				pushTicker.Stop()
				return
			}
		}
	}()
}

// logPushError 收敛 push 失败日志：首次 ERROR，后续同一错误 30s WARN。
// 对齐 checker.go detectLogError 的收敛模式。
func (pa *PushAction) logPushError(err error) {
	errStr := err.Error()
	now := time.Now()
	// 首次失败 / 距上次打印超时 / 错误信息变更 → 打印
	if pa.lastPushErr != errStr || now.Sub(pa.lastPushErrLog) >= pushErrLogInterval {
		if pa.lastPushErr == "" {
			pa.reporter.logCtx.GetStatReportLogger().Errorf(
				"push metrics to pushgateway fail: %s", errStr)
		} else {
			pa.reporter.logCtx.GetStatReportLogger().Warnf(
				"push metrics to pushgateway still failing (last error unchanged for %v): %s",
				now.Sub(pa.lastPushErrLog).Round(time.Second), errStr)
		}
		pa.lastPushErrLog = now
	}
	pa.lastPushErr = errStr
}

// resolvePushAddress 解析 pushgateway 地址。
// 优先使用 cfg.Address，为空时通过 Polaris 服务发现查 pushgateway 实例。
// 设置 5s 超时 + 1 次重试，避免 cold start 时的默认 1s 超时过早失败。
func resolvePushAddress(initCtx *plugin.InitContext, cfg *Config) (string, error) {
	if initCtx == nil || initCtx.ValueCtx == nil || initCtx.ValueCtx.GetEngine() == nil {
		return "", fmt.Errorf("pushgateway service discovery unavailable: engine not ready")
	}
	svc := cfg.PushGatewayService
	ns := cfg.PushGatewayNamespace
	req := &model.GetOneInstanceRequest{
		FlowID:    uint64(time.Now().Unix()),
		Service:   svc,
		Namespace: ns,
	}
	req.SetTimeout(5 * time.Second)
	req.SetRetryCount(1)
	resp, err := initCtx.ValueCtx.GetEngine().SyncGetOneInstance(req)
	if err != nil {
		return "", fmt.Errorf("fail to get pushgateway instance from service %s/%s: %w", ns, svc, err)
	}
	instances := resp.GetInstances()
	if len(instances) == 0 {
		return "", fmt.Errorf("pushgateway service %s/%s has no instances", ns, svc)
	}
	return fmt.Sprintf("%s:%d", instances[0].GetHost(), instances[0].GetPort()), nil
}

// Info 插件信息.
func (pa *PushAction) Info() model.StatInfo {
	return model.StatInfo{}
}
