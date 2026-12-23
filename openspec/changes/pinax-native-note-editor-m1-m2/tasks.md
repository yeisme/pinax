## 1. 阅读合同

- [x] 核对普通 document、meta 和 links 的无写入证据，校验统计、目录与节点在 HTTP 和 SDK 的字段。
- [x] 验证六类 DSL 与关键词组合、分页及只读索引状态。

## 2. 写回合同

- [x] 验证同对象、原版本与幂等键约束、快照、写盘、回执及冲突保留。

## 3. 验收

- [x] 执行指定的 Go 验收、OpenSpec 校验与仓库质量门，在本目录记录结果。

## 本地组件证据（2026-12-06）

验收基线为 `8ff330bbdb389b85422ee6ae2bc051c1a10a4bad` 及当前工作区改动。所有行的退出码均为 0，各证据目录包含命令、stdout、stderr 和脱敏结果。

| 命令 | 输出摘录 | 证据 |
| --- | --- | --- |
| `go vet ./...` | stdout/stderr 均为空 | [summary.json](../../../temp/integration-test-runs/20261206T060112Z-722805/summary.json) |
| `go test ./internal/api/... ./internal/app/... ./internal/render/... ./pkg/pinaxclient/... -count=1` | API 14.031s、app 46.768s、render 0.727s、SDK 8.548s | [stdout.log](../../../temp/integration-test-runs/20261206T060112Z-722804/stdout.log) |
| `go test ./internal/index/... ./internal/domain/... ./internal/transportcatalog/... -count=1` | index 2.657s、domain 0.005s、catalog 0.017s、schema 0.072s | [stdout.log](../../../temp/integration-test-runs/20261206T060112Z-722803/stdout.log) |
| `go build ./cmd/pinax` | stdout/stderr 均为空 | [summary.json](../../../temp/integration-test-runs/20261206T060112Z-722802/summary.json) |
| `task check` | `0 issues.`，OpenSpec `115 passed, 0 failed`，渲染器 `4 passed` | [stdout.log](../../../temp/integration-test-runs/20261206T060116Z-729190/stdout.log) |

写入故障覆盖包括快照失败、发布期间竞争写入、记录幂等键碰撞、快照期间并发 reconcile，以及真实提交后代理丢失响应再显式重放。[写回组件证据](../../../temp/integration-test-runs/20261206T060032Z-703536/summary.json)

范围为 Pinax 本机临时 vault、HTTP 和 Go SDK。Windows amd64 另有交叉编译检查，三平台文件系统实测和 GPUI 宿主旅程由消费方验收。
