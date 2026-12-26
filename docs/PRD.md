# QuantSage 产品需求文档（PRD）

> 文档链：规划报告（调研底稿，docs/private/）→ CLAUDE.md（定稿摘要）→ 本文（需求）→ SPEC（P1/P2/P3/P4-Sn 已交付；P6-Sm S3 已完成（S3a–S3d），S4 已完成（S4a–S4e），逐阶段滚动）→ 代码
>
> 版本 v0.43 ｜ 2026-12-27 ｜ 状态：P3 已通过；P4-Sn S1–S9 已交付；**P6-Sm 多人机共享模拟金融市场 S0 与 S1（S1a–S1e）已完成，S2 已完成（S2a 多交易日推进 + 赛季结算 + 绩效 + 多赛季隔离、S2b AI Runner + 动态人群配置、S2c Surveillance 扩展 + 准入前约束 + 暂停恢复、S2d 已回测日线策略 `pre_open` 决策运行器、S2e AI 校准 + 前端完善 + S2 验收）；S3 已完成（S3a 基准工具与测量契约、S3b 云 8C16G 单机场景 1 独立基准、S3c 同机现有 QuantSage CPU-only 栈混合负载场景 2、S3d 容量定档 / SLO 修订 / 推荐配置——用户 2026-12-26 确认：独立 C_order 600 / C_settle 151.78 / human c25 / 推荐 110 AI；混合 C_order 300 / C_settle 61.16 / human c10 / 默认推荐 55 AI；SLO 数值不变 + 适用口径）；S4 已完成（S4a 多实例控制面与角色租约、S4b outbox + NATS 扇出 + WS 多实例、S4c 双机部署 + LB 接入（云上双机 + CLB 冒烟、对账 0 差异、备份校验、环境基线通过）、S4d 级别 B 故障演练与降级容量（D1–D14 通过、对账 0 差异、D6 relay publish 超时修复；降级容量短矩阵如实记录）、S4e 最终故障演练报告 + 验收 + 清理收口（级别 C 本轮不纳入；云资源留用户控制台停止 / 释放）；SPEC v5.22）**；**范围冻结暂缓**——先收口遗留问题（系统性遗留审计未清零），冻结草案见 [ROADMAP](../ROADMAP.md)。版本变更逐条见 §8。
>
> **本文只回答「做什么、为什么、验收标准」。** 技术实现、实测读数与口径订正的依据见 [SPEC](specs/)；当前状态见 [ROADMAP](../ROADMAP.md)。

## 1. 产品概述

### 1.1 定位

**知策 QuantSage —— PIT 约束下的 AI 投研 Agent；P6 起扩展为多人机共享模拟金融市场。**

- 原有主线：多 Agent 并行取证、PIT 语义检索、结论可回测验证

- 把 MCP、金融新闻 RAG 与回测放在同一条链路上：检索结果带 `available_at`，回测按它设卡
- `available_at` PIT 约束：回测到第 T 天时，Agent 只能检索 `available_at <= T` 的新闻，在事件语料层约束前视偏差
- 核心证据：同一策略「允许未来信息 vs PIT 约束」各跑一次，量化两口径差异（PIT 约束使回测看不到当时还拿不到的信息；差异方向不预设，如实呈现）
- P6 扩展（S0–S1 已完成，S2 已完成：S2a / S2b / S2c / S2d / S2e）：多个真人与零 LLM 成本 AI 参与者进入同一全局模拟市场，共享订单簿、撮合与流动性，形成「策略研究 → 回测验证 → 共享市场交易 → 赛季结算 / 复盘排行」的业务闭环；技术规格见 [P6-Sm SPEC](specs/P6-Sm.md)

### 1.2 目标用户与核心场景

| 用户 | 诉求 |
|---|---|
| 面试官（demo 场景） | 10 分钟内看懂：Agent 能力、PIT 约束、回测严谨性、工程素养 |
| 你自己（简历素材） | 每个阶段留下可量化、可展示的证据 |
| 泛化用户（个人投资者/投研学习者） | 独立完成「写策略 → 回测 → 模拟 → 复盘」；P6 起可加入共享模拟市场，与 AI / 其他真人同场交易并参与赛季排行 |

| 场景 | 路径 | 出口 |
|---|---|---|
| A 问行情/查新闻 | 快路径：RAG 直通 | 流式回答 + 来源标注 |
| B 深度研究 | 深路径：并行取证 → 辩论 → 综合 → 风控 → HITL | 可分享研报页 |
| C 策略验证 | 写策略 → 回测 → 前视偏差对比 → 模拟盘 | 绩效报告 |
| D 共享市场交易（P6-Sm） | 登录 → 加入 8 周赛季 → 手工下单 / 绑定已回测日线策略 → 与 AI 同场交易 → 查看资产流水 / 排行 / 赛季报告 | 赛季结算报告 + 排行榜 + 跨赛季复盘 |

### 1.3 阶段总览

| 阶段 | 代号 | 重心 | 目标 | 出口标准（DoD） |
|---|---|---|---|---|
| 一 | P1-Tn | Test | 跑通 demo | 量化闭环 + Agent 闭环双通，简历可演示 |
| 二 | P2-Mn | MVP | 产品最小可行化 | 注册用户可独立完成「写策略→回测→模拟→复盘」 |
| 三 | P3-En | Enterprise | 引入企业级思维（不追求企业级规模） | 可靠性/风控/工程化达标，故障注入通过 |
| 四（可选） | P4-Sn | Scale | 单机工程化（S1–S9）+ 后续愿景 | S1–S9 有 before/after 证据；后续愿景仍不排期 |
| 六（新增） | P6-Sm | Shared Market | 多人机共享模拟金融市场 | S0 契约 / 金向量 → S1 本地正确性闭环 → S2 AI / 策略 / 赛季 → S3 单机 8C16G 独立 + 混合基准 → S4 两台 8C16G 双机 + 可选完整 DB HA → S5 长稳压测收口；每阶段有可验证证据，不夸大容量 / HA |

## 2. 功能清单

### 2.1 P1-Tn · 跑通 demo

> 目标：跑通「数据 → 策略 → 回测 → 结果」与「对话 → 工具 → 回答」两个最小闭环。

#### T1 地基

- uv 管理 Python 3.12，monorepo：`backend/` + `frontend/`
- Docker Compose：PostgreSQL 18、Redis、Qdrant
- 小石 CLI 装入独立 Python venv；MCP 以本地 stdio 接入
- 密钥只读 `.env`，不回显、不入库

**验收**：`docker compose up` 全绿；MCP 完成 initialize + tools/list + 一次有界认证查询。

#### T2 样例数据

- 小石 CLI 下载 3–5 个代表性标的日线历史（Parquet），DuckDB 直读
- 新闻事件样例数据（小批量），保留完整字段：`event_time` / `available_at` / `factor_scores` / `direction` / `stocks`

**验收**：DuckDB SQL 可查任意标的日线；事件样例 `available_at` 无空值且语义正确。

#### T3 Agent 对话

- FastAPI + LangGraph 单 Agent，模型用 `deepseek-flash` 快档
- 工具：行情查询（DuckDB）、新闻查询（小石 MCP）
- SSE 流式输出，前端可见中间工具调用步骤；Langfuse 记录完整 trace

**验收**：问「贵州茅台最近行情」，Agent 自主调工具并流式作答，Langfuse 有完整 trace。

#### T4 最小回测

- 事件驱动回测骨架：Bar 事件循环、简单撮合、手续费 + 滑点（可开关）
- 示例策略 ×2：①双均线；②事件驱动策略雏形（事件表规则过滤，不做语义检索）

**验收**：两个策略均可跑出完整结果；开关手续费/滑点结果有可见差异。

#### T5 分析输出

- 净值曲线、交易明细表、基础指标：总收益/年化/最大回撤/夏普/胜率
- 前视偏差对比：策略②在「允许未来信息」与「PIT 约束」下各跑一次

**验收**：对比报告能量化两口径差异（方向不预设）。

#### T6 极简前端

- Next.js 15：对话页（SSE 流式 + 工具步骤可视化）+ 回测结果页（TradingView Lightweight Charts + ECharts）
- 动手前先出 design brief（见第 5 节）

**验收**：浏览器内可完成一次对话和一次回测查看。

#### T7 示例策略教程

- 2 个示例策略的说明文档：策略逻辑、参数含义、结果解读

**验收**：新用户照文档可复现回测结果。

### 2.2 P2-Mn · MVP

> 目标：注册用户可独立完成「写策略 → 回测 → 模拟 → 复盘」。

#### M1 用户系统

- 注册/登录（邮箱+密码，JWT）；个人空间：会话历史、我的策略、我的回测
- 用户数据隔离；会话/策略/回测全量按用户归属过滤（P1 遗留阻塞项：会话列表无归属校验）
- 自选股 + 分组：加自选、分组管理、加自选以来涨幅

**验收**：注册→登录→各用户数据互不可见（含会话列表归属过滤）；刷新后会话可恢复；自选股增删分组后涨幅显示正确。

#### M2 数据层

- 行情扩到数据源覆盖的全市场日线；多周期以数据源实际覆盖为准
- 新闻日增量 ETL：每日定时拉取、去重（`content_hash`）、入库
- 92 天全量回填；长历史仅靠日增量积累（归档同受约 3 个月窗口限制，已证伪）
- 退市股覆盖确认（生存者偏差核实，§6 待确认③）
- 交易日历：ETL 与回测撮合依赖，来源以开源 A 股日历库为准并抽查核实
- 数据质量体检（脚本级）：缺失值 / 异常步长 / `available_at` 倒挂检测，日增量 ETL 的正确性护栏（完整版快照/看板留 P3-E3）

**验收**：ETL 连续运行 3 天无重复、无漏拉；全市场日线 DuckDB 秒级查询；注入脏数据时体检脚本报警。

#### M3 RAG 完整化

- 语料 ETL → BGE-M3 嵌入（批处理断点续跑）→ Qdrant 双索引（dense + sparse）
- 检索管线：元数据硬过滤（`available_at <= as_of` / 行业 / 标的 / 重要度）→ 并行稠密∥稀疏 → 服务端 RRF → rerank 精排 → top-3~5
- 分块：文档级 + 元数据 header 拼接；长文本才走 small-to-big
- 自建 200 条中文财经评测集，覆盖事实型/事件型/数值型/时间型/多跳型五类

**验收**：评测集 NDCG@10 达基线；`as_of` 参数下检索结果严格不含该时点之后的事件（PIT 单元测试）。

#### M4 策略工作台

- 在线编辑器（Monaco）+ Python 策略执行沙箱（子进程 + 资源配额）
- 参数配置；模板库（3–5 个内置策略）
- 策略代码前视泄漏静态检查（AST）：拦截 `shift(-n)` / `bfill` 等未来函数与未来索引，报错带行号——PIT 约束从数据层延伸到用户策略代码层

**验收**：用户可在线编写策略并成功回测，坏代码不会拖垮服务；注入含未来函数的策略被检查器拦截并提示行号。

#### M5 回测增强

- 批量回测（多策略/多标的）；网格参数优化；基准对比（沪深 300/中证 500）
- A 股交易规则内建：T+1、涨跌停（一字板不可成交）、ST 规则、最小手数、停牌不可成交、印花税；信号按 next_open 成交
- 过拟合检验最小集：Deflated Sharpe + 网格最优 vs 全网格分布可视化
- 因子分析最小套件：新闻信号因子的 IC / 分层收益 / 多空价差 tear sheet（复用回测引擎，轻量自研）

**验收**：参数网格任务跑通；策略曲线可与基准叠加对比；一字涨停日买单被拒；因子分析报告与 Deflated Sharpe 检验生成。

#### M6 模拟盘

- 纸上交易：模拟账户（初始资金）、按日线信号撮合、持仓/订单管理、每日结算
- 费用/滑点/结算模型：佣金、印花税、滑点与回测同口径，每日按收盘价结算净值
- 决策审批闸门：下单前展示即将执行的决策（标的/方向/数量/理由），确认后才成交

**验收**：策略信号 → 模拟成交 → 持仓变化，全链路可查；费用扣减与手工样例一致。

#### M7 绩效分析

- 研报页：可分享独立 URL；简单归因（行业/因子）；风险指标
- 决策记忆 + 到期结算反思：决策到期按真实价格结算收益与相对基准 alpha，反思摘要写回长期记忆（复用 checkpointer/Store）
- 证据追溯面板：研报结论 → 来源回链（`source` / `original_source` / `content_hash` / `available_at` 时间线）
- 研报导出（Markdown/PDF）+ 版本快照（快照 hash + 数据快照版本，同一时点重放结论一致）
- 研报页脚含免责声明：「研究用途，不构成投资建议」

**验收**：分享链接在未登录浏览器可打开完整研报；决策到期自动结算并生成反思；导出 PDF 含证据链；同一数据快照下重放结论一致。

#### M8 深度研报多 Agent

- 意图路由：快路径（RAG 直通）⇄ 深路径（多 Agent）
- 深路径拓扑：并行取证 fan-out（行情技术面/新闻事件/基本面/因子，节点内 try/except）→ 证据归并 → Bull⇄Bear 辩论（≤3 轮硬上限）→ 单点综合撰写 → 代码化风控闸门 → 超限时 interrupt() 人工审批
- 取证角色 A 股化：政策面（小石政策语料）；基本面角色改为「PIT 基本面事件」——解读带 `available_at` 的公告事件（财报/业绩预告等 announcement 语料），不引入无 PIT 语义的第二数据源
- Agent 执行过程可视化：阶段环、并行瀑布、节点耗时、token/成本（与 Langfuse trace 一致）
- 双档模型：取证/路由用 `deepseek-flash`，辩论/综合用 `deepseek-v4-pro`
- 决策数据带来源标注（`source` / `original_source` / `content_hash`），做进 UI

**验收**：完整研报生成；辩论严格 ≤3 轮；token 成本在预算内；拔掉任一数据源，系统降级而非崩溃；基本面结论均源自带 `available_at` 的公告事件；过程可视化与 Langfuse trace 一致。

#### M9 轻量教学

- 使用教程 + 示例策略文档 + 常见问题

**验收**：文档覆盖全部核心流程，新用户可独立走通。

#### M10 研究首页

- 大盘总览：指数行情、涨跌家数、涨跌停家数、成交额、行业/概念板块热力图（全部日线数据派生）
- 事件日历/快讯流：按日事件流，每条并列 `event_time` 与 `available_at`（PIT 语义展示位），重要度排序，来源标注可展开
- **事件详情（M10d）**：点开任一条快讯（或个股页事件时间线上的事件），右侧抽屉给出这一条的**完整证据链**——正文全文、原文外链、**每只标的的打标理由**、人物、方向与因子分解、以及**平台的修订史**（版本 / 修订时刻 / 是否被改过）。口径：**照原样显示**，空值给「—」不编造

**验收**：大盘总览与日线数据抽查一致；事件日历点击任意事件可见来源三元组与双时间戳；**M10d 的抽屉七组齐全、修订字段与库里逐字一致、`source_url` 为空时不出链接**。

### 2.3 P3-En · 企业级思维

> 目标：按企业级标准补工程化、风控与协作方式，不引入企业级规模（单机可跑）。

#### E1 架构分层

- 定向抽接缝（数据源访问、LLM 网关两个横切点——E4 故障注入的注入面），不做全量分层重构；异步回测任务队列（DB 任务表 + 进程内队列 + 单 worker，不引 Celery/Redis Streams）；API 版本化（`/api/v1`，P2 已落地）

**验收**：回测异步执行，前端通过轮询/SSE 获取结果。

#### E2 多用户治理

- RBAC 简版（admin/user；admin = 审计与配额视图 **+ 平台运维端点**（ETL 触发与状态），不做管理后台）；资源隔离（P2 已落地）；配额管理（**在飞任务数上限**、**每日 Agent 请求数上限**——口径订正见 SPEC §3.0）

**验收**：用户 A 无法访问用户 B 数据；超配额被拒并给出明确提示。

#### E3 数据工程

- 数据质量校验完整版（缺失/异常/`available_at` 倒挂检测 + 告警与看板——M2 脚本级体检的升级）；数据版本（**快照 = 清单归档**，回滚 = 按清单从本地内容寻址对象库重物化——行情分片是**按年 × 复权**，不借「按日分片」）；热点查询 Redis 缓存（**跨请求**；可降级：挂了绕行直读；**单次运行内的重复读走进程内记忆**，不进 Redis）
- 告警渠道 = 看板红灯 + **体检结果结构化落档**（`health_runs.jsonl`；§4 已明确不做 IM 推送）；数据覆盖/质量看板：**标的覆盖摘要 + 下钻**（全市场 5,798 只逐只铺开在看板上不成立）、更新时间、异常告警一览
- **源侧发布停滞告警**：量「源侧自己多久没动」，与「本地 vs 源侧」（X5）分开判——源侧冻结时旧口径看不出是谁的锅

**验收**：注入脏数据触发告警；可回滚到上一数据快照。

#### E4 可靠性 L0–L7

- L0 限流（进程内令牌桶）；L1 LiteLLM 网关（配额/fallback/429 切换）；L2 LangGraph RetryPolicy + TimeoutPolicy；L3 模型降级链（pro⇄flash）；L4 熔断器（进程内状态）；L5 降级（部分结果 + 明确告知）；L6 护栏（步数/token/时间/成本硬上限）；L7 幂等键
- 限流/熔断状态不依赖 Redis——关键路径不绑外部组件，Redis 仅承担可降级的缓存角色
- 重试与熔断共用统一 policy 对象（dataclass 级，共享状态与预算，不做插件框架）
- 故障注入双轨：pytest 确定性注入（进 CI）+ 手动演练脚本（真拔数据源/杀 LLM，日志留档作验收证据）

**验收**：故障注入测试全部通过（拔数据源/杀 LLM/触发限流/熔断后恢复）。

#### E5 风控

- 仓位限制、止损、集中度、回撤控制——全部纯代码实现，LLM 不可改写；挂 M6 模拟盘持仓与下单路径（与 M6 审批闸门叠加）

**验收**：越限策略被闸门拦截；拦截与放行均有决策日志可审计。

#### E6 组合

> ✂️ **已砍（2026-10-13 规划评估拍板）**：产品功能而非企业级思维，是排期最大的范围炸弹；P3 不做，留待 P3 之后独立评估。E5 风控改挂模拟盘持仓后完整成立。

- ~~多策略组合、资金分配、再平衡~~

**验收**：~~组合净值 vs 单策略对比可展示。~~

#### E7 工程化

- 策略版本管理（DB 内版本记录 + diff 查看 + 可回滚，非真 Git 仓库）；CI/CD（GitHub Actions）；pytest 覆盖率门槛；后端 lint（ruff）；结构化日志 + 监控；决策审计日志（与 E5 共用一张表）
- 供应链审计进 CI：pip-audit / npm audit
- 实验可复现：每次回测绑定配置 + 数据快照版本（**随机种子已订正删除**：回测引擎纯确定性，全仓唯一随机数是重试抖动，不影响结果）
- Langfuse 可观测：每条 trace 记全模型+版本+prompt hash+工具序列+token 成本+延迟+用户
- 评估 CI gate：确定性断言（PIT 单测/覆盖率）进 CI；评测集的 **NDCG@10 读数不进 CI**（需真 Qdrant 索引 + BGE-M3 与真实 `data/`，GitHub runner 结构不可达）——进 CI 的是**指标公式与离线管线用例**，读数沿 `build_rag_eval.py` 手动轨；LLM-as-judge（DeepEval/RAGAS）手动触发（workflow_dispatch），不进每次 push

**验收**：CI 含确定性 eval gate（LLM-judge 手动档）；pytest 全绿且覆盖率达标；Langfuse 可回溯任意一次历史请求。

#### E8 安全

- 加固清单（库直用形态，2026-10-13 修订）：Postgres checkpointer（P2 已落地）；checkpoint 系列包显式 pin；JWT 过期/刷新策略；CORS 与安全响应头；依赖审计（pip-audit/npm audit，落地在 E7 CI）
- 注入防护；对外 MCP Server（FastMCP：暴露「新闻 PIT 检索」工具，自定返回上限）

**验收**：Claude Desktop 能调我们的 MCP 完成一次 PIT 检索；安全清单逐项核验。

#### E9 企业级文档

- 架构设计文档、风控专题、代码评审记录、事故复盘模板

**验收**：文档与实现一致，可直接作为简历/面试素材引用。

### 2.4 P4-Sn · 单机工程化与愿景

#### P4-Sn 单机工程化（S1–S6）

**定位**：本轮 S1–S6 不是“真实流量触发”的后续愿景，而是用 P4-S0 基线数据做一次单机工程化演练：先修瓶颈、再补可靠性、最后验证多进程。完成后对外只能说“**经过压测与故障演练验证的单机工程化方案**”，不得写“生产级高可用/SLA/多 AZ”。

**S1–S6**（技术规格见 [P4-Sn SPEC](specs/P4-Sn.md)；交付读数与验收证据见 [ROADMAP](../ROADMAP.md)）：

| 工作包 | 内容 | 验收口径 |
|---|---|---|
| S1 | `/events` 有界查询结果缓存 + 查询边界（默认窗口 + limit + `truncated`） | c=50 p95 <500ms、吞吐 ≥150 req/s；不静默改变“全部事件”语义 |
| S2 | 队列 v2：`SKIP LOCKED` + 租约/心跳 + 有限次重排 + 结果幂等；Worker 单实例 | kill -9 后 60s 内重排；max_attempts=2；0 重复结果 |
| S3 | 单 RAG 推理进程 + 有界队列/超时/并发闸门；交互降级 RRF、研究有界排队 | 10 并发 rerank p95 ≤5s 或快速降级；0 MPS 崩溃；降级可见 |
| S4 | Docker/DuckDB/Redis/PG 资源上限；进程启停/健康检查 | 5–10min soak 无 OOM；上限生效；swap 不增长 |
| S5（条件） | 2 API Worker + 共享限流 + Prometheus 多进程 + 优雅停机 + DB 进度 | 单 worker 未达标且双 worker 收益覆盖成本才 Go；限额 5 仍只放行 5 |
| S6 | 压测复验、故障演练、备份恢复、文档收口 | 每项 before/after；故障逐项通过；空环境可恢复 |

**非目标**：Redis Streams 全量改造、**多进程** Worker 池扩容、K8s、Qdrant 集群、多机 HA、Vault、Kafka/Celery、把 agent/backtest/report 拆成独立 HTTP 服务。（P4-S7 的单进程内多协程见 [P4-Sn SPEC](specs/P4-Sn.md) §8；P4-S8 的监控/缓存见 §9；P4-S9 的数据层缓存见 §10。）

#### P4-S7 / P4-S8 / P4-S9 承压、可观测性与数据层

**定位**：S1–S6 之后的纯数字迭代，仍是单机、演练、非 HA。**S7 为 RAG SLO（合批经门禁否决）+ worker 池**；缓存命中率/冷查询与监控告警/备份定时整块归 **S8**；数据层热点优化为 **S9**；角色拆分等顺延 **P4-S10 及以后**。

| 工作包 | 内容 | 验收口径 | 预估 |
|---|---|---|---|
| P4-S7 | RAG 分级/SLO（合批门禁未过，按 A 不做）；task worker 单进程内按 kind 池化（3+1+1） | worker 池使 20 回测 queue p95 相对 S6 明显下降；bars 不回归；20/20 done | 4–5 天 |
| P4-S8 | 缓存命中率/冷查询；Prometheus + Alertmanager + 9 条告警；备份 launchd | L1/L2/合计命中率可算；5 组指标 scrape 一次一值；告警 firing→resolved 可演练；备份年龄可读 | 3.5–4.5 天 |
| P4-S9 | 数据层热点缓存：ST 名单、全市场等权日表、窗口指纹；`BT_DATA_CACHE_ENABLED` 回滚 | 20 回测 queue p95 ≤1s；bars 不回归；metrics/digest 逐键相等 | 2–3.5 天 |

技术规格见 [P4-Sn SPEC](specs/P4-Sn.md) §8/§9/§10（v3.13）；交付读数与验收证据见 [ROADMAP](../ROADMAP.md)。

#### P4-Sn 后续愿景（仍不排期、不写规格）

- **平台化**：多租户 SaaS、高可用
- **规模化**：分布式回测、弹性计算
- **市场**：多市场多资产、实时数据流、低延迟模拟
- **运营**：运营后台、订阅付费、内容管理
- **生态**：策略市场、竞赛、排行榜、社区
- **风控合规**：审计、SLA、灾备、安全认证

触发条件（满足任一才启动后续愿景）：出现真实多用户流量 / 商业化诉求 / 团队扩张。**本轮 S1–S9 是能力演练，不改变这条触发条件。** 角色拆分等原「P4-S8」事项顺延为 **P4-S10 及以后**。


### 2.5 P6-Sm · 多人机共享模拟金融市场

> 状态：**S0 契约与金向量与 S1 单市场正确性闭环已完成（S1a–S1e）；S2 已完成（S2a 多交易日推进 + 赛季结算 + 绩效 + 多赛季隔离、S2b AI Runner + 动态人群配置、S2c Surveillance 扩展 + 准入前约束 + 暂停恢复、S2d 已回测日线策略 `pre_open` 决策运行器、S2e AI 校准 + 前端完善 + S2 验收）；S3 已完成：S3a 基准工具与测量契约、S3b 云 8C16G 单机场景 1 独立基准（微基准 / 恢复 / 准入 / 清算 / E2E AI / 真人 / WS / kill-leader / 30 分钟长稳；调优与全档位对账 0 差异）、S3c 同机现有 QuantSage CPU-only 栈混合负载场景 2（固定背景基线 + 快速矩阵 + 30 分钟混合长稳；全档对账 0 差异）、S3d 容量定档（独立 C_order 600 / C_settle 151.78 / 推荐 110 AI；混合 C_order 300 / C_settle 61.16 / 默认推荐 55 AI；SLO 数值不变 + 适用口径）已完成，**S4 已完成（S4a 多实例控制面与角色租约、S4b outbox + NATS 扇出 + WS 多实例、S4c 双机部署 + LB 接入、S4d 级别 B 故障演练与降级容量、S4e 最终报告 / 验收 / 清理收口；级别 C 本轮不纳入）**（2026-12-24 立项；技术规格见 [P6-Sm SPEC](specs/P6-Sm.md) v5.22；S0 金向量 73 条，S1b 状态机扩展至 77 条；Go 服务、`market` schema、真 PG 准入 / 引擎恢复 / 清算 / 对账 / 调整 / 基础监控、复用现有会话的登录鉴权、REST / WebSocket / 赛季骨架、`/market` 最小交易终端、本地多进程故障演练、跨日 `NEW_DAY` / T+1 解锁 / `next-day` / 日终 `turnover`·`win_rate`·`sharpe` / `settle` 不可变报告 + 排行榜快照 + 规范 JSON hash / `archive` / 多赛季同 shard 隔离 / 可选压缩时钟、AI 六风格 × 五身份规则包 / 做市 / 确定性种子 / 动态人群边界注资与退休 / 公开数据隔离 / `market-core ai` 角色、准入前硬约束 `REJECT_RISK_LIMIT` / 扩展告警（持仓占比 / 参与率 / 订单频率）/ `pause_on_breach` 自动暂停 / 暂停恢复 API / `market-core surveillance` 角色均已落地；S4a 多实例控制面与角色租约：`00007_market_s4_roles.sql` `role_leases`、Controller / AI / Surveillance / Strategy / Reconciler 租约选主、Settler 分 shard 租约 + 事务内 fencing、`openPool` 启动重试、API DB 不可用 503 `DB_UNAVAILABLE`、`on_demand` / `startup` 在途清算不误报、对账 break 自动暂停 + `MARKET_PAUSED` 系统审计、管理员只读 `role-leases` 端点）；S4b 事务 outbox + NATS 扇出 + WS 多实例：迁移 `00008_market_s4_outbox.sql`（`outbox_events` / `ws_channel_state` / `ws_messages` / `ws_channel_interests`）、业务事务 outbox、共享 `wsstate`、`market-core relay` + NATS JetStream stream `MARKET_WS`、API NATS 模式（`MARKET_NATS_URL` / durable consumer / interest 心跳 / `initializing` 缓冲 / `PUSH_UNAVAILABLE`）、`market-bench load ws` 重连 / 跨实例参数与 `reconnect` 统计、NATS 镜像 pin digest。S4c 双机部署 + LB 接入已完成：SPEC §5.15（Node A PG 单主 / NATS / Redis 私网监听；两节点 API·WS NATS 模式、Engine 每节点 2 候选、动态 shard 租约 Settler、Controller / AI / Surveillance / Strategy / Reconciler / Relay 候选；阿里云传统型 CLB 公网 HTTP → 双后端 8090、健康检查 `/readyz`、WebSocket；端口最小暴露；云机 `/opt/quantsage/s4/` 与 0600 env、密钥不入库；`market/scripts/drill/s4/` 部署 / 启停 / 冒烟 / 备份 / 环境采集脚本；云上冒烟经 CLB HTTP 3,625/0 error、WS delta 2,117/0 resync、两节点均服务、engine 4 shard leader、close / settle 幂等、`summarize --reconcile` 0 breaks、backup 5,197,131B 校验、环境基线；联调修复健康检查 HEAD 兼容与 reconciler 长间隔租约心跳）。S4d 级别 B 故障演练与降级容量完成：`drill.py` / `node/ops.sh` / `s4ctl.sh reseed`；D1–D4 / D5a / D6–D11 / D13 / D14 全部 PASS 且对账 0 breaks（D1 RTO 12,456 ms、D3 10,763 ms、D4 10,946 ms、D5a 停 PG 13,140 ms + restore 455 ms、D6 重跑 13,031 ms、D8 10,903 ms；D2 歧义提交重试同 order_id、D9 自动暂停 + rebuild/resume、D10 LB 摘除 + WS 重连 + 私有状态、D11 越权拒绝 + adjustment 审计、D13 结算失败不置 settled + 重试一次 + 幂等、D14 AI 拒单 / 告警 / 暂停 + human 同规则）；D6 首次暴露 relay JetStream publish 无超时卡死 → 2s 超时 + `TestRelayPublishTimeoutRecoversAfterStalledNATS` 并重跑通过；降级容量（Node B 市场角色停止，Node A 承接）rate-100/200/300 + ws-500x5 + settle-cancel30 SLO pass，human-c10/c25 SLO fail 如实记录（不宣称容量不减）；证据 `baseline/s4d-20261226T163647Z/`。**前置**：不要求 P5 全部完成，先完成 P5 必要基础能力——Go 基础服务、鉴权（复用用户 / JWT / 角色）、数据库迁移、基础可观测性、可靠事件处理（outbox / 重试 / 幂等；NATS 可单节点起步）。

**定位与业务闭环**：在现有研究、回测、策略版本、个人模拟盘之上，新增**多人机共享模拟市场**：多个真人用户与零 LLM 成本的 AI 参与者进入同一个模拟 A 股市场，共享订单簿、撮合与流动性，交易行为相互影响；用户从「研究策略 → 回测验证 → 进入共享市场交易 → 赛季结算 / 复盘排行」完成闭环。这是模拟市场，不是实盘，不接真实资金，不构成投资建议。

**已拍板的核心口径（2026-12-24 十项）**：

| # | 决策 | 需求要点 |
|---|---|---|
| 1 | P5 依赖 | 不要求 P5 全部完成；先完成 P5 必要基础能力（Go 基础服务、鉴权、数据库迁移、基础可观测性、可靠事件处理）即可启动 P6 |
| 2 | 赛季制 | 固定赛季，首期 **8 周**；允许中途加入，按实际入市时间计算收益，区分**绝对收益**与**归一化收益**；每赛季独立 `market_id`、账户初始资金与交易记录；赛季结束冻结交易、生成结算报告与排行榜；下一赛季重新初始化；保留历史支持跨赛季分析 |
| 3 | 资金口径 | 真人统一初始资金 **100 万模拟资金**；AI 按市场身份分资金档（散户 / 机构 / 基金 / 资本玩家等），S2 结合流通盘、成交量与参与率建模校准；**不允许 AI 仅凭资金规模无限影响市场价格** |
| 4 | 首版策略接入 | 仅支持真人手工下单 + 绑定**已完成回测验证**的日线策略（校验回测记录匹配策略版本且报告有效；有任务记录时任务须完成）；策略按交易日历约定决策时点（S0 冻结：盘前 `pre_open`，用截至前一交易日收盘的 PIT 日线）生成信号，进入统一订单提交流程；**不支持**盘中实时策略 SDK、用户自定义实时回调、任意代码执行 |
| 5 | 验证环境分级 | 先在本地完成单机故障恢复与多进程测试；再租 **2 台 8C16G 云服务器**做双机部署与故障演练；完整数据库 HA / 仲裁按需增加第三节点或托管 PostgreSQL HA；所有性能 / HA 报告记录实际机器数量、节点角色、网络环境、数据库部署方式与故障场景；**双机应用部署不等于完整高可用** |
| 6 | 混合负载验证 | 开发与功能演示允许同机部署；性能测试必须至少覆盖「共享市场独立运行」与「共享市场 + 现有 QuantSage RAG / 回测 / 任务执行混合负载」两组；条件允许再做服务拆分部署测试 |
| 7 | AI 展示与访问 | AI 默认数量不提前固定，由 S3 容量测试决定；展示统一为「AI 身份·风格」（如「AI 散户·保守型」「AI 机构·趋势型」「AI 基金·稳健型」「AI 资本玩家·激进型」）；全部明确为模拟参与者、不伪装真人；**首版行情与市场数据仅登录用户可见**，匿名观察者暂缓 |
| 8 | 高波动 AI 与统一规则 | 允许激进型、投机型和资本玩家等高波动 AI；所有 AI 必须遵循统一规则：禁止自成交（S0 冻结处置：撤被动方剩余并释放，主动方继续）、单笔订单与累计持仓上限、单标的成交参与率上限、监控撤单率与异常交易行为、禁止虚假申报 / 对倒；所有订单走与真人一致的风控、准入与撮合；AI 差异只体现在策略与风险偏好，无交易系统特权 |
| 9 | 单全局市场 | 首版采用单一全局市场，所有真人与 AI 共享同一市场订单簿和流动性；数据库保留 `market_id`、领域模型支持未来独立市场，但首版**不实现**多房间管理、跨房间迁移与房间级运营 |
| 10 | 账本纠错 | 管理员**不得直接修改**用户余额、持仓数量或历史成交记录；纠错只能通过追加式账本调整分录，记录调整对象 / 账户、金额、原因、操作人 / 时间、关联订单 / 成交 / 异常事件、调整前后余额与审计；首版管理员发起 + 系统校验后执行，保留审批扩展；投影异常优先从原始流水 / 事件日志重建，不覆盖历史 |

**功能需求**：

| 模块 | 需求 | 优先级 | 阶段 |
|---|---|---|---|
| 市场与赛季 | 全局市场生命周期（草稿 → 盘前 → 交易 → 冻结 → 结算 → 归档）、8 周赛季、交易日历与压缩交易时钟、历史只读保留、新赛季新 `market_id` | 必做 | S1 骨架 / S2 完整 |
| 账户与资金 | 真人 / AI / 系统账户；加入赛季（允许中途加入、按入市日计收益）；真人 100 万；AI 身份资金档；资产流水 | 必做 | S1 |
| 订单生命周期 | 限价 / 市价、DAY / IOC、状态机、幂等防重复、准入校验 / 风控、冻结、撤单、过期 | 必做 | S1 |
| 撮合与 A 股规则 | 连续交易价格优先时间优先、开盘 / 收盘集合竞价、整手、涨跌停、停牌、自成交防范、T+1、费率；模拟日线由成交生成 | 必做 | S1 |
| 清结算 / 账本 / 对账 / 纠错 | 复式记账、可用 / 冻结 / 锁定、预留、成交清算、费用户 / 发行户、FIFO 批次、日终全量对账、I1–I14、投影重建、追加式调整请求 + 审计；管理员无直接改数通道 | 必做 | S1 基础 / S5 完善 |
| AI 参与者 | 风格 × 身份两维标签与「AI 身份·风格」展示、规则 / 种子随机 / 做市、零 LLM、默认数量 S3 定、资金档 / 参与率 S2 校准、行为监控与统一约束 | 必做 | S2 |
| 策略接入 | 仅已回测验证日线策略绑定；按交易日历约定决策时点生成信号；统一订单流程；不做盘中实时 SDK / 回调 / 任意代码 | 必做（首版简化） | S2 |
| 绩效与排行 | 绝对 / 归一化收益、净值曲线、回撤 / 夏普 / 胜率 / 换手 / 费用；真人 / AI 分组榜单（样本不足标识）；赛季结算报告；跨赛季分析；与回测对比 | 必做 | S2 |
| 实时推送与访问 | WebSocket 登录后才能订阅行情 / 私有订单 / 账户；快照 + 增量 + `seq` 补齐；首版无匿名行情 | 必做 | S1/S2 |
| 管理后台与监控 | 开闭市、暂停、停牌、赛季冻结 / 结算、AI 数量（无写死默认）、对账、调整请求、投影重建、行为监控、审计；监控指标与告警 | 必做 | S1/S2 |
| 分级 HA 与故障恢复 | 本地单机故障恢复 + 多进程（S1）；两台 8C16G 云服务器双机部署 + 故障演练（S4）；可选第三节点 / 托管 PG 完整 DB HA；报告如实记录环境 | 必做（分级） | S1 / S4 |
| 容量与基准 | S3 单机 8C16G 独立运行 + 与现有 RAG / 回测 / 任务混合负载两组基准；1h 长稳；容量定档与 AI 默认数量推导；不预设房间人数 / 固定 AI 数量 | 必做 | S3 / S5 |
| 未来扩展（不做） | 多房间管理 / 迁移 / 房间级运营、盘中实时策略 SDK、匿名观察者、做空 / 两融 / 公司行为 / GTC/冰山单、LLM AI | 可延 / 本期不做 | 后续 |

**收益口径（已冻结）**：

- **绝对收益**：`(期末权益 − 入市初始资金) / 入市初始资金`，自实际入市日起算，不做年化 / 不外推；同时展示金额。
- **归一化收益**：以入市日净值为 1，按日时间加权收益率复利，再按 `active_days`（实际参与交易日）折算到 `season_days`（赛季总交易日）：`(∏(1 + r_t)) ^ (season_days / active_days) − 1`；同时展示实际累计收益与 `active_days`；**S0 冻结**样本不足判据：`active_days < 5` 或 `active_days × 10 < season_days`（严格低于赛季交易日 10%）标记 `sample_sufficient = false`，单列 / 不参与正式排名。排行榜默认按归一化收益展示并同时展示绝对收益与风险指标；样本不足者单列；基准指数对比本期不做。

**验收标准**：

1. **正确性**：S1 起随机并发 / 幂等 / 调整 / 恢复测试后对账 0 差异（I1–I14）；无超卖、无重复成交 / 清算、无负余额；管理员无直接改数通道。
2. **业务闭环**：登录用户完成「回测已验证策略 → 加入 8 周赛季 → 手工 / 策略交易 → 资产流水 → 绝对 / 归一化排行 → 赛季结算报告 / 跨赛季分析」；赛季结束冻结、结算、新赛季初始化。
3. **AI 合规**：展示「AI 身份·风格」且明确为模拟参与者；AI 与真人同路径 / 同风控 / 同费率；自成交 / 虚假申报 / 对倒被禁止；参与率 / 持仓 / 撤单率 / 异常行为可监控告警 / 暂停；AI 成本近零（无 LLM）。
4. **容量**：S3 在一台 8C16G Linux 云主机上给出独立运行与混合负载两组可复现读数、饱和点、安全容量与 AI 默认数量推荐；S3 前不固定默认 AI 数量。
5. **HA 口径**：S4 在两台 8C16G 云服务器完成双机部署与故障演练并如实记录环境；完整 DB HA 如未做（级别 C）不得写成「完整高可用」。
6. **证据**：每阶段输出验收记录；S3 基准报告、S4 故障演练报告、对账不变量清单与 ADR 可支撑面试深挖。

## 3. 非功能需求（NFR）

| 维度 | 要求 | 落地阶段 |
|---|---|---|
| 性能 | 快路径 p95 ≤ 2s；深路径端到端：冷启动首问 ≤ 60s、预热 ≤ 30s；检索（召回+融合）p95 ≤ 500ms；含精排的检索链路中位 ≤ 3s、p95 ≤ 5s（无 GPU 单机、MPS 精排，不含 LLM 生成）；1 年日线单策略回测 ≤ 10s；SSE 首 token ≤ 2s。S1–S9 另验：`/events` 默认窗口 + `limit` + `truncated`；交互 RAG 过载快速降级 RRF；精排 SLO 分「降级/不降级」两口径。交付读数见 [ROADMAP](../ROADMAP.md) | P1 起持续；S1–S9 已交付 |
| 可靠性 | 降级优先于失败：任何单一数据源/模型故障不导致整体崩溃 | P1 起，P3 达标 |
| 安全 | 遵循 CLAUDE.md 安全红线；外部数据一律视为不可信 | 全程 |
| 可观测 | 每条 trace 记全：模型+版本+prompt hash+工具序列+token 成本+延迟+用户 | P1 接入，P3 达标 |
| 成本 | 双档模型策略；上下文预算管理器（步数/token/时间/成本硬上限） | P2 引入，P3 达标 |
| 合规 | 风控规则只进 Git 走 PR，LLM 不可动态改写 | P2 引入，P3 达标 |
| 部署 | P1–P3 单机 Docker Compose 一键起；本轮单机多进程（API×2 条件启用 + 单 RAG 进程），非多机 HA/SLA | P1 起；S1–S9 已交付 |
| 可验证性 | S1–S9 每项改造有 before/after 压测证据；未达标如实记录，不把“单机演练”写成“生产级高可用” | S1–S9 已交付 |
| 共享市场正确性 | 复式记账 / 预留 / T+1 / 无超卖 / 无重复成交与清算；I1–I14 对账 0 差异；管理员只能追加调整分录 + 审计，投影异常优先从原始流水 / 事件日志重建 | P6-Sm S1 起，S5 收口 |
| 共享市场赛季与收益 | 固定 8 周赛季；中途加入按实际入市时间计算绝对收益与归一化收益；赛季结束冻结、结算报告 / 排行榜不可变、新赛季新 `market_id`、历史只读可跨赛季分析 | P6-Sm S2 |
| 共享市场性能 | S3 单机 8C16G 必测「独立运行」与「与现有 QuantSage RAG / 回测 / 任务执行混合负载」两组；SLO 由 S3 实测校准；不预设参与人数 / 固定 AI 数量 | P6-Sm S3 |
| 共享市场可用性 | 本地单机故障恢复 + 多进程（S1）→ 两台 8C16G 云服务器双机部署与故障演练（S4）→ 可选第三节点 / 托管 PostgreSQL 完整 DB HA；所有报告记录机器数量 / 角色 / 网络 / DB 部署 / 故障场景，不将双机应用部署写成完整 HA | P6-Sm S1 / S4 |
| 共享市场安全与公平 | 首版行情与市场数据仅登录用户；AI 同路径 / 同风控 / 同费率 / 无系统特权；禁自成交 / 虚假申报 / 对倒；单笔 / 累计持仓 / 参与率 / 撤单率 / 异常监控；公开标识「AI 身份·风格」 | P6-Sm S1 / S2 |
| 共享市场可观测 | 订单 / 撮合 / 清算 / 对账 / lease / 队列 / WS / AI 行为指标与告警；管理审计只追加；调整请求保存前后余额 | P6-Sm S1–S5 |

## 4. 明确不做

| 不做 | 理由 |
|---|---|
| GraphRAG | 朴素 RAG 在金融叙事摘要上更优；新闻是流不是库 |
| A2A | 单体进程内无跨运行时需求 |
| langgraph-supervisor | 已停止维护 |
| 教学平台功能（课程/认证/导师/就业对接） | 产品定位是 AI 投研 Agent，非学习平台 |
| 社区/策略分享 | 挪入 P4 愿景 |
| 常开多 Agent 循环 | 简单问题零增益、3.7 倍成本 |
| 真实行情实时接入 / 实盘低延迟交易 | 数据源是事件/日线级；P6-Sm 是**模拟市场**（压缩交易时钟 + 模拟成交），不接真实券商 / 真实逐笔行情；定位为投研与模拟训练，不是实盘交易执行 |
| 第二数据源（akshare 三表/龙虎榜等） | 无 PIT 语义，引入会破坏 PIT 约束；基本面改由 announcement 公告语料承载 |
| 实盘/券商接入、多市场多资产 | 定位投研非交易执行；A 股单市场足够讲清 PIT |
| 多通道 IM 推送（企微/飞书/邮件等） | 维护成本高，与 PIT 投研叙事无关 |
| 移动端 App | 响应式 Web 足够 |
| P6-Sm：LLM 驱动的 AI 参与者 / 盘中实时策略 SDK / 用户回调 / 任意代码执行 | AI 零 LLM 成本、规则 + 种子随机；首版策略仅日线且已回测验证，避免同时承担策略实时执行与撮合两套复杂度 |
| P6-Sm：多房间管理 / 跨房间迁移 / 房间级运营 | 首版单一全局市场共享流动性；只保留 `market_id` 模型与表结构能力 |
| P6-Sm：匿名观察者访问行情 / 市场数据 | 首版行情与市场数据仅登录用户可见；匿名开放后续单独评审 |
| P6-Sm：管理员直接改余额 / 持仓 / 历史成交 | 资金账本必须可追溯可验证；只允许追加调整分录 + 审计；投影异常优先从原始流水 / 事件日志重建 |
| P6-Sm：做空 / 两融 / 期权期货 / 分红送转等公司行为 / GTC / 冰山单 | 首版聚焦撮合、账本、清结算、对账与赛季闭环；高级订单与公司行为后续评估 |
| P6-Sm：K8s / Kafka / 商业级 SLA / 把双机应用部署称完整 HA | 按预算分级验证（本地 → 两台 8C16G → 可选第三节点 / 托管 PG HA）；如实记录环境与降级容量 |

## 5. 设计规范

- T6 前端动手前先出 design brief（视觉方向、配色、字体、组件基调），评审后再写页面
- 参考 taste-skill；图表遵守 dataviz skill
- 品牌：QuantSage 知策；候选方向：暗色专业终端风 / 机构研报编辑风
- 硬性要求：来源标注（`source` / `original_source` / `content_hash`）必须可见；回测指标卡片不与研报页混排

## 6. 风险与待确认

| 风险 | 影响 | 应对 |
|---|---|---|
| 数据源归档回溯不可用 | 长历史语料缺失 | 在线单次 92 天、历史窗口约 3 个月；归档同样只保留 news 3 个月（announcement 24 个月），长历史只能靠日增量积累 |
| Mac 无 GPU，BGE-M3 嵌入慢 | 全量嵌入小时级一次性成本 | 批处理 + 断点续跑 |
| LangGraph CVE 利用链 | 生产环境 RCE | 按安全红线逐项加固，E8 验收签字 |
| 指数行情/行业字段覆盖未验证 | M5 基准对比、M10 板块热力图依赖 | M2 验证小石覆盖；缺则基准用全市场等权代理、热力图用事件 `industries` 聚合，口径如实标注 |
| 校招时间线紧 | 项目做不完 | DoD 达成优先于功能完整 |
| P6-Sm 混合负载资源竞争 | 现有 RAG / 回测与共享市场同机争 CPU / 内存 / DB IO，SLO 退化或被误判 | S3 必测独立 + 混合两组（CPU-only RAG 不沿用 Mac MPS 读数）；按余量定档，条件允许做服务拆分测试；报告写清环境 |
| P6-Sm AI 资金 / 行为失真 | 少数 AI 凭资金规模或规则漏洞主导价格 / 制造虚假信号 | S2 按流通盘 / 成交量 / 参与率校准资金档；统一规则 + 自成交防范 + 持仓 / 参与率 / 撤单率 / 异常监控 + 审计；默认数量由 S3 定 |
| P6-Sm 容量无依据或双机被误写为完整 HA | 面试 / 评审被追问即破功 | S3 实测拐点 + 公式推导；S4 报告分级（双机应用 vs 级别 C DB HA）并记录机器数量 / 角色 / 网络 / DB 部署 / 故障场景 |
| P6-Sm 赛季中途加入排行不公 | 晚加入者与全程参与者直接比绝对收益失衡 | 同时展示绝对收益与归一化收益（§2.5 口径），标注 `active_days` / `sample_sufficient`；默认排序 S0 冻结 |
| P6-Sm 管理员直接改数 / 投影错误用调整掩盖 | 制造第二个无法解释的错误、审计断裂 | 无直接改数通道；投影异常从原始流水 / 事件日志重建；经济错账走调整请求 + 前后余额 + 审计；审批扩展预留 |
| P6-Sm 策略回测与共享市场成交差异 | 用户误以为回测收益与共享市场一致 | PRD 明确回测是理想化模型，共享市场有订单簿冲击 / 流动性约束；首版策略只做日线 + 统一准入，文档如实说明 |

**待确认问题**（P1 内逐一验证）：

- ① 归档目录可用性 → **T2 已证伪**：归档入口同样受约 3 个月窗口限制（见 §6 风险表首行），长历史只能靠日增量积累
- ② 行情多周期覆盖范围 → **未做**：P2 数据层只落 `cn-daily` 日线；多周期未纳入 P2/P3 范围，需要时单独立项。
- ③ 退市股覆盖情况 → **M2c 已核实**：全期 226 只停止交易标的；语料窗口内 5 候选 / 2 确证 / 3 待解释（详见 P2 SPEC §3 M2c）。
- ④ ~~deepseek-flash 上下文与工具调用能力~~ → **T3 已验证**：模型经 LiteLLM 调通，工具选择准确（一次提问自主连调 4 个工具、参数无误）；**但带 reasoning token**（实测单轮 101~804），会拉长首 token 延迟并计入成本，时延与预算须按此预期。

## 7. 里程碑

> 口径：AI 辅助编程 + 单人全职；兼职按投入比例折算。

| 里程碑 | 内容 | 冲刺 | 稳健 |
|---|---|---|---|
| M-P1 | 双闭环 demo（T1–T7） | 2 周 | 3 周 |
| M-P2 | 完整 MVP（M1–M10） | 6 周 | 8 周 |
| M-P3 | 企业级达标（E1–E5、E7–E9；E6 已砍） | 2 周 | 4 周 |
| P4-Sn（新增） | 单机工程化（S1–S6；S5 条件项，6–9 天） | 1.5 周 | 2 周 |
| P4-S7（新增） | 单机承压（RAG SLO + worker 池） | 4–5 天 | 1–1.5 周 |
| P4-S8（新增） | 可观测性与缓存 | 3.5–4.5 天 | 1 周 |
| P4-S9（新增） | 数据层热点优化 | 2–3.5 天 | 1 周 |
| P6-Sm S0（新增，已完成） | 契约与金向量（SPEC v5.1、73 条金向量、seam / 骨架） | 3–5 天 | 1 周 |
| P6-Sm S1（已完成，2026-12-24） | 单市场正确性闭环（本地 + 单机故障恢复 / 多进程） | 15–20 天 | 3–4 周 |
| P6-Sm S2 | AI、策略接入、赛季结算与监控 | 10–14 天 | 2–3 周 |
| P6-Sm S3 | 单机 8C16G 基准与容量定档（独立 + 混合负载） | 5–8 天 | 1–2 周 |
| P6-Sm S4 | 两台 8C16G 双机部署与故障演练（可选级别 C 完整 DB HA） | 12–18 天 | 2.5–4 周 |
| P6-Sm S5 | 压力长稳、可观测与收口 | 7–10 天 | 1.5–2 周 |
| 合计（P1–P3） | | 10 周 | 15 周 |
| 合计（P6-Sm S0–S5，粗略） | 单人 + AI 辅助；视云资源与级别 C 是否开展 | 约 8–11 周 | 约 11–16 周 |

## 8. 变更记录

| 日期 | 版本 | 变更 |
|---|---|---|
| 2026-12-27 | v0.43 | **P6-Sm S4e 报告 / 验收 / 清理收口完成，S4 全部完成（S4a–S4e；级别 C 本轮不纳入）**：用户 2026-12-27 确认 S4e 草案（按草案确认，清理临时库，停角色 / 容器）；SPEC v5.22 新增 §5.17；私有 `P6-S4-故障演练报告.md`（按 `market/docs/report-template.md`：环境口径 2 台 8C16G + 传统型 CLB、PG 单主 Node A、NATS / Redis 单节点；S4c 冒烟 SLO；降级容量 7 档 SLO；D1–D4 / D5a / D6–D11 / D13 / D14 矩阵 + D12 引用；D6 首次失败 `unpublished=577` 与 2 s publish timeout 修复 / 重跑；级别 C 单列本轮未开展；明确双机应用层 ≠ 完整 HA、不宣称 DB 自动切换 / RPO 0 / 容量不减）与 `P6-S4-验收.md`（DoD 逐项核对、用户确认、未闭环项、清理与费用）；清理：47 `qs_market_bench_*` + 3 `qs_restore_s4d_*` 临时库删除（保留 `quantsage` / `quantsage_market` / `postgres`）、两节点 20 个角色停止（无 `market-core` 残留）、Node A `quantsage-market-s4` 三容器 `docker compose stop`（Exited 0，数据保留）、Node A app 栈保持停止、本地 tmp 清理（`baseline/` 保留）、证据 `baseline/s4e-cleanup-20261226T171216Z/`；云资源 ECS + CLB 留用户控制台停止 / 释放，估算约 39 元（以控制台账单为准）；SPEC v5.22 / PRD v0.43 / ROADMAP / CLAUDE.md / `market/README.md` / `market/scripts/README.md` / `market/scripts/drill/s4/README.md` 同步；S5 待启动。 |
| 2026-12-27 | v0.42 | **P6-Sm S4d 级别 B 故障演练与降级容量完成（S4 进行中；S4a–S4d 已完成，S4e 待启动）**：用户确认 S4d 草案；SPEC v5.21 新增 §5.16；实现 `drill.py` / `node/ops.sh` / `s4ctl.sh reseed`；每项 fresh seed 独立库 + RTO/RPO + 对账 0 breaks 硬门禁；D1–D14 全 PASS（D1 engine leader kill RTO 12,456 ms、D2 提交后杀 API + 丢弃响应重试 replayed 同 order、D3 SIGSTOP/SIGCONT fencing 10,763 ms、D4 settler kill 接管 10,946 ms、D5a 单主 PG 停启 13,140 ms / 503 DB_UNAVAILABLE / restore 455 ms / 真实不宣称自动切换或 DB RPO 0、D6 NATS 停启交易继续 + 推送补发、D7 Redis 无热路径影响、D8 controller kill 日终幂等 10,903 ms、D9 投影注入自动暂停 + 审计 + rebuild/resume、D10 API kill + CLB 摘除 + WS 重连 + 私有状态、D11 越权 / 直改拒绝 + adjustment 审计、D13 结算失败不置 settled + 重建后一次成功 + 幂等 + 历史只读、D14 AI 拒单 192 / 告警 280 / 2 AI 账户暂停 + human 同规则拒绝）；D6 首次失败暴露 relay `PublishMsg` 无超时卡死 → 2s publish timeout + 回归测试 + 重跑通过（首次失败与重跑均保留）；降级容量（Node B 角色停止，Node A 单节点 + 11 AI）rate-100/200/300 + ws-500x5 + settle-cancel30 SLO pass，human-c10/c25 SLO fail 如实记录；不把双机应用部署 / 演练 / 降级容量写成完整 HA 或容量不减；真 PG + 真 NATS 全量 / `-race` 通过；不包含 S4e 最终报告 / 收口 / 清理、级别 C、场景 3、前端。 |
| 2026-12-26 | v0.41 | **P6-Sm S4c 双机部署 + LB / VIP 接入完成（S4 进行中；S4a / S4b / S4c 已完成，S4d–S4e 待启动）**：用户确认 S4c 草案；SPEC v5.20 新增 §5.15——级别 B 应用层双机拓扑（PG 单主 / NATS / Redis 单节点在 Node A，两节点 API·WS NATS 模式 / Engine 每节点 2 候选 / 动态 shard 租约 Settler / Controller·AI·Surveillance·Strategy·Reconciler·Relay 候选）；阿里云托管 ALB/CLB HTTP → 两节点私网 `:8090`、健康检查 `/readyz`、WebSocket；端口最小暴露（5543 / 4222 仅 Node B + Node A 本机；8090 仅 LB 来源 / 同 VPC；公网不暴露）；云机目录 `/opt/quantsage/s4/`、0600 `s4.env`（密钥云机生成、不入库不回显）、PG 既有角色口令不轮换；角色进程级 env / 池上限（每节点 ≤108 连接）；复用既有 `market-bench seed` 临时库（smoke 结算后 S4d 前重新 seed）；`market/scripts/drill/s4/` 脚本（`s4ctl.sh` / `node/roles.sh` / `node/smoke.py` / `node/backup.sh` / `node/restore.sh` / `node/collect_env.sh` / `node/compose.s4.yml` / `node/env.template` / `README.md`）；Engine leader 从 `engine-status.shards`、单例角色与动态 settler 从 `role-leases` 核对；云上实际部署 + CLB 冒烟通过（两节点直连与经 CLB `/readyz` 200；http 3,625/0 error、ws delta 2,117/resync 0、指标增量 node-a 1,817 / node-b 1,814；engine 4 shard leader、pending 0；close / settle 幂等；`summarize --reconcile` 0 breaks；backup 5,197,131B schema v8 校验；Node A app 栈停止并记录；环境基线 `baseline/s4c-env-20261226T152215Z/`）；联调修复 API `/healthz` `/readyz` 兼容 HEAD、reconciler 长间隔（30s > TTL 10s）保持租约心跳、`bootstrap` 原子替换二进制；真 PG + 真 NATS 全量 / `-race` 通过；不包含 S4d 故障演练、S4e 报告、级别 C、场景 3、前端部署。 |
| 2026-12-26 | v0.40 | **P6-Sm S4b 完成（S4 进行中，S4a 已完成，S4c–S4e 待启动）**：用户确认 S4b 设计 D1–D6（方案 A：业务事务 outbox + 单 relay 生产者 + NATS JetStream + `ws_messages` 持久历史 + 控制请求快照 / 重放；`MARKET_NATS_URL` 可选开关、本地模式保留；outbox 写入点 + 5s 安全 sweep；不改前端与 WS payload；`nats.go` 依赖 + 本地 NATS JetStream 验证；重放 / 重连 / 故障语义）；迁移 `00008_market_s4_outbox.sql`（4 表）；业务 outbox 写入（引擎 / 准入 / 撤单 / 清算 / 生命周期 / 账户 / 调整 / 重建）；共享 `wsstate`；`market-core relay`（`role_leases` ws_relay 单 leader、JetStream `MARKET_WS`、per-channel seq、`ws_messages` 发布 outbox / 历史、`prepare` / `resync` 控制请求、换主 `resync_all`）；API NATS 模式（durable consumer、interest 心跳、`initializing` 缓冲 / seq 去重、`PUSH_UNAVAILABLE`）；`market-bench load ws --reconnect-every --resume-last-seq --reconnect-base-url` 与 `reconnect` 统计；`docker-compose.s0.yml` NATS 镜像 pin digest；真 PG + 真 NATS 全量 / `-race` 通过；SPEC v5.19。 |
| 2026-12-26 | v0.39 | **P6-Sm S4a 完成（S4 进行中，S4b–S4e 待启动）**：S4 规划与 D1–D7 确认（两台 8C16G 云主机就绪、级别 C 本轮不纳入、阿里云托管 LB、PG 单主留 Node A）；迁移 `00007_market_s4_roles.sql`（`role_leases`）；Controller / AI / Surveillance / Strategy / Reconciler 租约选主；Settler 分 shard 租约 + 事务内 fencing（保序防重）；`openPool` 启动重试（`MARKET_ROLE_LEASE_TTL_MS` 默认 10000）；API DB 不可用 503 `DB_UNAVAILABLE`（含鉴权 / WS）与 `market_http_db_unavailable_total`；D9 对账 break 自动暂停（`MARKET_PAUSED` 系统审计）+ `on_demand` / `startup` 在途清算不误报；`GET /api/v1/admin/market/role-leases`；真 PG 多进程 / 接管 / `-race` 通过；SPEC v5.18。 |
| 2026-12-26 | v0.38 | **P6-Sm S3d 容量定档完成，S3 全部完成（S4 待启动）**：用户确认容量配置 / SLO 修订 / 推荐配置版本；独立场景 `C_order=600` / `C_settle=151.78` / human c25 / `N_ai_max=192.58` → `s3-standalone-v1` 110 AI（11×10，0.571）；混合场景 `C_order=300` / `C_settle=61.16` / human c10 / `N_ai_max=84.61` → 默认推荐 `s3-same-host-v1` 55 AI（11×5，0.650）；SLO 数值阈值不变 + 适用口径（WS 目标负载、混合 CPU 无 20% 余量、内存 WAL 磁盘、RTO、背景传输错误单列）；`ai_constraints_v1` 参数不改、不写死产品默认；S3d 补充诊断全档对账 0 差异；SPEC v5.17。 |
| 2026-12-26 | v0.37 | **P6-Sm S3c 混合场景完成（S3 进行中，S3d 待启动）**：同一台 8C16G + 同 PG 实例分库；现有 QuantSage CPU-only 栈（API 1 worker + RAG 真模型 + Qdrant 全量事件索引 + 回测 worker；不启动前端）；固定背景单独 host CPU avg 97.2%（RAG 690%）；混合快速矩阵：rate r360 已 fail（engine 572.6 ms / cancel 546.4 ms）→ C_order <360 命令/s，r600/r800 8.3/12.6 s；settlement cancel30 fail（settle p95 4.88 s、74.9 trades/s，-50.7%）；human c25 严格 pass 但无 20% 余量、c50 fail；E2E AI 5 档全 pass 但 Runner cycles 降 25–67%；30 分钟混合长稳 human c25 全 SLO pass / 0 error / 31,128 trades 全 settled / 对账 0 差异；全档对账 0 差异；SPEC v5.16。 |
| 2026-12-26 | v0.36 | **P6-Sm S3c 混合场景进行中（v5.15 执行约定已确认）**：同一台 8C16G 云机 + 同 PG 实例分库（app 库 `quantsage` + 每档市场基准库）；现有 QuantSage CPU-only 栈（API 1 worker + RAG 真模型 + Qdrant 全量事件索引 + 回测任务 worker；不启动前端）；固定背景负载（RAG rerank c1 50 篇 / embed c1 / `ma_cross` 回测在飞 ≤1 / API 读 20 VU）；混合矩阵（rate r360/r600/r800、human c25/c50、cancel30、e2e-ai 100–800 + s30、30 分钟长稳、仅背景基线）；新增 `background_load.py` / `mixed_monitor.py` 并扩展 `run_matrix.py`；无产品代码 / 依赖 / 缺省值改动；最终容量定档与 `ai_population_config` 推荐留 S3d（用户确认）。 |
| 2026-12-26 | v0.35 | **P6-Sm S3b 场景 1 完成（S3 进行中，S3c–S3d 待启动）**：单台 8C16G 阿里云主机独立基准（4 shard × 4 engine + shard 亲和 settler）；`C_order≈600` 命令/s、`C_intake≈1,210` req/s（分散）/845 req/s（同账户）、`C_settle≈152` trades/s（安全档 60%）；真人闭环安全档 c25；30 分钟长稳全 SLO pass / 对账 0 差异；同 leader 重启 ≈229ms / 新 leader 接管 ≈10.03s；已知限制（WS 500/1000×10 频道 fanout、AI Runner 单进程有效周期、auction O(N) 扫描）；SPEC v5.14。 |
| 2026-12-26 | v0.34 | **P6-Sm S3a 完成（S3 进行中，S3b–S3d 待启动）**：基准工具 `market/cmd/market-bench`（`seed` / `load http` / `load ws` / `micro` / `replay` / `monitor` / `summarize` / `cleanup`）+ `market/scripts/bench/run_smoke.sh` 本地冒烟（对账 0 差异；非容量结论）；SPEC v5.12（§7.5 基准工具与测量契约、§9.1.3 S3 切片进展）。 |
| 2026-12-24 | v0.33 | **P6-Sm S2e 完成，S2 全部完成（S3 待启动）**：AI 参数冻结 `ai_constraints_v1`（4 场景确定性校准矩阵 + 冻结样例 + 校准报告；单 AI 资金 top1 17.44%、最大偏离 340 bps、平均价差 101–112 bps、零业务拒单、告警 30、对账 0 差异；不设默认 AI 数量 / 不声称容量定档）；`GET me/strategy-bindings`、排行榜 `owner_type` 过滤、归档赛季报告可读、回测摘要 / 详情补 `strategy_id` / `strategy_version`；前端 `/market` 工作台（交易终端 + 日 K 线 / 净值曲线与表格孪生、排行榜、赛季报告、历史赛季、策略绑定 + 回测并排对比、参与者）；Playwright 真生产构建 25/25 断言通过 + 0 console/page error；SPEC v5.11。 |
| 2026-12-24 | v0.32 | **P6-Sm S2d 完成（S2 进行中，S2e 待做）**：迁移 `00006_market_s2d.sql`（`strategy_runs` 按绑定 / 交易日唯一、信号映射结果与失败记录）；Python 内部端点 `POST /internal/market/strategy-decision`（`MARKET_INTERNAL_TOKEN` / 回环限制；历史 PIT 日线 `< anchor_date` qfq 缩放对齐前收 + 市场模拟日线 `< decision_date` 合并 / lookback；沙箱 `kind="signals"` 状态化回放仅取最后一根信号；静态检查 / 参数归一 / 沙箱错误信封）；Go `StrategyRunner` + `market-core strategy` 角色（`opening_auction` / `continuous` 首个可交易阶段每日每绑定一次、`strategy_runs` claim 幂等与陈旧重claim；版本参数叠加绑定参数；标的来自回测 `request.symbol`；BUY 按 `min(可用现金, 权益/N)` 整手 + `BuyReserveCents` 约束、限价 IOC 涨停价；SELL 只卖可卖批次（T+1）、限价 IOC 跌停价；订单 `origin=strategy` 落 `strategy_id / strategy_version / backtest_run_id`；业务拒绝记 `rejected_count`；失败隔离不阻塞手工 / 他人；版本撤销不再触发）；真实 PG + Python 测试 + 角色子进程 + `-race` 通过；SPEC v5.10。 |
| 2026-12-24 | v0.31 | **P6-Sm S2c 完成（S2 进行中，S2d–S2e 待做）**：迁移 `00005_market_s2c.sql`（`surveillance_daily.max_symbol_position_ratio`）；市场规则 `risk_limits`（`default` / `by_risk_tier`）与 `surveillance`（阈值 + `pause_on_breach`），AI 账户与 `ai_participants.config` 取更严格值（全参与者同规则、无特权）；准入前硬约束（单笔金额 / 数量、买单后累计持仓 / 流通盘、当日累计成交参与率）→ `REJECT_RISK_LIMIT` + `RISK_REJECT` detail + `RISK_LIMIT_REJECT` 告警（`action_taken=reject`），只读校验不写账本 / 预留；`Surveillance` 扩展 `POSITION_LIMIT` / `PARTICIPATION_LIMIT` / `ORDER_RATE` 告警、告警去重、`action_taken` 支持 `warn` / `pause`、`pause_on_breach` 自动暂停 + 审计；`PauseAccount` / `ResumeAccount` + HTTP `surveillance/{account_id}/pause|resume`（`frozen` / AI `paused`、撤销未成交、保留持仓资金、幂等、`retired` 409、审计 `ACCOUNT_PAUSED` / `ACCOUNT_RESUMED`）；`market-core surveillance` 周期角色；D14 注入测试 / HTTP / 角色子进程 / 真 PG 与 `-race` 通过；SPEC v5.9。 |
| 2026-12-24 | v0.30 | **P6-Sm S2b 完成（S2 进行中，S2c–S2e 待做）**：迁移 `00004_market_s2b.sql`（`ai_population_config.applied_version/applied_at`、`ai_runner_state`）；新增 `market/internal/ai` 纯 Go 规则包（六风格 × 五身份、指标、确定性 SHA-256 种子 + splitmix64、做市双边报价 / 库存偏斜 / 撤单替换、`s2b-baseline` 基线配置、零 LLM / 无 DB / 无网络 import 测试）；`GET/PUT .../ai-population`（版本乐观锁 409 `AI_POPULATION_CONFLICT`、审计）与 `GET .../ai-participants`（管理员，含 seed / config）；`OpenMarket` / `AdvanceTradingDay` 边界生效（`genesis_funding` 注资、做市商 `initial_allocation` 初始库存与批次、退休保留资金持仓并撤未成交、编号稳定、审计）；`AIPublicView` 公开数据隔离；`AIRunner` + `market-core ai` 角色（`continuous` 阶段、`decision_seq` 持久化、确定性 `client_order_id`、统一准入 / 费率 / 清算）；测试覆盖确定性重放、30 组合法意图、做市报价 / 库存 / 撤单、信息隔离、边界注资与退休、AI 成交对账、角色进程重启幂等与 `-race`；SPEC v5.8。 |
| 2026-12-24 | v0.29 | **P6-Sm S2a 完成（S2 进行中，S2b–S2e 待做）**：迁移 `00003_market_s2a.sql`（引擎日志 / 快照 / 租约复合键、`markets.phase_started_at`、`position_lots.unlocked_qty`、`trades.sell_realized_pnl`、`NEW_DAY` 命令）；引擎 `NEW_DAY` 跨日重置 / 快照只含当日订单；`AdvanceTradingDay` + `POST .../markets/{id}/next-day`（次日前收 / 涨跌停、T+1 解锁 `unlock_t1`、幂等重放）；日终冻结 `turnover`（成交额）/ `win_rate`（卖出实现盈亏）/ `sharpe`（日净值收益）口径并写入；`POST .../settle`（`season_close` 赛季专项对账、不可变报告 + `LeaderboardSnapshot` + 规范 JSON `report_hash`、幂等、失败 409 `SEASON_SETTLEMENT_FAILED` 不置 settled）；`POST .../archive`；已结算 / 已归档榜单读快照、`me/seasons` 增 `settlement_id`、已结算 / 已归档拒绝调整；Controller 可选 `rules.clock` 压缩时钟；多赛季同 `shard_id` 隔离；SPEC v5.7。 |
| 2026-12-24 | v0.28 | **P6-Sm S1e 完成，S1 全部完成（S2 待启动）**：`market-core` 本地多进程角色（`api` / `engine` / `settler` / `controller` / `reconciler`）与日终收盘拆分（请求 → 引擎 / 清算 drain → controller 幂等定稿 / 崩溃恢复；API 远程等待 controller）；`Migrate` advisory lock 修复多角色并发启动；前端新增 `/market` 最小交易终端（赛季 / 加入 / 账户摘要 / 标的 / 订单簿 / 成交 / 委托 / 撤单 / 持仓 / 订单 / 成交明细 / 资金流水，WebSocket + 轮询兜底，CSP 8090 放行）；真 PG 多进程故障演练（5 进程、SIGKILL engine / settler / API 恢复与远程收盘对账 0 差异、`-race` 通过）；Playwright 真实浏览器完成加入 / 买入 / 撤单 / 卖出 / 费用 / 持仓 / 流水 / 账户核对；S1 验收记录输出至私有文档；SPEC v5.6。 |
| 2026-12-24 | v0.27 | **P6-Sm S1d API / 鉴权 / WS / 赛季骨架完成**：`market/internal/httpapi` 落地登录鉴权（复用 `qs_session` JWT / `public.users.token_version` / `role`、403/404 口径）、§6.2 全部登录用户端点与 §6.4 S1d 管理端点（创建 / 开盘 / 阶段 / 暂停恢复 / 日终收盘与冻结字段、停牌、调整请求、投影重建、对账、监控、引擎状态）、WebSocket 快照 + 单调 seq + 增量 / `resync_required` / 慢消费者 desync、基础可观测（request_id / JSON 日志 / CORS / 健康检查 / `/metrics`）；`market/internal/marketpg` 增加赛季骨架读写模型与 `LocalWorker`；真 PG HTTP seam 测试覆盖未登录 401、越权 404、同键同体 200 / 异体 409、调整审计、费用示例 15,003,750 分、日终收盘对账与 WS 快照增量；SPEC v5.5；S1e 最小前端 + 本地多进程故障恢复待做。 |
| 2026-12-24 | v0.26 | **P6-Sm S1c 持久化与引擎恢复完成**：`market` schema 完整迁移（00001/00002 + 内嵌 goose 兼容执行器）与 `market/internal/marketpg`（PG 准入 / 撤单事务、EngineHost 命令队列 / journal / 快照 / lease fencing / 恢复、幂等 Settler、Reconciler I1–I14、调整请求 / 投影重建 / 审计、基础 Surveillance）；真 PG 集成测试覆盖同键并发、撤单成交竞争、重复清算、lease fencing、SIGKILL 子进程恢复、破坏投影重建与 320 并发随机订单全量对账 0 差异；SPEC v5.4；S1d 起待做。 |
| 2026-12-24 | v0.25 | **P6-Sm S1b 撮合内核与确定性引擎完成**：新增 `market/internal/engine`（价格时间优先连续订单簿、开盘 / 收盘集合竞价、`cancel_passive` 自成交防范、市价转 IOC、停牌 / 恢复 / 日终过期、日志 seq / 快照 / `state_hash` / 重放、同进程账本预留 / 清算集成）；状态机新增 4 条合法转移（金向量 73→77）；明确订单级累计费用与卖单费用兜底、集合竞价算法与阶段规则（SPEC v5.3）；12,000+ 随机命令 I1–I14 检查与最终对账 0 差异；S1c 起待做。 |
| 2026-12-24 | v0.24 | **P6-Sm S1 启动，S1a 领域内核完成**：`market/internal/domain` 实现并验证费用 / 涨跌停 / 整手 / T+1 / 状态机 / 收益 / AI 标签 / 复式账本 / 预留 / 批次 / FIFO 结算 / T+1 解锁 / 追加调整；Go 对拍 73 条 S0 金向量通过；新增幂等 / T+1 / FIFO / 调整回滚 / 1000 步随机不变量测试；SPEC v5.2。S1b–S1e 待做。 |
| 2026-12-24 | v0.23 | **P6-Sm S0 完成**：确认 S0 冻结项（归一化样本阈值 `active_days < 5` 或 `< 赛季交易日 10%`；默认排行按归一化收益并展示风险指标、样本不足单列、基准对比本期不做；策略回测验证判定与 `pre_open` 决策时点；自成交 `cancel_passive`；未知板别 / 无前收 fail closed；8 周赛季 / 标的池配置规则）；金向量 73 条、Go / 迁移 / compose / CI / 报告模板骨架与 I1–I14 seam 映射落地（详见 [P6-Sm SPEC](specs/P6-Sm.md) v5.1）；S1 待启动。 |
| 2026-12-24 | v0.22 | **P6-Sm 多人机共享模拟金融市场立项 + S0 进入**：新增 §2.5（十项拍板、功能需求、赛季与绝对 / 归一化收益口径、验收标准）；更新定位 / 场景 / 阶段总览、NFR、不做清单、风险与里程碑；新建 [P6-Sm SPEC](specs/P6-Sm.md) v5.0（契约已冻结，S0 金向量 / seam / 环境骨架进行中）；前置 P5 必要基础能力（Go 基础服务 / 鉴权 / 迁移 / 基础可观测 / 可靠事件处理），不要求 P5 全部完成；交付仍按功能 ID 逐阶段验收。 |
| 2026-10-30 | v0.21 | **配额准入改槽位 + 范围冻结暂缓**：在飞任务配额由「advisory lock + `count(*)`」改为 `tasks.quota_slot`（`0..limit-1`）+ 部分唯一索引（随机起点环扫、撞槽重试；终态自动释放）；429 契约与 `QUOTA_ACTIVE_TASKS` 语义不变。20 并发 mixed：配额 1000 提交 p50 **3.2s → 1.1s**、配额 3 **4.9s → 2.1s**；真库并发恰好放行 limit。原计划的范围冻结**暂缓生效**（先收口遗留问题），草案保留在 ROADMAP。 |
| 2026-10-30 | v0.20 | **范围冻结 + 提交锁优化**：功能与架构范围冻结（允许缺陷修复/安全/依赖/文档；不允许新功能、技术栈替换、架构重构；解冻条件见 ROADMAP）。任务提交配额路径由阻塞 advisory lock 改为 `pg_try_advisory_xact_lock` + 归还连接再退避（2s 预算，兜底阻塞），配额语义不变；同一 mixed 负载 DB 执行 **14.22s → 0.30s**、>50ms 慢查询 **18 → 0**、池等待均值 **45.5 → 30.5ms**，submit p50 3.43→3.10s / p95 4.39→5.14s（同量级）。S8 补测（资源/真实 Agent/RAG 质量/DB 内部/数字闸门/报告一致性）与数据基线见 ROADMAP 与 `BASELINE-FROZEN-20261030.md`。 |
| 2026-10-30 | v0.19 | **P4-S8 可观测性与缓存交付**：`/metrics` 新增队列 p95、PG 连接、宿主内存/swap、备份年龄（2 worker 下每指标一条值）；缓存 L1/L2/合计命中率可算（验收 L1 385 / L2 13 / miss 2，合计 **99.5%**），`qs:cache_hit_ratio:5m` 记录规则；冷查询 39.97 req/s 不新增限流；`monitoring` profile（Prometheus :9092 + Alertmanager :9093，默认不启动）+ 6 条规则 + 本地 `alert_hook`，RAG 过载 / PG 105 连接 / 旧备份三条真实告警 firing→resolved；备份 launchd 每日 03:30 并 kickstart（年龄 432s）。修复 RAG `/metrics` 配 token 后 401、Prometheus 缺 alerting 目标。详见 [P4-Sn SPEC](specs/P4-Sn.md) §9（v3.13）。 |
| 2026-10-30 | v0.18 | **P4-S7 与 P4-S9 交付**：S7 worker 池 3+1+1 queue p95 1,312ms（S6 2,423ms）、bars 1,583/236ms；RAG 合批门禁未过，按 A 不做。S9 数据层缓存（ST 名单/全市场等权日表/窗口指纹 + `BT_DATA_CACHE_ENABLED` + `progress+finish` 合并）后 queue p95 **503ms**、run p50 86ms、bars **1,660/240ms**，metrics/digest 逐键相等；S7 的 ≤1s 复验成立。P4-S8 规格已定，待执行；角色拆分等顺延 P4-S10 及以后。详见 [P4-Sn SPEC](specs/P4-Sn.md) §8/§9/§10（v3.11）。 |
| 2026-10-29 | v0.17 | **P4-S7 / P4-S8 规格已定（待执行）**：S7 只含 RAG 跨请求合批 + 分级 SLO、task worker 单进程内按 kind 池化（5–7 天）；缓存命中率/冷查询与监控告警/备份定时整块归 P4-S8（3.5–4.5 天）；角色拆分等顺延 P4-S9 及以后。详见 [P4-Sn SPEC](specs/P4-Sn.md) §8/§9（v3.8）。 |
| 2026-10-29 | v0.16 | **P4-Sn 单机工程化（S1–S6）交付**：S6 复验 2w bars 1,710 req/s / p95 280ms、health 11,599；8 行故障演练通过；备份 4.6GB / 恢复 36.3s；`/health/ready` 启动态、LLM 超时 2×60s、RAG rerank c10 2.97s 等边界如实记录。对外口径固定为“经过压测与故障演练验证的单机工程化方案，不是生产级高可用/SLA”。 |
| 2026-10-27 | v0.15 | **P4-Sn 单机工程化（S1–S6）立项**：定位为能力演练（非真实流量/非 HA）；`/events` 默认窗口 + `limit` + `truncated`；队列有限次重排（`max_attempts=2`）；单 RAG 进程 + 过载降级；S5 双 worker 条件启用。详见 [P4-Sn SPEC](specs/P4-Sn.md)。 |
| 2026-10-21 | v0.14 | **文档收口**：变更记录压缩为一行一条、抬头版本注记移入本表；§6 待确认②③按 P2 交付状态订正。不改需求。 |
| 2026-10-16 | v0.13 | **E3 三处口径订正**：快照 = 清单归档、按 sha 重物化；Redis 收益方向改「跨请求」并分层；「结构化日志」落成 `health_runs.jsonl`。看板收窄为摘要 + 下钻，新增 X7 源侧停滞告警。详见 [P3 SPEC §4.0](specs/P3-En.md#40-与-prd-假设的核对订正)。 |
| 2026-10-16 | v0.12 | **E2 两处订正**：配额改「在飞任务数上限」与「每日 Agent 请求数上限」；admin 用途加平台运维端点（ETL 两端点归 admin）。详见 [P3 SPEC §3.0](specs/P3-En.md#30-与-prd-假设的核对订正)。 |
| 2026-10-15 | v0.11 | **E7 两处订正**：评测集 NDCG@10 读数不进 CI（runner 不可达）；实验可复现去掉随机种子，改「配置 + 数据快照版本」。详见 [P3 SPEC §7.0](specs/P3-En.md#70-与-prd-假设的核对订正)。 |
| 2026-10-13 | v0.10 | **P3 规划拍板**：四处裁剪（E1 定向接缝 / E4 进程内 / E7 确定性 gate / E8 库直用加固）；E6 组合砍掉后置；E7 补供应链审计与后端 lint。 |
| 2026-10-13 | v0.9 | **M10 增事件详情（M10d）**：完整证据链抽屉（正文 / 外链 / 打标理由 / 人物 / 因子分解 / 修订史），照原样显示、空值不编。 |
| 2026-10-11 | v0.8 | **深路径端到端 NFR 按 M8b 实测订正**：冷启动首问 ≤60s、预热 ≤30s（原 15s 结构上守不住，主要是检索精排与模型无关）。 |
| 2026-10-08 | v0.7 | **检索延迟口径拆分**：召回+融合 p95 ≤500ms；含精排的链路中位 ≤3s、p95 ≤5s（M3 实测，无 GPU 单机）。详见 [P2 SPEC §4](specs/P2-Mn.md#4-m3-rag-完整化)。 |
| 2026-10-06 | v0.6 | **P2 功能扩容**：M1–M9 增 15 项 + 新开 M10；数据源边界定案（不引第二数据源，基本面走 announcement 语料）；排期上调。 |
| 2026-10-06 | v0.5 | **P1 收尾回填**：状态改「已通过」；§6 ①证伪（归档同受 3 个月限制）、②③转 M2。 |
| 2026-10-06 | v0.4 | **措辞校正**：「量化虚高幅度」改「量化两口径差异（方向不预设）」——T5 实测非 PIT 未高于 PIT，旧措辞与事实相反。 |
| 2026-10-04 | v0.3 | **定稿**：阶段框架 P1-Tn / P2-Mn / P3-En / P4-Sn；关键决策（Qdrant、砍教学平台、P1 双闭环、P4 仅愿景）。 |
