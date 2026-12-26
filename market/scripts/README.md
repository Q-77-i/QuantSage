# market/scripts（P6-Sm 基准 / 演练脚本）

- `bench/`：S3a 基准工具链（`market-bench` 子命令说明与本地冒烟 `run_smoke.sh`，见 [bench/README.md](bench/README.md)）。正式 S3b 8C16G 独立 / 混合负载矩阵脚本与原始结果落私有 `docs/private/Pn-n/P6-Sm/baseline/`（不入库），报告用 `market/docs/report-template.md`。
- `drill/s4/`：S4c 双机部署 + LB 接入（`s4ctl.sh` / `node/roles.sh` / `node/smoke.py` / `node/backup.sh` / `node/restore.sh` / `node/collect_env.sh` / `node/compose.s4.yml` / `node/env.template` / `README.md`；SPEC §5.15）、S4d 级别 B 故障演练（`drill.py` / `node/ops.sh` / `s4ctl.sh reseed`；D1–D4 / D5a / D6–D11 / D13 / D14 + 降级容量；SPEC §5.16）与 S4e 收口（SPEC §5.17；报告 `docs/private/Pn-n/P6-Sm/P6-S4-故障演练报告.md`、验收 `P6-S4-验收.md`；清理证据私有 `baseline/s4e-cleanup-20261226T171216Z/`，不新增脚本）；每次演练记录环境、机器数量、节点角色、网络、DB 部署、故障场景与对账结果；不把双机应用层部署写成完整 HA（级别 C 本轮不纳入）。
- 任何脚本不得把单机 / 本地多进程 / 双机应用结果标成「完整 HA」或「生产级 SLA」；报告必须带日期与 commit。`market/scripts/drill/s4/README.md` 为 S4c 部署 + S4d 故障演练 + S4e 收口 runbook（LB / 安全组前置、部署、启停、冒烟、备份 / 恢复、现有 app 栈停止 / 重启、reseed、D1–D14 注入与降级容量、清理状态）。
