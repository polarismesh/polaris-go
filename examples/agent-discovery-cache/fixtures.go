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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"

	"github.com/hashicorp/go-multierror"
	apimodel "github.com/polarismesh/specification/source/go/api/v1/model"
)

const owner = "polaris-go-agent-discovery-cache"

type consoleClient struct {
	address string
	token   string
	client  *http.Client
}

type consoleResponse struct {
	Code      apimodel.Code
	Responses []struct {
		Code apimodel.Code
	}
	Services []struct {
		Namespace string
		Name      string
		Metadata  map[string]string
	}
}

func (c consoleClient) request(ctx context.Context, path string, query url.Values, data interface{}) (*consoleResponse, error) {
	method := http.MethodGet
	var body []byte
	if data != nil {
		var err error
		body, err = json.Marshal(data)
		if err != nil {
			return nil, err
		}
		method = http.MethodPost
	}
	address := c.address + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("X-Polaris-Token", c.token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Console %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	var result consoleResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return nil, fmt.Errorf("Console %s %s: HTTP %d, invalid response: %w", method, path, resp.StatusCode, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || result.Code != apimodel.Code_ExecuteSuccess {
		return nil, fmt.Errorf("Console %s %s: HTTP %d, code=%d", method, path, resp.StatusCode, result.Code)
	}
	for _, item := range result.Responses {
		if item.Code != apimodel.Code_ExecuteSuccess {
			return nil, fmt.Errorf("Console %s %s: item code=%d", method, path, item.Code)
		}
	}
	return &result, nil
}

type fixtures struct {
	console   consoleClient
	namespace string
	services  []string
}

func (f *fixtures) createNamespace(ctx context.Context) error {
	_, err := f.console.request(ctx, "/naming/v1/namespaces", nil,
		[]map[string]string{{"name": f.namespace, "comment": owner}})
	return err
}

func (f *fixtures) createService(ctx context.Context, name, serviceType string) error {
	// Record before the request so cleanup can check ownership if the response is lost.
	f.services = append(f.services, name)
	_, err := f.console.request(ctx, "/naming/v1/services", nil, []map[string]interface{}{{
		"namespace": f.namespace, "name": name, "service_type": serviceType,
		"metadata": map[string]string{"e2e.owner": owner, "e2e.run.id": f.namespace},
	}})
	return err
}

func (f *fixtures) deleteService(ctx context.Context, name string) error {
	result, err := f.console.request(ctx, "/naming/v1/services", url.Values{
		"namespace": {f.namespace}, "name": {name},
	}, nil)
	if err != nil {
		return err
	}
	for _, service := range result.Services {
		if service.Namespace != f.namespace || service.Name != name {
			continue
		}
		if service.Metadata["e2e.owner"] != owner || service.Metadata["e2e.run.id"] != f.namespace {
			return fmt.Errorf("refusing to delete unowned service %s/%s", f.namespace, name)
		}
		_, err := f.console.request(ctx, "/naming/v1/services/delete", nil,
			[]map[string]string{{"namespace": f.namespace, "name": name}})
		return err
	}
	return nil
}

func (f *fixtures) cleanup(ctx context.Context) error {
	var errs *multierror.Error
	for _, service := range f.services {
		if err := f.deleteService(ctx, service); err != nil {
			errs = multierror.Append(errs, fmt.Errorf("cleanup service %s/%s: %w", f.namespace, service, err))
		}
	}
	if err := errs.ErrorOrNil(); err != nil {
		return err
	}
	if _, err := f.console.request(ctx, "/naming/v1/namespaces/delete", nil,
		[]map[string]string{{"name": f.namespace}}); err != nil {
		return fmt.Errorf("cleanup namespace %s: %w", f.namespace, err)
	}
	log.Printf("cleaned test namespace %s", f.namespace)
	return nil
}
