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
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/polarismesh/polaris-go/pkg/plugin"
)

type discoveredPushGateway struct {
	address string
}

// pushGatewayDiscovery coalesces lookups for the v1 and v2 workers. A failed
// request invalidates only the discovery result it actually used.
type pushGatewayDiscovery struct {
	initCtx *plugin.InitContext
	cfg     *Config

	mu      sync.Mutex
	target  *discoveredPushGateway
	pending chan struct{}
	err     error
	retryAt time.Time
}

func (d *pushGatewayDiscovery) get(ctx context.Context) (*discoveredPushGateway, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	if d.target != nil || (d.pending == nil && time.Now().Before(d.retryAt)) {
		target, err := d.target, d.err
		d.mu.Unlock()
		return target, err
	}
	if d.pending == nil {
		d.pending = make(chan struct{})
		// The engine takes a timeout rather than a context. Keep a single
		// outstanding lookup even when callers stop waiting for it.
		go d.lookup(ctx)
	}
	pending := d.pending
	d.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-pending:
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.target, d.err
	}
}

func (d *pushGatewayDiscovery) invalidate(target *discoveredPushGateway) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if target != nil && d.target == target {
		d.target = nil
		d.err = fmt.Errorf("retrying Pushgateway discovery after a failed push")
		d.retryAt = time.Now().Add(v2PushInitialBackoff)
	}
}

func (d *pushGatewayDiscovery) lookup(ctx context.Context) {
	address, err := resolvePushAddress(ctx, d.initCtx, d.cfg)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.err = err
	if err == nil {
		d.target = &discoveredPushGateway{address: address}
	} else {
		d.retryAt = time.Now().Add(v2PushInitialBackoff)
	}
	close(d.pending)
	d.pending = nil
}

func resolvePushAddress(ctx context.Context, initCtx *plugin.InitContext, cfg *Config) (string, error) {
	if initCtx == nil || initCtx.ValueCtx == nil {
		return "", fmt.Errorf("pushgateway service discovery unavailable: engine not ready")
	}
	engine := initCtx.ValueCtx.GetEngine()
	if engine == nil {
		return "", fmt.Errorf("pushgateway service discovery unavailable: engine not ready")
	}
	timeout := 2 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining < timeout {
			timeout = remaining
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	req := &model.GetOneInstanceRequest{
		FlowID:    uint64(time.Now().UnixNano()),
		Service:   cfg.PushGatewayService,
		Namespace: cfg.PushGatewayNamespace,
	}
	req.SetTimeout(timeout)
	req.SetRetryCount(0)
	resp, err := engine.SyncGetOneInstance(req)
	if err != nil {
		return "", fmt.Errorf("get pushgateway instance from %s/%s: %w", req.Namespace, req.Service, err)
	}
	if resp == nil || len(resp.GetInstances()) == 0 || resp.GetInstances()[0] == nil {
		return "", fmt.Errorf("pushgateway service %s/%s has no instances", req.Namespace, req.Service)
	}
	instance := resp.GetInstances()[0]
	return net.JoinHostPort(instance.GetHost(), strconv.FormatUint(uint64(instance.GetPort()), 10)), nil
}
