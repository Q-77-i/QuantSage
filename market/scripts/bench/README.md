# market/scripts/bench — P6-Sm S3a 基准工具

S3a 只验证**工具链**：本地可一键跑通 seed → 角色 → 负载 → 对账 → summarize。**本地冒烟不是容量结论**；正式 8C16G 独立 / 混合矩阵与容量定档已在 S3b–S3d 完成（SPEC v5.17 §7.3 / §7.4）。契约见 [SPEC §7.5](../../../docs/specs/P6-Sm.md)。

## 一键本地冒烟

```sh
# 默认连本地 market compose PG（5543）；可覆盖：
MARKET_BENCH_ADMIN_DSN="postgres://quantsage:local-dev-only@127.0.0.1:5543/quantsage_market?sslmode=disable" \
  sh market/scripts/bench/run_smoke.sh
```

- 产物写私有 `docs/private/Pn-n/P6-Sm/baseline/s3-smoke-<UTC timestamp>/`（不入库）：
  `seed.json`（0600，含 token / DSN）、`runs/load-http.json`、`runs/load-ws.json`、`micro.json`、`replay-memory.json`、`replay-pg.json`、`monitor.csv`、`metrics-api.txt`、`summary.json`、`summary.md`、`logs/`。
- 脚本收尾自动 `cleanup` 删临时库；`KEEP_DB=1` 保留以便排查。
- 依赖：`go`、`curl`、`python3`、可 `CREATEDB` 的 PostgreSQL 角色。
- 冒烟夹具默认 `symbols=3 humans=4 ai=11`（含 2 个做市商组合提供双边报价，使成交 / 清算 / `trades` 频道也能被冒烟覆盖；数量是夹具，不是产品默认）；
- 冒烟不产出容量数字；`summary.md` 中的数值只用于确认工具链与对账 0 差异门禁。

## 子命令（`market-bench`）

| 子命令 | 说明 |
|---|---|
| `seed` | 建临时库 `qs_market_bench_<ts>_<hex>` + 最小 `public.users` + 迁移 + 管理员 / 人类账号（HS256 JWT）+ 市场（`600001..` 主板标的）+ AI 人群 + `OpenMarket(continuous)`；写 `seed.json`（0600） |
| `load http` | 下单 / 撤单 / 读请求负载；`--rate` 开放环或 `--concurrency` 封闭环；`--accounts` 控制同账户 vs 分散；`--cancel-ratio` / `--market-ratio` / `--read-ratio` / `--price-mode` / `--burst-multiplier` / `--burst-seconds`；输出 `latency_ms`（submit / cancel / read 分位）、状态码、业务拒绝、每秒计数 |
| `load ws` | 并发 WS 订阅；按频道类型算「客户端收到 delta 时间 − 事件 DB 时间」分位；统计 snapshot / delta / resync / errors；`--channels` 显式频道，缺省按 `--symbols` 生成 `book` / `trades` / `market.status`（每连接 ≤ 32 频道） |
| `micro` | 引擎内存微基准：`continuous`（深度盘口上交替 IOC 成交）/ `rest`（挂单 + 撤单）/ `auction`（集合竞价 + 一次 uncross）/ `snapshot`（堆单 + 快照序列化）；输出 ns/order 分位、分配、快照字节 / 耗时 |
| `replay` | `memory`：`RestoreSnapshot` + `ReplayEntries`；`pg`：临时库写快照 + `COPY` 日志 + 真实 `EngineHost.AcquireLease` + `LoadEngine`；均校验 state hash |
| `monitor` | 长格式 CSV（`ts,category,scope,metric,value`）：宿主（CPU / 内存 / load / 磁盘 / 网络）、`market-core` 各角色进程（CPU / RSS）、PG（库大小 / WAL 大小 / 事务 / 连接 / 死锁）。Linux 用 `/proc` 完整采样；macOS 仅本地冒烟（best effort） |
| `summarize` | 读 `runs/*.json` + DB 时间窗 → 逐档 SLO 判定、DB 派生分位（引擎处理 / 撤单 / 清算 lag）、计数与观测速率、对账、饱和档 / 安全档、`N_ai_max` 公式；输出 `summary.json` + `summary.md` |
| `cleanup` | 删 `seed` 建的临时库（幂等；只删 `qs_market_bench_` / `qs_market_replay_` 前缀） |

## 云上 S3b 场景 1 / S3c 混合场景

`cloud/` 提供单台 8C16G Linux 云主机的基准编排脚本（`docker-compose.bench.yml` + `run_matrix.py` + `background_load.py` + `mixed_monitor.py` + 说明）：S3b 场景 1 覆盖 intake / settlement / human / ws / recovery / recovery-newid / ai-synthetic / e2e-ai / rate-ladder / tune-shards / tune-settler / soak；S3c 场景 2 在同机现有 QuantSage CPU-only RAG / 回测 / API 固定背景负载下复测 rate-r360 / mixed-rate / mixed-human / mixed-settlement / mixed-ai / mixed-soak / background-only。S3d 补充诊断档（`mixed-rate-lower` / `mixed-settlement-ladder` / `mixed-human c10`）已在 `run_matrix.py` 提供；说明见 [cloud/README.md](cloud/README.md)；最终容量定档见 SPEC v5.17 §7.3 / §7.4。

## 口径要点

- SLO 默认阈值取 SPEC §7.3 初值（`intake 200ms`、`engine 500ms`（目标带 300–500，判定取上界）、`ws fanout 500ms`、`cancel 500ms`、`settle lag p95 2s / p99 5s`、`error rate 0.1%`）；`--slo-file` 可覆盖。S3 实测后再修订。
- 业务拒绝（2xx 且 `status=REJECTED`；撤单 `ORDER_NOT_CANCELABLE` / `ORDER_NOT_FOUND`）计入延迟与负载量、**不计入**错误率；4xx / 5xx / 传输错误计错误率。
- DB 时间戳：引擎处理 `engine_commands.created_at → done_at`；撤单 `CANCEL_ORDER` 同法；清算 lag `trades.created_at → settled_at`；`now()` 是 PG 事务开始时间，报告注明为近似。负载生成器与 DB / API 须同机或时钟同步。
- `summarize` 的 `capacity` 只算 §7.1 的订单 / 成交两项约束，输入由 `--capacity-inputs` JSON 显式给出（`alpha` 默认 0.6）；WS / 内存 / WAL / 恢复约束由 S3 容量报告 / SPEC §7.4 补充。缺输入写 `null` + 原因，不伪造。
- 环境变量：`MARKET_DB_MAX_CONNS` / `MARKET_DB_MIN_CONNS`（`market-core` 各角色与 `market-bench` 共用；缺省保持 pgx 默认）；`MARKET_BENCH_GIT_COMMIT` 由脚本注入结果元数据。
- 原始结果与 `seed.json`（含 token / 密码 / DSN）只写私有基线目录，权限 0600，不入库、不回显。
