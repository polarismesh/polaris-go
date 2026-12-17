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
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/client_golang/prometheus/push"
	dto "github.com/prometheus/client_model/go"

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
	pushRequestTimeout  = 5 * time.Second
	pushShutdownTimeout = 5 * time.Second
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
	// v2Exporter 负责 v2 Pull 的快照写入和缺失序列清理。
	v2Exporter      *v2PullExporter
	v2DroppedLog    windowDropLogger
	v2InvalidLogged time.Time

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
	if s.RunContext != nil && s.IsDestroyed() {
		return nil
	}
	s.prepare()
	switch metricsType {
	case model.ServiceStat:
		val, ok := metricsVal.(*model.ServiceCallResult)
		if ok {
			if val == nil {
				return nil
			}
			labels := statcommon.ConvertInsGaugeToLabels(val, s.clientIP)
			if err := validateMetricLabels(labels); err != nil {
				return err
			}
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
			if err := validateMetricLabels(labels); err != nil {
				return err
			}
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
			if err := validateMetricLabels(labels); err != nil {
				return err
			}
			s.logCtx.GetStatReportLogger().Debugf("[metrics][report] CircuitBreakStat received: method=%s status=%s labels=%v",
				val.Method, val.CBStatus.GetStatus(), labels)
			s.circuitBreakerCollector.CollectStatInfo(val, labels, statcommon.CircuitBreakerStrategy,
				statcommon.CircuitBreakerLabelOrder)
		}
	}
	return nil
}

func validateMetricLabels(labels map[string]string) error {
	for name, value := range labels {
		if !utf8.ValidString(value) {
			return model.NewSDKError(model.ErrCodeAPIInvalidArgument, nil, "metric label %q must be valid UTF-8", name)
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
		s.serviceCallGroups[statcommon.NormalizeV2InstanceType(instanceType)] = group
	}
	return nil
}

// serviceCallGroupFor 返回实例类型对应的分组；未初始化分组时回退到主 registry。
func (s *PrometheusReporter) serviceCallGroupFor(instanceType model.InstanceType) *serviceCallGroup {
	if group, ok := s.serviceCallGroups[statcommon.NormalizeV2InstanceType(instanceType)]; ok {
		return group
	}
	return &serviceCallGroup{
		registry:        s.registry,
		metricVecCaches: s.metricVecCaches,
		insCollector:    s.insCollector,
	}
}

func (s *PrometheusReporter) publishServiceCallGroups() {
	if len(s.serviceCallGroups) == 0 {
		s.insCollector.PublishAndAdvance(s.metricVecCaches)
		return
	}
	for _, group := range s.serviceCallGroups {
		group.insCollector.PublishAndAdvance(group.metricVecCaches)
	}
}

// gatherer 合并各分组的 registry，Pull 和未拆分推送共用。
// 各分组指标名、help 和类型一致，序列按 callee_instance_type 互不重叠。
func (s *PrometheusReporter) gatherer() prometheus.Gatherer {
	if len(s.serviceCallGroups) == 0 {
		if s.v2Exporter == nil {
			return s.registry
		}
		return prometheus.Gatherers{s.registry, s.v2Exporter}
	}
	gatherers := make(prometheus.Gatherers, 0, len(s.serviceCallGroups))
	for _, group := range s.serviceCallGroups {
		gatherers = append(gatherers, group.registry)
	}
	if s.v2Exporter != nil {
		gatherers = append(gatherers, s.v2Exporter)
	}
	return gatherers
}

// initV2 在 reportVersion 为 2 时初始化 v2 采集器和 Pull 导出用的 GaugeVec。
func (s *PrometheusReporter) initV2() error {
	if s.cfg == nil || s.cfg.ReportVersion != 2 {
		return nil
	}
	s.v2Collector = statcommon.NewV2Collector()
	if s.cfg.Type == _metricsPull {
		var err error
		s.v2Exporter, err = newV2PullExporter()
		return err
	}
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
	return statcommon.NormalizeV2InstanceType(val.GetInstanceType()) != model.InstanceTypeMicroservice
}

// v2Partition 返回 v2 窗口分区。Push 模式按 UTC 完成分钟划分，完成时间未填时用收到结果的时刻。
func (s *PrometheusReporter) v2Partition(val *model.ServiceCallResult) statcommon.V2Partition {
	partition := statcommon.V2Partition{
		InstanceType: string(statcommon.NormalizeV2InstanceType(val.GetInstanceType())),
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
	s.v2DroppedLog.report(s.logCtx.GetStatReportLogger(), _metricsPull, s.v2Collector.Dropped())
	if skipped := s.v2Exporter.apply(s.v2Collector.Seal()); skipped > 0 &&
		time.Since(s.v2InvalidLogged) >= pushErrLogInterval {
		s.logCtx.GetStatReportLogger().Warnf("[metrics][pull][v2] skipped %d invalid label groups", skipped)
		s.v2InvalidLogged = time.Now()
	}
}

type windowDropLogger struct {
	lastTotal uint64
	lastLog   time.Time
}

func (l *windowDropLogger) report(logger log.Logger, mode string, total uint64) {
	if total == l.lastTotal || time.Since(l.lastLog) < pushErrLogInterval {
		return
	}
	logger.Warnf("[metrics][%s][v2] active window capacity reached, dropped_groups=%d dropped_total=%d",
		mode, total-l.lastTotal, total)
	l.lastTotal = total
	l.lastLog = time.Now()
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
	// Wait for any concurrent lazy initialization before closing its action.
	s.once.Do(func() {})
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
	initCtx    *plugin.InitContext
	reporter   *PrometheusReporter
	cfg        *Config
	clientIP   string
	bindIP     string
	bindPort   atomic.Int32 // 使用 atomic 保证并发安全
	listenerMu sync.Mutex
	closed     bool
	ln         net.Listener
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
	pa.listenerMu.Lock()
	defer pa.listenerMu.Unlock()
	pa.closed = true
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
				pa.reporter.logCtx.GetStatReportLogger().Errorf("[metrics][pull] stat metrics prometheus panic: %v", err)
			}
		}()
		pa.reporter.logCtx.GetStatReportLogger().Debugf("[metrics][pull] start aggregation stat metrics prometheus")

		pa.reporter.publishServiceCallGroups()
		statcommon.PutDataFromContainerInOrder(pa.reporter.metricVecCaches, pa.reporter.circuitBreakerCollector, 0)
		pa.reporter.rateLimitCollector.PublishAndAdvance(pa.reporter.metricVecCaches)
		pa.reporter.applyV2Pull()

		insRevision := pa.reporter.insCollector.GetCurrentRevision()
		rateLimitRevision := pa.reporter.rateLimitCollector.GetCurrentRevision()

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
	go pa.serve(ctx)
}

func (pa *PullAction) serve(ctx context.Context) {
	ln, err := net.Listen("tcp", net.JoinHostPort(pa.bindIP, strconv.Itoa(int(pa.bindPort.Load()))))
	if err != nil {
		pa.reporter.logCtx.GetStatReportLogger().Errorf("[metrics][pull] start metrics http-server fail: %v", err)
		pa.bindPort.Store(-1)
		return
	}
	pa.listenerMu.Lock()
	if pa.closed || ctx.Err() != nil {
		pa.listenerMu.Unlock()
		_ = ln.Close()
		return
	}
	pa.ln = ln
	pa.bindPort.Store(int32(ln.Addr().(*net.TCPAddr).Port))
	pa.listenerMu.Unlock()

	handler := metricsHttpHandler{
		handler: promhttp.HandlerFor(pa.reporter.gatherer(), promhttp.HandlerOpts{}),
	}
	pa.reporter.logCtx.GetStatReportLogger().Infof("[metrics][pull] start metrics http-server address: %s", ln.Addr())
	if err := http.Serve(ln, &handler); err != nil && ctx.Err() == nil {
		pa.reporter.logCtx.GetStatReportLogger().Errorf("[metrics][pull] start metrics http-server fail : %s", err)
	}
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
	initCtx       *plugin.InitContext
	reporter      *PrometheusReporter
	cfg           *Config
	pusher        *push.Pusher
	client        *http.Client
	pending       bool
	v2            *v2PushManager
	discovery     *pushGatewayDiscovery
	legacyGateway *discoveredPushGateway
	legacyAddress string
	legacyGroups  map[legacyPushGroup]*push.Pusher

	typePushers      []*typePusher
	cancel           context.CancelFunc
	closeOnce        sync.Once
	legacyDone       <-chan struct{}
	v2Done           <-chan struct{}
	lastDiscoveryLog time.Time
	lastPushErr      string
	lastPushErrLog   time.Time
}

// typePusher 按实例类型拆分推送的一个 pusher。
type typePusher struct {
	pusher *push.Pusher
	group  *serviceCallGroup
	// instanceType 是该 pusher 承载的实例类型。
	instanceType model.InstanceType
	// pending keeps the published gauges stable until the v1 request succeeds.
	pending bool
}

type legacyPushGroup struct {
	address      string
	instanceType model.InstanceType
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
	if address := strings.TrimSpace(pa.cfg.Address); address != "" {
		reporter.logCtx.GetStatReportLogger().Infof("[metrics][push] using configured pushgateway address")
		pa.buildPushers(address)
	} else {
		pa.initDiscovery()
	}
}

func (pa *PushAction) initDiscovery() {
	pa.discovery = &pushGatewayDiscovery{initCtx: pa.initCtx, cfg: pa.cfg}
	if pa.v2 != nil {
		pa.v2.discovery = pa.discovery
	}
}

func (pa *PushAction) Close() {
	pa.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), pushShutdownTimeout)
		defer cancel()
		pa.close(ctx)
	})
}

func (pa *PushAction) close(ctx context.Context) {
	if pa.cancel != nil {
		pa.cancel()
	}

	var flushed <-chan struct{}
	if pa.v2 != nil {
		done := make(chan struct{})
		flushed = done
		go func() {
			defer close(done)
			if waitForPushWorker(ctx, pa.v2Done) {
				pa.v2.flush(ctx)
			}
		}()
	}
	if waitForPushWorker(ctx, pa.legacyDone) {
		pa.deleteLegacyGroups(ctx)
	}
	waitForPushWorker(ctx, flushed)
	if pa.v2 != nil {
		pa.v2.logRemaining()
	}
}

func waitForPushWorker(ctx context.Context, done <-chan struct{}) bool {
	if done != nil {
		select {
		case <-ctx.Done():
			return false
		case <-done:
		}
	}
	return ctx.Err() == nil
}

// Pusher.Delete does not accept a context in the pinned Prometheus client.
type legacyDeleteClient struct {
	ctx    context.Context
	client *http.Client
}

func (c legacyDeleteClient) Do(req *http.Request) (*http.Response, error) {
	return c.client.Do(req.WithContext(c.ctx))
}

func (pa *PushAction) deleteLegacyGroups(ctx context.Context) {
	if pa.initCtx == nil || pa.initCtx.SDKContextID == "" {
		return
	}
	if len(pa.legacyGroups) == 0 {
		return
	}
	httpClient := *pa.client
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := legacyDeleteClient{ctx: ctx, client: &httpClient}
	for _, pusher := range pa.legacyGroups {
		pa.deleteLegacyGroup(pusher, client)
	}
}

func (pa *PushAction) deleteLegacyGroup(pusher *push.Pusher, client legacyDeleteClient) {
	if client.ctx.Err() != nil {
		return
	}
	if err := pusher.Client(client).Delete(); err != nil {
		pa.reporter.logCtx.GetStatReportLogger().Warnf("[metrics][push] delete legacy group: %v", err)
	}
}

// hasPushers 判断 pusher 是否已创建。
func (pa *PushAction) hasPushers() bool {
	return pa.pusher != nil || len(pa.typePushers) > 0
}

// buildPushers 按配置创建 pusher：未开启拆分时沿用单 pusher，开启后按实例类型拆分。
func (pa *PushAction) buildPushers(address string) {
	pa.legacyAddress = address
	pushURL := address
	if target, err := parsePushGatewayAddress(address); err == nil {
		pushURL = target.String()
	}
	sdkContextID := ""
	if pa.initCtx != nil {
		sdkContextID = pa.initCtx.SDKContextID
	}
	if pa.v2 != nil && pa.discovery == nil {
		pa.v2.setAddress(address)
	}
	if pa.client == nil {
		pa.client = &http.Client{Timeout: pushRequestTimeout}
	}
	var client push.HTTPDoer = pa.client
	if pa.discovery != nil {
		client = legacyPushClient{client: pa.client, discovery: pa.discovery, target: pa.legacyGateway}
	}
	if !pa.cfg.PushByInstanceType {
		pa.pusher = push.
			New(pushURL, _defaultJobName).
			Client(client).
			Gatherer(pa.reporter.gatherer()).
			Grouping(_defaultJobInstance, sdkContextID)
		return
	}
	if len(pa.typePushers) == 0 {
		for _, instanceType := range []model.InstanceType{
			model.InstanceTypeMicroservice, model.InstanceTypeMCP, model.InstanceTypeA2A,
		} {
			if pa.v2 != nil && instanceType != model.InstanceTypeMicroservice {
				continue
			}
			pa.typePushers = append(pa.typePushers, &typePusher{
				group: pa.reporter.serviceCallGroupFor(instanceType), instanceType: instanceType,
			})
		}
	}
	for _, tp := range pa.typePushers {
		gatherer := prometheus.Gatherer(tp.group.registry)
		pusher := push.New(pushURL, _defaultJobName).Client(client).Grouping(_defaultJobInstance, sdkContextID)
		if tp.instanceType != model.InstanceTypeMicroservice {
			gatherer = &instanceTypeGatherer{gatherer: gatherer, label: statcommon.CalleeInstanceType}
			pusher.Grouping(statcommon.CalleeInstanceType, string(tp.instanceType))
		}
		tp.pusher = pusher.Gatherer(gatherer)
	}
}

type legacyPushClient struct {
	client    *http.Client
	discovery *pushGatewayDiscovery
	target    *discoveredPushGateway
}

func (c legacyPushClient) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.client.Do(req)
	if req.Context().Err() == nil && (err != nil || isRetryableV2Status(resp.StatusCode)) {
		c.discovery.invalidate(c.target)
	}
	return resp, err
}

func (pa *PushAction) pushLegacyGroup(ctx context.Context, pusher *push.Pusher, instanceType model.InstanceType) error {
	if pa.legacyGroups == nil {
		pa.legacyGroups = make(map[legacyPushGroup]*push.Pusher)
	}
	// The gateway may have applied the write before a transport error occurs.
	pa.legacyGroups[legacyPushGroup{address: pa.legacyAddress, instanceType: instanceType}] = pusher
	return pusher.PushContext(ctx)
}

func (pa *PushAction) publishLegacyAuxiliaryMetrics() bool {
	_, rateLimitChanged := pa.reporter.rateLimitCollector.PublishAndAdvanceWithChange(pa.reporter.metricVecCaches)
	statcommon.PutDataFromContainerInOrder(pa.reporter.metricVecCaches, pa.reporter.circuitBreakerCollector, 0)
	return rateLimitChanged || len(pa.reporter.circuitBreakerCollector.CollectValues()) > 0
}

// push publishes fresh windows and retries any group whose previous snapshot is still pending.
func (pa *PushAction) push(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(pa.typePushers) == 0 {
		if !pa.pending {
			pa.reporter.publishServiceCallGroups()
			pa.publishLegacyAuxiliaryMetrics()
			pa.pending = true
		}
		if err := pa.pushLegacyGroup(ctx, pa.pusher, ""); err != nil {
			return err
		}
		pa.pending = false
		return nil
	}
	for _, tp := range pa.typePushers {
		if tp.pending {
			continue
		}
		_, tp.pending = tp.group.insCollector.PublishAndAdvanceWithChange(tp.group.metricVecCaches)
		if tp.instanceType == model.InstanceTypeMicroservice && pa.publishLegacyAuxiliaryMetrics() {
			tp.pending = true
		}
	}
	var pushErr error
	for _, tp := range pa.typePushers {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !tp.pending {
			continue
		}
		if err := pa.pushLegacyGroup(ctx, tp.pusher, tp.instanceType); err != nil {
			if pushErr == nil {
				pushErr = err
			}
			continue
		}
		tp.pending = false
	}
	return pushErr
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
	ctx, pa.cancel = context.WithCancel(ctx)
	if pa.discovery == nil && !pa.hasPushers() {
		pa.initDiscovery()
	}
	if pa.v2 != nil {
		pa.v2Done = pa.v2.run(ctx, pa.cfg.Interval)
	}
	done := make(chan struct{})
	pa.legacyDone = done
	go func() {
		defer close(done)
		pushTicker := time.NewTicker(pa.cfg.Interval)
		defer pushTicker.Stop()
		for {
			select {
			case <-pushTicker.C:
				pa.pushLegacyWindow(ctx)
			case <-ctx.Done():
				return
			}
		}
	}()
}

func (pa *PushAction) pushLegacyWindow(ctx context.Context) {
	defer func() {
		if err := recover(); err != nil {
			pa.reporter.logCtx.GetStatReportLogger().Errorf("[metrics][push] stat metrics to pushgateway panic: %v", err)
		}
	}()

	if ctx.Err() != nil {
		return
	}
	if pa.discovery != nil {
		target, err := pa.discovery.get(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if time.Since(pa.lastDiscoveryLog) >= pushErrLogInterval {
				pa.reporter.logCtx.GetStatReportLogger().Warnf(
					"[metrics][push] pushgateway service discovery pending: %v", err)
				pa.lastDiscoveryLog = time.Now()
			}
			return
		}
		if pa.legacyGateway != target {
			pa.legacyGateway = target
			pa.buildPushers(target.address)
		}
	}

	if err := pa.push(ctx); err != nil {
		if ctx.Err() == nil {
			pa.logPushError(err)
		}
		return
	}
	if pa.lastPushErr != "" {
		pa.reporter.logCtx.GetStatReportLogger().Infof(
			"[metrics][push] push metrics to pushgateway recovered (was failing: %s)", pa.lastPushErr)
		pa.lastPushErr = ""
	}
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

// Info 插件信息.
func (pa *PushAction) Info() model.StatInfo {
	return model.StatInfo{}
}
