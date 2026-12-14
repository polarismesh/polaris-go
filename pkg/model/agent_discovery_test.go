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

package model

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiscoverAgentServicesRequestValidate(t *testing.T) {
	var nilRequest *DiscoverAgentServicesRequest
	require.Error(t, nilRequest.Validate())
	assert.Equal(t, ErrCodeAPIInvalidArgument, GetErrorCodeFromError(nilRequest.Validate()))

	for _, namespace := range []string{"", " ", "\t"} {
		request := &DiscoverAgentServicesRequest{Namespace: namespace}
		err := request.Validate()
		require.Error(t, err)
		assert.Equal(t, ErrCodeAPIInvalidArgument, GetErrorCodeFromError(err))
	}

	require.NoError(t, (&DiscoverAgentServicesRequest{Namespace: "Production"}).Validate())
}

func TestAgentDiscoveryUnsupportedErrorCodeRegistration(t *testing.T) {
	assert.Equal(t, ErrCodeAgentDiscoveryUnsupported, ErrCodeFromIndex(ErrCodeCount-1))
	assert.Equal(t, "ErrCodeAgentDiscoveryUnsupported", ErrCodeToString(ErrCodeAgentDiscoveryUnsupported))
	assert.Equal(t, PolarisError, GetErrCodeType(ErrCodeAgentDiscoveryUnsupported))
}

func TestAgentServicesEventTypeRoundTrip(t *testing.T) {
	assert.Equal(t, "agent_services", EventAgentServices.String())
	assert.Equal(t, EventAgentServices, ToEventType("agent_services"))
	assert.Equal(t, EventUnknown, ToEventType("unknown-agent-services"))
}
