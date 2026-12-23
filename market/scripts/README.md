# market/scripts（S0 占位）

本目录用于 P6-Sm 的基准与故障脚本，S0 只建目录与约定，不预写脚本、不伪造任何数字。

- `bench/`：S3 单机 8C16G 基准（微基准 / 准入 / 清算 / 端到端 AI / WS / 恢复 / 独立 vs 混合负载）；输出原始结果到 `docs/private/Pn-n/P6-Sm/baseline/`（私有，不入库），报告用 `market/docs/report-template.md`。
- `drill/`：S4 双机故障演练（本地先做单机恢复 / 多进程；两台 8C16G 云服务器做双机；完整 DB HA 为可选级别 C）；每次演练记录环境、机器数量、节点角色、网络、DB 部署、故障场景与对账结果。
- 任何脚本不得把单机 / 本地多进程 / 双机应用结果标成「完整 HA」或「生产级 SLA」；报告必须带日期与 commit。
