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

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	apimodel "github.com/polarismesh/specification/source/go/api/v1/model"
)

type catalogTraffic struct {
	requests          int
	lastRevision      string
	unchangedRevision string
}

// readCatalogTraffic counts the SDK's wire requests in its Discover trace.
func readCatalogTraffic(path, namespace string) (catalogTraffic, error) {
	file, err := os.Open(path)
	if err != nil {
		return catalogTraffic{}, err
	}
	defer file.Close()
	var traffic catalogTraffic
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		line := scanner.Text()
		payload := line
		request := false
		if !strings.HasPrefix(line, "{") {
			_, payload, request = strings.Cut(line, "discover request to send is ")
			if !request {
				continue
			}
		}
		var frame struct {
			Code    apimodel.Code
			Type    string
			Service struct {
				Namespace   string
				Revision    string
				ServiceType string `json:"service_type"`
			}
		}
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			return catalogTraffic{}, fmt.Errorf("decode Discover trace: %w", err)
		}
		if frame.Type != "SERVICES" || frame.Service.Namespace != namespace {
			continue
		}
		if request && frame.Service.ServiceType == "SERVICE_TYPE_AI_AGENT" {
			traffic.requests++
			traffic.lastRevision = frame.Service.Revision
		}
		if !request && frame.Code == apimodel.Code_DataNoChange {
			traffic.unchangedRevision = frame.Service.Revision
		}
	}
	return traffic, scanner.Err()
}

func waitForUnchanged(ctx context.Context, path, namespace, revision string, timeout time.Duration) (catalogTraffic, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		traffic, err := readCatalogTraffic(path, namespace)
		if err != nil {
			return catalogTraffic{}, err
		}
		if traffic.unchangedRevision == revision && traffic.lastRevision == revision {
			return traffic, nil
		}
		select {
		case <-ctx.Done():
			return catalogTraffic{}, fmt.Errorf("waiting for Discover revision %q and DataNoChange: %w", revision, ctx.Err())
		case <-ticker.C:
		}
	}
}
