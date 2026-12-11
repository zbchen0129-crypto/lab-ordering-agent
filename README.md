# Lab Ordering Agent

使用合成检验申请演示 gRPC、REST、关系数据库审计与模拟 LIS 集成。P0 提供 Postgres 16、gRPC 与 REST 健康检查、以及独立 Mock LIS 的写入与查询。

```mermaid
flowchart LR
    Client["调用方"] --> Gateway["REST · grpc-gateway"]
    Gateway --> Agent["Go · gRPC"]
    Client --> Agent
    Agent --> PG["PostgreSQL · panels / orders / reviews / audit_events"]
    Agent -.后续订单投递.-> LIS["Mock LIS · Go HTTP"]
    LIS --> PG
```

## 启动 P0

需要 Docker Compose。复制 `.env.example` 为 `.env`，将 `LAB_DB_PASSWORD` 设为 `openssl rand -hex 24` 生成的值。P0 健康检查可直接运行。

```bash
docker compose up -d --build --wait
curl -fsS http://127.0.0.1:3000/v1/health
docker compose exec lab-agent /service -grpc-healthcheck localhost:50051
MOCK_LIS_URL=http://127.0.0.1:3001 ./scripts/smoke-lis.sh
docker compose down
```

## 开发

```bash
go test ./...
go vet ./...
```

更新 RPC 声明时，用 `protoc` 及 Go protobuf、gRPC 和 grpc-gateway 插件运行 `./scripts/generate-api.sh`。

## 设计取舍

Mock LIS 单独运行并拥有自己的订单表。重复投递使用同一订单 ID；PostgreSQL 主键保证并发写入的一致性。Agent 和 LIS 在 Compose 中共享 Postgres 实例，分别持久化工作流状态和实际收单回执。API Key 由 Compose 从环境传入，`.env` 已加入 Git 忽略规则。

## P1 提取

提取器使用 LangChainGo 调用 OpenAI，固定的默认模型是 `gpt-4.1-mini-2025-04-14`。发送给模型的严格 JSON Schema 也用于校验返回结果，重复检验项目保留给规则引擎判断。单元测试通过替身验证请求结构及异常响应。真实模型准确率和延迟待实测。

```bash
mkdir -p runs
go run ./cmd/lab-fixtures -split dev > runs/dev.jsonl
```

两份数据由不同种子生成。开发只读取 `dev`，最终验收才使用 `held-out` 和 `-final-acceptance`。开发生成器实测输出 150 份，测试核对其中 22 份歧义样本和 15 份重复样本。

## P2 规则

YAML 策略检查必填项、当次重复、同患者同采集日期的已下单项目、禁配组合和空腹状态。TSH 类项目通过年龄和性别选择合成参考配置；面板只包含申请信息，参考配置不会比较检验结果数值。提取歧义优先转人工，规则结果保留全部原因。

## P3 审核、投递与审计

在 `.env` 中设置 `LAB_EXTRACTOR=fixture` 后，可用带标签的合成请求体验离线工作流。REST 和 gRPC 共享同一服务实现。浏览器访问 `http://127.0.0.1:3000/review` 可以确认、驳回或修正后重新校验。

```bash
python3 scripts/verify-workflow.py
```

验证脚本覆盖自动下单、三种审核动作、审批前重新校验、封禁冲突组合以及并发重复单。实际抢占测试中，同患者同采集日的 12 个并发请求只落了一张订单，其余 11 个被拦截。按 `/v1/orders/{order_id}/audit` 可以查询收单事件、原始提取、规则判定、审核人和 LIS 回执。

审核和待投递订单在数据库事务中创建。LIS 使用稳定订单 ID 接收请求，工作进程会按退避重试。Cloud 集成测试发现代理拦截了 Compose 内部的 LIS 请求，配置中的 `NO_PROXY` 列出该内部主机。

## P4 反馈记录

本地合成审核演练提交了一条 `synthetic-feedback` 的驳回反馈，并从 `reviews` 表读回理由。审核者指出，同一条 `fasting_confirmation` 原因无法区分未声明空腹和明确未空腹。策略从 `demo-v1` 更新为 `demo-v2`，分别使用 `fasting_unconfirmed` 和 `nonfasting_declared`，并为审核者显示不同的处理提示。两种情况都继续进入人工队列。历史判定保留策略版本和原始原因。
