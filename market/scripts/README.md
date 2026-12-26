# market/scripts（P6-Sm 基准 / 演练脚本）

- `bench/`：S3a 基准工具链（`market-bench` 子命令说明与本地冒烟 `run_smoke.sh`，见 [bench/README.md](bench/README.md)）。正式 S3b 8C16G 独立 / 混合负载矩阵脚本与原始结果落私有 `docs/private/Pn-n/P6-Sm/baseline/`（不入库），报告用 `market/docs/report-template.md`。
- `drill/`：S4 双机故障演练（本地先做单机恢复 / 多进程；两台 8C16G 云服务器做双机；完整 DB HA 为可选级别 C）；每次演练记录环境、机器数量、节点角色、网络、DB 部署、故障场景与对账结果（S3a 起仍为占位）。
- 任何脚本不得把单机 / 本地多进程 / 双机应用结果标成「完整 HA」或「生产级 SLA」；报告必须带日期与 commit。
