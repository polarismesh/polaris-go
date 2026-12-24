# Agent 服务目录更新验证

[English](README.md)

使用同一个 SDKContext 验证真实 Polaris 上的 Agent 目录变化。程序为本次运行创建独立命名空间和一个普通微服务。加载第一个 Agent 后，先检查后台请求携带 revision 且服务端返回 `DataNoChange`，再确认连续读取 20 次新增 0 条 Discover 请求。随后新增第二个 Agent，最后依次删除两个 Agent。最终的 Agent 目录应为空，普通微服务仍然存在。

这里创建的是服务目录条目，无需启动 Agent 实例或配置 LLM。

## 前置条件

- 打包机器需要 Go 1.19 或更新版本，与仓库 `go.mod` 一致。
- 目标 Polaris 支持按类型执行 `SERVICES` 发现，即 `SERVICES + SERVICE_TYPE_AI_AGENT`。不支持时程序返回 `ErrCodeAgentDiscoveryUnsupported` 并失败。
- Discovery gRPC（默认 8091）和 Console HTTP（默认 8090）均可访问。
- 允许创建和删除非 `default` 命名空间及其服务。

云测试机只需要 `bash` 和 `tar`，清理时还需要 `curl` 和 `jq`，不需要安装 Go。

## 环境变量

| 变量 | 用途 | 默认值 |
| --- | --- | --- |
| `POLARIS_SERVER` | Polaris 地址，设置后是 Discovery 和 Console 的统一目标 | 必填，或传 `-discover-address` |
| `POLARIS_SERVER_ADDRESS` | Discovery gRPC `host:port`，仅在未设置 `POLARIS_SERVER` 时生效 | 由 `POLARIS_SERVER` 推导为 8091 |
| `POLARIS_CONSOLE_ADDRESS` | Console HTTP(S) 地址，仅在未设置 `POLARIS_SERVER` 时生效 | 由 `POLARIS_SERVER` 推导为 8090 |
| `POLARIS_TOKEN` | SDK 的 `global.serverConnector.token`，同时用于测试资源管理 | 空 |
| `POLARIS_CONSOLE_TOKEN` | 仅 `cleanup.sh` 使用的 Console token | 回退到 `POLARIS_TOKEN` |
| `POLARIS_HTTP_PORT` | 仅 `cleanup.sh` 使用的 Console 端口，仅在未设置 `POLARIS_SERVER` 时生效 | `8090` |

Polaris 鉴权默认关闭，这类部署无需设置任何 token。token 只从环境变量读取，不接受命令行参数；脚本只记录 `auth=disabled` 或 `auth=configured`，不会输出 token 值。

设置 `POLARIS_SERVER`（或 `run-cloud.sh --server`、`cleanup.sh --polaris-server`）后，以它为唯一目标：Discovery 用 `<host>:8091`，Console 用 `http://<host>:8090`。shell 里继承的 `POLARIS_SERVER_ADDRESS`、`POLARIS_CONSOLE_ADDRESS`、`POLARIS_HTTP_PORT` 会被忽略并打印提示，`run-info.txt` 的 `ignored_address_env` 也会记录。需要单独指向其他地址或端口时显式传入 `-discover-address`、`-console-address`（`cleanup.sh` 用 `--console-address`、`--polaris-http-port`），或不设置 `POLARIS_SERVER` 只使用地址变量。

## 本地运行

在仓库根目录执行：

```bash
POLARIS_SERVER=polaris.example bash examples/agent-discovery-cache/verify.sh
```

`verify.sh` 先从源码构建当前平台二进制，再调用 `run-cloud.sh`。发现与管理接口使用不同地址或端口时，分别传入：

```bash
bash examples/agent-discovery-cache/verify.sh \
  -discover-address polaris-discover.example:8091 \
  -console-address https://polaris-console.example:8090 \
  -timeout 30s
```

## 云上部署包

仓库只提供打包步骤；上传、部署、执行和清理由云测试流程负责。

```bash
# 默认 linux/amd64，ARM64 云机使用 --target linux/arm64
bash examples/agent-discovery-cache/build-cloud-package.sh
```

压缩包输出为 `examples/agent-discovery-cache/dist/polaris-go-agent-discovery-cache-linux-amd64-bin-<YYYYMMDD-HHMMSS>.tar.gz`，文件名带构建时间戳，重复打包不会覆盖旧包。解压后的目录与压缩包同名（去掉 `.tar.gz`），即 `polaris-go-agent-discovery-cache-linux-amd64-bin-<YYYYMMDD-HHMMSS>/`，多个版本的包可以在云机上并排解压；用 `-o` 指定其他包名时目录名随之变化。包内包含：

- `polaris-agent-discovery-cache`：静态编译的 Linux 二进制（`CGO_ENABLED=0`）
- `run-cloud.sh`、`pack-logs.sh`、`cleanup.sh`
- `README.md`、`README-zh.md`
- `PACKAGE-INFO.txt`：构建时间、git 分支和提交、工作区是否干净、目标平台和入口

打包脚本会校验 ELF 架构和压缩包完整性，并输出 sha256。包内不写入 token 或带凭证的地址。目标 OS/CPU 架构必须与云端一致，`run-cloud.sh` 在架构不匹配时直接报错。

### 清理 dist 目录

`dist/` 保存所有云端部署包和 `pack-logs.sh` 生成的日志包，已被根 `.gitignore` 忽略。删除整个目录：

```bash
bash examples/agent-discovery-cache/build-cloud-package.sh --clean
```

`--clean` 删除 `examples/agent-discovery-cache/dist/` 后直接退出，不会重新构建，等价于 `rm -rf examples/agent-discovery-cache/dist`。只想删除某一类产物时按文件名匹配，例如只删日志包：

```bash
rm -f examples/agent-discovery-cache/dist/*-logs-*.tar.gz
```

云端解包目录没有打包脚本，`pack-logs.sh` 会在其中生成 `dist/`；不需要回传日志包时直接删除该目录即可。

## 云端运行

```bash
scp examples/agent-discovery-cache/dist/polaris-go-agent-discovery-cache-linux-amd64-bin-<时间戳>.tar.gz <user>@<cloud-host>:/tmp/
ssh <user>@<cloud-host>
cd /tmp
tar -xzf polaris-go-agent-discovery-cache-linux-amd64-bin-<时间戳>.tar.gz
cd polaris-go-agent-discovery-cache-linux-amd64-bin-<时间戳>
POLARIS_SERVER=polaris.example ./run-cloud.sh
```

`run-cloud.sh` 参数：

| 参数 | 作用 |
| --- | --- |
| `--run-id=id` | 运行标识，默认 `<时间戳>-<pid>` |
| `--namespace=name` | 测试命名空间，默认 `agent-cache-<run-id>` |
| `--log-dir=DIR` | 日志根目录，默认 `./.logs` |
| `--binary=PATH` | 验证二进制，默认同目录的 `polaris-agent-discovery-cache` |
| `--server=host` | 等同 `POLARIS_SERVER` |
| `--keep` | 验证通过后保留进程和远端服务，等待 `cleanup.sh` 显式清理 |

其余参数原样传给验证二进制，例如 `-discover-address`、`-console-address` 和 `-timeout`。同一 run ID 的日志目录已存在时会拒绝运行，独立运行应使用新的 run ID。

日志写入 `.logs/<run-id>/`：

- `verify.log`：程序输出
- `run-info.txt`：run ID、命名空间、开始时间、服务端地址、鉴权模式、二进制和打包信息
- `sdk/`：Polaris SDK 日志，其中 `sdk/network/polaris-network.log` 记录 Discover 请求和响应
- `polaris/backup/`：LocalCache 持久化目录，示例开启了 `consumer.localCache.persistEnable`，运行时会生成 `client_info*.json`、空的 `config/`，以及 Agent 目录快照 `svc#<namespace>#connector-sha256-…#agent_services.json`（文件名为命名空间和本次连接配置的 scope，不含 token；最后一次应用的是空目录快照）。重启后同一持久化目录和连接配置会先恢复该快照但标记为未确认，首次查询仍等服务端确认或更新：仅在网络错误或超时时回退到它，鉴权失败清空快照并同时删除备份文件，其他协议或数据错误直接返回错误而不回退；`persistEnable=false` 时不写也不恢复。Agent 目录与其他缓存使用同一有效期 `consumer.localCache.serviceExpireTime`（默认 24h）：超过该时间未被读取即淘汰内存条目、注销刷新任务并删除备份文件（关闭持久化时仍淘汰内存条目和刷新任务）

## 保留进程与资源（--keep）

默认情况下，验证程序结束后立即清理命名空间和服务，清理成功后才输出 `PASS`。加上 `--keep` 后，程序先完成全部验证并输出 `VERIFIED`，再重新创建 `agent-a`、`agent-b` 两个 Agent 服务、确认目录恢复为 `[agent-a agent-b]`，然后保留进程与远端资源并由脚本返回：

```bash
POLARIS_SERVER=polaris.example ./run-cloud.sh --run-id=keep-01 --keep
# 本地源码同样支持：bash examples/agent-discovery-cache/verify.sh --run-id=keep-01 --keep
```

成功时脚本输出 `RETAINED run=<run-id> namespace=<namespace> pid=<pid>` 后返回 0，验证进程在后台继续持有 SDKContext 和常驻 Discover 流：

- 远端保留命名空间以及 `ordinary-service`、`agent-a`、`agent-b` 三个服务
- `polaris/backup/` 中的 `svc#<namespace>#<scope>#agent_services.json` 此时是包含两个 Agent 的非空快照
- 进程 PID 记录在 `.logs/<run-id>/process.pid`，日志在 `.logs/<run-id>/verify.log`
- 等待 `RETAINED` 默认超时 120 秒，可用 `POLARIS_KEEP_TIMEOUT` 调整

保留的资源只通过明确命令清理：

```bash
# 只停进程，远端服务和命名空间保留
./cleanup.sh --run-id=keep-01 --stop-processes

# 只查看要停的进程：不停进程、不改远端
./cleanup.sh --run-id=keep-01 --stop-processes --dry-run

# 停进程并删除本轮服务与命名空间
./cleanup.sh --run-id=keep-01 --delete-service --force --polaris-server "$POLARIS_SERVER"

# 只查看计划：不停进程、不改远端
./cleanup.sh --run-id=keep-01 --delete-service --dry-run --polaris-server "$POLARIS_SERVER"
```

`cleanup.sh --run-id` 会从 `.logs/<run-id>/run-info.txt` 读取实际命名空间（自定义 `--namespace` 同样适用），并校验命令行确认 `process.pid` 属于本轮再停止；保留进程收到 SIGTERM 后只退出，不删除远端。`--dry-run` 只展示计划，不发送信号也不改远端。`--delete-service` 非 `--dry-run` 时会先停进程再删除服务和命名空间。使用 `--log-dir` 时请同样传给 `cleanup.sh`。

## 日志回传

```bash
./pack-logs.sh --run-id=cloud-verify-01
```

压缩包输出为 `dist/polaris-go-agent-discovery-cache-logs-<run-id>.tar.gz`，包含 `.logs/<run-id>/` 和 `pack-info.txt`，并输出 sha256。包内排除 `env`、`.cloud-state` 这类可能带凭证的文件。

## 清理被中断的运行

正常退出、验证失败以及 SIGINT/SIGTERM 都会由程序清理本次创建的服务和命名空间。进程被强制终止时，根据日志里的 run ID 清理剩余的 `agent-cache-<run-id>` 资源：

```bash
./cleanup.sh --run-id=<run-id> --delete-service --dry-run \
  --polaris-server "$POLARIS_SERVER"

./cleanup.sh --run-id=<run-id> --delete-service --force \
  --polaris-server "$POLARIS_SERVER"
```

`--dry-run` 只查询并打印计划，不做修改；非 `--force` 时会先确认再删除。脚本只在命名空间备注和其中每个服务的 `e2e.owner`、`e2e.run.id` 都属于本示例时才删除，并且拒绝删除已注册实例的服务。Console 使用非默认端口时传 `--polaris-http-port` 或 `--console-address`。命名空间已不存在时直接返回成功。

## 资源归属

每次运行使用独立命名空间 `agent-cache-<run-id>`，不传 `--namespace` 时为 `agent-cache-<uuid>`。命名空间备注和服务 metadata 记录 `polaris-go-agent-discovery-cache` 及本次命名空间，因此清理不会影响其他运行。

## 验证结果

- 快照应依次为 `[agent-a]`、`[agent-a agent-b]`、`[agent-b]` 和 `[]`。每步会打印 revision 和等待耗时。快照和清理都成功后才输出 `PASS`，失败返回非零退出码，并在 stderr 打印可直接执行的清理命令。
- 按本次的 `agent-cache-…` 命名空间筛选 `sdk/network/polaris-network.log`，可检查请求类型、revision、`DataNoChange`、请求数和流 ID。
- SDK 在常驻流上每 2 秒调度刷新。实际可见时间还包含服务端变更传播、SDK 调度和网络耗时。自动化 gRPC 用例另外计数请求，并覆盖断网和鉴权失效。
