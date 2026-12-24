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

// Package main verifies the Agent catalog against a Polaris deployment.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/polarismesh/polaris-go"
	"github.com/polarismesh/polaris-go/api"
	"github.com/polarismesh/polaris-go/pkg/config"
	sdklog "github.com/polarismesh/polaris-go/pkg/log"
	"github.com/polarismesh/polaris-go/pkg/model"
)

type options struct {
	server, discover, console, sdkLogDir, namespace string
	timeout                                         time.Duration
	keep                                            bool
}

// namespacePattern keeps every run inside its own agent-cache-* namespace, which
// cleanup.sh relies on to remove only fixtures created by this example.
var namespacePattern = regexp.MustCompile(`^agent-cache-[0-9A-Za-z._-]{1,96}$`)

const (
	ordinaryService = "ordinary-service"
	firstAgent      = "agent-a"
	secondAgent     = "agent-b"
)

func main() {
	var opts options
	flag.StringVar(&opts.server, "server", os.Getenv("POLARIS_SERVER"), "Polaris host (default discovery port 8091, console port 8090)")
	flag.StringVar(&opts.discover, "discover-address", os.Getenv("POLARIS_SERVER_ADDRESS"), "Polaris discovery gRPC host:port")
	flag.StringVar(&opts.console, "console-address", os.Getenv("POLARIS_CONSOLE_ADDRESS"), "Polaris management HTTP(S) address")
	flag.StringVar(&opts.namespace, "namespace", "", "Test namespace, defaults to agent-cache-<uuid>")
	flag.DurationVar(&opts.timeout, "timeout", 25*time.Second, "Maximum wait per catalog change")
	flag.StringVar(&opts.sdkLogDir, "sdk-log-dir", "logs/sdk", "Directory for SDK logs, including Discover request and response frames")
	flag.BoolVar(&opts.keep, "keep", false, "After verification keep the process and remote fixtures until cleanup.sh stops it")
	flag.Parse()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, opts); err != nil {
		log.Printf("FAIL %v", err)
		os.Exit(1)
	}
	if !opts.keep {
		// 普通模式的清理在 run 返回前完成，清理失败时 run 已返回错误
		log.Print("PASS Agent catalog refresh over Polaris Discover")
	}
}

func (o *options) setAddresses() error {
	host := strings.TrimSpace(o.server)
	if h, _, err := net.SplitHostPort(host); err == nil {
		if o.discover == "" {
			o.discover = host
		}
		host = h
	}
	host = strings.Trim(host, "[]")
	if o.discover == "" {
		if host == "" {
			return fmt.Errorf("set POLARIS_SERVER or -discover-address")
		}
		o.discover = net.JoinHostPort(host, "8091")
	}
	discoverHost, port, err := net.SplitHostPort(o.discover)
	if err != nil || discoverHost == "" || port == "" {
		return fmt.Errorf("invalid discovery address %q, expected host:port", o.discover)
	}
	if o.console == "" {
		// An explicit gRPC address may differ from the Console host.
		if host == "" {
			host = discoverHost
		}
		o.console = "http://" + net.JoinHostPort(host, "8090")
	}
	origin, err := url.Parse(o.console)
	if err != nil || origin.Hostname() == "" || (origin.Scheme != "http" && origin.Scheme != "https") ||
		origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" {
		return fmt.Errorf("provide an HTTP(S) Console address without credentials or a query")
	}
	return nil
}

func run(ctx context.Context, opts options) (runErr error) {
	if err := opts.setAddresses(); err != nil {
		return err
	}
	if opts.timeout <= 0 {
		return fmt.Errorf("-timeout must be positive")
	}
	if err := api.SetLoggersDir(opts.sdkLogDir); err != nil {
		return err
	}
	if err := sdklog.GetNetworkLogger().SetLogLevel(sdklog.DebugLog); err != nil {
		return err
	}
	token := os.Getenv("POLARIS_TOKEN")
	namespace := opts.namespace
	if namespace == "" {
		namespace = "agent-cache-" + uuid.NewString()
	}
	if !namespacePattern.MatchString(namespace) {
		return fmt.Errorf("invalid namespace %q, expected agent-cache-<letters, digits, '.', '_' or '-'>", namespace)
	}
	fx := fixtures{
		console: consoleClient{
			address: strings.TrimRight(opts.console, "/"),
			token:   token,
			client: &http.Client{
				Timeout:       10 * time.Second,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			},
		},
		namespace: namespace,
	}
	log.Printf("namespace=%s discover=%s console=%s", fx.namespace, opts.discover, opts.console)
	if err := fx.createNamespace(ctx); err != nil {
		return err
	}
	keepFixtures := false
	defer func() {
		if keepFixtures && runErr == nil {
			log.Printf("retained process stopped; namespace %s and its services stay until cleanup.sh deletes them", fx.namespace)
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := fx.cleanup(cleanupCtx); err != nil {
			if runErr == nil {
				runErr = err
			} else {
				log.Printf("cleanup error for %s: %v", fx.namespace, err)
			}
		}
	}()

	cfg := config.NewDefaultConfiguration([]string{opts.discover})
	cfg.GetGlobal().GetServerConnector().SetToken(token)
	cfg.GetGlobal().GetAPI().SetTimeout(opts.timeout)
	cfg.GetGlobal().GetAdmin().SetPort(0)
	cfg.GetGlobal().GetStatReporter().SetEnable(false)
	// Persist LocalCache backups, including Agent catalog snapshots, under ./polaris/backup.
	cfg.GetConsumer().GetLocalCache().SetPersistEnable(true)
	sdkContext, err := api.InitContextByConfig(cfg)
	if err != nil {
		return err
	}
	defer sdkContext.Destroy()
	trace := filepath.Join(opts.sdkLogDir, sdklog.DefaultNetworkLogRotationPath)
	discovery := polaris.NewAgentDiscoveryAPIByContext(sdkContext)
	if err := verifyCatalog(ctx, &fx, discovery, trace, opts.timeout); err != nil {
		return err
	}
	if !opts.keep {
		return nil
	}
	log.Print("VERIFIED Agent catalog refresh over Polaris Discover")
	if err := keepRetained(ctx, &fx, discovery, opts.timeout); err != nil {
		return err
	}
	keepFixtures = true
	return nil
}

// keepRetained recreates the Agent services removed by the verification cases and
// blocks until the process is asked to stop. Remote fixtures are cleaned up only
// by cleanup.sh, never by this process.
func keepRetained(ctx context.Context, fx *fixtures, discovery polaris.AgentDiscoveryAPI, timeout time.Duration) error {
	if err := fx.createService(ctx, firstAgent, "SERVICE_TYPE_AI_AGENT"); err != nil {
		return err
	}
	if err := fx.createService(ctx, secondAgent, "SERVICE_TYPE_AI_AGENT"); err != nil {
		return err
	}
	req := &model.DiscoverAgentServicesRequest{Namespace: fx.namespace}
	if _, err := waitForCatalog(ctx, discovery, req, timeout, "", firstAgent, secondAgent); err != nil {
		return fmt.Errorf("retained Agent catalog: %w", err)
	}
	log.Printf("RETAINED namespace=%s services=%s,%s,%s pid=%d",
		fx.namespace, ordinaryService, firstAgent, secondAgent, os.Getpid())
	<-ctx.Done()
	log.Printf("stopping retained process for namespace=%s; remote fixtures stay until cleanup.sh deletes them", fx.namespace)
	return nil
}

func verifyCatalog(ctx context.Context, fx *fixtures, discovery polaris.AgentDiscoveryAPI, trace string, timeout time.Duration) error {
	const first = firstAgent
	const second = secondAgent
	if err := fx.createService(ctx, ordinaryService, "SERVICE_TYPE_MICROSERVICE"); err != nil {
		return err
	}
	if err := fx.createService(ctx, first, "SERVICE_TYPE_AI_AGENT"); err != nil {
		return err
	}
	req := &model.DiscoverAgentServicesRequest{Namespace: fx.namespace}
	initial, err := waitForCatalog(ctx, discovery, req, timeout, "", first)
	if err != nil {
		return fmt.Errorf("initial Agent catalog: %w", err)
	}
	before, err := waitForUnchanged(ctx, trace, fx.namespace, initial, timeout)
	if err != nil {
		return err
	}
	log.Printf("background Discover sent revision=%q and received DataNoChange", initial)
	for i := 0; i < 20; i++ {
		snapshot, err := discovery.DiscoverAgentServices(ctx, req)
		if err != nil {
			return fmt.Errorf("repeated catalog read %d: %w", i+1, err)
		}
		names, err := catalogNames(snapshot, fx.namespace)
		if err != nil || len(names) != 1 || names[0] != first || snapshot.CatalogRevision != initial {
			return fmt.Errorf("repeated catalog read returned an unexpected snapshot (names=%v, error=%v)", names, err)
		}
	}
	after, err := readCatalogTraffic(trace, fx.namespace)
	if err != nil {
		return err
	}
	if after.requests != before.requests {
		return fmt.Errorf("expected 0 additional Discover requests during cache reads, observed %d", after.requests-before.requests)
	}
	log.Print("completed 20 cached reads with 0 additional Discover requests")

	if err := fx.createService(ctx, second, "SERVICE_TYPE_AI_AGENT"); err != nil {
		return err
	}
	added, err := waitForCatalog(ctx, discovery, req, timeout, initial, first, second)
	if err != nil {
		return fmt.Errorf("Agent added: %w", err)
	}
	if err := fx.deleteService(ctx, first); err != nil {
		return err
	}
	if _, err := waitForCatalog(ctx, discovery, req, timeout, added, second); err != nil {
		return fmt.Errorf("Agent removed: %w", err)
	}
	if err := fx.deleteService(ctx, second); err != nil {
		return err
	}
	if _, err := waitForCatalog(ctx, discovery, req, timeout, ""); err != nil {
		return fmt.Errorf("Agent catalog cleared: %w", err)
	}
	return nil
}

func waitForCatalog(
	parent context.Context, discovery polaris.AgentDiscoveryAPI, req *model.DiscoverAgentServicesRequest,
	timeout time.Duration, previousRevision string, expected ...string,
) (string, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	started := time.Now()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	sort.Strings(expected)
	var lastError error
	for {
		snapshot, err := discovery.DiscoverAgentServices(ctx, req)
		if err == nil {
			var names []string
			names, err = catalogNames(snapshot, req.Namespace)
			if err == nil {
				revision := snapshot.CatalogRevision
				correctRevision := len(expected) == 0 || (revision != "" && revision != previousRevision)
				if strings.Join(names, ",") == strings.Join(expected, ",") && correctRevision {
					log.Printf("catalog names=%v revision=%q elapsed=%s", names, revision, time.Since(started).Round(time.Millisecond))
					return revision, nil
				}
				lastError = fmt.Errorf("last catalog names=%v revision=%q", names, revision)
			}
		}
		if err != nil {
			switch model.GetErrorCodeFromError(err) {
			case model.ErrCodeUnauthorized, model.ErrCodeAgentDiscoveryUnsupported, model.ErrCodeAPIInvalidArgument:
				return "", err
			}
			if ctx.Err() == nil || lastError == nil {
				lastError = err
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("waiting for %v: %w (%v)", expected, ctx.Err(), lastError)
		case <-ticker.C:
		}
	}
}

func catalogNames(snapshot *model.DiscoverAgentServicesResponse, namespace string) ([]string, error) {
	names := make([]string, 0, len(snapshot.Services))
	for _, service := range snapshot.Services {
		if service.Namespace != namespace || service.Type != model.ServiceTypeAIAgent {
			return nil, fmt.Errorf("unexpected catalog entry %s/%s type=%v", service.Namespace, service.Name, service.Type)
		}
		names = append(names, service.Name)
	}
	sort.Strings(names)
	return names, nil
}
