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
	"fmt"

	apimodel "github.com/polarismesh/specification/source/go/api/v1/model"
)

// ErrCode 错误码类型，Polaris SDK对外返回错误码都使用该类型
type ErrCode int32

const (
	BaseIndexErrCode = 1000
	// ErrCodeCount     = ErrCodeMax%BaseIndexErrCode + 1
)

const (
	// ErrCodeSuccess 没有发生错误
	ErrCodeSuccess ErrCode = 0
	// ErrCodeUnknown 未知错误
	ErrCodeUnknown ErrCode = BaseIndexErrCode
	// ErrCodeAPIInvalidArgument API参数非法的错误码
	ErrCodeAPIInvalidArgument ErrCode = BaseIndexErrCode + 1
	// ErrCodeAPIInvalidConfig 配置非法的错误码
	ErrCodeAPIInvalidConfig ErrCode = BaseIndexErrCode + 2
	// ErrCodePluginError 插件错误的错误码
	ErrCodePluginError ErrCode = BaseIndexErrCode + 3
	// ErrCodeAPITimeoutError API超时错误的错误码
	ErrCodeAPITimeoutError ErrCode = BaseIndexErrCode + 4
	// ErrCodeInvalidStateError SDK已经destroy后，继续调API会出现的错误码
	ErrCodeInvalidStateError ErrCode = BaseIndexErrCode + 5
	// ErrCodeServerUserError 连接server时，server返回400错误信息
	ErrCodeServerUserError ErrCode = BaseIndexErrCode + 6
	// ErrCodeNetworkError 连接server时所出现的未知网络异常
	ErrCodeNetworkError ErrCode = BaseIndexErrCode + 7
	// ErrCodeCircuitBreakerError 服务熔断错误
	ErrCodeCircuitBreakerError ErrCode = BaseIndexErrCode + 8
	// ErrCodeInstanceInfoError 实例信息有误，如服务权重信息为空
	ErrCodeInstanceInfoError ErrCode = BaseIndexErrCode + 9
	// ErrCodeAPIInstanceNotFound 服务实例获取失败
	ErrCodeAPIInstanceNotFound ErrCode = BaseIndexErrCode + 10
	// ErrCodeInvalidRule 路由规则非法
	ErrCodeInvalidRule ErrCode = BaseIndexErrCode + 11
	// ErrCodeRouteRuleNotMatch 路由规则匹配失败
	ErrCodeRouteRuleNotMatch ErrCode = BaseIndexErrCode + 12
	// ErrCodeInvalidResponse Server返回的消息不合法
	ErrCodeInvalidResponse ErrCode = BaseIndexErrCode + 13
	// ErrCodeInternalError 内部算法及系统错误
	ErrCodeInternalError ErrCode = BaseIndexErrCode + 14
	// ErrCodeServiceNotFound 服务不存在
	ErrCodeServiceNotFound ErrCode = BaseIndexErrCode + 15
	// ErrCodeServerException server返回500错误
	ErrCodeServerException ErrCode = BaseIndexErrCode + 16
	// ErrCodeLocationNotFound 获取地域信息失败
	ErrCodeLocationNotFound ErrCode = BaseIndexErrCode + 17
	// ErrCodeLocationMismatch 就近路由失败，在对应就近级别上面没有实例
	ErrCodeLocationMismatch ErrCode = BaseIndexErrCode + 18
	// ErrCodeDstMetaMismatch 目标规则元数据过滤失败
	ErrCodeDstMetaMismatch ErrCode = BaseIndexErrCode + 19
	// ErrCodeMeshConfigNotFound 目标类型的网格规则未找到
	ErrCodeMeshConfigNotFound ErrCode = BaseIndexErrCode + 20
	// ErrCodeConsumerInitCalleeError 初始化服务运行中需要的被调服务失败
	ErrCodeConsumerInitCalleeError ErrCode = BaseIndexErrCode + 21
	// ErrCodeServiceTypeConflict 服务已存在但类型不是 AI Agent
	ErrCodeServiceTypeConflict ErrCode = BaseIndexErrCode + 22
	// ErrCodeServiceWriteUnsupported 未配置 Console Service Writer 或服务端不支持必需写入语义
	ErrCodeServiceWriteUnsupported ErrCode = BaseIndexErrCode + 23
	// ErrCodeServiceWriteError Console Service Writer 写入失败
	ErrCodeServiceWriteError ErrCode = BaseIndexErrCode + 24
	// ErrCodeSkillNotConfigured Skill Connector 未配置或未启用
	ErrCodeSkillNotConfigured ErrCode = BaseIndexErrCode + 25
	// ErrCodeSkillNotFound Skill 不存在、未发布或版本不可用
	ErrCodeSkillNotFound ErrCode = BaseIndexErrCode + 26
	// ErrCodeSkillPackageInvalid Skill 包内容不安全或不符合契约
	ErrCodeSkillPackageInvalid ErrCode = BaseIndexErrCode + 27
	// ErrCodeMCPNotConfigured MCP Contract API 未配置或未启用
	ErrCodeMCPNotConfigured ErrCode = BaseIndexErrCode + 28
	// ErrCodeServiceContractNotFound Service Contract 不存在
	ErrCodeServiceContractNotFound ErrCode = BaseIndexErrCode + 29
	// ErrCodeServiceNotEmpty 服务仍有关联资源，不能删除
	ErrCodeServiceNotEmpty ErrCode = BaseIndexErrCode + 30
	// ErrCodeServicePreconditionFailed 服务 revision 或 owner 前置条件不满足
	ErrCodeServicePreconditionFailed ErrCode = BaseIndexErrCode + 31
	// ErrCodeServiceContractDisabled Service Contract API 未启用
	ErrCodeServiceContractDisabled ErrCode = BaseIndexErrCode + 32
	// ErrCodeAgentDiscoveryUnsupported 当前连接器或服务端不支持 Agent 服务目录查询
	ErrCodeAgentDiscoveryUnsupported ErrCode = BaseIndexErrCode + 33
	// ErrCodeCount 接口错误码数量，每添加了一个错误码，将这个数值加1
	ErrCodeCount = 35
)

const (
	BaseServerErrCode = 2000
)

const (
	ErrCodeConnectError          ErrCode = BaseServerErrCode + 1
	ErrCodeServerError           ErrCode = BaseServerErrCode + 2
	ErrorCodeRpcError            ErrCode = BaseServerErrCode + 3
	ErrorCodeRpcTimeout          ErrCode = BaseServerErrCode + 4
	ErrCodeInvalidServerResponse ErrCode = BaseServerErrCode + 5
	ErrCodeInvalidRequest        ErrCode = BaseServerErrCode + 6
	ErrCodeUnauthorized          ErrCode = BaseServerErrCode + 7
	ErrCodeRequestLimit          ErrCode = BaseServerErrCode + 8
	ErrCodeCmdbNotFound          ErrCode = BaseServerErrCode + 9
	ErrCodeUnknownServerError    ErrCode = BaseServerErrCode + 100
)

const (
	BaseSDKInternalErrCode = 3000
)

const (
	ErrCodeDiskError = BaseSDKInternalErrCode + 1
)

// Retryable 是否可重试的错误码
func (e ErrCode) Retryable() bool {
	return e == ErrCodeNetworkError || e == ErrCodeServerException
}

// SDKError SDK错误的总封装类型
type SDKError interface {
	// 获取错误码
	ErrorCode() ErrCode
	// 获取错误信息
	Error() string
	// 获取服务端返回的错误码
	ServerCode() uint32
	// 获取服务端返回的错误信息
	ServerInfo() string
}

// sdkError SDK错误类型实现
type sdkError struct {
	errCode    ErrCode
	errDetail  string
	cause      error
	serverCode uint32
	serverInfo string
}

// ErrorCode 获取错误码
func (s *sdkError) ErrorCode() ErrCode {
	return s.errCode
}

// Error 获取错误信息
func (s *sdkError) Error() string {
	errCodeStr := ErrCodeToString(s.ErrorCode())
	if nil != s.cause {
		return fmt.Sprintf(
			"Polaris-%v(%s): %s, cause: %s", s.ErrorCode(), errCodeStr, s.errDetail, s.cause.Error())
	}
	return fmt.Sprintf("Polaris-%v(%s): %s", s.ErrorCode(), errCodeStr, s.errDetail)
}

// ServerCode 服务端返回码
func (s *sdkError) ServerCode() uint32 {
	return s.serverCode
}

// ServerInfo 服务端返回信息
func (s *sdkError) ServerInfo() string {
	return s.serverInfo
}

// String 输出字符串信息
func (s sdkError) String() string {
	return s.Error()
}

// NewSDKError SDK错误相关的类构建器
func NewSDKError(errCode ErrCode, cause error, msg string, args ...interface{}) SDKError {
	var errDetail = fmt.Sprintf(msg, args...)
	return &sdkError{
		errCode:   errCode,
		errDetail: errDetail,
		cause:     cause}
}

// NewSDKErrorWithServerInfo SDK错误相关的类构建器
func NewSDKErrorWithServerInfo(errCode ErrCode, cause error, serverCode uint32, serverInfo string, msg string, args ...interface{}) SDKError {
	return &sdkError{
		errCode:    errCode,
		errDetail:  fmt.Sprintf(msg, args...),
		cause:      cause,
		serverCode: serverCode,
		serverInfo: serverInfo,
	}
}

const (
	// 返回码取模的底数
	RetCodeDivFactor = 1000
	// 取模后的成功错误码
	SuccessRetCode = 200
	// 取模后的server内部错误
	ServerExceptionRetCode = 500
)

// IsSuccessResultCode 判断是否成功的错误码
func IsSuccessResultCode(retCode uint32) bool {
	return retCode/RetCodeDivFactor == SuccessRetCode || retCode == uint32(apimodel.Code_NotFoundResource)
}

// IsServerException 判断是否为内部server错误
func IsServerException(retCode uint32) bool {
	return retCode/RetCodeDivFactor == ServerExceptionRetCode
}

// NewServerSDKError 构造服务端相关错误
func NewServerSDKError(serverCode uint32, serverInfo string, cause error, msg string, args ...interface{}) SDKError {
	return &sdkError{
		errCode:    serverCodeToErrCode(serverCode),
		errDetail:  fmt.Sprintf(msg, args...),
		cause:      cause,
		serverCode: serverCode,
		serverInfo: serverInfo,
	}
}

// serverCodeToErrCode 通过服务端的错误码转换成SDK错误码
func serverCodeToErrCode(retCode uint32) ErrCode {
	errCode := ErrCodeServerUserError
	if IsServerException(retCode) {
		errCode = ErrCodeServerException
	}
	return errCode
}

var errCodeString = map[ErrCode]string{
	ErrCodeSuccess:                   "Success",
	ErrCodeUnknown:                   "ErrCodeUnknown",
	ErrCodeAPIInvalidArgument:        "ErrCodeAPIInvalidArgument",
	ErrCodeAPIInvalidConfig:          "ErrCodeAPIInvalidConfig",
	ErrCodePluginError:               "ErrCodePluginError",
	ErrCodeAPITimeoutError:           "ErrCodeAPITimeoutError",
	ErrCodeInvalidStateError:         "ErrCodeInvalidStateError",
	ErrCodeServerUserError:           "ErrCodeServerUserError",
	ErrCodeNetworkError:              "ErrCodeNetworkError",
	ErrCodeCircuitBreakerError:       "ErrCodeCircuitBreakerError",
	ErrCodeInstanceInfoError:         "ErrCodeInstanceInfoError",
	ErrCodeAPIInstanceNotFound:       "ErrCodeAPIInstanceNotFound",
	ErrCodeInvalidRule:               "ErrCodeInvalidRule",
	ErrCodeRouteRuleNotMatch:         "ErrCodeRouteRuleNotMatch",
	ErrCodeInvalidResponse:           "ErrCodeInvalidResponse",
	ErrCodeServiceNotFound:           "ErrCodeServiceNotFound",
	ErrCodeInternalError:             "ErrCodeInternalError",
	ErrCodeServerException:           "ErrCodeServerException",
	ErrCodeLocationNotFound:          "ErrCodeLocationNotFound",
	ErrCodeLocationMismatch:          "ErrCodeLocationMismatch",
	ErrCodeDstMetaMismatch:           "ErrCodeDstMetaMismatch",
	ErrCodeMeshConfigNotFound:        "ErrCodeMeshConfigNotFound",
	ErrCodeConsumerInitCalleeError:   "ErrCodeConsumerInitCalleeError",
	ErrCodeServiceTypeConflict:       "ErrCodeServiceTypeConflict",
	ErrCodeServiceWriteUnsupported:   "ErrCodeServiceWriteUnsupported",
	ErrCodeServiceWriteError:         "ErrCodeServiceWriteError",
	ErrCodeSkillNotConfigured:        "ErrCodeSkillNotConfigured",
	ErrCodeSkillNotFound:             "ErrCodeSkillNotFound",
	ErrCodeSkillPackageInvalid:       "ErrCodeSkillPackageInvalid",
	ErrCodeMCPNotConfigured:          "ErrCodeMCPNotConfigured",
	ErrCodeServiceContractNotFound:   "ErrCodeServiceContractNotFound",
	ErrCodeServiceNotEmpty:           "ErrCodeServiceNotEmpty",
	ErrCodeServicePreconditionFailed: "ErrCodeServicePreconditionFailed",
	ErrCodeServiceContractDisabled:   "ErrCodeServiceContractDisabled",
	ErrCodeAgentDiscoveryUnsupported: "ErrCodeAgentDiscoveryUnsupported",
}

var errCodeArray = []ErrCode{ErrCodeSuccess, ErrCodeUnknown, ErrCodeAPIInvalidArgument,
	ErrCodeAPIInvalidConfig, ErrCodePluginError, ErrCodeAPITimeoutError, ErrCodeInvalidStateError,
	ErrCodeServerUserError, ErrCodeNetworkError, ErrCodeCircuitBreakerError, ErrCodeInstanceInfoError,
	ErrCodeAPIInstanceNotFound, ErrCodeInvalidRule, ErrCodeRouteRuleNotMatch, ErrCodeInvalidResponse,
	ErrCodeInternalError, ErrCodeServiceNotFound, ErrCodeServerException, ErrCodeLocationNotFound,
	ErrCodeLocationMismatch, ErrCodeDstMetaMismatch, ErrCodeMeshConfigNotFound, ErrCodeConsumerInitCalleeError,
	ErrCodeServiceTypeConflict, ErrCodeServiceWriteUnsupported, ErrCodeServiceWriteError,
	ErrCodeSkillNotConfigured, ErrCodeSkillNotFound, ErrCodeSkillPackageInvalid,
	ErrCodeMCPNotConfigured, ErrCodeServiceContractNotFound, ErrCodeServiceNotEmpty,
	ErrCodeServicePreconditionFailed, ErrCodeServiceContractDisabled,
	ErrCodeAgentDiscoveryUnsupported,
}

// ErrCodeFromIndex 根据错误码索引返回错误码
func ErrCodeFromIndex(i int) ErrCode {
	return errCodeArray[i]
}

// ErrCodeToString 将错误码转换为字符串
func ErrCodeToString(ec ErrCode) string {
	res, ok := errCodeString[ec]
	if !ok {
		return "ErrCodeUnknown"
	}
	return res
}

// ErrCodeType 错误码类型
type ErrCodeType int

const (
	// 北极星系统错误
	PolarisError ErrCodeType = 0
	// 用户错误
	UserError ErrCodeType = 1
)

// 错误码跟错误类型的映射
var errCodeTypeMap = map[ErrCode]ErrCodeType{
	ErrCodeUnknown:             PolarisError,
	ErrCodePluginError:         PolarisError,
	ErrCodeAPITimeoutError:     PolarisError,
	ErrCodeNetworkError:        PolarisError,
	ErrCodeInvalidResponse:     PolarisError,
	ErrCodeInternalError:       PolarisError,
	ErrCodeServerException:     PolarisError,
	ErrCodeCircuitBreakerError: PolarisError,
	ErrCodeLocationNotFound:    PolarisError,

	ErrCodeAPIInvalidArgument:        UserError,
	ErrCodeAPIInvalidConfig:          UserError,
	ErrCodeInvalidStateError:         UserError,
	ErrCodeServerUserError:           UserError,
	ErrCodeInstanceInfoError:         UserError,
	ErrCodeAPIInstanceNotFound:       UserError,
	ErrCodeInvalidRule:               UserError,
	ErrCodeServiceNotFound:           UserError,
	ErrCodeRouteRuleNotMatch:         UserError,
	ErrCodeLocationMismatch:          UserError,
	ErrCodeDstMetaMismatch:           UserError,
	ErrCodeMeshConfigNotFound:        UserError,
	ErrCodeConsumerInitCalleeError:   UserError,
	ErrCodeServiceTypeConflict:       UserError,
	ErrCodeServiceWriteUnsupported:   UserError,
	ErrCodeServiceWriteError:         PolarisError,
	ErrCodeSkillNotConfigured:        UserError,
	ErrCodeSkillNotFound:             UserError,
	ErrCodeSkillPackageInvalid:       UserError,
	ErrCodeMCPNotConfigured:          UserError,
	ErrCodeServiceContractNotFound:   UserError,
	ErrCodeServiceNotEmpty:           UserError,
	ErrCodeServicePreconditionFailed: UserError,
	ErrCodeServiceContractDisabled:   UserError,
	ErrCodeAgentDiscoveryUnsupported: PolarisError,
}

// GetErrCodeType 获取错误码类型
func GetErrCodeType(e ErrCode) ErrCodeType {
	t, ok := errCodeTypeMap[e]
	if ok {
		return t
	}
	return PolarisError
}
