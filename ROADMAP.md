# QuantSage Roadmap

> **当前状态（截至 2026-12-26）**：P1-Tn / P2-Mn / P3-En / P4-Sn 的开发工作包全部交付（`m-p1` / `m-p2` / `m-p3` / `m-p4`）；**P6-Sm 多人机共享模拟金融市场 S0 与 S1（S1a–S1e）已完成，S2 已完成（S2a 多交易日推进 + 赛季结算 + 绩效 + 多赛季隔离、S2b AI Runner + 动态人群配置、S2c Surveillance 扩展 + 准入前约束 + 暂停恢复、S2d 已回测日线策略 `pre_open` 决策运行器、S2e AI 校准 `ai_constraints_v1` + 前端工作台 + S2 验收），S3 已完成：S3a 基准工具与测量契约、S3b 云 8C16G 单机场景 1 独立基准、S3c 同机现有 QuantSage CPU-only 栈混合负载场景 2、S3d 容量定档 / SLO 修订 / 推荐配置（独立 C_order 600 / C_settle 151.78 / 推荐 110 AI；混合 C_order 300 / C_settle 61.16 / 默认推荐 55 AI；SLO 数值不变 + 适用口径；用户 2026-12-26 确认）、S4 进行中（S4a 多实例控制面与角色租约已完成；S4b outbox + NATS 扇出 + WS 多实例已完成；S4c 双机部署 + LB 接入已完成（云上双机 + CLB 冒烟、对账 0 差异、备份校验、环境基线通过）；S4d–S4e 待启动；两台 8C16G 已就绪，级别 C 本轮不纳入）**（SPEC v5.20；前置：P5 必要基础能力：Go 基础服务、鉴权、数据库迁移、基础可观测性、可靠事件处理）。范围冻结暂缓。
>
> 本文只回答「做到哪了、还剩什么」。功能定义与验收见 [PRD](docs/PRD.md)，技术契约与逐项读数见 [SPEC](docs/specs/)，里程碑交付见 [CHANGELOG](CHANGELOG.md)。

## 1. 阶段状态

| 阶段 | 状态 | 出口 |
|---|---|---|
| P1-Tn Test | ✅ 已交付 | 双闭环 demo；前视偏差两口径可量化 |
| P2-Mn MVP | ✅ 已交付 | 写策略 → 回测 → 模拟 → 复盘 |
| P3-En Enterprise | ✅ 已交付 | 故障注入通过；对外 MCP 可调 |
| P4-Sn S1–S6 | ✅ 已交付 | 单机压测、故障演练、备份恢复 |
| P4-Sn S7–S9 | ✅ 已交付 | worker 池、可观测性与缓存、数据层热点 |
| P6-Sm S0 | ✅ 已完成 | 契约与金向量：SPEC v5.1、73 条金向量、测试 seam / I1–I14 映射、Go / 迁移 / compose / CI / 报告模板骨架 |
| P6-Sm S1 | ✅ 已完成（2026-12-24） | 单市场正确性闭环（本地）：S1a 领域内核 ✅（73→77 条金向量 Go 对拍 + 账本不变量测试）；S1b 撮合内核 / 确定性引擎 ✅（连续订单簿 / 集合竞价 / 自成交 / 市价 IOC / 日志快照重放 / 12,000+ 随机命令对账 0 差异）；S1c 持久化与引擎恢复 ✅（完整 `market` schema 迁移、PG 准入 / 撤单、EngineHost journal/快照/lease fencing/恢复、幂等 Settler、Reconciler I1–I14、调整 / 投影重建 / 审计、基础 Surveillance；真 PG 并发 / SIGKILL 子进程恢复 / 对账 0 差异）；S1d API / 鉴权 / WS / 赛季骨架 ✅（`market/internal/httpapi` 登录鉴权 / REST / WS 快照 + seq + 增量 / 赛季创建开盘收盘 / 调整与投影重建审计 / 基础可观测；真 PG seam 测试）；S1e 最小前端交易终端 `/market` + 本地多进程角色（api / engine / settler / controller / reconciler）+ 故障演练（SIGKILL engine / settler / API 恢复、远程收盘对账 0 差异）+ Playwright 浏览器买卖 / 流水核对 ✅；S1 验收记录见私有 `P6-S1-验收.md` |
| P6-Sm S2a | ✅ 已完成（2026-12-24） | 多交易日推进 + 赛季闭环：迁移 `00003_market_s2a.sql`（复合键 / `phase_started_at` / `unlocked_qty` / `trades.sell_realized_pnl` / `NEW_DAY`）；引擎 `NEW_DAY`；`AdvanceTradingDay` + T+1 解锁 + `next-day`；日终 `turnover` / `win_rate` / `sharpe`；`settle` 赛季专项对账 + 不可变报告 + 排行榜快照 + 规范 JSON hash；`archive`；已结算榜单读快照 / `me/seasons` 增 `settlement_id`；Controller 可选 `rules.clock`；真 PG 全量测试（多日 / 赛季快进 / 结算幂等与失败 / 同 shard 多市场隔离 / 随机并发死锁修复）+ `-race` 通过；SPEC v5.7 |
| P6-Sm S2b | ✅ 已完成（2026-12-24） | AI Runner + 动态人群配置：迁移 `00004_market_s2b.sql`（`applied_version/applied_at`、`ai_runner_state`）；`internal/ai` 纯规则包（六风格 × 五身份 / 指标 / SHA-256 种子 + splitmix64 / 做市双边报价·库存偏斜·撤单替换 / `s2b-baseline` 配置 / 零 LLM 无 DB 无网络断言）；`GET/PUT .../ai-population` 乐观锁 + 审计、`GET .../ai-participants` 管理员；`OpenMarket` / `AdvanceTradingDay` 边界生效（`genesis_funding` 注资 + 做市商 `initial_allocation` + 退休保留资金持仓 + 稳定编号）；`AIPublicView` 公开数据隔离；`AIRunner` + `market-core ai` 角色（`continuous` / `decision_seq` / 确定性 `client_order_id` / 统一准入费率清算）；真 PG 测试 + 角色进程重启幂等 + `-race` 通过；SPEC v5.8 |
| P6-Sm S2c | ✅ 已完成（2026-12-24） | 准入前约束 + Surveillance 扩展 + 暂停恢复：迁移 `00005_market_s2c.sql`（`surveillance_daily.max_symbol_position_ratio`）；`rules.risk_limits` default / by_risk_tier + AI config 取更严格值；`REJECT_RISK_LIMIT` + `RISK_REJECT` detail + `RISK_LIMIT_REJECT` 告警（单笔金额 / 数量、买单持仓 / 流通盘、当日参与率，只读校验不写账本）；`rules.surveillance` 阈值 + `POSITION_LIMIT` / `PARTICIPATION_LIMIT` / `ORDER_RATE` 告警 + `pause_on_breach` 自动暂停；`PauseAccount` / `ResumeAccount` + HTTP `surveillance/{account_id}/pause|resume`（`frozen` / AI `paused`、撤未成交、保留持仓资金、审计、`retired` 409）；`market-core surveillance` 周期角色；D14 注入 / HTTP / 角色子进程 / 真 PG + `-race` 通过；SPEC v5.9 |
| P6-Sm S2d | ✅ 已完成（2026-12-24） | 已回测日线策略 `pre_open` 决策运行器：迁移 `00006_market_s2d.sql`（`strategy_runs` 每日每绑定唯一 / 信号映射结果 / 失败记录）；Python `POST /internal/market/strategy-decision`（内部 token / 回环；PIT 历史日线 `< anchor_date` qfq 前收缩放 + 市场模拟日线 `< decision_date` 合并 / lookback；沙箱 `kind="signals"` 状态化回放仅取最后一根信号；错误信封）；Go `StrategyRunner` + `market-core strategy` 角色（首个可交易阶段每日一次、claim / 陈旧重claim、版本参数叠加绑定参数、标的来自回测 `request.symbol`、BUY 按 `min(可用现金, 权益/N)` 整手 + `BuyReserveCents` 约束限价 IOC 涨停价、SELL 只卖可卖批次限价 IOC 跌停价、订单 `origin=strategy` 落策略字段、业务拒绝记录、失败隔离、版本撤销）；Python / 真 PG / 角色子进程 / `-race` 通过；SPEC v5.10 |
| P6-Sm S2e | ✅ 已完成（2026-12-24） | AI 校准 + 前端工作台 + S2 验收：`internal/ai` 冻结 `ai_constraints_v1`（`market/scripts/calibrate_ai.sh` 4 场景确定性矩阵 / 冻结样例 / 校准报告；候选资金 top1 17.44%、最大偏离 340 bps、价差 101–112 bps、零拒单、告警 30、对账 0 差异）；API 补 `GET me/strategy-bindings`、榜单 `owner_type` 过滤、归档报告可读、回测 `strategy_id`/`strategy_version`；前端 `/market` 工作台（终端 + 日 K 线 / 净值曲线与表格孪生、排行榜、赛季报告、历史赛季、策略绑定 + 回测并排对比、参与者）；Playwright 生产构建 25/25 + 0 console/page error；SPEC v5.11；验收记录 `P6-S2-验收.md` |
| P6-Sm S3a | ✅ 已完成（2026-12-26） | 基准工具与测量契约：`market/cmd/market-bench`（`seed` / `load http` / `load ws` / `micro` / `replay` / `monitor` / `summarize` / `cleanup`）、`market/internal/bench` 单元 + 真 PG 测试、`MARKET_DB_MAX_CONNS` / `MARKET_DB_MIN_CONNS`、`market/scripts/bench/run_smoke.sh` 本地冒烟（对账 0 差异；标注 local smoke / not capacity）；SPEC v5.12；详见私有 `P6-S3.md` |
| P6-Sm S3b | ✅ 已完成（2026-12-26） | 云 8C16G 单机场景 1 独立基准：4 shard × 4 engine + 4 shard 亲和 settler（`MARKET_ENGINE_SHARDS` / `MARKET_SETTLER_SHARDS`）、engine 租约续租修复、`seed --seed-shares` / `load http --buy-ratio`；微基准 308k–343k orders/s；replay 1M PG LoadEngine 3.6s；矩阵+30 分钟长稳全档对账 0 差异；`C_order≈600` 命令/s、`C_intake≈1,210` req/s（分散）/845（同账户）、`C_settle≈152` trades/s（安全档 60%）；真人安全档 c25；同 leader 重启 ≈229ms / 新 leader 接管 ≈10.03s；WS 500/1000×10 频道与 AI Runner 单进程有效周期为已知限制；SPEC v5.14；报告私有 `P6-S3b-场景1.md`、脚本 `market/scripts/bench/cloud/` |
| P6-Sm S3c | ✅ 已完成（2026-12-26） | 混合场景 2：同一台 8C16G + 同 PG 实例分库 + 现有 QuantSage CPU-only 栈（API 1 worker / RAG 真模型 / Qdrant 全量 `cn_events_v1` / 回测 worker；不启动前端）；固定背景基线（host CPU avg 97.2%、rerank p50 8.07 s、embed p50 225 ms、API read p99 42.9 ms）；混合矩阵：rate r360 已 fail（engine 572.6 ms / cancel 546.4 ms）→ C_order <360 命令/s，r600/r800 8.3/12.6 s；cancel30 settle p95 4.88 s / 74.9 trades/s（-50.7%）fail；human c25 严格 pass 无 20% 余量、c50 fail；E2E AI 5 档全 pass 但 Runner cycles 降 25–67%；30 分钟混合长稳 human c25 全 SLO pass / 0 error / 31,128 trades 全 settled / 对账 0 差异；全档对账 passed / 0 breaks；SPEC v5.16；报告私有 `P6-S3c-混合场景.md`、结果 `baseline/s3c-env-20261226-1130/` |
| P6-Sm S3d | ✅ 已完成（2026-12-26） | 容量报告 + SLO 修订 + 推荐配置（用户确认）：独立 C_order 600 / C_settle 151.78 / human c25 / `N_ai_max=192.58` → `s3-standalone-v1` 110 AI（11×10，0.571）；混合 C_order 300 / C_settle 61.16 / human c10 / `N_ai_max=84.61` → **默认推荐 `s3-same-host-v1` 55 AI（11×5，0.650）**；SLO 数值不变 + 适用口径（WS 目标负载、混合 CPU 无 20% 余量、内存 WAL 磁盘、RTO、背景传输错误单列）；S3d 补充诊断（mixed-rate-lower r100–r300 / mixed-settlement-ladder rate100–250 / mixed-human c10 / kept ai100 成交统计）全档对账 passed / 0 breaks；SPEC v5.17；私有 `P6-S3-容量报告.md`、`P6-S3-验收.md`、`P6-S3-ai-population-recommendations.json` |
| P6-Sm S4a | ✅ 已完成（2026-12-26） | 多实例控制面与角色租约：迁移 `00007_market_s4_roles.sql`（`role_leases`）；Controller / AI / Surveillance / Strategy / Reconciler 租约选主；Settler 分 shard 租约 + 事务内 fencing；`openPool` 启动重试（`MARKET_ROLE_LEASE_TTL_MS` 默认 10000）；API DB 不可用 503 `DB_UNAVAILABLE`（含鉴权 / WS）+ `market_http_db_unavailable_total`；对账 break 自动暂停（`MARKET_PAUSED` 系统审计）+ `on_demand` / `startup` 在途清算不误报；`GET /api/v1/admin/market/role-leases`；真 PG 全量 / 多进程接管 / `-race` 通过；SPEC v5.18；详见私有 `P6-S4.md` |
| P6-Sm S4b | ✅ 已完成（2026-12-26） | 事务 outbox + NATS JetStream 扇出 + WS 多实例：迁移 `00008_market_s4_outbox.sql`（`outbox_events` / `ws_channel_state` / `ws_messages` / `ws_channel_interests`）；业务事务 outbox 写入（引擎 / 准入 / 撤单 / 清算 / 生命周期 / 账户 / 调整 / 重建）+ 5s 安全 sweep；共享 `wsstate`；`market-core relay`（`role_leases` ws_relay 单 leader、JetStream `MARKET_WS`、per-channel seq、`ws_messages` 发布 outbox / 历史、`prepare` / `resync` 控制请求、换主 `resync_all`）；API NATS 模式（`MARKET_NATS_URL` 开关、本地模式保留、durable consumer、interest 心跳、`initializing` 缓冲 / seq 去重、`PUSH_UNAVAILABLE`）；`market-bench load ws` 重连 / 跨实例参数与 `reconnect` 统计；真 PG + 真 NATS 集成（双 API 跨实例 replay / resync / 私有隔离、NATS 停启交易清算对账继续 + outbox 补发、双 relay 换主、`history_expired` / `history_unavailable`、bench 重连）与 `-race` 通过；NATS 镜像 pin digest；SPEC v5.19；详见私有 `P6-S4.md` |
| P6-Sm S4c | ✅ 已完成（2026-12-26） | 双机部署 + LB / VIP 接入：SPEC v5.20 §5.15（Node A PG 单主 / NATS / Redis 私网，两节点 API·WS NATS 模式 / Engine 每节点 2 候选 / 动态 shard 租约 Settler / 控制面与 Relay 候选；阿里云传统型 CLB 公网 HTTP → 双后端 `:8090`、健康检查 `HEAD /readyz`、WebSocket；端口最小暴露；云机 `/opt/quantsage/s4/` + 0600 env；`market/scripts/drill/s4/` 部署 / 启停 / 冒烟 / 备份 / 环境采集脚本）；云上冒烟全绿：两节点直连 + CLB `/readyz` 200、经 CLB `load http` 3,625/0 error、`load ws` delta 2,117/resync 0/errors 0、两节点指标增量 1,817/1,814、engine 4 shard leader（pending 0）、settler 动态租约观测、close/settle 幂等、`summarize --reconcile` 0 breaks、backup 5,197,131B schema v8 校验、环境基线 `baseline/s4c-env-20261226T152215Z/` 与 `baseline/s4c-smoke-20261226T151727Z/`；联调修复 `/healthz` `/readyz` HEAD 兼容 + reconciler 30s 间隔保持租约心跳 + bootstrap 原子替换二进制；Node A 现有 app 栈停止并记录；Go 真 PG + 真 NATS 全量 / `-race` 通过；详见私有 `P6-S4.md` §13 |
| P6-Sm S4d–S4e / S5 | ⏳ 待启动 / 进行中 | S4d 级别 B 故障演练（D1–D14、降级容量；S4d 前重新 seed 新库）→ S4e 报告与收口（级别 C 本轮不纳入）→ S5 长稳压测收口 |

**P4-Sn 定位**：经过压测与故障演练验证的**单机工程化方案**，不是生产级高可用 / SLA。

**P6-Sm 定位**：单一全局市场 + 固定 8 周赛季的多人机共享模拟市场；真人与零 LLM 成本 AI 共享订单簿 / 撮合，复式账本 + 异步幂等清算 + 对账，AI 两维标签与统一规则。交付按 **S0–S5 分级验证**，报告如实记录环境；**不将双机应用部署写成完整 HA，不把本地多进程写成多机 HA，不预设参与人数 / 固定 AI 数量**。功能与验收见 [PRD §2.5](docs/PRD.md#25-p6-sm--多人机共享模拟金融市场)，技术契约见 [P6-Sm SPEC](docs/specs/P6-Sm.md)。

**下一步**：P6-Sm S4 进行中（S4a 多实例控制面与角色租约、S4b outbox + NATS 扇出 + WS 多实例、S4c 双机部署 + LB 接入已完成，SPEC v5.20；两台 8C16G 云主机 + CLB 运行中，级别 C 本轮不纳入）；下一步 S4d 级别 B 故障演练 D1–D14 与降级容量（先重新 seed 新库）→ S4e 报告与收口；遗留审计剩余项按计划收口。

## 2. 关键读数（单机演练，标注日期）

| 项 | 读数 |
|---|---|
| 2w bars c=300 | **1,710 req/s / p95 280ms**（S6，2026-10-29） |
| `/health` | **11,599 req/s**（S6） |
| 20 回测 queue p95 | **503ms**（S9；S7 1,312ms，S6 2.4s） |
| RAG hybrid 交互 p95 | **0.79s**（S6；rerank c10 2.97s，8/10 降级） |
| 缓存命中率 | **99.5%**（S8 验收；L1 385 / L2 13 / miss 2） |
| 故障演练 / 备份恢复 | **8 行通过**；备份 4.6GB、恢复 **36.3s**（S6） |

> 逐项口径、before/after 与原始证据见 [P4-Sn SPEC §13](docs/specs/P4-Sn.md#13-变更记录) 与 `docs/private/Pn-n/P4-Sn/baseline/`（私有，不入库）。
>
> **P6-Sm**：S0 仅契约与金向量，尚无性能 / HA 读数；S3 出单机 8C16G 独立 + 混合负载读数，S4 出双机演练读数，均需带环境、机器数量、节点角色与日期口径。

## 3. 剩余事项

- **P6-Sm S0（已完成，2026-12-24）**：SPEC v5.1；金向量 73 条（`backend/tests/fixtures/p6_market_golden.json`，Python 参考测试 + Go 读取测试通过）；I1–I14 seam 映射；`market/` Go / 迁移 / compose / CI 草案 / 报告模板骨架；S0 验收记录在 `docs/private/Pn-n/P6-Sm/P6-S0.md`。
- **P6-Sm S1（已完成，2026-12-24）**：S1a–S1e 全部交付（领域内核 / 撮合内核与确定性引擎 / 持久化与引擎恢复 / API·鉴权·WS·赛季骨架 / 最小前端交易终端 + 本地多进程故障恢复）；验收记录见私有 `P6-S1-验收.md`；摘要见上表与 [P6-Sm SPEC §9.1.1](docs/specs/P6-Sm.md#911-s1-切片进展2026-12-24)。
- **P6-Sm S2（已完成，2026-12-24）**：S2a 多交易日推进 + 赛季闭环已完成（`00003_market_s2a.sql`、`NEW_DAY`、`next-day` + T+1 解锁、日终 `turnover` / `win_rate` / `sharpe`、`settle` 报告 + 排行榜快照 + 规范 JSON hash、`archive`、已结算榜单读快照、Controller 可选 `rules.clock`；真 PG 全量测试 + `-race` 通过）；S2b AI Runner + 动态人群配置已完成（`00004_market_s2b.sql`、`internal/ai` 六风格 × 五身份 / 做市 / 确定性种子 / `s2b-baseline`、`ai-population` 乐观锁 + 边界生效注资 / 初始库存 / 退休、`ai-participants`、`AIPublicView` 信息隔离、`AIRunner` + `market-core ai` 角色；真 PG + 角色重启幂等 + `-race` 通过）；S2c 准入前约束 + Surveillance 扩展 + 暂停恢复已完成（`00005_market_s2c.sql`、`rules.risk_limits` / `rules.surveillance`、`REJECT_RISK_LIMIT` + `RISK_LIMIT_REJECT`、`POSITION_LIMIT` / `PARTICIPATION_LIMIT` / `ORDER_RATE`、`pause_on_breach`、`PauseAccount` / `ResumeAccount` + HTTP、`market-core surveillance` 角色；D14 + 真 PG + `-race` 通过）；S2d 已回测日线策略 `pre_open` 决策运行器已完成（`00006_market_s2d.sql`、Python `/internal/market/strategy-decision` + 沙箱 `kind="signals"`、Go `StrategyRunner` + `market-core strategy` 角色、策略字段落库 / 失败隔离 / 幂等 claim；Python + 真 PG + 角色子进程 + `-race` 通过；详见 [P6-Sm SPEC §9.1.2](docs/specs/P6-Sm.md#912-s2-切片进展2026-12-24)）；S2e 已完成（AI 校准 `ai_constraints_v1` + 前端工作台 + S2 验收；Playwright 25/25；SPEC v5.11）；**S2 全部完成**；S4 两台 8C16G 云服务器已就绪（Node A 旧机含 PG / Redis / NATS 与 S3 栈，Node B 新机），级别 C 本轮不纳入。
- **P6-Sm S3a（已完成，2026-12-26）**：基准工具与测量契约——`market/cmd/market-bench`（seed / load http / load ws / micro / replay / monitor / summarize / cleanup）、`market/internal/bench` 单元 + 真 PG 测试、连接池环境变量 `MARKET_DB_MAX_CONNS` / `MARKET_DB_MIN_CONNS`（缺省不变）、`market/scripts/bench/run_smoke.sh` 本地冒烟（含 11 AI 夹具；对账 passed / 0 breaks；**非容量结论**）；`gofmt` / `vet` / `build`（含 Linux 交叉编译）/ 真 PG `go test ./...` / `-race ./internal/bench ./internal/roleproc` 通过；SPEC v5.12（§7.5 / §9.1.3）；原始结果在私有 `docs/private/Pn-n/P6-Sm/baseline/s3-smoke-20261226-072442/`；S3b–S3d 需一台 8C16G Linux 云主机。
- **P6-Sm S3b（已完成，2026-12-26）**：单机 8C16G 场景 1 独立基准——阿里云 cn-shanghai `ecs.c9i.2xlarge`（8C16G / 80GiB ESSD / Ubuntu 24.04.5 / PG 18.6 容器 4GB shared_buffers / 4 shard × 4 engine + 4 shard 亲和 settler；SPEC v5.14）；微基准 / 恢复矩阵、intake（c16/64/256 × same/disperse）、rate-ladder（r50–r800）、settlement（hot/uniform × 1lot/sweep）、human（c10/25/50 + 10× burst）、WS（100/500/1000 × 1/5/10）、E2E AI（50–800 AI × tick × 标的）、ai-synthetic 撤单率、recovery（同 leader 重启 ≈229ms / 新 leader 接管 ≈10.03s）、30 分钟长稳与调优控制档全部完成，全档位对账 passed / 0 breaks；`C_order≈600` 命令/s、`C_intake≈1,210` req/s（分散）/845（同账户）、`C_settle≈152` trades/s；限制：WS 500/1000×10 频道 fanout 与 AI Runner 单进程有效周期、auction O(N) 扫描（100k 1,882 orders/s；1M 未取得读数）；脚本入库 `market/scripts/bench/cloud/`，报告私有 `P6-S3b-场景1.md`；原始证据 `baseline/s3b-env-20261226-080346/`；**非最终容量定档 / 非多机 HA**。
- **P6-Sm S4a（已完成，2026-12-26）**：多实例控制面与角色租约——迁移 `00007_market_s4_roles.sql`（`role_leases`：单例角色 `controller` / `ai` / `surveillance` / `strategy` / `reconciler` 全局租约、`settler` 按 `(market, shard)` 租约；Engine 保持 `shard_leases`）；`MARKET_ROLE_LEASE_TTL_MS` 默认 10000；Settler 任务事务内 fencing（保序防重）；`openPool` 启动重试；API DB 不可用 503 `DB_UNAVAILABLE`（业务 / 鉴权 / WS）+ `market_http_db_unavailable_total`；`Reconciler` break 自动暂停（`lunch_break` + `MARKET_PAUSED` 系统审计）+ `on_demand` / `startup` 在途清算不误报 + reconciler 角色跳过 pending 市场；`GET /api/v1/admin/market/role-leases`；真 PG 全量 / 双 controller / 双 reconciler / settler 接管 / fencing / D9 / 503 / `-race` 通过；SPEC v5.18；证据私有 `baseline/s4a-local-20261226/`、`P6-S4-SPEC增量-S4a.md`、`P6-S4.md`；**仍为本地多进程验证，不是多机 HA**。
- **P6-Sm S4b（已完成，2026-12-26）**：事务 outbox + NATS JetStream 扇出 + WS 多实例——迁移 `00008_market_s4_outbox.sql`（4 表）；业务事务 outbox 写入（引擎 / 准入 / 撤单 / 清算 / 生命周期 / 账户 / 调整 / 重建）；共享 `wsstate`；`market-core relay`（`role_leases` ws_relay 单 leader、JetStream stream `MARKET_WS`、per-channel 持久 seq、`ws_messages` 发布 outbox / 历史、`prepare` / `resync` 控制请求、换主 `resync_all`）；API NATS 模式（`MARKET_NATS_URL` 可选；本地模式保留；durable consumer、interest 心跳、`initializing` 缓冲 / seq 去重、`PUSH_UNAVAILABLE`）；`market-bench load ws` 重连 / 跨实例参数与 `reconnect` 统计；`nats.go v1.53.1`；NATS 镜像 pin digest；真 PG + 真 NATS 全量 / `-race` 通过；证据私有 `baseline/s4b-local-20261226/`、`P6-S4b-design-brief.md`、`P6-S4-SPEC增量-S4b.md`；SPEC v5.19；**仍为本地 / 真 NATS 验证，不是多机 HA**。
- **前置 P5 必要基础能力**：Go 基础服务、鉴权（复用 users/JWT/角色）、数据库迁移、基础可观测性、可靠事件处理（outbox / 重试 / 幂等；NATS 可单节点起步）；不要求 P5 全部完成。
- **系统性遗留审计**：P2a/P2b 已交付；P2c 测试/运维/文档已实现并验证；剩余项见 `docs/private/audit_20261030/`。
- **全量容器化**：阻塞在 `linux/arm64` 的 CPU-only torch 方案。
- **冻结交易日历止于 2027-12-31**：2026-12-24 已升级 `exchange-calendars==4.13.4`，2027 年工作日休市日按上交所上证函〔2026〕4229号补录并重生成（3,159 个交易日）；下一年度休市安排公布后同法重生成，不用工作日近似。
- **教程数字绑定数据快照**：事件语料滚动保留（新闻约 3 个月），读者回填到的窗口起点通常晚于教程，数字不同属正常。
- **E1a 取件轮询 200ms**：单次回测端到端多约 0.2s；当前不值得为它加跨 loop 状态。

## 4. 不做与后续愿景

- **不做（P1–P4 范围）**：Redis Streams 全量改造、多进程 worker 池扩容、K8s、Qdrant 集群、Vault、Kafka / Celery、独立微服务拆分、GraphRAG、A2A 协议。
- **多机 HA 口径修订**：P1–P4 仍不做多机 HA；**P6-Sm 按分级验证**——本地单机故障恢复 / 多进程（S1）→ 两台 8C16G 云服务器双机部署与故障演练（S4）→ 完整数据库 HA / 仲裁作为可选级别 C（第三节点或托管 PostgreSQL HA）；不承诺生产级 SLA，不将双机应用部署写成完整 HA。
- **P6-Sm 首版不做**：LLM 驱动 AI；盘中实时策略 SDK / 用户自定义回调 / 任意代码执行；多房间管理 / 跨房间迁移 / 房间级运营；匿名观察者行情；管理员直接改余额 / 持仓 / 历史成交；做空 / 两融 / 期权期货 / 公司行为 / GTC / 冰山单；K8s / Kafka / 商业级 SLA。
- **后续愿景（不排期）**：多租户 / 分布式回测 / 策略市场 / 商业化（共享市场与赛季竞赛由 P6-Sm 承接，S1（S1a–S1e）与 S2 已全部完成；其余仍按触发条件评估）。触发条件（满足任一）：真实多用户流量 / 商业化诉求 / 团队扩张；角色拆分等顺延 **P4-S10 及以后**。

## 5. 范围冻结（草案，暂缓生效）

- **暂缓原因（2026-10-30）**：系统性遗留审计尚未清零，先收口问题。
- **P6-Sm 立项（2026-12-24）**：范围冻结仍暂缓；P6-Sm 已由用户拍板十项并完成 S0（SPEC v5.1），以 [PRD §2.5](docs/PRD.md#25-p6-sm--多人机共享模拟金融市场) 与 [P6-Sm SPEC](docs/specs/P6-Sm.md) 为准，逐阶段验收，不改写 P1–P4 已交付口径。
- **允许**：缺陷修复、安全加固、依赖升级、文档 / 注释订正、为修复引入的必要测试。
- **不允许**：新功能 / 新页面 / 新端点、技术栈替换、模块拆分或重写、新外部服务依赖、改变既有 API 语义或配额。
- **解冻条件**（满足任一，且需单独立项评审）：真实多用户流量、商业化诉求、团队扩张、安全漏洞修复确需架构变更。解冻后新建 `BASELINE-<日期>` 做 before/after，不修改已冻结基线。
