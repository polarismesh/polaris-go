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

package utils

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"

	"github.com/polarismesh/polaris-go/pkg/model"
)

type addressInstance struct {
	model.Instance
	host string
	port uint32
}

func (i *addressInstance) GetHost() string { return i.host }
func (i *addressInstance) GetPort() uint32 { return i.port }

// Test_GetAddressByInstance 根据Instance获取IP：port
func Test_GetAddressByInstance(t *testing.T) {
	Convey("空instance，应该返回错误", t, func() {
		address := GetAddressByInstance(nil)
		So(address, ShouldBeEmpty)
	})

	Convey("空host，应该返回错误", t, func() {
		address := GetAddressByInstance(&addressInstance{port: 8080})
		So(address, ShouldBeEmpty)
	})

	Convey("空port，应该返回错误", t, func() {
		address := GetAddressByInstance(&addressInstance{host: "127.0.0.1"})
		So(address, ShouldBeEmpty)
	})

	Convey("正确的ip和port，返回正确address", t, func() {
		address := GetAddressByInstance(&addressInstance{host: "127.0.0.1", port: 8080})
		So(address, ShouldNotBeEmpty)
		So(address, ShouldEqual, "127.0.0.1:8080")
	})
}
