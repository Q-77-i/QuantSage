# market schema migrations（S1c / S2a / S2b / S2c / S2d；S2e 无新迁移）

- 独立 PostgreSQL schema：`market`（与现有 `public` 并存，只通过外键引用 `public.users(id)`）。
- 格式：goose 兼容版本化 SQL（`-- +goose Up` / `-- +goose Down`）；`embed.go` 将 `*.sql` 嵌入 Go 二进制，`internal/marketpg/migrate.go` 按版本在单事务内执行并记录 `market.schema_migrations`（重复执行幂等；不依赖外部 CLI，也兼容 goose CLI）。
- 文件：
  - `00001_market_schema.sql`：`CREATE SCHEMA market` baseline；
  - `00002_market_core.sql`：完整表结构（市场 / 标的 / 行情日表 / 账户 / AI / 策略绑定 / 账本 / 预留 / 持仓 / 订单 / 事件 / 成交 / 清算任务 / 引擎命令·日志·快照·租约 / 调整请求 / 审计 / 对账 / 监控 / 赛季 / 排行 / 日权益）；
  - `00003_market_s2a.sql`：S2a——`engine_journal` / `engine_snapshots` / `shard_leases` 复合键（`market_id` + `shard_id`）；`markets.phase_started_at`；`position_lots.unlocked_qty`（存量可卖批次回填）；`trades.sell_realized_pnl`；`engine_commands` 增 `NEW_DAY`；
  - `00004_market_s2b.sql`：S2b——`ai_population_config.applied_version` / `applied_at`；`ai_runner_state`（每 AI 每交易日 `decision_seq`，确定性种子与重启幂等）；
  - `00005_market_s2c.sql`：S2c——`surveillance_daily.max_symbol_position_ratio`（单标的持仓股数 / 流通盘；既有 `max_position_ratio` 市值 / 权益口径不变）；
  - `00006_market_s2d.sql`：S2d——`strategy_runs`（按 `binding_id + trade_date` 唯一，`running` / `done` / `failed`，信号映射结果与失败记录）。
- 迁移只做正式表结构变更；测试临时脚本不写入本目录。
- 集成测试使用 `MARKET_TEST_DATABASE_URL` 指向的 PostgreSQL，创建临时数据库后自动执行全部迁移并在结束时删除。
