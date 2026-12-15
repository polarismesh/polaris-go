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

package agentdiscovery

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"sort"
	"strconv"

	"github.com/polarismesh/polaris-go/pkg/model"
)

const (
	connectorCacheScopePrefix = "connector-sha256-"
	tokenCacheScopePrefix     = "token-sha256-"
)

// CacheScope returns a stable cache scope for the effective credential and backend.
// Per-call credentials override the connector credential. The scope hashes the
// credential, protocol and normalized backend addresses so raw tokens never enter
// cache keys or persisted file names.
func CacheScope(ctx context.Context, connectorToken, protocol string, addresses []string) string {
	token, perCall := model.AgentDiscoveryTokenFromContext(ctx)
	prefix := connectorCacheScopePrefix
	if !perCall {
		token = connectorToken
	} else {
		prefix = tokenCacheScopePrefix
	}

	digest := sha256.New()
	writeCacheScopeValue(digest, token)
	writeCacheScopeValue(digest, protocol)

	normalizedAddresses := append([]string(nil), addresses...)
	sort.Strings(normalizedAddresses)
	uniqueAddresses := normalizedAddresses[:0]
	for i, address := range normalizedAddresses {
		if i > 0 && address == normalizedAddresses[i-1] {
			continue
		}
		uniqueAddresses = append(uniqueAddresses, address)
	}
	writeCacheScopeValue(digest, strconv.Itoa(len(uniqueAddresses)))
	for _, address := range uniqueAddresses {
		writeCacheScopeValue(digest, address)
	}
	return prefix + hex.EncodeToString(digest.Sum(nil))
}

func writeCacheScopeValue(digest hash.Hash, value string) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(value)))
	_, _ = digest.Write(length[:])
	_, _ = digest.Write([]byte(value))
}
