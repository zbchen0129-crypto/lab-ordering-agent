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
