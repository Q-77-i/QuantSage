# QuantSage P6-Sm · market（S1 进行中）

共享模拟市场的独立 Go 模块。**S0 契约 / 金向量 / 环境骨架已完成；S1 进行中：S1a 纯 Go 领域内核（规则 / 状态机 / 复式账本 / 预留 / FIFO 结算 / 订单级累计费用 / 调整）、S1b 撮合内核与确定性引擎（连续订单簿 / 集合竞价 / 自成交防范 / 市价 IOC / 日志快照重放 / 同进程账本集成）、S1c 持久化与引擎恢复（完整 `market` schema 迁移、PG 准入 / 撤单、EngineHost 命令队列 / journal / 快照 / lease fencing / 恢复、幂等 Settler、Reconciler I1–I14、调整 / 投影重建 / 审计、基础 Surveillance）已落地；状态机金向量 77 条 Go 对拍通过；真 PG 集成（同键并发 / 撤单成交竞争 / 重复清算 / lease fence / SIGKILL 子进程恢复 / 320 并发随机订单全量对账 0 差异）；API / WS 与前端待 S1d–S1e。**

- 正式契约：[`docs/specs/P6-Sm.md`](../docs/specs/P6-Sm.md)（v5.4）；需求：[`docs/PRD.md`](../docs/PRD.md) §2.5
- 阶段：S0（契约与金向量）→ S1 单市场正确性闭环（本地）→ S2 AI / 策略 / 赛季 / 监控 → S3 单机 8C16G 基准 → S4 两台 8C16G 双机 + 可选完整 DB HA → S5 压测长稳收口
- 前置：P5 必要基础能力（Go 基础服务、鉴权、数据库迁移、基础可观测性、可靠事件处理）；不要求 P5 全部完成

## 目录（S0 骨架 + S1a / S1b / S1c）

| 路径 | 用途 |
|---|---|
| `cmd/market-core/` | 多角色入口骨架（S1 起实现 `api` / `engine` / `settler` / `ai` / `controller` / `reconciler` / `surveillance`） |
| `internal/golden/` | 读取 `backend/tests/fixtures/p6_market_golden.json` 的金向量契约与结构校验（Go / Python 对拍） |
| `internal/domain/` | S1a 领域内核：费用（订单级累计口径）/ 涨跌停 / 整手 / T+1 / 订单状态机（25 条合法转移）/ 收益 / AI 标签 / 复式账本 / 预留 / 批次 / FIFO 结算 / 卖单费用兜底 / 调整 + 金向量与不变量测试 |
| `internal/engine/` | S1b 撮合内核与确定性引擎：价格时间优先订单簿、开盘 / 收盘集合竞价（`ComputeAuctionPrice`）、`cancel_passive` 自成交防范、市价转 IOC / 停牌恢复 / 日终过期、命令级日志 seq、确定性快照 / `state_hash` / 重放、同进程账本预留 / 清算任务集成 + 属性 / 随机不变量 / 对账测试 |
| `internal/marketpg/` | S1c 持久化与引擎恢复：内嵌迁移执行器、PG 准入 / 撤单 / 阶段 / 停牌事务、`EngineHost`（命令队列 / journal / 快照 / lease epoch fencing / 恢复）、`Settler`（有序幂等清算）、`Reconciler`（I1–I14）、调整请求 / 投影重建 / 审计、基础 `Surveillance` + 真 PG 集成 / 并发 / 子进程恢复测试 |
| `migrations/` | `market` schema 版本化迁移（goose 兼容格式）：`00001` 建 schema、`00002` 完整表结构；`embed.go` 供 Go 内嵌执行 |
| `docker-compose.s0.yml` | 本地 PG + Redis + NATS 单节点骨架（独立文件，不改变仓库默认 compose；镜像在 S1 前再钉 digest） |
| `ci/go.yml` | CI Go job 草案（不在现有 workflow 中启用；接入前评估） |
| `docs/report-template.md` | S3 / S4 基准与故障演练报告模板（机器数量 / 节点角色 / 网络 / DB 部署 / 故障场景 / RTO / RPO） |
| `scripts/bench/`、`scripts/drill/` | S3 基准 / S4 故障脚本落点（S0 仅占位说明，不伪造数字） |

## 本地校验

```bash
# 金向量：Python 参考 → JSON，Go 读取对拍契约
cd backend && uv run pytest -q tests/test_p6_market_golden_vectors.py
cd backend && uv run python scripts/gen_market_golden_vectors.py --check

# Go 内核（本机 Go 1.27；go.mod 要求 ≥1.25）
cd market && gofmt -l . && go vet ./... && go test ./... && go build ./...

# 真 PG 集成测试（S1c）：先起本地 PG，再设置连接串；未设置时集成测试自动跳过
docker compose -f market/docker-compose.s0.yml up -d market-postgres
cd market && MARKET_TEST_DATABASE_URL="postgres://quantsage:local-dev-only@127.0.0.1:5543/quantsage_market?sslmode=disable" go test ./... -count=1
```

> 金向量唯一权威在 `backend/tests/fixtures/p6_market_golden.json`；Go 测试读取该文件，不复制第二份。
> 当前为 Go 库 + PostgreSQL `market` schema（无 HTTP / WS / 前端运行时）；S1d 起接 API / 鉴权 / WS，S1e 接最小前端与本地多进程故障恢复；「对账 0 差异」为硬门禁。
