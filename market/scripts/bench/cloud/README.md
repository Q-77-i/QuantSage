# P6-Sm S3b/S3c 云 8C16G 单机基准（场景 1 独立运行 + 场景 2 混合负载）

本目录是 S3b 场景 1（独立运行）与 S3c 场景 2（同机现有 QuantSage CPU-only 背景负载）的可复现脚本，并含 S3d 补充诊断档（`mixed-rate-lower` / `mixed-settlement-ladder` / `mixed-human c10`）；S3d 容量定档与 SLO 修订见 SPEC v5.17 §7.3 / §7.4。原始结果只写私有 `docs/private/Pn-n/P6-Sm/baseline/`，不入库。口径见主 SPEC §7.5 / §7.6 / §7.7。

## 文件

- `docker-compose.bench.yml`：市场基准基础设施（PostgreSQL 18.6 容器，`shared_buffers=4GB` / `effective_cache_size=8GB` / `max_connections=300` / `work_mem=16MB` / `maintenance_work_mem=512MB` / `wal_buffers=64MB` / `max_wal_size=8GB` / `wal_compression=on` / `synchronous_commit=on` / `pg_stat_statements` / `cpus=4.0` / `mem_limit=7g` / `shm_size=1gb`；Redis 7 / NATS 2.11 单节点仅作部署形态，不参与热路径）。镜像引用 `docker.m.daocloud.io` 是因为实测阿里云 cn-shanghai 访问 Docker Hub 超时；可换成你所在环境可达的 Docker Hub 镜像源（PG digest 与 S0 compose 一致）。
- `run_matrix.py`：编排器（每档 fresh 数据库 → seed → 角色 → monitor + docker stats → 可选背景负载 + 市场 load → 停 AI 源 → summarize 等管道排空 + 全量对账 → 停背景 → 清理；结果落 `<out_root>/<scenario>/<tier>/`）。S3b 独立场景与 S3c mixed 场景共用。
- `background_load.py`：S3c 固定背景负载（RAG interactive rerank c1 50 篇真实事件摘要 / embed c1 单查询 / 回测 `ma_cross` 在飞 ≤1 / Python API 读 20 VU think 100ms）；用后端 venv 的 python 运行（httpx + pyarrow）；从应用 `.env` 读 `RAG_SERVICE_TOKEN`，基准账号凭据 / 会话 cookie 存私有 `background-auth.json`（0600，不回显）。暖机请求完成后写 `background-ready.json`，SIGTERM 优雅落盘；回测提交遇 429 按 `Retry-After` 退避并单列 `rate_limited`（不计错误）。
- `mixed_monitor.py`：S3c 1s 宿主 + API / RAG 进程 RSS / CPU 采样（`/proc` 直读，无第三方依赖）；PG / Qdrant / 市场角色仍由 `monitor.csv` + `docker-stats.csv` 覆盖。

## 环境前置（Ubuntu 24.04 x86_64，8C16G）

```sh
# 1) Docker + compose（阿里云镜像 apt 可达）
apt-get update -qq && apt-get install -y docker.io docker-compose-v2 ca-certificates curl
systemctl enable --now docker

# 2) 目录与基准基础设施（可自行替换 compose 里的镜像源）
mkdir -p /opt/quantsage/{bin,config,logs,results,scripts,pgdata}
scp docker-compose.bench.yml root@<host>:/opt/quantsage/config/docker-compose.bench.yml
ssh root@<host> 'docker compose -f /opt/quantsage/config/docker-compose.bench.yml up -d'
ssh root@<host> 'docker exec quantsage-market-bench-market-postgres-1 psql -U quantsage -d quantsage_market -c "CREATE EXTENSION IF NOT EXISTS pg_stat_statements;"'
```

```sh
# 3) 本机构建 linux/amd64 二进制并上传（不依赖云机 Go）
cd market
GOOS=linux GOARCH=amd64 go build -o /tmp/qs-bench/market-core ./cmd/market-core
GOOS=linux GOARCH=amd64 go build -o /tmp/qs-bench/market-bench ./cmd/market-bench
scp /tmp/qs-bench/market-core /tmp/qs-bench/market-bench root@<host>:/opt/quantsage/bin/
scp scripts/bench/cloud/run_matrix.py root@<host>:/opt/quantsage/scripts/run_matrix.py
```

固定环境（编排器默认值，可用环境变量覆盖）：4 shard × 4 engine（`MARKET_ENGINE_SHARDS=0..3`，poll 100ms、batch 100、`MARKET_SNAPSHOT_EVERY=5000`）、4 settler（`MARKET_SETTLER_SHARDS=0..3`，**同 shard 必须单进程保序**；多 settler 全量并行会乱序触发 `trade reservations invalid/closed`）、api（`MARKET_LOCAL_WORKER=0`、`MARKET_DB_MAX_CONNS=64`、`MARKET_DB_MIN_CONNS=8`）、可选 ai（`MARKET_AI_POLL_MS` 控制 tick）。所有环境元数据、二进制 sha256、原始结果写入私有基线目录；`seed.json` 含 token / DSN，权限 0600，不入库。

## 运行

```sh
# 每个 scenario 串行跑（不要并发，避免资源竞争）；可只跑指定 tier
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> intake
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> settlement
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> human
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> ws
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> recovery
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> recovery-newid
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> ai-synthetic
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> e2e-ai
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> rate-ladder
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> tune-shards
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> tune-settler
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3b-formal-<ts> soak   # 30 分钟，建议 nohup 后台
```

### S3c 混合场景（场景 2）

同机现有 QuantSage 栈（代码快照 commit `1dc7bd1`）部署在 `/opt/quantsage/app`：单 PG 实例（app 库 `quantsage` + 每档 `qs_market_bench_*` 分库）、Qdrant v1.19.1 容器（恢复全量 `cn_events_v1` 快照）、本地全量 `data/events` + `data/bars`、BGE-M3 / bge-reranker-v2-m3（CPU-only，与本地同 revision）、后端 venv（`uv sync --locked --no-dev`）；`.env` 在云机随机生成（0600，不入库、不回显）。前端不启动；LLM / 小石 / Langfuse / ETL / 行情刷新 / 数据体检 / 记忆结算关闭。

```sh
# 起现有 QuantSage 栈（API 1 worker + RAG 服务；确认 /health 与 RAG /health models 均为 true）
cd /opt/quantsage/app/backend
LITELLM_LOCAL_MODEL_COST_MAP=True nohup .venv/bin/python -m uvicorn app.main:app \
  --port 8000 --no-access-log --workers 1 > /opt/quantsage/logs/app-backend.log 2>&1 &
HF_HUB_OFFLINE=1 nohup .venv/bin/python -m app.rag.service > /opt/quantsage/logs/app-rag.log 2>&1 &

# 上传 S3c 脚本（另需 bin/market-core、bin/market-bench 与 PG/Redis 由 docker-compose.bench.yml 起好）
scp background_load.py mixed_monitor.py run_matrix.py root@<host>:/opt/quantsage/scripts/

# 独立 r360 对照 + 混合矩阵（每个 scenario 串行；mixed-soak 约 30 分钟）
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3c-<ts> rate-r360
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3c-<ts> background-only
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3c-<ts> mixed-rate
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3c-<ts> mixed-human
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3c-<ts> mixed-settlement
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3c-<ts> mixed-ai
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3c-<ts> mixed-soak

# S3d 补充诊断（容量边界；v5.15 约定矩阵之外，结果同样私有）
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3d-<ts> mixed-human c10
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3d-<ts> mixed-rate-lower
python3 /opt/quantsage/scripts/run_matrix.py /opt/quantsage/results/s3d-<ts> mixed-settlement-ladder
```

- 混合档结果额外含 `background.json`（背景请求 p50/p95/p99 / 成功率 / 夹具元数据）、`mixed-monitor.csv`（1s 宿主 / API / RAG），`meta.json` 记录 `background_exists` / `background_stop_rc`；背景在 summarize 排空对账后由编排器 SIGTERM 停掉（`background_load.py` 优雅落盘）。
- 模型缓存注意：用 `hf-mirror.com` 按固定 revision `snapshot_download` 时不会自动写 `refs/main`，且首次可能缺少若干小文件；需把 `<repo>/refs/main` 写成目标 commit 并确认 `trees/<commit>.json` 中文件齐全（本环境补齐 bge-m3 6 个小文件、移除镜像 403 的 `imgs/.DS_Store` 树项）。RAG 服务启动加 `HF_HUB_OFFLINE=1`（首次预热在离线缓存完整时无需访问 huggingface.co）。
- `run_matrix.py` 的 mixed 场景会先检查 `S3C_APP_API_URL`（默认 `http://127.0.0.1:8000/health`）与 `S3C_APP_RAG_URL`（默认 `http://127.0.0.1:8200/health`，要求两个模型已加载）；可用 `S3C_*` 环境变量覆盖应用路径 / 端口 / 时长（`S3C_BG_ONLY_DURATION` 默认 300s、`S3C_BG_WARMUP_S` 默认 5s）。
- 背景基线 `background-only` 不建市场库，只跑固定背景 5 分钟并落 `background.json` / `mixed-monitor.csv` / `meta.json`。

- `micro` / `replay` 直接调用 `market-bench`（见 `scripts/bench/README.md`），不需要 PG/角色；`replay --mode pg` 需要 `--admin-dsn`。
- 每档结果：`summary.json/md`（SLO 判定、DB 派生分位、观测速率、饱和档、容量公式输入）、`monitor.csv`（1s 宿主 / 角色 / PG）、`docker-stats.csv`（1s 容器 CPU / 内存）、`metrics-api.txt`、`extra.json`（origin 订单统计、AI 周期、kill 时间点查询）、`logs/`、`meta.json`、`seed.json`（0600）。
- 对账：`summarize --reconcile` 会先等 `engine_commands` / `settlement_tasks` pending 清零（`--drain-timeout`）再调 `on_demand` 全量对账；未排空时 I7 会报瞬态 break，这是设计语义不是账本错误。任一档对账非 0 差异则该档不可用于结论。

## 口径与边界

- 本目录覆盖**场景 1 独立运行**与**场景 2 混合负载**；最终容量定档、SLO 修订与 `ai_population_config` 推荐版本见 SPEC v5.17 §7.3 / §7.4 与私有 `P6-S3-容量报告.md`（用户 2026-12-26 确认）。**不能把这里的数字当作多机 HA 结论**。
- S3c 背景是固定轻背景（非全量 RAG 重负载）；不启动前端；服务拆分场景 3 未开展；同 PG 实例分库，不写同库共享 `public.users` 鉴权。
- 单机 / 单 PG / 无复制，**不是多机 HA、不是完整 DB HA**；同 leader ID 重启与跨节点 failover RTO 分开记录（S4 实测跨节点）。
- E2E AI 夹具：单日模拟市场无历史日线，方向型风格不产生信号；真实 AI 以做市报价 + 决策循环 + 风险拒绝为主，`load http` 参考人类流消耗报价；报告如实写采样矩阵与未测组合。
- 所有资源 / 延迟 / 对账读数必须引用 `meta.json` 的 commit / 二进制 sha256 / 环境元数据与日期，不编造未测档位。
