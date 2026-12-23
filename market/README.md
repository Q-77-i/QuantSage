# QuantSage P6-Sm · market（S0 骨架）

共享模拟市场的独立 Go 模块。**当前仅 S0 契约 / 金向量 / 环境骨架，尚无撮合、账本、API 实现。**

- 正式契约：[`docs/specs/P6-Sm.md`](../docs/specs/P6-Sm.md)（v5.1）；需求：[`docs/PRD.md`](../docs/PRD.md) §2.5
- 阶段：S0（契约与金向量）→ S1 单市场正确性闭环（本地）→ S2 AI / 策略 / 赛季 / 监控 → S3 单机 8C16G 基准 → S4 两台 8C16G 双机 + 可选完整 DB HA → S5 压测长稳收口
- 前置：P5 必要基础能力（Go 基础服务、鉴权、数据库迁移、基础可观测性、可靠事件处理）；不要求 P5 全部完成

## S0 目录

| 路径 | 用途 |
|---|---|
| `cmd/market-core/` | 多角色入口骨架（S1 起实现 `api` / `engine` / `settler` / `ai` / `controller` / `reconciler` / `surveillance`） |
| `internal/golden/` | 读取 `backend/tests/fixtures/p6_market_golden.json` 的金向量契约与结构校验（Go / Python 对拍） |
| `migrations/` | `market` schema 版本化迁移骨架（`goose` 格式，SQL 文件入库；当前仅 `CREATE SCHEMA` baseline） |
| `docker-compose.s0.yml` | 本地 PG + Redis + NATS 单节点骨架（独立文件，不改变仓库默认 compose；镜像在 S1 前再钉 digest） |
| `ci/go.yml` | CI Go job 草案（不在现有 workflow 中启用；接入前评估） |
| `docs/report-template.md` | S3 / S4 基准与故障演练报告模板（机器数量 / 节点角色 / 网络 / DB 部署 / 故障场景 / RTO / RPO） |
| `scripts/bench/`、`scripts/drill/` | S3 基准 / S4 故障脚本落点（S0 仅占位说明，不伪造数字） |

## 本地校验（S0）

```bash
# 金向量：Python 参考 → JSON，Go 读取对拍契约
cd backend && uv run pytest -q tests/test_p6_market_golden_vectors.py
cd backend && uv run python scripts/gen_market_golden_vectors.py --check

# Go 骨架（本机 Go 1.27；go.mod 要求 ≥1.25）
cd market && gofmt -l . && go vet ./... && go test ./... && go build ./...
```

> 金向量唯一权威在 `backend/tests/fixtures/p6_market_golden.json`；Go 测试读取该文件，不复制第二份。
> 当前不含任何真实撮合 / 账本 / 网络服务；S1 起按 SPEC 实现并以「对账 0 差异」为硬门禁。
