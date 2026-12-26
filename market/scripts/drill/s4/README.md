# P6-Sm S4 · 双机部署 + 故障演练（S4c / S4d / S4e，级别 B 应用层双机）

本目录是 S4（Node A / Node B 双机部署、阿里云托管 ALB/CLB 入口、部署 / 启停 / 备份 / 环境采集 / 冒烟脚本、S4d 故障演练与降级容量、S4e 收口）的操作入口。契约见 [SPEC §5.15](../../../../docs/specs/P6-Sm.md#515-s4c-双机部署lb-接入与运维约定v520)（S4c）、[§5.16](../../../../docs/specs/P6-Sm.md#516-s4d-级别-b-故障演练与降级容量实测约定v521)（S4d）、[§5.17](../../../../docs/specs/P6-Sm.md#517-s4e-最终报告验收与清理收口v522)（S4e）。

> 口径：这是**双机应用层部署**，不是完整 HA。PG 单主 / NATS / Redis 单节点都在 Node A；Node A 故障时写暂停，数据库无自动主备切换 / 仲裁；级别 C 本轮不纳入。原始结果、环境元数据、`seed.json` 只写私有 `docs/private/Pn-n/P6-Sm/baseline/`（不入库）；脚本 / 文档不写入口令、token、JWT secret、公网 IP。
>
> **S4c 云上实测（2026-12-26）**：阿里云传统型 CLB 公网 HTTP 80 → 两节点私网 `:8090`，健康检查 `HEAD /readyz`（API `/healthz` / `/readyz` 同时接受 GET 与 HEAD）；`smoke` 全绿（两节点均经 CLB 服务、engine 4 shard leader、close / settle 幂等、`summarize --reconcile` 0 breaks、backup 校验）。更新二进制后需重启对应角色（`bootstrap` 采用 `.new` + `mv` 原子替换，避免覆盖运行中可执行文件 ETXTBSY）。S4d D6 实测发现 NATS 停机窗口内 relay JetStream `PublishMsg` 无超时会卡死 publisher loop，已加 2s publish 超时（`TestRelayPublishTimeoutRecoversAfterStalledNATS`）。
>
> **S4e 收口状态（2026-12-27）**：S4 完成（SPEC v5.22）。最终报告 / 验收为私有 `docs/private/Pn-n/P6-Sm/P6-S4-故障演练报告.md` / `P6-S4-验收.md`；云上临时库（47 `qs_market_bench_*` + 3 `qs_restore_s4d_*`）已删除（保留 `quantsage` / `quantsage_market`）；两节点 20 个市场角色已停止，Node A `quantsage-market-s4` 三个容器已 `docker compose stop`（`Exited (0)`，数据保留），Node A 现有 app 栈保持停止；两台 ECS + CLB 留用户在阿里云控制台停止 / 释放；清理证据私有 `baseline/s4e-cleanup-20261226T171216Z/`。如需重新演练：先 `docker compose -f /opt/quantsage/s4/config/compose.s4.yml up -d`（Node A，需加载 `s4.env`）→ `s4ctl.sh deploy --reseed`。

## 1. 前置（用户在阿里云控制台操作）

1. **创建阿里云托管 CLB（推荐）或 ALB**（按量付费；与两台 ECS 同地域同 VPC / 同子网）：
   - CLB 实例类型公网、专有网络 VPC，选与 ECS 相同的可用区 / 交换机（S4c 实测：单可用区 ECS 可直接用 CLB，无需多可用区交换机）；
   - 监听：HTTP 80（公网入口），支持 WebSocket，关闭会话保持；
   - 后端服务器：`<NODE_A_PRIVATE_IP>:8090`、`<NODE_B_PRIVATE_IP>:8090`，权重 100；
   - 健康检查：HTTP、路径 `/readyz`、期望状态 200、间隔 3–5s、超时 2s（CLB 默认 `HEAD` 探活；API 已兼容 GET / HEAD）；
   - 部署完成前后端 unhealthy 属正常（API 尚未启动）。
2. **安全组入方向**（两台 ECS；最小暴露）：
   - Node A：TCP `5543`（PG）、`4222`（NATS）允许源 `<NODE_B_PRIVATE_IP>/32` 与 `<NODE_A_PRIVATE_IP>/32`；不对公网开放；
   - Node A / Node B：TCP `8090` 允许 LB 健康检查 / 转发来源（常见 `100.64.0.0/10`，以实际 LB 为准）与同 VPC 子网 `<VPC_CIDR>`；**不对公网开放**；
   - 不新增公网 `5543 / 4222 / 6379 / 8090` 暴露；`8222` / `6480` 仅本机。
3. 两节点运行中；记录当前计费时长 / 费用。`S4` 部署与冒烟期间会停止 Node A 现有 QuantSage app 栈（Qdrant 容器 + Python API / RAG），数据与模型保留。

## 2. 文件

| 文件 | 位置 | 说明 |
|---|---|---|
| `s4ctl.sh` | 控制端（本机） | SSH 编排：`bootstrap` / `deploy` / `reseed` / `smoke` / `collect` / `start` / `stop` / `status` / `backup` |
| `drill.py` | 控制端（本机） | S4d 故障演练编排（D1–D4 / D5a / D6–D11 / D13 / D14 + 降级容量短矩阵；每项 fresh seed；证据写私有 `baseline/s4d-<UTC>/`） |
| `node/roles.sh` | `/opt/quantsage/s4/scripts/` | 角色实例启停 / 状态 / 健康检查 / 日志（PID + 日志） |
| `node/ops.sh` | `/opt/quantsage/s4/scripts/` | S4d 节点侧 helper：精确角色 PID 的 `kill9 / stop / cont`、容器 `pg/nats/redis` 停启与健康、演练库 `psql`（SQL 走 stdin，不打印 env / 口令）、日志 tail |
| `node/smoke.py` | `/opt/quantsage/s4/scripts/` | S4c 双机冒烟（Node A 上运行，Python 3 标准库） |
| `node/compose.s4.yml` | `/opt/quantsage/s4/config/` | Node A 的 PG 18 / NATS JetStream / Redis 容器（私网绑定、digest pin、复用 `pgdata`） |
| `node/env.template` | `/opt/quantsage/s4/config/` | 占位模板（真实 `s4.env` 0600 由 `deploy` 在云机生成） |
| `node/backup.sh` / `node/restore.sh` | `/opt/quantsage/s4/scripts/` | `pg_dump -Fc` + sha256 + manifest + `pg_restore --list`；恢复仅到 `qs_restore_*` 新库 |
| `node/collect_env.sh` | `/opt/quantsage/s4/scripts/` | 脱敏环境元数据（不打印 env 值 / token / 口令） |

云机目录：`/opt/quantsage/s4/{bin,config,logs,run,scripts,results,backups,natsdata}`；每节点配置 `/opt/quantsage/s4/config/s4.env`（`0600`；密钥云机生成；不入库、不回显）。二进制在控制端交叉编译 `linux/amd64` 上传，云机不装 Go。

## 3. 使用

```sh
export S4_NODE_A=root@<NODE_A_PUBLIC_IP>
export S4_NODE_B=root@<NODE_B_PUBLIC_IP>
export S4_LB_URL=http://<LB_ENTRY_ADDRESS>

# 1) 构建 / 上传二进制、脚本，Node B 初始化 Docker（幂等）
bash market/scripts/drill/s4/s4ctl.sh bootstrap

# 2) 部署：停 app 栈 / 旧 bench compose → S4 compose（PG/NATS 私网绑定）→
#    seed 4 shard 演练临时库 → 渲染两节点 0600 env → 启动两节点角色 → 健康检查
bash market/scripts/drill/s4/s4ctl.sh deploy

# 3) 冒烟：经 LB 健康 / API / HTTP + WS 负载；直连两节点核对；
#    role-leases + engine-status leader 核对；close / settle 幂等；summarize --reconcile 对账 0 差异；backup 校验
bash market/scripts/drill/s4/s4ctl.sh smoke

# 4) 采集脱敏环境元数据 / 原始配置到私有基线
bash market/scripts/drill/s4/s4ctl.sh collect

# 3b) S4d 故障演练与降级容量（需两节点 + CLB 运行；每项自动 fresh seed）
#     单项调试：--only D1,D3；只跑降级容量：--capacity-only [--tiers rate-100,...]
python3 market/scripts/drill/s4/drill.py
# 结果落 docs/private/Pn-n/P6-Sm/baseline/s4d-<UTC>/（matrix.json / matrix.md / <D-id>/ / capacity/）

# 日常启停 / 状态 / 单角色操作
bash market/scripts/drill/s4/s4ctl.sh status
bash market/scripts/drill/s4/s4ctl.sh stop            # 两节点全部角色
bash market/scripts/drill/s4/s4ctl.sh start           # 两节点全部角色
bash market/scripts/drill/s4/s4ctl.sh stop --role api # 单角色（roles.sh 支持的角色名）
bash market/scripts/drill/s4/s4ctl.sh backup          # Node A 市场库备份
```

- 结果落点：`docs/private/Pn-n/P6-Sm/baseline/s4c-smoke-<UTC>/`（含 `smoke-summary.json`、`summary.json`、`runs/`、`evidence/`、`logs/`、`seed.json` 0600）与 `s4c-env-<UTC>/`（`env-node-a.txt` / `env-node-b.txt` / `compose.s4.yml` / `env.template` / `scripts.sha256` / `app-stack-before|after.txt` / `meta.txt`）。
- 角色名：`api`、`engine-01`（shard `0,1`）、`engine-23`（shard `2,3`）、`settler`、`controller`、`ai`、`surveillance`、`strategy`、`reconciler`、`relay`。
- `deploy --reseed`：重新 seed 一个新临时库并更新两节点 env / 重启角色（**S4d 演练前必须执行**，因为 S4c 冒烟会把市场 close + settle 为已结算）。

## 4. 备份 / 恢复

```sh
# 备份（Node A；输出 backup_dir / size / sha256 / manifest）
ssh root@<NODE_A_PUBLIC_IP> 'bash /opt/quantsage/s4/scripts/backup.sh'

# 恢复到显式新建的 scratch 库（只允许 qs_restore_*；拒绝覆盖源库 / 线上库）
ssh root@<NODE_A_PUBLIC_IP> 'bash /opt/quantsage/s4/scripts/restore.sh \
  --backup-dir /opt/quantsage/s4/backups/s4-backup-<UTC>-<db> \
  --target-db qs_restore_<name>'
```

完整恢复 + 对账在 S4d D5a 演练；S4c 只做 dump + sha256 + `pg_restore --list` 校验。

## 5. 现有 app 栈停止 / 恢复（Node A）

- `deploy` 会记录停止前状态到 `/opt/quantsage/s4/results/deploy-<UTC>/app-stack-before.txt`，停止 `quantsage-qdrant` 容器和 S3c 启动的 Python API / RAG 进程（`uvicorn app.main:app` / `app.rag.service`），保留 `/opt/quantsage/app`、`qdrant_storage`、模型与 `.env`。
- 需要恢复现有 app 栈时（不影响市场库，按 S3c cloud README 的命令）：

```sh
cd /opt/quantsage/app/backend
LITELLM_LOCAL_MODEL_COST_MAP=True nohup .venv/bin/python -m uvicorn app.main:app \
  --port 8000 --no-access-log --workers 1 > /opt/quantsage/logs/app-backend.log 2>&1 &
HF_HUB_OFFLINE=1 nohup .venv/bin/python -m app.rag.service > /opt/quantsage/logs/app-rag.log 2>&1 &
docker start quantsage-qdrant
```

## 5b. S4d 故障演练与降级容量（2026-12-27 实现）

- 前置：沿用 S4c 两节点 + CLB（role-leases / engine-status / `/readyz` 正常；Node A app 栈保持停止）；脚本由控制端 SSH 执行，SSH 隧道直连节点 API，Node A 运行 `market-bench` 负载 / `summarize`。
- `drill.py` 每项 D 先调用 `s4ctl.sh reseed`（Node A seed 新临时库 → 更新两节点 0600 env → 停 / 启角色 → 健康检查），把 `seed.json` 拉到 `baseline/s4d-<UTC>/<D-id>/`（0600），再注入 / 测 RTO / 对账（每项 **0 breaks** 硬门禁）并回收日志 / 指标 / 时间线。
- 演练矩阵：`D1` engine leader `kill -9`；`D2` 提交已落库后杀 Node A API 且丢弃客户端响应，同 `client_order_id` 重试幂等；`D3` engine leader `SIGSTOP` > lease TTL 后 `SIGCONT` fencing；`D4` `kill -9` 正在清算的 settler；`D5a` `docker stop` Node A PG（503 / 恢复 / 对账，不宣称自动切换或 RPO 0）+ `restore.sh` 恢复到 `qs_restore_s4d_*` 校验；`D6` 停 / 启 NATS；`D7` 停 / 启 Redis（如实记录未参与热路径）；`D8` 日终 `close` 期间 `kill -9` controller leader；`D9` 测试库 `balances += 12345` 注入 → on_demand 对账 breaks → 自动暂停 + `MARKET_PAUSED` 审计 → `projections/rebuild` + `resume`（原始 ledger hash / 行数不变）；`D10` `kill -9` Node A API → CLB 摘除 / Node B 承接 + WS 重连（`resync_required` 属设计路径，duplicate=0 且无静默 gap）+ 私有订单不丢；`D11` 越权 / 直改探测（401/403/404/405）+ 合法 adjustment 请求前后余额 / 审计；`D13` 结算前注入投影 break → `settle` 失败不置 settled → rebuild 修复 → settle 一次成功 + 幂等重放 + 历史只读；`D14` 测试库收紧 `risk_limits` / `surveillance` → 清 AI 挂单后重启 AI 触发 `REJECT_RISK_LIMIT` → surveillance 告警 + `pause_on_breach` 冻结 AI 账户 + 自动审计 + human 同规则拒绝。
- 降级容量：每档 fresh seed → `roles.sh stop` Node B 市场角色（ECS 仍运行；报告如实写「Node B 市场角色停止 / 节点退出服务，非断电」）→ 等 lease / CLB 收敛到 Node A → 经 CLB 跑 `rate-100/200/300`、`human-c10/c25`、`ws-500x5`、`settle-cancel30` → `summarize --reconcile`；不宣称容量不减。结束后恢复 Node B 角色并核对 CLB 双后端 healthy。
- 口径：`matrix.json` / `matrix.md` 记录各项 PASS / RTO / 对账；D5a 如实记录停机窗口 / 数据窗口；D6 / D10 的 `resync_required` 为 S4b 设计的客户端重同步路径（bench 以 last_seq 重连接收）；原始证据与脚本在私有 baseline / 仓库；不写公网 IP / 密钥进公开文档。
- S4e 最终报告 / 验收（私有）：`docs/private/Pn-n/P6-Sm/P6-S4-故障演练报告.md`（按模板；级别 B 与级别 C 分章，级别 C 写「本轮未开展」）、`P6-S4-验收.md`（DoD 逐项核对、用户确认、未闭环项、清理与费用）；不新增脚本。

## 6. 清理 / 口径

- 演练库清理：S4e 已统一清理（2026-12-27）：47 `qs_market_bench_*` + 3 `qs_restore_s4d_*` 全部删除（`DROP DATABASE ... WITH (FORCE)`），保留 `quantsage` 应用库 / `quantsage_market` / `postgres`；证据 `docs/private/Pn-n/P6-Sm/baseline/s4e-cleanup-20261226T171216Z/`（前后清单、SQL / 日志、角色与容器状态）。次日重新演练需先 `s4ctl.sh deploy --reseed`；单个库也可用 `bash /opt/quantsage/s4/bin/market-bench cleanup --seed-file <seed.json>`（仅 `qs_market_bench_` / `qs_market_replay_` 前缀）。
- `compose.s4.yml` 使用既有 `/opt/quantsage/pgdata` 与既有 `quantsage` 角色口令（不轮换，避免破坏现有 app 库）；PG / NATS 仅私网监听 + 安全组限制。
- 策略角色：`MARKET_STRATEGY_ENDPOINT` 仅为满足角色启动必填的占位；演练期间 app 栈停止且 seed 无策略绑定，不产生外部调用；策略决策链路不在 S4c / S4d 验证范围。
- 不把双机应用层部署写成完整 HA；不把 S4c 冒烟结果当容量 / HA 结论；级别 C、场景 3、前端部署不在本片范围。
