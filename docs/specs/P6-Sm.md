# QuantSage SPEC · P6-Sm（多人机共享模拟金融市场）

> 文档链：规划底稿（`docs/private/Pn-n/P6-Sm/P6-Sm-共享市场规划.md`，私有）→ CLAUDE.md（定稿摘要）→ PRD（v0.43）→ 本文（技术规格）→ 代码
>
> 版本 **v5.22** ｜ 2026-12-27 ｜ 状态：**S0–S1 已完成**（S1a–S1e 全部完成）；**S2 已完成（S2a 多交易日推进 + 赛季闭环 + 绩效 + 多赛季隔离；S2b AI Runner + 动态人群配置；S2c Surveillance 扩展 + 准入前约束 + 暂停恢复；S2d 已回测日线策略 `pre_open` 决策运行器；S2e AI 校准 + 前端完善 + S2 验收）**；**S3 已完成（S3a 基准工具与测量契约；S3b 云 8C16G 单机场景 1 独立基准；S3c 同机现有 QuantSage CPU-only 栈混合负载场景 2；S3d 容量定档、SLO 修订与推荐配置——用户 2026-12-26 确认）**；**S4 已完成（S4a 多实例控制面与角色租约；S4b outbox + NATS 扇出 + WS 多实例；S4c 双机部署 + LB / VIP 接入（云上双机 + CLB 冒烟、对账 0 差异、备份校验、环境基线通过）；S4d 级别 B 故障演练与降级容量（D1–D14 通过 + 降级容量短矩阵；修 relay publish 超时缺陷）；S4e 最终故障演练报告 + 验收 + 清理收口（报告按模板、级别 C 单列未开展、50 临时库 / 20 角色 / 3 容器已清理、云资源留用户控制台停止 / 释放）；SPEC v5.22；级别 C 本轮不纳入）**。
>
> 本文覆盖 PRD §2.5 的 P6-Sm S0–S5。**前置**：不要求 P5 全部完成，但 S0/S1 启动前须具备 P5 必要基础能力：Go 基础服务、鉴权（复用 `public.users` / JWT / 角色）、`market` schema 版本化迁移、基础可观测性（Prometheus 指标 / JSON 日志 / request_id / 健康检查）、可靠事件处理（outbox / 重试 / 幂等；NATS JetStream 可先单节点）。P6 不重复造两套网关 / 总线。
>
> 本 SPEC 接受的拍板（2026-12-24，十项）：全局市场 + 按标的分片；固定 8 周赛季、中途加入区分绝对 / 归一化收益；真人统一 100 万模拟资金、AI 资金档 S2 校准；首版仅手工 + 已回测日线策略；本地单机故障恢复 / 多进程 → 两台 8C16G 云服务器双机 → 可选完整 DB HA；必测独立 + 混合负载；AI 默认数量 S3 定、展示「AI 身份·风格」、仅登录访问；高波动 AI 同规则、监控、无特权；首版单全局市场不做多房间运营；管理员只追加调整分录 + 审计、投影异常重建优先。

## 目录

| 节 | 内容 |
|---|---|
| [§1](#1-规划基线与范围) | 现状复用边界、定位、范围、非目标 |
| [§2](#2-领域模型) | 统一语言、聚合、赛季与收益口径、订单状态机、账本、AI、不变量 |
| [§3](#3-核心业务流程) | 加入、下单、撮合、撤单、清算对账、故障恢复、策略与 AI、赛季结算 |
| [§4](#4-系统架构) | 逻辑架构、组件、数据流、部署分级、一致性、安全、可观测 |
| [§5](#5-数据库设计) | `market` schema、核心表、约束、事务与锁、分区归档 |
| [§6](#6-api-设计) | 约定、登录端点、下单示例、WebSocket、管理端点 |
| [§7](#7-容量评估与-slo) | 负载模型、基准矩阵、SLO、8C16G 预算、AI 默认数量定档 |
| [§8](#8-技术选型与迁移) | 选型、P5 前置、迁移规则 |
| [§9](#9-实施计划与验收s0s5) | S0–S5 工作包、S0 清单、依赖 |
| [§10](#10-测试策略与闸门) | 单元 / 金向量 / 属性 / 集成 / 故障 / 性能 / 安全 |
| [§11](#11-已知边界与风险) | 边界、风险与反模式 |
| [§12](#12-实施级待细化项) | 不阻塞 S0 的参数与确认阶段 |
| [§13](#13-变更记录) | 版本记录 |
| [附录 A](#附录-a费用与规则金向量s0-冻结格式) | 金向量格式与示例 |
| [附录 B](#附录-b故障演练矩阵) | 本地 / 双机 / 可选完整 HA 分级矩阵 |

---

## 1. 规划基线与范围

### 1.1 现状与复用边界（2026-12-24 仓库快照）

| 现有能力 | 现状 | P6-Sm 处置 |
|---|---|---|
| 用户、JWT 会话、`users.token_version`、`role=admin` | `app/core/auth.py`、`api/auth.py`、`schema.py::users` | **复用**：Go Gateway 验签并校验版本 / 角色；市场账户挂 `users.id` |
| 策略、`strategy_versions`、静态检查、沙箱 | `app/strategy/*`、`strategies` / `strategy_versions` | **复用**：仅允许已完成回测验证的日线策略按交易日历约定时点生成信号；不做盘中回调 / 任意代码 |
| 回测记录 | `backtest_runs`（含 `strategy_id` / `strategy_version` / `task_id`） | **复用**：绑定前校验存在匹配版本的成功回测记录（§3.7） |
| A 股规则与费用 | `app/backtest/a_share_rules.py`（整手 100、板块 10/20/30%、ST、涨跌停价、T+1）、`costs.py`（佣金万 2.5 最低 5 元、卖出印花税 0.05%） | **复用口径**：Python 生成金向量；Go 以整数分重实现并对拍；共享市场不叠加固定滑点（订单簿冲击替代） |
| 交易日历、日线、名称字典 | `app/data/{calendar,bars,naming}.py` | **复用**：赛季起止、历史前收 / 指标预热、ST；新市场开始后价格由参与者订单生成 |
| 个人模拟盘 `paper_*` | 日线重放、单用户、决策 1:1 成交 | **不复用表 / 撮合**；仅借鉴 SQL 状态守卫、确定性 id、服务端文案 |
| 任务队列、幂等、outbox 思想 | `api/idempotency.py`、`tasks` 表、P5 规划 | **复用模式**；共享市场独立建表 |
| P5 必要基础能力 | 规划中（Go / NATS / outbox 未交付） | **前置最小集**见文首；S1 可先用 PG 命令表 + 本地单机 Go 服务；不重复造两套 |
| WebSocket / 多机 HA | 现有仓库无 WebSocket；P4 明确不做多机 HA | **P6 新增**；按 §4.4 分级验证 |

### 1.2 定位与目标

**定位**：让 QuantSage 形成「策略研究 → 回测验证 → 进入共享模拟市场交易 → 赛季结算 / 复盘 / 排行」的闭环。真人用户与零 LLM 成本的 AI 参与者进入**同一全局市场**，共享订单簿、撮合与流动性，交易行为相互影响。

**目标**：

1. 单全局市场 + 按 `symbol` 分片撮合；固定 8 周赛季，允许中途加入；赛季结束冻结交易、生成不可变结算报告与排行榜；新赛季新 `market_id`，历史保留支持跨赛季分析。
2. 真实金融系统的订单生命周期、复式账本、预留、清结算、对账、幂等、并发控制、故障恢复与分级 HA 演练；**资金正确性优先于吞吐**。
3. 零 LLM 成本的 AI 参与者：风格 × 身份两维标签，统一规则与行为监控，默认数量由 S3 容量测试决定。
4. 首版策略接入克制：真人手工 + 已验证日线策略；先把交易系统做正确。
5. 用可复现基准（独立运行 + 与现有 QuantSage 混合负载）、双机 8C16G 演练与对账证据支撑对外表述；**不夸大容量与 HA 级别**。

### 1.3 工作包范围（S0–S5）

| 工作包 | 目标 | 交付 |
|---|---|---|
| S0 | 契约与金向量（已完成） | 本 SPEC v5.1；金向量 `p6_market_golden.json`（73 条）；测试 seam 与 I1–I14 映射；`market/` Go / 迁移 / compose / CI / 报告模板骨架 |
| S1 | 单市场正确性闭环（本地） | Go market-core、`market` schema、账号 / 账本 / 预留 / 订单 / LOB / 集合竞价 / 清算 / 对账 / 最小 API + WS + 前端终端 / 管理调整与审计；**本地单机故障恢复 + 多进程测试** |
| S2 | AI、策略接入、赛季结算与监控 | AI Runner + 两维标签 + 资金档 / 参与率校准；行为监控；已回测日线策略绑定；赛季冻结 / 结算报告 / 排行榜 / 归档 / 新赛季；跨赛季分析 |
| S3 | 单机 8C16G 基准与容量定档 | 一台 8C16G Linux 云主机：独立运行 + 与现有 RAG / 回测 / 任务混合负载（条件允许加服务拆分）；容量报告；AI 默认数量 / 参与人数推荐 |
| S4 | 双机部署与故障演练 | 两台 8C16G 云服务器双机部署 + 故障演练；完整 DB HA / 仲裁作为可选级别 C（第三节点或托管 PG HA）；报告记录环境口径 |
| S5 | 压力长稳、可观测与收口 | 1h soak；8 周赛季快进；超载 / 降级 / 恢复演练；Grafana / 告警；安全测试；文档 / 演示 / 面试材料 |

### 1.4 非目标（首版不做）

- 真实资金、券商 / 实盘接口、真实交易所实时逐笔行情；
- 做空、融资融券、杠杆、期权期货、多币种；
- 分红送转、拆股合股、配股、退市整理等公司行为；
- GTC / 冰山 / 条件 / 止损 / 算法拆单等高级订单类型（AI 的 TWAP 自行拆单，不是交易所订单类型）；
- LLM 驱动的 AI 参与者（热路径不调用 LLM）；
- 盘中实时策略 SDK、用户自定义实时回调、任意用户代码在市场中执行；分钟 / Tick 级策略后续评估；
- 多房间管理、跨房间迁移、房间级运营（仅保留 `market_id` 模型 / 表结构能力）；
- 匿名观察者访问行情 / 市场数据（首版仅登录用户可见）；
- 管理员直接修改余额 / 持仓数量 / 历史成交（只允许追加式调整分录 + 审计）；
- Kubernetes、Kafka、多区域容灾、商业级 SLA；K8s 不是本阶段目标。

---

## 2. 领域模型

### 2.1 统一语言

| 术语 | 标识 | 定义 |
|---|---|---|
| 市场 / 赛季 | `Market` / `market_id` | 固定起止（首期 8 周）的共享世界；一赛季一 `market_id`，新赛季重新初始化，旧赛季只读保留 |
| 交易阶段 | `phase` | `pre_open` / `opening_auction` / `continuous` / `lunch_break` / `closing_auction` / `closed` |
| 市场状态 | `status` | `draft` / `preopen` / `trading` / `closing_freezing` / `closed` / `settled` / `archived` |
| 参与者账户 | `Account` | 真人 / AI / 系统账户；每赛季一人一账户；记录 `entry_trade_date` / `initial_capital` |
| AI 标签 | `identity` + `style` | 市场身份 + 交易风格；展示 `AI {身份中文}·{风格中文}`，明确为模拟参与者 |
| 账本账户 | `LedgerAccount` | 复式记账账户：参与者现金 / 证券；系统现金发行户 / 证券发行户 / 费用收入户 |
| 余额桶 | `bucket` | 现金 `available` / `frozen`；证券 `available`（可卖）/ `frozen`（卖单冻结）/ `locked`（T+1 锁定） |
| 预留 | `Reservation` | 订单准入时冻结的资金 / 股数；随成交消耗，终态释放剩余 |
| 订单 | `Order` | 一张委托；状态机、累计成交、剩余量、幂等键、预留关联 |
| 订单事件 | `OrderEvent` | 订单状态 / 成交 / 拒绝的追加时间线 |
| 成交 / 订单成交 | `Trade` / `OrderFill` | 买卖双方一次撮合 / 某一方在该次撮合中的成交与费用 |
| 清算 | `Settlement` | 由引擎事件驱动的幂等复式记账过账；异步、有序、可重试 |
| 引擎日志 / 快照 | `EngineJournal` / `EngineSnapshot` | 每 shard 可重放的输入 / 输出事件序列与状态快照 |
| leader 租约 / epoch | `lease` / `epoch` | 单写者选主与 fencing；旧 leader 写入必须失败 |
| 对账 | `Reconciliation` | 核对订单、成交、余额、持仓、预留、账本、引擎日志的一致性 |
| 绝对收益 / 归一化收益 | `absolute_return` / `normalized_return` | 见 §2.3 |
| 调整请求 | `AdjustmentRequest` | 管理员发起的追加式账本纠错；记录前后余额与审计；投影错误走重建 |

### 2.2 限界上下文与聚合

- **市场控制（Market Control）**：`Market` / `MarketSymbol` / `TradingDay` / `Phase` / 赛季结算；Controller 发阶段命令，引擎按序列生效。
- **参与者（Participant）**：`Account` / `AIProfile` / `StrategyBinding` / `SurveillanceAlert`；AI 与策略只是订单来源。
- **撮合（Matching）**：`Order` / `OrderBook`（内存）/ `EngineJournal` / `EngineSnapshot` / `Trade` / `OrderFill`；每 shard 单写者，不碰账本。
- **账本清结算（Ledger & Settlement）**：`LedgerAccount` / `LedgerTransaction` / `LedgerEntry` / `Reservation` / `Position` / `PositionLot` / `AdjustmentRequest`；只经清算 / 调整服务变更。
- **读模型（Read Models）**：`AccountEquityDaily` / `LeaderboardSnapshot` / `SeasonSettlement` / `MarketDataSnapshot`；可重建。

边界原则：撮合只负责「订单与价格时间优先」；账本只负责「资金 / 证券转移与守恒」；两者通过**预留**和**清算任务**连接，不共享可变状态。AI / 策略订单必须走标准准入、冻结、风控、撮合、清算路径。

### 2.3 赛季、入市时间与收益口径（已冻结）

- **赛季**：首期固定 **8 周**（起止按交易日历取交易日；同一赛季内 `start_date` / `end_date` 冻结，后续默认周期可配置）；每赛季独立 `market_id`、独立初始资金注入与证券发行、独立订单 / 成交 / 账本 / 排行榜 / 结算报告；赛季结束不可续赛，新赛季新建 `market_id`。
- **中途加入**：允许在 `preopen` / `trading` 加入；记录 `entry_trade_date`（首个可交易日）与 `entered_at`；加入前无收益；入市日净值为基期 1.0；真人统一初始资金 **1,000,000 元 = 100,000,000 分**；AI 按身份资金档（S2 校准）。
- **绝对收益（Absolute Return）**：
  - `absolute_pnl = equity_end − initial_capital`；
  - `absolute_return = (equity_end − initial_capital) / initial_capital`；
  - 自实际入市日起算，不做年化 / 不外推；同时展示金额与百分比。
- **归一化收益（Normalized Return）**：
  - 日收益率 `r_t = equity_t / equity_{t−1} − 1`（无外部出入金；入市日 `equity_entry` 为基数；若后续允许出入金按 TWR 剔除现金流）；
  - `active_days` = 入市日起至当前已收盘交易日数；`season_days` = 赛季全部交易日数；
  - `normalized_return = (∏(1 + r_t)) ^ (season_days / active_days) − 1`；展示时同时给出实际累计收益与 `active_days`；
  - **S0 冻结**样本不足判据：`active_days < 5` 或 `active_days × 10 < season_days`（即严格低于赛季交易日的 10%；恰好 10% 视为充足）→ `sample_sufficient = false`，单列 / 不参与正式排名；阈值写入 `rules` 冻结；
  - 归一化仅用于同赛季可比展示，不改变真实权益。
- **排行榜**：同时展示 `absolute_return` 与 `normalized_return`、回撤、夏普、胜率、换手、费用；**S0 冻结**默认按 `normalized_return` 排序并展示风险指标，`sample_sufficient=false` 单列；接口支持按 `metric`（`normalized_return` / `absolute_return` / risk-adjusted）切换；是否展示基准指数对比留后续（本期不做）。
- **绩效指标口径（v5.7 冻结）**：
  - `turnover` = 账户累计成交金额：每笔 `order_fills.price × qty` 之和（买卖两侧均计入；展示换手率时另算 `turnover / initial_capital`）；
  - `win_rate` = 已实现盈亏 > 0 的卖出成交笔数 / 卖出成交笔数（按 `trades.sell_realized_pnl` 判定；无卖出成交为 `NULL`）；
  - `sharpe` = 日净值收益率均值 / 样本标准差（ddof=1）× √252，rf=0；日净值序列取 `account_equity_daily.equity`；收益样本 < 2 或方差为 0 时为 `NULL`（与现有 Python `app/backtest/metrics.py` 口径一致）；
  - `drawdown`、`absolute_return`、`normalized_return`、`sample_sufficient` 沿用 S0 冻结口径；以上比率以小数存储（8 位小数）。
- **赛季关闭（I13）**：最后交易日正常收盘 → `closing_freezing` / `closed` → 拒绝新单、撤单 / 过期、释放预留、完成全部 `settlement_tasks` / T+1 解锁 → 全量对账 I1–I14 → 通过后生成不可变 `SeasonSettlement` + `LeaderboardSnapshot` → `settled`；失败不置 `settled` 并告警。
- **归档与跨赛季**：旧赛季全部数据只读保留，按 `market_id` 查询；跨赛季接口按用户 / 策略聚合历史表现；新赛季新建市场与规则快照。

### 2.4 订单状态机

状态：`QUEUED`、`REJECTED`、`OPEN`、`PARTIALLY_FILLED`、`PENDING_CANCEL`、`FILLED`、`CANCELLED`、`EXPIRED`。终态：`FILLED` / `CANCELLED` / `EXPIRED` / `REJECTED`。

| 当前 | 事件 | 目标 | 触发者 | 备注 |
|---|---|---|---|---|
| — | 准入校验 / 风控 / 冻结通过 | `QUEUED` | intake | 写订单 + 预留 + `engine_commands` 同一事务 |
| — | 准入校验 / 风控拒绝 | `REJECTED` | intake | 落审计 / 拒绝码；无预留或事务回滚 |
| `QUEUED` | 引擎接收，剩余挂单 | `OPEN` | Engine | 立即全成则直接 `FILLED` |
| `QUEUED` | 引擎接收，部分 / 全部成交 | `PARTIALLY_FILLED` / `FILLED` | Engine | 成交与订单状态同一引擎事务 |
| `QUEUED` | 引擎拒绝（停牌 / 阶段变化等） | `REJECTED` | Engine | 释放预留 |
| `QUEUED` / `OPEN` / `PARTIALLY_FILLED` | 撤单请求 | `PENDING_CANCEL` | intake | 幂等；终态不可请求 |
| `PENDING_CANCEL` | 撤单执行前仍有成交 | `PENDING_CANCEL`（累计） | Engine | `filled_qty` 增加 |
| `PENDING_CANCEL` | 撤单执行（有剩余） | `CANCELLED` | Engine | 保留 `filled_qty`，释放剩余预留 |
| `PENDING_CANCEL` | 撤单前已全成 / 过期 | `FILLED` / `EXPIRED` | Engine | 写 `CANCEL_REJECTED` 事件，终态不变 |
| `OPEN` / `PARTIALLY_FILLED` | 部分 / 全部成交 | `PARTIALLY_FILLED` / `FILLED` | Engine | 累计成交不得超 `qty`；`PARTIAL_FILL` / `FULL_FILL` |
| `QUEUED` / `OPEN` / `PARTIALLY_FILLED` | IOC / 市价剩余撤销 | `CANCELLED` | Engine | `ACCEPT_IOC_CANCEL` 事件；市价单内部强制 IOC；保留 `filled_qty` |
| `OPEN` / `PARTIALLY_FILLED` | 自成交防范撤被动方（`cancel_passive`） | `CANCELLED` | Engine | `SELF_TRADE_CANCEL` 事件；撤被动方剩余并释放预留，主动方继续 |
| `OPEN` / `PARTIALLY_FILLED` | 收盘 / 停牌取消 | `EXPIRED` / `CANCELLED` | Engine | `EXPIRE` / `HALT_CANCEL` 命令 |

约束：

- 订单字段：`qty > 0`；`0 ≤ filled_qty ≤ qty`；`remaining_qty ≥ 0`；`filled_qty + remaining_qty ≤ qty`；非终态 `remaining_qty = qty − filled_qty`；终态 `remaining_qty = 0`（被拒单 `filled=0, remaining=0`）。
- 只有 `QUEUED` / `OPEN` / `PARTIALLY_FILLED` / `PENDING_CANCEL` 可产生成交；终态后任何命令不得产生成交 / 新预留；终态必须有清算释放任务。
- 首版订单类型：`limit` / `market`；有效期：`day` / `ioc`；不支持 GTC。市价单转换为「对手方最优价成交、买入上限涨停价 / 卖出下限跌停价、剩余立即撤销」的 IOC 限价单；集合竞价阶段不接受市价单。
- 非法状态转移 REST 返回 409；引擎收到重复 / 非法命令写 `INVALID_COMMAND` 事件并告警，不静默执行。
- **S1b 转移补齐（v5.3）**：合法转移共 **25 条**（S0 21 条 + `OPEN` / `PARTIALLY_FILLED` 的 `ACCEPT_IOC_CANCEL` 与 `SELF_TRADE_CANCEL` 各 2 条）；首笔成交用 `ACCEPT_PARTIAL` / `ACCEPT_FULL`（来自 `QUEUED`），挂单后成交用 `PARTIAL_FILL` / `FULL_FILL`。金向量同步扩展为 77 条（见 §9.2 / 附录 A）。

### 2.5 账本、费用与持仓

**账本账户**：每个参与者一个现金账户（`CNY`，桶 `available` / `frozen`）和每标的证券账户（`STOCK:<symbol>`，桶 `available` / `frozen` / `locked`）；每个市场三个系统户：`cash_issuer`、`securities_issuer`、`fee_income`。

| 事务类型 | 分录（示意） | 说明 |
|---|---|---|
| `GENESIS_FUNDING` | 现金发行户 `−X`；参与者现金 `available +X` | 初始资金；真人 100 万 / AI 档位 |
| `INITIAL_ALLOCATION` | 证券发行户 `−Q`；参与者证券 `+Q`（按规则 `locked` 或 `available`） | 发行库存；总量进入对账 |
| `FREEZE_BUY` | 参与者现金 `available −R`；`frozen +R` | `R = 限价 × 数量 + 费用上限`；市价用涨停价 |
| `FREEZE_SELL` | 参与者证券 `available −Q`；`frozen +Q`；必要时现金 `available −fee_reserve`、`frozen +fee_reserve` | 只冻结 `sellable_date ≤ 当前交易日` 的批次（FIFO）；费用可能超过成交额时冻结现金兜底 |
| `SETTLE_BUY` | 买方现金 `frozen −(成交额 + 买方费用)`；买方证券 `locked +qty`；卖方现金 `available +(成交额 − 卖方费用)`（净得为负时差额从卖单 `frozen` 费用现金补足，`available` 不减少）；卖方证券 `frozen −qty`；费用户 `+买卖双方费用` | 买卖双方 + 费用户在同一复式事务平衡；费用为按订单累计差额分摊后的本笔增量 |
| `RELEASE` | 冻结剩余现金 / 证券由 `frozen` 回 `available`；卖单费用预留同理 | 终态释放；引擎保证在全部成交事件之后 |
| `UNLOCK_T1` | 同账户证券 `locked −qty`；`available +qty` | 仅 `sellable_date ≤ 下一交易日` 的批次 |
| `ADJUSTMENT` | 目标账户与对偶系统户成对分录；平衡 | 只追加；必须关联 `adjustment_request`，记录前后余额与审计 |

**费用与舍入**（复用现有 `CostModel` 口径）：

- 佣金双边万 2.5（`25/100000`），单笔最低 5 元 = `500` 分；印花税卖出 0.05%（`5/10000`）；共享市场**不叠加固定滑点**（订单簿冲击替代）；首版不另收过户费。
- 全程整数分 / 整数股：价格 `BIGINT` 分、数量 `BIGINT` 股；费用按整数有理数计算，`ROUND_HALF_UP` 到分；Python `CostModel` / `a_share_rules` 生成金向量，Go 对拍。
- **费用按订单累计成交额计（v5.3 冻结）**：最低佣金 500 分**每个订单只计一次**（不因分笔成交重复收最低佣金）；印花税按订单累计卖出成交额计算。分笔成交的每笔清算按「累计目标费用 − 已计费用」的差额分摊（首笔可含最低佣金差额，后续只补差额），全部成交合计等于按该订单累计成交额计算的费用；`order_fills` 记录分摊后的每笔费用。买单冻结清算在任意分笔顺序下都足够；卖单费用现金兜底按最小成交单位（100 股；订单数量不足 100 股时为订单数量）在限价的最小可能成交额计算；某笔卖方净得为负时由卖单冻结费用现金补足，终态释放剩余。
- 现有 `a_share_rules.TICK = 0.005` 是原始行情贴价容差；共享市场最小报价单位为 1 分（0.01 元）。
- 买入冻结示例：100 股 @ 1500.00 元（150000 分）= 15,000,000 分；佣金 `max(15,000,000×25/100000=3750, 500)=3750` 分；冻结 **15,003,750 分**。

**持仓批次与成本**：

- 每笔买入生成 `PositionLot`（`buy_date`、`sellable_date = 下一交易日`、`cost_price`、`cost_fees`、`remaining_qty`、`frozen_qty`）；卖出按 FIFO 消耗可卖批次；已实现盈亏 = 卖方净得 − 被消耗批次成本（含分摊买入费用）。
- 买入当日 `locked`；下一交易日 `UNLOCK_T1` 后 `available`（可卖）；卖出冻结只从 `available` 批次扣；禁止卖空。
- 首版不做分红送转 / 拆股 / 再发行；新增标的 / 再发行走管理员命令并记发行事务。

**纠错（已拍板）**：

- 管理员**不得直接修改**余额、持仓数量或历史成交记录；系统不提供改余额 / 改持仓 / 改成交 API / 控制台 / 运维 SQL 通道。
- 投影异常（余额表 / 持仓读模型与 `ledger_entries` / `positions_lots` / `engine_journal` 不一致）→ 优先调用 `projections/rebuild` 从原始流水 / 事件重建并复对账；**不得用调整掩盖投影 bug**。
- 经济错账 → 管理员发起 `AdjustmentRequest`：对象 / 账户、金额（带符号）、原因、操作人 / 时间、关联订单 / 成交 / 异常事件、`before_balance`、`after_balance`、审计；系统校验（存在性、范围 / 符号、复式平衡、幂等键、关联事件）通过后，在一个事务内写平衡调整分录 + 更新投影 + 审计；首版 `approval_required=false`，保留 `approval_status` / `approved_by` / `approved_at` 供后续双人复核。

### 2.6 AI 参与者：风格 × 身份

**原则**：

- 零 LLM：确定性规则 + 指标 + 带种子随机；不调用外部付费模型；每个 AI 可由 `(config, seed, 行情)` 重放。
- 两维正交：**风格**决定怎么交易；**身份**决定资金与约束（资金档、单笔 / 累计持仓、参与率、频率、做市义务等）。
- **统一规则、无系统特权**：AI 与真人同订单准入、冻结、风控、撮合、清算、费率；禁止自成交；单笔订单上限；单标的累计持仓上限；单标的成交参与率上限；撤单率与异常交易监控；禁止虚假申报 / 对倒；超限可拒绝 / 告警 / 暂停新单并审计；AI 差异只体现在策略与风险偏好。
- **透明标签**：`AI {身份中文}·{风格中文}`（重名加编号，如「AI 散户·保守型 #03」）；API / UI / 榜单明确 `owner_type=ai` 与模拟参与者标识；不伪装真人；不暴露内部种子 / 私有参数。
- **信息公平**：AI 只读公开行情（当前 / 历史模拟 K 线、公开订单簿档位、成交明细）与自己的账户；**不得读**他人订单、身份、持仓、AI 参数、未来数据；AI 模板不读取私有接口。
- **默认数量**：不提前固定；由 S3 容量测试决定推荐值；S2 仅按功能 / 行为实验需要配置可调数量；`ai_population_config` 不预置写死默认值。
- **允许高波动 AI**：允许激进型、投机型、资本玩家等丰富行为差异；资本玩家是集中、快速的大额投机者，受参与率 / 持仓 / 撤单率约束，不实现操纵。

**风格（`style`）**：`conservative` 保守型、`steady` 稳健型、`aggressive` 激进型、`trend` 趋势型、`contrarian` 逆向型、`speculative` 投机型。

**身份（`identity`）**：`retail` 普通散户、`institution` 机构投资者、`fund` 大型基金、`capital_player` 资本玩家、`market_maker` 做市商（补充身份，用户列的「等」）。资金档示例（非最终数字，S2 校准）：retail 5 万–100 万；institution 500 万–5000 万；fund 5000 万–5 亿；capital_player 1000 万–1 亿；market_maker 2000 万–2 亿 + 初始库存；均须满足 §4.5.4 校准约束，不得凭资金规模无限影响价格。

**做市商**：双边报价（中间价 ± 价差，库存偏移时调整）、库存上下限、最小报价量 / 最大价差、正常交易时的报价义务、涨跌停 / 停牌 / 风险阈值暂停；费用同规则（首版无返佣）；不是特殊撮合通道。

**资金档与参与率校准（S2 必做）**：

- 输入：`float_shares`、ADV / 参考成交额、身份目标数量、容量测试订单率 / 成交率；
- 约束：单笔金额 / 数量上限；单标的累计持仓占流通盘上限；单标的成交参与率滚动窗口上限（按身份区分）；单只 AI 资金不超上限；做市商库存上下限；
- 方法：多组参数运行模拟交易日，观察价格冲击、流动性（价差 / 深度）、成交量分布、资金集中度（前 N 大 AI 占比）、真实成交体验、异常告警与负载；选定配置冻结为规则版本与测试样例；
- 系统兜底：即使配置有误，风控 / 撮合的持仓、单笔、参与率、撤单率、自成交约束仍生效。

**动态配置**：

- 管理员通过 `PUT /ai-population`（带 `version` 乐观锁）配置目标数量 / 组合，写 `admin_audit`；
- 新增 AI 在阶段边界（开盘前 / 收盘后）创建账户，资金 / 库存必须由 `GENESIS_FUNDING` / `INITIAL_ALLOCATION` 账本事务产生，下一交易日生效；
- 减少 AI：撤销未成交订单并释放预留；持仓默认保留为休眠账户（`retired`），可配置未来若干交易日逐步清仓；资金 / 持仓不得凭空消失；
- 盘中不插入 / 删除 AI；管理员可立即暂停某个 AI 新单并撤未成交，持仓保留；过载保护可按优先级暂停 AI（记审计），真人不被 AI 挤掉配额。

### 2.7 不变量（I1–I14）

| 编号 | 不变量 | 检查点 |
|---|---|---|
| I1 | 每个账本事务按资产汇总的分录增量之和 = 0（复式平衡，含系统户） | 每笔过账 / 对账 |
| I2 | 参与者现金 / 证券各桶余额 ≥ 0；`available` 不计冻结；系统发行户可为负（对应发行总量） | 每次更新 / 持续 |
| I3 | 参与者现金 `available + frozen` = 现金账本余额；证券 `available + frozen + locked` = 持仓总股数 | 每笔清算 / 日终 |
| I4 | 持仓总股数 = `PositionLot.remaining_qty` 之和；`frozen_qty` = 关联未终态卖单冻结量之和 | 每笔清算 / 对账 |
| I5 | `frozen` 现金 ≥ 未终态买单未成交部分最大可能资金占用（含费用上限）；`frozen` 证券 = 未终态卖单剩余冻结股数 | 每次清算 / 对账 |
| I6 | 订单 `filled_qty = Σ OrderFill.qty ≤ qty`；终态时 `filled_qty + 剩余未成交 = qty`，预留剩余为 0 | 每订单事件 / 对账 |
| I7 | 每笔 `OrderFill` 恰好清算一次；账本清算事务可反向关联唯一 `fill_id`；无「已成交但永远未清算」 | 持续 / 日终 |
| I8 | 每 shard 引擎日志 `seq` 连续无洞；订单 / 成交 / 清算事件可按 `seq` 重放得到同一状态 | 启动 / 日终 / 演练 |
| I9 | 成交价在当日涨跌停区间内；买入整手（卖出为首版整手 / 规则允许零股）；卖出不违反 T+1（只消耗 `sellable_date ≤ trade_date` 的批次） | 每笔撮合 / 日终 |
| I10 | 用户资产流水 = `ledger_entries` 按账户投影；任意余额可下钻到分录；无分录外余额变化 | 日终 / 对账 |
| I11 | `(account_id, client_order_id)` 唯一；同一幂等键的撤单 / 加入 / 调整只生效一次 | 并发测试 / 对账 |
| I12 | 参与者（含 AI）净入金 / 初始持仓可追溯；现金总量 = 发行现金 − 费用收入守恒；证券总量 = 发行总量守恒 | 日终 / 对账 |
| I13 | 赛季关闭后：拒绝新单；全部订单终态且 `remaining_qty=0`；预留全释放；清算 / 对账任务完成；结算报告与排行榜快照一次生成、不可改（新赛季新 `market_id`） | 赛季结算 / 历史查询 |
| I14 | 管理员无直接改余额 / 持仓 / 历史成交通道；调整只追加、复式平衡、带对象 / 金额 / 原因 / 操作人 / 时间 / 关联事件 / 前后余额 / 审计；投影异常只能从原始流水 / 事件日志重建 | 调整请求 / 对账 / 审计 |

---

## 3. 核心业务流程

### 3.1 加入赛季与初始注资

1. 登录用户（会话 cookie `qs_session`，JWT）调用 `POST /api/v1/market/{id}/accounts`（`Idempotency-Key`）。
2. 校验市场处于 `preopen` / `trading`（允许中途加入）、用户状态正常且本赛季未开户；记录 `entry_trade_date` / `entered_at`。
3. 单事务：建 `market.accounts`（真人 `initial_capital = 100,000,000` 分）、建现金 `ledger_accounts` / `balances`、写 `GENESIS_FUNDING`（发行户 −1 亿分，用户 available +1 亿分）、写审计；幂等重放返回既有账户。
4. AI 开户走同账本事务模型（`GENESIS_FUNDING` / `INITIAL_ALLOCATION`），不得直接写余额；真人初始资金统一，AI 按身份档位（S2 校准）。
5. 返回账户摘要（入市日、初始资金、绝对 / 归一化收益基准）；行情接口强制登录。

### 3.2 下单：准入、风控、冻结与入队

1. 客户端 `POST /api/v1/market/{id}/orders`，body 含 `client_order_id`（必填，1–64 字符，字符集受限）、`symbol`、`side`、`order_type`、`tif`、`price`（限价分）、`qty`；`Idempotency` 由 `client_order_id` 承担（`(account_id, client_order_id)` 唯一 + 请求指纹）。
2. Gateway：鉴权（`user_id` 仅从会话取）、参数校验、限频、同键同体重放 / 同键异体 409。
3. 准入事务（PG）：校验市场阶段 / 标的可交易 / 停牌、整手、价格档、涨跌停区间（`limit_band(prev_close, limit_pct)`）、T+1 可卖量、资金 / 持仓；条件更新扣减 `available` / 冻结可卖批次并增加 `frozen`，写 `reservation`、订单（`QUEUED` 或 `REJECTED`）、`engine_commands`、事件 / 审计；同一事务提交。被拒订单落审计（`reject_code` / `reject_reason`），幂等重放返回同结果。
4. 买单冻结 `R = 限价 × 数量 + 费用上限`（市价用涨停价）；卖单冻结可卖股数（FIFO 冻结批次）+ 费用现金兜底；冻结只增不减直到成交消耗 / 终态释放。
5. 命令队列在 PG：`engine_commands` 与订单 / 预留同一事务；引擎按 shard 批量拉取 pending 命令，单写者处理，写日志 / 订单 / 成交 / 清算任务 / outbox 同一事务；响应先返回 `queued`（或 `rejected`），成交由 WS / 查询推进。
6. 幂等兜底：订单唯一键、账本 tx 幂等键、清算 `event_id` 唯一；并发同键由唯一索引判负，回读既有行。

### 3.3 撮合

- **连续交易**：价格优先、同价时间优先；买从卖一档起、卖价 ≤ 买单限价成交；卖对称；成交价取被动方挂单价；每笔生成 `Trade` + 两条 `OrderFill`；部分成交 FIFO。
- **阶段与引擎行为（v5.3 冻结）**：`opening_auction` / `closing_auction` 仅接受限价单并在簿内累积，阶段结束时统一集合竞价；`continuous` 接受限价 / 市价单并即时连续撮合；`pre_open` / `lunch_break` / `closed` 拒绝新单（`ENGINE_REJECT` + `REJECT_INVALID_STATE`，释放预留），撤单与阶段命令仍可处理；`closed` 为当日终态，不可重新开盘。
- **市价单（v5.3 冻结）**：`market` 必须 `tif=ioc`；连续交易中转换为「买入上限涨停价 / 卖出下限跌停价」的 IOC 限价单撮合，剩余以 `ACCEPT_IOC_CANCEL` 撤销并释放；集合竞价阶段拒绝（`REJECT_INVALID_ORDER`）；IOC 限价单在集合竞价中可参与竞价，未成交剩余在竞价结束按 `ACCEPT_IOC_CANCEL` 撤销。
- **集合竞价（开盘 / 收盘，v5.3 冻结算法）**：
  - 候选价 = 当前簿内限价单去重后的限价（升序）；参考价：开盘竞价取前收，收盘竞价取当日最新成交价（无成交则前收）。
  - 对候选价 `P`：`B(P) = Σ(买价 ≥ P 的剩余数量)`，`S(P) = Σ(卖价 ≤ P 的剩余数量)`，`V(P) = min(B, S)`，`imbalance(P) = |B − S|`。
  - 成交价取 `V` 最大 → `imbalance` 最小 → `|P − 参考价|` 最小 → 较低价；`V = 0` 时无成交价、不产生成交、不改最新价。
  - 成交价 `P*` 单一价；买方 `限价 ≥ P*`、卖方 `限价 ≤ P*` 按价格优先、同价时间优先分配，配对生成成交（`aggressor_side = auction`）；边际一方部分成交；全部成交价在当日涨跌停区间内。
  - 开盘竞价在离开 `opening_auction` 时执行，未成交 DAY 剩余进入连续交易，IOC 剩余撤销；收盘竞价在 `closing_auction → closed` 时对全部挂单（含连续交易带入的限价单）执行，未成交 DAY 剩余 `EXPIRE`，IOC 剩余 `ACCEPT_IOC_CANCEL`；全部剩余终态并释放预留。
  - 纯函数实现（价格计算）+ 穷举 / 属性测试；集合竞价不接受市价单。
- **自成交防范（S0 冻结 + v5.3 竞价口径）**：同账户买卖不得撮合；采用 **`cancel_passive`**——连续交易中取消被动方（挂单）剩余并释放其剩余预留、记录 `SELF_TRADE_CANCEL` 事件，主动方继续与下一对手方撮合；集合竞价期间新单与同账户对手方既有挂单价格存在交叉（新买价 ≥ 同账户卖价，或新卖价 ≤ 同账户买价）时，立即撤销既有挂单剩余并释放、记录事件，新单继续；AI 模板避免自我对敲。
- **涨跌停（S0 冻结）**：订单价格必须在当日 `[limit_down, limit_up]` 内；涨停 / 跌停可排队不保证成交；不设「一字板拒单」简单规则，流动性由订单簿决定；**标的必须在创建市场时映射到已知板别（`limit_pct` 非空）且 `prev_close > 0`**（前收取历史/配置参考价）；未知板别 / 无有效前收的标的不允许启用（`symbol_status=disabled`），相关订单拒 `REJECT_SYMBOL_DISABLED`（fail closed，不静默跳过涨跌停）；ST 幅度沿用现有 `a_share_rules`（当前主板 ST 为 10%，`_ST_MAIN_BOARD=0.10`）；首日涨跌停以配置的前收计算。
- **停牌 / 暂停**：管理员停牌命令撤销该标的全部未终态挂单（`HALT_CANCEL` → `CANCELLED`，释放预留）；停牌期间新单拒绝（`REJECT_SUSPENDED`）；`RESUME_SYMBOL` 恢复后新单可入；`EXPIRE_DAY` 使全部未终态挂单 `EXPIRE`。
- **确定性**：同命令序列 + 初始状态 → 同输出；引擎不依赖 wall clock 做价格 / 排序；随机数只在 AI 侧且带种子；Go map 遍历不得参与顺序决策（显式排序）；引擎以命令序号 `seq` 连续递增，每个命令输出事件 / 成交确定性清算任务，快照确定性序列化且 `state_hash` 可由快照重算，日志按 `seq` 重放结果一致（S1b 内存引擎；S1c 落 `engine_journal` / `engine_snapshots`）。

### 3.4 撤单与过期

1. `POST /api/v1/market/orders/{order_id}/cancel`，`Idempotency-Key`；校验归属（越权 / 不存在同 404）。
2. 已终态：`FILLED` / `EXPIRED` / `REJECTED` → 409 当前状态；已 `CANCELLED` 幂等成功；未终态写 `CANCEL_ORDER` 命令，状态 `PENDING_CANCEL`。
3. 引擎按序列处理：仍有剩余且未终态 → `CANCELLED`（保留 `filled_qty`）+ 清算释放任务；撤单前已全成 / 过期 → `CANCEL_REJECTED` 事件保持终态。
4. 清算 worker 处理终态释放：现金 / 证券冻结回 `available`，卖单费用现金预留释放，写 `RELEASE` 分录。
5. 日终收盘：未终态 DAY 单由 `EXPIRE_DAY` / 收盘阶段自动 `EXPIRED`，释放预留；T+1 解锁在下一交易日前执行；日终快照 / 权益 / 榜单 / 对账随后。
6. 赛季最后交易日：进入赛季冻结流程（§3.8）。

### 3.5 清算、对账与纠错

- **清算异步但原子、幂等、有序**：引擎事务写 `engine_journal` / `orders` / `order_events` / `trades` / `order_fills` / `settlement_tasks` / `outbox_events`；清算 worker 按 `(shard_id, engine_seq)` 取任务（同订单成交 / 释放先后有序）；每条任务唯一 `event_id`，`settled_events` 唯一约束幂等；一笔 `Trade` 清算是一个账本事务：按 `ledger_account_id` 升序锁账户、校验预留足够、写复式分录、更新 `balances` / `positions` / `positions_lots` / `order_fills.settled_at`；失败整事务回滚并重试，超阈值告警 / 人工队列。
- **日终**：清空当日清算任务、全部订单终态、预留归零；生成 `account_equity_daily`（`equity = cash_available + cash_frozen + Σ qty × mark_price`，mark = 当日最后成交价 / 收盘竞价价，缺省前收）；计算指标；全量对账 I1–I14。
- **对账分层**：事务内校验（条件更新行数、余额非负、`filled_qty ≤ qty`、预留足够、lease epoch 有效）→ 清算后校验 → 持续抽样 / 增量 → 启动 / 日终 / 赛季全量；失败可暂停标的 / 市场只读、写 `reconciliation_breaks`。
- **修复原则**：只追加、不覆盖。投影不一致 → 从原始 `ledger_entries` / `positions_lots` / `engine_journal` 重建（`projections/rebuild`，记审计与差异）；经济错账 → `AdjustmentRequest`（§2.5 / §8.3）；禁止直接 `UPDATE balances`、改持仓、删除成交 / 分录。

### 3.6 故障恢复与 leader 切换

1. 每 shard 在 `shard_leases` 一行（`leader_id`、`epoch`、`expires_at`）；Engine 条件更新抢占过期租约并 `epoch + 1`，定期续租。
2. 引擎每批命令事务先执行 fencing 守卫：对 lease 行条件 UPDATE（`leader_id`、`epoch` 匹配且未过期），0 行立即退位；新 leader 必须等过期并递增 epoch；旧 leader 后续写入失败。
3. 新 leader：加载最新 `engine_snapshots`（state + `seq`），重放其后 `engine_journal` 到最新 `seq`，重建订单簿 / 订单索引，校验 `state_hash`，继续处理 `pending` 命令；快照按命令数 / 时间（S1 定，如每 5000 条或 5 秒）生成；日终可归档旧日志 / 快照（可延）。S1b 内存引擎约定：每处理一条命令 `seq + 1` 并记一条日志（命令 + 输出事件 / 成交 / 清算任务），快照为规范 JSON（订单按 `priority_seq` 排序，标的按代码排序，重建订单簿），`state_hash = SHA-256(快照字节)`。
4. 客户端超时用同一 `client_order_id` 重试；未确认命令仍在 `engine_commands`，新 leader 处理；清算 / 账本任务由 `settlement_tasks` / outbox 重试；**应用层故障下已确认写入 RPO = 0（须在 PG 同步提交后返回；数据库故障按部署级别报告）**。
5. 故障矩阵见附录 B（本地 / 双机 / 级别 C 分开记录）。

### 3.7 策略绑定与 AI 运行

**策略绑定（首版）**：

- 仅允许真人手工下单 + 绑定**已完成回测验证**的日线策略；盘中实时 SDK、用户自定义实时回调、任意代码执行不做。
- 绑定请求 body：`strategy_id`、`strategy_version`、`backtest_run_id`、`decision_time`、可选 `params`；**S0 冻结**校验：策略版本归属当前用户且存在；`backtest_run_id` 属于当前用户且对应回测记录的 `strategy_id` + `strategy_version` 与绑定版本一致；`report` 含 `metrics` 与 `equity_curve` 必要内容；若记录带 `task_id` 则任务状态须为 `done`；**旧记录无 `task_id`** 时，只要报告有效且版本匹配即可接受；一账户最多一个活跃绑定。
- 执行：每个模拟交易日按交易日历约定决策时点 **`decision_time = pre_open`**（S0 冻结：盘前 / 开盘集合竞价前，使用截至前一交易日收盘的 PIT 日线）在 Python 策略沙箱运行（复用静态检查 / 隔离）；产出信号进入**统一订单提交流程**（同准入 / 冻结 / 风控 / 撮合 / 清算）；买入按配额 / 目标仓位换算整手；卖出只卖可卖批次（T+1）；不允许卖空；PIT 口径不得看到决策时点后数据。
- 订单带 `origin=strategy`、`strategy_id`、`strategy_version`、`backtest_run_id`；同受账户级限额、限频、参与率 / 撤单率约束；策略失败不阻塞同账户手工交易或他人；版本不可变，重绑需新版本重新验证；解绑后不再生成新单，已提交订单不受影响。

**AI 运行**：

- AI Runner 独立 Go 进程（可多实例），按市场 tick（如 250ms–1s 或模拟时间片）计算规则信号，生成标准下单 / 撤单命令写入 intake / 命令队列；
- 随机种子由 `(market_id, ai_id, trade_date, decision_seq)` 派生，支持确定性重放；状态从公开行情 + 自身成交 / 订单日志增量维护，可重启重建或保存轻量快照；
- 只在公开数据发布后决策，不早于撮合结果看到未来 tick；不使用 LLM，不写账本、不改订单簿、不读他人订单；模板自律 + 引擎约束双保险；
- 动态数量按 §2.6 在边界生效；过载可减少 AI 行动频率或暂停 AI（审计）；真人不被 AI 挤掉配额。

### 3.8 赛季冻结、结算与跨赛季

1. 到达 `end_date` 最后交易日 → 正常收盘（收盘集合竞价、`EXPIRE_DAY`、T+1 解锁、日终清算 / 快照 / 对账）。
2. Controller 置 `closing_freezing` / `closed`：拒绝新单、最终撤单 / 过期、等待 `settlement_tasks` 清空；确认无未终态订单 / 剩余预留。
3. Reconciler 全量对账（I1–I14 + 赛季专项：账户入市 / 初始资金与发行事务一致、全部成交已清算、无悬挂 outbox / 重试）；失败告警且不置 `settled`。
4. 生成 `SeasonSettlement`（报告正文 / 快照 / hash）与 `LeaderboardSnapshot`（绝对 / 归一化收益、回撤、夏普、胜率、换手、费用；真人 / AI / 总榜；`active_days` / `sample_sufficient` 标注），写审计，状态 `settled`；重复调用幂等返回同一 `settlement_id`。
5. 历史赛季只读；跨赛季接口按用户 / 策略聚合；新赛季新建 `market_id` 与规则 / 初始资金 / 发行，旧赛季不覆盖、不续用。

---

## 4. 系统架构

### 4.1 逻辑架构

```mermaid
flowchart LR
    UI["Next.js 前端<br/>交易终端 / 排行 / 历史赛季 / 管理"] --> GW["Go Gateway / Market API<br/>鉴权 · 限流 · 下单准入 · 快照读 · WS 升级"]
    GW --> PG[("PostgreSQL 18<br/>public + market schema")]
    GW --> RD[("Redis<br/>缓存 / 限流 / 行情快照")]
    GW --> NATS[("NATS JetStream<br/>事件扇出 / 唤醒")]
    GW --> WS["WS Hub"]
    subgraph CORE["Go market-core 进程组（可同机 / 多机）"]
        E["Engine Leader × shard<br/>单写者订单簿"]
        ES["Engine Standby<br/>回放 / 热备"]
        AI["AI Runner × N<br/>规则 / 随机 / 做市"]
        ST["Settlement Worker × N<br/>幂等账本清算"]
        CTL["Market Controller<br/>时钟 / 阶段 / 赛季冻结与结算"]
        REC["Reconciler<br/>持续 / 日终 / 赛季对账"]
        SV["Surveillance / Risk Monitor"]
    end
    E --> PG
    ES --> PG
    AI --> GW
    ST --> PG
    CTL --> PG
    REC --> PG
    SV --> PG
    E -.-> NATS
    NATS --> WS
    WS --> UI
    RD --> GW
```

### 4.2 组件职责

| 组件 | 形态 | 职责 | 明确不做 |
|---|---|---|---|
| Gateway / Market API | Go（无状态 ×N） | JWT 校验、角色 / 归属校验、限频、参数校验、下单 / 撤单 / 查询 / 榜单 / 管理接口、WS 升级；**首版行情 / 市场数据接口强制登录** | 不做撮合、不直接写订单簿、不允许匿名访问市场数据 |
| Market API 业务层 | Go | 准入事务、幂等、冻结、只读投影 | 不直接改账本分录；不提供改余额 / 持仓 / 成交接口 |
| Engine | Go（每 shard 单 leader） | 订单簿、集合竞价 / 连续撮合、订单状态、成交、日志 / 快照、lease / epoch | 不调 LLM、不读他人私有数据、不直接改余额 |
| Settlement Worker | Go（按 shard / 任务分片） | 消费清算任务、幂等复式记账、持仓批次 / 盈亏、终态释放 | 不修改订单状态、不重新撮合 |
| AI Runner | Go（可多实例） | 规则 / 指标 / 随机 / 做市；走标准下单接口 | 不用 LLM、不读私有数据、不绕过风控 |
| Market Controller | Go（lease 选主） | 时钟、阶段、开闭市、日终、T+1 解锁、快照触发、AI 配置、赛季冻结 / 结算 / 新赛季初始化、对账调度 | 不手工改账、不绕过引擎改订单；结算失败不置 `settled` |
| Reconciler | Go | 持续 / 日终 / 启动 / 赛季对账，写 `reconciliation_runs / breaks`，提示投影重建 / 调整 | 不删除 / 覆盖数据 |
| Surveillance / Risk Monitor | Go | 全参与者（含 AI）撤单率、参与率、单笔 / 累计持仓、自成交尝试、异常交易监控 / 告警 / 暂停 | 不将他人私有意图用于 AI 决策 |
| Adjustment Service | Go（管理面） | 调整请求校验、追加平衡分录、前后余额快照、审计；保留审批扩展 | 不改 / 删历史分录或成交 |
| WS Hub | Go（无状态 ×N） | 登录校验、公共 / 私有频道、快照 + 增量、限流 / 连接管理；S4b NATS 模式下为薄前端（NATS 收 delta → 本地转发；控制请求取快照 / 重放） | 不持久化权威状态；不自行分配跨实例 seq（NATS 模式由 Outbox Relay 单写者） |
| Outbox Relay（S4b） | Go（`market-core relay`，`role_leases` role=`ws_relay` 单 leader） | 消费 `outbox_events`、维护活跃频道 `wsstate`、分配 per-channel 持久 seq、写 `ws_messages`、发布 NATS JetStream、控制请求快照 / 重放、换主 `resync_all` | 不改账本 / 订单簿；不直接服务 WS 连接；不阻塞交易正确性（NATS 故障只影响推送） |
| Python 现有后端 | FastAPI | 用户 / 策略 / 回测 / 研报 / 个人模拟盘；策略运行与 PIT 日线；交易日历 / 金向量 | 不参与撮合热路径 |
| PostgreSQL | PG 18 | 权威存储：订单 / 账本 / 日志 / outbox / 对账 / 赛季结算 | — |
| Redis | cache / coord | 限流、行情快照、缓存 | 不保余额、不作资金正确性真源 |
| NATS JetStream | 单节点起步 / 完整 HA 阶段 3 节点 | 事件扇出、唤醒、通知流 | 不作订单 / 账本真源 |

### 4.3 数据流

1. **写路径**：客户端 → Gateway → PG 事务（幂等 + 风控 + 冻结 + 订单 + 命令）→ Engine 批处理（日志 + 订单 / 成交 + 清算任务 + outbox）→ Settler（账本 / 持仓）→ outbox relay → NATS → WS Hub → 客户端；状态以 PG 投影为准。
2. **读路径**：订单簿 / 最新价 / 成交明细由引擎快照写 Redis（带 `seq`），WS 推增量；miss 时回退 PG 快照；订单 / 持仓 / 流水 / 排行直接读 PG（或日终快照 / 物化视图）；日线 / 分时由模拟成交聚合写 `bars_1m` / `symbol_days`。
3. **控制路径**：Controller 把阶段 / 停牌 / AI 变更 / 赛季冻结写成命令（每 shard），引擎按序执行发布状态；准入与引擎阶段不一致时由引擎拒绝并释放预留。
4. **清算路径**：`settlement_tasks` 按 `(shard_id, engine_seq)` 消费；同订单终态释放严格在该订单全部成交之后。

### 4.4 部署形态与验证分级

**级别 A（本地环境，S1/S2 功能开发 + 单机故障恢复 + 多进程测试）**：单机或本地 VM 起 Gateway / Engine / Settler / Controller / Reconciler / AI / PG / Redis / NATS 单节点（可同进程或独立进程）；杀 engine / settler / API 验证进程级恢复与日志 / 快照重放；明确**本地多进程不是多机 HA**。

**级别 B（两台 8C16G 云服务器，S3 单机基准 + S4 双机部署与故障演练）**：

- S3 先只启用其中一台 8C16G Linux 云主机做单机基准（记录云厂商 / CPU / 内存 / 磁盘 / 内核 / PG 配置 / 镜像 / 网络 / 日期）；另做独立运行与混合负载两组（§7）。
- S4 双机：Node A / Node B 均跑无状态 Gateway / Market API / WS Hub（挂 LB / VIP）；Engine 各 1 按 shard 分散 leader、互为 standby；AI / Settler / Controller / Reconciler 分布；PG `shard_leases` + `epoch` 选主与 fencing；Controller 同 lease 机制选主。
- 双机阶段的 PostgreSQL 先为**单主**（可放 Node A 或独立容器），**不具备自动数据库主备切换与仲裁**；实验性主备须标注无第三节点仲裁、不可安全自动切换；**双机应用部署 ≠ 完整 HA**。
- S4c 落地（§5.15）：两节点均跑无状态 API / WS、Engine 候选、Settler 与控制面候选；统一入口为阿里云托管 ALB/CLB（HTTP → 两节点私网 `:8090`，健康检查 `/readyz`，WebSocket）；PG / NATS / Redis 单节点留 Node A；具体端口、安全组、角色进程、脚本与冒烟约定见 §5.15。S4d 完成级别 B 故障演练与降级容量（§5.16）；S4e 完成最终故障演练报告、验收与清理收口（§5.17）。

**级别 C（可选，完整数据库 HA / 仲裁）**：增加第三节点或使用托管 PostgreSQL HA；NATS 3 节点；Redis Sentinel / 托管；可评估服务拆分部署（市场与现有 RAG / Qdrant / 回测隔离）。报告单独成章记录机器数量、节点角色、网络拓扑、DB 复制 / 故障转移、故障场景、RPO / RTO、降级容量、对账结果；仍是个人项目级演练，不是金融生产 SLA。

**报告口径**：所有性能 / HA 报告必须记录实际机器数量、节点角色、网络环境、数据库部署方式、故障场景与日期；双机结果与级别 C 结果不得混写；不将双机应用部署写成完整高可用。

### 4.5 一致性、幂等与锁

- **资金正确性最终防线**：数据库行锁 + 条件 UPDATE（`WHERE amount >= :need`）+ 唯一约束 + 账本复式事务 + 引擎单写者序列 + fencing epoch；**不使用 Redis 分布式锁保护余额 / 防超卖**。
- **锁序**：多账户事务按 `ledger_account_id` 升序加锁；捕获 `40P01` / `40001` 做有限重试；事务整体幂等可重放。
- **引擎单写者 / fencing**：每批事务条件更新 `shard_leases` 校验 `leader_id` + `epoch` + 未过期，0 行退位；新 leader 等过期且 `epoch+1`。
- **多层幂等**：HTTP `client_order_id` / `Idempotency-Key` + 请求指纹 → 引擎命令 / 订单唯一 → 清算 `event_id` / `settled_events` → 账本 `ledger_tx.idempotency_key`；`adjust:<request_id>`、`release:<order_id>:<seq>`、`settle:<fill_id>`。
- **清算顺序**：同订单终态释放必须晚于全部 fill；引擎 outbox / tasks 按 `(shard_id, engine_seq)` 排序。

### 4.6 安全、访问范围与公平性

- **认证授权**：复用 `qs_session` / JWT + `users.token_version`；`user_id` 只从已验签会话取，绝不从 body 取；账户 / 订单 / 流水查询强制归属；越权与不存在同 404；管理接口 `role=admin` + 审计。
- **访问范围**：首版所有行情与市场数据（市场 / 标的 / 订单簿 / 成交 / K 线 / 榜单 / 参与者 / 快照 / WebSocket）**仅登录用户可访问**，匿名返回 401；未入市登录用户可看行情 / 榜单不能交易；匿名观察者暂缓（后续需单独评审）。
- **输入安全**：整数范围、长度 / 字符集、分页上限、body 大小、参数化 SQL；AI 模板 / 配置同样校验。
- **管理员不得直接改数**：无改余额 / 持仓 / 历史成交 API / 控制台 / 运维 SQL 通道；调整请求记录对象 / 账户、金额、原因、操作人 / 时间、关联订单 / 成交 / 异常事件、前后余额、审计；保留审批扩展；投影异常优先重建。
- **公平透明**：AI 同路径 / 同风控 / 同费率 / 同撮合，无特权、不提前行情；展示「AI 身份·风格」并明确模拟参与者；不泄露内部种子 / 私有参数；自成交防范、单笔 / 累计持仓上限、单标的成交参与率上限、撤单率 / 异常行为监控；禁止虚假申报 / 对倒。
- **隐私**：首版公开榜单 / 汇总 / AI 标签；不公开他人实时持仓明细与挂单意图；仅本人可查自己的订单 / 持仓 / 流水。
- **密钥**：不写日志；`.env` 不入库；CSRF / CORS / 安全响应头沿用现有口径。

### 4.7 可观测性、备份与恢复

- **指标**：下单各段延迟 / 速率、journal seq / lag、命令队列深度、lease / epoch / leader 切换、订单状态分布、成交率 / 撤单率、对账差异、outbox 积压、WS 连接 / 扇出、DB 连接 / 慢查询 / 死锁、AI 行动 / 暂停 / 参与率 / 撤单率告警、赛季状态 / 结算进度。
- **日志**：JSON 结构化，带 `request_id`、`market_id`、`shard_id`、`order_id`、`engine_seq`、`tx_id`；不打印密码 / token；关键错误（引擎拒绝、对账差异、清算重试耗尽、监控超限、调整请求、结算失败）ERROR + 告警。
- **告警**：对账差异 > 0、leader 租约为空 / 切换、队列 / 清算 lag 超阈值、DB 复制延迟（级别 C）、磁盘 / WAL、outbox 积压、WS 错误率、AI 行为超限、赛季结算失败；演练验证触发。
- **审计**：管理员动作（开闭市、停牌、AI 配置、调整请求、重建、结算、对账触发）写 `admin_audit`，调整请求保存前后余额与关联事件；只追加。
- **备份 / 恢复**：PG 备份 + 校验；新市场数据同库时随现有备份；日志 / 快照可日终归档 Parquet（可延）；演练验证备份 + 归档重建对账 0 差异、引擎从快照 + 日志重建、投影从原始分录 / 日志重建；报告记录实际环境与恢复过程。S4c 起双机市场库备份使用 `market/scripts/drill/s4/node/backup.sh`（容器内 `pg_dump -Fc` + sha256 + manifest + `pg_restore --list` 校验）与 `restore.sh`（恢复到显式目标新库，拒绝覆盖线上库）；完整恢复与对账在 S4d D5a 演练。

---

## 5. 数据库设计

### 5.1 原则

1. 新建独立 PostgreSQL schema **`market`**，与现有 `public` 并存；外键引用 `public.users(id)`；现有 Python `init_schema` 不动；新 schema 用版本化 SQL 迁移（`goose` 或 `golang-migrate`），启动校验迁移版本，不自动破坏性变更。
2. 金额 / 价格 / 数量全部 `BIGINT` 整数（分 / 股），不用 FLOAT / DOUBLE / NUMERIC 做算钱；展示层格式化（`avg_fill_price` / `avg_cost` 可 `NUMERIC` 仅展示）。
3. 追加优先：订单事件、成交、账本事务 / 分录、引擎日志、审计、结算报告只追加；纠错用追加调整，不 UPDATE / DELETE 历史；读模型可更新但带 `version` 与对账校验。
4. 所有业务表带 `market_id`（一赛季一 market；为未来独立市场保留结构）；主键 UUIDv7 或 `BIGSERIAL`。
5. 热表按需分区：`orders` / `order_events` / `trades` / `order_fills` / `ledger_entries` / `engine_journal` 按月或赛季分区；S3/S5 按实际量决定启用，不提前过度设计。
6. 状态值 / 错误码用字符串 + CHECK（首版不用 PG ENUM）；与领域状态机一致。
7. 赛季隔离：新赛季新建 market 行与初始资金 / 发行事务，旧赛季只读；跨赛季按 `market_id` + `accounts.user_id` 聚合。
8. 管理员无直接改数通道；调整请求、审计、投影重建均只追加 / 留痕。

### 5.2 核心表

**`market.markets`**（市场 / 赛季，一赛季一 `market_id`）：`id UUID PK`、`name`、`season_no INT`、`status`（`draft` / `preopen` / `trading` / `closing_freezing` / `closed` / `settled` / `archived`）、`start_date DATE`、`end_date DATE`、`trade_date DATE`、`phase`（`pre_open` / `opening_auction` / `continuous` / `lunch_break` / `closing_auction` / `closed`）、`phase_seq BIGINT`、`time_scale NUMERIC`、`rules JSONB`（真人初始资金 100,000,000 分、费率版本、整手、涨跌停、AI 约束 / 参与率 / 撤单率阈值版本、归一化收益样本阈值、每赛季 8 周等冻结快照）、`season_label TEXT`、`settlement_id UUID NULL`、`opened_at` / `freezing_at` / `settled_at` / `archived_at TIMESTAMPTZ`。

**`market.market_symbols`**：`market_id + symbol PK`、`display_name`、`shard_id INT`、`status`（`active` / `halted` / `delisted`）、`board_limit_pct`、`is_st BOOL`、`prev_close BIGINT`、`last_price BIGINT`、`issued_shares BIGINT`、`float_shares BIGINT`、`halt_reason`；索引 `(market_id, shard_id)`、`(market_id, status)`。

**`market.trading_days`**：`market_id + trade_date PK`、`status`（`scheduled` / `open` / `closed` / `settled`）、`opened_at`、`closed_at`、`settled_at`、`phase`、`calendar_source`。

**`market.symbol_days`**：`market_id + symbol + trade_date PK`、`prev_close`、`limit_up`、`limit_down`、`open`、`high`、`low`、`close`、`volume`、`amount`、`trade_count`、`status`；涨跌停价由 `limit_band(prev_close, limit_pct)` 生成，每日冻结；`bars_1m`（可延）存分时。

**`market.accounts`**：`id UUID PK`、`market_id`、`owner_type`（`user` / `ai` / `system`）、`owner_id TEXT`、`user_id BIGINT NULL FK public.users`、`display_name`、`status`（`active` / `frozen` / `retired`）、`risk_tier`、`entered_at TIMESTAMPTZ`、`entry_trade_date DATE`、`initial_capital BIGINT`、`created_at`、`retired_at`；约束 `UNIQUE(market_id, owner_type, owner_id)`、`UNIQUE(market_id, user_id) WHERE user_id IS NOT NULL`、真人 `initial_capital` = 规则金额、`entry_trade_date` 入市写入后不改。

**`market.ai_participants`**：`id UUID PK`、`market_id`、`account_id UUID UNIQUE FK accounts`、`name TEXT`（`AI {身份中文}·{风格中文}` + 编号）、`style`、`identity`、`config JSONB`（资金档、单笔 / 单标的 / 累计持仓上限、单标的成交参与率上限、频率、指标参数、做市报价参数、撤单率 / 异常阈值；S2 校准版本）、`seed BIGINT`、`status`（`active` / `paused` / `retired`）、`created_at`、`retired_at`；`UNIQUE(market_id, name)`；初始资金 / 库存必须来自发行事务。

**`market.ai_population_config`**：`market_id PK`、`targets JSONB`、`version INT`、`updated_by BIGINT`、`updated_at`、`note TEXT`；不预置写死默认数量（S3 报告后写入推荐配置）；变更写 `admin_audit`。

**`market.strategy_bindings`**：`id UUID PK`、`market_id`、`account_id`、`strategy_id UUID`、`strategy_version INT`、`backtest_run_id UUID`、`mode`（首版仅 `daily_open`）、`decision_time`、`params JSONB`、`status`（`active` / `paused` / `revoked`）、`created_at`、`revoked_at`；部分唯一索引 `UNIQUE(account_id) WHERE status='active'`；绑定校验回测记录匹配版本（§3.7）；不做实时回调 / 任意代码。

**账本表**：

- `market.ledger_accounts`：`id UUID PK`、`market_id`、`account_id UUID NULL`（参与者）、`system_kind`（`cash_issuer` / `securities_issuer` / `fee_income`）、`asset_type`（`CNY` / `STOCK`）、`symbol TEXT NULL`；`UNIQUE(account_id, asset_type, symbol)`（NULL 通过部分索引 / COALESCE）、`UNIQUE(market_id, system_kind) WHERE system_kind IS NOT NULL`；CNY 时 symbol 为 NULL，STOCK 时必填。
- `market.balances`：`ledger_account_id`、`bucket`、`amount BIGINT`、`version BIGINT`、`updated_at`；PK `(ledger_account_id, bucket)`；参与者余额应用层 / CHECK ≥ 0，系统发行户可为负。
- `market.ledger_tx`：`id UUID PK`、`market_id`、`tx_type`（`genesis_funding` / `initial_allocation` / `freeze_buy` / `freeze_sell` / `settle_trade` / `release` / `unlock_t1` / `adjustment`）、`ref_type` / `ref_id`、`idempotency_key`、`engine_seq BIGINT NULL`、`adjustment_request_id UUID NULL`、`actor_user_id BIGINT NULL`、`created_at`；`UNIQUE(market_id, idempotency_key)`。
- `market.ledger_entries`：`id BIGSERIAL PK`、`tx_id UUID FK`、`line_no SMALLINT`、`ledger_account_id UUID`、`bucket TEXT`、`delta BIGINT`、`created_at`；`UNIQUE(tx_id, line_no)`；索引 `(ledger_account_id, id)`；每 tx 按资产汇总 Δ=0（应用层强校验，S4 前加 DB 延迟约束触发器可选项）。

**预留与持仓**：

- `market.reservations`：`id UUID PK`、`order_id UUID UNIQUE FK orders`、`market_id`、`account_id`、`side`、`symbol`、`cash_reserved` / `cash_remaining BIGINT`、`security_reserved` / `security_remaining BIGINT`、`status`（`held` / `released`）、`created_at`、`updated_at`；约束剩余 ≥ 0 且 ≤ 初始、终态 `released` 剩余为 0；索引 `(account_id, status)`、`(market_id, symbol, status)`。
- `market.reservation_lots`：`reservation_id`、`lot_id`、`qty`、`consumed_qty`；PK `(reservation_id, lot_id)`；仅卖单，按 FIFO 冻结可卖批次。
- `market.positions`：`account_id + symbol PK`、`market_id`、`total_qty`、`available_qty`、`frozen_qty`、`locked_qty`、`avg_cost`（展示派生）、`realized_pnl`、`version`、`updated_at`；CHECK 各桶 ≥ 0 且 `total = available + frozen + locked`。
- `market.position_lots`：`id UUID PK`、`market_id`、`account_id`、`symbol`、`trade_id`、`buy_fill_id`、`buy_date`、`sellable_date`、`qty`、`remaining_qty`、`frozen_qty`、`cost_price`、`cost_fees`、`realized_pnl`；CHECK `0 ≤ frozen_qty ≤ remaining_qty ≤ qty`；索引 `(account_id, symbol, sellable_date, buy_date)`。

**订单与撮合**：

- `market.orders`：`id UUID PK`、`market_id`、`account_id`、`client_order_id TEXT`、`request_fingerprint TEXT`、`symbol`、`shard_id INT`、`trade_date DATE`、`side`、`order_type`（`limit` / `market`）、`tif`（`day` / `ioc`）、`price BIGINT NULL`、`qty BIGINT`、`filled_qty BIGINT DEFAULT 0`、`remaining_qty BIGINT`、`avg_fill_price NUMERIC(18,4) NULL`（仅展示）、`status`（§2.4）、`reject_code`、`reject_reason`、`reservation_id UUID NULL`、`origin`（`manual` / `strategy` / `ai` / `admin`）、`strategy_id` / `strategy_version` / `backtest_run_id NULL`、`engine_seq BIGINT NULL`、`queued_at` / `terminal_at` / `updated_at`、`version`；`UNIQUE(account_id, client_order_id)`；`qty > 0`、`filled_qty ≥ 0`、`filled_qty ≤ qty`、`remaining_qty ≥ 0`、`filled_qty + remaining_qty ≤ qty`；非终态 `remaining_qty = qty − filled_qty`，终态 `remaining_qty = 0`；索引 `(market_id, account_id, created_at DESC)`、`(market_id, symbol, status, trade_date)`、`(market_id, engine_seq)`。
- `market.order_events`：`order_id`、`seq INT`、`event_type`（`RISK_REJECT` / `QUEUED` / `ACCEPTED` / `FILL` / `CANCEL_REQUEST` / `CANCEL_EXECUTED` / `CANCEL_REJECTED` / `EXPIRE` / `REJECT` 等）、`from_status` / `to_status`、`trade_id NULL`、`payload JSONB`、`engine_seq`、`created_at`；PK `(order_id, seq)`。
- `market.engine_commands`：`id BIGSERIAL PK`、`market_id`、`shard_id`、`command_type`（`SUBMIT_ORDER` / `CANCEL_ORDER` / `SESSION_PHASE` / `HALT_SYMBOL` / `RESUME_SYMBOL` / `EXPIRE_DAY` / `SNAPSHOT` 等）、`payload JSONB`、`status`（`pending` / `done`）、`created_at` / `done_at`；部分索引 `(shard_id, id) WHERE status='pending'`。
- `market.engine_journal`：`shard_id + seq PK`（每 shard 连续递增）、`epoch BIGINT`、`event_type`、`payload JSONB`、`created_at`；只追加，不允许跳号。
- `market.engine_snapshots`：`shard_id + seq PK`、`epoch`、`state BYTEA`（压缩确定性序列化，含 schema version）、`state_hash TEXT`、`created_at`；保留最近 N 份 + 日终快照；稳定字段顺序，禁止依赖 Go map 顺序 / 不稳定 gob。
- `market.shard_leases`：`shard_id PK`、`market_id`、`leader_id TEXT`、`epoch BIGINT NOT NULL DEFAULT 0`、`expires_at TIMESTAMPTZ NOT NULL`、`updated_at`。
- `market.trades`：`id UUID PK`、`market_id`、`shard_id`、`symbol`、`trade_date`、`price`、`qty`、`buy_order_id`、`sell_order_id`、`buy_account_id`、`sell_account_id`、`aggressor_side`、`buy_commission` / `buy_stamp_tax` / `sell_commission` / `sell_stamp_tax BIGINT`、`engine_seq`、`settlement_status`、`created_at`、`settled_at`；索引 / 唯一约束按 shard + engine 序防重。
- `market.order_fills`：`id UUID PK`、`trade_id`、`order_id`、`account_id`、`side`、`price`、`qty`、`commission`、`stamp_tax`、`cash_amount BIGINT`、`settled_tx_id UUID NULL`、`settlement_status`、`created_at`、`settled_at`；`UNIQUE(trade_id, order_id)`。
- `market.settlement_tasks`：`id BIGSERIAL PK`、`market_id`、`shard_id`、`engine_seq`、`event_id UUID UNIQUE`、`task_type`（`SETTLE_TRADE` / `RELEASE_RESERVATION` / `UNLOCK_T1`）、`payload JSONB`、`status`（`pending` / `done` / `failed`）、`attempts`、`last_error`、`lease_until`、`created_at`、`processed_at`；部分索引 `(shard_id, engine_seq, id) WHERE status='pending'`。

**赛季 / 监控 / 审计**：

- `market.season_settlements`：`id UUID PK`、`market_id UNIQUE`、`season_no`、`start_date` / `end_date`、`settled_at`、`report JSONB`、`report_hash`、`leaderboard_snapshot_id`、`reconciliation_run_id`、`generated_by`；只追加不可改；`markets.settlement_id` 引用。
- `market.leaderboard_snapshots`：`id UUID PK`、`market_id`、`trade_date NULL`、`scope`（`season_final` / `daily` / `league`）、`ranking_metric`、`rows JSONB`（account_id、owner_type、AI 标签、绝对 / 归一化收益、回撤、夏普、胜率、换手、费用、active_days、sample_sufficient、rank）、`generated_at`；赛季最终榜单与 `season_settlements` 同时生成。
- `market.account_equity_daily`：`account_id + trade_date PK`、`cash_available`、`cash_frozen`、`market_value`、`equity`、`net_deposits`、`entry_trade_date`、`active_days`、`absolute_return_pct`、`normalized_return_pct`、`sample_sufficient BOOL`、`peak_equity`、`drawdown_pct`、`fees_paid`、`turnover`、`sharpe`、`win_rate`；日终写入不可改（投影异常重建；经济错账调整留痕）。
- `market.surveillance_daily`：`account_id + market_id + trade_date PK`、`order_count`、`cancel_count`、`cancel_rate`、`trade_count`、`volume`、`max_order_value`、`max_position_ratio`、`max_symbol_participation`、`self_trade_attempt_count`、`alerts JSONB`。
- `market.surveillance_alerts`：`id BIGSERIAL`、`market_id`、`account_id`、`symbol NULL`、`alert_type`、`severity`、`detail JSONB`、`action_taken`（`warn` / `reject` / `pause`）、`created_at`、`resolved_at`；只追加。
- `market.adjustment_requests`：`id UUID PK`、`market_id`、`target_account_id`、`target_ledger_account_id`、`adjustment_type`、`asset_type`、`symbol NULL`、`delta_amount BIGINT`、`reason TEXT NOT NULL`、`related_ref_type` / `related_ref_id`、`before_balance JSONB`、`after_balance JSONB`、`requested_by BIGINT`、`requested_at`、`idempotency_key`、`status`（`validated` / `applied` / `rejected`）、`executed_tx_id UUID`、`executed_at`、`approval_required BOOL DEFAULT FALSE`、`approval_status TEXT`、`approved_by` / `approved_at`；`UNIQUE(market_id, idempotency_key)`；`delta_amount <> 0`；索引 `(market_id, target_account_id, created_at DESC)`、`(status)`。
- `market.reconciliation_runs`：`id UUID PK`、`market_id`、`trade_date`、`scope`（`daily` / `on_demand` / `startup` / `season_close`）、`status`（`running` / `passed` / `failed`）、`summary JSONB`、`triggered_by`、`started_at`、`finished_at`。
- `market.reconciliation_breaks`：`id BIGSERIAL`、`run_id`、`check_name`（I1–I14）、`severity`、`entity_type` / `entity_id`、`expected`、`actual`、`detail JSONB`、`status`（`open` / `resolved` / `waived`）、`resolution_type`（`projection_rebuild` / `adjustment` / `waived`）、`resolution_note`、`resolved_at`。
- `market.admin_audit`：`id BIGSERIAL`、`market_id`、`actor_user_id`、`action`、`target_type` / `target_id`、`request_id`、`payload JSONB`（含调整前后余额 / 关联事件摘要）、`reason`、`created_at`；只追加。
- `market.settled_events`：`event_id UUID PK`、`processed_at TIMESTAMPTZ`（清算幂等占位，可由数据库实现细节调整但语义不变）。

### 5.3 关键事务与锁模式

**准入冻结（条件更新 + 唯一约束）**：

```sql
UPDATE market.balances b
SET amount = b.amount - :reserve, version = b.version + 1, updated_at = now()
FROM market.ledger_accounts la
WHERE la.id = b.ledger_account_id
  AND la.account_id = :account_id AND la.asset_type = 'CNY' AND b.bucket = 'available'
  AND b.amount >= :reserve
RETURNING b.amount;
-- 同事务：写 reservation、freeze ledger_tx + 分录、更新 frozen、订单、engine_commands
```

- 多账户事务按 `ledger_account_id` 升序加锁；死锁 / 序列化失败有限重试；唯一约束冲突按已处理回读：`orders(account_id, client_order_id)`、`ledger_tx(market_id, idempotency_key)`、`order_fills(trade_id, order_id)`、`settlement_tasks(event_id)`。

**引擎单写者 + fencing**：

```sql
UPDATE market.shard_leases
SET updated_at = now()
WHERE shard_id = :shard AND leader_id = :leader AND epoch = :epoch AND expires_at > now()
RETURNING epoch;
-- 0 行 => 失去租约，放弃本批并退出 leader；同事务写 journal / 订单 / 成交 / 清算任务 / outbox
```

选主：`UPDATE ... SET leader_id=:me, epoch=epoch+1, expires_at=now()+interval '5 seconds' WHERE shard_id=:shard AND (expires_at < now() OR leader_id=:me) RETURNING epoch`；成功后从快照 + 日志重放再处理 pending；`SIGSTOP` 模拟僵死旧 leader 恢复后写失败。

**清算幂等**：`INSERT INTO market.settled_events (event_id, processed_at) VALUES (:event_id, now()) ON CONFLICT (event_id) DO NOTHING RETURNING event_id`；返回空直接 ack；否则锁账户（升序）、校验预留、写分录、更新余额 / 持仓 / 批次 / `order_fills`、写 `ledger_tx`（`idempotency_key='settle:'||fill_id`）；失败整事务回滚重试。终态释放幂等键 `release:<order_id>:<terminal_engine_seq>`，只释放 `remaining`。

**调整请求**：事务外校验管理员 / 幂等 / 对象 / 关联事件；事务内锁相关账本账户，读取 `before_balance`，校验符号 / 范围 / 复式平衡，写 `adjustment_requests`（`validated`）→ 写 `ledger_tx`（`adjustment`、`adjust:id`）+ 平衡分录 → 更新投影 → 回填 `after_balance` → 写 `admin_audit` → `applied`；无直接改余额 / 持仓 / 成交分支；投影异常走 `projections/rebuild`。首版 `approval_required=false`；未来审批只加状态不改分录结构。

### 5.4 分区、归档与迁移

- 日终归档（可延）：`engine_journal` / 当日订单 / 成交 / 账本快照导出 Parquet，热表保留最近 N 日；历史查询按 `market_id`。
- 分区：大表按月或赛季分区；先 S3 量测再启用；查询路径按 `(market_id, account_id, created_at)` / `(shard_id, seq)` 建索引。
- 连接池：`pgxpool` 按角色（API / Engine / Settler / Controller / Reconciler）独立池上限；设置 `statement_timeout`、`idle_in_transaction_session_timeout`。
- 迁移：新 schema 版本化 SQL（`goose` / `golang-migrate`），迁移文件入库、CI 校验版本；与现有 Python `SCHEMA` 互不干扰。

### 5.5 S1c 持久化实现约定（v5.4）

- **迁移落点**：`00002_market_core.sql` 按 §5.2 建齐全表；`market/migrations/embed.go` 嵌入 SQL，`market/internal/marketpg/migrate.go` 以 goose 兼容格式解析 `-- +goose Up` 并按版本在单事务内执行、记录 `market.schema_migrations`（重复执行幂等；不依赖外部 CLI）。在 §5.2 列之外补充的实现列：`position_lots.lot_seq`（FIFO 顺序）、`position_lots.cost_basis_remaining`（剩余成本基准）、`trades.engine_trade_id`、`settlement_tasks.engine_event_id` / `trade_id` / `order_id`、`adjustment_requests.contra_ledger_account_id`。账本账户、成交、订单成交与清算事件 UUID 由命名空间 + 名称确定性派生（SHA-1 形状 UUID），重试 / 恢复映射同一主键。
- **准入事务（`marketpg.Service.SubmitOrder`）**：读取市场 / 账户 / 标的使用 `FOR SHARE` 与阶段命令、停牌更新串行；先以 `(account_id, client_order_id)` 唯一索引占位：同键同请求指纹返回既有订单（`Replayed=true`），同键异体返回冲突（`CLIENT_ORDER_ID_CONFLICT`）。结构非法直接报错不落订单；业务拒绝（阶段、账户状态、未知/停用/停牌标的、无有效日度涨跌停、整手、价格带、集合竞价市价单、资金/可卖不足、T+1）落 `orders.status=REJECTED` + `RISK_REJECT` 事件（无预留 / 无账本事务 / 无引擎命令），同键重放返回同一拒绝单。通过后按 `ledger_account_id` 升序锁余额、冻结（买单 `限价×数量+费用上限`；卖单 FIFO 可卖批次 `sellable_date ≤ trade_date` 冻结股票 + 费用现金兜底，同账户安全可用量不足时区分 `REJECT_T1` 与 `REJECT_INSUFFICIENT`），写 `FREEZE_*` 账本事务 / 分录、`reservations` / `reservation_lots`（卖单更新 `position_lots.frozen_qty` 与 `positions.available/frozen`）、订单 `reservation_id`、`QUEUED` 事件、`engine_commands` 的 `SUBMIT_ORDER`，全部同一事务提交。
- **撤单（`RequestCancel`）**：按归属与市场锁订单行 `FOR UPDATE`；已 `CANCELLED` 幂等成功、`PENDING_CANCEL` 幂等返回、`FILLED/EXPIRED/REJECTED` 返回不可撤（409 语义），`QUEUED/OPEN/PARTIALLY_FILLED` 置 `PENDING_CANCEL` + 追加 `CANCEL_REQUEST` 事件 + 同事务写 `CANCEL_ORDER` 命令。引擎处理撤单命令时输出 `CANCEL_EXECUTE` / `CANCEL_REJECTED`；引擎日志保留完整状态转移，落库 `order_events` 时不再重复 `CANCEL_REQUEST`。若成交与撤单竞争（订单在库里已是 `PENDING_CANCEL` 但引擎先处理了更早的成交命令），落库事件按状态机映射为合法路径（`PARTIAL_FILL` 保持 `PENDING_CANCEL`、`FULL_FILL` 到 `FILLED`、终止类到 `CANCELLED/EXPIRED`），订单在终态前保持 `PENDING_CANCEL`。
- **引擎宿主（`marketpg.EngineHost`）**：每 shard 单 leader；抢租约 `epoch+1`（过期或同 leader 才可更新），每命令事务先 fencing 守卫 `UPDATE shard_leases SET updated_at=now() WHERE shard_id/leader_id/epoch 匹配 AND expires_at > now()`，0 行返回 `ErrLeaseLost` 且不写任何数据；`engine_commands` 按 `ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED` 取一条；同一事务写 `engine_journal`（每命令一行，`event_type=命令类型`，`payload=JournalEntry`）、受影响 `orders` 最终状态、`order_events`、`trades`、`order_fills`（pending 占位）、`settlement_tasks`、`symbol_days` / `market_symbols.last_price`，并按 `SnapshotEvery` 生成 `engine_snapshots`（规范 JSON + `state_hash=SHA-256`）。首次 fenced 命令前落 `seq=0` 初始快照，保证恢复无需猜测初始阶段。恢复流程：校验最新快照 `state_hash` → `RestoreSnapshot` → 读取 `seq > 快照seq` 的日志、`ReplayEntries` 校验输出与 seq 连续；无快照时按市场当前阶段与 `symbol_days` 构建配置并从 seq 1 重放；快照哈希不符、日志断号或重放不一致显式报错（fail closed），不静默继续。
- **清算（`marketpg.Settler`）**：按 `(shard_id, engine_seq, id)` 顺序 `FOR UPDATE SKIP LOCKED` 取 pending `settlement_tasks`；以 `settled_events(event_id)` 唯一约束先占位，冲突即视为已处理直接 ack（不改余额）；每任务单事务原子：`SETTLE_TRADE` 锁成交 / 双边预留 / 双边成交明细，按该订单**已清算成交**重算订单级累计费用并求本笔增量（`domain.AdvanceOrderFees`），按 `ledger_account_id` 升序锁账户、校验预留足够、写 `SETTLE_TRADE` 平衡分录（卖方净得为负时从卖单冻结费用兜底）、更新买卖预留剩余、成交 / 明细费用与结算引用、买方 T+1 锁定批次（`sellable_date` 取 `trading_days` 下一交易日，缺失回退 `trade_date + 1 天`、批次成本含买方费用）、卖方 FIFO 批次消耗 / 成本基准 / 已实现盈亏与 `positions`；`RELEASE_RESERVATION` 释放剩余现金 / 证券并回补卖单批次冻结与 `positions` 冻结量，剩余为 0 时不写释放账本事务；失败事务回滚并记录任务 `attempts/last_error`。
- **对账（`marketpg.Reconciler`）**：写入 `reconciliation_runs`（running → passed/failed + summary）与逐条 `reconciliation_breaks`；I1 每账本事务分资产平衡；I2 参与者余额非负；I3/I4/I10 余额 = 分录投影、批次 → 持仓 / 证券三层桶、卖单预留分摊 / 冻结一致、未终态订单预留 held / 终态 released、冻结现金 = held 预留剩余；I5 未终态买单冻结现金覆盖剩余最大占用（含剩余费用额度）；I6 `filled_qty = Σ order_fills.qty`、终态剩余 0、订单事件链符合状态机；I7 每笔成交恰有一个 `settle_trade` 事务、成交明细已结算且关联事务正确、每成交两条明细、done 任务均有 `settled_events`、无 failed 任务，日终 / 赛季关闭无 pending 任务；I8 引擎日志 seq 从 1 连续、快照哈希 / 恢复合法、最新快照 + 日志尾重放通过且引擎不变量成立；I9 成交价在当日涨跌停带、数量整手、卖单只消耗 `sellable_date ≤ trade_date` 批次；I11 订单幂等键 / 账本幂等键唯一；I12 全市场按资产守恒；I13 已收盘 / 赛季关闭时无未终态订单、无 held 预留、无未完成清算任务；I14 已应用调整请求必须有对应 `adjustment` 账本事务且关联请求 id、审计记录齐全、无无主调整事务。
- **调整与投影重建（`ApplyAdjustment` / `RebuildProjections`）**：调整仅追加、仅操作 `available` 桶；现金对偶 `cash_issuer`、证券对偶 `securities_issuer:<symbol>`；同 key 同参数幂等返回，异参冲突；超额扣减 / 冲突原子回滚且不占 key；证券正调整创建可卖批次并加持仓，负调整按 FIFO 消耗可用批次并减持仓；`before_balance` / `after_balance` 记录 `{target, contra}` 桶快照；写 `ledger_tx`（`adjustment` + `adjustment_request_id`）/ 分录 / 审计 `ADJUSTMENT_APPLIED`。投影重建不改 `ledger_tx/ledger_entries/position_lots`：`balances` 由分录重算、`positions`（含 `realized_pnl`）由批次重算并修正索引 / 行，记差异与审计 `PROJECTIONS_REBUILT`。
- **基础监控（`marketpg.Surveillance`）**：按交易日 / 账户聚合 `order_count` / `cancel_count` / `cancel_rate` / `trade_count` / `volume` / `max_order_value` / 最大单标的持仓占比 / 最大单标的成交参与率 / `self_trade_attempt_count` / 告警列表，upsert `surveillance_daily`；撤单率（默认 ≥80% 且订单数 ≥5）、自成交尝试（默认 ≥1）、大额单（默认关闭，可由调用方阈值开启）触发时按账户 / 交易日 / 告警类型只追加一次 `surveillance_alerts`（`action_taken=warn`）。S1c 仅基础指标与告警；S2 扩展行为约束 / 暂停与 AI 校准阈值。

### 5.6 S1d API / 鉴权 / WS / 赛季骨架实现约定（v5.5）

- **Go 服务与鉴权**：`market/internal/httpapi` 提供最小 HTTP 基础（`net/http` 路由、request_id、recover、JSON 日志、CORS、`/healthz`、`/readyz`、`/metrics`），不重复造第二套网关 / 总线。鉴权复用现有会话：`JWT_SECRET`（≥32 字节）HS256 验签，token 取 `qs_session` cookie 或 `Authorization: Bearer`；校验 `exp` / `iat`、`sub`（用户 id）、`ver` 与 `public.users.token_version` 一致；每次请求读取 `public.users` 的 `id/email/role/token_version`（角色不进 token，改角色即时生效）。缺失密钥 503；未登录 / 过期 / 已撤销 401；非 admin 访问 `/api/v1/admin/market/...` 403；越权与他人订单同 404；`user_id` 仅来自已验签会话，绝不从 body 取。首版所有 `/api/v1/market/...` 与 `/api/v1/admin/market/...`（以及 WS 升级）强制登录。`X-Request-ID` 透传或生成 UUID，所有响应带 `X-Request-ID`，错误体按 §6.1 含 `request_id`。
- **REST 读模型**：全部直接读 PG 投影 / 账本 / 行情日表；列表统一 `items` + `next_cursor`，`limit` 默认 50（行情成交默认 100）最大 200；游标为不透明字符串（订单用最后订单 id，成交 / 流水 / 调整用 `(created_at, id)`，持仓用 `symbol`，参与者用 `account_id`，排行榜用偏移）。`GET orders/{id}` 与 `events` 强制归属（管理员也不同路径读他人订单，管理面只读对账 / 调整 / 监控）；订单与事件 API 的 `status` / `from_status` / `to_status` 用小写（`queued` / `open` / `partially_filled` / `pending_cancel` / `filled` / `cancelled` / `expired` / `rejected`），DB 仍存大写；响应带中文 `status_label`；事件 `payload` 原样返回。账户摘要（`me/account`）实时计算现金桶、`Σ total_qty × mark` 市值（`mark` 取当日 `symbol_days.close` → `market_symbols.last_price` → `prev_close`）、总资产、买力（= 可用现金）、绝对收益（8 位小数比率，不外推）、归一化收益（10 位小数比率，`active_days=0` 为 `null`）、`active_days` / `season_days` / `sample_sufficient`；`avg_cost_cents` 为剩余批次成本基准 / 剩余股数四舍五入展示值，`cost_basis_cents` 为精确值。`me/ledger` 返回账本事务级分录摘要（只含本人账本账户）。`me/equity` 读 `account_equity_daily`（支持 `from` / `to` / `limit`）。`me/seasons` 按用户跨赛季聚合（无日终快照时用实时摘要）。`leaderboard` 实时按账户计算，支持 `metric=normalized_return`（默认）/ `absolute_return` / `risk_adjusted`，样本充足行给 `rank`、样本不足行单列在同数组尾部且 `rank=null`，每行带 `active_days` / `sample_sufficient`。`participants` 仅返回昵称、`human/ai`、AI 身份 / 风格标签，不返回 `user_id` / 邮箱 / AI 配置 / 种子。`settlement-report` 未 `settled` 返回 409 `SEASON_NOT_SETTLED`，已结算返回不可变报告 + hash。
- **下单 / 撤单请求响应**：`POST /{id}/orders` 成功新建返回 201（业务拒绝也返回 201 且 `status=rejected` + `reject_code` / `reject_reason`）；同 `client_order_id` 同指纹返回 200 + `replayed=true` 与同一订单；同键异体 409 `CLIENT_ORDER_ID_CONFLICT`；结构 / 类型非法 422 `VALIDATION_FAILED`；未加入赛季 409 `ACCOUNT_NOT_JOINED`。订单响应字段与 §6.2 示例一致（`price` 整数分；`reservation.cash_cents` / `security_shares` 为当前剩余预留；`created_at` 毫秒 ISO-8601 UTC）。`POST /orders/{id}/cancel` 要求 `Idempotency-Key`；已 `CANCELLED` 返回 200；`PENDING_CANCEL` 幂等返回；`FILLED/EXPIRED/REJECTED` 返回 409 `ORDER_NOT_CANCELABLE`（`detail.status` 为小写终态）；不存在或非本人 404 `ORDER_NOT_FOUND`。`POST /{id}/accounts`、策略绑定、调整请求要求 `Idempotency-Key`（缺失 400 `IDEMPOTENCY_KEY_REQUIRED`）；加入赛季仅 `preopen` / `trading` 可开，重复调用返回既有账户（200 + `replayed=true`）。
- **赛季骨架（管理面，审计）**：`POST /api/v1/admin/market/markets` 创建 `draft` / `pre_open` 市场：校验 `start_date` / `end_date` 为交易日（显式 `trading_days` 或 `MARKET_CALENDAR_PATH` / 仓库冻结日历）、跨度 ≤ 8 周、标的使用 `domain.ValidateSymbol` fail closed 且显式正整数 `issued_shares` / `float_shares`、涨跌停由 `LimitBandFor` 生成；写入冻结 `rules` 默认快照（真人初始资金 100,000,000 分、费率版本、整手、自成交 `cancel_passive`、样本阈值、默认排行、`decision_time=pre_open`、`season_weeks=8`）；写 `trading_days`（`scheduled`）与审计 `MARKET_CREATED`。`open`：`draft` / `preopen` → `preopen`（`phase=pre_open`）或 `trading`（`phase=opening_auction|continuous`，默认 `continuous`），校验标的与发行配置齐全，标记当日 `trading_days` `open`，每 shard 入队 `SESSION_PHASE`，审计 `MARKET_OPENED`，已 `trading` 幂等返回。`phase`（S1d 骨架手动阶段切换：`opening_auction` / `continuous` / `lunch_break` / `closing_auction`）写 `markets.phase`、`trading_days.phase`、每 shard `SESSION_PHASE` 与审计 `MARKET_PHASE_CHANGED`；S2 由 Controller 时钟接管。`pause` 将阶段置 `lunch_break`（新单拒绝、已有挂单保留），审计 payload 记录 `previous_phase`；`resume` 恢复暂停前阶段并审计。`close`：阶段置 `closed`（走收盘竞价 / 过期）、每 shard 入队 `SESSION_PHASE(closed)` 与 `EXPIRE_DAY`，等待 / 驱动引擎与清算队列清空后，为全部账户写 `account_equity_daily`（`absolute_return_pct` / `normalized_return_pct` / `drawdown_pct` 存小数比率；`fees_paid` / `turnover` 取累计成交明细），标记当日 `trading_days=closed`，运行 Surveillance 与 `Reconciler(scope=daily)`，审计 `MARKET_DAY_CLOSED`；最后交易日将 `status` 置 `closed` 并写 `freezing_at`（`settled_at` / 结算报告留 S2）；重复调用幂等（`replayed=true`）。`settle`、赛季报告生成、AI 配置、赛季推进 / 跨日 T+1 解锁调度属 S2；S1d 不提供任何直接改余额 / 持仓 / 成交的路由。
- **管理 / 运维端点（S1d 落地范围）**：`open` / `phase` / `pause` / `resume` / `close`、`symbols/{symbol}/halt|resume`（审计）、`reconcile`（`scope=on_demand`，返回 `run_id`）、`reconciliations/{run_id}`、`adjustment-requests`（POST 调 `ApplyAdjustment`，GET 分页查询含前后余额）、`projections/rebuild`（必须给 `reason`，调 `RebuildProjections`）、`surveillance`（只读 `surveillance_daily` / `surveillance_alerts`）、`engine-status`（lease / epoch / 最近日志 seq / 待处理命令与清算任务）、`markets/{id}/settlement-report`（只读）。`engine-status` 与 `close` 的本地驱动在 S1d 由 `market-core api` 进程内 `LocalWorker` 提供（单机单进程骨架）；S1e 拆分多进程角色后由 Controller / Engine / Settler 进程承担，不能把本地单进程骨架写成多机 HA。
- **WebSocket（S1d 基础）**：`GET /api/v1/market/ws?market_id=<uuid>`，升级前强制登录（cookie 或 Bearer），默认取最新活跃 / 最新市场；每连接最多 32 个频道；消息信封 `{type, channel, seq, ts, data}`；客户端 `subscribe`（`channels` + `last_seq` 支持对象或标量）/ `unsubscribe` / `resync` / `ping`。频道 `book.{symbol}` / `trades.{symbol}` / `bars.1m.{symbol}` / `market.status` / `private.orders` / `private.account`；私有频道按会话账户隔离并带 `event_id`、`order_id`、`status`、`filled_qty`、`reserved` 摘要。每频道在进程内维护单调 `seq`（从 1 起）与最近 N 条历史（默认 256）；订阅无 `last_seq` 或 `resync` 返回 `snapshot`，后续变更推 `delta`（S1d 中 `book` / `bars.1m` 的 `delta` 为当前完整档位 / 窗口状态，`trades` / `private.orders` 为新增成交 / 订单事件批次）；`last_seq` 落后超出历史窗口或大于当前 `seq` 返回 `resync_required`；慢消费者丢弃增量并标记 desync，随后收到 `resync_required`，禁止无限缓冲；心跳 15–30s。S1d Hub 为单实例进程内轮询 PG（默认 200ms）；S4 多实例扇出再经 NATS，不把 S1d 进程内 Hub 说成多机推送。
- **策略绑定（S1d 基础）**：`POST /{id}/me/strategy-bindings` 校验当前用户账户、`strategy_id` + `strategy_version` 归属当前用户且版本存在、`backtest_run_id` 归属当前用户且记录的 `strategy_id` / `strategy_version` 与绑定一致、报告含 `metrics` 与 `equity_curve`、带 `task_id` 时任务状态为 `done`、`decision_time=pre_open`、`mode=daily_open`；一账户一活跃绑定（重复相同绑定幂等返回，不同绑定 409 `STRATEGY_BINDING_CONFLICT`）；删除为软撤销（`revoked`），不影响已提交订单。S2 接策略运行器按交易日历生成订单。
- **配置与观测**：`market-core api` 读取 `MARKET_DATABASE_URL`（必填）、`JWT_SECRET`（必填，≥32 字节）、`MARKET_HTTP_ADDR`（默认 `127.0.0.1:8090`）、`MARKET_CORS_ORIGINS`（默认本地 3001）、`MARKET_CALENDAR_PATH`（可选）、`MARKET_WS_HISTORY` / `MARKET_WS_POLL_INTERVAL`（毫秒，默认 200，可选）；启动执行 / 校验版本化迁移；`/metrics` 暴露 HTTP 请求计数、WS 连接 / 消息 / 丢弃计数等基础指标；JSON 访问日志带 `request_id` 不打印 token / 密钥。

### 5.7 S1e 多进程角色、故障演练与终端实现约定（v5.6）

- **角色进程**（`market/internal/roleproc`，入口 `market-core <role>`）：`api`（`MARKET_LOCAL_WORKER` 默认 `1` 保持单进程便捷；设 `0` 时关闭进程内引擎 / 清算驱动，收盘只请求并等待 controller，`MARKET_CLOSE_WAIT_MS` 默认 10000；`MARKET_HTTP_ADDR` 支持 `127.0.0.1:0` 并在监听后输出 `READY api http://…`）、`engine`（按 pending `engine_commands` 发现 market / shard，抢占并续租 shard lease，`EngineHost` 从最新快照 + 日志尾恢复并处理 pending；`MARKET_ENGINE_ID` / `MARKET_LEASE_TTL_MS` / `MARKET_SNAPSHOT_EVERY` / `MARKET_ENGINE_POLL_MS` / `MARKET_ENGINE_BATCH`；失去 lease 或 fencing 失败立即退位）、`settler`（循环 `Settler.ProcessAll`，`MARKET_SETTLER_ID` / `MARKET_SETTLER_POLL_MS`）、`controller`（轮询 `MarketsAwaitingFinalize` 并调 `FinalizeCloseDayIfReady` 幂等定稿；行锁 + `trading_days.status` 防重复；`MARKET_CONTROLLER_ID` / `MARKET_CONTROLLER_POLL_MS`）、`reconciler`（`MARKET_RECONCILER_ID` / `MARKET_RECONCILE_INTERVAL_MS`，跳过 draft 与收盘定稿中的市场，首轮 `startup` 后续 `on_demand`，`triggered_by=reconciler:<id>`）。角色为**本地单机多进程**、共享 PG 为唯一真源；不是多机 HA。
- **日终收盘拆分**：`RequestCloseDay` 写阶段 `closed` / `closing_freezing` + 入队 `SESSION_PHASE(closed)` / `EXPIRE_DAY` + 审计；`FinalizeCloseDayIfReady` 在无 pending 命令 / 清算任务后写权益快照、标记 `trading_days=closed`、运行 Surveillance 与 `Reconciler(daily)`（`triggered_by=controller:<id>`）；controller 负责后者。远程模式 API `WaitForDayClose` 等到交易日 `closed` 且存在 daily 对账结果后返回 200，超时返回 503 `CLOSE_PENDING`；重试幂等。`CloseMarketDay` 单进程路径保持原行为。`MarketsAwaitingFinalize` 同时拾取「交易日已关闭但缺 daily 对账」的崩溃恢复场景。
- **启动迁移并发**：`marketpg.Migrate` 使用 PostgreSQL session advisory lock 串行化多角色同时启动时的 schema / 迁移引导；重复执行幂等。
- **最小前端交易终端**（`/market`：`app/(app)/market` + `components/market/*` + `lib/market.ts` / `lib/market-api.ts`）：登录后可见；赛季选择 / 状态 / 剩余交易日；未入市可看行情与订单簿，加入赛季（`Idempotency-Key`）获得 100 万模拟资金；账户摘要（可用 / 冻结 / 市值 / 总资产 / 买力 / 绝对与归一化收益 / 样本提示）；标的列表与摘要；订单簿买卖档 + 最新成交；委托表单（买卖、限价 / 市价、DAY / IOC、元→分、整手 100 股、预估费用与冻结 / 净得、后端拒绝原因内联）；我的订单（状态筛选、撤单、加载更多）、持仓、成交明细、资金流水（账本事务分录）；WebSocket 订阅 `market.status` / `book.{symbol}` / `trades.{symbol}` / `private.orders` / `private.account`（seq 单调，私有消息触发 REST 重拉，断开退避重连 + 轮询兜底）；不做乐观账本更新、不做图表（图表留 S2 按 dataviz 另行评审）；市场 API 默认端口 8090（`NEXT_PUBLIC_MARKET_API_PORT` / `NEXT_PUBLIC_MARKET_API_BASE` 覆盖），CSP `connect-src` 同步放行 8090 http / ws；同账户自成交仍按 `cancel_passive` 撤被动方（对手方须为其他账户）。
- **验证**：`market/internal/roleproc/multiproc_test.go` 真 PG 起 5 个独立 OS 进程（api / engine / settler / controller / reconciler）完成双边成交 → SIGKILL engine 后排队命令恢复处理（lease 过期接管 + 快照 / 日志连续）→ SIGKILL settler 后 pending 清算排空 → SIGKILL API 后新 API 读回一致账户 / 持仓 / 流水 → API→engine / settler→controller 远程收盘并 daily 对账 0 差异；前端 vitest 纯函数测试与 Playwright 真实浏览器核对（加入、买入、撤单、卖出、成交费用 37.50 / 75.00、持仓 900 可用 + 100 锁定、流水分录、账户现金 / 总资产与后端一致）；S1 验收记录见私有 `docs/private/Pn-n/P6-Sm/P6-S1-验收.md`。
- **已知边界（S1）**：本地单机多进程不等同多机 HA；`shard_leases` / `engine_journal` / `engine_snapshots` 以 `shard_id` 为键，单库多赛季共存时需在 S2 分配不冲突的 shard_id 或调整复合键；WS 仍为进程内轮询 PG（无 NATS 扇出 / outbox）；`ai` / `surveillance` 进程角色待 S2。

### 5.8 S2a 多交易日、赛季结算与多赛季隔离实现约定（v5.7）

- **迁移 `00003_market_s2a.sql`**：`engine_journal` PK 改 `(market_id, shard_id, seq)`、`engine_snapshots` PK 改 `(market_id, shard_id, seq)`、`shard_leases` PK 改 `(market_id, shard_id)`（同库多赛季可各自使用 `shard_id=0..n`，不改 API 中 `shard_id` 的每市场含义）；`EngineHost` 的租约 / fencing / 快照查询带 `market_id`，`ON CONFLICT` 使用复合键。新增 `markets.phase_started_at TIMESTAMPTZ NOT NULL DEFAULT now()`（阶段开始时间，时钟用）；`position_lots.unlocked_qty BIGINT NOT NULL DEFAULT 0 CHECK (unlocked_qty >= 0 AND unlocked_qty <= qty)`（T+1 解锁进度；存量回填：`sellable_date <= 市场当前 trade_date` 的批次 `unlocked_qty = qty`，买入锁定批次为 0）；`trades.sell_realized_pnl BIGINT NOT NULL DEFAULT 0`（该笔成交卖方按 FIFO 批次计算的实现盈亏，供胜率统计；由 `Settler` 在既有 `UPDATE trades` 中写入）；`engine_commands.command_type` CHECK 增加 `NEW_DAY`。
- **引擎跨日 `NEW_DAY` 命令**：仅当引擎当前 `phase=closed` 且无未终态订单时有效（否则显式错误，fail closed）；payload 携带新交易日与每标的 `prev_close` / `limit_up` / `limit_down` / `halted`（标的集合须与当前一致）；处理时重置各标的当日状态（开高低收 / 量额 / 成交笔数清零、`last_price=0`、`halted` 取配置），清空内存订单 / 优先队列 / 幂等索引（前一交易日订单已全部终态，历史在 PG），`tradeDate` 更新为 new、`phase=pre_open`，`seq` 继续递增并记日志 `NEW_DAY`（重放确定性相同）。快照只含当前交易日订单。
- **交易日推进（`AdvanceTradingDay` + `POST /api/v1/admin/market/markets/{id}/next-day`，管理员）**：前置 = `status='trading'`、当前 `trading_days.status in ('closed','settled')`、当前日 daily 对账通过、无 pending 命令 / 清算任务 / 未终态订单 / held 预留；取下一 `scheduled` 交易日（无 → 409，赛季结束走结算）。同事务：每标的次日 `prev_close` 取「当日 `symbol_days.close` → `market_symbols.last_price` → 当日/配置 `prev_close`」，`LimitBandFor` 生成次日 `symbol_days`（`status=halted` 当且仅当标的当前 halted）并更新 `market_symbols.prev_close`；更新 `markets.trade_date=次日`、`phase='pre_open'`、`phase_started_at=now()`、`phase_seq+1`、`trading_days` 次日 `status='open'` / `opened_at` / `phase='pre_open'`；执行 T+1 解锁；每 shard 入队 `NEW_DAY`（带该 shard 标的配置）；审计 `TRADING_DAY_STARTED`（含 `trade_date` / `previous_trade_date` / 解锁数量 / shards）。重复调用：当前日已开启且存在对应 `TRADING_DAY_STARTED` 审计 → 200 `replayed=true`；当前日未收盘 / 最后一日 → 409 `MARKET_STATE_CONFLICT`。
- **T+1 解锁**：对 `sellable_date <= 次日` 且 `remaining_qty > unlocked_qty` 的批次，`delta = remaining_qty - unlocked_qty`；批次 `unlocked_qty += delta`；`positions.locked_qty -= delta`、`available_qty += delta`；写 `ledger_tx(unlock_t1)`（`idempotency_key='unlock:<lot_id>'`、`ref_type='position_lot'`）+ 分录（同账户证券账本 `locked -delta` / `available +delta`，零和）；与推进同事务，失败整体回滚。初始发行 / 正调整生成的「立即可卖」批次创建时 `unlocked_qty = qty`，不得被重复解锁。
- **日终指标**：`FinalizeCloseDay` 写 `account_equity_daily` 时按 §2.3 v5.7 口径计算并写入 `turnover`（`Σ price×qty`）、`win_rate`（卖单 `sell_realized_pnl>0` 占比，无卖单 `NULL`）、`sharpe`（日净值收益样本口径，样本不足 `NULL`）；`Settler` 结算时把该笔成交卖方实现盈亏写入 `trades.sell_realized_pnl`。日终快照仍 `ON CONFLICT DO NOTHING` 不可改。
- **赛季结算（`SettleSeason` + `POST /api/v1/admin/market/markets/{id}/settle`，管理员）**：仅 `closed` / `closing_freezing` 且最后交易日已收盘；有 pending 命令 / 清算任务 → 503 `CLOSE_PENDING`。先运行 `Reconciler(scope='season_close')`，除 I1–I14 外执行赛季专项检查：每个参与者账户存在且仅一笔 `genesis_funding` 且金额 = `accounts.initial_capital`、全部参与者有最终日权益快照、全部成交 / 成交明细已结算、无 pending / failed 清算任务、无 held 预留 / 未终态订单（I13）。对账失败：不置 `settled`，写审计 `SEASON_SETTLEMENT_FAILED`，返回 409 `SEASON_SETTLEMENT_FAILED`（`detail.run_id` / `detail.breaks`）。通过后同一事务：生成不可变报告 `SeasonSettlementReport`（`schema_version` / `settlement_id` / 市场与赛季信息 / `trading_days` / `settled_at` / `ranking_metric=normalized_return` / `accounts`（含初始资金、权益、绝对 / 归一化收益、回撤、夏普、胜率、换手、费用、active_days、sample_sufficient、成交量统计、策略版本）/ `leaderboards`（`total` / `human` / `ai` 三榜，行结构同实时榜单）/ 市场统计（成交笔数、成交量额、各标的统计）/ 异常行为摘要 / 对账摘要 / 免责声明）、`leaderboard_snapshots(scope='season_final', ranking_metric='normalized_return', rows=总榜行)`、`report_hash = SHA-256(规范 JSON 报告字节：对象键按字典序、无多余空白，可由返回报告重新计算校验)`；写 `season_settlements`；`markets.status='settled'`、`settlement_id`、`settled_at`；审计 `SEASON_SETTLED`。重复调用（`settled` / `archived`）返回同一 `settlement_id` 且 `replayed=true`；并发由市场行锁 + `season_settlements.market_id UNIQUE` 保护。已结算 / 已归档市场：`GET leaderboard` 读最终快照（允许按 `metric` 重排重排位），`GET settlement-report` 返回不可变报告 + hash。
- **归档（`ArchiveSeason` + `POST /api/v1/admin/market/markets/{id}/archive`，管理员）**：`settled → archived`（写 `archived_at`，审计 `SEASON_ARCHIVED`），幂等；归档 / 已结算后拒绝新单、加入、调整请求、AI 人群变更等写路径；`rebuild` 等投影修复仍只读原始流水。跨赛季：`me/seasons` 返回每赛季字段（含新增 `settlement_id`）与已计算的回撤 / 夏普 / 胜率 / 换手 / 费用；新赛季以新 `market_id` 复用 `POST markets` 创建。
- **压缩交易时钟（Controller 可选，`rules.clock`）**：`rules.clock` 形如 `{"enabled":true,"pre_open_ms":0,"opening_auction_ms":1000,"continuous_ms":5000,"closing_auction_ms":1000,"auto_next_day":true}`，缺省关闭；`Controller` 轮询启用市场，按 `phase_started_at` 已过时长调用既有控制原语：`pre_open → opening_auction → continuous → closing_auction → closed`（收盘调用 `RequestCloseDay` 并交由 controller 幂等定稿）；`auto_next_day=true` 时在当日定稿且对账通过后调用 `AdvanceTradingDay` 进入次日 `pre_open`（最后一日不自动推进，停在 `closed` 待结算）。`lunch_break` 视为管理员暂停，时钟不自动推进；所有阶段变化仍写既有审计。时钟只是控制器触发方式，不改变命令 / 账本语义；本地测试用显式推进原语，不依赖真实等待。
- **多赛季隔离与对账**：同库两个市场各自 `shard_id=0..` 时租约 / 日志 / 快照互不冲突；赛季结算 / 归档后全量对账 0 差异；`Reconciler` 的 I8 重放兼容 `NEW_DAY`；`settled` 后 `markets.status` 只读。

### 5.9 S2b AI Runner、动态人群与公开数据隔离实现约定（v5.8）

- **迁移 `00004_market_s2b.sql`**：`market.ai_population_config` 增 `applied_version INT NOT NULL DEFAULT 0`、`applied_at TIMESTAMPTZ NULL`（记录最近一次在边界实际生效的配置版本）；新增 `market.ai_runner_state (ai_id UUID REFERENCES ai_participants(id), trade_date DATE, decision_seq BIGINT NOT NULL DEFAULT 0 CHECK (decision_seq >= 0), updated_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY (ai_id, trade_date))`（每 AI 每交易日决策序号，用于确定性种子与重启后 `client_order_id` 幂等）。
- **`market/internal/ai` 纯 Go 规则包**（不 import DB / 不调用 LLM / 无外部依赖）：
  - 身份 `Identity`：`retail` / `institution` / `fund` / `capital_player` / `market_maker`；风格 `Style`：`conservative` / `steady` / `aggressive` / `trend` / `contrarian` / `speculative`；校验枚举；展示名复用 `domain.DisplayName`（每组首个 `AI 身份·风格`，后续 `#02`、`#03`…；已退休编号不回收）。
  - `Config`（JSONB 存 `ai_participants.config`，`version` 字段标记参数版本）：`initial_capital_cents`、`max_order_value_cents`、`max_order_qty`（股）、`max_position_ratio_bps`（单标的持仓 / 流通盘，可选）、`max_participation_bps`（可选，S2c 硬约束用）、`max_cancel_rate_bps`（可选）、`decision_interval_ms`（可选）、`params`（风格指标参数覆盖，`map[string]float64`）、`maker`（`market_maker` 必填：`spread_bps` 半价差、`max_spread_bps`、`quote_qty` 每边报价股数、`inventory_target_ratio_bps`、`inventory_max_ratio_bps`、`inventory_skew_bps`、`requote_tolerance_cents`）、`initial_inventory`（做市商可选，按标的显式初始库存股数；缺省按 `inventory_target_ratio_bps × float_shares` 向下取整手）。`DefaultConfig(identity, style)` 返回冻结档 `ai_constraints_v1`（S2b 的 `s2b-baseline` 基线已在 S2e 校准取代，见 §5.12；**不预置 AI 数量**）。
  - 指标（纯函数，收盘序列 + 当日快照）：SMA / RSI / 布林带 / 唐奇安高低点 / 波动率 / 量比；六风格模板产出买 / 卖意图（保守型低波趋势过滤、稳健型 RSI / 布林回归、激进型突破追价、趋势型双均线 / 通道、逆向型超买超卖偏离、投机型量价动量 / 小单高频）；身份决定资金档、单笔价值 / 数量上限、集中度上限、订单类型与频率；做市商按中间价 ± 半价差双边报价、库存偏移统一调价、库存上限停止买方 / 无货停止卖方、按 `requote_tolerance_cents` 仅在旧报价偏离时撤单且撤后当轮不重复下单，保证 bid < ask。
  - 随机：`Seed(marketID, aiID, tradeDate, decisionSeq)` 由 SHA-256 派生 64 位种子 + 内置确定性 PRNG（splitmix64）；`Plan(identity, style, cfg, seed, view)` 对同一输入（含 `view` 切片排序规范化）输出同一 `[]Intent`（`place` / `cancel`）；意图量价受配置上限、涨跌停带、整手、可用资金 / 可卖数量约束，不卖空，非做市商同标的不双边同时下单；卖出只使用 `available_qty`。
- **AI 人群配置 API（管理员）**：
  - `GET /api/v1/admin/market/markets/{id}/ai-population` → `{market_id, targets, version, applied_version, updated_by, updated_at, applied_at, note}`（无配置时 `targets=[]`、`version=0`）；`targets` 项为 `{identity, style, count, config?}`，`config` 可省略（用基线 `DefaultConfig`）；同一 `(identity, style)` 不允许重复项；`count >= 0`、总数上限 1000。
  - `PUT .../ai-population` body `{version, targets, note}`：`version` 必须等于当前版本（首次为 0），否则 409 `AI_POPULATION_CONFLICT`；成功后版本 +1、写 `admin_audit` `AI_POPULATION_UPDATED`；仅 `draft` / `preopen` / `trading` 可改；不改变当前已生效 AI，等边界生效。
  - `GET .../ai-participants`（管理员）：返回 `{market_id, items:[{ai_id, account_id, name, style, identity, status, seed, config, created_at, retired_at}]}`；普通用户 `GET /participants` 不返回配置 / 种子（沿用 S1）。错误码补 `AI_POPULATION_CONFLICT`。
- **边界生效（`ApplyAIPopulationAtBoundary`，在 `OpenMarket` 与 `AdvanceTradingDay` 同事务内调用）**：仅当 `ai_population_config` 存在且 `applied_version < version` 时执行；按 `(identity, style)` 期望数量对齐现有非退休（`active` / `paused`）AI：
  - 新增：生成 `ai_id`、`accounts(owner_type='ai', owner_id=ai_id, display_name=name, risk_tier=identity, initial_capital=config.initial_capital_cents, entry_trade_date=边界交易日, status='active')`、`ai_participants(status='active', config=JSON, seed=确定性基数)`；资金必须经 `genesis_funding` 账本事务（`ref_type='funding'`, `ref_id=account_id`, `idempotency_key='genesis:<account_id>'`）；做市商初始库存必须经 `initial_allocation` 账本事务（发行户 → 参与者证券 available）并创建可卖批次（`buy_date=sellable_date=边界交易日`, `unlocked_qty=qty`）与 `positions` 投影；写审计 `AI_CREATED`（含 ai_id / account_id / name / config version / 资金 / 初始库存）；新 AI 自边界交易日生效。
  - 减少：按创建顺序从新到旧置 `ai_participants.status='retired'` / `accounts.status='retired'` / `retired_at`，撤销其未成交订单（入队 `CANCEL_ORDER` 并释放预留；边界时通常已无活跃订单），**持仓与资金保留在账本**（不消失、不凭空转移）；写审计 `AI_RETIRED`；`paused` 保持暂停态。
  - 应用完成更新 `applied_version = version`、`applied_at = now()`，写 `AI_POPULATION_APPLIED`（created / retired / version）；同一版本重复边界调用为 no-op。
- **公开数据隔离视图 `AIPublicView(marketID, aiAccountID)`**：只返回公开行情（市场状态 / 阶段 / 交易日；标的列表 / 状态 / 前收 / 涨跌停 / 最新价 / 当日 OHLCV；聚合盘口最优买卖档及深度；按日模拟 K 线 ≤ 当前交易日）与自身状态（自己现金 / 持仓 / 当日非终态订单 / 权益）；不返回他人账户 / 订单 / 持仓、其他 AI 配置 / 种子、未来交易日数据；仅 `owner_type='ai'` 账户可调用。
- **AI Runner（`AIRunner` + `market-core ai` 角色）**：独立进程轮询有活跃 AI 的市场（`MARKET_AI_ID` / `MARKET_AI_POLL_MS` 默认 500ms），仅在 `status in (preopen, trading)` 且 `phase='continuous'` 时行动；对每个 `active` AI：原子保留当日 `decision_seq`（`ai_runner_state` upsert +1）→ `AIPublicView` → `ai.Plan` → 意图经标准 `Service.SubmitOrder(origin='ai')` / `Service.RequestCancel` 执行；`client_order_id = 'ai:<aiShort8>:<yyyymmdd>:<decision_seq>:<intentIndex>'`（≤64 字符）；业务拒绝计入结果不崩溃，单 AI 错误不阻塞其他 AI；跳过暂停 / 退休账户；阶段不可交易或市场不存在时不消耗 `decision_seq`。**AI 与真人同准入 / 冻结 / 风控 / 撮合 / 清算 / 费率，无特权**；零 LLM 调用。
- **验证**：纯包同种子同视图同 `decision_seq` → 同意图；6 风格 × 5 身份全组合意图合法（整手 / 价格带 / 上限 / 不卖空 / 非做市不同时双边）；做市商双边报价 / 库存偏斜 / 库存边界 / 撤单替换；`AIPublicView` 信息隔离（不含他人账户 / 配置 / 未来数据）；动态人群边界注资 / 初始库存 / 退休不消失 / 乐观锁 / 审计；真实 PG 下 AI 订单走统一成交 -> 费用 / 持仓 / 清算 / 对账 0 差异；`-race` 通过。

### 5.10 S2c 准入前约束、Surveillance 扩展与暂停恢复实现约定（v5.9）

- **迁移 `00005_market_s2c.sql`**：`market.surveillance_daily` 增 `max_symbol_position_ratio NUMERIC(10,4) NOT NULL DEFAULT 0`（单标的持仓股数 / 流通盘 的最大值；既有 `max_position_ratio` 保持市值 / 权益口径不变）。
- **市场规则配置（`markets.rules` 可选对象；缺省不启用硬约束 / 保持默认监控阈值）**：
  - `risk_limits`：`{ "default": RiskLimits, "by_risk_tier": { "<risk_tier>": RiskLimits } }`；`RiskLimits = { "max_order_value_cents", "max_order_qty", "max_position_ratio_bps", "max_participation_bps", "max_cancel_rate_bps" }`（0 / 缺省 = 不限）；生效值 = `default` → `by_risk_tier[accounts.risk_tier]` 覆盖；对 `owner_type='ai'` 账户再与其 `ai_participants.config` 的对应字段取更严格值（非零最小值），即市场全局上限兜底 + AI 校准阈值收紧；真人默认 `risk_tier='standard'`，AI `risk_tier=identity`。
  - `surveillance`：`{ "cancel_rate_warn_bps", "cancel_rate_min_orders", "self_trade_warn", "max_order_value_warn_cents", "position_limit_warn_bps", "participation_limit_warn_bps", "order_count_warn", "pause_on_breach" }`；未给的字段用默认（撤单率 8000bps 且订单数 ≥5、自成交尝试 ≥1、其余默认关闭、`pause_on_breach=false`）；单账户生效告警阈值再与其 `RiskLimits`（含 AI config）中 `max_cancel_rate_bps` / `max_participation_bps` / `max_position_ratio_bps` 取更严格值（告警阈值可等于 / 低于硬上限）。
- **准入前硬约束（`SubmitOrder`，校验通过后、冻结 / 预留 / 引擎命令之前；业务拒绝落 `REJECTED` 单 + `RISK_REJECT` 事件 + 告警，不写账本 / 预留 / 命令）**：
  - 新增拒绝码 `REJECT_RISK_LIMIT`（`domain.RejectCode`）；`RISK_REJECT` 事件 payload 含 `reject_code` / `reject_reason` / `detail`（`rule` 与实测 / 阈值字段）；同时在 `surveillance_alerts` 追加 `alert_type='RISK_LIMIT_REJECT'`、`symbol`、`detail`（含 `order_id` / `rule` / 值 / 阈值）、`action_taken='reject'`（每次拒绝一条，只追加）。
  - 判定（生效 `RiskLimits` 非零时）：
    1. 单笔金额：`reserve_price × qty > max_order_value_cents`（限价用限价，市价买单用涨停价 / 市价卖单用跌停价；`reserve_price` 与冻结口径一致）；
    2. 单笔数量：`qty > max_order_qty`；
    3. 单标的累计持仓（仅买入）：`(当前 total_qty + qty) × 10000 > float_shares × max_position_ratio_bps`（`float_shares <= 0` 不启用该条）；
    4. 单标的成交参与率：当日累计 `account_volume / symbol_volume` 已 `> max_participation_bps / 10000` 时拒绝新单（`symbol_volume = 0` 不拒绝；买卖单均适用；只读查询 `trades`，不加额外锁）；
    5. 撤单率不做事前拒绝（由监控告警 / 暂停处理）。
  - 不改变账户状态、冻结、预留或账本；拒绝后同账户仍可下满足限额的订单（例如降低数量 / 换标的或等待参与率不叠加）。
- **Surveillance 扩展（`Surveillance.Run`；`finalizeDayClose` 与周期角色均调用，显式传阈值时保持旧行为）**：加载市场 `rules.surveillance` 与账户有效 `RiskLimits`；扩展指标 `max_symbol_position_ratio`；告警类型 `CANCEL_RATE` / `SELF_TRADE_ATTEMPT` / `MAX_ORDER_VALUE` / `POSITION_LIMIT`（持仓股数 / 流通盘超限）/ `PARTICIPATION_LIMIT`（当日单标的成交参与率超限）/ `ORDER_RATE`（当日订单数 ≥ 阈值），均写入 `surveillance_daily.alerts` 与 `surveillance_alerts`（按账户 / 交易日 / 类型去重，重复运行不重复追加）；`detail` 记录指标值与阈值。`action_taken`：未启用 `pause_on_breach` 为 `warn`；启用时若本次运行触发任一告警且账户仍非冻结 / 非退休，则自动暂停（`action_taken='pause'` + 审计 `ACCOUNT_PAUSED` payload `{auto:true, reason:"surveillance", alert_types, cancelled_orders}`）。读模型 `surveillance_daily` 新列对外可读。
- **暂停 / 恢复**：
  - `PauseAccount` + `POST /api/v1/admin/market/markets/{id}/surveillance/{account_id}/pause`（body 可选 `{"reason"}`）：`accounts.status='frozen'`；若为 AI 则 `ai_participants.status='paused'`（不覆盖 `retired`）；批量撤销该账户全部未终态订单（`QUEUED` / `OPEN` / `PARTIALLY_FILLED` → `PENDING_CANCEL` + `CANCEL_REQUEST` 事件 + 每 shard `CANCEL_ORDER` 命令；引擎 / 清算处理后释放预留）；持仓与资金保留；写 `admin_audit` `ACCOUNT_PAUSED`（人工 `auto:false`、带原因）；已冻结幂等 `replayed=true`；`retired` 账户不可暂停（409）。
  - `ResumeAccount` + `POST .../surveillance/{account_id}/resume`：`frozen → active`，AI `paused → active`（`retired` 不可恢复 409），写审计 `ACCOUNT_RESUMED`；已 active 幂等。
  - 准入已有非 `active` 账户拒绝（`REJECT_INVALID_STATE`，保持既有语义）；恢复后可正常下单；暂停 / 恢复不改账本、持仓、成交，对账 0 差异。
- **周期监控角色**：`market-core surveillance`（`MARKET_SURVEILLANCE_INTERVAL_MS` 默认 5000ms，`MARKET_SURVEILLANCE_ID` 可选）循环对 `status in ('preopen','trading')` 的市场调用 `Surveillance.Run(ctx, marketID, "", nil)`；失败只记录告警日志、不改账本；重复运行由去重逻辑保证不重复告警。
- **验证**：D14 注入——单笔金额 / 数量、买单持仓占比、当日参与率超限 → 订单 `REJECTED` + `REJECT_RISK_LIMIT` + `RISK_REJECT` detail + `RISK_LIMIT_REJECT` 告警，账本 / 预留 / 持仓不变；撤单率 / 自成交尝试 / 持仓 / 参与率 / 订单频率超阈值 → `surveillance_daily` / `surveillance_alerts` 告警 + 幂等；`pause_on_breach` 自动暂停与手工 pause / resume 撤单、审计、冻结期拒绝新单、恢复后可交易、对账 0 差异；AI 配置阈值与市场 rules 取更严格值；角色进程启动与周期运行。

### 5.11 S2d 已回测日线策略 `pre_open` 决策运行器实现约定（v5.10）

- **迁移 `00006_market_s2d.sql`**：新增 `market.strategy_runs`（`id UUID PK`、`market_id`、`binding_id`、`account_id`、`trade_date`、`decision_time='pre_open'`、`status`（`running` / `done` / `failed`）、`symbol`、`signal_count`、`order_count`、`rejected_count`、`signals JSONB`（每个信号含 side / reason / event_id 与映射结果 qty / price_cents / client_order_id / order_id / status / reject_code / reject_reason）、`order_ids JSONB`、`error_code`、`error_message`、`started_at`、`finished_at`，`UNIQUE(binding_id, trade_date)`；索引 `(market_id, trade_date, binding_id)`。
- **Python 内部信号端点**（FastAPI，`POST /internal/market/strategy-decision`，内部 token `MARKET_INTERNAL_TOKEN` 校验 `X-Internal-Token`；未配置 token 时仅允许回环 / testclient，与 RAG 服务同口径；不暴露公网）：
  - 请求 JSON：`strategy_id` / `strategy_version` / `backtest_run_id`、`strategy_name`、`source`（冻结版本源码）、`symbol`（6 位）、`decision_date`（决策交易日）、`anchor_date`（市场首交易日）、`anchor_prev_close_cents`（市场首日前收）、`params`、`market_bars`（市场模拟日线，`trade_date >= anchor_date` 且 `< decision_date`，cents 整数）、`account`（`cash_available_cents` / `equity_cents` / `position_shares` / `avg_cost_cents`）、`lookback_bars`（默认 250，20–500）。校验 `anchor_date <= decision_date`、`market_bars` 全部 `< decision_date` 且不重复；任一条 `>= decision_date` 即 422（PIT fail closed）。
  - PIT 数据装配：Python 数据层读取该标的截至 `anchor_date - 1 天` 的历史 PIT 日线（`adjust=qfq`），将历史序列按 `anchor_prev_close / 历史最后收盘` 等比缩放对齐市场首日前收；与 `market_bars`（cents → 元）按日期合并排序（同一日期以 `market_bars` 为准，历史段严格 `< anchor_date`），过滤 `< decision_date`，取最后 `lookback_bars` 根；无任何 bar → `{ok:false,error:{code:"NO_DATA"}}`。
  - 执行（复用 `app/strategy` 静态检查 / 沙箱 / 隔离 / 三层配额 / 参数归一 / `on_bar` 返回收口）：父进程先 `check_source`（有 error 即拒绝）、`parse_meta` + `params` 校验，再 spawn 沙箱子进程（新 `kind="signals"` 模式）按时间顺序对每根 bar 调用 `strategy.on_bar(ctx)`（`history = bars[:i+1]`、`events=()`、`new_events=()`、`position` / `cash` / `equity` 取请求账户快照，`ctx.position.shares = position_shares`）；仅取**最后一根 bar**（`< decision_date` 的最近收盘）产生的 `Signal` 列表。响应 HTTP 200 信封：成功 `{ok:true, signals:[{side,reason,event_id?}], bars, last_bar_date}`；策略 / 参数 / 静态检查错误 `{ok:false,error:{code:"STRATEGY_REJECTED"|"STRATEGY_CHECK_FAILED"|"PARAMS_INVALID", message, line?}}`；沙箱错误 `{ok:false,error:{code:"SANDBOX_ERROR", kind, message}}`。请求体结构非法为 422。
- **Go 策略运行器（`marketpg.StrategyRunner` + `market-core strategy` 角色）**：
  - 触发：`status in (preopen, trading)` 且 `phase in (opening_auction, continuous)`（`pre_open` 阶段引擎拒单，不触发；首个可交易阶段触发 = 决策时点 `pre_open` 语义，数据上仍严格只用 `< trade_date` 的日线）；对每个 `strategy_bindings.status='active'` 且账户 `status='active'` 的绑定，每个交易日最多一次（`strategy_runs` 唯一键 claim；`running` 超 2 分钟可被重claim；已 `done` / `failed` 不重跑）；账户冻结 / 退休时跳过。
  - 输入装配：源码取 `public.strategy_versions(strategy_id, version_no)`；参数 = 版本 `params` 叠加绑定 `params`（绑定覆盖）；目标标的取 `public.backtest_runs.request->>'symbol'`（缺失回退 `report->'meta'->>'symbol'`；无 / 非法 / 市场标的不存在或非 active → 记 `failed` `BACKTEST_SYMBOL_MISSING` / `SYMBOL_NOT_TRADABLE`）；`anchor_date` / `anchor_prev_close_cents` = 该标的 `symbol_days` 最早一行；`market_bars` = `symbol_days` 中 `trade_date < 当前交易日` 且 `open IS NOT NULL` 的模拟日线（cents）；`account` = 当前可用现金、总权益（现金 + 持仓按当前 mark 估值）、目标标的 `total_qty` 与剩余批次成本均价（cents）。调用 Python 端点（HTTP `MARKET_STRATEGY_ENDPOINT`，超时默认 30s，`X-Internal-Token`）。
  - 信号 → 订单（冻结口径）：仅取最后一根 bar 信号，按顺序处理；`BUY` 仅当该标的当前 `position.total_qty == 0`：预算 `= min(cash_available, floor(equity / N))`（`N` = 市场 active 标的数），价格 = 当日涨停价，数量 = 不超过预算（`price × qty <= 预算`）且满足 `domain.BuyReserveCents(qty, price) <= cash_available` 的最大整手；`SELL` 仅当 `available_qty > 0`：数量 = `floor(available_qty / 100) × 100`（只卖可卖批次，T+1 锁定不卖、不卖空），价格 = 当日跌停价；两者均为 **限价 IOC**（竞价 / 连续均可立即参与，未成交剩余自动撤，等价回测次日开盘成交意图；不追价留隔夜单）；无可用持仓 / 无可用资金或一手都买不起时记 skipped 不发单；不满足限额等业务拒绝由统一准入返回（记 `rejected_count` / `signals` 映射结果，不阻断其他信号 / 绑定）。
  - 订单：`origin='strategy'`，落 `orders.strategy_id / strategy_version / backtest_run_id`（`SubmitOrderRequest` 扩展字段，指纹含策略来源；`origin='strategy'` 时三者必填）；`client_order_id = 'strat:<bindingShort8>:<yyyymmdd>:<signalIndex>'`（≤64 字符）；同账户统一限额 / 限频 / 参与率 / 撤单率 / 暂停约束；策略失败只写该绑定 `strategy_runs.status='failed'` + `error_code/error_message`，不阻塞同账户手工交易、其他绑定或他人。
  - 角色：`market-core strategy`（`MARKET_STRATEGY_ENDPOINT` 必填、`MARKET_INTERNAL_TOKEN`、`MARKET_STRATEGY_POLL_MS` 默认 500ms、`MARKET_STRATEGY_TIMEOUT_MS` 默认 30000、`MARKET_STRATEGY_ID` 可选），轮询 `MarketsWithPendingStrategy` 并调 `RunMarket`；`market-core` 版本 `0.4.0-s2d`。
- **验证**：绑定校验（已有）/ 版本隔离（revoked 不生成、换绑新版本走新版本）；信号端点 PIT 截止（含等于决策日的 bar 被拒 / 历史截断 < anchor / 排序合并 / 前收缩放）/ 状态化回放 / 参数与静态检查错误 / 沙箱错误 / 内部 token；Go 运行器：每日一次幂等、BUY 预算整手与冻结约束、限价 IOC（涨停 / 跌停）、SELL 只卖可卖（T+1 锁定跳过）、策略字段落库、业务拒绝记录、失败隔离（另一绑定额度不受影响 + 手工交易不受影响）、跨日与 `running` 重claim；真 PG 下单 / 清算 / 对账 0 差异；`-race` 通过。

### 5.12 S2e AI 校准、前端完善与 S2 验收实现约定（v5.11）

- **AI 参数冻结 `ai_constraints_v1`**（`market/internal/ai/profiles.go::ConstraintsVersion`，`DefaultConfig` 返回值）：基于 `market/scripts/calibrate_ai.sh` 的本地受控 4 场景矩阵校准（`baseline_1x` / `tight_0p5x` / `candidate_v1` / `loose_1p5x`；2 标的 × 15 交易日 × 4 周期 × 11 个显式 AI 实验参数 + 2 个确定性参考人类账户提供价格路径与流动性消耗）；校准指标与逐场景读数见私有 `docs/private/Pn-n/P6-Sm/P6-S2-AI校准.md` 与 `logs/ai-calibration.json`；实验矩阵显式缩短指标窗口以便 15 日内六种风格可触发，**冻结的 `DefaultConfig` 保留产品默认指标窗口**；脚本使用确定性 UUID 确保非延迟指标可复现。冻结标准（开跑前固定）：资金集中度 top1 ≤ 20%、单一 AI 成交股数占比 ≤ 30%、双边平均价差 ≤ 150 bps、前五档深度 ≥ 4,000 股、最大市场偏离 ≤ 500 bps、告警总数 ≤ 50、平均撤单率 ≤ 10%、对账 0 差异；仅 `candidate_v1` 全部达标。冻结值：散户资金 50 万 / 单笔 5 千 / 500 股 / 持仓 1% / 参与率 2% / 撤单阈值 40% / 间隔 2000ms；机构 150 万 / 8 万 / 3000 / 3% / 8% / 45% / 1500ms；基金 300 万 / 15 万 / 7000 / 4% / 6% / 35% / 2000ms；资本玩家 200 万 / 20 万 / 10000 / 6% / 10% / 60% / 1000ms；做市商 300 万 / 15 万 / 8000 / 8% / 30% / 70% / 500ms，做市半价差按风格 30/35/45/50/50/65 bps，`max_spread_bps=180`，`quote_qty=1200`，库存目标 100 bps / 上限 500 bps / 偏斜 50 bps。冻结样例 `market/internal/ai/testdata/ai_constraints_v1.json`（30 组合）由 `TestFrozenConstraintsV1Sample` 防漂移；**不设默认 AI 数量，不作容量定档**（S3 定）。
- **读模型 / API 补全**：
  - `GET /api/v1/market/{id}/me/strategy-bindings`：登录用户本人账户的策略绑定列表（`{items:[StrategyBindingView]}`；active 在前、其后按创建时间倒序；含 revoked 历史；未入市 404 `ACCOUNT_NOT_FOUND`）。
  - `GET /api/v1/market/{id}/leaderboard` 新增可选 `owner_type=human|ai`（服务端过滤后重算 `sufficient_count` / `insufficient_count` 再分页；其他值 422 `VALIDATION_FAILED`）。
  - `GET /api/v1/market/{id}/settlement-report` 对 `archived` 市场同样返回不可变报告（修正 S2a 归档后只允许 `settled` 的缺口；未结算仍 409 `SEASON_NOT_SETTLED`）。
  - 回测 API 摘要 / 详情补充 `strategy_id` 与 `strategy_version`（供前端按策略版本筛选已回测验证记录；历史记录可为 null）。
- **前端 `/market` 工作台**：保留交易终端并新增二级视图页签（`?market=<id>&view=terminal|leaderboard|season-report|history|bindings|participants`；视图 / 赛季写回 URL，`history.replaceState` 不刷页；深链初始不提前清空 `market` 参数）：
  - 交易终端：在 S1e 基础上新增「日 K 线」（模拟日线 `bars?interval=1d`，Lightweight Charts 空心涨 / 实心跌 + 既有 `--up`/`--down`，单 y 轴、十字准线；表格孪生）与「我的净值曲线」（`me/equity`，ECharts 单序列折线 `--series-1` 2px、单 y 轴、tooltip；表格孪生）；图表与表格切换使用不同 React key 防止 ECharts / Lightweight Charts 清理 DOM 时复用节点。
  - 排行榜：指标（归一化 / 绝对 / 风险调整夏普）、分组（全部 / 真人 / AI）、样本充足正式榜与样本不足单列、我方行标记、分页加载；AI 行显式「AI 身份·风格 · 模拟参与者」。
  - 赛季报告：`settled` / `archived` 只读；展示 hash（与后端逐字一致，可复制）、对账结果、三大榜单快照、市场统计与逐标的、异常行为摘要、账户明细（策略版本）与免责声明；未结算展示说明不造假数据。
  - 历史赛季：`me/seasons` 跨赛季摘要（参与 / 已结算数、平均绝对收益、样本充足赛季平均归一化收益，标注简单平均口径）与逐赛季表，可跳转该赛季报告或终端。
  - 策略绑定：展示当前绑定 / 解绑历史；解绑后可选择策略 → 版本 → 匹配回测记录（`strategy_id + strategy_version`）→ 可选参数 JSON → 绑定（`Idempotency-Key`；错误内联）；展示「回测 vs 当前赛季」最小并排对比（后端既有 metrics 与账户 / 最新日终快照，标注不可直接等同；不新造对比引擎）。
  - 参与者：公开摘要表格（真人 / AI 模拟参与者 + 身份·风格 + 状态），分页；不展示 seed / config / PII。
  - 视觉沿用 P1-T6 / S1e 设计语言（唯一品牌蓝、4px 圆角、系统字体、`.num`、38px 行高、无卡片盒 / 无装饰动效、无新增色板）；设计说明见私有 `docs/private/Pn-n/P6-Sm/P6-S2-design-brief.md`；生产 CSP 仍放行市场 API 8090（不新增外部资源）。
- **S2 验收**：私有 `docs/private/Pn-n/P6-Sm/P6-S2-验收.md` 记录 S2 DoD 逐项证据、AI 校准结论与冻结、前端浏览器核验（Playwright 真生产构建：排行榜 / 赛季报告 hash 一致 / 历史赛季 / 参与者 / 绑定解绑与重绑 / K 线 & 净值图与表格孪生 / console & page error 0）、已知边界；不声称容量定档，不把本地单机 / 多进程写成多机 HA。

### 5.13 S4a 多实例控制面租约与 DB 降级实现约定（v5.18）

- **迁移 `00007_market_s4_roles.sql`**：新增 `market.role_leases(role TEXT NOT NULL, market_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000', shard_id INT NOT NULL DEFAULT -1, leader_id TEXT NOT NULL, epoch BIGINT NOT NULL, expires_at TIMESTAMPTZ NOT NULL, updated_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY (role, market_id, shard_id))`。全局单例角色（`controller` / `ai` / `surveillance` / `strategy` / `reconciler`）用哨兵 `market_id` + `shard_id=-1`；`settler` 用 `(role='settler', market_id, shard_id)` 每市场每 shard 一个活跃租约；Engine 继续使用 `market.shard_leases`（语义不变）；`role_leases` 仅条件更新，不删除行。
- **租约语义（与 Engine lease 同模式）**：抢主 / 续租使用 DB `now()`——`INSERT ... ON CONFLICT (role, market_id, shard_id) DO UPDATE SET leader_id=EXCLUDED.leader_id, epoch=role_leases.epoch+1, expires_at=EXCLUDED.expires_at, updated_at=now() WHERE role_leases.expires_at < now() OR role_leases.leader_id = EXCLUDED.leader_id RETURNING epoch`；0 行 = 他人持有且未过期。续租匹配 `leader_id + epoch` 且未过期，否则退位。TTL 由 `MARKET_ROLE_LEASE_TTL_MS` 配置（正整数毫秒；缺省 / 非法 / ≤0 → 默认 10000，与 Engine 租约一致）；心跳续租间隔 ≤ `min(TTL/3, poll)`；失去租约立即停止 tick 并记录日志，既有幂等守卫保留为第二道防线。
- **单例角色**：`controller` 仅 leader 执行 `StepTradingClock` / `MarketsAwaitingFinalize` / `FinalizeCloseDayIfReady`；`ai` / `surveillance` / `strategy` / `reconciler` 仅 leader 执行原 tick；备节点待命、过期后接管（`leader_id` 沿用 `MARKET_CONTROLLER_ID` / `MARKET_AI_ID` / `MARKET_SURVEILLANCE_ID` / `MARKET_STRATEGY_ID` / `MARKET_RECONCILER_ID`）。长 tick（如 AI 周期）由后台心跳续租；续租失败取消 leadership ctx，进行中的 tick 中止，不再发起新写事务。DB 状态（`ai_runner_state` / `strategy_runs` / `surveillance_*` / `reconciliation_runs`）仍为真源。
- **Settler 分 shard 租约与 fencing**：`market-core settler` 为租约模式（`LocalWorker` 与既有直接调用 `Settler` 保持原行为）：每轮发现 `settlement_tasks WHERE status='pending'` 的 `(market_id, shard_id)`（尊重可选 `MARKET_SETTLER_SHARDS` 过滤），对候选 shard 抢主 / 续租，仅处理自己持有的 shard；每条任务事务开头对对应 `role_leases` 行做条件 `UPDATE ... RETURNING`（行锁，语义等同 `SELECT ... FOR UPDATE`）校验 `leader_id + epoch` 且 `expires_at > now()` 并顺带续租（0 行 → 回滚并退位），随后按 `market_id + shard_id` 过滤、`ORDER BY engine_seq, id LIMIT 1 FOR UPDATE SKIP LOCKED` 领取并幂等应用（`settled_events` 唯一约束保留）。新 leader 抢主被在途任务事务的租约行锁阻塞，待其结束后才 `epoch+1`——同 shard 严格保序、不重复清算；`kill -9` 后连接关闭释放行锁，TTL 后接管；优雅退出尽力释放所持 shard 租约。日志记录租约获取 / 失去 / 接管。
- **PG 启动重试与 DB 降级**：`roleproc.openPool` 对连接 / ping / 迁移失败进行退避重试（间隔 500ms 起、上限 5s，直到成功或进程 ctx 取消；日志限频），覆盖所有 roleproc 角色（PG 重启 / 启动顺序问题不再导致角色退出）。运行期 DB 错误由各角色循环记日志并退避重试、不崩溃；Engine / Settler 在 DB 不可用期间自然暂停新事务，恢复后继续。
- **API DB 不可用 503 口径**：连接类 / 可用性错误（`pgconn.PgError` 08* 或 `57P01` / `57P02` / `57P03` / `53300`；`pgconn.ConnectError`；连接池关闭；网络 / 超时错误）统一映射为 HTTP **503**、错误码 `DB_UNAVAILABLE`（统一错误体含 `request_id`），覆盖业务 handler、鉴权查 `public.users`（不得当作 401）与 WS 升级鉴权；`/readyz` 保持 DB ping 失败返回 503；`/healthz` 仍为进程存活 200。API `/metrics` 增加 `market_http_db_unavailable_total` 计数（`DB_UNAVAILABLE` 响应计数）。PG 恢复后角色无需重启即可继续；WS 客户端按既有 `resync_required` / 快照 / 轮询兜底恢复（WS 多实例协议改造属 S4b）。
- **对账 break 自动暂停（D9）**：`Reconciler.Run` 持久化 `reconciliation_runs` / `reconciliation_breaks` 并提交后，若 `passed=false` 且市场处于可暂停的交易中状态（`status IN ('trading','preopen')` 且 `phase IN ('opening_auction','continuous','closing_auction')`），自动执行与 `PauseMarket` 等价的暂停：`markets.phase -> lunch_break`、`phase_seq+1`、`phase_started_at=now()`、`trading_days.phase -> lunch_break`、入队 `SESSION_PHASE(lunch_break)`，并写 `admin_audit`（`action='MARKET_PAUSED'`、`actor_user_id=NULL`、`request_id='reconcile:'||run_id`、payload 含 `previous_phase`、`source='reconciler'`、`run_id`、`scope`、`triggered_by`、`breaks` 数）；已暂停 / `closed` / `closing_freezing` / `settled` / `archived` / `draft` 等不可暂停状态 → no-op（不重复审计、不报错）。自动暂停失败且存在 break 时 `Run` 返回错误（不静默继续）；暂停后新单按既有阶段规则拒绝、已有挂单保留；恢复沿用管理员 `POST .../projections/rebuild`（投影异常）+ `POST .../resume`（恢复到暂停前阶段，审计），不改原始流水 / 事件 / 成交。`daily` / `season_close` 等已关闭 / 冻结阶段行为不变（`SettleSeason` 失败仍 409 `SEASON_SETTLEMENT_FAILED` 不置 `settled`）。**在途清算不误报**：`on_demand` / `startup` 范围的对账把「存在 pending `SETTLE_TRADE` / `RELEASE_RESERVATION` 任务」的未清算成交（I7）/ 未释放预留（I5）视为异步清算在途（不计 break），`daily` / `season_close` 仍要求全部清算 / 释放；reconciler 周期角色跳过仍有 pending `engine_commands` / `settlement_tasks` 的市场（避免活负载下被 `on_demand` I7/I5 误判触发自动暂停）；管理员手动 `reconcile` 仍按上述自动暂停规则执行。
- **管理只读端点**：新增 `GET /api/v1/admin/market/role-leases`（`role=admin`；只读，不写审计），返回 `{"items":[{"role","market_id","shard_id","leader_id","epoch","expires_at","updated_at"}]}`，按 `(role, market_id, shard_id)` 排序；用于 S4a 本地测试与 S4c / S4d 核对 leader 分布与接管。现有 `engine-status` 不变。
- **已知边界**：S4a 仍为本地多进程 / 真 PG 验证，跨节点部署与故障演练在 S4c / S4d；WS 仍为每实例进程内轮询 PG + 进程内 seq（多实例扇出在 S4b）；自动暂停后不自动恢复交易（需管理员显式 `resume`）；系统审计的 `actor_user_id=NULL`。

### 5.14 S4b 事务 outbox、relay 与 NATS WS 多实例实现约定（v5.19）

- **迁移 `00008_market_s4_outbox.sql`**：
  - `market.outbox_events(id BIGSERIAL PK, market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE, topic TEXT NOT NULL CHECK (topic IN ('market','symbol','account')), symbol TEXT NOT NULL DEFAULT '', account_id UUID NULL, payload JSONB NOT NULL DEFAULT '{}'::jsonb, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), relayed_at TIMESTAMPTZ NULL)`；索引 `(id) WHERE relayed_at IS NULL`。业务事务的 dirty 通知（事务 outbox）；按 1h 清理已 relay 旧行。
  - `market.ws_channel_state(channel_key TEXT PRIMARY KEY, market_id UUID NOT NULL, account_id TEXT NOT NULL DEFAULT '', channel TEXT NOT NULL, seq BIGINT NOT NULL DEFAULT 0, updated_at TIMESTAMPTZ NOT NULL DEFAULT now())`；per-channel 持久 seq（relay 单写者 `INSERT ... ON CONFLICT DO UPDATE SET seq=seq+1 RETURNING seq`）。
  - `market.ws_messages(id BIGSERIAL PK, market_id UUID NOT NULL, channel_key TEXT NOT NULL, channel TEXT NOT NULL, seq BIGINT NOT NULL, type TEXT NOT NULL CHECK (type IN ('snapshot','delta')), data JSONB NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), published_at TIMESTAMPTZ NULL, attempts INT NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '', UNIQUE(channel_key, seq))`；索引 `(channel_key, seq)`、`(id) WHERE published_at IS NULL`；relay 生成的 WS 消息日志 + 发布 outbox + 历史重放来源；快照行 `published_at=created_at`（不广播）。
  - `market.ws_channel_interests(instance_id TEXT NOT NULL, channel_key TEXT NOT NULL, market_id UUID NOT NULL, account_id TEXT NOT NULL DEFAULT '', channel TEXT NOT NULL, expires_at TIMESTAMPTZ NOT NULL, PRIMARY KEY(instance_id, channel_key))`；索引 `(expires_at)`；API 活跃频道兴趣（TTL 15s，每 5s 心跳 upsert / delete）。
- **事务 outbox 写入**：helper `emitOutboxTx(ctx, tx, marketID, topic, symbol, accountID)`；`topic` 语义：`market` → 刷新 `market.status` + 该市场全部活跃 `book.*` / `trades.*` / `bars.1m.*`；`symbol` → 该 symbol 三个公开频道；`account` → 该账户 `private.orders` / `private.account`。写入点：`EngineHost.ProcessNext`（订单 / 撤单命令写涉及 `symbol` + `account`；`SESSION_PHASE` / `NEW_DAY` / `EXPIRE_DAY` / `HALT_SYMBOL` / `RESUME_SYMBOL` 写 `market` + 涉及账户）、`Service.SubmitOrder`（新订单含业务拒绝，写 `account`）、`Service.RequestCancel`（`PENDING_CANCEL`，写 `account`）、`Settler.settleTradeTx` / `releaseReservationTx`（写买卖 / 释放账户 `account`；旧 `Settler` 与 `LeasedSettler` 共用）、`OpenMarket` / `SetPhase` / `PauseMarket` / `ResumeMarket` / `RequestCloseDay` / `finalizeDayClose` / `AdvanceTradingDay` / `SettleSeason` / `ArchiveSeason` / `StepTradingClock` 触发变更（`market`）、`PauseAccount` / `ResumeAccount` / `cancelActiveOrdersTx`（`account`）、`ApplyAdjustment`（目标账户）、`RebuildProjections`（变动账户）、`HaltSymbol` / `ResumeSymbol`（`symbol`）。幂等重放 / 冲突 / 未落库校验失败不写额外 outbox；REST 读模型（榜单 / 报告 / 参与者 / 绑定 / 回测）不写。relay 另有低频安全 sweep（默认 5s）刷新活跃频道兜底漏写 / 外部 SQL 变更（同 diff，不产生重复消息）。
- **Outbox Relay 角色**（`market-core relay`；`role_leases(role='ws_relay')` 全局单 leader，`singletonLease` 心跳 / 失主退位；`MARKET_RELAY_ID`；要求 `MARKET_DATABASE_URL` + `MARKET_NATS_URL`；连接 NATS 并确保 stream 后输出 `READY relay <id>`）：
  - NATS JetStream stream `MARKET_WS`（file storage，subjects `market.ws.v1.>`，max age 1h / 固定 max msgs / bytes 记录于 README）；delta subject `market.ws.v1.<market_id>`，payload `{"market_id","channel_key","message":<完整 ws message>}`，`Nats-Msg-Id="ws-<market_id>-<ws_messages.id>"` 幂等去重（含 market_id，避免同流多市场 / 测试库 ID 冲突）；控制 subject `market.ws.control`（core NATS request/reply，仅 leader 应答）；换主广播 subject `market.ws.ctl.v1`。
  - 兴趣 / 激活：每 `MARKET_RELAY_POLL_MS`（默认 50）读 `ws_channel_interests WHERE expires_at > now()` 的不同 `channel_key`。新频道激活：共享 `wsstate`（从 `httpapi/hub.go` 抽取的快照 / diff 逻辑）从 PG 建 baseline；持久 seq `P=0` 分配 seq=1 写 baseline `snapshot` 行；`P>0` 分配 `P+1` 写 baseline snapshot 并记内存 `live_since_seq=P+1`（旧 `last_seq` 将 `resync_required`）；无兴趣频道失活并移出内存（`ws_channel_state.seq` 保留）。
  - dirty 处理：读 `outbox_events WHERE relayed_at IS NULL ORDER BY id LIMIT 500` → 展开 dirty channel（只保留活跃）→ `wsstate.Refresh`：有变化则分配 `seq+1`、写 `ws_messages(type='delta', published_at NULL)` 并更新内存 baseline，同事务标 `relayed_at=now()`；无变化只标。写 ws_messages 失败不标 / 不更新内存（下轮重试）。
  - 发布循环：读 `ws_messages WHERE published_at IS NULL ORDER BY id LIMIT N` → `JetStream PublishMsg`（Msg-Id 去重）→ ack 后标 `published_at=now(), attempts=attempts+1`；NATS 错误不标、指数退避（100ms→2s）重试；快照行不发布。NATS 宕机期间持续消费 outbox / 生成未发布 `ws_messages` 不阻塞；恢复后按 id 顺序补发（D6「outbox 补发」）。
  - 控制请求（`market.ws.control` JSON）：`op="prepare"` `{instance_id, market_id, account_id, channel, last_seq?}`：激活 / 刷新频道；无 `last_seq` → `{mode:"snapshot", message}`（当前 `snapshotData` / 当前 seq）；`last_seq>0`：`last_seq > state.seq` → `resync_required(last_seq_ahead)`；`last_seq < live_since_seq` / 无连续状态 → `resync_required(history_unavailable)`；`last_seq < oldest-1`（`oldest` = 该频道 `ws_messages` 最早保留 seq）→ `resync_required(history_expired)`；否则 `{mode:"replay", from:last_seq, to:state.seq}`。`op="resync"`：刷新（有变化先发 delta）→ 分配 `seq+1` 写 `snapshot` 行 → `{mode:"snapshot", message}`（snapshot seq 大于此前 delta）。未知标的 / 账户 / 频道 → `{mode:"error", code, message}`。超时 / 无应答 → API 向连接发 `error` `PUSH_UNAVAILABLE`。
  - 换主 / 失主：新 leader 抢到 `ws_relay` 租约后激活当前活跃兴趣频道、发布 `market.ws.ctl.v1` `{"type":"resync_all","leader_id":...}`、继续发布未 `published_at` 行；旧 leader 失主停止处理与应答。
  - 清理：周期性删除 `outbox_events WHERE relayed_at < now()-1h`；`ws_messages` 每频道保留最新 `MARKET_WS_HISTORY` 条（按 seq 裁剪，不删未发布行）；过期 interest 行可清理。
- **API WebSocket 两种模式（协议不变）**：
  - 本地模式（`MARKET_NATS_URL` 为空）：保留 S1d 进程内轮询 hub（复用 `wsstate`，行为 / 测试不变）。
  - NATS 模式（`MARKET_NATS_URL` 非空）：API 为无状态 WS 前端：启动 NATS 客户端（后台重连；NATS / stream 暂不可用不使 HTTP 退出，WS 订阅返回 `PUSH_UNAVAILABLE`）；JetStream durable consumer `api-<MARKET_API_INSTANCE_ID>`、filter `market.ws.v1.>`、首次 `DeliverNew`、手动 ack（入队后 ack）；同 instance_id 重启续用；NATS 重连后对本实例所有 WS 连接发 `resync_required(push_reconnected)`。
  - 订阅流程：本地校验频道 / 限额 / 私有频道入市 → 本地订阅置 `initializing`（缓冲 NATS delta）→ upsert `ws_channel_interests`（`expires_at=now()+TTL`）→ NATS `prepare` 控制请求：`snapshot` → 发 snapshot、按 seq 去重 flush 缓冲 `seq>snapshot.seq`；`replay` → 从 `ws_messages` 读 `channel_key + seq>from AND seq<=to ORDER BY seq`（`data` 以 `json.RawMessage` 保真）依次发送、flush `seq>to`；`resync_required` → 发 `resync_required`；失败 → `error PUSH_UNAVAILABLE` 并回滚本地订阅 / interest。
  - `resync`：对频道发 NATS `resync` 控制请求 → 得 snapshot 并重置本地状态；未订阅频道按新订阅处理。`unsubscribe` / 连接关闭：本地订阅计数归 0 → 删除对应 interest 行；每 5s 心跳 upsert 续期 / 清理无订阅行；退出尽力清理（TTL 过期兜底）。NATS 回调按 `channel_key` 路由本地订阅连接：`live` 且 `seq` 递增才 enqueue（去重）；`initializing` 入 pending；无本地订阅丢弃；ack。慢消费者沿用 `isDesynced` → `resync_required(slow_consumer)`。
  - `channel_key` 沿用 `marketID|accountID|channel`；私有频道只在本人连接可见。协议信封 / 频道 / payload 形状不变；前端无需修改；`resync_required` 原因新增 `history_unavailable` / `relay_failover` / `push_reconnected`（保留 `last_seq_ahead` / `history_expired` / `slow_consumer`）。
- **环境变量**：`MARKET_NATS_URL`（api / relay；API 空 = 本地模式，非空 = NATS 模式；relay 必填）、`MARKET_API_INSTANCE_ID`（api；默认 `hostname-<uuid8>`）、`MARKET_RELAY_ID`（relay；默认 `relay-<uuid>`）、`MARKET_RELAY_POLL_MS`（relay；默认 50）、`MARKET_RELAY_SWEEP_MS`（relay；默认 5000）、`MARKET_WS_CONTROL_TIMEOUT_MS`（api；默认 2000）、`MARKET_WS_INTEREST_TTL_MS`（api；默认 15000；心跳间隔 = TTL/3 上限 5s）、`MARKET_WS_HISTORY`（api / relay；默认 256）、`MARKET_WS_POLL_INTERVAL_MS`（api 本地模式；默认 200）、`MARKET_ROLE_LEASE_TTL_MS`（relay；默认 10000）；既有 `MARKET_DB_MAX_CONNS` / `MIN_CONNS` 不变。新增依赖 `github.com/nats-io/nats.go`（钉版本，仅 API / relay 使用）。`docker-compose.s0.yml` NATS 镜像钉 digest。
- **`market-bench load ws` 扩展**：可选 `--reconnect-every <dur>` / `--resume-last-seq` / `--reconnect-base-url <url>` / `--reconnect-jitter`；`WSResult` 增 `reconnect` 统计块（`attempts` / `succeeded` / `snapshot_after_reconnect` / `replay_delta_count` / `resync_required` / `duplicate_seq` / `seq_gap`）；未设置时行为与输出兼容现状；`fanout_ms` / `messages` 口径不变。
- **边界**：S4b 仍为本地 / 真 NATS 验证，跨节点部署与故障演练在 S4c / S4d；NATS 单节点（级别 C 不做 3 节点）；`resync_required` 前端仍依赖轮询兜底；relay 5s sweep 最终一致兜底；私有频道消息经内网 NATS（仅私网 / 本机，S4c 安全组限制）；NATS 不在交易热路径。

### 5.15 S4c 双机部署、LB 接入与运维约定（v5.20）

- **目标与拓扑（级别 B 应用层双机；明确不是完整 HA）**：Node A（旧机，私网 `NODE_A_IP`，兼基础设施节点）与 Node B（新机，私网 `NODE_B_IP`）同 VPC / 同子网；LB 为阿里云托管 ALB/CLB（D3）统一入口（HTTP 80 → `NODE_A_IP:8090` / `NODE_B_IP:8090`，权重 100；健康检查 `/readyz` 期望 HTTP 200、间隔 3–5s，API `/healthz` / `/readyz` 同时支持 `GET` 与 `HEAD`——阿里云 CLB 默认以 `HEAD` 探活，原仅 GET 会 405 导致后端一直 unhealthy；支持 WebSocket）；LB 实例 / 入口 / 监听与健康检查实际参数、后端状态由用户控制台创建并提供，记录进私有基线，不写进仓库 / 报告，不把托管 LB 说成自建 VIP / 双活。
- **角色布局**：两节点均部署 API/WS（`api-node-a` / `api-node-b`，`MARKET_LOCAL_WORKER=0`，`MARKET_NATS_URL` 启用 NATS 模式，`MARKET_API_INSTANCE_ID` 为 `api-node-a` / `api-node-b`）、Engine 每节点 2 进程（`engine-<node>-01` 负责 shard `0,1`；`engine-<node>-23` 负责 shard `2,3`；每 shard 双节点各 1 候选）、Settler 每节点 1 进程（`settler-<node>`，不设 `MARKET_SETTLER_SHARDS`，动态 `(market, shard)` 租约、无 pending 时释放）、Controller / AI / Surveillance / Strategy / Reconciler 每节点 1 进程（`<role>-<node>`，`role_leases` 选主、另一节点候补）、Relay 每节点 1 进程（`relay-<node>`，`ws_relay` 选主）；Engine 用 `shard_leases`（从 `GET .../engine-status` 的 `shards` 核对 leader / epoch / pending），单例角色与动态 settler 用 `role_leases`（从 `GET /api/v1/admin/market/role-leases` 核对）。
- **数据与中间件单点**：PG 18.6 单主在 Node A（复用 `/opt/quantsage/pgdata` 与既有 `quantsage` 角色 / 口令不改，避免破坏现有 app 的 `quantsage` 库；容器端口映射改绑 `NODE_A_IP:5543:5432`；参数沿用 S3b / S3d：`shared_buffers=4GB` / `effective_cache_size=8GB` / `max_connections=300` / `synchronous_commit=on` / `cpus=4.0` / `mem_limit=7g` / `shm_size=1gb`）；NATS JetStream 单节点 Node A（`NODE_A_IP:4222:4222`，monitor 仅 `127.0.0.1:8222`，digest pin）；Redis 单节点 Node A（`127.0.0.1:6480:6379`，不在市场热路径，仅 D7 目标）。**Node A = DB / NATS / Redis 单点**：Node A 挂 = 写暂停（D5a 如实报告数据窗口 / 恢复时间，不宣称自动切换 / RPO 0）；Node B 挂 = Node A 接管全部角色（降级容量 S4d 实测，不宣称容量不减）；**双机应用部署 ≠ 完整 HA**；级别 C 本轮不纳入。
- **现有 QuantSage app 栈**：S4c 部署 / 冒烟与 S4d 演练期间停止 Node A 的 Qdrant 容器与现有 Python API / RAG 进程（保留数据与模型目录；停止前 PIDs / RSS / 容器状态写入私有基线；不启动前端；场景 3 不做）；重启方式写入 runbook，不删除原应用配置 / 数据。
- **端口与安全组**（用户控制台操作；实际规则摘要记录进私有基线）：LB 监听端口（默认 80）公网入口；Node A/B API 仅绑各自私网 IP `:8090`，入方向仅允许 LB 健康检查 / 转发来源（如 `100.64.0.0/10`）与同 VPC `172.20.64.0/20`，**不对公网开放**；Node A `5543`（PG）与 `4222`（NATS）仅允许 Node B 与 Node A 本机私网 IP（/32），**不对公网开放**；`8222` 仅本机、`6480` 仅本机；公网不新增 5543 / 4222 / 6379 / 8090 暴露。
- **云机目录、二进制与密钥**：目录 `/opt/quantsage/s4/{bin,config,logs,run,scripts,results,backups}`；二进制在控制端交叉编译 `GOOS=linux GOARCH=amd64` 的 `market-core` / `market-bench` 上传两节点（云机不装 Go；记录 commit + sha256）；容器仅 PG / NATS / Redis（无 systemd 编排 / 无 K8s）。每节点一份 `/opt/quantsage/s4/config/s4.env`（`0600`，不入库、不回显、不进日志 / 报告）：`S4_NODE_NAME`（`node-a` / `node-b`）、`MARKET_HTTP_ADDR`（本节点私网 `:8090`）、`MARKET_DATABASE_URL`、`JWT_SECRET`（云机随机生成 ≥32 字节）、`MARKET_INTERNAL_TOKEN`、`MARKET_NATS_URL`、`MARKET_STRATEGY_ENDPOINT`（占位：Node A 现有 Python 后端路径；演练期间 app 栈停止且 seed 无策略绑定，不产生外部调用；策略决策链路不在 S4c / S4d 验证范围）、`S4_PG_USER` / `S4_PG_PASSWORD` / `S4_PG_DEFAULT_DB`（复用既有集群凭证；仅供本机 compose 与脚本）、`S4_NODE_A_IP` / `S4_NODE_B_IP`、`S4_SEED_FILE`、`MARKET_ROLE_LEASE_TTL_MS=10000` / `MARKET_LEASE_TTL_MS=10000`；仓库仅保留 `node/env.template` 占位模板（无真实值）。日志 / PID：`logs/<role>.log`、`run/<role>.pid`；角色 SIGTERM 优雅退出并释放租约；`roles.sh` 负责启停 / 重启 / 状态 / 健康检查。
- **进程级环境变量（`roles.sh` 按角色注入）**：`api`：`MARKET_API_INSTANCE_ID=api-<node>`、`MARKET_LOCAL_WORKER=0`、`MARKET_CLOSE_WAIT_MS=20000`、`MARKET_DB_MAX_CONNS=64` / `MIN_CONNS=8`；`engine-01` / `engine-23`：`MARKET_ENGINE_ID=engine-<node>-01|23`、`MARKET_ENGINE_SHARDS=0,1|2,3`、`MARKET_ENGINE_POLL_MS=100`、`MARKET_ENGINE_BATCH=100`、`MARKET_SNAPSHOT_EVERY=5000`、`MARKET_LEASE_TTL_MS=10000`、`MARKET_DB_MAX_CONNS=8`；`settler`：`MARKET_SETTLER_ID=settler-<node>`、`MARKET_SETTLER_POLL_MS=100`、`MARKET_DB_MAX_CONNS=4`（不设 shard 过滤）；`controller` / `ai` / `surveillance` / `strategy` / `reconciler`：对应 `MARKET_*_ID=<role>-<node>`、角色轮询默认值、`MARKET_DB_MAX_CONNS=4`；`relay`：`MARKET_RELAY_ID=relay-<node>`、`MARKET_RELAY_POLL_MS=50`、`MARKET_RELAY_SWEEP_MS=5000`、`MARKET_WS_HISTORY=256`、`MARKET_DB_MAX_CONNS=4`。各池上限之和（每节点 108、两节点 216）低于 PG `max_connections=300`，为 bench / admin / 监控留余量。
- **基础设施 compose（`node/compose.s4.yml`，Node A 运行）**：先停旧 S3 基准 compose 栈（`quantsage-market-bench`，PG / Redis / NATS）再起新 compose（project `quantsage-market-s4`），复用 `/opt/quantsage/pgdata:/var/lib/postgresql`，旧 PG 数据保留；NATS 使用独立数据目录 `/opt/quantsage/s4/natsdata`（JetStream stream `MARKET_WS` 由 relay 自动创建）；Redis 空数据。镜像经 `docker.m.daocloud.io` 镜像源拉取并钉 digest（PG `sha256:77f585114c32fbca283dc835b0596f4e52b51b4c6662d7810b2f4084f60a1873`；NATS `sha256:e4bf19f15fd3218814a4e3c9e0064e1334bd8aa20d5984b9f1a0afd084f8cc00`；Redis 同 S0 digest）；实际 image digest 写入基线。
- **数据库 / seed 生命周期**：复用既有 `market-bench seed`（不新增迁移；云上联调修复 2 处 Go 行为：健康检查 HEAD 兼容 + reconciler 长间隔租约心跳，见落地补充）；在 Node A 上用私网 admin DSN 与 env `JWT_SECRET`（不走命令行参数）创建演练临时库 `qs_market_bench_<ts>_<hex>`（`--shards 4 --symbols 8 --humans 10 --ai-total 11 --seed-shares 100000`，夹具非产品默认）；`seed.json`（`0600`，含 token / DSN）仅存私有结果 / 基线，不入库、不回显；`MARKET_DATABASE_URL` 与 `S4_SEED_FILE` 写入两节点 0600 env；角色经 `openPool` 迁移幂等启动。S4c 冒烟会执行 close + settle（市场 settled），**S4d 开始前重新 seed 新库并更新 env / 重启角色**；清理在 S4e 用 `market-bench cleanup --seed-file ...`（仅 `qs_market_bench_` / `qs_market_replay_` 前缀）或用户确认后执行。不改现有 `quantsage` 应用库 / 应用 `.env`。
- **脚本落点 `market/scripts/drill/s4/`**：`s4ctl.sh`（控制端，环境变量 / 参数 `S4_NODE_A` / `S4_NODE_B` / `S4_LB_URL`，不内置云主机地址 / 密钥；`bootstrap` 构建上传二进制 / 脚本 / Node B Docker 初始化、`deploy` 渲染 0600 env / 停 app 栈 / compose / seed / 启角色 / 健康检查、`smoke` 冒烟编排并回收结果、`collect` 采集元数据、`start` / `stop` / `status` 代理两节点）；`node/roles.sh`（角色实例启停 / 状态 / 健康检查 / 日志）；`node/smoke.py`（Node A 标准库冒烟 helper：健康 / 直连与 LB API / 并发 HTTP+WS 负载 / role-leases + engine-status / close / settle 幂等 / summarize --reconcile / backup）；`node/compose.s4.yml`；`node/env.template`；`node/backup.sh`（容器内 `pg_dump -Fc` + sha256 + manifest + `pg_restore --list` 校验，默认写 `/opt/quantsage/s4/backups/`）；`node/restore.sh`（校验 sha256 / dump 列表，仅恢复到 `qs_restore_*` 显式新库，拒绝覆盖线上库，记录耗时 / 行数）；`node/collect_env.sh`（脱敏环境元数据：OS / kernel / CPU / 内存 / 磁盘 / Docker / 镜像 digest / PG 版本参数 / NATS 状态 / 监听 / 二进制 sha256 / env 键名 / 角色状态 / 私网 RTT）；`README.md`（runbook：控制台前置、部署、启停、冒烟、备份 / 恢复、app 栈停止 / 重启、S4d 前 reseed、清理 / 费用）。
- **双机冒烟（S4c 验收）**：前置 LB / 安全组就绪、Node A app 栈停止记录、旧 bench 栈换 S4 compose、二进制 / 脚本 sha256 一致；Node A seed 新库、渲染 env、启动两节点角色；两节点直连 `/healthz` / `/readyz` 200、LB `/readyz` 200；两节点直连 + LB 调 `GET /api/v1/market/markets` 200 且返回 seed 市场；Node A 上 `market-bench load http` 经 LB（小规模：并发 4 / 10s / 含 submit·cancel·read）无 5xx / 传输错误，指标计数确认 LB 流量到达两节点；并发 `market-bench load ws` 经 LB（conns 4 / 8s）连接全成功、errors=0、收到 snapshot + delta、无 resync 异常；另直连两节点 `/api/v1/market/ws` 小检查 snapshot 成功；`role-leases` 核对单例角色 `controller` / `ai` / `surveillance` / `strategy` / `reconciler` / `ws_relay` 各 1 active 行（leader ID `<role>-node-a|b`）、负载期间记录到的 `settler` 行无同 `(market, shard)` 重复 leader（无 pending 任务时释放符合设计）；`engine-status` 核对 seed 的 4 个 shard 各 1 个 leader（`engine-node-a|b-01` 服务 shard 0,1、`-23` 服务 2,3）、epoch ≥ 1、无 pending settlement / failed；经 LB `POST .../close` 返回 200（`phase=closed`、`status=closed`、`is_last_day=true`、daily 对账 passed / 0 breaks），重复 close 返回 200 `replayed=true` 同一交易日；经 LB `POST .../settle` 首次 `status=settled` 且含 `settlement_id` / `report_hash` / `leaderboard_snapshot_id`，第二次 `replayed=true` 同一 `settlement_id` / `report_hash`，`settlement-report` 一致；`market-bench summarize --reconcile --seed-file ... --results-dir ... --base-url <LB>` 对账 `passed=true` / `breaks=0`（硬门禁）；`backup.sh` dump + sha256 + `pg_restore --list` 校验成功；结果 / 环境元数据 / LB / 安全组摘要写入私有 `baseline/s4c-<ts>/`（`seed.json` 0600、无密钥 / 无公网 IP 进报告）。
- **落地补充 / 云上联调修复（2026-12-26）**：
  - 实际 LB 使用阿里云传统型负载均衡 CLB（公网，HTTP 80 → 两节点私网 `:8090`，健康检查 `HEAD /readyz`）；API `/healthz` / `/readyz` 兼容 `GET` 与 `HEAD`（其余方法仍 405），测试 `TestHealthEndpointsAcceptHead`。
  - Reconciler 角色默认 `MARKET_RECONCILE_INTERVAL_MS=30000` 大于 `MARKET_ROLE_LEASE_TTL_MS=10000`；原循环在 `sleep(interval)` 期间停止 `singletonLease` 心跳，每 30s 租约过期后重抢（`role-leases` 间隙无 active 行、epoch 不断递增）。修复为在 leadership context 内等待下一轮 tick（心跳持续；备节点轮询上限 1s 以便接管），测试 `TestReconcilerRenewsLeaseAcrossLongInterval`。
  - `s4ctl.sh bootstrap` 上传二进制先写 `.new` 再原子 `mv`（覆盖运行中的可执行文件会 ETXTBSY）；重启角色后加载新二进制。
  - 私有基线：`baseline/s4c-local-20261226/`（闸门 / 离线与真 PG+真 NATS 全量 / `-race` / bootstrap / smoke 日志）、`baseline/s4c-smoke-20261226T151727Z/`（`smoke-summary.json`、`summary.json`、`runs/`、`evidence/`、`seed.json` 0600）、`baseline/s4c-env-20261226T152215Z/`（节点元数据 / 原始配置 / app 栈停止记录）。实测摘要（入口地址记录于私有基线 / 不写入仓库）：两节点直连 `/readyz` 200、CLB `/readyz` 200；经 CLB `load http` 3,625 请求 0 error（submit 2,340 / cancel 555 / read 730）、`load ws` 4 连接 snapshot 36 / delta 2,117 / resync 0 / errors 0，非健康请求指标增量 node-a 1,817 / node-b 1,814（两节点均经 CLB 服务）；单例角色 leader 各 1（`controller` / `ai` / `surveillance` / `strategy` / `reconciler` / `ws_relay` 均在 node-a，node-b 候补）；`engine-status` shard 0–3 全部由 node-a engine 进程持 leader（epoch 1、pending 0；node-b engine 进程候补）；负载期间观测到 settler 动态租约（node-b 持 shard 1/2）；close 首次 200 / phase closed / daily 对账 passed 0 breaks / 第二次 replayed=true 同交易日；settle 首次 `settled`（settlement_id / report_hash / leaderboard_snapshot_id）、第二次 replayed=true 同 id/hash、report 一致；`summarize --reconcile` run_id 对账 passed / breaks 0；`backup.sh` dump 5,197,131 bytes schema_version 8 / sha256 校验 / `pg_restore --list` ok；Node A 现有 app 栈（Qdrant + uvicorn + RAG）已停止并记录（原始 PIDs / RSS 在基线）。
- **边界（S4c 如实记录）**：双机应用层部署 ≠ 完整 HA（PG / NATS / Redis 单点在 Node A，无自动 DB 主备 / 仲裁 / 多节点 NATS）；LB 为阿里云托管 ALB/CLB（用户控制台创建），不是自建 VIP / 双活；S4c 只做部署 + 冒烟，不做故障注入矩阵 / 降级容量 / 报告（S4d / S4e）；不做级别 C、场景 3、前端部署、策略决策链路验证；不把冒烟写成容量 / HA 结论。

### 5.16 S4d 级别 B 故障演练与降级容量实测约定（v5.21）

- **范围**：级别 B 双机应用层（两节点 + 传统型 CLB，沿用 S4c 拓扑；Node A 现有 app 栈保持停止、不启动前端 / 场景 3）演练 D1–D4、D5a、D6–D11、D13、D14（D12 引用 S1e 本地记录；D5b / 级别 C 不做）+ 降级容量短矩阵；输出原始证据与矩阵摘要（私有 `baseline/s4d-<UTC>/`），最终报告由 S4e 按 `market/docs/report-template.md` 填写；不把双机应用部署写成完整 HA / 不宣称容量不减。
- **按演练项隔离库（fresh）**：每个 D 项前 `s4ctl.sh reseed`：Node A `market-bench seed` 新临时库（`--symbols 8 --humans 10 --ai-total 11 --shards 4 --seed-shares 100000`）→ 更新两节点 0600 `s4.env`（`MARKET_DATABASE_URL` / `S4_SEED_FILE`）→ 停 / 启两节点角色 → 等待 READY、两节点直连与 CLB `/readyz` 200、单例 / engine leader 就绪；`seed.json` 0600 入该项证据目录；旧 seed 文件列表留 S4e 清理；不得在已结算市场库做交易类演练、不动现有 `quantsage` 应用库；测试 SQL 注入仅作用于当前演练库并在恢复 / 重建后核对原始账本不变。
- **脚本落点（`market/scripts/drill/s4/`）**：新增 `drill.py`（控制端 Python 3 标准库；env `S4_NODE_A` / `S4_NODE_B` / `S4_LB_URL`，不内置 IP / 密钥；`--only` 或默认全量；SSH 编排、SSH 隧道直连节点 API、节点 A 运行 `market-bench` 负载 / `summarize`、备份 / 恢复脚本；每项结果落 `baseline/s4d-<UTC>/<D-id>/`：`result.json` / `timeline.jsonl` / `logs/` / `metrics/` / `seed.json` 0600 / `drill.log`，根目录 `matrix.json` / `matrix.md`；单项失败记录 `passed=false` 后继续，最终非零退出）、`node/ops.sh`（节点侧 helper：按 `roles.sh` PID 文件校验 `market-core` 后 `kill9 / stop / cont`；容器 `pg / nats / redis stop|start|status`；演练库 `psql` 查询 / 注入（DB 取自 env，不打印 env / 口令）；日志 / 健康等待）、`s4ctl.sh` 增 `reseed`（只做 seed + env + 重启角色 + 健康检查，不切 compose / 不动 app 栈）；`README.md` 增 S4d runbook。无新迁移、无新外部依赖；若演练暴露阻塞缺陷按测试先行修复并记录。
- **RTO / RPO 口径**：UTC 时钟同步；RTO = 注入时刻 → 恢复判定时刻（逐项写明里程碑：新 leader epoch / API 200 / LB 200 / 任务排空等）；RPO 按已确认写入（HTTP 2xx）与备份点如实记录；D5a 单主 PG 无自动切换，**不宣称数据库自动切换 / RPO 0**；应用层已确认写入以 PG 提交为准，以 DB 与对账核对。每项排空 pending 后 `summarize --reconcile` 或管理员 `POST .../reconcile`（on_demand），记录 `run_id / passed / breaks`，**breaks 必须 0**；未解释差异不得收口，修复后重跑。
- **演练矩阵**：

| 编号 | 注入（双机具体） | 通过判据 / 记录 |
|---|---|---|
| D1 | fresh 后经 CLB `load http` 持续；取 `engine-status` 某 shard engine leader，`kill -9` 其节点进程，负载继续 | 另一节点接管 `epoch+1`；pending 重放处理、无重复成交 / 冻结；RTO = 注入 → 新 leader / 首条 done（目标 ≤15s，实测记录）；对账 0；重启被杀角色 |
| D2 | fresh 后固定 `client_order_id` + `Idempotency-Key` 直发 Node A API，发出后立即 `kill -9` Node A API 制造提交 / 响应歧义；同 `client_order_id` 经另一节点 / CLB 重试至 2xx | 重试返回同一订单；DB 仅 1 订单 / 1 次冻结 / 1 次结算；不重复成交 / 扣款；已提交命令不丢；对账 0；记录断连 / 超时与重试幂等 |
| D3 | fresh 后负载中 `SIGSTOP` engine leader 超过 lease TTL（>10s），另一节点接管（`epoch+1`）后 `SIGCONT` 旧进程 | 旧 leader fencing 失败 / 退位、不再写日志 / 成交；新 leader 单写；无重复成交 / seq 分叉；对账 0；记录注入 / 接管 / 恢复时间线 |
| D4 | fresh 后负载产生 `settlement_tasks`；取持某 shard settler 租约且 pending>0 的节点进程 `kill -9` | 另一节点 settler 租约过期后接管；任务幂等、`settled_events` / `ledger_tx` 唯一、账本只生效一次；记录接管 / 排空时间与对账 0；重启被杀 settler |
| D5a | fresh 后少量负载排空对账 0；`backup.sh` 备份并记录时间 / sha / manifest；`docker stop` Node A PG；探测两节点 / CLB `/readyz` 与业务接口；随后 `docker start` PG 恢复。子演练：`restore.sh` 恢复到 `qs_restore_<ts>` 新库 | 故障窗口 API `/readyz` 503 / CLB 非 200 / 业务 503 `DB_UNAVAILABLE`、角色不退出；恢复后无需重启角色即就绪、CLB 200；**如实记录停机窗口 / 数据窗口 / 已确认写入核对；不宣称自动切换 / RPO 0**；对账 0；restore 校验 sha / dump 列表 / 耗时 / schema_version / 关键表计数与 manifest 一致并记录备份点数据窗口 |
| D6 | fresh 后经 CLB `load http` + `load ws`（重连参数）；`docker stop` Node A NATS；约 10s 后 `docker start` | NATS 停机期间下单 / 撮合 / 清算 / 对账继续（错误 0 或正常业务拒绝，pending 排空）；推送中断、`ws_messages` 积压；恢复后 relay 补发、API / 客户端快照或 replay / `resync_required` 符合 S4b、不丢事件、outbox 排空；记录推送中断 / 恢复时间与对账 0 |
| D7 | fresh 后 `docker stop` Node A Redis；经 CLB `load http` + 清算 + 对账；`docker start` | 交易 / 清算 / 对账 / 正确性不受影响、无超卖、错误 0；如实记录「Redis 未参与市场热路径」；对账 0 |
| D8 | fresh 后少量流量排空；取 controller leader 并发起日终 `close` 请求后立即 `kill -9` 该 controller；等另一节点接管完成（`CLOSE_PENDING` 则重试） | controller lease 接管 `epoch+1`；日终定稿只生效一次（无重复 equity / 解锁 / daily 对账）；phase closed、daily 对账 0 breaks；记录接管 RTO 与收盘完成时间；重启角色、对账 0 |
| D9 | fresh 后交易中测试库 SQL 注入 `balances.amount += 12345`（不改 `ledger_entries`）；管理员 `POST .../reconcile`（on_demand）或等 reconciler | 对账 `passed=false` / breaks>0；自动暂停 `phase=lunch_break`、phase_seq+1、pending SESSION_PHASE、`MARKET_PAUSED` 审计 actor NULL / `request_id=reconcile:<run_id>` / payload；暂停后新单拒绝；重复对账不重复暂停审计；`POST .../projections/rebuild` + `POST .../resume` 后恢复；`ledger_entries` / `ledger_tx` 行数与 hash 不变；对账 0 |
| D10 | fresh 后经 CLB 同时 HTTP + WS 负载（`--reconnect-every --resume-last-seq`）；`kill -9` Node A API；等 CLB 摘除 / 转 Node B；约 10s 后 `roles.sh start api` 恢复 Node A；核对 CLB 双后端 healthy | 故障期间请求由 Node B 服务（记录摘除窗口错误）；WS 重连统计（attempts / succeeded / failed / snapshot / replay / resync / duplicate_seq / seq_gap）；订单簿快照一致；私有订单 / 账本不丢（REST + DB）；记录摘除 / 恢复 / 重连时间；对账 0 |
| D11 | fresh 后普通用户 / 未登录 / 管理员探测管理员写端点与直改余额 / 订单 / 成交路径；管理员 `POST .../adjustment-requests`（Idempotency-Key，CNY 小额 + reason） | 越权 / 直改 401 / 403 / 404 / 405 且无账本 / 成交变化；无直接改数接口；合法调整追加平衡分录、记录前后余额 / 原因 / 操作人 / 关联事件与审计；对账 0；记录响应 / 审计 |
| D13 | fresh 后流量并正常 close（最后交易日）；closed 后新单拒绝、pending 清空；测试库注入投影不一致导致结算对账失败后 `POST .../settle`；`projections/rebuild` 修复后重试 `settle` 一次，再重复 `settle` 一次 | 首次 settle 失败不置 `settled`、无报告 / 榜单；修复后仅 1 份 settlement / report / leaderboard snapshot；重复 settle `replayed=true` 同 id / hash；拒绝新单；已结算 / 归档只读（调整 / 新单拒绝）；I13 成立；`season_close` 对账 0 breaks |
| D14 | fresh 后测试库 SQL 收紧 `rules.risk_limits.default.max_order_value_cents`（如 50000）与 `rules.surveillance`（`order_count_warn:1`、`pause_on_breach:true`）；等 AI Runner + surveillance 周期；human 同规则提交超限单 | AI 超限单拒 `REJECT_RISK_LIMIT` + `RISK_LIMIT_REJECT` 告警；surveillance 告警 + `pause_on_breach` 暂停 AI 账户 + `ACCOUNT_PAUSED` auto 审计；human 同样被拒（AI 无特权）；账本 / 持仓未损；对账 0；记录注入 SQL / 告警 / 审计 |

- **降级容量实测**：`s4ctl.sh stop`（仅 Node B 角色停止；ECS 保持运行，报告如实写「Node B 市场角色停止 / 节点退出服务，非断电」）→ 等 lease 过期与 leader 收敛到 Node A、CLB 仅 Node A 健康、Node A app 栈保持停止；每档 fresh seed + 经 CLB 短矩阵：`rate-100/200/300`（`load http --rate <r> --duration 30s --accounts 10 --symbols 8 --cancel-ratio 0.2 --read-ratio 0.2 --price-mode mixed`）、`human-c10/c25`（`--concurrency 10|25 --duration 30s`）、`ws-500x5`（`load ws --conns 500 --channels <5 频道> --duration 20s`，可带并发 HTTP 产生事件并记录）、`settle-cancel30`（`load http --rate 100 --duration 30s --cancel-ratio 0.3 --buy-ratio 0.5`）；每档 `summarize --reconcile` 记录 SLO / 吞吐 / 资源 / 对账；**不宣称容量不减 / 不写完整容量定档**；结束后恢复 Node B 角色并核对 CLB 双后端 healthy。
- **落地补充 / 实测（2026-12-27，S4d 完成）**：
  - 全量演练基线私有 `baseline/s4d-20261226T163647Z/`（`matrix.json` / `matrix.md` / 各 `D*/result.json` + `timeline.jsonl` + `logs/` + `metrics/` + `seed.json` 0600 / `capacity/<tier>/` / `env-final/`）。D1–D4、D5a、D6–D11、D13、D14 全部 `passed=true` 且对账 **0 breaks**。
  - 关键实测：D1 engine leader `kill -9` → 另一节点 engine 接管 `epoch+1`，RTO leader 12,456 ms / 首条 done 12,691 ms（≤15s 目标）；D2 订单已提交 PG（OPEN）后杀 Node A API 且客户端丢弃响应，同 `client_order_id` 重试 Node B 返回 200 `replayed=true` 同 order_id，订单 / freeze 各 1；D3 SIGSTOP > TTL → 另一节点接管 `epoch+1`（10,763 ms），SIGCONT 旧进程日志 `engine lease lost`、未再写、无重复成交；D4 `kill -9` settler（pending=2）→ settler-node-b 接管（10,946 ms），无 failed task / 账本一次；D5a 停 PG → 两节点与 LB `/readyz` 503、业务 503 `DB_UNAVAILABLE`、角色不退出；重启后 13,140 ms 恢复、CLB 200、PG 前已提交行 `335,132,557,1510` 保持一致、对账 0；`restore.sh` 恢复 `qs_restore_s4d_20261226t163647z` 455 ms、`1,335,132,557` 与 manifest 一致（备份时暂停 AI writer 保证 manifest 与 dump 同时点）；**单主 PG 如实记录，不宣称自动切换 / DB RPO 0**；D6 NATS 停 / 启（见下 relay 修复）交易继续（HTTP 1,441 / 0 error），恢复后未发布 `ws_messages` 排空（push_recovery 13,031 ms），WS 重连 snapshot / replay 符合 S4b；D7 Redis 停 / 启无影响（HTTP 800 / 0 error，如实记录 Redis 未参与热路径）；D8 日终 close 期间 kill controller leader → controller-node-b 接管 10,903 ms，close 200、daily reconcile 仅 1 次且 passed、无重复 equity；D9 注入 `balances += 12345` → 2 breaks（I10/I12）→ 自动 `lunch_break` + `MARKET_PAUSED` 审计（actor NULL / `request_id=reconcile:<run_id>`）→ 新单拒绝 → rebuild（balance 恢复）+ resume → ledger hash `149,298,ff81…,d6ef…` 前后一致、对账 0；D10 kill Node A API → LB 探测始终 200、Node B 指标 27→654、HTTP 961 请求 0 error、WS 重连 31/31 succeeded / duplicate_seq=0（`resync_required` 78、gap 43 属设计重同步路径）、私有订单/账本不丢、恢复后新 WS snapshot 正常；D11 未登录 401 / 普通用户 403 / 直改探测 404·405、合法 adjustment +100 分前后余额与审计 payload 完整、ledger sum 0、无直改接口；D13 注入投影 break → settle 409 `SEASON_SETTLEMENT_FAILED`（breaks 2、不置 settled、无报告 / 榜单）→ rebuild 修复 → settle 一次成功（settlement `dfaff8a0…` / report_hash `6a99818…`）、重复 settle `replayed=true` 同 id/hash、历史只读 409、`season_final` 1 份；D14 收紧规则后 AI 192 笔 `REJECT_RISK_LIMIT`、280 告警、2 个 AI 账户 auto-pause + 2 条审计、human 同规则 201 rejected `REJECT_RISK_LIMIT`、对账 0。
  - **D6 首次失败与修复**：首次全量运行 D6 NATS 停机窗口内 `publishOnce` 的 `JetStream PublishMsg` 无超时，连接断在等 ack 时可永久阻塞 publisher loop（`ws_messages` 577 条未发布、无错误日志）；修复为单条 publish 2s 超时（`roleproc/relay.go` `relayPublishTimeout`，超时记 publish failure 并退避重试），新增回归测试 `TestRelayPublishTimeoutRecoversAfterStalledNATS`（proxy stale-ack 卡死场景，旧代码 12s 超时失败、修复后通过）。重建二进制（`market-core sha256=8e8de517…`）后单独重跑 D6 通过（push_recovery 13,031 ms，reconcile 0 breaks）；首次失败证据保留 `D6-attempt1-failed-relay-wedge/`，`D6/` 为重跑结果；其余 D 项与容量档在修复前同一二进制（`d225bd14…`）上通过（relay 超时仅影响故障中 publish 阻塞路径，不影响正常发布语义）。最终云上运行二进制为 `8e8de517…`（`env-final/` 为修复后 `collect` 基线）。
  - **降级容量短矩阵（Node B 市场角色停止；ECS 保持运行，非断电；11 AI + Node A app 栈停止）**：`rate-100/200/300` 全 SLO pass（intake 14.9/14.4/15.4 ms、engine 99.6/100.9/128.4 ms、settle p95 106.3/127.6/154.9 ms、error 0，reconcile 0）；`ws-500x5` pass（500/500 连接、2,500 snapshot、fanout p99 98.2 ms、error 0）；`settle-cancel30` pass（settle p95 107.4 ms、error 0）；`human-c10` / `human-c25` **SLO fail**（closed-loop 并发 + 11 AI 下单观测 submits/s 509/684，engine/cancel p99 25.5/40.1 s、settle p95 6.68 s / p99 12.48 s，error 0，对账 0）——如实记录为降级实测结果，**不宣称容量不减 / 不写完整容量定档**；结束后恢复 Node B 角色并核对 CLB 双后端 healthy。
- **验收闸门 / 边界**：脚本语法（`py_compile` / `bash -n`）+ `check_docs.py` 0 问题；若改 Go 跑完整 Go 门禁（`gofmt` / `vet` / `build` / 离线全量 / 真 PG + 真 NATS 全量 / `-race`）；D1–D4、D5a（含 restore）、D6–D11、D13、D14 每项 `passed=true` 且对账 0 breaks；降级容量各档实测如实记录；证据落私有 `baseline/s4d-<UTC>/`；不做 S4e 最终报告 / 验收 / 云资源清理（S4e）；不做级别 C、场景 3、前端；公开文档不写公网 IP / 密钥；不把演练 / 降级容量写成完整 HA 或容量不变。

### 5.17 S4e 最终报告、验收与清理收口（v5.22）

- **范围**：只收口 S4 既有证据，不新增故障演练 / 性能测试、不改产品代码 / 不新增迁移 / 不改 SLO 与 `ai_constraints_v1`；级别 C、场景 3、前端部署不纳入。
- **报告与验收（私有，不入库）**：按 `market/docs/report-template.md` 写 `docs/private/Pn-n/P6-Sm/P6-S4-故障演练报告.md`（环境口径 / 场景与负载 / S4c 冒烟 SLO / 降级容量 SLO / 级别 B 故障矩阵 D1–D4、D5a、D6–D11、D13、D14 + D12 引用 / D6 首次失败与修复 / **级别 C 单列「本轮未开展」** / 结论与遗留 / 证据索引）；`docs/private/Pn-n/P6-Sm/P6-S4-验收.md`（切片状态、DoD 逐项核对、用户确认、未闭环项、清理结果与费用估算）；数字全部来自既有基线，公开文档 / 报告不含公网 IP / 口令 / token / seed 内容；明确「双机应用层部署 ≠ 完整 HA」、D5a 单主 PG 无自动切换 / 不宣称 DB RPO 0、降级容量 `human-c10/c25` SLO fail 如实记录。
- **清理与云资源**：S4e 执行清理并记录前后清单于私有 `baseline/s4e-cleanup-<ts>/`——删除全部 `qs_market_bench_*`（47）与 `qs_restore_s4d_*`（3）临时库，保留 `quantsage`（现有 app 库）/ `quantsage_market` / `postgres`；两节点 20 个市场角色 `roles.sh stop` 并核对无 `market-core` 残留；Node A `quantsage-market-s4` compose 三容器 `docker compose stop`（`Exited (0)`，数据目录保留）；Node A 现有 app 栈保持停止（数据 / 模型保留）；本地私有 `docs/private/Pn-n/P6-Sm/tmp/` 调试产物清理、`baseline/` 保留；两台 ECS + CLB 留用户在阿里云控制台停止或释放（费用以控制台账单为准，按量估算约 39 元记录于私有验收 / 报告）；不写公网 IP / 密钥。
- **文档链**：SPEC v5.22、PRD v0.43、ROADMAP、CLAUDE.md、`market/README.md`、`market/scripts/README.md`、`market/scripts/drill/s4/README.md` 同步；S4 标记完成（S4a–S4e），S5 待启动。

---

## 6. API 设计

### 6.1 通用约定

- **路径**：`/api/v1/market`（登录用户）；`/api/v1/admin/market`（管理员）；内部接口 `/internal/market/...` 仅私网 / 内部 token。
- **认证**：复用 `qs_session` / JWT；Go Gateway 校验签名、`ver` 与用户状态（短缓存，登出 / 改密失效）；**首版所有行情与市场数据接口强制登录**，匿名 401；未入市可看行情 / 榜单不能交易。
- **单位**：价格 / 金额整数分；数量整数股；时间 ISO-8601（存储 UTC，展示 Asia/Shanghai）；字段说明明确单位。
- **错误格式**：

```json
{"error": {"code": "ORDER_NOT_CANCELABLE", "message": "这张订单已成交，不能撤单", "detail": {"status": "filled"}, "request_id": "..."}}
```

- **状态码**：400 参数 / 语义；401 未登录；403 无权限；404 不存在或越权；409 冲突 / 非法状态 / 幂等冲突；422 校验；429 限频（`Retry-After`）；503 依赖不可用 / 只读保护。
- **幂等**：下单以 `client_order_id` 为业务幂等键（每账户唯一；同键同体返回已有订单，同键异体 409 `CLIENT_ORDER_ID_CONFLICT`）；撤单 / 加入 / 调整请求用 `Idempotency-Key` 头；所有响应带 `request_id`。
- **分页**：游标分页 `cursor` / `limit`（≤ 200），默认时间倒序；禁止无上限列表；重查询走分页 / 导出。
- **限频**：按账户 / IP / 端点分桶（Redis Lua），下单 / 撤单 / 查询分策略；超限 429；过载保护优先撮合与清算。
- **版本**：`/api/v1`；破坏性变更升版并保留旧版一个阶段。

### 6.2 登录用户端点

| 方法 | 路径 | 说明 | 鉴权 / 备注 |
|---|---|---|---|
| GET | `/api/v1/market/markets` | 市场 / 赛季列表（活跃 / 历史 / 归档） | 登录；含起止、状态、`season_no` |
| GET | `/api/v1/market/markets/{id}` | 市场详情：状态、阶段、赛季剩余时间、规则摘要、标的 / 参与人数 | 登录 |
| GET | `/api/v1/market/{id}/symbols` | 标的：最新价、涨跌、涨跌停、状态 | 登录；可缓存 |
| POST | `/api/v1/market/{id}/accounts` | 加入当前赛季（建户 + 100 万初始资金 + 入市日） | 登录；`Idempotency-Key`；仅 `preopen` / `trading`；重复返回既有账户 |
| GET | `/api/v1/market/{id}/me/account` | 我的账户摘要（可用 / 冻结、市值、总资产、买力、入市日、绝对 / 归一化收益） | 登录；仅本人 |
| GET | `/api/v1/market/{id}/me/positions` | 持仓列表（数量、可卖、冻结、成本、市值、浮盈、已实现盈亏） | 登录；分页 |
| GET | `/api/v1/market/{id}/me/orders` | 我的订单列表（状态 / 标的 / 时间过滤） | 登录；游标分页 |
| GET | `/api/v1/market/orders/{order_id}` | 订单详情 + 事件时间线 | 登录（归属）；越权 / 不存在 404 |
| GET | `/api/v1/market/orders/{order_id}/events` | 订单事件 | 登录（归属） |
| POST | `/api/v1/market/{id}/orders` | 下单（限价 / 市价） | 登录；`client_order_id` 幂等；201 `queued` / `rejected` |
| POST | `/api/v1/market/orders/{order_id}/cancel` | 撤单 | 登录（归属）；`Idempotency-Key`；终态 409 / 已撤幂等 |
| GET | `/api/v1/market/{id}/me/trades` | 我的成交明细 | 登录；游标分页 |
| GET | `/api/v1/market/{id}/me/ledger` | 我的资产流水（冻结、成交、费用、释放、解锁、调整） | 登录；可下钻分录摘要 |
| GET | `/api/v1/market/{id}/me/equity` | 权益曲线 / 每日快照（绝对 / 归一化、`active_days`、`sample_sufficient`） | 登录；支持区间 |
| GET | `/api/v1/market/me/seasons` | 跨赛季表现（赛季列表、收益、回撤、夏普、换手、策略版本） | 登录；跨历史赛季只读 |
| GET | `/api/v1/market/{id}/me/strategy-bindings` | 我的策略绑定（active 在前 + revoked 历史，S2e） | 登录；未入市 404 `ACCOUNT_NOT_FOUND` |
| POST | `/api/v1/market/{id}/me/strategy-bindings` | 绑定已回测验证日线策略 | 登录；`Idempotency-Key`；body 见 §6.3；一账户一活跃绑定 |
| DELETE | `/api/v1/market/{id}/me/strategy-bindings/{binding_id}` | 解绑 / 暂停策略 | 登录；不影响已提交订单 |
| GET | `/api/v1/market/{id}/leaderboard` | 排行（绝对 / 归一化收益、回撤、夏普、胜率、换手、费用） | 登录；`metric=...`；`owner_type=human\|ai`（S2e 可选过滤）；标 `active_days` / `sample_sufficient`；分页 |
| GET | `/api/v1/market/{id}/settlement-report` | 赛季结算报告（`settled` 后只读；之前 404 / 409） | 登录；含 hash / 生成时间 / 排行快照 / 统计 / 口径版本 |
| GET | `/api/v1/market/{id}/participants` | 参与者摘要（昵称、`human/ai`、AI 身份·风格标签） | 登录；不泄露 PII / 种子 / 私有参数 |
| GET | `/api/v1/market/{id}/symbols/{symbol}/orderbook?depth=10` | 订单簿快照（带 `seq`、时间） | 登录；读 Redis / PG 快照 |
| GET | `/api/v1/market/{id}/symbols/{symbol}/trades?limit=100` | 最新成交 | 登录；游标 / `seq` |
| GET | `/api/v1/market/{id}/symbols/{symbol}/bars?interval=1m\|1d&from=&to=` | 模拟 K 线 / 分时 | 登录；区间上限 |
| GET | `/api/v1/market/{id}/snapshot?symbols=` | 批量初始快照（状态 + 行情 + 我的账户摘要） | 登录；首屏 / 重连；未登录 401 |

**策略绑定请求 body**：

```json
{
  "strategy_id": "uuid",
  "strategy_version": 3,
  "backtest_run_id": "uuid",
  "decision_time": "pre_open",
  "params": {}
}
```

**下单请求 / 响应示例**：

```json
{
  "client_order_id": "20261224-0001-buy-600519",
  "symbol": "600519",
  "side": "buy",
  "order_type": "limit",
  "tif": "day",
  "price": 150000,
  "qty": 100
}
```

```json
{
  "order_id": "019b0c7a-...",
  "client_order_id": "20261224-0001-buy-600519",
  "market_id": "...",
  "symbol": "600519",
  "side": "buy",
  "order_type": "limit",
  "tif": "day",
  "price": 150000,
  "qty": 100,
  "filled_qty": 0,
  "status": "queued",
  "status_label": "已受理，排队撮合",
  "reservation": {"cash_cents": 15003750, "security_shares": 0},
  "created_at": "2026-12-24T02:00:00.123Z"
}
```

> 说明：150000 分 = 1500.00 元；成交额 100 × 150000 = 15,000,000 分；佣金 `max(15,000,000×25/100000=3750, 500)=3750` 分；冻结 `15,003,750` 分。

### 6.3 WebSocket 协议

- 端点 `GET /api/v1/market/ws`：升级前**强制校验登录会话**（cookie 或 `Authorization` 头），匿名 401；公共行情频道同样仅登录可订阅。
- 客户端 → 服务端：`subscribe`（`channels`: `book.{symbol}` / `trades.{symbol}` / `bars.1m.{symbol}` / `market.status` / `private.orders` / `private.account`；`last_seq`）、`unsubscribe`、`resync`、`ping`。
- 服务端 → 客户端：每条消息带 `channel`、`seq`、`ts`、`type`（`snapshot` / `delta` / `resync_required` / `pong`）、`data`；公共频道按频道单调 `seq`；私有频道按会话账户过滤，含 `event_id`、`order_id`、`status`、`filled_qty`、`reserved` 摘要。
- 首包 `snapshot` 带 `seq`，后续 `delta`；`seq` 断档 / 重连带 `last_seq`，超出保留窗口返回 `resync_required`，客户端重新取快照；心跳 15–30s；每连接频道 / 订阅上限；慢消费者丢弃增量并标记 `desync` 要求 resync，禁止无限缓冲。
- 可延：SSE 只读降级；REST 下单始终是权威路径。

### 6.4 管理 / 运维端点

| 方法 | 路径 | 说明 | 约束 |
|---|---|---|---|
| POST | `/api/v1/admin/market/markets` | 创建新赛季市场（草稿） | 赛季起止（首期 8 周）、标池、真人初始资金、费用、规则、发行计划；审计 |
| POST | `.../markets/{id}/open` | 开盘 / 进入盘前 | 幂等状态守卫；对账 / 健康检查 |
| POST | `.../markets/{id}/pause` / `resume` | 暂停 / 恢复交易 | 命令到引擎；审计；返回生效 seq |
| POST | `.../markets/{id}/close` | 每日收盘 / 日终 | 过期、T+1 解锁、权益快照、全量对账；幂等；赛季最后一日只进冻结流程 |
| POST | `.../markets/{id}/next-day` | 推进到下一交易日（S2a，§5.8） | 仅当前日已收盘且 daily 对账通过 / 队列清空；幂等（重复返回 `replayed=true`）；审计 `TRADING_DAY_STARTED` |
| POST | `.../markets/{id}/settle` | 赛季冻结 / 结算 | 仅赛季结束收盘后 / `closing_freezing`；全量对账 I1–I14 + 赛季专项（§5.8）；生成不可变报告 + 排行榜；重复幂等返回同一 `settlement_id`；失败不置 `settled`（409 `SEASON_SETTLEMENT_FAILED`） |
| POST | `.../markets/{id}/archive` | 归档已结算赛季（S2a） | 仅 `settled → archived`；幂等；审计 `SEASON_ARCHIVED`；历史只读 |
| GET | `.../markets/{id}/settlement-report` | 管理侧结算报告 / 对账 | 只读；含报告 hash、对账 run、告警摘要 |
| POST | `.../markets/{id}/symbols/{symbol}/halt` / `resume` | 单只停牌 / 复牌 | 引擎命令 + 审计；撤单策略明确 |
| GET / PUT | `.../markets/{id}/ai-population` | 查看 / 动态配置 AI 数量与组合 | PUT 带 `version` 乐观锁；边界生效；审计；资金 / 库存走发行事务；无写死默认值 |
| GET | `.../markets/{id}/ai-participants` | AI 列表 / 状态 / 配置摘要 | 不向普通用户返回种子 / 敏感参数；管理员可审阅 |
| GET | `.../markets/{id}/surveillance` | 行为监控：撤单率、单标的成交参与率、单笔 / 累计持仓、自成交尝试、异常告警 | 只读 / 过滤；数据来自 `surveillance_*` |
| POST | `.../markets/{id}/surveillance/{account_id}/pause` | 暂停某账户 / AI 新单（S2c） | 置 `frozen` / AI `paused` + 撤未成交 + 审计 `ACCOUNT_PAUSED`；不改持仓与资金；已冻结幂等；`retired` 409 |
| POST | `.../markets/{id}/surveillance/{account_id}/resume` | 恢复暂停账户（S2c） | `frozen → active` / AI `paused → active` + 审计 `ACCOUNT_RESUMED`；已 active 幂等；`retired` 409 |
| POST | `.../markets/{id}/reconcile` | 手动触发全量对账 | 返回 `run_id`；scope 含 `season_close` |
| GET | `/api/v1/admin/market/reconciliations/{run_id}` | 对账结果 / 差异 | 可导出；`resolution_type` 区分重建 / 调整 / 忽略 |
| POST | `.../markets/{id}/adjustment-requests` | 发起追加式账本调整请求 | `Idempotency-Key`；对象 / 账户、金额、原因、关联事件；系统校验后同事务写平衡分录 + 前后余额 + 审计；**无直接改余额 / 持仓 / 成交接口**；首版 `approval_required=false`，保留审批扩展 |
| GET | `.../markets/{id}/adjustment-requests` | 查询调整请求 / 结果 / 前后余额 / 审计 | 只读分页 |
| POST | `.../markets/{id}/projections/rebuild` | 从原始分录 / 事件日志重建投影 | 记录触发人 / 原因 / 差异；不改原始流水 / 事件；重建后复对账；幂等 |
| POST | `.../markets/{id}/snapshots` | 触发引擎快照 | 运维幂等 |
| GET | `.../markets/{id}/engine-status` | 引擎 lease / seq / lag / 节点 | 运维只读 |
| GET | `/api/v1/admin/market/role-leases` | 控制面角色租约只读（S4a，§5.13） | 运维只读；按 `(role, market_id, shard_id)` 排序；返回 leader / epoch / 过期时间 |
| POST | `/internal/market/strategy-decision`（Python 后端，S2d） | 策略运行器信号决策（§5.11） | 内部 token `X-Internal-Token`（`MARKET_INTERNAL_TOKEN`，未配置仅回环）；不暴露公网；PIT 截止 fail closed |
| — | `/internal/market/...` | 策略运行器 / AI Runner / 运维内部接口 | mTLS / 私网 + 内部 token；不暴露公网 |

管理员不可直接调用「改订单 / 改成交 / 改余额 / 改持仓」的内部接口；修复只能走「对账差异 → 投影重建（投影错误）或追加调整请求（经济错账）」的审计流程；资金调整保留审批扩展（`approval_required` / 审批状态），后续引入双人复核。

### 6.5 S1d 端点落地说明（v5.5）

- 登录用户端点按 §6.2 全部落地（策略绑定含 POST / DELETE；`me/equity`、`me/seasons`、`leaderboard`、`participants`、`orderbook`、`trades`、`bars`、`snapshot` 均登录后可用）；`GET /api/v1/market/orders/{order_id}` 的 `order_id` 归属校验失败与不存在同 404。
- 管理端点 S1d 落地：`POST .../markets`、`.../markets/{id}/open`、`.../markets/{id}/phase`（骨架扩展，对应 §5.6）、`.../pause`、`.../resume`、`.../close`、`.../symbols/{symbol}/halt|resume`、`.../reconcile`、`GET /api/v1/admin/market/reconciliations/{run_id}`、`.../adjustment-requests`（POST / GET）、`.../projections/rebuild`、`.../surveillance`（GET）、`.../engine-status`（GET）、`.../markets/{id}/settlement-report`（GET）。`settle`、`snapshots`、`ai-population` / `ai-participants`、`surveillance/{account_id}/pause` 留 S2 / S1e 按计划接入，S1d 不以占位 200 伪造实现。
- 所有错误响应体与 §6.1 一致：`{"error":{"code","message","detail","request_id"}}`；通用错误码：`UNAUTHENTICATED` / `SESSION_INVALID` / `ADMIN_REQUIRED` / `NOT_FOUND` / `VALIDATION_FAILED` / `IDEMPOTENCY_KEY_REQUIRED` / `CLIENT_ORDER_ID_CONFLICT` / `ACCOUNT_NOT_JOINED` / `ORDER_NOT_CANCELABLE` / `ORDER_NOT_FOUND` / `MARKET_NOT_FOUND` / `SEASON_NOT_SETTLED` / `SEASON_SETTLEMENT_FAILED`（S2a 新增，`detail.run_id` / `detail.breaks`）/ `STRATEGY_BINDING_CONFLICT` / `CLOSE_PENDING` / `AI_POPULATION_CONFLICT`（S2b 新增，PUT 版本不匹配）/ `DB_UNAVAILABLE`（S4a 新增，503）。

---

## 7. 容量评估与 SLO

### 7.1 方法与负载模型

容量由**订单事件速率**与账本 / 清算 / 扇出放大决定，而非人数。先定义负载参数和 SLO → 实测各维度饱和点 → 取最短板与安全系数 → 反推 AI 数量 / 参与人数。

- `N_ai`：活跃 AI；`f`：AI 决策频率（Hz）；`p_order` / `p_cancel`：每次决策平均新单 / 撤单；`λ_ai = N_ai × f × (p_order + p_cancel)`；
- `λ_human`：真人命令速率（开环突发 + 闭环用户）；`λ_total = λ_ai + λ_human`；
- `r_fill`：每张主动单平均成交笔数；`λ_trade = λ_total × 主动单比例 × r_fill` → 清算任务速率；
- `M_ws`：订阅连接 × 频道 × 推送频率；`S_journal`：日志字节 / 秒；`T_replay = 日志长度 / 回放速率`。

```
N_ai_max = min(
  订单约束: (α × C_order − λ_human_peak) / (f × (p_order + p_cancel)),
  成交约束: (α × C_settle − 真人成交) / (每 AI 平均成交笔数 / 秒),
  扇出约束: 由 M_ws 实测上限反推,
  内存 / WAL / 恢复约束: 由实测增长与 RTO 反推
)
```

`C_order` = 端到端可持续订单命令 / 秒；`C_settle` = 可持续清算成交 / 秒；`α` = 安全系数（建议 0.6）。任何人数结论必须引用 S3 实测 `C_*`、`p_*`、环境与日期。

### 7.2 基准测试矩阵

**环境口径**：本地只做功能 / 进程级恢复 / 多进程测试；S3 单机基准在**一台 8C16G Linux 云服务器**完成（记录云厂商、CPU / 内存 / 磁盘 / 内核、PG 配置、镜像 / 版本、网络、日期；另做本地基准则单列）。**必须至少两组场景**：

1. 共享市场独立运行（不启动 RAG 重负载）——Market Core 基准；
2. 与现有 QuantSage API / RAG / 回测 / 任务执行同机混合运行——资源竞争与性能退化（CPU / 内存 / 网络 / DB IO）；
3. 条件允许：服务拆分部署测试（评估隔离效果与成本）；不阻塞两组必测。

| 层 | 内容 / 档位 | 观测指标 | 输出 |
|---|---|---|---|
| 微基准 | 订单簿 / 集合竞价 / 快照序列化；10 万 / 100 万订单，深度 5/20/50 档 | orders/s、ns/order、p50/p99、分配 | 单核上限 |
| 准入 / 冻结 | HTTP 下单 + PG 预留；并发 16/64/256；同账户 vs 分散 | TPS、p99、锁等待、死锁率 | `C_intake`、热点拐点 |
| 清算 | 成交清算事务；账户热点 / 均匀；1 手 vs 扫多档 | fills/s、清算延迟、DB CPU | `C_settle`、清算 lag |
| 端到端 AI | AI 数 50/100/200/400/800；tick 0.5/1/2/5 Hz；撤单率 0/30%/70%；标的 10/30/100 | 订单 p50/p95/p99、撮合、清算 lag、资源、错误 | 饱和点与首个违反 SLO 档位 |
| 真人闭环 | 10/25/50 并发；开盘 10× 突发 | 成功率、p99、查询延迟 | 真人参与容量 |
| WS 扇出 | 100/500/1000 连接；1/5/10 频道；全市场 tick | 扇出延迟 p99、补齐次数、内存、带宽 | 扇出上限 |
| 恢复 / RTO | 日志重放 + 快照；1 万 / 10 万 / 100 万命令；杀 leader | 重放耗时、首个成交时间、一致性 | 快照策略 / RTO 参数 |
| 混合 / 长稳 | 独立 vs 混合；30–60 分钟、1h soak；可选拆分 | 两组 SLO、退化幅度、资源曲线、GC、WAL | 容量定档 / 告警阈值 |

工具：Go 负载生成器（AI dry-run / HTTP / WS、开放环突发）、`oha` / `vegeta`、`pg_stat_statements` / `EXPLAIN (ANALYZE, BUFFERS)`、`pprof` / `perf`、Prometheus；脚本与原始结果放 `docs/private/Pn-n/P6-Sm/baseline/`；报告写环境、命令、版本、日期。

### 7.3 SLO（S0 冻结初值，S3 实测修订）

| 指标 | 初始目标 | 说明 |
|---|---|---|
| 下单准入 `POST /orders` p99 | ≤ 200ms | 不含等撮合；含 DB 事务与幂等 |
| 订单被引擎处理延迟 p99 | ≤ 300–500ms | 批处理 / NATS 唤醒优化 |
| 行情增量扇出 p99 | ≤ 500ms（目标负载） | 与 `seq` 对齐 |
| 撤单生效 p99 | ≤ 500ms | 请求到引擎撤销（未先成交） |
| 清算 lag p95 / p99 | ≤ 2s / ≤ 5s | 成交到账本 / 持仓可见 |
| 错误率 | < 0.1%（目标内档位） | 不含业务拒绝 |
| 对账差异 | 0 | 任意档位、任意故障演练后 |
| 内存 / WAL | ≥ 20% 余量；1h 增长可预测 | 防 OOM / 写满 |
| 应用层 RPO / RTO | 已确认写入 RPO = 0（PG 正常提交前提）；Engine leader 切换 RTO ≤ 15s（目标） | S4 级别 B 实测；写明降级容量 |
| 数据库 RPO / RTO | 按部署级别：双机单主（无 DB HA）不承诺自动切换 / RPO 0；级别 C（第三节点 / 托管 PG HA）记录复制方式与实测 | 不得混写 |
| 混合负载退化 | 场景 2 记录 SLO 达成、延迟 / 吞吐退化、资源占用；关键 SLO 不违反 + 余量 ≥ 20% 为人工阈值 | S3 报告对照表 |

**S3 实测修订（v5.17，用户确认 2026-12-26）**：**数值阈值维持初值，不收紧也不放宽**（独立与混合推荐配置下均有通过档，现有阈值可区分饱和 / 失败档）；补充适用范围与判定口径：

- 适用环境：数值阈值对**独立场景**与**混合场景**（仅 §7.7 固定轻背景 + §7.4 推荐配置）均适用；全量 RAG / 更重背景 / 服务拆分未测，不承诺。
- 引擎处理 p99：保持 300–500 ms 目标带、判定上界 500 ms（独立 r600 243.2 ms / 混合 r300 250.9 ms pass；混合 r360 572.6 ms fail）。
- 行情扇出 p99 ≤500 ms 的目标负载明确为独立场景 **100 连接 ×≤10 频道 / 500 连接 ×≤5 频道 / 1000 连接 ×≤5 频道**（分别实测 140/187/442、173/189、201/227 ms 通过）；500/1000 连接 ×10 频道（1,443/1,692 ms）为已知架构限制，不计入 SLO 承诺；**混合场景 WS 未测**，需 S4/后续补测。
- 混合负载退化：保留「关键 SLO 不违反 + 余量 ≥20%」；余量判定覆盖延迟 / 吞吐 / 内存 / WAL / 磁盘，**不包含 CPU 余量**（混合下 CPU 持续 ~98% 为已记录资源边界；若要求 CPU ≥20% 余量，只能关闭 RAG 背景 / 拆分服务 / S4 双机）。
- 内存 / WAL / 磁盘：可用内存 ≥20% 总内存；WAL 目录 ≤80% `max_wal_size`（8 GB）；磁盘可用 ≥20%。独立 / 混合 30 分钟长稳均满足（可用内存 min 12.26 / 9.67 GiB；WAL 目录 1.09 GB = 13.6%；磁盘可用约 52/79 GB）。
- 应用层 RTO：同 leader 重启 ≈229 ms、新 leader 接管 ≈10.03 s（独立场景实测，≤15 s 目标）；混合场景未重复恢复演练；跨节点 / DB 故障 RTO 留 S4，不把单机 kill 演练写成多机 HA。
- 错误率：市场 `error_rate=0`（业务拒绝单列）；背景 API 读的少量传输错误计数（3/53,077=0.0057%、4/315,528=0.0013%）低于阈值、单列记录，不混入市场错误率。

**饱和点**：阶梯升载，第一个使关键 SLO 违反或错误率超阈值的档位；安全档位取饱和点 60%（可调整但需写明理由）；业务拒绝不剔出负载模型。

### 7.4 8C16G 资源预算与 AI 默认数量

- 单台 8C16G 若同时跑现有 RAG + Qdrant + 回测 + 完整共享市场（尤其 CPU-only RAG；现有 RAG 读数为 Mac MPS，不可套用 Linux），资源会非常紧；开发 / 功能演示允许同机，S3 必须做独立与混合两组对照。
- 预算估算（实测校准）：OS / Docker 0.8–1.5GB；现有 Python API 0.7–2.6GB（S6 2w 峰值 2.64GB）；RAG CPU-only 2–3GB；Qdrant 1.5–2GB；PG 2–4GB（shared_buffers 2–4GB）；Redis 0.1–0.3GB；NATS 0.1GB；Go market-core 0.3–0.8GB；AI Runner 0.2–0.5GB；Gateway / WS 0.2–0.5GB；前端 0.4–0.7GB；余量 1.5–2.5GB；总 ~11–15GB，CPU 8 核需隔离 Engine / PG / AI。
- **AI 默认数量不提前固定**：S3 前仅按功能 / 行为实验由管理员配置可调数量，不写默认值、不宣称容量；S3 后按 `N_ai_max` 公式与实测确定推荐值，实际配置取安全档位 50%–70%，留真人突发、加标的与混合负载余量；记录配置版本 / 环境 / 日期，并受 S2 资金档 / 参与率模型约束。
- 扩容触发：队列持续 > 1s、准入 p99 连续超 SLO、清算 lag p95 > 2s、DB CPU > 70%、内存 > 80%、恢复时间 > RTO → 先加 shard 并行度 / 拆进程 / 优化批处理；再评估服务拆分 / 扩容 / 独立市场；不默认多房间。

**S3 容量定档与推荐配置（v5.17，用户确认 2026-12-26；实测环境：单台阿里云 8C16G `ecs.c9i.2xlarge` / PG 18.6 / 4 shard × 4 engine + 4 shard 亲和 settler / `MARKET_SNAPSHOT_EVERY=5000`；证据私有 `P6-S3-容量报告.md`、`baseline/s3b-env-20261226-080346/`、`baseline/s3c-env-20261226-1130/`、`baseline/s3d-supplemental-20261226-1220/`、`baseline/s3d-ai-fill-20261226-1225/`）**：

| 项目 | 独立场景（S3b 场景 1） | 混合场景（S3c + S3d 补充，§7.7 固定背景） |
|---|---:|---:|
| `C_order`（命令/s，最大通过档 / 下一档 fail） | **600**（r600 pass / r800 fail） | **300**（r300 pass / r360 fail） |
| `C_order` 安全 60% | **360** | **180**（若要求全指标 ≥20% 余量取 r250 = 250） |
| `C_settle`（trades/s，最大通过档 / 下一档 fail） | **151.78**（cancel30 pass / cancel0 184.2 fail） | **61.16**（rate200 pass / rate250 76.81 fail） |
| `C_settle` 安全 60% | **91.07** | **36.70** |
| `C_intake` | 分散 ≈1,210 req/s（c64 p99 169.5 ms；c256 fail）；同账户 845–1,158 req/s（c16-same 66.7 ms；c64-same 385 ms fail） | 未单独测；human c10 95.0 ms、rate r300 178.9 ms 通过 |
| 真人安全并发（严格 + ≥20% 余量） | **c25**（c50 intake 219.2 ms fail） | **c10**（c25 严格 pass 无余量：194.9/478.2/460.5 ms；c50 fail） |
| `N_ai_max_order` / `N_ai_max_settle`（α=0.6） | 597.31 / **192.58** | 280.64 / **84.61** |
| **`N_ai_max`（min）** | **192.58** | **84.61** |
| **推荐 AI 总数（11 组等分；安全系数）** | **110（11×10，0.571）** | **55（11×5，0.650）** |
| **推荐配置版本名 / 日期** | `s3-standalone-v1` / 2026-12-26 | **`s3-same-host-v1`（默认推荐）** / 2026-12-26 |
| 推荐配置 targets（`config` 省略 = `ai_constraints_v1`） | 11 组各 10（retail×4、institution×2、fund×2、capital_player×1、market_maker×2） | 11 组各 5（同上比例） |
| WS fanout 目标负载 | 100×1/5/10、500×1/5、1000×1/5 pass；500/1000×10 fail | 未测（不承诺） |
| 恢复 | 同 leader 229 ms / 新 leader 10.03 s；30 分钟长稳全 pass | 30 分钟混合长稳全 pass；恢复未重复演练 |
| 资源 / WAL 边界 | 30 分钟长稳可用内存 min 12.26 GiB、DB 477.4 MB、WAL 目录 1,090.5 MB、deadlocks 0 | 30 分钟长稳 CPU avg 98.2% / max 99.6%（CPU 无 20% 余量）、可用内存 min 9.67 GiB、DB 469.6 MB、WAL 目录 1,090.5 MB、deadlocks 0 |

- 公式输入（kept ai100 复跑；单日夹具仅 18/100 AI 账户下单，已记录夹具边界）：独立 `f=1.0 Hz`、`p_order+p_cancel=0.5086`、`human_peak=56.21/s`（c25）、`human_fill=15.52/s`、`AI fill=0.3923/AI/s`；混合 `f=1.0 Hz`、`p_order+p_cancel=0.5745`、`human_peak=18.77/s`（c10）、`human_fill=6.06/s`、`AI fill=0.3621/AI/s`；两种场景均由成交约束主导；WS / 内存 / WAL / 恢复约束经核对有余量、不进一步收紧。未把实测 800 AI pass 写成默认推荐（Runner 单进程有效周期受限：800 AI ≈0.15 周期/s；更大规模待 S4 / 多进程 Runner 复验）。
- 推荐配置是「推荐配置版本」，**不是写死产品默认值**：`ai_constraints_v1` 参数不改、`ai_population_config` 不预置；管理员经 `PUT .../ai-population` 应用（版本名与日期写入审计 / 报告）；私有草案 `P6-S3-ai-population-recommendations.json`。**默认推荐 `s3-same-host-v1`**（单机 8C16G 同时运行现有 QuantSage CPU-only RAG 固定背景）；独立部署用 `s3-standalone-v1`。
- 边界：混合结果仅对 §7.7 固定轻背景 + 同 PG 实例分库 + 前端未启动 + 场景 3 未开展成立；生产余量 / 跨节点 HA 留 S4；`C_intake` 混合未单测；auction O(N) 未修；不将单机结果写成多机 HA。

### 7.5 基准工具与测量契约（S3a，v5.12）

**工具**：新增独立二进制 `market/cmd/market-bench`（`go build ./cmd/market-bench`，核心在 `market/internal/bench/`，复用 `internal/engine` / `internal/marketpg` / `internal/domain` / `internal/ai`，不新增第三方依赖）。脚本落 `market/scripts/bench/`；原始结果只写私有 `docs/private/Pn-n/P6-Sm/baseline/`，不入库。`market-bench` 所有结果 JSON 带 `schema_version: 1`、`tool`、`subcommand`、`run_id`、`scenario`、`tier`、`tier_index`、`git_commit`（脚本经 `MARKET_BENCH_GIT_COMMIT` 注入）、`started_at` / `ended_at`（UTC RFC3339 毫秒）、`duration_seconds`、`config`、`host`。不伪造数字：无法计算的字段写 `null` 并给 `notes`。

| 子命令 | 职责 | 关键参数 | 输出要点 |
|---|---|---|---|
| `seed` | 建临时基准库与夹具：新建数据库 `qs_market_bench_<UTC ts>_<hex>`、建最小 `public.users`（若缺）、`marketpg.Migrate`、管理员 / 人类账号 + HS256 JWT、`CreateSeason`（单交易日、`600001` 起主板标的）、`PutAIPopulation`、`OpenMarket(continuous)`、人类 `JoinSeason` | `--admin-dsn`（或 `MARKET_BENCH_ADMIN_DSN`）、`--out-dir`、`--symbols`（默认 10，1–100）、`--humans`（默认 10，1–256）、`--ai-total`（默认 0，0–1000）、`--shards`（默认 1）、`--trade-date`（默认 `2027-01-04`）、`--jwt-secret` 或 `JWT_SECRET`、`--market-name` | `seed.json`（0600）：`database_url`、`admin_dsn`、`database_name`、`market_id`、`trade_date`、`symbols[]`（含 `prev_close` / `limit_up` / `limit_down`）、`admin_token`、`humans[]`（`user_id` / `account_id` / `token`）、`ai_targets[]`；stdout 不回显 token / 密码 / DSN |
| `load http` | HTTP 负载：下单 / 撤单 / 读请求；封闭环并发或开放环速率；同账户 vs 分散；价格模式；撤单率；开盘突发 | `--seed-file`、`--base-url`、`--scenario`、`--tier`、`--tier-index`、`--concurrency`、`--rate`（0 = 封闭环）、`--duration`、`--accounts`、`--symbols`、`--qty`（整手 100 的倍数）、`--cancel-ratio`、`--market-ratio`、`--read-ratio`、`--price-mode`（`passive` / `aggressive` / `mixed`）、`--price-offset-bps`（默认 50）、`--think-ms`、`--burst-multiplier` / `--burst-seconds`（仅开放环）、`--seed`、`--out` | 请求总数 / 状态码分布 / 业务拒绝分布 / 错误率；`latency_ms`（`submit` / `cancel` / `read` 各 p50 / p95 / p99 / max / min / count）；`action_counts`；`per_second[]` 时序 |
| `load ws` | WS 订阅与扇出延迟：并发 N 连接订阅指定频道；按频道类型算「客户端收到时间 − 事件 DB 时间」 | `--seed-file`、`--base-url`、`--scenario`、`--tier`、`--tier-index`、`--conns`、`--channels`（显式频道名列表；或省略时按 `--symbols` 生成 `book` / `trades` / `market.status`，每连接 ≤ 32 频道）、`--duration`、`--out` | 连接成功 / 失败数、`messages`（snapshot / delta / delta_no_timestamp / resync_required / errors / bytes）、`fanout_ms`（总 + 按频道 kind 的 p50 / p95 / p99 / max / min / count）、`per_second[]` |
| `micro` | 引擎内存微基准（`continuous` 连续撮合 / `rest` 挂单撤单 / `auction` 集合竞价 + uncross / `snapshot` 快照序列化） | `--orders`（默认 100000）、`--depth`（默认 5，1–100）、`--symbols`（默认 1）、`--mode`、`--out` | `orders_per_sec`、`ns_per_order`、`p50_ns`、`p99_ns`、`allocs_per_order`、`alloc_bytes_per_order`、`trades`、`snapshot_bytes`、`snapshot_ms`、`uncross_ms`（auction） |
| `replay` | 恢复耗时：`memory`（内存引擎快照 + 日志尾回放）与 `pg`（临时库写快照 + `COPY` 日志，真实 `EngineHost.AcquireLease` + `LoadEngine` + `CurrentStateHash` 校验） | `--mode`（`memory` / `pg`）、`--commands`（默认 10000）、`--snapshot-tail`（默认 1000）、`--admin-dsn`（`pg` 必填）、`--out` | `snapshot_seq`、`snapshot_bytes`、`tail_entries`、`restore_ms` / `replay_ms` / `us_per_entry`（memory）、`load_engine_ms`（pg）、`state_hash_match` |
| `monitor` | 宿主 / 进程 / PG 采样（长格式 CSV：`ts,category,scope,metric,value`） | `--out`、`--interval`（默认 1s）、`--dsn`、`--bin`（默认 `market-core`）、`--roles`（默认全角色）、`--duration`（0 = 直到信号） | `host`（`cpu_pct` / `mem_used_bytes` / `mem_avail_bytes` / `mem_total_bytes` / `load1` / `disk_used_bytes` / `disk_total_bytes` / `net_rx_bytes_per_sec` / `net_tx_bytes_per_sec`）、`proc`（每角色 `cpu_pct` / `rss_kb`）、`pg`（`db_size_bytes` / `wal_bytes` / `xact_commit` / `xact_rollback` / `deadlocks` / `connections` / `active_connections`）；Linux 用 `/proc`，macOS 仅本地冒烟（best effort） |
| `summarize` | 等管道排空 → 读 `runs/*.json` + DB 时间窗，输出 SLO 判定、原始计数与容量公式 | `--results-dir`、`--dsn`、`--seed-file`、`--base-url`、`--reconcile`（先调 `POST .../reconcile`）、`--drain-timeout`（默认 30s）、`--slo-file`、`--capacity-inputs`、`--out-dir` | `summary.json` + `summary.md`（见下） |
| `cleanup` | 删除 `seed` / `replay` 建的临时库（幂等；仅删 `qs_market_bench_` / `qs_market_replay_` 前缀库） | `--seed-file` | 仅打印删除结果 |

**夹具默认值（写入 SPEC，供 S3b 复现）**：

- 交易日：显式 `--trade-date`（默认 `2027-01-04`，单交易日；不依赖日历文件）；`season` 区间 = 该日。标的池：`600001..6000NN`（主板 10%），`prev_close=1000` 分，`issued_shares=10_000_000_000`，`float_shares=5_000_000_000`，`shard_id = i % shards`。
- AI 目标：`--ai-total N` 按 S2e 校准组合（11 组：retail×conservative/steady/trend/speculative、institution×steady/trend、fund×steady/contrarian、capital_player×aggressive、market_maker×steady/conservative）等比例分配：`base=N/11`，序号 `< N%11` 的组合得 `base+1`，其余 `base`，跳过 0；不写产品默认值（`ai_constraints_v1` 冻结参数，仅实验夹具）。
- 人类账号：`--humans H` 个 `public.users` 行 + JWT（`sub` / `ver` / `iat` / `exp` / `rem`，与 `qs_session` 同格式，TTL 24h）；管理员账号 `role=admin` 用于管理端点。
- 本地冒烟夹具 `symbols=3 humans=4 ai=11`（含 2 个做市商组合提供双边报价，使成交 / 清算 / `trades` 频道都能被冒烟覆盖；数量只作夹具，不是产品默认）。

**测量口径（冻结）**：

| 指标 | 来源 / 公式 |
|---|---|
| 下单准入 p99 | `load http` 客户端 `latency_ms.submit.p99`（HTTP 2xx；业务拒绝为 2xx 且 `status=REJECTED`，计入延迟、不计入错误率）；非 2xx（含 4xx / 5xx）+ 传输错误 / 超时计入错误率 |
| 引擎处理延迟 p99 | PG：`engine_commands`（`SUBMIT_ORDER`）在 `[started_at, ended_at]` 内 `percentile_cont(0.99) WITHIN GROUP (ORDER BY EXTRACT(EPOCH FROM (done_at - created_at))*1000)`（`done_at IS NOT NULL AND status='done'`；`now()` 为事务开始时间，报告注明近似） |
| 撤单生效 p99 | PG：`engine_commands`（`CANCEL_ORDER`）同法 `created_at → done_at`；客户端 `latency_ms.cancel.p99` 单列交叉校验 |
| 行情扇出 p99 | `load ws`：delta 到达客户端时间 − 对应事件 DB 时间（`book` 用 `data.ts`；`trades` 用 `data.trades[].created_at`；`private.orders` 用 `events[].updated_at`）；snapshot / resync 不计延迟、只计数；要求负载生成器与 DB / API 同机或时钟同步（报告注明） |
| 清算 lag p95 / p99 | PG：`trades` 在 `[started_at, ended_at]` 内 `settled_at - created_at` 的 `percentile_cont(0.95 / 0.99)`；未清算笔数单列 |
| 错误率 | `(http errors + ws 连接失败 + ws error 消息) / (http 请求总数 + ws 连接请求数)`；业务拒绝单列、不计错误率、保留在负载模型计数中 |
| 资源 / WAL | `monitor` CSV（宿主 / 每角色进程 / PG 大小与 WAL / 事务计数 / 连接）；`net_*_bytes_per_sec` 为采样区间速率；`pg_stat_statements` 在 S3b 基准环境另行开启（S3a 工具不强依赖） |
| 计数与观测速率 | `summarize` 输出窗口内 `orders_submitted` / `orders_rejected` / `orders_cancelled` / `trades` / `trades_settled` / `order_fills` / `journal_entries` / `journal_bytes`（`octet_length(payload::text)` 之和）/ `engine_submit_commands` / `engine_cancel_commands` 及每秒速率；`p_*` 由报告基于这些原始计数 + 负载配置推导并注明公式 |
| 对账 | `summarize --reconcile` 调用管理端点 `on_demand` 全量对账（调用前等待 `engine_commands` / `settlement_tasks` pending 清零，`--drain-timeout`；`I7` 要求窗口内交易均已清算，活负载下会产生瞬态 break），记录 `run_id` / `status` / `breaks`；未通过或 0 差异不成立时报告不得写「对账通过」 |

**`summarize` 输出**：`summary.json`（`runs[]` 每项按 `(scenario, tier)` 合并该档 `load http` + `load ws`（同键重复取较新者并记 note），含 `slo` 判定、`db` 派生分位与计数、`observed_rates`、`overall: pass|fail|incomplete`；`scenarios{}` 按 `tier_index` 排序列出各档，第一个任一适用 SLO 失败（或错误率超阈）的档位为 `saturation_tier`，并给 `safe_ratio: 0.6`；`capacity` 块）+ `summary.md`（SLO 对照表 / 饱和与安全档位 / 容量公式输入输出 / 缺口标注）。默认 SLO 阈值取 §7.3 初值：`intake_p99_ms=200`、`engine_processing_p99_ms=500`（目标带 300–500，判定取上界 500 并注明）、`ws_fanout_p99_ms=500`、`cancel_effective_p99_ms=500`、`settle_lag_p95_ms=2000`、`settle_lag_p99_ms=5000`、`error_rate=0.001`；`--slo-file` 可覆盖。`capacity` 由 `--capacity-inputs` JSON 计算（缺项 → `null` + 原因）：`n_ai_max_order = (alpha*c_order_orders_per_sec - human_peak_order_rate) / (ai_decision_hz * p_order_plus_p_cancel)`、`n_ai_max_settle = (alpha*c_settle_trades_per_sec - human_fill_rate_per_sec) / ai_fill_rate_per_ai`、`n_ai_max = min(两者正值)`；`alpha` 默认 0.6；负值钳到 0 并记 note；WS / 内存 / WAL / 恢复约束由报告补充（不在此公式内）。

**环境变量（S3a 唯一产品侧改动）**：

- `MARKET_DB_MAX_CONNS` / `MARKET_DB_MIN_CONNS`：所有 `market-core` 角色（`roleproc.newPool`）及 `market-bench` 的 pgxpool 连接数上限 / 下限；正整数；未设 / 非法 / ≤0 回退 pgx 默认（保持现有行为）；若 `min > max` 以 max 为准。S3b 调优用，不改变默认值。

**脚本**：`market/scripts/bench/run_smoke.sh`（本地冒烟：建库种子（`symbols=3 humans=4 ai=11`）→ 编译 `market-core` / `market-bench` → 起 `api`（`MARKET_LOCAL_WORKER=0`）/ `engine` / `settler` / `ai` + `monitor` → `micro` / `replay`（memory + pg）→ `load ws` 与 `load http` 并行 → 停 AI 源并 `summarize --reconcile`（等管道排空）→ `cleanup`；结果写私有 `baseline/s3-smoke-<ts>/`，明确标注「local smoke / not capacity」）；`market/scripts/bench/README.md` 写清用法与限制；`market/scripts/README.md` 更新占位说明。

### 7.6 S3b 单机 8C16G 基准执行与调优约定（v5.13）

**工具增补（v5.13）**：

- `seed --seed-shares N`（默认 0，非负且为 100 的倍数）：`JoinSeason` 后为每个模拟人类账户在每个标的上经 `IssueInitialShares` 发行 N 股（`buy_date = sellable_date = trade_date` 的可卖初始批次）；仅基准夹具，不是产品默认；`seed.json` 记录 `seed_shares`。
- `load http --buy-ratio R`（0..1，默认 0.5）：提交动作中买单概率（1.0 = 纯买盘，0.0 = 纯卖盘）；与 `--cancel-ratio` / `--market-ratio` / `--price-mode` 兼容；结果 `config` 记录。
- **engine 角色租约续期修复**：`roleproc.engine` 在批次循环 `drainPendingBatches` 中每次 `ProcessAll` 前 `RenewLease`（原实现只在每轮 poll tick 开头续租，持续积压 > lease TTL 时租约失效导致 fencing 重建，云上冒烟观察到每 ~10s 一次）；`ErrLeaseLost` 处理与默认 `MARKET_LEASE_TTL_MS` 不变；新增 `engine_loop_test.go` 回归覆盖续租调用次数与错误传播。
- `MARKET_ENGINE_SHARDS`（可选，逗号分隔 shard id；未设 = 全部 shard，原行为不变）：engine 角色只处理指定 shard 的命令与租约；用于 S3b 调优的「多 engine 进程按 shard 分摊」（SPEC §7.4 扩容触发第一步：加 shard 并行度 / 拆进程）；非法值启动即失败退出。`MARKET_SETTLER_SHARDS`（可选，逗号分隔 shard id；未设 = 全部任务，原行为不变）：settler 只处理指定 shard 的任务；**每个 shard 仍由单进程按 `engine_seq` 有序处理**。S3b 实测修正：多 settler 全部处理所有 shard 会乱序（同一订单先释放预留后成交清算）触发 `trade reservations invalid/closed` 并卡住队列；按 shard 亲和每 shard 单进程即可并行分摊且保持顺序（正式矩阵 4 shard × 4 settler，对账 0 差异验证）。

**正式矩阵环境（S3b 期间固定，不逐档变化）**：阿里云 cn-shanghai `ecs.c9i.2xlarge`（8 vCPU Intel Xeon 6982P-C / 16 GiB / 80 GiB ESSD / Ubuntu 24.04.5 / kernel 6.8.0-151）；Docker 29.1.3；PostgreSQL 18.6 容器（`shared_buffers=4GB`、`effective_cache_size=8GB`、`max_connections=300`、`work_mem=16MB`、`maintenance_work_mem=512MB`、`wal_buffers=64MB`、`max_wal_size=8GB`、`checkpoint_timeout=15min`、`wal_compression=on`、`synchronous_commit=on`、`shared_preload_libraries=pg_stat_statements`、`cpus=4.0`、`mem_limit=7g`、`shm_size=1gb`）；Redis 7 / NATS 2.11 单节点已部署但不参与市场热路径；镜像经 `docker.m.daocloud.io` 拉取（云机访问 Docker Hub 超时；PG 摘要与 §7.5 相同）；负载生成器 / monitor / 角色 / PG 同机；完整环境元数据与 commit 写入私有基线目录，报告复述（不写公网 IP）。

**S3b 采样矩阵（一维主阶梯 + 关键交叉；不做 5×4×3×3=180 全笛卡尔；报告如实列已测 / 未测组合）**：

- 微基准：`continuous` / `snapshot` × {100k, 1M} × 深度 {5,20,50}；`rest` × {100k,1M} × 深度 5；`auction` 100k（1M 不跑：见下）。
- 准入 / 冻结：并发 {16,64,256} × {同账户(1), 分散(256)}；`--buy-ratio 1`（无持仓卖单不混入）+ `--cancel-ratio 0.5` 保持现金 / 预留在途稳定；被动限价、无成交；记录业务拒绝。
- 清算：{热点(2 账户), 均匀(64 账户)} × {1 手(100 股), 扫多档(5000 股)}；`--seed-shares` 提供卖盘库存、激进双边成交；记录 `C_settle`、清算 lag、DB CPU。
- 真人闭环：并发 {10,25,50} 连续负载（含读请求；`--seed-shares` 买卖合法）+ 开放环开盘 10× 突发（`--rate` + `--burst-multiplier 10`）。
- WS 扇出：连接 {100,500,1000} × 频道 {1,5,10}（同连接多频道 ≤32），背景持续订单 / 成交事件。
- 端到端 AI：真实 `market-core ai` 为主轴——AI 数 {50,100,200,400,800}（固定 tick 1Hz、标的 10、`ai_constraints_v1` 冻结参数、按 11 组比例分配）；tick {0.5,1,2,5} Hz（`MARKET_AI_POLL_MS` 2000/1000/500/200）；标的 {10,30,100}；撤单率 {0,30%,70%} 用合成 `load http --cancel-ratio` 与真实 AI 分表；记录实测 AI 决策频率 / 撤单率 / 业务拒绝。
- 恢复 / RTO：`replay` 10k / 100k / 1M（memory + pg）；engine 角色 kill -9 → lease 过期 → 重启 → 重放 → 首个后续命令 / 成交时间（RTO）。
- 长稳 / 过载：30–60 分钟独立长稳（安全档位）+ 过载后全量对账 0 差异。

**调优边界（D5）**：先测基线；按证据调 `MARKET_SNAPSHOT_EVERY`、`MARKET_DB_MAX_CONNS` / `MIN_CONNS`、`MARKET_ENGINE_BATCH`、`MARKET_ENGINE_SHARDS`、`MARKET_SETTLER_SHARDS`（按 shard 亲和分摊）、`MARKET_WS_POLL_INTERVAL_MS`、`MARKET_SETTLER_POLL_MS` 或批处理；每项 before/after + 回归；产品缺省值变更须写入 SPEC 并另获确认；不引入架构级改动（NATS 扇出 / outbox / 新存储等）。

**已知发现（暂不修，报告如实记录）**：`engine.crossingSameAccountOrders` 每次提交扫描对手盘至新单价格的全部挂单（O(N)），`micro --mode auction` 10 万单仅 1,882 orders/s（531µs/order）；100 万 auction 未取得读数（已中止）。仅影响集合竞价大量挂单，不阻塞连续交易 S3b；候选后续优化（S5 / 另议）。


**S3b 场景 1 执行结果（v5.14；完整报告私有 `docs/private/Pn-n/P6-Sm/P6-S3b-场景1.md`）**：

- **脚本入库**：`market/scripts/bench/cloud/`（`docker-compose.bench.yml` / `run_matrix.py` / `README.md`）；S3b 私有基线 `docs/private/Pn-n/P6-Sm/baseline/s3b-env-20261226-080346/`（环境元数据、二进制 sha256、全部档位原始结果、30 分钟长稳、调优控制档；不入库）。
- **最终环境**：同 §7.6 固定口径（PG 容器 `cpus=4.0` 桥接 5543；4 shard × 4 engine + 4 shard 亲和 settler；`MARKET_SNAPSHOT_EVERY=5000`；Redis/NATS 不参与热路径）；调优实测：PG cpus 4→6 无实质收益（engine p99 5,484→5,446ms）、host 网络更差（16,877ms、host CPU 97%）已回退；4 shard 并行把开放环 SLO 饱和区从 (400,600) 推到 (600,800]（r600 1 shard engine p99 3,249.5ms fail vs 4 shard 243.2ms pass）；4 shard 亲和 settler 把 hot-1lot / uniform-1lot settle p95 从 14,983 / 18,683ms 降到 5,454 / 5,469ms（2.7–3.4×）；多 settler 全量并行乱序问题记录为已知限制。
- **微基准 / 恢复**：单核 continuous 100k/1M × depth 5/20/50 = 308k–343k orders/s（p50 ≈1.1–1.3µs、p99 ≈10–12µs）；rest 513k–558k orders/s；snapshot 模式 362k–510k；auction 100k 仅 1,882 orders/s（`crossingSameAccountOrders` O(N)；1M 中止，未取得读数）；replay memory restore 10k/100k/1M = 19.1/225.1/3,027.3ms、PG `LoadEngine` 39.4/300.9/3,606.0ms（state hash 全一致）。
- **准入 / 冻结**：分散 intake p99 通过 ~1,210 req/s（c64-disperse 169.5ms；c256 629.6ms 失败）；同账户通过上限 845–1,158 req/s（c16-same 66.7ms / c64-same 385.0ms 失败）；engine p99 在 c16 因 offered 845–1,281 actions/s 即超 4.4–5.1s fail。
- **速率阶梯**：r50–r600 全 pass，r800 首个违反（engine p99 581.5ms、cancel 566.7ms）；**`C_order = 600` 命令/s（保守最大通过档，安全 60% ≈360 命令/s）**，饱和区 (600,800]。
- **清算**：4 shard 亲和 settler 下 cancel30（151.8 trades/s）settle p95 161ms / p99 242ms 全 pass；cancel0（184.2 trades/s）p95 2,427ms fail；**`C_settle ≈ 152` trades/s（保守最大通过档，安全 60% ≈91 trades/s）**；settlement 矩阵 hot-sweep 90.2 trades/s pass、hot-1lot/uniform 1 手在 150–202 trades/s 因 engine 排队与 settle p95 ~5.5s 失败；全档 `unsettled=0`。
- **真人闭环**：c10/c25 全 pass（c25 intake p99 85.3ms、engine 373.8ms、settle p99 170.9ms）；c50 intake p99 219.2ms 首个失败；burst-10x 全 pass（18.2ms）。饱和点 c50，安全档 c25。
- **WS 扇出**：所有连接成功、0 resync / 0 error；fanout p99 ≤500ms 通过：100×1/5/10 = 140/187/442ms、500×1/5 = 173/189ms、1000×1/5 = 201/227ms；500×10 = 1,443ms、1000×10 = 1,692ms 失败；500/1000 连接下背景 intake p99 多在 225–318ms 失败（c1000-ch5 152ms 除外）。根因：Hub 进程内 200ms 轮询 PG + 公共频道按 (market,account,channel) 复制状态；架构改造（NATS 扇出 / 公共频道去重）留 S4/S5。
- **E2E AI（真实 `market-core ai` + 4 并发参考人类流）**：50–800 AI × tick 0.5/1/2/5Hz × 标的 10/30/100 全部 SLO pass；AI 拒绝均为 `REJECT_RISK_LIMIT`；Runner 单进程有效周期受限（100 AI ≈0.45–0.85 周期/s，2Hz/5Hz 配置仅 ~1.2/2.15 周期/s；800 AI 首周期 ~12s、~0.15 周期/s、首轮 2,889 单；100 AI ×100 标的 3,601 单、~0.15 周期/s）；单日无历史日线 → 方向型风格无信号（夹具局限，不声称全风格交易）。合成撤单率（分表）：cancel0/30/70 trades/s 184.2/151.8/95.9；cancel0 settle p95 2,427ms fail、cancel30/70 pass。
- **恢复**：同 leader ID 进程重启 kill→首个 done ≈229ms（同 ID 立即重取 lease，epoch+1，对账 0 差异）；新 leader ID 接管（`cloud-engine-rto`）等待旧 lease TTL：kill `10:06:20.169Z` → lease acquired `10:06:30.1819Z` → 首个 done/first trade `10:06:30.1946Z`（**≈10.03s**，pending 669；2,293 submit / 1,102 trades；对账 0 差异）；跨节点 / DB 故障 RTO 留 S4。
- **30 分钟长稳（human c25，1800s）**：89,741 请求（submit 64,582 / cancel 7,242 / read 17,917）、errors 0、业务拒绝 6,937（主为 409 撤单竞态）、submit p99 8.51ms、engine p99 102.66ms、cancel p99 96.31ms、settle p95 100.38ms / p99 105.95ms、31,445 trades 全部 settled；对账 0 差异；逐分钟请求平稳；host CPU max 43%、PG 容器 CPU avg 26.1% / max 197.4%、可用内存 ≥13.16GB、DB 12→477.4MB、WAL 469.8→1,090.5MB、deadlocks 0。
- **口径**：本结果仅单机 8C16G 独立运行场景 1；S3c 混合负载（现有 RAG / 回测 / API）与 S3d 容量定档、SLO 修订、`ai_population_config` 推荐版本未完成；不写入最终 AI 默认数量，不将单机 / 本地结果写成多机 HA。

### 7.7 S3c 混合场景执行约定（v5.15）

- **环境**：同 §7.6 同一台 8C16G 云机与 PostgreSQL 18.6 容器（全部 PG 参数不变）；**同 PG 实例、分库**：现有应用库 `quantsage` 与每档市场基准库 `qs_market_bench_*` 同实例（共享 PG 进程 / WAL / 缓冲池 / CPU；不把每档基准写入 app 库；报告写「同 PG 实例 + 分库」，不写成同库共享 `public.users` 鉴权）；无 DB HA。现有 QuantSage 应用代码快照 commit `1dc7bd1`、CPU-only 栈：Python API `uvicorn app.main:app --port 8000 --workers 1 --no-access-log`（单进程内含 task worker；`API_WORKERS=1`；`STRATEGY_ISOLATION=require`（云机装 bubblewrap）；LLM / 小石 / Langfuse / ETL / 行情刷新 / 数据体检 / 记忆结算关闭）；RAG 服务 `.venv/bin/python -m app.rag.service` 只绑 `127.0.0.1:8200`（`RAG_EMBED_DEVICE=cpu`、`RAG_RERANK_DEVICE=cpu`、`RAG_RERANK_MAX_LENGTH=256`、`RAG_PRELOAD=true`、`RAG_EMBED_INFLIGHT=4`、`RAG_RERANK_INFLIGHT=1`、交互队列默认）；Qdrant v1.19.1 容器（`cpus=2.0`、`mem_limit=2.5g`）恢复本地全量 `cn_events_v1` 快照（369,253 点 / 738,506 向量；全量语料非子集）；`data/events` + `data/bars` + `_meta` 全量本地复制；Redis 沿用 bench 容器（未参与市场热路径；`CACHE_ENABLED=false`）；**前端不启动**；云机 `.env` 随机生成（0600，不入库、不回显）；模型 BGE-M3 / bge-reranker-v2-m3 与本地同 revision（`5617a9f6…` / `953dc6f6…`，hf-mirror 下载，记录 sha256）。服务拆分场景 3 按 D4 不开展，报告写「未开展」。
- **固定背景负载**（S3c 起始标定一次，所有档位沿用，报告记录实际配置 / 版本 / 夹具）：
  1. **RAG interactive rerank c1 持续**：`POST /v1/rerank`，`request_class=interactive`，query 固定 + 50 篇真实事件摘要（从 `data/events` 确定性选 1 个事件日 50 条，记录日期 / 字符 min-median-max），1 并发闭环无 think。
  2. **RAG interactive embed c1 持续**：`POST /v1/embed`，`request_class=interactive`，每次 `texts` 1 条（10 条固定查询词轮转），1 并发闭环无 think。
  3. **回测任务队列在飞 ≤1 持续**：注册 / 登录基准用户（凭据存私有 seed 文件 0600，不回显），循环 `POST /api/v1/backtest`（内置 `ma_cross`、`000001`、`2024-01-01..2024-12-31`、`pit_mode=pit`、带 `Idempotency-Key`）→ 轮询 `GET /api/v1/tasks/{id}` 至 `done/failed/cancelled` → 下一单；记录 submit / queue / run 延迟与成功率；遇 429 按 `Retry-After` 退避并记 `rate_limited` 单列（不计错误），应用默认 `RATE_LIMIT_TASK_SUBMIT=20 次/60s` 限流如实记录。
  4. **Python API 读 20 VU 持续**：20 闭环并发轮换 `GET /api/v1/market/000001/bars?start=2024-01-01&end=2024-12-31`、`GET /api/v1/events?symbol=000001`、`GET /health`，`think_ms=100`；记录各路径 p50/p95/p99 与错误率。
  - 预热：RAG 模型预加载并各打 1 次暖机请求（背景脚本写 ready 文件、暖机结果单列不计入分位）；背景脚本先启动就绪再开市场负载，同窗口运行；编排器在市场排空对账后以 SIGTERM 优雅停止背景并落盘。
  - **背景单独基线**：市场负载关闭、仅固定背景 5 分钟，记录各请求延迟 / 成功率 / CPU / 内存 / PG / Qdrant 资源占用。
- **混合矩阵**：`rate-ladder` r360（`0.6 × C_order(600)` 安全档）/ r600（S3b `C_order` 通过档）/ r800（S3b 首个违反档），其中 r360 增补同配置独立对照，r600/r800 独立对照引 S3b formal；`human` c25 / c50；`ai-synthetic` cancel30；`e2e-ai` ai100 / ai200 / ai400 / ai800 @ tick 1Hz symbols 10 + ai100 @ symbols 30；`soak` human25-ai0-30m（背景同步 30 分钟）；`background-only` 5 分钟。每档 fresh 市场库 + 全量对账；输出 `summary.json/md`（沿用 S3b）、`background.json`（背景请求延迟 / 成功率 / 速率 / 夹具与版本元数据）、`mixed-monitor.csv`（1s 宿主 / 角色 / PG / API / RAG / Qdrant 资源采样）与 `meta.json`。
- **SLO 与判据**：沿用 §7.3 与 S3b 生效阈值（submit p99 ≤200ms、engine p99 ≤500ms、cancel p99 ≤500ms、settle lag p95/p99 ≤2s/5s、WS fanout p99 ≤500ms、错误率 <0.1%、对账 0 差异）；同时报告相对独立场景的退化百分比（同档延迟 / 吞吐 / 资源）；人工阈值「关键 SLO 不违反 + 余量 ≥20%」。低档位违反如实记录，不调整背景负载凑通过；调优限 D5 边界（before/after + 回归证据）；架构级改动停下汇报。
- **工具与落码**：新增 `market/scripts/bench/cloud/background_load.py`、`mixed_monitor.py`；扩展 `run_matrix.py` 支持 mixed 场景（统一启停背景、落 `background.json` / `mixed-monitor.csv`）；仅基准脚本改动，无产品代码 / 依赖 / 缺省值改动。原始结果落私有 `docs/private/Pn-n/P6-Sm/baseline/s3c-env-<ts>/`；私有报告 `P6-S3c-混合场景.md`；S3c 完成后 SPEC 结果版本 v5.16；最终容量定档、SLO 修订与 `ai_population_config` 推荐留 S3d（用户确认）。

### 7.8 S3c 混合场景结果（v5.16）

- **环境与部署**：同一台阿里云 cn-shanghai `ecs.c9i.2xlarge`（Xeon 6982P-C 8 vCPU / 16 GiB / 80 GiB ESSD / Ubuntu 24.04.5 / kernel 6.8.0-151）；PG 18.6 同实例分库（app 库 `quantsage` + 每档 `qs_market_bench_*`；参数同 §7.6：`shared_buffers=4GB` / `max_connections=300` / `synchronous_commit=on` / `wal_compression=on` / `cpus=4.0` / `mem_limit=7g`）；Qdrant v1.19.1 容器（`cpus=2.0`、`mem_limit=2.5g`）恢复本地全量 `cn_events_v1` 快照（369,253 点 / 738,506 向量，sha256 `43a7265988eaaa537e60cfca9c817a9b7eba48685a4171f147652b6f6ff3fe7d`）；`data/events` 110 + `bars` 21 + `_meta` 9 共 140 文件 sha256 与本地逐一一致；模型 BGE-M3（rev `5617a9f6…`）与 bge-reranker-v2-m3（rev `953dc6f6…`）与本地同 revision（CPU-only，RAG RSS 4.03 GiB）；现有 QuantSage 代码快照 commit `1dc7bd1`、Python API 1 worker（8000）+ RAG 服务（8200）+ Qdrant + task worker；前端未启动；LLM / 小石 / Langfuse / ETL / 行情刷新 / 数据体检 / 记忆结算关闭；服务拆分场景 3 未开展。
- **背景单独基线（`background-only`，实测 300.4 s）**：宿主 CPU avg **97.2%** / max 99.1%（RAG 进程 CPU avg **689.2%**、API 52.5%）；可用内存 min 10.28 GiB；rerank 37 请求 p50 8,069.5 ms / p95 8,807.4 ms / errors 0；embed 1,284 请求 p50 225.4 ms / p95 355.4 ms / errors 0；回测 119 完成 / 0 errors / 98 次 `rate_limited`（≈23.8 tasks/min；submit p50 51.0 ms、queue p95 167.5 ms、run p95 271.6 ms、total p95 415.8 ms）；API 读 53,077 请求 p50 8.9 ms / p95 29.2 ms / p99 42.9 ms，errors 3（0.0057%，均为 bars 客户端传输错误计数，应用日志无 4xx/5xx 读响应）。**CPU-only RAG 连续 c1 本身已把 8 核宿主 CPU 打满；内存余量 ~10 GiB 不紧张；Qdrant CPU ~0%（背景直连 RAG 推理服务，不查询事件索引）**。
- **混合快速矩阵（全档 `error_rate=0` / `reconcile passed / 0 breaks` / `background_exists=true` / `background_stop_rc=0`）**：
  - 速率阶梯：r360 独立 pass → 混合 **fail**（intake p99 21.6→112.2 ms pass；engine p99 90.3→**572.6 ms** fail；cancel p99 88.5→**546.4 ms** fail）；r600 pass → **fail**（engine 243.2→**8,316.2 ms** / cancel 192.5→**8,282.9 ms**）；r800 fail → fail（engine 581.5→**12,654.9 ms** / cancel 566.7→**12,628.5 ms**）。**混合下 r360 已是首个测试档且 fail → 混合 C_order < 360 命令/s；S3b 独立 C_order ≈600 命令/s 在混合下不适用**。
  - 真人闭环：c25 独立 pass → 混合严格 pass 但无 20% 余量（intake 85.3→**194.9 ms**、engine 373.8→**478.2 ms**、cancel 359.0→**460.5 ms**、settle p95 105.1→180.4 ms；trades/s 15.52→15.31，-1.4%）；c50 fail → fail（intake 219.2→**330.6 ms** / engine 360.8→**829.9 ms** / cancel 259.1→**633.9 ms**；trades/s 31.78→29.96，-5.7%）。
  - 结算压力：cancel30 独立 pass → 混合 **fail**（settle p95 161.1→**4,878.8 ms**、p99 242.3→**5,144.9 ms**；trades/s 151.78→**74.89**，**-50.7%**；intake 16.3→66.2 / engine 100.0→277.5 / cancel 94.9→266.2 ms 均 pass）。**混合 C_settle 首个测试档 cancel30 即 fail；S3b ≈152 trades/s 不适用**。
  - E2E AI：ai100/200/400/800 @ tick 1Hz / symbols 10 与 ai100 @ symbols 30 共 5 档**全部 pass**（intake p99 10–13→37–46 ms；engine p99 98–109→109–114 ms；settle p95 100–101→107–112 ms；trades/s 37.6→33.9–35.4，约 -6%～-10%）；但 **Runner 有效循环次数下降**：ai100 17→12、ai200 12→9、ai400 9→6、ai800 3→1、ai100-s30 10→10。
  - 30 分钟混合长稳（human25-ai0-30m，背景实际 1,810.8 s）：**全 SLO pass**——intake p99 8.51→26.07 ms、engine 102.66→108.75 ms（+5.9%）、cancel 96.31→101.42 ms（+5.3%）、settle p95/p99 100.38/105.95→105.66/114.73 ms（+5.3%/+8.3%）、error_rate 0；HTTP 请求 89,741→88,551，errors 0，业务拒绝 6,937→6,907；成交 31,445→31,128 全部 settled，trades/s 17.47→17.29（-1.0%）；逐分钟 2,942–3,087 动作稳定；对账 passed / 0 breaks。资源：host CPU avg 6.2→**98.2%** / max 43.0→**99.6%**；可用内存 min 12.26→9.67 GiB；PG CPU avg 26.1→40.2% / max 197.4→136.3%；RAG CPU avg 619.4%、API 51.2%；DB 12.0→469.6 MB（S3b 477.4 MB）；WAL 目录 1,073.7→1,090.5 MB（处于 `min_wal_size=1GB` 稳态 ~1 GiB；S3b 独立长稳结束同为 1,090.5 MB）；deadlocks 0；连接 max 34；背景 rerank 174 请求 p50 10,375.8 ms / p95 11,164.5 ms、embed 5,833 请求 p50 298.5 ms / p95 455.7 ms、回测 610 完成 / 0 errors / 603 rate_limited（total p95 441.5 ms）、API 读 315,528 请求 p99 51.6 ms / errors 4（0.0013%）。
- **结论与边界**：CPU-only RAG 固定背景占满 8 核 CPU，混合下 S3b 独立容量读数全部不可外推（C_order <360 命令/s；cancel30 结算 74.9 trades/s 且 settle p95 4.88 s fail；真人 c25 仅严格 pass 无 20% 余量、c50 fail；E2E AI 5 档 pass 但 Runner 周期降 25–67%；30 分钟 human c25 长稳全 pass 但 CPU 无余量）。本结果仅单机 8C16G + 固定轻背景 + 同 PG 实例分库 + 不启动前端 + 未做服务拆分，非多机 HA / 非全量 RAG；**最终容量定档、SLO 修订与 `ai_population_config` 推荐版本见 §7.3 v5.17 与 §7.4 v5.17（用户 2026-12-26 确认）**。

---

## 8. 技术选型与迁移

| 层 | 选择 | 备选 | 理由 / 代价 |
|---|---|---|---|
| 市场核心 | **Go 1.25+**（单二进制多子命令 `api` / `engine` / `settler` / `ai` / `controller` / `reconciler` / `surveillance`） | Python / Rust / Java | 单写者 goroutine 低延迟、低内存、与 P5 Go / NATS 同栈；代价是账本 / 迁移 / 确定性序列化需自写与遵守 |
| 数据库 | **PostgreSQL 18**，独立 schema `market`，版本化迁移 | 独立 PG / MySQL / NewSQL | 复用现有库运维、事务 / 行锁 / `SKIP LOCKED` / 唯一约束 / JSONB / 分区；双机单主不宣称完整 DB HA |
| 消息 | **NATS JetStream**（P5 必要基础能力；单节点起步） | Kafka / RabbitMQ / Redis Streams | 低内存、Go 原生、持久化 / 去重 / 重放；不作订单 / 账本真源 |
| 缓存 / 限流 | **Redis**（现有 cache + coord） | — | 限流 Lua、行情快照、会话缓存；不做资金锁；故障降级 |
| 进程间 | **PG 命令 / 任务表 + outbox**；NATS 唤醒 / 扇出 | 直接 RPC 下单 | PG 权威顺序 / 幂等 / 恢复；多一跳轮询延迟用通知优化；S3 证明不足再评估分离日志 |
| 金额 | **整数分 / 股 + BIGINT** | `NUMERIC(18,4)` / decimal | 无浮点误差、跨语言对拍简单；展示层格式化；费用口径经金向量的 Python 参考对齐 |
| 引擎日志 | PG `engine_journal` + 定期 `BYTEA` 快照（确定性序列化 + schema version） | 本地 WAL / Kafka log | 与订单 / 成交 / 清算任务同事务、可审计；同步提交持久；吞吐不足 S3 再评估 |
| 前端 | **Next.js 15 + TS + Tailwind + shadcn/ui**；K 线 Lightweight Charts、其他 ECharts | 新框架 | 复用设计系统；新增交易终端 / 排行 / 历史赛季；图表遵守 dataviz；动手前 design brief |
| 测试 | Go `testing` + 属性测试 + testcontainers / compose（PG / NATS）+ Python 金向量 + 负载生成器 + 故障脚本 | 只做单测 | 随机并发 + 不变量；报告可复现 |
| 可观测 | Prometheus + Grafana + 告警（复用 S8 体系）、JSON 日志；OTel 按需 | 新 APM | 先加业务指标，避免重观测 |
| 部署 / HA | 本地开发 + 单机故障恢复 / 多进程；**2 台 8C16G 云服务器**双机 + 故障演练；完整 DB HA 可选第三节点 / 托管 PG；NATS 单节点起步 / 完整 HA 3 节点；**不用 K8s** | K8s / 云托管全套 | 按预算分级，报告写清机器数量 / 角色 / 网络 / DB 部署 / 故障场景；双机应用部署 ≠ 完整 HA |
| 迁移 | `goose` / `golang-migrate` 版本化 SQL；与 Python `SCHEMA` 分开 | 复用 `init_schema` | 新 schema 有 CHECK / 分区 / 外键 / 多服务迁移；版本化可审查 |
| AI 运行时 | **Go 规则引擎**（模板 + 指标 + 种子随机 + 做市） | Python / LLM | 零 LLM 成本、确定性、可重放；规则用 Go 写并可单测 |
| 策略接入 | 复用 Python 策略沙箱 + 日线 PIT；仅允许已回测验证版本；按交易日历约定时点生成信号走统一订单流程 | 重写策略平台 / 市场进程执行用户代码 | 复用资产与安全边界；首版日频不是缺陷；不做盘中实时 SDK / 任意代码 |

**P5 前置与复用**：S0 可与 P5 剩余项并行，但启动前具备 Go 基础服务、鉴权、迁移、基础可观测性、可靠事件处理；S1 可先用 PG 命令表 + 本地单机 Go 服务 + NATS 单节点跑通；不重复造两套网关 / 总线。P6 不修改既有 API 语义与配额；`public` 表除只读引用外不迁移。

---

## 9. 实施计划与验收（S0–S5）

### 9.1 阶段与 DoD

| 阶段 | 目标 / 交付 | 退出（DoD） |
|---|---|---|
| **S0 契约与金向量（已完成，2026-12-24）** | 本 SPEC v5.1；金向量 73 条；测试 seam / I1–I14 映射；`market/` Go / 迁移 / compose / CI / 报告模板骨架；S0 冻结项确认 | SPEC 用户确认；金向量 Python 参考断言 + Go 读取测试通过并 schema 冻结；I1–I14 均有测试映射；S0 冻结项写入 SPEC / `frozen_rules`；无现有业务行为变更 |
| **S1 单市场正确性闭环（已完成，2026-12-24）** | Go market-core（账户 / 账本 / 预留 / 订单 / 订单簿 / 集合竞价 / 连续撮合 / 清算 / Controller / 基础 Reconciler / Surveillance）；`market` schema 与迁移；REST + WS 基础（全部登录）；赛季骨架；调整请求 + 投影重建 + 审计；最小前端交易终端；**本地单机故障恢复 + 多进程测试** | F1 骨架 / F2–F8 / F12 基础 / F15 最小可用；随机并发 + 1 万+ 订单 / 撤单后对账 0 差异；幂等 / 竞态 / 调整 / 投影重建 / 引擎恢复测试通过；本地进程级故障恢复与多进程记录齐全；无 LLM；lint / 单测 / 集成绿；输出 S1 验收记录 |
| **S2 AI + 策略 + 赛季结算 + 监控（10–14 天；已完成：S2a / S2b / S2c / S2d / S2e）** | Go AI Runner（六风格 × 五身份、做市、标签、动态配置、资金 / 参与率校准 S2）；Surveillance 超限告警 / 暂停；已回测日线策略绑定 + 交易日历决策；日权益 / 绝对与归一化收益 / 榜单 / 赛季冻结 / 报告 / 排行榜 / 归档 / 新赛季 / 跨赛季分析；前端完善 | 小规模可调 AI 下多个模拟交易日 + 完整赛季快进；真人 + 策略 + AI 同场；AI 信息隔离 / 同路径风控 / 自成交 / 参与率 / 持仓 / 撤单监控测试通过；策略绑定回测校验 / 版本隔离；赛季归档 / 新赛季隔离 / 收益公式 / 样本不足标记；对账 0 差异；AI 成本 0；输出 S2 验收记录（不声称容量定档） |
| **S3 单机 8C16G 基准与容量定档（5–8 天；✅ 已完成：S3a / S3b / S3c / S3d）** | 一台 8C16G Linux 云主机：微基准 / 准入 / 清算 / 端到端 / WS / 恢复；**独立运行 + 与现有 QuantSage 混合负载**两组；条件允许服务拆分；容量报告；AI 默认数量 / 参与人数推荐；按实测调优 | 一键脚本 + 原始结果 + 报告（环境口径、饱和点、首个违反 SLO 档位、两组对照、资源曲线、WAL / 恢复、`C_*` / `p_*`）；满负载 / 过载后对账 0 差异；用户确认容量配置与 `ai_population_config` 推荐版本 |
| **S4 双机部署与故障演练（12–18 天；✅ 已完成：S4a–S4e）** | 两台 8C16G 云服务器：LB / VIP、API / WS 双实例、Engine leader / standby + lease / epoch、Controller 选主、PG 连接重试、outbox / 清算多实例租约、客户端重连；可选级别 C（第三节点 / 托管 PG HA、NATS 3 节点）；演练附录 B；runbook | 级别 B 矩阵通过（应用层已确认写入在 PG 正常提交下不丢不重；leader 切换 RTO 实测；对账 0 差异）；报告逐项记录机器数量 / 角色 / 网络 / DB 部署 / 故障场景 / RPO / RTO / 降级容量；级别 C 单列；**不将双机应用部署写成完整 HA** |
| **S5 压力长稳、可观测与收口（7–10 天）** | 1h soak；8 周赛季快进；过载 / 降级 / 恢复演练（备份恢复 + 日志重建 + 投影重建）；混合负载复验；Grafana / 告警 / SLO 看板；安全 / 鉴权 / 调整审计测试；依赖扫描；文档 / 演示 / 面试材料 | NFR 指标有证据；全赛季 / 跨赛季对账 0 差异；安全测试通过；S0–S5 产物归档；用户验收并决定 tag / release |

#### 9.1.1 S1 切片进展（2026-12-24）

| 切片 | 内容 | 状态 | 证据 |
|---|---|---|---|
| S1a | 领域内核与金向量对拍：`market/internal/domain`（费用 / 涨跌停 / 整手 / T+1 / 状态机 / 收益 / AI 标签 / 复式账本 / 预留 / 批次 / FIFO 结算 / T+1 解锁 / 追加调整） | ✅ 完成 | 73 条 S0 金向量 Go 对拍通过（S1b 扩展至 77 条）；账本 / 幂等 / T+1 / FIFO / 调整回滚 / 1000 步随机操作不变量测试通过；`gofmt` / `go vet` / `go test` / `go build` 绿 |
| S1b | 撮合内核与确定性引擎（连续订单簿 / 集合竞价 / `cancel_passive` / 市价 IOC / 日志快照 / 1 万+ 随机不变量） | ✅ 完成 | `market/internal/engine`（价格时间优先订单簿 / 集合竞价 / `cancel_passive` / 市价 IOC / 停牌恢复 / 日志快照 state_hash / 重放 / 同进程账本预留清算集成）；状态机金向量 77 条对齐；订单级累计费用与卖单费用兜底；12,000+ 随机命令 I1–I14 检查与最终对账 0 差异；快照 + 日志重放一致；`gofmt` / `go vet` / `go test ./...` / `go build` 绿 |
| S1c | PG `market` schema 完整迁移 / 准入事务 / 引擎命令队列 journal lease / 清算 worker / Reconciler I1–I14 / 调整请求 / 投影重建 / 审计 | ✅ 完成 | `market/migrations/00002_market_core.sql` 全表 + 内嵌迁移执行器；`market/internal/marketpg`（`Service` 准入 / 撤单 / 阶段 / 停牌、`EngineHost` 命令队列 / journal / 快照 / lease fence / 恢复、`Settler` 幂等清算、`Reconciler` I1–I14、调整请求 / 投影重建 / 审计、基础 Surveillance）；真 PG 集成测试：同 `client_order_id` 并发、撤单成交竞态、重复清算、lease fencing、快照篡改检测、子进程 SIGKILL 后从快照 + 日志尾恢复、调整幂等 / 审计 / 越界回滚、破坏投影后重建恢复、320 并发随机订单流水线全量对账 0 差异；`gofmt` / `go vet` / `go test ./...` / `go build` 绿（无 `MARKET_TEST_DATABASE_URL` 时集成测试跳过） |
| S1d | REST + 登录鉴权 + WS 基础 + 赛季骨架 + 管理端点 | ✅ 完成 | `market/internal/httpapi`（JWT/cookie 鉴权复用 `public.users` / `token_version` / `role`、§6.2 登录用户端点、§6.4 S1d 管理端点、request_id / JSON 日志 / `/healthz` `/readyz` `/metrics` / CORS）；`market/internal/marketpg`（赛季创建 / 开盘 / 阶段 / 暂停恢复 / 日终收盘与 `account_equity_daily` / 自由审计、读模型、`LocalWorker` 本地引擎 + 清算驱动）；WS Hub（`/api/v1/market/ws`，登录后升级，`book/trades/bars.1m/market.status/private.orders/private.account`，快照 + `seq` + 增量 + `last_seq` / `resync_required` / 慢消费者 desync）；HTTP seam 真 PG 测试：未登录 401 / 越权 404 / 同键同体 200 与异体 409 / 调整审计 / 投影重建 / 下单费用示例 15,003,750 分 / 日终收盘与对账 / WS 快照与增量 / 策略绑定校验 |
| S1e | 最小前端交易终端 + 本地单机故障恢复 + 多进程测试 + S1 验收 | ✅ 完成 | `market/internal/roleproc`（`api` / `engine` / `settler` / `controller` / `reconciler` 独立进程；API 远程收盘等待 controller、controller 幂等定稿与崩溃恢复、engine lease 轮询与快照恢复、settler 清理、reconciler 周期对账；`Migrate` advisory lock 并发启动修复）；`market/internal/marketpg` 日终拆分（`RequestCloseDay` / `FinalizeCloseDayIfReady` / `MarketsAwaitingFinalize` / `WaitForDayClose`）；前端 `/market` 交易终端（`lib/market.ts` + `lib/market-api.ts` + `components/market/*` + 导航 / CSP 8090 放行；订单簿 / 成交 / 委托 / 撤单 / 持仓 / 订单 / 成交明细 / 流水 / WS + 轮询兜底）；真 PG 多进程故障演练（5 进程、SIGKILL engine/settler/API 恢复、远程收盘对账 0 差异与 `-race` 通过）；Playwright 真实浏览器核验（加入 / 买入 / 撤单 / 卖出 / 费用 / 持仓 / 流水 / 账户与后端一致，0 console error）；S1 验收记录在私有 `P6-S1-验收.md` |

详见私有执行计划 `docs/private/Pn-n/P6-Sm/P6-S1.md`。

#### 9.1.2 S2 切片进展（2026-12-24）

| 切片 | 内容 | 状态 | 证据 |
|---|---|---|---|
| S2a | 多交易日推进 + 赛季结算 + 绩效指标 + 多赛季隔离：迁移 `00003_market_s2a.sql`（复合键 / `phase_started_at` / `unlocked_qty` / `trades.sell_realized_pnl` / `NEW_DAY`）；引擎 `NEW_DAY` 跨日命令；`AdvanceTradingDay` + T+1 解锁 + `next-day`；日终 turnover / win_rate / sharpe；`settle` 报告 + 排行榜快照 + hash + 赛季专项对账；`archive`；榜单 / 跨赛季读模型；Controller 可选压缩时钟 | ✅ 完成 | 见私有 `docs/private/Pn-n/P6-Sm/P6-S2.md`（S2a 交付记录）与测试结果 |
| S2b | AI Runner（六风格 × 五身份 / 做市 / 种子随机 / 公开数据隔离）+ 动态人群配置：迁移 `00004_market_s2b.sql`；`internal/ai` 纯规则包（配置 / 指标 / 六风格 / 五身份 / 做市 / 确定性种子）；`ai_population_config`（乐观锁）+ 边界生效（注资 / 初始库存 / 退休 / 审计）；`ai-participants` / `ai-population` API；`AIPublicView` 信息隔离；`AIRunner` + `market-core ai` 角色 | ✅ 完成 | 见私有 `docs/private/Pn-n/P6-Sm/P6-S2.md`（S2b 交付记录）与测试结果 |
| S2c | 准入前约束 + Surveillance 扩展 + 暂停恢复：迁移 `00005_market_s2c.sql`（`surveillance_daily.max_symbol_position_ratio`）；`RiskLimits`（`rules.risk_limits` default / by_risk_tier + AI config 取更严格值）与 `REJECT_RISK_LIMIT` / `RISK_REJECT` detail / `RISK_LIMIT_REJECT` 告警；`Surveillance` 新告警类型（`POSITION_LIMIT` / `PARTICIPATION_LIMIT` / `ORDER_RATE`）+ `rules.surveillance` 阈值 + `pause_on_breach` 自动暂停；`PauseAccount` / `ResumeAccount` + HTTP `surveillance/{account_id}/pause|resume`（冻结 / AI paused、撤未成交、保留持仓资金、审计）；`market-core surveillance` 角色 | ✅ 完成 | 见私有 `docs/private/Pn-n/P6-Sm/P6-S2.md`（S2c 交付记录）与测试结果 |
| S2d | 已回测日线策略 `pre_open` 决策运行器：迁移 `00006_market_s2d.sql`（`strategy_runs` 每日一次幂等 / 信号映射结果 / 失败记录）；Python `POST /internal/market/strategy-decision`（内部 token；PIT 历史日线 `< anchor_date` + qfq 前收缩放 + 市场模拟日线 `< decision_date` + 合并 / lookback；沙箱 `kind="signals"` 状态化回放仅取最后一根信号）；Go `StrategyRunner` + `market-core strategy` 角色（`opening_auction` / `continuous` 触发、BUY 配额整手限价 IOC 涨停价、SELL 只卖可卖批次限价 IOC 跌停价、`origin=strategy` + `strategy_id` / `strategy_version` / `backtest_run_id` 落库、业务拒绝记录、失败隔离、`running` 陈旧 claim 重 claim） | ✅ 完成 | 见私有 `docs/private/Pn-n/P6-Sm/P6-S2.md`（S2d 交付记录）与测试结果 |
| S2e | AI 校准 + 前端完善 + S2 验收：`internal/ai` 冻结 `ai_constraints_v1`（`market/scripts/calibrate_ai.sh` 4 场景确定性矩阵 + `testdata/ai_constraints_v1.json`）；`GET me/strategy-bindings`、榜单 `owner_type` 过滤、归档报告读取修复、回测摘要 / 详情 `strategy_id`/`strategy_version`；前端 `/market` 工作台（交易终端 + 日 K 线 / 净值曲线 + 表格孪生、排行榜、赛季报告、历史赛季、策略绑定、参与者）；Playwright 生产构建 25/25 断言 + 0 console/page error | ✅ 完成 | 校准报告 `P6-S2-AI校准.md`；验收记录 `P6-S2-验收.md`；截图 `logs/p6-s2e-*.png` |

#### 9.1.3 S3 切片进展（2026-12-26）

| 切片 | 内容 | 状态 | 证据 |
|---|---|---|---|
| S3a | 基准工具与测量契约：`market/cmd/market-bench`（`seed` / `load http` / `load ws` / `micro` / `replay` / `monitor` / `summarize` / `cleanup`）、`market/internal/bench` 单元 + 真 PG 测试、`MARKET_DB_MAX_CONNS` / `MARKET_DB_MIN_CONNS`、`market/scripts/bench/run_smoke.sh` + README | ✅ 完成 | 本地冒烟 `docs/private/Pn-n/P6-Sm/baseline/s3-smoke-20261226-072442/summary.md`（标注 local smoke / not capacity；对账 passed / 0 breaks）；`gofmt` / `vet` / `build`（含 `GOOS=linux GOARCH=amd64` 交叉编译）/ 真 PG `go test ./...` / `-race ./internal/bench ./internal/roleproc` 通过；详见私有 `P6-S3.md` |
| S3b | 单机 8C16G 场景 1 独立基准：云环境 + 微基准 / 恢复矩阵 / 准入 / 清算 / E2E AI / 真人闭环 / WS / kill-leader（同 leader 重启 + 新 leader 接管）/ 30 分钟长稳 / 过载对账；v5.13 工具增补（`engine` 续租修复、`seed --seed-shares`、`load http --buy-ratio`、`MARKET_ENGINE_SHARDS` / `MARKET_SETTLER_SHARDS`） | ✅ 完成 | 私有 `P6-S3b-场景1.md`；原始结果 `baseline/s3b-formal-20261226-084300/`（全部档位对账 passed / 0 breaks；30 分钟长稳 errors 0）；`market/scripts/bench/cloud/`；`gofmt` / `vet` / `build`（含 linux amd64）/ 真 PG `go test ./...` / `-race ./internal/bench ./internal/roleproc` 通过；本地 smoke 复跑通过；见私有 `P6-S3.md` |
| S3c | 混合场景 2：同机现有 QuantSage CPU-only RAG / Qdrant / 回测任务 / API + 固定背景负载（同 PG 实例分库、不启动前端、基准脚本 `background_load.py` / `mixed_monitor.py` / `run_matrix.py` 扩展）；背景基线 + 快速矩阵 + 30 分钟混合长稳 | ✅ 完成 | 私有 `P6-S3c-混合场景.md`；原始结果 `baseline/s3c-env-20261226-1130/s3c-formal-20261226-1130/`（全部档位对账 passed / 0 breaks；30 分钟长稳 errors 0 / 31,128 trades 全 settled）；SPEC v5.16（§7.8）；`background_load.py` / `mixed_monitor.py` / `run_matrix.py` 扩展；无产品代码 / 缺省值改动 |
| S3d | 容量报告与定档：SLO 修订、`N_ai_max` / AI 推荐人数与 `ai_population_config` 推荐版本（用户确认） | ✅ 完成 | 私有 `P6-S3-容量报告.md`、`P6-S3-验收.md`、`P6-S3-ai-population-recommendations.json`；S3d 补充诊断 `baseline/s3d-supplemental-20261226-1220/`（mixed-rate-lower r100–r300、mixed-settlement-ladder rate100–250、mixed-human c10）与 `baseline/s3d-ai-fill-20261226-1225/`；用户 2026-12-26 确认容量配置 / `s3-same-host-v1`（55 AI 默认推荐）/ `s3-standalone-v1`（110 AI）/ SLO 修订；SPEC v5.17（§7.3 / §7.4 / §13） |

#### 9.1.4 S4 切片进展（已完成，2026-12-27）

| 切片 | 内容 | 状态 | 证据 |
|---|---|---|---|
| S4a | 多实例控制面与角色租约：迁移 `00007_market_s4_roles.sql`（`role_leases`）；Controller / AI / Surveillance / Strategy / Reconciler 选主；Settler 分 shard 租约 + 事务内 fencing；`openPool` 启动重试与 DB 不可用 503；对账 break 自动暂停 + 审计 + 在途清算不误报；管理员只读 `role-leases` 端点；真 PG 多进程 / 接管 / SIGSTOP fencing 测试 | ✅ 完成（v5.18，2026-12-26） | 私有 `P6-S4-SPEC增量-S4a.md`、`P6-S4.md` §S4a 交付记录、`baseline/s4a-local-20261226/`；`gofmt` / `vet` / `build` / 真 PG 全量 / `-race ./internal/roleproc ./internal/marketpg ./internal/httpapi` 通过；双 controller / 双 reconciler 进程选主接管、settler 分 shard 租约接管 + fencing、D9 自动暂停 + 重建恢复 + 在途不误报、API 503 + metrics、role-leases 端点测试通过 |
| S4b | outbox + NATS 扇出 + WS 多实例：迁移 `00008_market_s4_outbox.sql`（`outbox_events` / `ws_channel_state` / `ws_messages` / `ws_channel_interests`）；业务事务写 outbox（引擎 / 准入 / 撤单 / 清算 / 生命周期 / 账户 / 调整 / 重建）；共享 `wsstate`；`market-core relay` 选主消费 / per-channel seq / `ws_messages` / NATS JetStream 发布 / 控制请求快照重放 / 换主 `resync_all`；API NATS 模式（本地模式保留；durable consumer、interest 心跳、initializing 缓冲 / seq 去重、`PUSH_UNAVAILABLE`）；`market-bench load ws` 重连 / 跨实例参数与 `reconnect` 统计；NATS 镜像 digest 钉住 | ✅ 完成（v5.19，2026-12-26） | 私有 `P6-S4b-design-brief.md`、`P6-S4-SPEC增量-S4b.md`、`P6-S4.md` §S4b 交付记录、`baseline/s4b-local-20261226/`；真 PG 全量 + 真 NATS 集成（双 API 跨实例 replay / resync / 私有隔离、NATS 停启期间交易清算对账继续 + outbox 补发、双 relay 换主 `resync_all` + `history_unavailable`、`history_expired`、`market-bench load ws --reconnect-every --resume-last-seq --reconnect-base-url`）与 `-race` 通过 |
| S4c | 双机部署 + LB / VIP + 入口：Node A PG 单主 / NATS / Redis 私网 + 两节点角色（API·WS NATS 模式、Engine 每节点 2 候选、动态 shard 租约 Settler、控制面 / Relay 候选）；阿里云 CLB HTTP 80 → 双后端私网 8090、健康检查 `HEAD /readyz`、WebSocket；`market/scripts/drill/s4/` 部署 / 启停 / 冒烟 / 备份 / 环境采集脚本；冒烟：两节点经 LB HTTP / WS 均服务、leader 核对、close / settle 幂等、对账 0 差异、备份校验、环境基线；修复 CLB HEAD 健康检查兼容与 reconciler 长间隔租约心跳；`bootstrap` 原子替换二进制 | ✅ 完成（v5.20，2026-12-26） | 私有 `P6-S4-SPEC增量-S4c.md`、`P6-S4.md` §13、`baseline/s4c-local-20261226/`、`baseline/s4c-smoke-20261226T151727Z/`（`smoke-summary.json` 全部 PASS：http 3,625/0 error、ws delta 2,117/0 resync、LB 两节点增量 1,817/1,814、close/settle 幂等、reconcile run `da17bd83…` 0 breaks、backup 5,197,131B）、`baseline/s4c-env-20261226T152215Z/`；Go 闸门 `gofmt` / `vet` / `build` / 离线全量 / 真 PG+真 NATS 全量 / `-race` 通过；`check_docs.py` 0 问题 |
| S4d | 级别 B 故障演练 D1–D4 / D5a / D6–D11 / D13 / D14 + 降级容量短矩阵：`drill.py` / `node/ops.sh` / `s4ctl.sh reseed`；每项 fresh seed 库、注入 / 恢复时间线、RTO / RPO、对账 0 breaks；D6 修复 relay publish 2s 超时；私有 `baseline/s4d-20261226T163647Z/` 证据 + `matrix.json/md` | ✅ 完成（v5.21，2026-12-27） | SPEC §5.16；私有 `P6-S4-SPEC增量-S4d.md`；`baseline/s4d-20261226T163647Z/`（13/13 D 项 PASS 0 breaks；D1 RTO 12,456 ms、D3 10,763 ms、D4 10,946 ms、D5a 13,140 ms + restore 455 ms、D6 重跑 13,031 ms、D8 10,903 ms；D9/D10/D11/D13/D14 见 §5.16；降级容量 rate-100/200/300 + ws-500x5 + settle-cancel30 SLO pass，human-c10/c25 SLO fail 如实记录）；Go 真 PG+NATS 全量 / `-race` 通过 |
| S4e | 最终报告 + 文档收口 + 验收 + 临时库 / 角色 / 容器清理 | ✅ 完成（v5.22，2026-12-27） | 私有 `P6-S4-故障演练报告.md`（按模板：环境 / 场景 / SLO / 故障矩阵 / 级别 C 单列未开展 / 结论遗留 / 证据索引）、`P6-S4-验收.md`、`P6-S4.md` §15、`baseline/s4e-cleanup-20261226T171216Z/`（50 临时库 47 bench + 3 restore 已删，保留 `quantsage` / `quantsage_market`；两节点 20 角色停止；Node A 3 compose 容器停止 Exited 0；本地 tmp 清理）；SPEC v5.22 / PRD v0.43 / ROADMAP / CLAUDE.md / README 同步；`check_docs.py` 0 问题 |

### 9.2 S0 执行清单（已完成）

- [x] 契约冻结与冻结项确认：本 SPEC v5.1（十项拍板 + §12.3 S0 冻结项；用户 2026-12-24 确认）。
- [x] 金向量生成：`backend/scripts/gen_market_golden_vectors.py` → `backend/tests/fixtures/p6_market_golden.json`（S0 基线 73 条，确定性 JSON；S1b 状态机新增 4 条合法转移后共 77 条；`--check` 可校验）；`backend/tests/test_p6_market_golden_vectors.py` 10 项通过；`market/internal/golden` Go 读取 / schema 测试通过。覆盖：
  - 费用（7 条）：最低佣金、比例佣金边界（成交额 2,002,000 分 → 501 分）、印花税舍入、大额卖出、150000 分示例冻结；
  - 涨跌停（8 条）：主板 10% / 创业板与科创板 20% / 北交所 30% / 主板 ST 10%（沿用现有实现）、四舍五入、极低价、未知板别不可上市；
  - 订单守卫（6 条）：整手、T+1、市价按涨停价冻结、未知板别 `REJECT_SYMBOL_DISABLED`；
  - 状态机（S0 31 条；S1b 补齐 `OPEN` / `PARTIALLY_FILLED` 的 `ACCEPT_IOC_CANCEL` 与 `SELF_TRADE_CANCEL` 后 35 条，总金向量 77 条）：全部合法转移 + 10 条代表性非法转移；
  - 收益（9 条）：绝对收益、归一化收益、`active_days` / 10% 比例边界、active=0；
  - 账本（5 条）：注资、买入冻结、部分成交 40 股 + 撤余（双边复式 / 费用 4200 分 / 余额守恒）、T+1 解锁、追加调整 +1000 分；
  - AI / 策略（7 条）：五种展示名（含编号）、统一约束、自成交 `cancel_passive`；
  - `frozen_rules`：归一化阈值、默认排行、策略验证、`pre_open`、8 周赛季、universe fail-closed、自成交策略。
- [x] 测试 seam 清单：HTTP 准入、引擎命令处理、账本清算、调整请求 / 投影重建、对账、WS 快照、赛季结算；**I1–I14 测试映射**见 §9.2.1。测试走公开行为 / 契约，不锁死私有实现。
- [x] 环境骨架：`market/` Go 模块（`cmd/market-core` 角色骨架 + `internal/golden`；本机 Go 1.27.4 下 `gofmt` / `go vet` / `go test` / `go build` 通过）；`market/migrations/00001_market_schema.sql`（goose 格式 baseline）；`market/docker-compose.s0.yml`（PG + Redis + NATS 单节点，`docker compose config` 通过）；`market/ci/go.yml`（CI 草案，未接入现有 workflow）；`market/docs/report-template.md` 与 `market/scripts/README.md`（S3 / S4 脚本与报告落点）。
- [x] S0 冻结项写入 SPEC（见 §2.3 / §3.3 / §3.7 / §12.3 / 金向量 `frozen_rules`）。
- [x] 退出：用户确认 SPEC；金向量 Python 参考测试通过且 JSON 入库；I1–I14 有测试映射；S0 清单完成；验收记录见 `docs/private/Pn-n/P6-Sm/P6-S0.md`（私有）。S0 未改任何现有业务行为。

#### 9.2.1 I1–I14 → 测试 seam 映射（S0）

| 不变量 | 测试 seam / 用例（S1 起落地） |
|---|---|
| I1 复式平衡 | `ledger` 金向量（注资 / 冻结 / 部分成交 + 撤余 / 调整）；清算服务公开入口 + PG 分录断言 |
| I2 余额非负 / 发行户负 | `ledger` 金向量 + 准入冻结拒绝测试（余额不足不更新） |
| I3 桶汇总 = 账本 / 持仓 | 清算后 PG 投影断言 + 对账 run（持续 / 日终） |
| I4 持仓 = 批次之和 / 冻结 = 卖单预留 | 持仓 / 批次查询 API + 对账 run |
| I5 冻结覆盖最大占用 | `order_guard` 金向量（冻结 / 市价上限）+ 预留对账 |
| I6 成交累计 ≤ 数量、终态剩余 0 | `state_machine` / `ledger` 金向量 + 订单事件 API |
| I7 每笔 fill 恰好清算一次 | 清算幂等测试（重复任务）+ 对账 run |
| I8 日志 seq 连续、可重放 | Engine 快照 + 日志重放测试（杀进程 / 重启） |
| I9 涨跌停 / 整手 / T+1 | `limits` / `order_guard` 金向量 + 撮合测试 |
| I10 流水 = 分录投影、可下钻 | 资产流水 / 账本 API + 对账 run |
| I11 订单 / 幂等键唯一 | 并发同 `client_order_id` / 撤单 / 调整幂等测试 |
| I12 现金 / 证券总量守恒 | `ledger` 金向量 + 日终全量对账 |
| I13 赛季关闭完整性 | 赛季冻结 / 结算 / 重试幂等 / 报告不可变测试 |
| I14 管理员只追加调整 / 投影重建 | 调整请求 API + 投影重建 + 审计 / 越权测试 |

### 9.3 依赖与时序

- 不要求 P5 全部完成：P5 必要基础能力与 S0 可并行；S1 可先用 PG 命令表 + 本地单机 Go 服务；不重复造两套网关 / 总线。
- 本地单机故障恢复 / 多进程测试（S1）先于云上双机演练（S4）；S3 单机基准在云 8C16G 上跑作为 S4 容量基线；完整 DB HA 为 S4 可选级别 C；S2 与 S3 可部分并行，但 S3 最终 AI 默认数量须等 AI 行为参数稳定。

---

## 10. 测试策略与闸门

- **单元 / 纯函数**：费用、涨跌停、集合竞价、撮合、状态机、确定性序列化、收益公式；表格 + 边界用例。
- **金向量对拍**：Python 现有 `CostModel` / `a_share_rules` 生成 JSON；Go 测试读取断言；新增规则先加向量再实现。
- **属性测试**：随机合法 / 非法订单流（并发交错、撤单、部分成交、停牌、涨跌停、低现金、同价订单），每步检查 I1–I14；失败最小化落盘。
- **集成测试**：真实 PG（testcontainers / compose）+ NATS；只通过公开 HTTP / 投影 / 账本断言；不锁私有实现细节。
- **故障测试**：脚本化 kill / SIGSTOP / 停容器 / 断网 / 主备切换（分级）；每次记录日志位置、环境、对账与已确认响应比对。
- **性能测试**：微基准与端到端分离；报告含命令、版本、环境、原始数据；不贴单一峰值；独立 / 混合两组必测。
- **安全测试**：未登录访问行情拒绝、越权、同键异体、重放、竞态、注入、超长字段、限频、CORS、管理员无直接改数通道、调整请求审计、AI 接口隔离。
- **回归门禁**：每阶段结束跑全量单测 + 不变量随机测试 + lint + 迁移校验；S1 起「对账 0 差异」为硬门禁；ruff / Go vet / golangci-lint / 依赖扫描进 CI。
- **S0 闸门**：本 SPEC 确认 + 金向量参考通过 + seam 清单 + I1–I14 测试映射；S0 不改现有行为。
- **S4b outbox / NATS / 多实例测试**（真 PG `MARKET_TEST_DATABASE_URL`；NATS 集成需 `MARKET_TEST_NATS_URL`，未设跳过）：业务事务 outbox 写入（引擎 / 准入 / 撤单 / 清算 / 生命周期 / 账户 / 调整 / 重建；回滚无行）；共享 `wsstate` 本地模式回归（现有 `ws_test.go` 全过）；relay + NATS：两 API 实例同频道 seq 一致、跨实例 `last_seq` replay / `resync_required`、fresh snapshot + delta seq 递增、`resync` snapshot seq 大于前 delta、私有频道隔离 / 错误码 / 慢消费者；NATS 停 / 启（交易 / 清算 / 对账继续、未发布 ws_messages 不丢、恢复按序补发、API 重连 / 对账 0 差异）；双 relay 换主（短租约 TTL、`epoch+1`、`resync_all`、未发布补发、后续 delta 正常）；`ws_messages` 裁剪 / `history_expired` / 失活再激活 `history_unavailable`；`market-bench load ws --reconnect-every --resume-last-seq --reconnect-base-url` 重连统计；`TestRelayPublishTimeoutRecoversAfterStalledNATS`（NATS ack 卡死时 publish 2s 超时重试）；`-race`。
- **S4c 双机部署与冒烟**：脚本语法检查（`bash -n` / `python3 -m py_compile` / `docker compose -f market/scripts/drill/s4/node/compose.s4.yml config`）、`check_docs.py`、离线全量回归；云上两节点按 §5.15 冒烟步骤（经 CLB HTTP / WS、两节点直连与指标计数确认均服务、`role-leases` 单例 + 动态 settler、`engine-status` 4 shard leader、close / settle 幂等、`summarize --reconcile` 对账 0 差异、`backup.sh` dump + 校验、环境元数据 / 原始配置私有基线）；联调回归测试 `TestHealthEndpointsAcceptHead`（HEAD `/healthz` `/readyz` 200 无 body）、`TestReconcilerRenewsLeaseAcrossLongInterval`（interval 1500ms > TTL 400ms 期间租约保持 active、epoch 不变）；对账 0 差异硬门禁；不把 S4c 冒烟写成容量 / HA 结论；S4d 前重新 seed 新库。
- **S4d 故障演练与降级容量**（云上两节点 + CLB；脚本 `market/scripts/drill/s4/drill.py` / `node/ops.sh` / `s4ctl.sh reseed`）：D1 engine leader kill 接管 RTO；D2 歧义提交同 `client_order_id` 重试幂等；D3 SIGSTOP/SIGCONT fencing；D4 settler kill 接管 + 账本一次；D5a PG 停 / 启 503 写暂停 + 恢复对账 + `restore.sh` scratch 恢复校验（不宣称自动切换 / RPO 0）；D6 NATS 停 / 启交易继续 + 推送补发；D7 Redis 停 / 启无热路径影响；D8 controller kill 日终幂等；D9 投影注入 → 自动暂停 + 审计 → rebuild + resume；D10 API kill → CLB 摘除 + WS 重连 / 快照 / 私有状态；D11 越权 / 直改拒绝 + adjustment 审计；D13 结算对账失败不置 settled → 修复重试一次 + 幂等 + 历史只读；D14 收紧规则 → AI 拒单 / 告警 / 暂停 + human 同规则；降级容量短矩阵（Node B 角色停止，Node A 承接）如实记录；每项 0 breaks 硬门禁；证据私有 `baseline/s4d-<UTC>/`。
- **S4e 报告 / 验收 / 清理收口**：报告按 `market/docs/report-template.md` 并复用既有证据数字（不新增未测数字）；级别 B / C 分章、级别 C 写未开展；如实写 D6 首次失败与修复、D5a 单主 PG 无自动切换 / 不宣称 DB RPO 0、降级容量 `human-c10/c25` SLO fail；公开文档不写公网 IP / 密钥 / token；`python3 backend/scripts/check_docs.py` 0 问题、`git diff --check`；清理前后数据库 / 角色 / 容器清单落私有 `baseline/s4e-cleanup-<ts>/`，确认 `quantsage` / `quantsage_market` 未被删除、无残留 `market-core` 进程（角色与容器按用户确认停止）；云资源去留与费用记录私有验收 / 报告。
- **S4a 多实例 / 降级测试**（真 PG，`MARKET_TEST_DATABASE_URL`）：双 Controller 单 leader + 强制过期 / 杀 leader 后接管（`epoch+1`）且日终定稿只生效一次；双 Settler 同 shard 多任务按 `engine_seq` 顺序各应用一次、租约过期接管、旧 leader fencing 失败、对账 0 breaks（防 S3b「多 settler 乱序」回归）；单例角色（AI / Surveillance / Strategy / Reconciler）双实例仅 leader 执行并接管；`openPool` DB 不可达时重试直至可用 / ctx 取消退出；API 业务 / 鉴权 / WS 升级在 DB 不可用时 503 `DB_UNAVAILABLE`、`/readyz` 503、恢复后 200、`/metrics` 计数；D9 注入投影不一致 → 自动暂停 + `MARKET_PAUSED` 审计（actor NULL / run_id / breaks）→ 新单拒绝 → `projections/rebuild` + 管理员 `resume` 恢复且原始流水不变；`GET /api/v1/admin/market/role-leases` 鉴权与字段 / 排序；涉并发路径 `-race`。

---

## 11. 已知边界与风险

- **单机 / 双机 / 完整 HA 分级**：S3 单机 8C16G 云主机；S4 双机 8C16G 应用部署（DB 先单主，无自动仲裁）；级别 C（第三节点 / 托管 PG HA）为可选；报告必须如实记录机器数量、节点角色、网络环境、数据库部署与故障场景；**不将双机应用部署写成完整高可用**。**S4 收口（2026-12-27）**：级别 B 双机应用层部署 + D1–D14 演练 / 降级容量 + 报告 / 验收 / 清理全部完成；级别 C、场景 3、前端部署、策略决策链路未开展；D5a 单主 PG 无自动切换（不宣称 DB RPO 0）；降级容量 `human-c10/c25` SLO fail 如实记录（不宣称容量不减）；云资源 ECS + CLB 由用户在控制台停止 / 释放。
- **RAG 混合负载**：现有 RAG 读数为 Mac MPS，Linux 8C16G CPU-only 更慢；开发演示可同机，S3 必测独立 + 混合两组；不声称 8C16G 可同时承载全量 QuantSage 重负载 + 大型市场 + 完整 HA。
- **AI 规模与质量**：默认数量是容量参数不是产品需求；S2 校准资金档 / 参与率 / 撤单率，S3 定容量；高波动 AI 同规则、无特权；禁止自成交 / 虚假申报 / 对倒。
- **收益口径公平**：中途加入者按实际入市日计算绝对收益；归一化收益为折算口径，样本不足单列；默认排行 / 阈值在 S0 冻结。
- **策略接入**：首版仅已回测验证的日线策略 + 手工；不做盘中实时 SDK / 回调 / 任意代码；策略失败不阻塞手工 / 他人。
- **账本 / 调整**：管理员无直接改数；投影异常重建优先；调整只追加、复式平衡、带前后余额与审计；未来双人复核仅扩展审批状态。
- **反模式**：浮点算钱；Redis 分布式锁保余额；撮合直接改余额；旧 leader 过期仍写；只做成交幂等不做释放 / 调整幂等；日终才第一次对账；AI 特权 / 读私有数据 / 用 LLM；用固定 AI 数量或大资金撑场面；拿本地多进程 / 双机应用冒充完整 HA；为修一个错误制造第二个无法解释的错误；引入 Kafka / K8s 掩盖业务深度。
- **赛季 / 多房间**：首版单一全局市场；`market_id` 结构保留未来独立市场能力，不实现多房间管理 / 迁移 / 房间级运营。

---

## 12. 实施级待细化项

以下不阻塞 S0；S0 已冻结项已写入正文与金向量 `frozen_rules`，其余在对应阶段冻结并写入 SPEC：

| 项 | 状态 / 建议 / 确认阶段 |
|---|---|
| 归一化收益样本阈值、默认排行排序、基准指数对比 | **S0 已冻结**：`active_days < 5` 或 `active_days × 10 < season_days` 为样本不足；默认按 `normalized_return` 并展示风险指标、样本不足单列；基准指数对比本期不做 |
| 策略「已完成回测验证」判定细则与交易日历决策时点 | **S0 已冻结**：`backtest_runs` 匹配用户 / `strategy_id` / `strategy_version`，`report` 含 `metrics` + `equity_curve`，带 `task_id` 须 `done`，旧无 `task_id` 报告有效即接受；`decision_time = pre_open` |
| 自成交防范具体处置 | **S0 已冻结**：`cancel_passive`（撤被动方剩余并释放，主动方继续） |
| 未知板别 / 无前收标的涨跌停 | **S0 已冻结**：fail closed——创建市场时须已知板别且 `prev_close > 0`，否则 symbol disabled，订单拒 `REJECT_SYMBOL_DISABLED`；ST 幅度沿用现有实现（主板 ST 10%） |
| 赛季起始日 / 标的池具体配置 | S0 冻结规则：首期 8 周按交易日历；起始日为配置的交易日（建议最新历史日线之后的新交易日，前收 / 预热来自历史数据）；标的池 = 创建时显式配置的 6 位代码列表；初始发行 / 流通盘创建时显式配置（正整数，缺失不允许开盘）；具体日期与标的名单在 S1 配置、S2 经济校准 |
| AI 资金档 / 单笔 / 累计持仓 / 参与率 / 撤单率具体数值与做市义务参数 | S2 模拟实验校准并冻结版本；S3 容量校验；S0 金向量只放枚举 / 标签 / 统一约束占位 |
| 调整请求审批扩展字段与未来双人复核流程 | 首版字段预留（`approval_required` / `approval_status` / `approved_by` / `approved_at`）；流程后续评审 |
| 云厂商 / 实例规格 / 两台 8C16G 网络与费用；是否追加第三节点或托管 PG HA | **S4 前已确认（2026-12-26）**：阿里云 cn-shanghai 两台 `ecs.c9i.2xlarge`（8C16G / 80G ESSD / Ubuntu 24.04.5 / 100Mbps 峰值按流量），同 VPC 同子网 `172.20.64.0/20`；Node A 旧机含 PG 18.6 / Redis / NATS 与现有 QuantSage 栈，Node B 新机；级别 C（第三节点 / 托管 PG HA）本轮不纳入；LB 用阿里云托管 ALB/CLB；PG 单主留 Node A |
| 是否开展服务拆分部署测试（市场 vs 现有 QuantSage 分机 / CPU / 内存 / DB IO 隔离） | S3 条件允许时开展，不阻塞两组必测 |
| 前端交易终端 / 赛季报告 / 历史赛季页面信息架构与视觉设计 | S1/S2 动手前按项目规矩出 design brief |

## 13. 变更记录

| 日期 | 版本 | 变更 |
|---|---|---|
| 2026-12-27 | v5.22 | **S4e 报告 / 验收 / 清理收口完成，S4 全部完成（S4a–S4e；级别 C 本轮不纳入）**：用户确认 S4e 草案（按草案确认，清理临时库，停角色 / 容器）；新增 §5.17——S4e 只收口既有证据（不新增演练 / 测试、零产品代码 / 零迁移）；私有 `P6-S4-故障演练报告.md` 按模板填写（环境口径 2 台 8C16G + 传统型 CLB、PG 单主 Node A、NATS / Redis 单节点；S4c 冒烟 SLO；降级容量 7 档 SLO；D1–D4 / D5a / D6–D11 / D13 / D14 矩阵 + D12 引用；D6 首次失败 `unpublished=577` 与 2 s publish timeout 修复 / 重跑；**级别 C 单列本轮未开展**；明确双机应用层 ≠ 完整 HA、不宣称 DB 自动切换 / RPO 0 / 容量不减）；私有 `P6-S4-验收.md`（切片状态 S4a `a7b468a` / S4b `72f85ee` / S4c `51a3243` / S4d `08cf383` / S4e；DoD 逐项核对；用户确认；未闭环项；清理与费用）；清理：47 `qs_market_bench_*` + 3 `qs_restore_s4d_*` 临时库删除（保留 `quantsage` / `quantsage_market` / `postgres`）、两节点 20 个角色停止（无 `market-core` 残留）、Node A `quantsage-market-s4` 三容器 `docker compose stop`（Exited 0，数据保留）、Node A app 栈保持停止、本地 tmp 清理（`baseline/` 保留）、证据 `baseline/s4e-cleanup-20261226T171216Z/`；云资源 ECS + CLB 留用户控制台停止 / 释放，估算约 39 元（以控制台账单为准）；SPEC v5.22 / PRD v0.43 / ROADMAP / CLAUDE.md / `market/README.md` / `market/scripts/README.md` / `market/scripts/drill/s4/README.md` 同步；S5 待启动。 |
| 2026-12-27 | v5.21 | **S4d 级别 B 故障演练与降级容量完成（S4a / S4b / S4c 已完成，S4e 待启动）**：用户确认 S4d 草案（drill harness / 每项 fresh seed / D1–D14 注入与判据 / 降级容量短矩阵 / 边界与预算）；新增 §5.16——`drill.py` + `node/ops.sh` + `s4ctl.sh reseed`；演练矩阵 D1–D4、D5a（含 `restore.sh` scratch 恢复）、D6–D11、D13、D14（D12 引 S1e）；D9 / D13 测试库投影注入 + 自动暂停 / 重建 / 结算幂等；D14 收紧 `rules.risk_limits` / `surveillance` 验证 AI 无特权；降级容量 `s4ctl stop` Node B 角色后 Node A 单节点短矩阵（rate-100/200/300、human-c10/c25、ws-500x5、settle-cancel30）如实记录、不宣称容量不减；RTO / RPO 口径、0 breaks 硬门禁、私有 `baseline/s4d-<UTC>/` 证据与 `matrix.json/md`；实测结果：D1–D14 全部 PASS / 0 breaks；D6 首次暴露 relay publish 无超时卡死（NATS ack 中断）→ 修复 2s publish timeout + 回归测试并重跑通过；降级容量 rate-100/200/300 / ws-500x5 / settle-cancel30 SLO pass，human-c10/c25 SLO fail 如实记录；证据 `baseline/s4d-20261226T163647Z/`（含 D6 首次失败与重跑、env-final）；S4e 最终报告 / 收口 / 清理另片；不包含级别 C / 场景 3 / 前端。 |
| 2026-12-26 | v5.20 | **S4c 双机部署 + LB / VIP 接入完成（S4 进行中；S4a / S4b / S4c 已完成，S4d–S4e 待启动）**：用户确认 S4c 草案（拓扑 / 端口安全组 / 脚本落点 / 冒烟验收 / 用户控制台前置）；新增 §5.15——级别 B 应用层双机拓扑（Node A 兼 PG 单主 / NATS / Redis 单点，Node A/B 均跑 API·WS NATS 模式、每节点 2 Engine 候选、动态 shard 租约 Settler、Controller / AI / Surveillance / Strategy / Reconciler / Relay 候选）；阿里云托管 LB（实际为传统型 CLB 公网 HTTP → 两节点私网 `:8090`、健康检查 `HEAD /readyz`、WebSocket）；端口最小暴露（PG 5543 / NATS 4222 仅 Node B + Node A 本机；8090 仅 LB 来源 / 同 VPC；公网不暴露）；云机目录 `/opt/quantsage/s4/`、0600 `s4.env`（密钥云机生成 / 不入库不回显）、PG 既有角色口令不轮换；角色进程级 env / 池上限（每节点 ≤108 连接）；复用既有 `market-bench seed` 临时库（smoke 后 S4d 前重新 seed）；`market/scripts/drill/s4/` 脚本（`s4ctl.sh` / `node/roles.sh` / `node/smoke.py` / `node/backup.sh` / `node/restore.sh` / `node/collect_env.sh` / `node/compose.s4.yml` / `node/env.template` / `README.md`）；冒烟核对校正：Engine leader 读 `engine-status.shards`（`shard_leases`），单例角色与动态 settler 读 `role-leases`（settler 无 pending 时释放）；云上联调修复：API `/healthz` / `/readyz` 兼容 HEAD（CLB 默认 HEAD，`TestHealthEndpointsAcceptHead`）、Reconciler 在 30s 间隔内保持 `singletonLease` 心跳（原每 30s 失主重acquire/epoch 递增，`TestReconcilerRenewsLeaseAcrossLongInterval`）、`bootstrap` 原子替换运行中二进制（ETXTBSY）；云上双机冒烟全绿（经 CLB http 3,625/0 error、ws delta 2,117/resync 0、两节点指标增量 1,817/1,814、close/settle 幂等、`summarize --reconcile` 0 breaks、backup 5,197,131B schema v8 校验、环境基线；证据 `baseline/s4c-smoke-20261226T151727Z/`、`baseline/s4c-env-20261226T152215Z/`、`baseline/s4c-local-20261226/`）；§4.4 / §4.7 / §9.1.4 / §10 / 顶部状态同步；真 PG + 真 NATS 全量 / `-race` 通过；不包含 S4d 故障演练、S4e 报告、级别 C、场景 3、前端部署。 |
| 2026-12-26 | v5.19 | **S4b 完成（S4 进行中；S4a 已完成，S4c–S4e 待启动）**：用户确认 S4b 设计 D1–D6（方案 A：业务事务 outbox + 单 relay 生产者 + NATS JetStream + `ws_messages` 持久历史 + 控制请求快照 / 重放；`MARKET_NATS_URL` 可选开关、本地模式保留；outbox 写入点 + 5s 安全 sweep；不改前端与 WS payload；`nats.go` 依赖 + 本地 NATS JetStream 验证；重放 / 重连 / 故障语义）；新增 §5.14——迁移 `00008_market_s4_outbox.sql`（4 表）、事务 outbox 写入点与 topic 语义、`market-core relay`（`role_leases` ws_relay 单 leader；JetStream stream `MARKET_WS`；`ws_messages` 发布 outbox / 历史；`prepare` / `resync` 控制请求；换主 `resync_all`）、API NATS 模式（durable consumer、interest 心跳、initializing 缓冲 / seq 去重、`PUSH_UNAVAILABLE`）、环境变量、`market-bench load ws` 重连 / 跨实例参数与 `reconnect` 统计；§4.2 新增 Outbox Relay 行；§9.1.4 S4b 完成；§10 增 S4b 测试项；落地补充：`Nats-Msg-Id` 含 `market_id`；`nats.go v1.53.1`（Go 1.25 兼容，x 依赖同步降级）；`docker-compose.s0.yml` NATS 镜像 pin `nats:2.11-alpine@sha256:e4bf19f1…`；真 PG + 真 NATS 全量 / `-race` 通过；不包含 S4c 双机部署 / LB、S4d 云上演练与报告、级别 C。 |
| 2026-12-26 | v5.17 | **S3d 容量定档完成，S3 全部完成（S4 待启动）**：用户确认容量配置 / SLO 修订 / `ai_population_config` 推荐版本；S3d 补充诊断（mixed-rate-lower r100–r300、mixed-settlement-ladder rate100–250、mixed-human c10、kept ai100 成交统计）全档对账 0 差异；独立 `C_order=600` / `C_settle=151.78` / human c25 / `N_ai_max=192.58` → `s3-standalone-v1` 110 AI（11×10，0.571）；混合 `C_order=300`（r300 pass / r360 fail，安全 180）/ `C_settle=61.16`（rate200 pass / rate250 fail，安全 36.7）/ human c10 / `N_ai_max=84.61` → **默认推荐 `s3-same-host-v1` 55 AI（11×5，0.650）**；§7.3 数值阈值不变 + 适用口径（WS 目标负载、混合 CPU 无 20% 余量、内存 WAL 磁盘判定、RTO、背景传输错误单列）；§7.4 写入推荐配置版本（不写死产品默认）；`ai_constraints_v1` 参数不改；`C_intake` 混合未单测 / 场景 3 未开展 / 混合 WS 与恢复未测如实记录。 |
| 2026-12-26 | v5.16 | **S3c 混合场景完成（S3 进行中；S3d 待启动）**：同机现有 QuantSage CPU-only 栈（API 1 worker + RAG 真模型 + Qdrant 全量 `cn_events_v1` + 回测 task worker；前端未启动；同 PG 实例分库）固定背景负载（rerank c1 / embed c1 / `ma_cross` 回测在飞 ≤1 / API 读 20 VU）；背景单独基线 host CPU avg 97.2%（RAG 690%）、rerank p50 8.07 s、embed p50 225 ms、API 读 p99 42.9 ms；混合矩阵：r360 已 fail（engine 572.6 ms / cancel 546.4 ms）→ 混合 C_order <360 命令/s，r600/r800 engine/cancel 8.3/12.6 s；settlement cancel30 fail（settle p95 4.88 s、74.9 trades/s，-50.7%）；human c25 严格 pass 但无 20% 余量、c50 fail；E2E AI 5 档全 pass 但 Runner cycles 降 25–67%；30 分钟混合长稳 human c25 全 SLO pass（intake 26.1 ms、engine 108.7 ms、settle p95 105.7 ms、0 error、31,128 trades 全 settled、对账 0 差异、host CPU avg 98.2%、可用内存 min 9.67 GiB、deadlocks 0）；全档对账 0 差异；不写最终容量定档 / AI 默认数量（S3d，用户确认）。 |
| 2026-12-26 | v5.15 | **S3c 进行中（混合场景 2 执行约定）**：新增 §7.7——同机 8C16G、同 PG 实例分库（app 库 `quantsage` + 每档 `qs_market_bench_*`，不写同库共享 `public.users`）；现有 QuantSage CPU-only 栈（API 1 worker + RAG 服务 CPU-only 真模型 + Qdrant v1.19.1 全量 `cn_events_v1` 快照 + 回测任务 worker；前端不启动；LLM/ETL 等关闭）；固定背景负载（RAG rerank c1 50 篇真事件摘要 / embed c1 单查询 / `ma_cross` 回测在飞 ≤1 / API 读 20 VU think 100ms）；混合矩阵（rate-ladder r360/r600/r800、human c25/c50、ai-synthetic cancel30、e2e-ai 100/200/400/800+ai100-s30、30 分钟 soak、仅背景 5 分钟基线）；新增基准脚本 `background_load.py` / `mixed_monitor.py` 并扩展 `run_matrix.py`；无产品代码 / 依赖 / 缺省值改动；服务拆分场景 3 不做；最终容量定档与 `ai_population_config` 推荐留 S3d。 |
| 2026-12-26 | v5.14 | **S3b 场景 1 完成（S3 进行中；S3c–S3d 待启动）**：cloud 编排脚本入库 `market/scripts/bench/cloud/`；最终环境（PG 18.6 容器 `cpus=4.0` 桥接 5543、4 shard × 4 engine + 4 shard 亲和 settler、`MARKET_SNAPSHOT_EVERY=5000`、Redis/NATS 不参与热路径）；微基准 308k–343k orders/s（continuous）、replay 1M PG LoadEngine 3.6s；场景 1：`C_order≈600` 命令/s（r800 首个违反）、`C_intake≈1,210` req/s（分散）/845 req/s（同账户）、`C_settle≈152` trades/s（保守安全档 60%）；真人闭环饱和 c50（安全 c25）；30 分钟长稳全 SLO pass / 对账 0 差异；同 leader 重启 ≈229ms、新 leader 接管 ≈10.03s（lease TTL 10s）；WS 500/1000×10 频道 fanout 失败（1.44/1.69s）与 AI Runner 单进程有效周期（100 AI 0.45–0.85 周期/s、800 AI 0.15 周期/s）为已知限制、归档后续；调优保留 engine 续租修复 / 4 shard 并行 / settler shard 亲和 / snapshot 5000，回退 PG cpus6 与 host 网络；未修 auction O(N) 扫描（100k 1,882 orders/s；1M 未取得读数）；不写最终容量定档 / AI 默认数量（S3d）。 |
| 2026-12-26 | v5.13 | **S3b 进行中（云 8C16G 场景 1）**：新增 §7.6 S3b 执行与调优约定——`seed --seed-shares`（默认 0，benchmark 可卖初始库存）、`load http --buy-ratio`（默认 0.5）、`roleproc.engine` 批次循环内续租修复（原每 tick 续租在持续积压 >10s 时 fencing 重建，云上冒烟复现）+ `engine_loop_test.go`；可选 `MARKET_ENGINE_SHARDS` / `MARKET_SETTLER_SHARDS` 分片亲和（未设 = 原行为；正式矩阵每 shard 单 engine + 单 settler，4 shard 并行）；固定 S3b 云环境（阿里云 ecs.c9i.2xlarge 8C16G / Ubuntu 24.04.5 / PG 18.6 4GB shared_buffers 等）；S3b 采样矩阵口径（一维主阶梯 + 关键交叉，不做 180 组全笛卡尔）；已知 `auction` O(N) 扫描发现（100k 1,882 orders/s；1M 未取得读数）暂不修、报告记录；不改变产品默认 / 不声称容量定档（S3d）。 |
| 2026-12-26 | v5.12 | **S3a 完成（S3 进行中，S3b–S3d 待启动）**：新增 §7.5 基准工具与测量契约——`market/cmd/market-bench`（`seed` / `load http` / `load ws` / `micro` / `replay` / `monitor` / `summarize` / `cleanup`）、`market/internal/bench` 单元 + 真 PG 测试、`market/scripts/bench/run_smoke.sh` + README；SLO 默认阈值取 §7.3 初值（S3 实测后修订）；测量口径（客户端分位 + `engine_commands` / `trades` 时间戳 + WS 事件时间差 + `summarize` 等管道排空后对账）；`summarize` 饱和 / 安全档位与 `N_ai_max` 公式（订单 / 成交约束，`--capacity-inputs`）；`MARKET_DB_MAX_CONNS` / `MARKET_DB_MIN_CONNS`（缺省行为不变）；本地冒烟（11 AI 夹具，非默认；对账 0 差异；不声称容量）；无迁移 / 无 API 变更 / 无现有默认行为变更；不写容量结论与 AI 默认数量（S3b–S3d）。 |
| 2026-12-24 | v5.11 | **S2e 完成，S2 全部完成（S3 待启动）**：§5.12 实现约定——`ai_constraints_v1` 冻结（`market/scripts/calibrate_ai.sh` 4 场景矩阵 + `testdata/ai_constraints_v1.json` + 校准报告；不设默认 AI 数量 / 不声称容量定档）；`GET /api/v1/market/{id}/me/strategy-bindings`；排行榜 `owner_type=human\|ai` 过滤；`archived` 市场结算报告可读（修复）；回测 API 补 `strategy_id` / `strategy_version`；前端 `/market` 工作台（交易终端 + 日 K 线 / 净值曲线图表与表格孪生、排行榜、赛季报告、历史赛季、策略绑定 + 回测并排对比、参与者）；Playwright 生产构建 25/25 通过、console/page error 0；Go 全量 / Python 目标测试 / 前端 vitest 540 通过 / lint / typecheck / build 通过。 |
| 2026-12-24 | v5.10 | **S2d 完成（S2 进行中，S2e 待启动）**：§5.11 实现约定——迁移 `00006_market_s2d.sql`（`strategy_runs` 按绑定 / 交易日唯一、running/done/failed、signals / order_ids / error）；Python 内部端点 `POST /internal/market/strategy-decision`（`MARKET_INTERNAL_TOKEN` / 回环限制；`market_signals` PIT 历史 `< anchor_date` qfq 前收缩放 + 市场模拟日线 `< decision_date` 合并 / lookback；沙箱 `kind="signals"` 状态化回放仅回最后一根信号；静态检查 / 参数归一 / 沙箱错误信封）；Go `StrategyRunner` + `market-core strategy` 角色（`opening_auction` / `continuous` 首个可交易阶段每日每绑定一次、`strategy_runs` claim / 陈旧重claim；`version.params` 叠加 `binding.params`；标的来自回测 `request.symbol`；BUY 按 `min(可用现金, 权益/N)` 整手与 `BuyReserveCents` 约束、限价 IOC 涨停价；SELL 只卖可卖批次、限价 IOC 跌停价；订单落 `strategy_id / strategy_version / backtest_run_id`；业务拒绝记 `rejected_count`；失败隔离；版本撤销不再触发）；测试覆盖 Python 端点（PIT 截止 / 缩放 / 状态化 / 错误 / 鉴权 / 沙箱）与 Go 运行器（映射 / 幂等 / 次日 / 只卖可卖 / 失败隔离 / 业务拒绝 / 陈旧 claim / 角色子进程）/ 真 PG / `-race`。 |
| 2026-12-24 | v5.9 | **S2c 完成（S2 进行中，S2d–S2e 待启动）**：§5.10 实现约定——迁移 `00005_market_s2c.sql`（`surveillance_daily.max_symbol_position_ratio`）；`rules.risk_limits`（default / by_risk_tier）与 AI `config` 取更严格值的生效 `RiskLimits`；准入前硬约束（单笔金额 / 数量、买单持仓占比、当日参与率）→ `REJECT_RISK_LIMIT` + `RISK_REJECT` detail + `RISK_LIMIT_REJECT` 告警，不写账本；`Surveillance` 扩展 `rules.surveillance` 阈值、`POSITION_LIMIT` / `PARTICIPATION_LIMIT` / `ORDER_RATE` 告警、`max_symbol_position_ratio`、`pause_on_breach` 自动暂停 + 审计；`PauseAccount` / `ResumeAccount` + HTTP `surveillance/{account_id}/pause|resume`（`frozen` / AI `paused`、撤未成交、保留持仓资金、幂等、`retired` 409）；`market-core surveillance` 周期角色；D14 注入与真 PG / `-race` 测试。 |
| 2026-12-24 | v5.8 | **S2b 完成（S2 进行中，S2c–S2e 待启动）**：新增 §5.9 实现约定——迁移 `00004_market_s2b.sql`（`ai_population_config.applied_version/applied_at`、`ai_runner_state`）；`market/internal/ai` 纯 Go 规则包（六风格 × 五身份、指标、确定性 SHA-256 种子 + splitmix64、做市双边报价 / 库存偏斜 / 撤单替换、配置校验与 `s2b-baseline` 基线）；AI 人群 API `GET/PUT .../ai-population`（版本乐观锁、409 `AI_POPULATION_CONFLICT`、审计）与 `GET .../ai-participants`（管理员）；`ApplyAIPopulationAtBoundary`（`OpenMarket` / `AdvanceTradingDay` 边界生效：`genesis_funding` 注资、做市商 `initial_allocation` 初始库存与批次、退休保留资金持仓 / 撤未成交、审计、编号稳定）；`AIPublicView` 公开数据隔离（仅公开行情 + 自身账户 / 订单，不读他人 / 配置 / 未来数据）；`AIRunner` + `market-core ai` 角色（`continuous` 阶段、`decision_seq` 持久化、确定性 `client_order_id`、统一准入 / 风控 / 费率 / 清算）；测试覆盖确定性重放、30 组合法意图、做市报价 / 库存 / 撤单、信息隔离、边界注资与退休、真实 PG AI 成交对账与 `-race`。 |
| 2026-12-24 | v5.7 | **S2a 完成（S2 进行中，S2b–S2e 待启动）**：新增 §5.8 实现约定——迁移 `00003_market_s2a.sql`（`engine_journal` / `engine_snapshots` / `shard_leases` 复合键；`markets.phase_started_at`；`position_lots.unlocked_qty`；`trades.sell_realized_pnl`；`engine_commands` 增 `NEW_DAY`）；引擎 `NEW_DAY` 跨日命令（清当日状态 / 内存订单，seq 连续，快照只含当日订单）；`AdvanceTradingDay` + `POST /api/v1/admin/market/markets/{id}/next-day`（次日 `prev_close` / 涨跌停 / `symbol_days`、T+1 解锁 `unlock_t1` 账本事务、`NEW_DAY` 命令、审计、重放）；§2.3 冻结 `turnover` / `win_rate` / `sharpe` 口径并在日终写入；`POST .../settle`（`Reconciler(scope=season_close)` 赛季专项检查、不可变报告 + `LeaderboardSnapshot(scope=season_final)` + `report_hash`、幂等、失败 409 `SEASON_SETTLEMENT_FAILED`）；`POST .../archive`；已结算 / 已归档榜单读快照、`me/seasons` 增 `settlement_id`；Controller 可选 `rules.clock` 压缩时钟；已结算 / 已归档拒绝调整；`Reconciler` I8 兼容 `NEW_DAY`；测试覆盖多日 T+1、赛季快进、结算幂等 / 失败、归档只读、同 shard 多市场隔离、时钟。 |
| 2026-12-24 | v5.6 | **S1e 完成（S1 全部完成，S2 待启动）**：新增 `market/internal/roleproc` 本地多进程角色（`api` / `engine` / `settler` / `controller` / `reconciler`，含远程收盘等待、controller 幂等定稿与崩溃恢复、engine lease / 快照恢复、settler 清理、reconciler 周期对账）；`marketpg` 日终拆分与 `Migrate` advisory lock 并发启动修复；新增前端 `/market` 最小交易终端（赛季 / 账户 / 标的 / 订单簿 / 成交 / 委托 / 撤单 / 持仓 / 订单 / 成交明细 / 资金流水 / WebSocket + 轮询兜底，CSP 8090 放行）；真 PG 多进程故障演练（SIGKILL engine / settler / API 恢复与远程收盘对账 0 差异、`-race` 通过）与 Playwright 真实浏览器交易 / 流水核对通过；§5.7 固化实现约定与已知边界；S1 验收记录输出至私有文档。 |
| 2026-12-24 | v5.5 | **S1d 完成（S1 进行中，S1e 待做）**：新增 `market/internal/httpapi` Go HTTP / WS 服务（复用现有 `qs_session` JWT / `public.users.token_version` / `role` 鉴权、`Authorization: Bearer`、401/403/404 口径、request_id、JSON 日志、CORS、健康检查、基础 Prometheus 指标）；新增 `market/internal/marketpg` 读模型与赛季骨架（创建 / 开盘 / 阶段 / 暂停恢复 / 日终收盘：过期、清算、`account_equity_daily`、Surveillance、Reconciler 与冻结字段）、`LocalWorker` 本地引擎 + 清算驱动、审计化停牌 / 复牌；§6.2 登录用户端点与 §6.4 S1d 范围管理端点（调整请求、投影重建、对账、监控、引擎状态）；WS 基础频道 + 私有频道（快照 + 单调 seq + 增量 + `last_seq` 重放 / `resync_required` / 慢消费者 desync）；真 PG HTTP seam 测试覆盖 401、幂等重放 / 异体 409、越权 404、调整审计、费用示例、日终收盘与 WS 快照增量；§5.6 / §6.5 固化实现约定；不改冻结规则。 |
| 2026-12-24 | v5.4 | **S1c 完成（S1 进行中）**：`market/migrations/00002_market_core.sql` 按 §5.2 建完整 `market` schema，新增内嵌 goose 兼容迁移执行器与 `market.schema_migrations`；新增 `market/internal/marketpg`：PG 准入事务（幂等 / 校验 / 冻结 / 预留 / 账本 / 命令同事务，业务拒绝落 REJECTED + `RISK_REJECT`）、撤单事务与并发成交映射、`EngineHost`（命令队列 / fenced 事务 / journal / 快照 / seq0 初始快照 / lease epoch / 快照 + 日志尾恢复）、`Settler`（有序幂等清算 / 订单级增量费用 / T+1 批次 / FIFO 盈亏 / 释放）、`Reconciler`（I1–I14 落库 break）、调整请求（幂等 / 审计 / 现金与证券调整）、投影重建（分录 / 批次重算，不改历史）、基础 Surveillance；真 PG 集成测试覆盖同键并发 / 撤单成交竞争 / 重复清算 / lease fencing / SIGKILL 子进程恢复 / 320 并发随机订单全量对账 0 差异；S1d 起待做。 |
| 2026-12-24 | v5.3 | **S1b 完成（S1 进行中）**：新增 `market/internal/engine` 纯 Go 撮合内核与确定性引擎（价格时间优先连续订单簿、开盘 / 收盘集合竞价、`cancel_passive` 自成交防范、市价单转 IOC、停牌 / 恢复 / 日终过期、命令级日志 seq、确定性快照与 `state_hash`、日志重放、同进程账本预留 / 清算任务集成）；状态机新增 4 条合法转移（`OPEN` / `PARTIALLY_FILLED` 的 `ACCEPT_IOC_CANCEL` 与 `SELF_TRADE_CANCEL`），金向量 73→77 条；明确费用按订单累计成交额计、最低佣金每订单一次、分笔按累计差额分摊、卖单费用现金兜底按最小成交单位计算并在净得为负时补足；明确阶段命令、市价 / IOC 剩余处理、集合竞价算法（候选价 / 最大成交量 / 最小不平衡 / 最近参考价 / 较低价平局）、开盘 / 收盘剩余处理与竞价自成交预撤；12,000+ 随机命令 I1–I14 检查与最终对账 0 差异；S1c 起待做。 |
| 2026-12-24 | v5.2 | **S1a 完成（S1 进行中）**：新增 `market/internal/domain` 纯 Go 领域内核（费用 / 涨跌停 / 整手 / T+1 / 状态机 / 收益 / AI 标签 / 复式账本 / 预留 / 批次 / FIFO 结算 / T+1 解锁 / 追加调整）；Go 读取金向量对 73 条 S0 用例全部通过；新增账本幂等 / 原子失败 / T+1 / FIFO / 调整回滚 / 1000 步随机不变量测试；契约数值无变更。S1b（订单簿 / 集合竞价 / 确定性引擎）起待做。 |
| 2026-12-24 | v5.1 | **S0 完成**：确认 S0 冻结项（归一化样本阈值 `active_days < 5` 或 `active_days×10 < season_days`；默认排行按 `normalized_return` 并展示风险指标、样本不足单列；策略回测验证判定 `metrics`+`equity_curve` / `task_id=done` / 旧记录规则、`decision_time=pre_open`；自成交 `cancel_passive`；未知板别 / 无前收 fail closed `REJECT_SYMBOL_DISABLED`；8 周赛季 / 标的池配置规则）；金向量 73 条落 `backend/tests/fixtures/p6_market_golden.json` + Python 测试 10 项 + `market/internal/golden` Go 读取测试；`market/` Go / 迁移 / compose / CI / 报告模板骨架；I1–I14 seam 映射；补 ST 主板沿用现有 10% 口径。S1 待启动。 |
| 2026-12-24 | v5.0 | 初稿：基于 P6-Sm 规划 v1.1 与 2026-12-24 十项拍板，冻结共享市场契约（全局市场 + 按标的分片、8 周赛季与绝对 / 归一化收益、100 万初始资金、已回测日线策略 + 手工、AI 两维标签 / 统一规则 / S2 校准 / S3 定默认数量、仅登录访问、管理员只追加调整、投影重建优先、本地单机 → 两台 8C16G 双机 → 可选完整 DB HA、独立 + 混合负载基准、I1–I14、S0–S5 与 S0 清单）。S0 进行中，未改代码。 |

---

## 附录 A：费用与规则金向量（S0 冻结格式）

**JSON 格式（草案，S0 冻结）**：

```json
{
  "schema_version": 1,
  "generated_by": "backend/scripts/gen_market_golden_vectors.py",
  "source": "Python CostModel / a_share_rules (existing)",
  "cases": [
    {
      "id": "fee.min_commission",
      "group": "fee",
      "inputs": {"side": "buy", "qty": 100, "price_cents": 1000, "notional_cents": 100000},
      "expected": {"commission_cents": 500, "stamp_tax_cents": 0, "reserve_cents": 100500}
    }
  ]
}
```

**示例（格式用；完整表由 S0 生成）**：

| 场景 | 输入 | 期望（分） |
|---|---|---|
| 最低佣金 | 买 100 股 @ 1000 分 / 股（成交额 100,000 分） | 佣金 500；冻结 100,500 |
| 最低佣金边界 | 买 1000 股 @ 1000 分 / 股（成交额 1,000,000 分） | 佣金 500 |
| 比例佣金起点 | 成交额 2,002,000 分 | 佣金 `2,002,000×25/100000 = 500.5 → 501`（ROUND_HALF_UP） |
| 比例佣金常规 | 成交额 10,000,000 分（100,000 元） | 佣金 2,500 |
| 卖出印花税舍入 | 卖 100 股 @ 1050 分 / 股（105,000 分） | 佣金 500；印花税 `52.5 → 53`；净得 104,447 |
| 涨停价 | 前收 1000 分主板 10% / 创业板 20% | `limit_up/down` 1100/900 与 1200/800 |
| T+1 | D 日买入，D 日卖 | 可卖量 0，拒 `REJECT_T1`；D+1 解锁后可卖 |
| 整手 | 买 150 股 | 拒 `REJECT_LOT` |
| 归一化收益 | 示例：`active_days=20`, `season_days=40`, 累计 1.10 → `1.10^2−1=0.21` | 21%；`active_days<5` → `sample_sufficient=false` |

> 注：`backend/tests/fixtures/p6_market_golden.json` 在 S0 基线为 73 条（含费用 / 涨跌停 / 整手 / T+1 / 状态机 / 账本冻结清算释放解锁调整 / 收益与样本阈值 / AI 标签与统一约束 / `frozen_rules`）；S1b 状态机补齐 4 条合法转移后共 77 条；Python 参考断言、Go `market/internal/golden` 读取测试与 S1a/S1b 数值对拍均已通过。现有 `a_share_rules` 的主板 ST 幅度当前为 10%（`_ST_MAIN_BOARD=0.10`），金向量以此为准，不按教科书 5% 实现。

## 附录 B：故障演练矩阵（本地 / 双机 / 可选完整 HA 分级）

> 每项记录：环境（本地 / 两台 8C16G 云主机；机器数量与节点角色）、网络环境、数据库部署方式（单主 / 主备无仲裁 / 托管 PG HA 等）、注入方式、实测 RTO / RPO、对账结果、异常与修复。级别 B（双机应用）与级别 C（完整 DB HA）分开报告。

| 编号 | 注入 | 级别 / 预期 | 通过判据 |
|---|---|---|---|
| D1 | 本地 / 双机：引擎 leader 处理批次前 `kill -9` | 未提交命令仍 pending；lease 过期 → 新 leader / 另一节点接管 → 重放 → 处理 | 无重复成交；已确认响应不丢；应用层 RTO 记录 |
| D2 | 引擎 leader 提交后、响应前被杀 | 命令已进日志 / 订单 / 清算任务；客户端重试幂等 | 重试返回同一订单；不重复冻结 / 成交 |
| D3 | 旧 leader `SIGSTOP` 超过 lease 后 `SIGCONT` | 新 leader 已增 epoch；旧 leader 事务 fencing 失败退出 | 无双写 / 双撮合；日志 seq 无分叉 |
| D4 | 清算 worker 在扣款前 / 后崩溃 | 任务重试；已处理 event_id 冲突跳过 | 账本只生效一次；对账 0 差异 |
| D5a | 双机单主数据库故障（无 DB HA） | 写暂停；重启 / 人工按备份恢复；API 503；引擎暂停新事务 | 如实报告数据窗口与恢复时间；不宣称自动切换 / RPO 0；恢复后全量对账 |
| D5b | 级别 C：数据库主备切换 | 同步备库提升；应用重连重试幂等 | 已确认写入 RPO = 0（同步复制前提）；对账 0 差异；记录 RTO 与机制 |
| D6 | NATS 宕机 / 集群失去多数 | 下单 / 撮合 / 清算继续；推送中断，恢复后 outbox 补发 | 不丢事件；客户端快照补齐；不阻塞正确性 |
| D7 | Redis 宕机 | 限流降级；行情读回退 PG / 快照 | 不超卖；正确性不受影响；有指标 |
| D8 | Controller / 日终 / 赛季结算中途崩溃 | 新 Controller 接管；重复开盘 / 解锁 / 对账 / 结算被幂等守卫挡住 | 不重复解锁 / 过期 / 结算；最终完成；对账 0 差异 |
| D9 | 注入投影不一致（测试数据） | 对账发现 break；市场只读 / 停牌；重建接口恢复 | 不静默继续；重建不改原始流水 / 事件；保留审计 |
| D10 | API / WS 节点挂 & 客户端断线重连 | LB 摘除；WS 重连 + 快照 + `seq` 补齐 | 订单簿无错乱；私有订单状态不丢 |
| D11 | 管理员尝试越权 / 直接改余额 / 改历史成交 | 无接口；只有调整请求 / 投影重建；拒绝越权并审计 | 调整请求带前后余额与关联事件；审计完整；无直接改数 |
| D12 | 本地多进程：单独杀 API / engine / settler / controller / reconciler | 其余进程不受影响；重启恢复 / 继续 | 本地进程级恢复记录齐全；不写成多机 HA |
| D13 | 赛季最后交易日 / 结算故障注入 | 拒绝新单、清空任务、对账失败不置 `settled`；重试 / 修复后结算一次 | 不重复生成报告 / 榜单；I13 成立；历史只读 |
| D14 | AI 行为超限注入（参与率 / 持仓 / 撤单率 / 自成交尝试） | 引擎 / 监控拒绝、告警或暂停新单；审计 | AI 无特权；不破坏账本与市场规则 |
