# 项目结构

> **本文只管一件事：目录与模块职责。** 端点、参数与表结构见 [SPEC](specs/)，架构理由与运行时拓扑见[企业级架构设计](enterprise/architecture.md)，功能验收见 [PRD](PRD.md)。
>
> 这棵树是**导航辅助**，漂移率全仓库最高——放在门面之外，读者按需查。与本文件同步的责任方是**结构与路由的改动**，不是每次功能交付。

```
QuantSage/
├── backend/                      # FastAPI + LangGraph
│   ├── app/
│   │   ├── agent/                # 快路径：ReAct 图、工具白名单、prompt、历史回合合并、请求上下文（5a）
│   │   │   └── deep/             # 深路径：路由 / 五角色取证 / 归并 / 辩论 / 综合 / 风控闸门 / 预算
│   │   ├── api/                  # 17 个挂路由的模块：auth · chat · backtest · watchlist · market · events
│   │   │                         #   strategies · optimize · factor · paper · reports · research · etl · tasks
│   │   │                         #   · admin（E2b）· data（E3 体检/快照）· capabilities（5b 静态能力卡）
│   │   │                         #   （idempotency / limits / sse 是共用件，不挂路由）
│   │   ├── backtest/             # 引擎、PIT 闸门、撮合、成本、指标、报告、A 股规则、批量、过拟合
│   │   ├── strategy/             # 用户策略沙箱、前视静态检查（R0–R5）、模板库、版本（5d）
│   │   ├── factor/               # 因子面板与分析（独立于回测引擎的数据管道）
│   │   ├── paper/                # 模拟盘：账户 / 撮合 / 回放 / 决策六态 / 风控四闸门与审计（E5）
│   │   │                         #   + Agent 下单提案（5a：只创建待审批决策）
│   │   ├── report/               # 研报容器：组装 / claim 闸门 / Markdown / PDF / 深研报 / 深研报评测（5c）
│   │   ├── memory/               # 决策记忆：到期结算、教训、跨账户聚合（LangGraph Store）
│   │   ├── rag/                  # 嵌入 / 检索 / PIT 硬过滤 / 重排 / 离线评测 / 零命中一轮纠错（5b）
│   │   │                         #   + 独立推理服务（S3：service/remote/clients/protocols/metrics）
│   │   ├── etl/                  # 调度器与日增量通道（两条：事件语料、行情按需刷新；只在后台主实例启动）；归档 / 物化 / 落库
│   │   ├── tasks/                # 异步任务：执行体（backtest/grid/batch）+ 单进程内 worker 池取件 + 后台主实例锁
│   │   │                         #   + 进度总线与事件流（断线重连）、进程内协作式中止
│   │   │                         #   + S5：逐格进度落 tasks.progress.cells，非 master 的 SSE 每 1s 轮询补齐
│   │   ├── data/                 # DuckDB 客户端（S4：每连接 threads/memory_limit/temp + 进程闸门）
│   │   │                         #   + 交易日历、行情刷新、小石 CLI/MCP 装配、数据体检/落档、
│   │   │                         #     快照/回滚、热点缓存（E3）
│   │   ├── mcp/                  # 对外 MCP Server（E8b）：把 PIT 语料检索亮给外部 AI 客户端
│   │   └── core/                 # 配置、checkpointer、LLM/Langfuse、日志脱敏与 JSON 日志
│   │                             #   + 鉴权/会话/配额/安全头/注入边界、metrics/observability（E7e）
│   │                             #   + S5：共享限流 coord（redis-coord + Lua）、Prometheus 多进程聚合
│   ├── scripts/                  # 下载、建库、回测与走查取证脚本（含 check_docs.py、check_coverage.py、build_deep_eval.py）
│   │                             #   + S6：drill_s6.py（cache/PG/Qdrant/LLM/磁盘只读演练）
│   └── tests/                    # 离线 + tests/integration
├── frontend/                     # Next.js 15（App Router）
│   ├── app/                      # 18 条路由：
│   │   │                         #   / 研究首页 · /stocks 标的浏览 · /stocks/[symbol] 个股页
│   │   │                         #   /chat 对话 · /backtest 回测 · /strategies 工作台
│   │   │                         #   /optimize 网格 · /factor 因子 · /paper 模拟盘
│   │   │                         #   /research 深研入口 · /research/[id] 研报 · /research/runs/[id] 运行页
│   │   │                         #   /space 个人空间 · /admin 管理视图（E2b）· /login · /register
│   │   │                         #   /r/[token] 公开分享页 · /print/[id] 打印页
│   │   └── (app)/                # 受保护路由组（登录守卫与页头都挂在这一层）
│   ├── components/               # admin · agent-run · auth · backtest · chat · events · factor · home
│   │                             #   optimize · paper · research · space · stocks · strategies · tasks · ui
│   └── lib/                      # SSE（POST/GET 两条）、图表主题与手势、对话状态机、分页、格式化
│                                 #   + 任务轮询与网格事件流的纯函数视图模型
│                                 #   （纯函数 + 单测；组件本身不做单测，靠走查脚本）
├── scripts/                      # 跨端运维脚本：dev.sh 一键起停；prod.sh 生产形态（S4：
│                                 #   前端 build+start、15s drain、日志轮转；委派 dev.sh）
│                                 #   + S6：backup.sh / restore.sh（Python 实现）、install_backup_job.sh
│                                 #   + S8：alert_hook.py（Alertmanager 本地接收端）；dev.sh monitoring 子命令
├── docs/
│   ├── PRD.md                    # 需求与验收
│   ├── PROJECT_STRUCTURE.md      # 本文（结构导航）
│   ├── specs/                    # 技术规格（逐阶段滚动：P1-Tn.md · P2-Mn.md · P3-En.md · P4-Sn.md · P6-Sm.md）
│   ├── tutorials/                # 使用教程与示例策略教程
│   └── images/                   # README 用截图（由 frontend/scripts/capture-*.mjs 生成）
├── .mcp.json.example             # MCP 客户端配置模板（本地 .mcp.json 是绝对路径，不入库）
├── docker/postgres/init/
├── docker/prometheus/            # S8：prometheus.yml + rules（9 条告警 / 1 条记录规则 / promtool 测试）
├── docker/alertmanager/          # S8：告警路由到宿主 alert_hook
└── docker-compose.yml            # 默认基础设施 + observability（Langfuse）+ monitoring（S8）profile
```

**P6-Sm 增补（S0 与 S1 已完成；S2 已完成：S2a 多交易日推进 + 赛季结算 + 绩效 + 多赛季隔离、S2b AI Runner + 动态人群配置、S2c 准入前约束 + Surveillance 扩展 + 暂停恢复、S2d 已回测日线策略 `pre_open` 决策运行器、S2e AI 校准 `ai_constraints_v1` + 前端工作台 + S2 验收；S3 待启动）**：`market/` 已建 S0 骨架、`internal/domain` 纯 Go 领域内核（规则 / 状态机 / 收益 / 复式账本 / 预留 / FIFO 结算 / 调整，订单级累计费用与卖单费用兜底）、`internal/engine` 匹配 / 确定性引擎（价格时间优先连续订单簿、开盘 / 收盘集合竞价、`cancel_passive`、市价转 IOC、日志 seq / 快照 / `state_hash` / 重放、S2a `NEW_DAY` 跨日命令）、`internal/marketpg` 持久化层（完整 `market` schema 迁移 `00001`–`00006`、PG 准入 / 撤单 + S2c 准入前硬约束、EngineHost 命令队列 / journal / 快照 / lease fencing / 恢复（复合键多赛季隔离）、幂等 Settler、Reconciler I1–I14 + `season_close` 赛季专项、调整请求 / 投影重建 / 审计、基础 + S2c 扩展 Surveillance（告警类型 / 自动暂停）、赛季骨架、`LocalWorker`、S2a 多日生命周期、S2b AI 人群边界生效 / `AIPublicView` / `AIRunner`、S2c `PauseAccount` / `ResumeAccount`、S2d `StrategyRunner` / `HTTPStrategyClient` / `strategy_runs`、S2e `ListStrategyBindings` / 归档报告读取修复 / `owner_type` 榜单过滤与真 PG 集成测试）、`internal/ai` 纯 Go 规则包（六风格 × 五身份 / 指标 / 确定性种子 / 做市 / 配置校验 / `ai_constraints_v1` 冻结档与样例，零 LLM 无 DB 无网络）与 `internal/httpapi`（复用 `qs_session` JWT / `public.users` 角色的登录鉴权、REST、WebSocket 基础 / 私有频道快照 + seq + 增量、管理端点含 `next-day` / `settle` / `archive` / `ai-population` / `ai-participants` / `surveillance/{account_id}/pause|resume`、request_id / JSON 日志 / CORS / 健康检查 / 基础指标）；金向量 77 条 Go 对拍通过；`internal/roleproc` 本地多进程角色（api / engine / settler / ai / surveillance / strategy / controller / reconciler；controller 轮询 `rules.clock`；S2d `strategy` 轮询策略绑定并经 Python 内部端点决策）、`market/scripts/calibrate_ai.sh` + `internal/ai/testdata/ai_constraints_v1.json`（S2e 校准矩阵与冻结样例）、`frontend/app/(app)/market` + `components/market` 共享市场工作台（终端 + 日 K 线 / 净值曲线图表与表格孪生、排行榜、赛季报告、历史赛季、策略绑定、参与者；`lib/market.ts` / `lib/market-api.ts`、`scripts/capture-s2e.mjs`、导航与 CSP 8090 放行）、后端 `app/strategy/market_signals.py` + `app/api/market_internal.py`（`/internal/market/strategy-decision`）与 `app/core/db_backtest.py`（回测 `strategy_id` / `strategy_version`）；管理后台页面、NATS 扇出与生产 compose 服务在后续实现；现有 `backend/` / `frontend/` / `public` 表结构不改写。契约见 [P6-Sm SPEC](specs/P6-Sm.md)。

`data/`（行情分片与事件语料）与 `.tools/`（小石 CLI/MCP）**不入 Git**——量大且可重新下载，
取数命令见 README「数据来源与复现边界」。
