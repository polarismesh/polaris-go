# examples/agent-discovery-cache — 用例清单

本文档罗列 `verify.sh`、`run-cloud.sh` 执行的全部用例及其判定准则。验证逻辑在 `main.go` 的 `verifyCatalog`，测试数据在 `fixtures.go`，网络日志统计在 `traffic.go`。文中用例编号用于交叉引用，每个用例都给出对应的 `verify.log` 输出。

## 测试拓扑

```
                        ┌── ordinary-service   SERVICE_TYPE_MICROSERVICE（类型过滤对照组）
   命名空间              │
   agent-cache-<run-id> ─┼── agent-a            SERVICE_TYPE_AI_AGENT（先建、用例 5 删除）
                        └── agent-b            SERVICE_TYPE_AI_AGENT（用例 4 创建、用例 6 删除）
         ▲
         │ Console HTTP :8090   创建/查询/删除命名空间和服务
         │
   Polaris ───────────────────────────────────────────────────────────────
         │
         │ Discover gRPC :8091   单条常驻流，每 2 秒一次
         │   SERVICES + SERVICE_TYPE_AI_AGENT + 最近有效 revision
         ▼
   polaris-agent-discovery-cache（单个 SDKContext，不监听端口）
     ├── 后台目录更新任务 EventAgentServices ── 写本地 Agent 目录缓存
     └── 业务调用 DiscoverAgentServices ─────── 读本地缓存（首次等待加载）
```

所有服务都是目录条目（`/naming/v1/services`），不注册实例、不启动 provider、不连接 LLM。

### 角色与地址

| 角色 | 默认地址 | 说明 |
| --- | --- | --- |
| Polaris Console HTTP | `<POLARIS_SERVER>:8090` | 测试数据管理接口，脚本和程序共用同一地址 |
| Polaris Discover gRPC | `<POLARIS_SERVER>:8091` | SDK 的常驻 Discover 流 |
| 验证程序 | 无监听端口 | `global.admin.port=0`，统计上报关闭 |

发现与管理接口使用不同地址或端口时，通过 `-discover-address`、`-console-address` 覆盖；用 `run-cloud.sh` 运行时其余参数原样透传给程序。设置了 `POLARIS_SERVER`（或 `run-cloud.sh --server`、`cleanup.sh --polaris-server`）时它是唯一权威目标，shell 里继承的 `POLARIS_SERVER_ADDRESS`、`POLARIS_CONSOLE_ADDRESS`（`cleanup.sh` 还有 `POLARIS_HTTP_PORT`）会被忽略并打印提示。

### 运行目录与日志映射（`.logs/<run-id>/`）

每次运行创建独立目录：

```
.logs/<run-id>/
├── verify.log                          ← 程序输出（每步 catalog 行与 PASS/FAIL）
├── run-info.txt                        ← run ID、命名空间、地址、鉴权模式、宿主架构、包信息
├── process.pid                         ← --keep 模式记录的保留进程 PID（仅 keep 模式）
├── polaris/backup/                     ← LocalCache 持久化目录（consumer.localCache.persistEnable=true）
│   ├── client_info*.json               ← SDK 客户端信息
│   ├── config/                         ← 配置缓存目录（本示例为空）
│   └── svc#<namespace>#connector-sha256-…#agent_services.json ← Agent 目录快照
└── sdk/
    ├── network/polaris-network.log     ← Discover 请求/响应帧（用例 2、3 的统计依据）
    ├── base/polaris.log                ← SDK 通用日志（缓存对象创建、连接状态）
    ├── auth/polaris-auth.log
    ├── ratelimit/polaris-ratelimit.log
    └── lossless/polaris-lossless.log
```

> 每次应用完整的 Agent 目录（`ExecuteSuccess`）都会把快照写入 `polaris/backup/svc#<namespace>#connector-sha256-…#agent_services.json`，`DataNoChange` 不重写。重启后同 scope 的备份先恢复为未确认快照，首次查询仍等待服务端确认或更新，服务端不可达或超时时回退到磁盘快照，鉴权失败则清空并返回 `ErrCodeUnauthorized`。Agent 目录与其他 LocalCache 条目使用同一有效期 `consumer.localCache.serviceExpireTime`（默认 24h）：超过该时间未被读取即从内存淘汰、注销后台刷新任务并删除对应备份文件，每次读取会刷新访问时间。示例最后删除全部 Agent，因此收尾时写入的是空目录快照。

| 用例 | 主要日志证据 | 说明 |
| --- | --- | --- |
| 1 | `verify.log` 的 `catalog names=[agent-a]`；`sdk/network` 首个 Agent 请求 | 首次请求无 revision，`service_type=SERVICE_TYPE_AI_AGENT` |
| 2 | `verify.log` 的 `received DataNoChange`；`sdk/network` 带 revision 的请求帧与 `code=200001` 响应帧 | `traffic.go` 逐帧解析 JSON |
| 3 | `verify.log` 的 `completed 20 cached reads with 0 additional Discover requests` | 统计对象是 wire 上的 Agent 请求数 |
| 4-6 | `verify.log` 的三行 `catalog names=...` | 每行带 revision 和 `elapsed` |
| 7 | `verify.log` 的 `cleaned test namespace agent-cache-<id>` 和 `PASS` 行 | 失败时为 `FAIL ...`，退出码 1 |

> 排查顺序：先看 `verify.log` 停在哪一步，再看 `sdk/network/polaris-network.log` 中该命名空间的请求 revision 和响应 code。网络日志在程序启动时被切到 Debug 级别，否则不会记录请求/响应帧。

## 测试数据（fixtures）

| 资源 | 类型 | 归属标记 | 创建时机 | 删除时机 | 用途 |
| --- | --- | --- | --- | --- | --- |
| 命名空间 `agent-cache-<run-id>` | namespace | `comment=polaris-go-agent-discovery-cache` | 公共流程 B | 用例 7 | 隔离本次运行 |
| `ordinary-service` | `SERVICE_TYPE_MICROSERVICE` | metadata `e2e.owner=polaris-go-agent-discovery-cache`、`e2e.run.id=<命名空间>` | 公共流程 B | 用例 7 | 验证 Agent 目录只返回 `AI_AGENT` |
| `agent-a` | `SERVICE_TYPE_AI_AGENT` | 同上 | 公共流程 B | 用例 5 主动删除 | 首个快照成员 |
| `agent-b` | `SERVICE_TYPE_AI_AGENT` | 同上 | 用例 4 创建 | 用例 6 主动删除 | 验证新增 |

命名空间默认 `agent-cache-<run-id>`，直接用二进制可用 `-namespace` 指定，但必须匹配 `^agent-cache-[0-9A-Za-z._-]{1,96}$`。命名空间创建返回“已存在资源”时本次运行直接失败，不复用旧命名空间。

## 公共流程

每次运行 `verify.sh` 或 `run-cloud.sh`：

1. 步骤 A 参数与日志准备：解析地址、创建 `.logs/<run-id>/`、写 `run-info.txt`、校验包目标架构、打开 SDK 网络日志 Debug。
2. 步骤 B 测试数据准备：通过 Console 创建命名空间、`ordinary-service`、`agent-a`。
3. 步骤 C SDK 初始化：`global.serverConnector.token` 取 `POLARIS_TOKEN`（鉴权关闭时为空），`global.api.timeout` 取 `-timeout`（默认 25s），关闭 Admin HTTP 端口和统计上报，开启 LocalCache 持久化（`consumer.localCache.persistEnable=true`，持久化目录 `./polaris/backup`，相对运行目录）。
4. 步骤 D 依次执行用例 1-6，全程使用同一个 SDKContext 和同一个命名空间。
5. 步骤 E 执行用例 7：`defer` 中清理本轮服务和命名空间；收到 SIGINT/SIGTERM 同样会执行。
6. 步骤 F 结果汇总：用例 1-6 全部通过且用例 7 清理成功才输出 `PASS` 并返回 0；否则输出 `FAIL` 并返回 1。

## 用例 1：首次加载等待首个快照与类型过滤

### 验证目的

- 首次 `DiscoverAgentServices` 阻塞等待首个有效快照，而不是返回空目录。
- 目录只包含 `SERVICE_TYPE_AI_AGENT` 服务，普通微服务不进入。
- 首次请求不带 revision，也不携带业务 service 名。

### 验证步骤

- 1.1 在已有 `ordinary-service`、`agent-a` 的命名空间上调用 `DiscoverAgentServices`，每 150ms 重试，直到读到预期快照或 `-timeout` 到期。
- 1.2 每次返回都检查每个条目：`namespace` 必须等于本次命名空间，`type` 必须是 `AI_AGENT`，否则记录 `unexpected catalog entry <ns>/<name> type=<type>`。
- 1.3 直到名称集合为 `[agent-a]` 且 revision 非空，打印 `catalog names=[agent-a] revision="<rev>" elapsed=<耗时>`，进入用例 2。

### 通过条件

- 超时前读到 `[agent-a]`，且 revision 非空。
- `ordinary-service` 不出现在结果中。

### 验证原理

- `DiscoverAgentServices` 调 `SyncDiscoverAgentServices`（`pkg/flow/agent_discovery_flow.go:28`）：先读缓存 `GetAgentServices`（55-57 行）；没有快照时 `LoadAgentServices` 注册 `EventAgentServices` 任务并等待 notifier（59-77 行）；等待上限由 `global.api.timeout` 决定（84-91 行）。
- 任务注册在 `plugin/localregistry/inmemory/inmemory.go:887`，经 `enhanceServiceEventHandler` 设置 `RefreshInterval=2s`（973 行）；`RegisterServiceHandler` 对 Agent 类型不追加随机抖动（`plugin/serverconnector/common/discover.go:1042-1045`）。
- 请求构造在 `discover.go:1001-1022`：类型映射为 `SERVICES`，`Service.ServiceType=SERVICE_TYPE_AI_AGENT`，清空 `Service.Name` 和 `Business`，revision 为空时不发该字段。
- 响应校验在 `pkg/model/pb/agent_discovery.go:37` `ParseAgentServices`：响应类型必须为 `SERVICES`；每个条目必须是 `SERVICE_TYPE_AI_AGENT`，否则返回 `ErrCodeAgentDiscoveryUnsupported`；按 namespace+name 去重，metadata 冲突报错；目录按 revision 计算 hash。
- 缓存 key 的 `Service` 字段不是服务名，而是 `agentdiscovery.CacheScope`（`internal/agentdiscovery/cache.go`）按连接配置生成的 `connector-sha256-...` 摘要（`inmemory.go:153`、`881`），因此请求里不会出现本地 scope，也不会把 token 暴露在 key 里。

### 对应输出

```text
2026/12/22 16:07:25 catalog names=[agent-a] revision="4a46197c51c5444485ead9ec98dbff3d" elapsed=2.551s
```

## 用例 2：后台刷新携带 revision 并收到 DataNoChange

### 验证目的

- 常驻流按 2 秒节拍继续发 `SERVICES` 请求，并携带上一次快照的 revision。
- 服务端返回 `DataNoChange` 时视为刷新成功，不清空本地快照。

### 验证步骤

- 2.1 用例 1 成功后，每 100ms 读取 `sdk/network/polaris-network.log`，直到超时。
- 2.2 请求帧条件：`type=SERVICES`、`service.namespace=<本次命名空间>`、`service.service_type=SERVICE_TYPE_AI_AGENT`，且 `service.revision=<用例 1 的 revision>`。
- 2.3 响应帧条件：`code=200001`（`DataNoChange`）且回显的 `service.revision=<用例 1 的 revision>`。
- 2.4 两个条件同时满足后打印 `background Discover sent revision="<rev>" and received DataNoChange`，并记录此刻的 Agent 请求计数，作为用例 3 的基线 `before.requests`。

### 通过条件

- `traffic.lastRevision == initial && traffic.unchangedRevision == initial`（`traffic.go` 的 `waitForUnchanged`）。
- 超时未出现则失败：`waiting for Discover revision "<rev>" and DataNoChange: context deadline exceeded`。

### 验证原理

- 首次响应后任务重新回到任务集合，`doSend` 每 500ms 扫描一次（`syncInterval=500ms`，`discover.go:58`、`218-263`），任务到达 `updateInterval=2s` 后再次发送。
- 请求 revision 来自 `CacheObject.GetRevision()`（`plugin/localregistry/inmemory/model.go:348`），由 `toDiscoverRequest` 填入；服务端目录未变时返回 `DataNoChange`。
- `DataNoChange` 的处理在 `updateAgentServices`（`model.go:319-346`）：仅当已有快照且 `ValidateMessage` 通过时直接保留原快照；没有快照时把 `DataNoChange` 视为无效响应并返回 `ErrCodeInvalidResponse`。
- 响应按 response header 的 namespace/type 关联到在途任务，header 不可用时才按发送顺序兜底（`discover.go:456-484`、`596`）；同命名空间的普通 `SERVICES` 与 Agent `SERVICES` 请求不会同时在途（`discover.go:675-684`）。示例只发 Agent 请求，对应的并发场景由自动化用例覆盖。

### 对应输出

```text
2026/12/22 16:07:27 background Discover sent revision="4a46197c51c5444485ead9ec98dbff3d" and received DataNoChange
```

## 用例 3：20 次缓存读取不产生 Discover 请求

### 验证目的

- 目录初始化后，业务 `DiscoverAgentServices` 读取本地快照，不再触发 Discover RPC。

### 验证步骤

- 3.1 连续调用 20 次 `DiscoverAgentServices`。
- 3.2 每次断言名称仍为 `[agent-a]`、revision 仍等于 `initial`。
- 3.3 重新解析网络日志，比较 `after.requests` 与用例 2 记录的 `before.requests`。
- 3.4 相等则打印 `completed 20 cached reads with 0 additional Discover requests`。

### 通过条件

- 20 次读取全部成功，内容和 revision 不变。
- `after.requests - before.requests == 0`；否则失败：`expected 0 additional Discover requests during cache reads, observed <N>`。

### 验证原理

- `SyncDiscoverAgentServices` 先读缓存（`pkg/flow/agent_discovery_flow.go:55-57`），命中即返回，不注册任务、不发请求。
- 快照隔离：`GetAgentServices`（`inmemory.go:895-913`）把缓存值转成响应，`AgentServicesProto.GetServices()` 复制条目和 metadata（`pkg/model/pb/agent_discovery.go:209`），调用方修改返回值不会污染缓存。
- 两次统计之间只隔毫秒级窗口，后台任务每 2 秒一次；窗口内出现新增请求说明读取路径没有走缓存，或后台调度异常。
- `traffic.go` 只统计 `service_type=SERVICE_TYPE_AI_AGENT` 且 namespace 匹配的 `SERVICES` 请求，普通服务发现请求不计入。

### 对应输出

```text
2026/12/22 16:07:27 completed 20 cached reads with 0 additional Discover requests
```

## 用例 4：新增 Agent 后目录更新

### 验证目的

- 运行期在服务端新增 `agent-b` 后，下一次后台刷新更新本地目录，读取能看到两个 Agent。

### 验证步骤

- 4.1 通过 Console 创建 `agent-b`（`SERVICE_TYPE_AI_AGENT`）。
- 4.2 每 150ms 读取目录，直到名称集合为 `[agent-a agent-b]`，且 revision 非空、不同于用例 1 的 `initial`。

### 通过条件

- 超时前读到 `[agent-a agent-b]` 且 revision 变化；否则失败：`Agent added: ...`。

### 验证原理

- 服务端目录变更后，下一次 2 秒刷新返回新的 `ExecuteSuccess` 目录与新 revision；`ParseAgentServices` 生成新快照，`updateAgentServices` 用新的 `agentServicesState` 整体替换（`model.go:344`），后续读取直接看到新快照。
- 刷新期间 150ms 一次的读取都只读本地缓存，不产生额外 RPC；变化可见时间 = 剩余刷新间隔（≤2s）+ 500ms 调度粒度 + 网络与服务端耗时。

### 对应输出

```text
2026/12/22 16:07:30 catalog names=[agent-a agent-b] revision="3b6d983b07df777cb83e1b3b7be4297fb25fb185" elapsed=2.55s
```

## 用例 5：删除一个 Agent 后目录更新

### 验证目的

- 删除 `agent-a` 后目录只剩 `agent-b`，revision 再次变化。

### 验证步骤

- 5.1 通过 Console 删除 `agent-a`。
- 5.2 每 150ms 读取目录，直到名称集合为 `[agent-b]`，且 revision 非空、不同于用例 4 的 revision。

### 通过条件

- 超时前读到 `[agent-b]` 且 revision 变化；否则失败：`Agent removed: ...`。

### 验证原理

- 与用例 4 相同：刷新返回删除后的完整目录，`updateAgentServices` 整体替换快照，不做增量合并。
- 删除请求本身带归属校验：先 GET 服务并核对 `e2e.owner`、`e2e.run.id`，不匹配时拒绝删除（`fixtures.go` 的 `deleteService`）。

### 对应输出

```text
2026/12/22 16:07:32 catalog names=[agent-b] revision="68cf8cfc1bfc45b39969f2c17993b972" elapsed=2.4s
```

## 用例 6：全部删除后 Agent 目录清空

### 验证目的

- 最后一个 Agent 删除后目录被替换为空，不会被“推空保护”或普通微服务挡住。
- 此时 `ordinary-service` 仍在命名空间中。

### 验证步骤

- 6.1 通过 Console 删除 `agent-b`。
- 6.2 每 150ms 读取目录，直到名称集合为 `[]`。

### 通过条件

- 读到 `names=[]`；空目录不要求 revision 非空或变化，由服务端按空内容计算（本次实测 `da39a3ee5e6b4b0d3255bfef95601890afd80709`，即空串 SHA1）。

### 验证原理

- 空目录走 `ExecuteSuccess` 分支而不是 `DataNoChange`：`ParseAgentServices` 生成 0 条目的快照并替换旧快照（`model.go:331-344`）。
- Agent 目录更新不经过实例的 `pushEmptyProtection`，空目录不会被拦截。
- 如果服务端未按类型过滤、把 `ordinary-service` 也返回，用例 1 就会因条目校验或名称集合不符失败，不会等到这一步。

### 对应输出

```text
2026/12/22 16:07:35 catalog names=[] revision="da39a3ee5e6b4b0d3255bfef95601890afd80709" elapsed=2.551s
```

## 用例 7：运行结束清理测试资源

### 验证目的

- 成功、失败以及 SIGINT/SIGTERM 都删除本轮创建的服务和命名空间，不留下资源。

### 验证步骤

- 7.1 创建服务前先把服务名登记到待清理列表，避免响应丢失导致漏删。
- 7.2 逐个 `GET /naming/v1/services?namespace=..&name=..`，核对 `e2e.owner=polaris-go-agent-discovery-cache` 且 `e2e.run.id=<命名空间>` 后才 `POST /naming/v1/services/delete`。
- 7.3 `POST /naming/v1/namespaces/delete` 删除命名空间。
- 7.4 成功打印 `cleaned test namespace agent-cache-<id>`；`run` 的 `defer` 使用独立的 30 秒上下文，不依赖已取消的调用 ctx。

### 通过条件

- 全部服务删除成功且命名空间删除成功。
- 清理失败时：验证本身已失败则记录 `cleanup error for <ns>: ...` 并保留原错误；验证通过但清理失败则整次运行仍判失败。

### 验证原理

- `fixtures.go` 的 `cleanup` 先删服务再删命名空间；服务端拒绝删除仍有服务的命名空间（`Code_NamespaceExistedServices`）。
- `deleteService` 删除前做归属校验，GET 到的条目 metadata 不匹配时返回 `refusing to delete unowned service <ns>/<name>`。

### 对应输出

```text
2026/12/22 16:07:35 cleaned test namespace agent-cache-local-verify-02
2026/12/22 16:07:35 PASS Agent catalog refresh over Polaris Discover
```

## 运维脚本用例

一次正常运行的 `verify.sh` / `run-cloud.sh` 自动覆盖用例 1-7。下面几组用例验证脚本本身和异常路径，需要手工触发或配合 `cleanup.sh`。

### 用例 8：进程被强杀后的遗留清理

| 步骤 | 操作 | 判定 |
| --- | --- | --- |
| 8.1 | `./run-cloud.sh --run-id=<id> --server <host>`，等 `verify.log` 出现 `catalog names=[agent-a agent-b]` 后对验证进程 `kill -9` | runner 退出码 137，stderr 输出 `remove leftover fixtures: <bundle>/cleanup.sh --run-id=<id> --delete-service --force --polaris-server=<host>` |
| 8.2 | `./cleanup.sh --run-id=<id> --delete-service --dry-run --polaris-server <host>` | 列出剩余服务与命名空间，输出 `dry-run: nothing changed`，远端无变化 |
| 8.3 | `./cleanup.sh --run-id=<id> --delete-service --force --polaris-server <host>` | 逐个输出 `deleted service: <ns>/<name>`，最后输出 `deleted namespace: <ns>` |
| 8.4 | 再执行一次 8.3 | 输出 `namespace already absent: <ns>`，退出码 0 |

> 日志打印后程序会立刻删除 `agent-a`，所以实际遗留的通常是 `agent-b` 和 `ordinary-service`。`cleanup.sh` 以远端当前存在的服务为准，不依赖程序记录的列表。

验证原理：`cleanup.sh` 先查命名空间 comment 是否等于 `polaris-go-agent-discovery-cache`，再列出命名空间下全部服务并核对 `e2e.owner`、`e2e.run.id`；逐个删除服务（失败时最多重试 10 次），全部删除后再删除命名空间，最后复查命名空间已不存在。

### 用例 9：cleanup.sh 的归属拒绝保护与交互确认

| 场景 | 操作 | 判定 |
| --- | --- | --- |
| 命名空间备注不符 | 创建 `comment=someone-else` 的 `agent-cache-*` 命名空间后执行 `cleanup.sh` | 退出码 1，`refuse to clean namespace <ns>: comment is 'someone-else', expected 'polaris-go-agent-discovery-cache'`，资源保留 |
| 服务缺少本轮标记 | 命名空间 comment 正确，服务 metadata 的 `e2e.owner` 不是本示例或 `e2e.run.id` 不等于该命名空间 | 退出码 1，`refuse to clean namespace <ns>: services without this run's ownership markers: <name>`，资源保留 |
| 服务已注册实例 | 服务标记正确，但其下有 1 个实例 | 退出码 1，`refuse to delete service <ns>/<svc>: 1 instances are registered`，资源保留 |
| 交互取消 | 不带 `--force`，提示后输入 `n` | `cleanup cancelled; use --force for noninteractive cleanup`，资源保留 |
| 交互确认 | 提示后输入 `y` | 删除服务和命名空间 |

验证原理：删除依赖命名空间 comment 与服务 metadata 两组独立标记；每个待删服务先查 `GET /naming/v1/instances?namespace=..&service=..` 确认没有实例。脚本不接受命令行 token，只从 `POLARIS_CONSOLE_TOKEN`、`POLARIS_TOKEN` 环境变量读取。

### 用例 10：部署包与运行脚本自检

| 场景 | 操作 | 判定 |
| --- | --- | --- |
| 架构不匹配 | 在 arm64 机器上运行 linux/amd64 包的 `run-cloud.sh` | 退出码 2，`binary package target is linux/amd64, current host is darwin/arm64`，不连接服务端 |
| run-id 复用 | 用已存在日志目录的 run-id 再次运行 `run-cloud.sh` | 退出码 2，`log directory already exists: ...; use another --run-id`，旧日志不被覆盖 |
| 日志打包 | `./pack-logs.sh --run-id=<id>` | 生成 `dist/polaris-go-agent-discovery-cache-logs-<id>.tar.gz`，含 `logs/<id>/verify.log`、`run-info.txt`、`sdk/...` 和 `pack-info.txt`，打印 sha256 |
| 打包与校验 | `build-cloud-package.sh --target linux/amd64` / `--target linux/arm64` | 生成带时间戳的 `dist/polaris-go-agent-discovery-cache-<os>-<arch>-bin-<YYYYMMDD-HHMMSS>.tar.gz`，解压目录与包同名（去掉 `.tar.gz`），包内 `PACKAGE-INFO.txt` 记录 target、目录名、git 提交、入口，打包时校验 ELF 架构并输出 sha256 |
| 继承地址变量被忽略 | shell 已 export `POLARIS_SERVER_ADDRESS=<旧地址>`、`POLARIS_CONSOLE_ADDRESS=<旧地址>`，再执行 `POLARIS_SERVER=<新地址> ./run-cloud.sh` | 输出 `POLARIS_SERVER=<新地址> is authoritative; ignoring inherited ...`，`verify.log` 首行为 `discover=<新地址>:8091 console=http://<新地址>:8090`，`run-info.txt` 的 `ignored_address_env` 记录被忽略的变量；`cleanup.sh` 在相同环境下忽略 `POLARIS_CONSOLE_ADDRESS`、`POLARIS_HTTP_PORT` 并打印 `[cleanup] POLARIS_SERVER=<新地址> is authoritative; ignoring inherited ...` |

### 用例 11：Agent 目录缓存落盘与重启恢复

示例的一次正常运行会把 Agent 目录快照写入 `polaris/backup/`，重启恢复与各类失败回退由自动化用例精确控制。

| 步骤 | 操作 | 判定 |
| --- | --- | --- |
| 11.1 | `./run-cloud.sh` 结束后查看 `.logs/<run-id>/polaris/backup/` | 出现 `svc#<namespace>#connector-sha256-…#agent_services.json`，文件名不含 token；JSON 为 `DiscoverResponse`：`code=200000`、`type=SERVICES`、`service.namespace=<namespace>`、`service.name=<scope>`、`service.service_type=SERVICE_TYPE_AI_AGENT`、`service.revision=<最后 revision>`，示例收尾时 `services` 为空数组 |
| 11.2 | 关闭 `consumer.localCache.persistEnable` 后运行 | 不产生 `*agent_services.json`；即使持久化目录已有旧备份也不恢复，目录无快照时按首次加载失败处理 |
| 11.3 | 用同一持久化目录、同一 token/协议/地址启动新进程 | 只恢复当前 scope 的备份为未确认快照；首次 `DiscoverAgentServices` 仍等服务端首个结果：新目录替换并重写备份，`DataNoChange` 确认恢复的快照，仅网络错误或超时回退到恢复的快照；鉴权失败清空快照、删除备份文件并返回 `ErrCodeUnauthorized`（之后重启且服务端不可达时返回网络错误而不是旧目录）；其他协议或数据错误（非 Agent 条目、冲突 metadata）直接返回 `ErrCodeAgentDiscoveryUnsupported` / `ErrCodeInvalidResponse` |
| 11.4 | 持久化目录中存在其他 scope 的备份 | 其他 scope 不恢复；超过 7 天的备份被删除，未超过 7 天的保留 |
| 11.5 | 目录加载后超过 `consumer.localCache.serviceExpireTime` 未再读取 | 内存条目被淘汰，后台刷新任务注销，`svc#<namespace>#<scope>#agent_services.json` 备份被删除；之后再次查询会从空 revision 重新加载并重新写盘。期间有读取则按最近读取时间重新计时。`persistEnable=false` 时同样淘汰内存条目和刷新任务，只是不涉及文件 |

验证原理：`updateAgentServices`（`plugin/localregistry/inmemory/model.go`）解析成功完整目录后调用 `PersistMessage`，文件名由 `ServiceEventKeyToFileName` 生成（`EventAgentServices.String()` 为 `agent_services`），内容由 `pb.BuildAgentServicesResponse` 构造；`PersistMessage` 立即唤醒写入协程，`LocalCache.Destroy` 退出前再 flush 未写任务，因此示例收尾的空目录快照不会丢。`loadCacheFromFiles` → `restoreAgentCatalog`（`plugin/localregistry/inmemory/inmemory.go`）在 `persistEnable` 打开时校验并恢复当前 scope 备份，`IsAgentServicesRemoteUpdated` 区分“仅磁盘恢复”和“服务端已确认”，`SyncDiscoverAgentServices`（`pkg/flow/agent_discovery_flow.go`）据此决定是否等待服务端首个结果以及失败/超时回退。未确认快照只对 `ErrCodeNetworkError` 和 `ErrCodeAPITimeoutError` 保留回退；鉴权失败在同一更新锁内用删除任务替换待写或已写的备份，其他错误直接写入错误状态让调用方收到；已确认快照继续容忍刷新错误。`GetAgentServices` 读取时刷新 `lastVisitTime`，`eliminateExpiredCache` 对 Agent 目录不再特殊跳过（`persistEnable=false` 只跳过其他类型），到期经 `eventToCacheHandlers[EventAgentServices].OnEventDeleted`（`deleteAgentServices`）统一注销任务、删除内存条目并把备份文件加入删除队列；`agentRegistryMu` 串行化注册与淘汰，连接器按任务实例标记注销并从流上移除 `agentTasks` 引用，晚到回包和重试不会重新调度已注销任务。写盘失败只记日志，不影响目录读取。

### 用例 12：保留进程与服务（--keep）

不加 `--keep` 时程序结束即清理；`--keep` 用于验证通过后继续观察进程、远端服务和本地缓存，直到执行明确的清理命令。

| 步骤 | 操作 | 判定 |
| --- | --- | --- |
| 12.1 | `./run-cloud.sh --run-id=keep-01 --keep`（本地用 `verify.sh --run-id=keep-01 --keep`） | 先输出 `VERIFIED`，再重建 `agent-a`、`agent-b` 并等目录回到 `[agent-a agent-b]`，打印 `RETAINED namespace=<ns> ... pid=<pid>` 后脚本返回 0；`.logs/keep-01/process.pid` 记录该 PID，进程在脚本退出后仍存活，`verify.log` 保留完整输出且包含 `RETAINED` 行；macOS 下临时 `env` 文件在启动前就是 `0600`，出现 `RETAINED` 后删除 |
| 12.2 | 检查远端与本地缓存 | 命名空间内有 `ordinary-service`、`agent-a`、`agent-b` 三个服务；`polaris/backup/svc#<namespace>#<scope>#agent_services.json` 是非空快照（包含两个 Agent，revision 为重建后的新值） |
| 12.3 | `./cleanup.sh --run-id=keep-01 --delete-service --dry-run --polaris-server <host>` | 打印 `retained-process: pid=<pid> run=keep-01`、3 个服务和命名空间以及 `dry-run: nothing changed`；进程仍存活，远端不变 |
| 12.4 | `./cleanup.sh --run-id=keep-01 --stop-processes --dry-run` | 只打印 `retained-process: pid=<pid> run=keep-01` 和 `dry-run: nothing changed`；进程仍存活，`process.pid` 保留 |
| 12.5 | `./cleanup.sh --run-id=keep-01 --stop-processes` | 打印 `stopped retained process`，进程退出，`process.pid`（及 macOS launchctl 任务）被清理；命名空间和 3 个服务仍保留 |
| 12.6 | `./cleanup.sh --run-id=keep-01 --delete-service --force --polaris-server <host>` | 若进程仍存活先停进程，再删除 3 个服务和命名空间；再次执行返回 `namespace already absent` |
| 12.7 | `POLARIS_KEEP_TIMEOUT=abc ./run-cloud.sh --run-id=keep-02 --keep` | 在启动保留进程之前就失败并返回 2；没有进程、没有 `process.pid`，也没有创建远端资源 |
| 12.8 | 不带 `--keep` 正常运行 | 行为不变：结束即清理，清理成功后才输出 `PASS`，不留下进程、pid 文件和远端资源 |

验证原理：普通模式的 `PASS` 由 `main` 在 `run` 返回后输出，此时 `defer` 中的清理已成功完成，清理失败会让 `run` 返回错误并输出 `FAIL`；`keepRetained`（`main.go`）在 `VERIFIED` 后重建两个 Agent 并等待目录恢复为非空，打印 `RETAINED ... pid=<os.Getpid()>` 后阻塞在 `ctx.Done()`；保留进程收到 SIGINT/SIGTERM 只记录退出、不执行 `fx.cleanup`，远端资源只能由 `cleanup.sh --delete-service` 删除。`run-cloud.sh --keep` 先校验 `POLARIS_KEEP_TIMEOUT`（默认 120s）再启动进程，在 Linux 用 `nohup` 后台启动二进制，在 macOS 用 `launchctl` 提交任务（环境变量经 `0600` 的临时 `env` 文件传递并校验权限，出现 `RETAINED` 后删除，`pack-logs.sh` 按文件名排除 `env`），从 `RETAINED` 行解析真实 PID 写入 `process.pid` 并返回。`cleanup.sh` 读取 `process.pid` 并用 `ps` 校验命令行包含 `polaris-agent-discovery-cache` 与 `-namespace <本轮命名空间>` 后才发送 SIGTERM（macOS 先 `launchctl remove` 防止重启），超时再 SIGKILL；`--dry-run`（含 `--stop-processes --dry-run`）只查询和打印，不发送信号、不改远端；`--run-id` 从 `run-info.txt` 读取实际命名空间，兼容自定义 `--namespace`。

## 自动化回归用例（mock gRPC）

示例无法在真实服务端稳定注入断网、撤权等故障，这些场景由进程内起真实 gRPC 服务端的自动化用例覆盖：

| 测试 | 覆盖 |
| --- | --- |
| `TestAgentDiscoveryRefreshesOnSharedStream` | 并发首次调用只加载一次；30 次缓存读后服务端只收到 1 次请求；第二次请求与第一次同流（`request-id` 相同）、间隔 1.9~3s、带 revision；请求头只带配置 token，调用 metadata 里的 `x-polaris-token` 被忽略；`DataNoChange` 保留快照；`r1` → `r2` → 空目录；并发的普通 `GetServices` 不被污染；持久化目录写出 `svc#Production#<scope>#agent_services.json`，内容为最新空目录快照（r2）且文件名不含 token |
| `TestAgentDiscoveryPersistsCatalogAndRestoresOnRestart` | 校验落盘文件名与 JSON 内容（code/type/scope/service_type/revision/条目 metadata）；重启后恢复快照、首次请求携带恢复的 revision，服务端新目录替换快照并重写备份 |
| `TestAgentDiscoveryRestoredCatalogConfirmedOnDataNoChange` | 重启后服务端返回 `DataNoChange` 时确认并使用恢复的快照，首次请求带恢复的 revision |
| `TestAgentDiscoveryRestoredCatalogFallsBackWhenRefreshFails`、`TestAgentDiscoveryRestoredCatalogFallsBackOnTimeout` | 重启后首次刷新遇到 `Unavailable` 或超时时回退到磁盘快照，不返回错误、不等待完整 API 超时（失败场景） |
| `TestAgentDiscoveryRestoredCatalogRejectedWhenUnauthorized` | 重启后首次刷新返回鉴权失败时清空快照、删除落盘备份并返回 `ErrCodeUnauthorized`，后续查询同样返回该错误；再次重启且服务端不可达时返回网络错误而不是旧目录 |
| `TestAgentDiscoveryRestoredCatalogRejectedOnProtocolErrors` | 重启后首次刷新返回非 Agent 条目或冲突 metadata 时调用方得到 `ErrCodeAgentDiscoveryUnsupported` / `ErrCodeInvalidResponse`，不会回退到未确认快照 |
| `TestAgentDiscoveryConfirmedCatalogToleratesInvalidRefresh` | 已确认的快照在后续刷新返回非法帧时仍可读取 |
| `TestAgentDiscoveryPersistDisabledSkipsBackupAndRestore` | `persistEnable=false` 时不写备份，也不恢复已有备份，首次刷新失败直接报错 |
| `TestAgentDiscoveryRestoreDropsStaleOtherScopeBackups` | 只恢复当前 scope；其他 scope 的近期备份保留，超过 7 天的备份被删除 |
| `TestAgentDiscoveryCatalogExpiresLikeOtherCaches` | `serviceExpireTime` 到期未读取时目录条目与备份文件被淘汰，再次查询从空 revision 重新加载并重新落盘 |
| `TestAgentDiscoveryCatalogExpiresWithoutPersistence` | `persistEnable=false` 时仍按 `serviceExpireTime` 淘汰内存条目并停止后台刷新，再次查询从空 revision 重新加载 |
| `TestAgentDiscoverySurvivesHeaderlessOrdinaryError` | 共享流上最早的普通 `GetServices` 收到无 header 的业务错误帧时，错误交给该请求，Agent 首次加载继续等待并拿到自己的目录 |
| `TestAgentDiscoveryAuthorizationAndNetworkFailures` | 未配置 token 时请求无鉴权头；`Unavailable` 保留旧快照；`AuthTokenForbidden` 与 `PermissionDenied` 清空快照并返回 `ErrCodeUnauthorized`；恢复后重新加载 |
| `TestAgentDiscoveryCallerCancellationDoesNotCancelLoad` | 调用方 ctx 取消只结束本次等待，SDK 后台加载继续完成 |
| `TestAgentDiscoveryDestroyReleasesWaitingCaller` | SDKContext 销毁唤醒等待首次加载的调用方，返回 `ErrCodeInvalidStateError` |
| `TestAgentCatalogResponseRouting`、`TestHeaderlessReplyConsumesEarliestPendingTask`、`TestDeregisteredAgentTaskIsReleasedAndNotRescheduled` | 普通 `SERVICES` 与 Agent `SERVICES` 同命名空间不并发；响应按命名空间/类型关联；无 header 的错误帧按发送顺序交给最早的在途请求；注销按任务实例释放 `agentTasks` 引用且不误删同 key 的新实例，晚到回包和重试不再调度已注销任务 |
| `TestAgentDiscoveryUsesShortestRequestBudget`、`TestAgentDiscoveryRequiresCacheAndValidRequest` | 等待预算取 `global.api.timeout` 与调用方 deadline 较小值；无缓存能力返回 `ErrCodeAgentDiscoveryUnsupported`；调用级 token（含显式空值）返回 `ErrCodeAPIInvalidArgument` |
| `pkg/model/pb` 下 `TestAgentServicesProtoCopiesCatalog`、`TestValidateAgentServicesMessage`、`TestAgentDiscoveryFiltersDeduplicatesAndCopiesServices`、`TestAgentDiscoveryAcceptsMergedHeaderWithoutServiceType`、`TestAgentDiscoveryRejectsInvalidResponses`、`TestAgentDiscoveryMapsBusinessErrorsAndPreservesServerCode`、`TestAgentServicesBackupRoundTrip`、`TestParseAgentServicesBackupRejectsInvalidHeader` | 响应校验、去重与 metadata 复制、合并响应头兼容、非法响应拒绝、业务错误码映射、落盘响应与备份恢复的往返及 header 校验（scope/类型/namespace/响应类型） |
| `internal/agentdiscovery` 的 `TestCacheScope` | 缓存 scope 只取决于连接器 token、协议和地址集合（顺序、重复无关），不包含明文 token |

```bash
go test -race -count=1 -run 'TestAgentDiscovery' -v .
go test -count=1 ./internal/agentdiscovery/... ./pkg/flow/... ./pkg/model/pb/... ./plugin/serverconnector/common/...
```

根包用例会监听 `127.0.0.1` 随机端口，在禁止回环监听的沙箱里需要放开权限。

## 失败诊断

| 现象 | 可能原因 | 排查 |
| --- | --- | --- |
| `FAIL Console POST /naming/v1/services: HTTP 400, code=400001` | 服务端版本不识别 `service_type` 字段（本地旧二进制 `v2.0.2.0.20250707` 如此） | 换支持 `AI_AGENT` 类型的服务端（本次验证用 `/tmp/polaris-server-latest`） |
| `waiting for [agent-a] ... context deadline exceeded`，括号里带 `unexpected catalog entry ... type=...` | 服务端未按 `SERVICE_TYPE_AI_AGENT` 过滤，把普通微服务也返回了（`193.112.239.40:8091` 先前观察） | 用 `rg 'discover request to send is' sdk/network/polaris-network.log` 确认请求带 `SERVICE_TYPE_AI_AGENT`，再核对服务端响应条目类型 |
| `ErrCodeAgentDiscoveryUnsupported` | 服务端不支持按类型 `SERVICES` 发现，或返回条目 type 不是 `AI_AGENT` | 查服务端版本与响应帧 |
| `waiting for Discover revision "<rev>" and DataNoChange` | 后台刷新没带 revision，或服务端没有返回 `DataNoChange`（例如每次返回全量目录） | 对比请求帧 revision 与响应帧 `code`（`200001` 才是 `DataNoChange`） |
| `expected 0 additional Discover requests during cache reads, observed <N>` | 读取路径没有走缓存，或统计窗口内混入后台刷新 | 看新增请求是否来自 `EventAgentServices` 后台任务；确认 20 次读取前后的时间差 |
| `ErrCodeUnauthorized` | 开启了鉴权但 `POLARIS_TOKEN` 缺失或无权访问该命名空间 | 核 `run-info.txt` 的 `auth` 与 `sdk/auth/polaris-auth.log`；鉴权关闭时无需 token |
| `cleanup error for <ns>` | 删除服务或命名空间失败（权限、网络、服务仍有实例） | `./cleanup.sh --run-id=<id> --delete-service --dry-run --polaris-server <host>` 查看遗留 |
| 用例 4-6 超时但网络日志每 2 秒都有请求 | 服务端变更传播慢，或 `-timeout` 小于刷新与传播耗时 | 增大 `-timeout`（默认 25s） |
| 云端运行报 `binary package target is ...` | 包架构与云机不一致 | `cat PACKAGE-INFO.txt`，按 `uname -m` 重新打包或换包 |
