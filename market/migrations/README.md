# market schema migrations（S0 骨架）

- 独立 PostgreSQL schema：`market`（与现有 `public` 并存，只通过外键引用 `public.users(id)`）。
- 工具：`goose`（版本化 SQL，文件入库；S1 起接入执行与迁移校验；不改变现有 Python `init_schema`）。
- 命名：`00001_market_schema.sql`、`00002_...` 递增；每个文件含 `-- +goose Up` / `-- +goose Down`。
- 当前只有 `00001_market_schema.sql`（`CREATE SCHEMA` baseline）；完整表结构按 [P6-Sm SPEC §5](../../docs/specs/P6-Sm.md) 在 S1 落地。
- 迁移只做正式表结构变更；测试临时脚本不写入本目录。
