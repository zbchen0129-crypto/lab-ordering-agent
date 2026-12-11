# Lab Ordering Agent

使用合成检验申请演示提取、规则校验、人工确认和可审计的 Mock LIS 下单。Compose 中包含 Go Agent、Mock LIS 和 PostgreSQL 16。

```mermaid
flowchart LR
    Client["合成检验申请"] --> Gateway["REST · grpc-gateway"]
    Gateway --> Agent["Go · gRPC"]
    Client --> Agent
    Agent --> Extractor["LangChainGo · OpenAI JSON Schema"]
    Agent --> Rules["YAML 规则"]
    Rules -->|需要确认| Reviews["Postgres 队列 · Go 审核页"]
    Rules -->|通过| Outbox["Postgres 待投递订单"]
    Reviews -->|修订后复核| Rules
    Outbox --> LIS["独立 Mock LIS"]
    Agent --> Audit["Postgres 生命周期事件"]
    Reviews --> Audit
    Outbox --> Audit
    Agent --> Trace["OpenTelemetry · slog"]
```

## 本地启动

需要 Docker Compose。复制 `.env.example` 为 `.env`，将 `LAB_DB_PASSWORD` 设为 `openssl rand -hex 24` 生成的值。将 `LAB_EXTRACTOR` 设为 `fixture` 可离线演示。真实提取将它设为 `openai` 并从环境传入 `OPENAI_API_KEY`。

```bash
docker compose up -d --build --wait
curl -fsS http://127.0.0.1:3000/v1/health
docker compose exec lab-agent /service -grpc-healthcheck localhost:50051
python3 scripts/demo.py
# 演示结束后执行 docker compose down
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

提取器使用 LangChainGo 调用 OpenAI，固定的默认模型是 `gpt-4.1-mini-2025-04-14`。发送给模型的严格 JSON Schema 也用于校验返回结果，重复检验项目保留给规则引擎判断。单元测试通过替身验证请求结构及异常响应。真实模型准确率和延迟见 P5 验收结果。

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
python3 scripts/verify_workflow.py
```

验证脚本覆盖自动下单、三种审核动作、审批前重新校验、封禁冲突组合以及并发重复单。实际抢占测试中，同患者同采集日的 12 个并发请求只落了一张订单，其余 11 个被拦截。按 `/v1/orders/{order_id}/audit` 可以查询收单事件、原始提取、规则判定、审核人和 LIS 回执。

审核和待投递订单在数据库事务中创建。LIS 使用稳定订单 ID 接收请求，工作进程会按退避重试。Cloud 集成测试发现代理拦截了 Compose 内部的 LIS 请求，配置中的 `NO_PROXY` 列出该内部主机。

## P4 反馈记录

本地合成审核演练提交了一条 `synthetic-feedback` 的驳回反馈，并从 `reviews` 表读回理由。审核者指出，同一条 `fasting_confirmation` 原因无法区分未声明空腹和明确未空腹。策略从 `demo-v1` 更新为 `demo-v2`，分别使用 `fasting_unconfirmed` 和 `nonfasting_declared`，并为审核者显示不同的处理提示。两种情况都继续进入人工队列。历史判定保留策略版本和原始原因。

## P5 可观测与最终验收

设置 `LAB_TRACE_STDOUT=true` 后重启 Agent。用 `docker compose logs lab-agent` 查看 OpenTelemetry 的 HTTP、gRPC 与工作流 spans。实际验证了 `panel.submit`、`panel.extract`、`panel.validate_and_persist` 和 `panel.deliver`。结构化日志记录服务状态和错误类型，trace 属性只使用工作流标识、阶段、模型名和耗时。

```bash
go test -count=1 -coverprofile=coverage.out ./...
go vet ./...
python3 scripts/verify_workflow.py
python3 scripts/benchmark.py --workers 100 --seconds 60
```

| 核心包单元覆盖率 | 实测 |
| --- | ---: |
| 提取 | 80.6% |
| 合成数据与离线提取 | 90.8% |
| 规则 | 90.0% |
| API 与审核页 | 88.1% |
| 数据库工作流与 LIS 适配 | 75.3% |
| Mock LIS | 73.9% |

本地 Compose 使用合成提取器运行 100 并发、持续 60 秒。从 REST 发送面板到 Mock LIS 收单确认，实测 38,279 单成功，错误率 0%，p50 147.3 ms、p95 224.7 ms。这组延迟不含 OpenAI 调用。数据库累计验收 65,028 张 Agent 订单，均匹配 LIS 回执和审计链。20 条预设异常全部转人工或拦截，离线复现的 22 条开发集歧义输入全部转人工且未生成订单。

在 Compose 启动目录使用 `docker compose exec -T postgres psql -U lab -d lab < scripts/check-audit.sql` 复查累计收单和审计链。Cloud 的多阶段构建最初通过临时证书挂载验收，后续测试因 Cloud 磁盘空间使用了在宿主机编译的 Go 二进制和相同 Compose 服务拓扑。

真实 OpenAI 调用需要有效密钥。在独立的验收数据库中用 `openai` 模式运行，以下命令仅在最后一次验收时读取 50 份保留数据。

```bash
mkdir -p runs
go run ./cmd/lab-fixtures -split held-out -final-acceptance > runs/held-out.jsonl
python3 scripts/evaluate.py runs/held-out.jsonl --final-acceptance > runs/held-out-report.json
```

### 真实 OpenAI 验收结果

使用已发布的代码提交 `2d3140a`、模型 `gpt-4.1-mini-2025-04-14` 和独立的 Compose 验收库运行一次。先用一条独立合成申请验证模型调用与 Mock LIS 收单，再运行保留的 50 份合成面板。保留集未参与开发调优。

| 指标 | 实测 |
| --- | ---: |
| 逐面板项目列表完全匹配（保留重复次数） | 50/50（100%） |
| 项目级微平均精确率 | 129/129（100%） |
| 项目级微平均召回率 | 129/129（100%） |
| 提取失败 | 0 |
| 预标注歧义单转人工 | 8/8 |
| LLM 调用 p50 | 1,085.6 ms |
| LLM 调用 p95 | 1,664.5 ms |

50 份保留样本中，20 单自动写入 Mock LIS、27 单进入人工队列、3 单被拒绝。20 张保留集订单均匹配 LIS 回执及完整审计链。表中 LLM 延迟来自 LangChainGo 的真实模型调用，按最近秩计算。

| 检验代码 | TP | FP | FN | TN（双方均无该项的面板） |
| --- | ---: | ---: | ---: | ---: |
| CBC | 16 | 0 | 0 | 35 |
| CBC_DIFF | 15 | 0 | 0 | 35 |
| BMP | 17 | 0 | 0 | 33 |
| LIPID | 12 | 0 | 0 | 38 |
| HBA1C | 20 | 0 | 0 | 30 |
| TSH | 17 | 0 | 0 | 34 |
| TSH_REFLEX | 17 | 0 | 0 | 36 |
| UA | 15 | 0 | 0 | 35 |

TP、FP 和 FN 按项目出现次数统计。TN 按面板计数。保留集 JSONL 的 SHA-256 为 `5ef5cfa8cb1a021125704b14fb140cbddb462b96b49ead267bc76f49dbae94fd`。

### 20 单人工审核计时

使用 [固定的 20 份合成面板](scripts/fixtures/review-timing.json)。手工方式逐项核对原文和规则，记录结论、理由及需要更正的字段。队列方式在真实 Agent 审核页核对同一份原文、提取结果和规则提示，提交同样的结论。两组各 10 单，顺序为手工 A → 队列 B → 队列 A → 手工 B，让两种方式各有一组先做。每组从点开始计到点完成，队列预填在计时前完成。每阶段内连续处理，阶段之间可停顿。

本地启动一套独立的合成审核队列。完成上方本地启动章节的 `.env` 配置后执行。

```bash
LAB_EXTRACTOR=fixture LAB_HTTP_PORT=3032 LAB_GRPC_PORT=50055 MOCK_LIS_PORT=3033 \
  docker compose -p lab-review-timing up -d --build --wait
python3 scripts/review_timing.py --agent http://127.0.0.1:3032
```

浏览器打开 `http://127.0.0.1:3004/`。手工阶段填写全部 10 单并提交。队列阶段点开每单的 **Original request**，统一填写审核人 `timing-reviewer` 和简短理由。需要修改时，把核实信息填到提取 JSON 对应字段，再点 **Save changes and approve**。队列清空后点 **结束本组**。

四个阶段完成后，页面显示总用时和正确数，可下载 `review-timing.json`。脚本将相同的记录写入 `runs/review-timing.json`，其中有每阶段原始用时和每单结果。正确数按结论及修改字段核对。人工实测结果待填。

## 两分钟演示

运行 `python3 scripts/demo.py`。先显示缺患者标识的面板和转人工原因，再打开 `/review` 确认可以补充患者标识。脚本会修正一份合成申请，按订单 ID 验证 Mock LIS 回执并打印生命周期事件。讲述时从 `panel_extracted` 和 `rules_evaluated` 开始，停在有审核人和时间戳的 `review_completed`，最后展示 `lis_order_written`。

## 面试练习

1. **最难的技术决策**。同患者同采集日的历史校验和订单落库必须原子化。解释 Postgres 事务锁如何挡住并发重复，再说明为什么重新投递使用原订单 ID 和不同事务。
2. **一次真实返工**。Cloud 内部 HTTP 代理使 LIS 投递返 403。查了订单状态和事件，确认请求没进 LIS。给 Compose 内部主机配置免代理后，已有待投递订单使用同一 ID 成功收单，历史失败记录保留在审计链。
3. **规模大十倍**。会把短事务中的投递认领变成带租约的持久任务，由多个 worker 并发处理，避免连接池在外部 HTTP 慢时被占住。再按可重试错误分流并设置人工处理阈值，持续用审计对账验证重新投递。
