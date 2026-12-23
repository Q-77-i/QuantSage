# QuantSage P6-Sm · market（S1 进行中）

共享模拟市场的独立 Go 模块。**S0 契约 / 金向量 / 环境骨架已完成；S1 进行中：S1a 纯 Go 领域内核（规则 / 状态机 / 复式账本 / 预留 / FIFO 结算 / 订单级累计费用 / 调整）、S1b 撮合内核与确定性引擎（连续订单簿 / 集合竞价 / 自成交防范 / 市价 IOC / 日志快照重放 / 同进程账本集成）、S1c 持久化与引擎恢复（完整 `market` schema 迁移、PG 准入 / 撤单、EngineHost 命令队列 / journal / 快照 / lease fencing / 恢复、幂等 Settler、Reconciler I1–I14、调整 / 投影重建 / 审计、基础 Surveillance）、S1d API / 鉴权 / WS / 赛季骨架（复用 `qs_session` JWT / `public.users.token_version` / `role` 的登录鉴权、§6.2 登录用户端点、S1d 管理端点、WebSocket 快照 + 单调 seq + 增量 / `resync_required` / 慢消费者 desync、赛季创建 / 开盘 / 阶段 / 暂停恢复 / 日终收盘与权益快照、调整请求 / 投影重建 / 审计、`LocalWorker` 单机引擎 + 清算驱动、request_id / JSON 日志 / CORS / 健康检查 / `/metrics`）已落地；状态机金向量 77 条 Go 对拍通过；真 PG 集成（同键并发 / 撤单成交竞争 / 重复清算 / lease fence / SIGKILL 子进程恢复 / 320 并发随机订单全量对账 0 差异 / HTTP seam 401 / 幂等 / 越权 / 调整审计 / 费用示例 / 日终收盘 / WS 快照增量）；最小前端与多进程角色拆分待 S1e。**

- 正式契约：[`docs/specs/P6-Sm.md`](../docs/specs/P6-Sm.md)（v5.5）；需求：[`docs/PRD.md`](../docs/PRD.md) §2.5
- 阶段：S0（契约与金向量）→ S1 单市场正确性闭环（本地）→ S2 AI / 策略 / 赛季 / 监控 → S3 单机 8C16G 基准 → S4 两台 8C16G 双机 + 可选完整 DB HA → S5 压测长稳收口
- 前置：P5 必要基础能力（Go 基础服务、鉴权、数据库迁移、基础可观测性、可靠事件处理）；不要求 P5 全部完成。S1d 在市场模块内落地最小 Go HTTP 基础 / 鉴权 / 迁移 / 基础可观测；可靠事件处理暂由 PG 命令表 + 清算任务承担，NATS / outbox 后续接入

## 目录（S0 骨架 + S1a–S1d）

| 路径 | 用途 |
|---|---|
| `cmd/market-core/` | 多角色入口：`api` 已实现（HTTP / WS 服务、启动迁移、`LocalWorker` 单机驱动）；`engine` / `settler` / `ai` / `controller` / `reconciler` / `surveillance` 进程拆分在 S1e 及后续 |
| `internal/golden/` | 读取 `backend/tests/fixtures/p6_market_golden.json` 的金向量契约与结构校验（Go / Python 对拍） |
| `internal/domain/` | S1a 领域内核：费用（订单级累计口径）/ 涨跌停 / 整手 / T+1 / 订单状态机（25 条合法转移）/ 收益 / AI 标签 / 复式账本 / 预留 / 批次 / FIFO 结算 / 卖单费用兜底 / 调整 + 金向量与不变量测试 |
| `internal/engine/` | S1b 撮合内核与确定性引擎：价格时间优先订单簿、开盘 / 收盘集合竞价（`ComputeAuctionPrice`）、`cancel_passive` 自成交防范、市价转 IOC / 停牌恢复 / 日终过期、命令级日志 seq、确定性快照 / `state_hash` / 重放、同进程账本预留 / 清算任务集成 + 属性 / 随机不变量 / 对账测试 |
| `internal/marketpg/` | S1c 持久化与引擎恢复（内嵌迁移执行器、PG 准入 / 撤单 / 阶段 / 停牌事务、`EngineHost`、`Settler`、`Reconciler` I1–I14、调整 / 投影重建 / 审计、基础 `Surveillance`）+ S1d 读模型（市场 / 行情 / 账户 / 持仓 / 订单 / 成交 / 流水 / 权益 / 榜单 / 参与者 / 调整 / 监控 / 引擎状态）、赛季生命周期（创建 / 开盘 / 阶段 / 暂停恢复 / 日终收盘与冻结字段）、`LocalWorker`、策略绑定校验 + 真 PG 集成 / 并发 / 子进程恢复测试 |
| `internal/httpapi/` | S1d HTTP / WS 服务：`qs_session` JWT（cookie 或 Bearer）与 `public.users` 角色鉴权、§6.2 登录用户端点与 S1d 管理端点、request_id / JSON 日志 / CORS / `/healthz` `/readyz` `/metrics`、WebSocket 频道（`book/trades/bars.1m/market.status/private.orders/private.account`）快照 + 单调 seq + 增量 / `resync_required` + 真 PG HTTP seam / WS 测试 |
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

# 真 PG 集成测试（S1c / S1d）：先起本地 PG，再设置连接串；未设置时集成测试自动跳过
docker compose -f market/docker-compose.s0.yml up -d market-postgres
cd market && MARKET_TEST_DATABASE_URL="postgres://quantsage:local-dev-only@127.0.0.1:5543/quantsage_market?sslmode=disable" go test ./... -count=1
```

## 本地运行 api 角色（S1d 单机骨架）

```bash
cd market
# 环境变量只从环境读取，示例值需替换为本地数据库与现有会话密钥
export MARKET_DATABASE_URL="postgres://<user>:<password>@127.0.0.1:5543/<db>?sslmode=disable"
export JWT_SECRET="<与现有后端一致的 ≥32 字节会话密钥>"
export MARKET_HTTP_ADDR="127.0.0.1:8090"           # 默认
export MARKET_CORS_ORIGINS="http://127.0.0.1:3001,http://localhost:3001"
# 可选：MARKET_CALENDAR_PATH（显式交易日列表时可省略）、MARKET_WS_POLL_INTERVAL（毫秒）
go run ./cmd/market-core api
```

- 鉴权复用现有 `qs_session` JWT（cookie 或 `Authorization: Bearer`）+ `public.users.token_version` / `role`；首版 `/api/v1/market/...`、`/api/v1/admin/market/...` 与 `/api/v1/market/ws` 全部登录后访问。
- `market-core api` 进程内带 `LocalWorker`（单机单进程）完成日终收盘时的引擎命令与清算队列驱动；S1e 拆分为独立 `engine` / `settler` / `controller` 进程后由多进程承担；**本地单进程 / 本地多进程都不是多机 HA**。
- 未设置 `MARKET_TEST_DATABASE_URL` 时真 PG 测试自动跳过；设置后每个测试创建临时数据库、执行迁移并在结束时删除。

> 金向量唯一权威在 `backend/tests/fixtures/p6_market_golden.json`；Go 测试读取该文件，不复制第二份。
> 当前已有 Go HTTP / WS 运行时（单机骨架）+ PostgreSQL `market` schema；最小前端与本地多进程故障恢复在 S1e，多机部署 / 完整 DB HA 在 S4 评估；「对账 0 差异」为硬门禁。
