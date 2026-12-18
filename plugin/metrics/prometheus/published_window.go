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
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
)

// publishedMetricsHandler exports one consistent v2 Pull window and attaches
// its ID to the response for collectors that merge multiple windows.
type publishedMetricsHandler struct {
	reporter *PrometheusReporter
}

type publishedWindowGatherer struct {
	reporter *PrometheusReporter
	header   http.Header
}

func (g *publishedWindowGatherer) Gather() ([]*dto.MetricFamily, error) {
	families, windowID, err := g.reporter.gatherPublishedWindow()
	if windowID != "" {
		g.header.Set(v2PullWindowIDHeader, windowID)
	}
	return families, err
}

func (p *publishedMetricsHandler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	gatherer := &publishedWindowGatherer{reporter: p.reporter, header: writer.Header()}
	promhttp.HandlerFor(gatherer, promhttp.HandlerOpts{}).ServeHTTP(writer, request)
}

// gatherPublishedWindow returns one v2 Pull window and its ID while holding
// the exporter read lock, so the response header and body describe the same
// published generation.
func (s *PrometheusReporter) gatherPublishedWindow() ([]*dto.MetricFamily, string, error) {
	if s.v2Exporter == nil {
		families, err := s.gatherer().Gather()
		return families, "", err
	}
	s.v2Exporter.mu.RLock()
	defer s.v2Exporter.mu.RUnlock()
	gatherers := make(prometheus.Gatherers, 0, len(s.serviceCallGroups)+1)
	if len(s.serviceCallGroups) == 0 {
		gatherers = append(gatherers, s.registry)
	} else {
		for _, group := range s.serviceCallGroups {
			gatherers = append(gatherers, group.registry)
		}
	}
	gatherers = append(gatherers, s.v2Exporter.registry)
	families, err := gatherers.Gather()
	return families, s.v2Exporter.windowIDLocked(), err
}
