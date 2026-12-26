# QuantSage P6-Sm · market（S0–S1 已完成；S2 已完成：S2a–S2e；S3 已完成：S3a–S3d；S4 进行中：S4a 多实例控制面与角色租约）

共享模拟市场的独立 Go 模块。**S0 与 S1（S1a–S1e）已完成，S2 已完成（2026-12-24：S2a 多交易日推进 + 赛季结算 + 绩效 + 多赛季隔离、S2b AI Runner + 动态人群配置、S2c 准入前约束 + Surveillance 扩展 + 暂停恢复、S2d 已回测日线策略 `pre_open` 决策运行器、S2e AI 校准 `ai_constraints_v1` + 前端工作台 + S2 验收）；S3 已完成：S3a 基准工具与测量契约、S3b 云 8C16G 单机场景 1 独立基准已完成（4 shard × 4 engine + 4 shard 亲和 settler；全档对账 0 差异；`C_order≈600` 命令/s、`C_intake≈1,210` req/s（分散）、`C_settle≈152` trades/s；非最终定档），S3c 混合场景已完成（同机现有 QuantSage CPU-only 栈 + 固定背景负载；背景基线 + 快速矩阵 + 30 分钟混合长稳；全档对账 0 差异；背景单独 host CPU avg 97.2%，混合下 C_order <360 命令/s、cancel30 结算 fail、human c25 严格 pass 无 20% 余量、E2E AI 5 档 pass 但 Runner cycles 降 25–67%；S3b 独立容量不可外推）、S3d 容量定档已完成（SPEC v5.17：独立 C_order=600 / C_settle=151.78 / human c25 / `s3-standalone-v1` 110 AI；混合 C_order=300 / C_settle=61.16 / human c10 / 默认推荐 `s3-same-host-v1` 55 AI；SLO 数值不变 + 适用口径；用户 2026-12-26 确认）；S4 进行中（S4a 多实例控制面与角色租约已完成：迁移 `00007_market_s4_roles.sql` `role_leases`、Controller / AI / Surveillance / Strategy / Reconciler 租约选主、Settler 分 shard 租约 + 事务内 fencing、`openPool` 启动重试与 `MARKET_ROLE_LEASE_TTL_MS` 默认 10000、API DB 不可用 503 `DB_UNAVAILABLE` 与 `market_http_db_unavailable_total`、对账 break 自动暂停 + `MARKET_PAUSED` 系统审计 + `on_demand` / `startup` 在途清算不误报、管理员只读 `role-leases` 端点；S4b outbox / NATS / WS 多实例与 S4c–S4e 待启动）**：S1a 纯 Go 领域内核、S1b 撮合内核与确定性引擎、S1c 持久化与引擎恢复、S1d API / 鉴权 / WS / 赛季骨架、S1e 最小前端交易终端（`frontend` `/market`）与本地多进程角色（api / engine / settler / controller / reconciler）+ 故障演练、S2a 跨日 `NEW_DAY` / T+1 解锁 / `next-day` / 日终 `turnover`·`win_rate`·`sharpe` / `settle` 报告 + 排行榜快照 + hash / `archive` / 可选 `rules.clock` 压缩时钟、S2b `internal/ai`（六风格 × 五身份 / 做市 / 确定性种子 / `s2b-baseline`）/ `ai-population` 乐观锁 + 边界生效（注资 / 初始库存 / 退休）/ `AIPublicView` 信息隔离 / `AIRunner` + `market-core ai` 角色、S2c `rules.risk_limits` / `rules.surveillance`、`REJECT_RISK_LIMIT` + `RISK_LIMIT_REJECT` 告警、`POSITION_LIMIT` / `PARTICIPATION_LIMIT` / `ORDER_RATE` / `pause_on_breach` 自动暂停、`PauseAccount` / `ResumeAccount` + HTTP pause/resume、`market-core surveillance` 角色、S2d `StrategyRunner` + `HTTPStrategyClient` + `strategy_runs` / `market-core strategy` 角色（调用 Python `/internal/market/strategy-decision`：PIT 日线 / 沙箱信号）、S2e `ai_constraints_v1` 冻结档（`market/scripts/calibrate_ai.sh` 4 场景确定性校准矩阵 + `testdata/ai_constraints_v1.json`）、`GET .../me/strategy-bindings` 列表、榜单 `owner_type` 过滤与归档报告可读（`SettlementReport` 支持 `archived`）均已落地。状态机金向量 77 条 Go 对拍通过；真 PG 集成（同键并发 / 撤单成交竞争 / 重复清算 / lease fence / SIGKILL 子进程恢复 / 320 并发随机订单全量对账 0 差异 / HTTP seam 401 / 幂等 / 越权 / 调整审计 / 费用示例 / 日终收盘 / WS 快照增量 / 多日 T+1 / 完整赛季快进 / 结算幂等与失败 / 同 shard 多市场隔离 / AI 边界注资与退休 / AI 成交对账）；真 PG 多进程演练（5 独立进程、SIGKILL engine / settler / API 恢复、远程收盘对账 0 差异、`-race`；AI 角色进程重启幂等）；Playwright 真实浏览器交易 / 流水核对通过。S1 验收记录见私有 `docs/private/Pn-n/P6-Sm/P6-S1-验收.md`。

- 正式契约：[`docs/specs/P6-Sm.md`](../docs/specs/P6-Sm.md)（v5.18）；需求：[`docs/PRD.md`](../docs/PRD.md) §2.5
- 阶段：S0（契约与金向量）→ S1 单市场正确性闭环（本地）→ S2 AI / 策略 / 赛季 / 监控（✅ S2a–S2e 全部完成）→ S3 单机 8C16G 基准（✅ S3a / S3b 场景 1 / S3c 混合场景 / S3d 容量定档完成）→ S4 两台 8C16G 双机 + 可选完整 DB HA（🔄 S4a 多实例控制面与角色租约完成；S4b–S4e 待启动；级别 C 本轮不纳入）→ S5 压测长稳收口
- 前置：P5 必要基础能力（Go 基础服务、鉴权、数据库迁移、基础可观测性、可靠事件处理）；不要求 P5 全部完成。S1d 在市场模块内落地最小 Go HTTP 基础 / 鉴权 / 迁移 / 基础可观测；可靠事件处理暂由 PG 命令表 + 清算任务承担，NATS / outbox 后续接入

## 目录（S0 骨架 + S1a–S1e + S2a–S2e）

| 路径 | 用途 |
|---|---|
| `cmd/market-core/` | 多角色入口：`api`（HTTP / WS 服务、启动迁移、默认 `LocalWorker` 单进程便捷 / `MARKET_LOCAL_WORKER=0` 远程等待 controller）、`engine` / `settler` / `controller` / `reconciler` / `ai` / `surveillance` / `strategy` 已实现为本地多进程角色（`internal/roleproc`） |
| `internal/golden/` | 读取 `backend/tests/fixtures/p6_market_golden.json` 的金向量契约与结构校验（Go / Python 对拍） |
| `internal/ai/` | S2b 纯 Go AI 规则包（零 LLM / 无 DB / 无网络 import 断言）：六风格 × 五身份、指标、SHA-256 确定性种子 + splitmix64、做市双边报价 / 库存偏斜 / 撤单替换、配置校验与 S2e 冻结档 `ai_constraints_v1`（`testdata/ai_constraints_v1.json` 样例）、`Plan` 纯函数 |
| `internal/domain/` | S1a 领域内核：费用（订单级累计口径）/ 涨跌停 / 整手 / T+1 / 订单状态机（25 条合法转移）/ 收益 / AI 标签 / 复式账本 / 预留 / 批次 / FIFO 结算 / 卖单费用兜底 / 调整 + 金向量与不变量测试 |
| `internal/engine/` | S1b 撮合内核与确定性引擎：价格时间优先订单簿、开盘 / 收盘集合竞价（`ComputeAuctionPrice`）、`cancel_passive` 自成交防范、市价转 IOC / 停牌恢复 / 日终过期、命令级日志 seq、确定性快照 / `state_hash` / 重放、同进程账本预留 / 清算任务集成 + S2a `NEW_DAY` 跨日重置 / 属性 / 随机不变量 / 对账测试 |
| `internal/marketpg/` | S1c 持久化与引擎恢复（内嵌迁移执行器、PG 准入 / 撤单 / 阶段 / 停牌事务、`EngineHost`、`Settler`、`Reconciler` I1–I14、调整 / 投影重建 / 审计、基础 `Surveillance`）+ S1d 读模型与赛季骨架 + S2a 多日生命周期（`AdvanceTradingDay` / T+1 解锁 / 日终 `turnover`·`win_rate`·`sharpe` / `SettleSeason` 报告 + 排行榜快照 + hash / `ArchiveSeason` / `StepTradingClock` / 已结算榜单读快照）+ S2b AI 人群（`Get/PutAIPopulation`、`ListAIParticipants`、边界生效注资 / 初始库存 / 退休、`AIPublicView`、`AIRunner`）+ S2c 准入前风险限额（`RiskLimits` / `rules.risk_limits` / `REJECT_RISK_LIMIT`）、扩展 `Surveillance`（`rules.surveillance` / `POSITION_LIMIT` / `PARTICIPATION_LIMIT` / `ORDER_RATE` / 自动暂停）、`PauseAccount` / `ResumeAccount` + S2d `StrategyRunner` / `HTTPStrategyClient`（`strategy_runs` 每日幂等 / 信号映射 / 失败记录）+ S2e `ListStrategyBindings` / 归档报告可读 / 榜单 `owner_type` 过滤（HTTP 层）+ 校准测试 `calibration_test.go`（`MARKET_CALIBRATION=1` 才运行）、`LocalWorker`、策略绑定校验、`Migrate` advisory lock 并发启动修复 + 真 PG 集成 / 并发 / 子进程恢复测试 |
| `internal/roleproc/` | 本地多进程角色：`api`（远程收盘等待 controller）、`engine`（pending 分片 lease 轮询 + 快照 / 日志恢复）、`settler`（清算排空）、`ai`（S2b：轮询 `continuous` 阶段活跃 AI 市场，`MARKET_AI_ID` / `MARKET_AI_POLL_MS` 默认 500ms）、`surveillance`（S2c：轮询 `preopen/trading` 市场执行 `Surveillance.Run`，`MARKET_SURVEILLANCE_ID` / `MARKET_SURVEILLANCE_INTERVAL_MS` 默认 5000ms）、`strategy`（S2d：轮询活跃策略绑定并经 `MARKET_STRATEGY_ENDPOINT` 调 Python 决策端点，`MARKET_INTERNAL_TOKEN` / `MARKET_STRATEGY_ID` / `MARKET_STRATEGY_POLL_MS` 默认 500ms / `MARKET_STRATEGY_TIMEOUT_MS` 默认 30000）、`controller`（closed + 队列清空 / 缺 daily 对账恢复时幂等定稿；轮询 `rules.clock` 压缩时钟）、`reconciler`（周期对账）；环境变量 `MARKET_ENGINE_ID` / `MARKET_LEASE_TTL_MS` / `MARKET_SNAPSHOT_EVERY` / `MARKET_SETTLER_ID` / `MARKET_CONTROLLER_ID` / `MARKET_RECONCILER_ID` / `MARKET_RECONCILE_INTERVAL_MS` / `MARKET_LOCAL_WORKER` / `MARKET_CLOSE_WAIT_MS`；本地多进程故障演练测试 `multiproc_test.go`、AI / 监控 / 策略角色测试 `ai_test.go` / `surveillance_test.go` / `strategy_test.go`；**S4a**：`settler` 为分 shard 租约模式（`marketpg.LeasedSettler`，事务内 fencing + 保序）、`controller` / `ai` / `surveillance` / `strategy` / `reconciler` 经 `market.role_leases` 选主（`singletonLease` 心跳续租 / 失主退位；`MARKET_ROLE_LEASE_TTL_MS` 默认 10000）、`openPool` 启动重试、reconciler 跳过 pending `engine_commands` / `settlement_tasks` 市场；测试 `lease_test.go` / `openpool_retry_test.go`、`multiproc_test.go` 增短租约 TTL |
| `internal/httpapi/` | S1d HTTP / WS 服务：`qs_session` JWT（cookie 或 Bearer）与 `public.users` 角色鉴权、§6.2 登录用户端点（S2e 增 `GET .../me/strategy-bindings`、榜单 `owner_type` 过滤、归档报告读取）、S1d/S2a/S2b/S2c 管理端点（含 `next-day` / `settle` / `archive` / `ai-population` GET·PUT / `ai-participants` / `surveillance/{account_id}/pause|resume`）、request_id / JSON 日志 / CORS / `/healthz` `/readyz` `/metrics`、WebSocket 频道（`book/trades/bars.1m/market.status/private.orders/private.account`）快照 + 单调 seq + 增量 / `resync_required` + 真 PG HTTP seam / WS 测试；**S4a**：DB 不可用统一 503 `DB_UNAVAILABLE`（业务 / 鉴权 / WS 升级，`/readyz` 503）+ `market_http_db_unavailable_total`、管理员只读 `GET /api/v1/admin/market/role-leases` |
| `scripts/` | 可复现脚本：`calibrate_ai.sh`（S2e AI 校准矩阵，输出私有 `logs/ai-calibration.json`；本地受控模拟，不作容量定档）；`bench/run_smoke.sh`（S3a 本地冒烟，非容量结论） |
| `cmd/market-bench/`、`internal/bench/` | S3a 基准工具：`seed` / `load http` / `load ws` / `micro` / `replay` / `monitor` / `summarize` / `cleanup`；本地冒烟写私有 `baseline/s3-smoke-<ts>/`；不声称容量定档 |
| `migrations/` | `market` schema 版本化迁移（goose 兼容格式）：`00001` 建 schema、`00002` 完整表结构、`00003` S2a 复合键 / 时钟 / 解锁 / 盈亏列、`00004` S2b AI 应用版本 / 决策序号状态、`00005` S2c `surveillance_daily.max_symbol_position_ratio`、`00006` S2d `strategy_runs`、`00007` S4a `role_leases`；`embed.go` 供 Go 内嵌执行 |
| `docker-compose.s0.yml` | 本地 PG + Redis + NATS 单节点骨架（独立文件，不改变仓库默认 compose；NATS 镜像 digest 未钉，S4 接 NATS 时处理） |
| `ci/go.yml` | CI Go job 草案（不在现有 workflow 中启用；接入前评估） |
| `docs/report-template.md` | S3 / S4 基准与故障演练报告模板（机器数量 / 节点角色 / 网络 / DB 部署 / 故障场景 / RTO / RPO） |
| `scripts/bench/`、`scripts/drill/` | `bench/`：S3a 工具说明与本地冒烟 `run_smoke.sh`；`bench/cloud/`：S3b 云 8C16G 场景 1 + S3c 混合场景编排脚本（`docker-compose.bench.yml` / `run_matrix.py` / `background_load.py` / `mixed_monitor.py` / `README.md`）；`drill/` S4 故障脚本后续落此；S3b/S3c 结果非最终容量定档 |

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
- `market-core api` 默认带进程内 `LocalWorker`（单机单进程，方便本地开发 / S1d 演示）。多进程模式设置 `MARKET_LOCAL_WORKER=0` 后分别启动五个角色（共享同一 PG，`MARKET_*_POLL_MS` 可调；`MARKET_HTTP_ADDR=127.0.0.1:0` 可让 API 绑定动态端口并在 stdout 输出 `READY api http://…`）：

```bash
# 同一组历史 / 连接环境变量下，分别起五个独立进程（示例：同一台机器）
MARKET_LOCAL_WORKER=0 market-core api
MARKET_ENGINE_ID=engine-1 MARKET_LEASE_TTL_MS=5000 market-core engine
MARKET_SETTLER_ID=settler-1 market-core settler
MARKET_CONTROLLER_ID=controller-1 market-core controller
MARKET_RECONCILER_ID=reconciler-1 MARKET_RECONCILE_INTERVAL_MS=30000 market-core reconciler
MARKET_AI_ID=ai-1 MARKET_AI_POLL_MS=500 market-core ai
MARKET_SURVEILLANCE_ID=surv-1 MARKET_SURVEILLANCE_INTERVAL_MS=5000 market-core surveillance
MARKET_STRATEGY_ENDPOINT=http://127.0.0.1:8000/internal/market/strategy-decision MARKET_STRATEGY_POLL_MS=500 market-core strategy
```

- 远程模式 API 的日终收盘（`POST .../close`）只入队关闭 / 过期命令并等待 `controller` 在引擎与清算队列清空后幂等定稿（`MARKET_CLOSE_WAIT_MS` 默认 10s；超时 503 `CLOSE_PENDING`，可重试）；`engine` 进程被 SIGKILL 后由 lease 过期 + 快照 / 日志尾恢复接管，`settler` 被 SIGKILL 后未完成清算任务幂等重放，`api` 重启后从 PG 读回已提交状态。
- **本地单进程 / 本地多进程都不是多机 HA**；多机部署 / 完整 DB HA 在 S4 按级别 B / C 分级验证。
- 已知边界：S1 遗留的 shard 主键冲突与 PG 侧 T+1 解锁已在 S2a 解决（`00003_market_s2a.sql` + `next-day` / `UNLOCK_T1`）；S2b AI Runner 角色（`continuous` 阶段决策；S4a 起经 role lease 单 leader 运行，多实例分片留后续），参数已由 S2e 校准冻结为 `ai_constraints_v1`（`market/scripts/calibrate_ai.sh`、`internal/ai/testdata/ai_constraints_v1.json`、私有 `P6-S2-AI校准.md`；本地受控模拟，不预设 AI 数量、不作容量定档）；S2e 前端 `/market` 工作台含终端 + 日 K 线 / 净值曲线、排行榜、赛季报告、历史赛季、策略绑定、参与者（`frontend/scripts/capture-s2e.mjs` 生产构建核验）；一次性减员默认 `retired` 保留持仓，逐步清仓留扩展点；S2c 硬约束 / 告警阈值来自 `rules.risk_limits` / `rules.surveillance` 与 AI config（缺省不启用硬约束，保留默认监控阈值）；参与率为当日累计口径；暂停 / 恢复不改账本 / 持仓 / 成交；`surveillance` 周期角色（S4a 起 role lease 单 leader）；S2d 策略运行器在首个可交易阶段（`opening_auction` / `continuous`）每日每绑定一次，数据严格用 `< trade_date` 日线（`pre_open` 仅决策时点语义），需配置 `MARKET_STRATEGY_ENDPOINT` 指向 Python 后端 `/internal/market/strategy-decision`（内部 token `MARKET_INTERNAL_TOKEN` / 回环）；`strategy` 角色（S4a 起 role lease 单 leader）；WS 仍为进程内轮询 PG，无 NATS 扇出 / outbox（S4b）；压缩时钟仅本地可选；本地单机 / 多进程均不是多机 HA。S3a 起 `market-bench` 为基准工具（`market/scripts/bench/README.md`）；S3b 云 8C16G 场景 1 结果（单机独立、非最终定档）：4 shard × 4 engine + `MARKET_ENGINE_SHARDS` / `MARKET_SETTLER_SHARDS` 分组亲和（未设保持原行为；settler 同 shard 必须单进程保序）、`MARKET_SNAPSHOT_EVERY=5000`、engine 租约续租修复；`MARKET_DB_MAX_CONNS` / `MARKET_DB_MIN_CONNS` 可选配置各角色 pgxpool（缺省保持 pgx 默认）；已知限制：WS 500/1000×10 频道 fanout 1.44/1.69s、AI Runner 单进程有效周期 0.15–2.15Hz、auction O(N) 扫描（100k 1,882 orders/s，1M 未取得读数）；S3c 混合场景完成（SPEC v5.16：同机现有 QuantSage CPU-only RAG / 回测 / API 固定轻背景负载，同 PG 实例分库、不启动前端；背景单独 host CPU avg 97.2%、rerank p50 8.07 s；混合下 rate r360 已 fail（engine 572.6 ms / cancel 546.4 ms）→ C_order <360 命令/s，r600/r800 8.3/12.6 s；settlement cancel30 fail（settle p95 4.88 s、74.9 trades/s，-50.7%）；human c25 严格 pass 无 20% 余量、c50 fail；E2E AI 5 档全 pass 但 Runner cycles 降 25–67%；30 分钟混合长稳 human c25 全 SLO pass / 0 error / 31,128 trades 全 settled / 对账 0 差异；原始结果私有 `baseline/s3c-env-20261226-1130/`、报告私有 `P6-S3c-混合场景.md`），S3d 容量定档已完成（SPEC v5.17，用户 2026-12-26 确认：独立 `C_order=600` / `C_settle=151.78` / human c25 / `s3-standalone-v1` 110 AI；混合 `C_order=300` / `C_settle=61.16` / human c10 / 默认推荐 `s3-same-host-v1` 55 AI；SLO 数值阈值不变 + 适用口径；`ai_constraints_v1` 参数不改、不写死默认），S4 进行中（S4a 多实例控制面与角色租约已完成：`role_leases` 选主（controller / ai / surveillance / strategy / reconciler）、settler 分 shard 租约 + 事务内 fencing、`MARKET_ROLE_LEASE_TTL_MS`、`openPool` 启动重试、API DB 不可用 503 `DB_UNAVAILABLE` + `market_http_db_unavailable_total`、对账 break 自动暂停 + `MARKET_PAUSED` 系统审计、`on_demand` / `startup` 在途清算不误报、`GET /api/v1/admin/market/role-leases`；S4b outbox / NATS / WS 多实例与 S4c–S4e 待启动；仍为本地多进程 / 真 PG 验证，不是多机 HA）。
- S2c 管理端点（管理员，审计）：`POST .../markets/{id}/surveillance/{account_id}/pause`（body 可选 `{"reason"}`；冻结账户 / AI paused + 撤未成交 + 审计 `ACCOUNT_PAUSED`，已冻结幂等，`retired` 409）、`POST .../surveillance/{account_id}/resume`（恢复 active + 审计 `ACCOUNT_RESUMED`，已 active 幂等）；`surveillance` GET 返回扩展指标（含 `max_symbol_position_ratio`）与 `action_taken`（`warn` / `reject` / `pause`）。
- S2a 管理端点（管理员，审计）：`POST .../markets/{id}/next-day`（次日推进 / T+1 解锁 / `NEW_DAY` / 幂等重放）、`POST .../markets/{id}/settle`（`season_close` 全量对账 → 不可变报告 + 排行榜快照 + `report_hash` → `settled`；失败 409 `SEASON_SETTLEMENT_FAILED`）、`POST .../markets/{id}/archive`（`settled → archived`）。已结算 / 已归档市场的 `leaderboard` 读最终快照；`me/seasons` 增 `settlement_id`；已结算 / 已归档拒绝调整请求。
- S2b 管理端点（管理员）：`GET/PUT .../markets/{id}/ai-population`（targets `{identity, style, count, config?}`；PUT 带 `version` 乐观锁，冲突 409 `AI_POPULATION_CONFLICT`；写审计；在 `OpenMarket` / `AdvanceTradingDay` 边界生效——新增经 `genesis_funding` 注资、做市商经 `initial_allocation` 发初始库存并建可卖批次，减少 `retired` 撤未成交并保留资金持仓）、`GET .../markets/{id}/ai-participants`（管理员可看 seed / config；普通用户 `participants` 不泄露）。
- 未设置 `MARKET_TEST_DATABASE_URL` 时真 PG 测试自动跳过；设置后每个测试创建临时数据库、执行迁移并在结束时删除。

> 金向量唯一权威在 `backend/tests/fixtures/p6_market_golden.json`；Go 测试读取该文件，不复制第二份。
> 当前已有 Go HTTP / WS 服务 + 本地多进程角色 + PostgreSQL `market` schema + 前端 `/market` 最小交易终端；S2 起接 AI / 策略运行 / 赛季结算 / 监控，多机部署 / 完整 DB HA 在 S4 评估；「对账 0 差异」为硬门禁。
