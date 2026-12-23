"""集中配置：全项目唯一读取 .env 的地方。

密钥一律用 SecretStr —— `repr()` / `str()` 输出 `**********`，从结构上保证不回显。
"""

from __future__ import annotations

import os
import re
from functools import lru_cache
from pathlib import Path
from typing import Literal

from pydantic import SecretStr, field_validator
from pydantic_settings import BaseSettings, SettingsConfigDict

# backend/app/core/config.py → 仓库根；按文件位置回溯，不依赖运行时 cwd
REPO_ROOT = Path(__file__).resolve().parents[3]

#: `.env` 路径。`QS_ENV_FILE` 是**沙箱子进程**的逃生口：父进程把它指向 `/dev/null`，
#: 让用户策略代码读不到仓库根的密钥；正常进程不设该变量，行为与原先一致。
ENV_FILE = Path(os.environ.get("QS_ENV_FILE") or (REPO_ROOT / ".env"))


class Settings(BaseSettings):
    model_config = SettingsConfigDict(
        env_file=ENV_FILE,
        env_file_encoding="utf-8",
        extra="ignore",
        case_sensitive=False,
    )

    app_name: str = "quantsage-backend"
    env: str = "local"
    debug: bool = False
    # 请求体硬上限（纯 ASGI 中间件）：最大的合法请求体是 64KB 策略源码，1MB 余量足够。
    # 没有它，一个超大 JSON 就能在 Pydantic 解析阶段打穿内存。
    max_request_bytes: int = 1_048_576
    # E7e：日志格式——`text` 便于本地阅读（默认），`json` 供采集/检索（一行一个 JSON）
    log_format: str = "text"
    # Prometheus `/metrics` 的访问控制：配置了 token 就要求 `X-Metrics-Token`
    # 或 `Authorization: Bearer`；未配置只允许回环地址，公网不再裸奔。
    metrics_token: SecretStr = SecretStr("")
    # S8：备份年龄指标的读取目录（与 `install_backup_job.sh` 的 QS_BACKUP_DIR 同名）
    qs_backup_dir: Path = Path.home() / "QuantSageBackups"

    # ── 基础设施（compose 与本文件共用仓库根 .env）──
    postgres_user: str = "quantsage"
    postgres_password: SecretStr = SecretStr("")
    postgres_db: str = "quantsage"
    postgres_host_port: int = 5433
    # SecretStr：DSN 里带口令，不能随 repr / 日志回显
    database_url: SecretStr = SecretStr("")  # 留空则由上面几项推导；填了则以它为准
    redis_url: str = "redis://127.0.0.1:6379/0"
    # S5：共享限流专用实例（与 cache 分开；128MB noeviction、无持久化）。
    # 只在 API_WORKERS>1 且 RATE_LIMIT_SHARED=true 时使用；不可用会降级回进程内。
    redis_coord_url: str = "redis://127.0.0.1:6380/0"
    qdrant_url: str = "http://127.0.0.1:6333"

    # ── 小石数据源（稳定入口绝对路径由安装器回填）──
    xiaoshi_api_key: SecretStr = SecretStr("")
    xiaoshi_mcp_command: str = ""
    xiaoshi_cli_command: str = ""

    # ── 样例数据（T2 落盘目录，DuckDB 查询层读它）──
    data_dir: Path = REPO_ROOT / "data"

    # ── 事件读路径（S1）：默认窗口的月数 ──
    # 只影响 `/api/v1/events` 的缺省区间；显式 start/end 总是优先。**0 = 关闭默认窗口**
    # （两侧都回无界，仍受 limit 约束）——这是回退通道，不是非法值。
    events_default_window_months: int = 12

    # ── 数据接入（M2b）：事件语料日增量 ──
    # **默认关**：定时任务会对外发请求、写数据目录，本地开发与测试不该被它打扰
    etl_enabled: bool = False
    etl_hour: int = 21  # 北京时间；行情当日 available_at 是 20:25，事件归档在盘后继续出
    etl_minute: int = 10
    etl_trailing_days: int = 7  # 回落窗口（自然日）：吸收迟到事件与平台修订
    etl_catchup_on_start: bool = True  # 启动时对一次缺口（关机/长假后自动对齐）
    # 语料落定后拉起**增量嵌入**子进程（M2c 补口）——不补的话向量库每天落后一天，
    # 且落后无人知（收口当天两次缺口都是手工撞见的）。默认关，与 etl_enabled 同风格。
    etl_embed_after_run: bool = False
    # 补嵌的上限：实测一天语料（1k–6k 行）约 1–8 分钟，8 天积压 18 分钟，留足余量
    etl_embed_timeout_seconds: int = 1800

    # ── 行情按需刷新（M2d）：便宜探测 → 按需整片重下 ──
    # **默认关**，与 etl_enabled 同风格。注意它与 ETL_ENABLED 同住一个调度器：
    # 那个关掉时这一路也不起（如实记，见 SPEC §3 M2d「落点」）。
    #
    # 成本实测（2026-10-13）：日常一个交易日只动**当前年 3 片**（≈99MB 下载），但 CLI 对
    # 未变分片也要逐个重算 sha（888MB）⇒ 21 次会话本身约 190s，**一个交易日约 6–7 分钟**；
    # 除权触发前复权全量重算时会牵动多年 qfq（实测那天换入 9 片 / 395MB / 8.6 分钟）；
    # 源侧无更新时零下载。时点 21:40 的依据：实测源侧发布在 21:05–21:29，语料 job 在 21:10
    # ⇒ 21:40 在两者之后（既不踩发布、也不与语料撞锁——两路共用 data/raw 的同一份回执与文件锁）。
    bars_refresh_enabled: bool = False
    bars_refresh_hour: int = 21
    bars_refresh_minute: int = 40
    # 整轮预算：超了就收工留台账（次日重跑即续，未变的分片按 sha 复用，零重复下载）
    bars_refresh_budget_seconds: int = 1200
    # 单次 CLI 调用上限。**这条以前没有**——实测 2026-10-12 手敲那轮卡在网络 20 分钟
    # 零写入，且一直握着数据目录的锁，会把两条通道一起冻死
    bars_call_timeout_seconds: int = 300
    # 启动时补一次（延后 180s：语料 catchup 在 +20s、实测约 1 分钟，错开即可）
    bars_refresh_catchup_on_start: bool = True

    # ── 数据体检定时化（E3a）：把 M2c 的脚本级体检挂上调度并落档 ──
    # **默认关**，与上面两路同风格。⚠ 它与 ETL_ENABLED 同住一个调度器：那个关掉时这一路
    # 也不起（同 bars_refresh 的既有口径，见 SPEC §4.1）。
    #
    # 时点 22:10 的依据：**体检必须在两个写通道之后跑**，否则测的是上一版数据
    # （语料 21:10、行情 21:40）——顺序是语义不是巧合。
    # 成本实测（2026-10-16）：整轮 **5.5s**（`run_all` 5.41s / 23 项 + 退市核实 0.09s），
    # 其中 B1 要逐片重算行情 sha（888MB）是 I/O 大头；与写通道互斥（撞上就跳过并落痕）。
    data_health_enabled: bool = False
    data_health_hour: int = 22
    data_health_minute: int = 10
    # 启动时补一次（延后 300s：排在语料 +20s、行情 +180s 之后，三条互斥的活儿别挤一起）
    data_health_catchup_on_start: bool = True

    # ── 数据层缓存（E3c）：L1 进程内 + L2 Redis，代际键 ──
    # **默认关**（与 ETL / BARS 同约定）。⚠ 开关只管 **L2**：L1 是进程内记忆化，没有外部
    # 依赖、收益还更大（实测 26.9× > Redis 的 8–17×），关掉它没有任何好处（SPEC §4.6）。
    cache_enabled: bool = False
    # TTL 是**兜底不是失效手段**：失效靠键里的数据代际（清单变了键就变了），TTL 只管
    # 「代际算不出来时别永久读到旧值」与回收冷键
    cache_ttl_seconds: int = 900
    cache_key_prefix: str = "qs:cache:v1"

    # ── 回测数据层热点缓存（P4-S9）──
    # ST 名单 / 全市场等权日表 / 窗口指纹三处派生结果的开关（默认开）。与 `cache_enabled`
    # 分开：后者只管 L2 Redis；这一个决定回测热路径要不要记派生结果（L1 仍照用）。
    # 失效只认数据代际 + 字典/分片文件戳，不靠「ETL 之后记得清」；false = 三处全绕过。
    bt_data_cache_enabled: bool = True

    # ── 资源上限（S4）──
    # PG：API 业务池 5s、checkpointer 30s。worker 与 API 同进程、共用业务池，
    # 它的 PG 语句都是取件/心跳/进度/终态（亚秒级），所以不单开 worker 池。
    db_statement_timeout_ms: int = 5000
    checkpoint_statement_timeout_ms: int = 30000
    # DuckDB：本仓每线程一条连接 = 一个 DuckDB 实例，这里的 1GB 是**每连接**上限，
    # 不是进程上限。threads=0 / memory_limit="" = 不设置（回退 DuckDB 默认，仅排障用）。
    duckdb_threads: int = 2
    duckdb_memory_limit: str = "1GB"
    # 进程级查询闸门：同时活跃的 DuckDB 查询数，0 = 关闭。没有它，每连接 1GB ×
    # `asyncio.to_thread` 最多 12 条连接，上限不成立（S4 规划实测默认 memory_limit=19.1GiB）。
    duckdb_max_concurrent: int = 4

    # ── 数据快照（E3b）：清单归档的保留份数 ──
    # 快照存的是**指针**（两份 _meta 清单的副本，约 170KB/份），字节早在 data/raw/o 的
    # 内容寻址对象库里 ⇒ 20 份约 3.4MB，可忽略。**这是回滚能力的深度**：
    # 更早的快照被滚掉之后，即便对象还在 raw/o 里也无从知道当时该还原成什么样。
    snapshot_keep: int = 20

    # ── 研报 PDF 导出（M7d）：渲染器要打开前端的打印页 ──
    # 渲染在**子进程**里跑（`app/report/pdf_worker.py`），它需要一个能打开的前端地址。
    frontend_base_url: str = "http://127.0.0.1:3001"

    # ── 决策结算（M7b）：到期回合的记忆与反思 ──
    # **独立开关**（不寄生 `etl_enabled`：那个一关，整个 ETL 调度器都不启）。
    # 默认关，与 ETL 同风格——定时任务会调模型（花钱），本地开发与测试不该被它打扰；
    # 界面上的「结算」按钮走的是同一条路径（`memory/service.py::settle_account`）。
    memory_settle_enabled: bool = False
    memory_settle_hour: int = 21  # 北京时间；收盘、数据落定之后
    memory_settle_minute: int = 40

    # ── RAG（M3）：本地嵌入与检索 ──
    # 权重目录放仓库内 .tools/（已 gitignore），不散落到 ~/.cache；模型各约 2.3GB
    rag_model_dir: Path = REPO_ROOT / ".tools" / "models"
    # 设备**分成两处**：嵌入在 CPU 上只需 0.15s（问答路径），没必要让它占 MPS 内存；
    # 精排是唯一的服务端瓶颈（50 篇 3–5s），实测 MPS + fp16 快 2.2–3.7 倍且 120 次调用内存不涨
    # （见 SPEC §4 M3b 的设备选择与依据）。批量嵌入任务用 RAG_EMBED_DEVICE。
    rag_embed_device: str = "cpu"  # 钉死：批量嵌入在 MPS 上只快 1.57 倍却有长跑泄漏记录
    rag_rerank_device: str = "auto"  # auto = 有 MPS 就用（精排是唯一瓶颈，见 encoder.resolve_device）
    # 启动时后台预热两个模型（默认关：集成测试跑 lifespan，默认开会白等十余秒 + 占 4GB；
    # 本地演示前设 RAG_WARMUP_ON_START=true，可把首次提问的 7–15s 载入挪到启动期）
    rag_warmup_on_start: bool = False
    # 批量小反而快：实测 batch=4 22.8 条/s、8 → 18.5、32 → 13.6（CPU，padding 到批内最长样本）
    rag_embed_batch_size: int = 4
    rag_rerank_batch_size: int = 8
    rag_max_length: int = 512  # 嵌入用（建索引时的截断口径，改了要重建索引）
    # 精排用的截断单独一档：候选文本中位 80 字，长公告会把尾延迟拉高
    # （实测同样 50 篇：512 → 165ms/篇、256 → 73、128 → 36）。默认 256，质量由评测守。
    rag_rerank_max_length: int = 256
    rag_rerank_candidates: int = 50  # 进精排的候选数，由延迟实测定档（M3c）
    rag_top_k: int = 5
    # 零命中后的一轮查询改写（SPEC 附录 A.2）。**离线套件在 conftest 里默认关掉**：
    # 空结果用例不该去调真模型；生产默认开启。关掉时工具仍会说「首次无结果，改写未启用」。
    rag_query_rewrite: bool = True
    # collection 名可配：集成用例必须能指向测试库，**绝不能拿生产索引当试验场**
    rag_collection: str = "cn_events_v1"

    # ── RAG 推理服务（S3）：单进程、单 MPS 闸门，只绑 127.0.0.1 ──
    # 空 = 进程内回滚（与 S3 之前一致）；非空则 API/MCP 只调远程，不载模型
    rag_service_url: str = ""
    # 内部 token；非空时 /v1/* 与 /metrics 要 Bearer，为空时只允许回环地址
    rag_service_token: SecretStr = SecretStr("")
    rag_service_port: int = 8200
    # 启动时后台预热两个模型（服务端用；API 的 RAG_WARMUP_ON_START 在远程模式自动跳过）
    rag_preload: bool = False
    # 并发：embed 2–4；rerank 必须 1（MPS 不许并发，见 encoder._MPS_LOCK）
    # 实测（2026-10-27）：embed 2 → 10 并发下有 2 条查询排队超时；4 消掉。
    rag_embed_inflight: int = 4
    rag_rerank_inflight: int = 1
    # 排队上限 / 等待超时（SPEC §4.3）：交互降级快、研究有界排队、批量索引长等。
    # 实测：交互 1.0s → p95 3.0s；0.5s → p95 1.94s（10 并发，9 条按 timeout 降级）。
    # 研究 10s → 5 并发 p95 6.7s；2.5s → 尾部 2 条降级，p95 落回 5s 内。
    rag_interactive_max_queue: int = 8
    rag_interactive_wait_seconds: float = 0.5
    rag_research_max_queue: int = 32
    rag_research_wait_seconds: float = 2.5
    rag_batch_max_queue: int = 8
    rag_batch_wait_seconds: float = 600.0
    # 嵌入的排队等待**单独一档**：查询嵌入是硬依赖（没有 RRF 可降级），
    # 套用精排的 1.5s 会让高并发下的查询直接 503。批量索引仍用 `rag_batch_wait_seconds`。
    rag_embed_wait_seconds: float = 5.0

    # ── 用户策略沙箱（M4）──
    # 三层配额：CPU 走 RLIMIT_CPU（macOS 实测生效）；**内存不能用 rlimit**——macOS 上
    # setrlimit 与 `ulimit -v/-d` 都设不下去（实测 512MB 限下子进程照样分配 1GB，见 SPEC §5），
    # 改子进程内 ru_maxrss 峰值看门狗；墙钟由父进程兜底。
    # 阈值定档依据：全期 1,636 bars 的 build_report 仅 0.25s（含解释器启动整次 1.0s），
    # 20s 墙钟不误杀正常策略，又能兜住死循环。
    # OS 级隔离（安全修复）：require = 没有 sandbox-exec / bwrap 就拒绝执行用户策略；
    # auto = 无沙箱时降级并告警；off = 显式关闭（仅可信环境）。环境变量在所有模式下都会清洗。
    strategy_isolation: Literal["require", "auto", "off"] = "require"
    strategy_wall_seconds: float = 20.0
    strategy_cpu_seconds: int = 15
    # 内存上限是**子进程总 RSS**，含引擎自己读全市场 Parquet 的开销——真数据实测峰值
    # 300–400MB（M4c 量的），所以 512MB 只剩 1.3–1.7× 余量，合法策略也可能被误判超限。
    # 提到 1024MB：看门狗的职责是可用性（拦住失控增长），1GB 仍是有界的。
    strategy_memory_mb: int = 1024
    strategy_output_bytes: int = 2_000_000  # 报告 JSON 上限（1,636 根 bar 的报告约 0.2MB）
    # P6-Sm S2d：Go market-core strategy 角色调用 /internal/market/strategy-decision 的内部 token；
    # 非空时要求 X-Internal-Token 匹配，为空时只允许回环 / testclient（与 RAG 服务同口径）
    market_internal_token: SecretStr = SecretStr("")

    # ── 模型（T3 使用）──
    deepseek_api_key: SecretStr = SecretStr("")
    #: 上游地址覆盖，**空 = 走 provider 默认**。存在的理由只有一个：可靠性演练要一个
    #: 「真杀 LLM」又不碰密钥的手段（指向 `http://127.0.0.1:9` 这种不可达端口即可还原）。
    deepseek_api_base: str = ""

    # ── 深度研报多 Agent（M8）──
    research_fast_model: str = "deepseek/deepseek-flash"  # 取证 / 路由
    research_deep_model: str = "deepseek/deepseek-v4-pro"  # 辩论 / 综合
    # 思考开关：默认关。实测同一条取证 prompt——flash 开 8.99s/2,180 tok vs 关 0.84s/66 tok；
    # pro 开 107.03s/10,783 tok vs 关 1.48s/73 tok，且四条正文信息一致（单样本，SPEC §9）。
    research_thinking: bool = False
    research_role_timeout: float = 60.0
    # 节点级墙钟兜底（E4 L2）：**命中即整跑失败**，不是降级路径（LangGraph 的节点超时
    # 节点内接不住，实测）。取值须大于「Retry.max_total_seconds + 取数时长」的最坏值，
    # 否则它会在重试中途开火、把整跑打死。
    research_node_timeout_seconds: float = 120.0
    # 预算四计数器的硬上限：到限在**节点边界**停，不在 LLM 调用中途（M8 SPEC §9「预算」）
    research_max_llm_calls: int = 40
    research_max_tokens: int = 200_000
    research_max_seconds: float = 300.0
    research_max_cost_usd: float = 0.50
    # 辩论轮数：默认 2（省钱且仍能演示），硬上限 3（PRD 要求 ≤3）
    research_debate_rounds: int = 2

    # ── 限流（E4b / L0）：进程内令牌桶，各桶一对「容量 / 窗口秒」──
    # 默认取「演示友好」档：正常用不会碰到，连打才拦得住（演练第三幕要的正是这个）
    # S5：多 API worker 时额度会按进程复制，故提供共享限流（redis-coord + Lua）。
    # `rate_limit_shared=false` 是回退口；coord 不可用时自动降级为进程内 floor(capacity/N)。
    api_workers: int = 1
    rate_limit_shared: bool = False
    rate_limit_chat: int = 10
    rate_limit_chat_window: float = 60.0
    rate_limit_research: int = 3
    rate_limit_research_window: float = 600.0
    # HITL resume 与 create 分开：resume 是人工审批后的续跑，不能被 create 的 3/10 分钟误伤。
    rate_limit_research_resume: int = 10
    rate_limit_research_resume_window: float = 600.0
    rate_limit_task_submit: int = 20
    rate_limit_task_submit_window: float = 60.0
    # 任务事件订阅：防重连风暴；真正的资源闸门是每用户并发连接数（见下）。
    rate_limit_task_events: int = 30
    rate_limit_task_events_window: float = 60.0

    # ── 任务队列 v2（P4-S2）：崩溃/租约过期后的有限次重排 ──
    # `max_attempts` 在**建任务时快照**，之后改配置不影响已在队列里的任务；
    # 1 = 退回「只执行一次、不重排」（SPEC §3.6 回滚开关）。
    task_max_attempts: int = 2
    # false = 只保留 `SKIP LOCKED`（仍修重复取件）：不设租约、不心跳、不跑周期 reaper，
    # 启动扫尾退回旧的 `failed/interrupted` 语义。
    task_lease_enabled: bool = True
    # ── 任务 worker 池（P4-S7）：单进程内按 kind 分道，不是多进程 ──
    # 总开关 false = 回到今天的一个 `serve(db)`（无 kinds 过滤），作为一键回滚。
    # 默认 3+1+1：回测排队 p95 从 S6 的 2.4s 往 1s 压；grid/batch 各 1 道，
    # 避免长网格占满所有道。未注册/未配置的 kind 在 worker_slots() 里默认 1 道。
    task_worker_pool_enabled: bool = True
    task_workers_backtest: int = 3
    task_workers_grid: int = 1
    task_workers_batch: int = 1
    # 每用户同时打开的 `GET /tasks/{id}/events` 上限（按进程计数）。与默认
    # `QUOTA_ACTIVE_TASKS=3` 对齐：最多 3 件在飞任务，不需要更多条订阅。
    task_events_max_connections: int = 3
    # 模拟盘推进/创建会跑整段 replay（用户策略还要 spawn 子进程），单独一桶
    rate_limit_paper: int = 60
    rate_limit_paper_window: float = 60.0
    # 同时跑几段模拟盘 replay。与网格共用「进程级闸门」的理由相同：一个用户不能
    # 用并发请求把 CPU/内存打满；单段 replay 本身有沙箱墙钟/CPU/内存上限。
    paper_concurrency: int = 2
    # PDF 导出：每次起一个 Chrome。并发上限 + 两条限流桶（登录用户 / 匿名分享链接）；
    # 匿名那条尤其要收紧——分享链接本身就是凭据，不能让它变成免费的 Chrome 启动器。
    pdf_concurrency: int = 2
    rate_limit_pdf: int = 10
    rate_limit_pdf_window: float = 60.0
    rate_limit_pdf_public: int = 5
    # 登录/注册按客户端地址限流：bcrypt 是 CPU 密集，注册洪水可以打满单机；
    # 登录还要挡密码喷洒。匿名端点用 limit_ip，不依赖用户身份。
    rate_limit_auth: int = 10
    rate_limit_auth_window: float = 60.0

    # ── 用户配额（E2）：**累计用量**，跨重启持久（与上面 L0 的「速率」边界见 SPEC §3.1）──
    # 两个维度：在飞任务数（queued + running，**排队即占额**）、每日 Agent 请求数（自然日 +08）。
    # **0 = 不限额**；admin 恒不限额。默认仍是「演示友好」档：正常用碰不到，灌队列/刷量才拦得住。
    quota_active_tasks: int = 3
    quota_agent_calls_per_day: int = 200

    # ── 数据源（E4b）：MCP 工具调用的读超时。此前这条路径没有超时（卡住就是无限等）──
    xiaoshi_mcp_read_timeout_seconds: float = 60.0

    # ── 单轮对话的硬上限（E4c / L6）：步数由图自己管，这里是另外三样 ──
    # 默认按「实测一轮 flash 多步问答」留了十倍量级的余量，撞上它们是异常而不是常态
    chat_max_tokens: int = 120_000
    chat_max_seconds: float = 180.0
    chat_max_cost_usd: float = 0.20
    # Chat 的池外 advisory 锁连接上限（P2）：锁要持有到整轮结束，不能占业务池槽位，
    # 但也不能无上限建连接。每进程 12 条，2 worker 合计 24，与 P4-Sn §5.3 的预算一致。
    chat_lock_max_connections: int = 12
    chat_lock_acquire_timeout_seconds: float = 5.0

    # ── Langfuse（默认 Cloud；自托管时把 base_url 指向 http://127.0.0.1:3000）──
    langfuse_base_url: str = "https://cloud.langfuse.com"
    langfuse_public_key: SecretStr = SecretStr("")
    langfuse_secret_key: SecretStr = SecretStr("")
    langfuse_tracing_enabled: bool = True

    # ── 鉴权（M1）──
    # 只从环境变量读；为空时 /api/v1/auth/* 返回 503，**不静默降级为无鉴权**
    jwt_secret: SecretStr = SecretStr("")
    jwt_ttl_seconds: int = 7 * 24 * 3600
    # 上线 HTTPS 时置 true：会话 cookie 加 `Secure`（本地 http 置 true 会让 cookie 发不出去）
    session_cookie_secure: bool = False

    # ── 启动姿态：False 时连不上 Postgres 也降级启动（本地开发用）──
    startup_require_db: bool = False

    # ── 前端（T6）──
    # 前端跑 3001 而非 3000：3000 被 Langfuse 自托管 UI 占用
    cors_origins: list[str] = [
        "http://127.0.0.1:3001",
        "http://localhost:3001",
    ]
    # 反向代理/公网部署时填真实对外地址；能力卡据此生成 `url`，不再回显 Host 头。
    # 留空 = 本地开发，沿用请求的 base_url。
    public_base_url: str = ""
    # TrustedHost 白名单：默认 `["*"]`（本地/测试）；公网部署填真实域名，挡 Host 头注入。
    trusted_hosts: list[str] = ["*"]

    @field_validator("api_workers")
    @classmethod
    def _api_workers_positive(cls, value: int) -> int:
        """`API_WORKERS=0` 不是「关掉」而是配置错误；回退单 worker 用 1。"""
        if value < 1:
            raise ValueError("API_WORKERS 必须 ≥1（回退单 worker 用 1）")
        return value

    @field_validator("qs_backup_dir", mode="after")
    @classmethod
    def _expand_backup_dir(cls, value: Path) -> Path:
        """`.env` 里写 `~/QuantSageBackups` 时展开家目录，而不是当成字面 `~` 目录。

        指标读取与备份脚本共用这一个路径；不展开会让 `BackupStale` 永远报 1e9。
        """
        return value.expanduser()

    @field_validator("duckdb_memory_limit")
    @classmethod
    def _duckdb_memory_limit_shape(cls, value: str) -> str:
        """DuckDB 的 `SET memory_limit` 只认数字+单位；配错了让它在启动期就炸，
        而不是等到第一条查询才报错。空串 = 不设置。"""
        text = value.strip()
        if text and not re.fullmatch(r"\d+(?:\.\d+)?\s*(?:B|KB|MB|GB|TB)", text, re.IGNORECASE):
            raise ValueError("DUCKDB_MEMORY_LIMIT 形如 512MB / 1GB；空串表示不设置")
        return text

    @field_validator("jwt_secret")
    @classmethod
    def _jwt_secret_min_bytes(cls, value: SecretStr) -> SecretStr:
        """HMAC-SHA256 的推荐下限是 32 字节；短密钥等于把签名强度交给运气。

        空值不算违规——「未配置」由 `require_user` 显式回 503，不是静默降级。
        """
        secret = value.get_secret_value()
        if secret and len(secret.encode("utf-8")) < 32:
            raise ValueError(
                "JWT_SECRET 至少 32 字节（HMAC-SHA256 推荐下限）；请用 openssl rand -hex 32 生成"
            )
        return value

    @property
    def postgres_dsn(self) -> str:
        """后端连库用的 DSN。端口只在 .env 里写一次（POSTGRES_HOST_PORT）。"""
        url = self.database_url.get_secret_value()
        if url:
            return url
        password = self.postgres_password.get_secret_value()
        return (
            f"postgresql://{self.postgres_user}:{password}"
            f"@127.0.0.1:{self.postgres_host_port}/{self.postgres_db}"
        )

    @property
    def postgres_summary(self) -> str:
        """可安全写进日志的连库摘要（不含口令）。"""
        return f"{self.postgres_user}@{self.postgres_db}:{self.postgres_host_port}"


@lru_cache
def get_settings() -> Settings:
    return Settings()  # type: ignore[call-arg]
