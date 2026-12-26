# P6-Sm S3b 云 8C16G 单机基准（场景 1 独立运行）

本目录是 S3b 场景 1 的可复现脚本：一台 8C16G Linux 云主机上的独立市场基准（不含 S3c 混合场景与 S3d 最终定档）。原始结果只写私有 `docs/private/Pn-n/P6-Sm/baseline/`，不入库。口径见主 SPEC §7.5 / §7.6。

## 文件

- `docker-compose.bench.yml`：市场基准基础设施（PostgreSQL 18.6 容器，`shared_buffers=4GB` / `effective_cache_size=8GB` / `max_connections=300` / `work_mem=16MB` / `maintenance_work_mem=512MB` / `wal_buffers=64MB` / `max_wal_size=8GB` / `wal_compression=on` / `synchronous_commit=on` / `pg_stat_statements` / `cpus=4.0` / `mem_limit=7g` / `shm_size=1gb`；Redis 7 / NATS 2.11 单节点仅作部署形态，不参与热路径）。镜像引用 `docker.m.daocloud.io` 是因为实测阿里云 cn-shanghai 访问 Docker Hub 超时；可换成你所在环境可达的 Docker Hub 镜像源（PG digest 与 S0 compose 一致）。
- `run_matrix.py`：场景 1 编排器（每档 fresh 数据库 → seed → 角色 → monitor + docker stats → load http/ws → 停 AI 源 → summarize 等管道排空 + 全量对账 → 清理；结果落 `<out_root>/<scenario>/<tier>/`）。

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

- `micro` / `replay` 直接调用 `market-bench`（见 `scripts/bench/README.md`），不需要 PG/角色；`replay --mode pg` 需要 `--admin-dsn`。
- 每档结果：`summary.json/md`（SLO 判定、DB 派生分位、观测速率、饱和档、容量公式输入）、`monitor.csv`（1s 宿主 / 角色 / PG）、`docker-stats.csv`（1s 容器 CPU / 内存）、`metrics-api.txt`、`extra.json`（origin 订单统计、AI 周期、kill 时间点查询）、`logs/`、`meta.json`、`seed.json`（0600）。
- 对账：`summarize --reconcile` 会先等 `engine_commands` / `settlement_tasks` pending 清零（`--drain-timeout`）再调 `on_demand` 全量对账；未排空时 I7 会报瞬态 break，这是设计语义不是账本错误。任一档对账非 0 差异则该档不可用于结论。

## 口径与边界

- 本目录只做**场景 1 独立运行**；S3c 混合负载（同机现有 RAG / 回测 / API）与 S3d 最终容量定档另做，**不能把这里的数字当作最终容量或 HA 结论**。
- 单机 / 单 PG / 无复制，**不是多机 HA、不是完整 DB HA**；同 leader ID 重启与跨节点 failover RTO 分开记录（S4 实测跨节点）。
- E2E AI 夹具：单日模拟市场无历史日线，方向型风格不产生信号；真实 AI 以做市报价 + 决策循环 + 风险拒绝为主，`load http` 参考人类流消耗报价；报告如实写采样矩阵与未测组合。
- 所有资源 / 延迟 / 对账读数必须引用 `meta.json` 的 commit / 二进制 sha256 / 环境元数据与日期，不编造未测档位。
