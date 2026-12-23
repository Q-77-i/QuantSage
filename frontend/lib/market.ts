/**
 * 共享模拟市场（P6-Sm）前端契约与纯函数。
 *
 * 口径与后端 `market/internal/httpapi` 保持一致：
 *   · 价格 / 金额一律整数分，数量整数股；展示层换成元 / 股；
 *   · 费用按订单级口径：佣金万 2.5、最低 5 元（500 分），卖出印花税 0.05%；
 *   · 收益字段为小数比率字符串（"0.00006250" = +0.00625%），`change_pct` 为百分点字符串；
 *   · 下单默认整手 100 股，市价单强制 IOC。
 */

export interface MarketSummary {
  id: string;
  name: string;
  season_no: number;
  season_label: string;
  status: string;
  phase: string;
  start_date: string;
  end_date: string;
  trade_date: string;
  created_at: string;
  my_account_id?: string | null;
}

export interface MarketDetail extends MarketSummary {
  phase_seq: number;
  time_scale: string;
  rules: Record<string, unknown>;
  settlement_id: string | null;
  opened_at: string | null;
  freezing_at: string | null;
  settled_at: string | null;
  archived_at: string | null;
  symbol_count: number;
  participant_count: number;
  trading_days_total: number;
  trading_days_elapsed: number;
  trading_days_remaining: number;
}

export interface SymbolInfo {
  symbol: string;
  display_name: string;
  status: string;
  halt_reason: string | null;
  shard_id: number;
  board_limit_pct: number;
  is_st: boolean;
  prev_close: number;
  last_price: number | null;
  change_cents: number | null;
  change_pct: string | null;
  limit_up: number | null;
  limit_down: number | null;
  open: number | null;
  high: number | null;
  low: number | null;
  close: number | null;
  volume: number;
  amount: number;
  trade_count: number;
  issued_shares: number | null;
  float_shares: number | null;
}

export interface OrderbookLevel {
  price: number;
  qty: number;
  order_count: number;
}

export interface OrderbookView {
  market_id: string;
  symbol: string;
  seq: number;
  ts: string;
  prev_close: number;
  last_price: number | null;
  bids: OrderbookLevel[];
  asks: OrderbookLevel[];
}

export interface TradeTapeItem {
  trade_id: string;
  symbol: string;
  price: number;
  qty: number;
  aggressor_side: string;
  engine_seq: number;
  trade_date: string;
  created_at: string;
}

export interface AccountSummary {
  account_id: string;
  market_id: string;
  status: string;
  owner_type: string;
  display_name: string;
  entered_at: string;
  entry_trade_date: string;
  initial_capital_cents: number;
  cash_available_cents: number;
  cash_frozen_cents: number;
  market_value_cents: number;
  equity_cents: number;
  buying_power_cents: number;
  absolute_return: string;
  normalized_return: string | null;
  active_days: number;
  season_days: number;
  sample_sufficient: boolean;
  replayed?: boolean;
}

export interface PositionView {
  symbol: string;
  display_name: string;
  total_qty: number;
  available_qty: number;
  frozen_qty: number;
  locked_qty: number;
  cost_basis_cents: number;
  avg_cost_cents: number;
  last_price: number | null;
  market_value_cents: number;
  unrealized_pnl_cents: number;
  realized_pnl_cents: number;
}

export interface Reservation {
  cash_cents: number;
  security_shares: number;
}

export interface OrderPublic {
  order_id: string;
  client_order_id: string;
  market_id: string;
  symbol: string;
  side: "buy" | "sell";
  order_type: "limit" | "market";
  tif: "day" | "ioc";
  price: number | null;
  qty: number;
  filled_qty: number;
  remaining_qty: number;
  avg_fill_price: string | null;
  status: string;
  status_label: string;
  reservation: Reservation;
  reject_code?: string;
  reject_reason?: string;
  origin: string;
  created_at: string;
  updated_at: string;
  terminal_at: string | null;
  engine_seq: number | null;
  replayed?: boolean;
}

export interface OrderEventItem {
  seq: number;
  event_type: string;
  from_status: string | null;
  to_status: string | null;
  trade_id: string | null;
  payload: Record<string, unknown>;
  engine_seq: number | null;
  created_at: string;
}

export interface OrderDetail extends OrderPublic {
  events: OrderEventItem[];
}

export interface FillView {
  fill_id: string;
  trade_id: string;
  order_id: string;
  symbol: string;
  side: "buy" | "sell";
  price: number;
  qty: number;
  commission_cents: number;
  stamp_tax_cents: number;
  cash_amount_cents: number;
  settlement_status: string;
  aggressor_side: string;
  trade_date: string;
  created_at: string;
  settled_at: string | null;
}

export interface LedgerEntryView {
  asset_type: string;
  symbol: string | null;
  bucket: string;
  delta: number;
}

export interface LedgerTxView {
  tx_id: string;
  tx_type: string;
  ref_type: string;
  ref_id: string;
  created_at: string;
  entries: LedgerEntryView[];
}

export interface EquityPoint {
  trade_date: string;
  cash_available_cents: number;
  cash_frozen_cents: number;
  market_value_cents: number;
  equity_cents: number;
  net_deposits_cents: number;
  active_days: number;
  absolute_return: string | null;
  normalized_return: string | null;
  sample_sufficient: boolean;
  peak_equity_cents: number | null;
  drawdown: string | null;
  fees_paid_cents: number;
  turnover_cents: number;
  sharpe: string | null;
  win_rate: string | null;
}

export interface MarketWsMessage {
  type: string;
  channel: string;
  seq: number;
  ts: string;
  data: unknown;
}

export interface OrderFormInput {
  side: "buy" | "sell";
  orderType: "limit" | "market";
  tif: "day" | "ioc";
  priceYuan: string;
  qty: string;
}

export type ValidatedOrder =
  | { ok: true; side: "buy" | "sell"; orderType: "limit" | "market"; tif: "day" | "ioc"; priceCents: number | null; qty: number }
  | { ok: false; error: string };

export const EMPTY = "—";
export const LOT_SIZE = 100;
const COMMISSION_RATE_NUM = 25;
const COMMISSION_RATE_DEN = 100_000;
const COMMISSION_MIN_CENTS = 500;
const STAMP_TAX_RATE_NUM = 5;
const STAMP_TAX_RATE_DEN = 10_000;

function roundHalfUpDiv(num: number, den: number): number {
  return Math.floor((num + Math.floor(den / 2)) / den);
}

/** 元字符串 → 整数分（严格两位小数内；不经过浮点乘法）。非法返回 null。 */
export function yuanToCents(input: string): number | null {
  const text = input.trim();
  if (!/^\d{1,9}(\.\d{1,2})?$/.test(text)) return null;
  const [whole, frac = ""] = text.split(".");
  const cents = Number(whole) * 100 + Number(`${frac}00`.slice(0, 2));
  return Number.isSafeInteger(cents) ? cents : null;
}

const moneyFormat = new Intl.NumberFormat("zh-CN", {
  minimumFractionDigits: 2,
  maximumFractionDigits: 2,
});

const qtyFormat = new Intl.NumberFormat("zh-CN", { maximumFractionDigits: 0 });

/** 分 → 元展示（两位小数、千分位；缺失值显示占位符而不是 0）。 */
export function centsToYuan(cents: number | null | undefined): string {
  if (cents === null || cents === undefined || !Number.isFinite(cents)) return EMPTY;
  return moneyFormat.format(cents / 100);
}

/** 分 → 带正负号的元展示（零不带号）。 */
export function signedYuan(cents: number | null | undefined): string {
  if (cents === null || cents === undefined || !Number.isFinite(cents)) return EMPTY;
  const sign = cents > 0 ? "+" : cents < 0 ? "-" : "";
  return `${sign}${moneyFormat.format(Math.abs(cents) / 100)}`;
}

export function formatQty(qty: number | null | undefined): string {
  if (qty === null || qty === undefined || !Number.isFinite(qty)) return EMPTY;
  return qtyFormat.format(qty);
}

/** 后端收益小数比率字符串 → 百分数文本（`"0.00006250"` → `"+0.01%"`）。 */
export function formatRatio(value: string | number | null | undefined, digits = 2, signed = true): string {
  if (value === null || value === undefined) return EMPTY;
  const n = Number(value);
  if (!Number.isFinite(n)) return EMPTY;
  const pct = n * 100;
  const sign = signed && pct > 0 ? "+" : "";
  return `${sign}${pct.toFixed(digits)}%`;
}

/** 后端 `change_pct`（已是百分点）→ `+1.23%`。 */
export function formatChangePct(value: string | null | undefined): string {
  if (value === null || value === undefined) return EMPTY;
  const n = Number(value);
  if (!Number.isFinite(n)) return EMPTY;
  const sign = n > 0 ? "+" : "";
  return `${sign}${n.toFixed(2)}%`;
}

const clockFormat = new Intl.DateTimeFormat("zh-CN", {
  timeZone: "Asia/Shanghai",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hourCycle: "h23",
});

const stampFormat = new Intl.DateTimeFormat("zh-CN", {
  timeZone: "Asia/Shanghai",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hourCycle: "h23",
});

export function timeOf(ts: string | null | undefined): string {
  if (!ts) return EMPTY;
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return EMPTY;
  return clockFormat.format(d);
}

export function stampOf(ts: string | null | undefined): string {
  if (!ts) return EMPTY;
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return EMPTY;
  return stampFormat.format(d);
}

export interface FeeEstimate {
  grossCents: number;
  commissionCents: number;
  stampTaxCents: number;
  totalFeeCents: number;
  /** 买单需要冻结的现金上限（限价单；市价单按涨停价由后端计算） */
  reserveCents: number;
  /** 卖单预计净得（成交额 − 佣金 − 印花税；仅为估算，实际按逐笔分摊） */
  netProceedsCents: number;
}

/** 与后端 `domain.ComputeFees` 同口径的整单费用估算（价格单位分）。 */
export function estimateFees(side: "buy" | "sell", qty: number, priceCents: number): FeeEstimate | null {
  if (!Number.isInteger(qty) || qty <= 0 || !Number.isInteger(priceCents) || priceCents <= 0) return null;
  const gross = qty * priceCents;
  if (!Number.isSafeInteger(gross)) return null;
  const commission = Math.max(
    roundHalfUpDiv(gross * COMMISSION_RATE_NUM, COMMISSION_RATE_DEN),
    COMMISSION_MIN_CENTS,
  );
  const stamp = side === "sell" ? roundHalfUpDiv(gross * STAMP_TAX_RATE_NUM, STAMP_TAX_RATE_DEN) : 0;
  const totalFee = commission + stamp;
  return {
    grossCents: gross,
    commissionCents: commission,
    stampTaxCents: stamp,
    totalFeeCents: totalFee,
    reserveCents: side === "buy" ? gross + totalFee : 0,
    netProceedsCents: side === "sell" ? gross - totalFee : 0,
  };
}

/** 下单表单校验（整手 100 股、限价两位小数、市价强制 IOC）。 */
export function validateOrderForm(input: OrderFormInput): ValidatedOrder {
  const { side, orderType, tif, priceYuan, qty: qtyText } = input;
  if (side !== "buy" && side !== "sell") return { ok: false, error: "方向无效" };
  if (orderType !== "limit" && orderType !== "market") return { ok: false, error: "订单类型无效" };
  if (tif !== "day" && tif !== "ioc") return { ok: false, error: "有效期无效" };
  const qtyStr = qtyText.trim();
  if (!/^\d+$/.test(qtyStr)) return { ok: false, error: "数量需为正整数（股）" };
  const qty = Number(qtyStr);
  if (!Number.isSafeInteger(qty) || qty <= 0) return { ok: false, error: "数量需为正整数（股）" };
  if (qty % LOT_SIZE !== 0) return { ok: false, error: `数量需为 ${LOT_SIZE} 股的整数倍` };
  if (qty > 1_000_000_000) return { ok: false, error: "数量超出上限" };
  if (orderType === "market") {
    if (tif !== "ioc") return { ok: false, error: "市价单必须选择 IOC" };
    return { ok: true, side, orderType, tif, priceCents: null, qty };
  }
  const cents = yuanToCents(priceYuan);
  if (cents === null || cents <= 0) {
    return { ok: false, error: "限价价格需为正数，最多两位小数（元）" };
  }
  return { ok: true, side, orderType, tif, priceCents: cents, qty };
}

/** 前端生成 `client_order_id`：仅使用后端允许的 `[A-Za-z0-9_.:-]`，≤64 字符。 */
export function newClientOrderId(nowMs: number = Date.now(), randomPart?: string): string {
  const rand =
    randomPart ?? Math.random().toString(36).slice(2, 10).padEnd(8, "0");
  const raw = `web-${nowMs.toString(36)}-${rand}`;
  return raw.replace(/[^A-Za-z0-9_.:-]/g, "0").slice(0, 64);
}

export function isCancelableStatus(status: string): boolean {
  return status === "queued" || status === "open" || status === "partially_filled";
}

export function orderStatusTone(status: string): string {
  switch (status) {
    case "queued":
    case "open":
    case "partially_filled":
      return "border-brand/40 bg-brand/10 text-brand";
    case "pending_cancel":
      return "border-warn/50 bg-warn/10 text-warn";
    case "filled":
      return "border-border text-foreground";
    case "rejected":
      return "border-destructive/40 text-destructive";
    default:
      return "border-border text-ink-3";
  }
}

export const MARKET_STATUS_LABELS: Record<string, string> = {
  draft: "草稿",
  preopen: "盘前",
  trading: "交易中",
  closing_freezing: "赛季冻结",
  closed: "已收盘",
  settled: "已结算",
  archived: "已归档",
};

export const PHASE_LABELS: Record<string, string> = {
  pre_open: "盘前",
  opening_auction: "开盘竞价",
  continuous: "连续交易",
  lunch_break: "午间休市",
  closing_auction: "收盘竞价",
  closed: "已收盘",
};

export function marketStatusLabel(status: string): string {
  return MARKET_STATUS_LABELS[status] ?? status;
}

export function phaseLabel(phase: string): string {
  return PHASE_LABELS[phase] ?? phase;
}

export const TX_TYPE_LABELS: Record<string, string> = {
  genesis_funding: "初始入金",
  initial_allocation: "初始发行",
  freeze_buy: "买入冻结",
  freeze_sell: "卖出冻结",
  settle_trade: "成交结算",
  release: "冻结释放",
  unlock_t1: "T+1 解锁",
  adjustment: "账务调整",
};

export function txTypeLabel(txType: string): string {
  return TX_TYPE_LABELS[txType] ?? txType;
}

const BUCKET_LABELS: Record<string, string> = {
  available: "可用",
  frozen: "冻结",
  locked: "锁定",
};

export function bucketLabel(bucket: string): string {
  return BUCKET_LABELS[bucket] ?? bucket;
}

export function sideLabel(side: string): string {
  if (side === "buy") return "买入";
  if (side === "sell") return "卖出";
  if (side === "auction") return "竞价";
  return side;
}

export function aggressorLabel(side: string): string {
  if (side === "buy") return "主动买";
  if (side === "sell") return "主动卖";
  if (side === "auction") return "竞价";
  return side;
}

function asNumber(value: unknown): number | null {
  return typeof value === "number" && Number.isFinite(value) ? value : null;
}

function parseLevels(value: unknown): OrderbookLevel[] | null {
  if (!Array.isArray(value)) return null;
  const levels: OrderbookLevel[] = [];
  for (const item of value) {
    if (typeof item !== "object" || item === null) return null;
    const rec = item as Record<string, unknown>;
    const price = asNumber(rec.price);
    const qty = asNumber(rec.qty);
    if (price === null || qty === null) return null;
    levels.push({ price, qty, order_count: asNumber(rec.order_count) ?? 0 });
  }
  return levels;
}

export interface BookData {
  bids: OrderbookLevel[];
  asks: OrderbookLevel[];
  last_price: number | null;
  prev_close: number | null;
  engine_seq: number | null;
}

/** 解析 WS `book.{symbol}` 的 snapshot / delta 数据（状态式全量档位）。 */
export function parseBookData(data: unknown): BookData | null {
  if (typeof data !== "object" || data === null) return null;
  const rec = data as Record<string, unknown>;
  const bids = parseLevels(rec.bids);
  const asks = parseLevels(rec.asks);
  if (!bids || !asks) return null;
  return {
    bids,
    asks,
    last_price: asNumber(rec.last_price),
    prev_close: asNumber(rec.prev_close),
    engine_seq: asNumber(rec.engine_seq),
  };
}

function parseTradesArray(value: unknown): TradeTapeItem[] | null {
  if (!Array.isArray(value)) return null;
  const out: TradeTapeItem[] = [];
  for (const item of value) {
    if (typeof item !== "object" || item === null) return null;
    const rec = item as Record<string, unknown>;
    if (
      typeof rec.trade_id !== "string" ||
      typeof rec.price !== "number" ||
      typeof rec.qty !== "number" ||
      typeof rec.engine_seq !== "number"
    ) {
      return null;
    }
    out.push({
      trade_id: rec.trade_id,
      symbol: typeof rec.symbol === "string" ? rec.symbol : "",
      price: rec.price,
      qty: rec.qty,
      aggressor_side: typeof rec.aggressor_side === "string" ? rec.aggressor_side : "",
      engine_seq: rec.engine_seq,
      trade_date: typeof rec.trade_date === "string" ? rec.trade_date : "",
      created_at: typeof rec.created_at === "string" ? rec.created_at : "",
    });
  }
  return out;
}

/** 解析 WS `trades.{symbol}` 数据里的成交数组（snapshot 与 delta 同形）。 */
export function parseTradeTrades(data: unknown): TradeTapeItem[] | null {
  if (typeof data !== "object" || data === null) return null;
  return parseTradesArray((data as Record<string, unknown>).trades);
}

/** 合并成交流：按 trade_id 去重，按 (engine_seq, trade_id) 倒序保留最新 limit 条。 */
export function mergeTrades(
  existing: TradeTapeItem[],
  incoming: TradeTapeItem[],
  limit = 50,
): TradeTapeItem[] {
  const byId = new Map<string, TradeTapeItem>();
  for (const t of existing) byId.set(t.trade_id, t);
  for (const t of incoming) byId.set(t.trade_id, t);
  const list = [...byId.values()];
  list.sort((a, b) => {
    if (a.engine_seq !== b.engine_seq) return b.engine_seq - a.engine_seq;
    return a.trade_id < b.trade_id ? 1 : a.trade_id > b.trade_id ? -1 : 0;
  });
  return list.slice(0, limit);
}

/** Market status channel data → summary fields. */
export interface MarketStatusData {
  status: string;
  phase: string;
  trade_date: string;
  phase_seq: number;
}

export function parseMarketStatus(data: unknown): MarketStatusData | null {
  if (typeof data !== "object" || data === null) return null;
  const rec = data as Record<string, unknown>;
  if (typeof rec.status !== "string" || typeof rec.phase !== "string") return null;
  return {
    status: rec.status,
    phase: rec.phase,
    trade_date: typeof rec.trade_date === "string" ? rec.trade_date : "",
    phase_seq: asNumber(rec.phase_seq) ?? 0,
  };
}


// ── S2e：排行榜 / 赛季报告 / 历史赛季 / 策略绑定 / 参与者 ─────────────────────

export interface LeaderboardRow {
  rank: number | null;
  account_id: string;
  owner_type: string;
  display_name: string;
  ai_identity?: string;
  ai_style?: string;
  absolute_return: string;
  normalized_return: string | null;
  drawdown: string | null;
  sharpe: string | null;
  win_rate: string | null;
  turnover_cents: number;
  fees_paid_cents: number;
  active_days: number;
  season_days: number;
  sample_sufficient: boolean;
  equity_cents: number;
}

export interface LeaderboardResponse {
  market_id: string;
  metric: string;
  generated_at: string;
  items: LeaderboardRow[];
  next_cursor: string;
  sufficient_count: number;
  insufficient_count: number;
}

export interface ParticipantView {
  account_id: string;
  owner_type: string;
  display_name: string;
  ai_identity?: string;
  ai_style?: string;
  status: string;
  entered_at: string;
}

export interface ParticipantListResponse {
  items: ParticipantView[];
  next_cursor: string;
}

export interface StrategyBindingView {
  binding_id: string;
  market_id: string;
  account_id: string;
  strategy_id: string;
  strategy_version: number;
  backtest_run_id: string;
  mode: string;
  decision_time: string;
  params: Record<string, unknown>;
  status: string;
  created_at: string;
  revoked_at: string | null;
  replayed?: boolean;
}

export interface StrategyBindingListResponse {
  items: StrategyBindingView[];
}

export interface MarketBarView {
  time: string;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
  amount: number;
  trade_count: number;
}

export interface MarketBarsResponse {
  market_id: string;
  symbol: string;
  interval: string;
  items: MarketBarView[];
}

export interface SeasonPerformanceView {
  market_id: string;
  name: string;
  season_no: number;
  season_label: string;
  status: string;
  start_date: string;
  end_date: string;
  entry_trade_date: string;
  initial_capital_cents: number;
  equity_cents: number;
  absolute_return: string;
  normalized_return: string | null;
  active_days: number;
  season_days: number;
  sample_sufficient: boolean;
  drawdown: string | null;
  sharpe: string | null;
  win_rate: string | null;
  turnover_cents: number;
  fees_paid_cents: number;
  strategy_id: string | null;
  strategy_version: number | null;
  settlement_id: string | null;
}

export interface SeasonAccountResult {
  account_id: string;
  owner_type: string;
  display_name: string;
  ai_identity?: string;
  ai_style?: string;
  initial_capital_cents: number;
  equity_cents: number;
  absolute_return: string;
  normalized_return: string | null;
  active_days: number;
  season_days: number;
  sample_sufficient: boolean;
  drawdown: string | null;
  sharpe: string | null;
  win_rate: string | null;
  turnover_cents: number;
  fees_paid_cents: number;
  trade_count: number;
  buy_count: number;
  sell_count: number;
  strategy_id?: string | null;
  strategy_version?: number | null;
}

export interface SeasonMarketSymbolSummary {
  symbol: string;
  first_prev_close: number;
  last_close: number;
  volume: number;
  amount_cents: number;
  trade_count: number;
}

export interface SeasonSettlementReport {
  schema_version: number;
  settlement_id: string;
  market_id: string;
  name: string;
  season_no: number;
  season_label: string;
  start_date: string;
  end_date: string;
  trading_days: number;
  settled_at: string;
  ranking_metric: string;
  accounts: SeasonAccountResult[];
  leaderboards: Record<string, LeaderboardRow[]>;
  market: {
    trade_count: number;
    volume: number;
    amount_cents: number;
    symbols: SeasonMarketSymbolSummary[];
  };
  surveillance: {
    total_alerts: number;
    alerts_by_type: Record<string, number>;
  };
  reconciliation: {
    run_id?: string;
    passed?: boolean;
    trade_date?: string;
    checks?: Record<string, number>;
  };
  disclaimer: string;
}

export interface SettlementReportEnvelope {
  settlement_id: string;
  market_id: string;
  season_no: number;
  start_date: string;
  end_date: string;
  settled_at: string;
  report: SeasonSettlementReport;
  report_hash: string;
  leaderboard_snapshot_id: string | null;
  reconciliation_run_id: string | null;
  generated_by: string;
}

export const LEADERBOARD_METRICS: { key: LeaderboardMetric; label: string }[] = [
  { key: "normalized_return", label: "归一化收益" },
  { key: "absolute_return", label: "绝对收益" },
  { key: "risk_adjusted", label: "风险调整（夏普）" },
];

export type LeaderboardMetric = "normalized_return" | "absolute_return" | "risk_adjusted";

export const LEADERBOARD_GROUPS: { key: "" | "human" | "ai"; label: string }[] = [
  { key: "", label: "全部" },
  { key: "human", label: "真人" },
  { key: "ai", label: "AI" },
];

const AI_IDENTITY_LABELS: Record<string, string> = {
  retail: "散户",
  institution: "机构",
  fund: "基金",
  capital_player: "资本玩家",
  market_maker: "做市商",
};

const AI_STYLE_LABELS: Record<string, string> = {
  conservative: "保守型",
  steady: "稳健型",
  aggressive: "激进型",
  trend: "趋势型",
  contrarian: "逆向型",
  speculative: "投机型",
};

export function aiIdentityLabel(identity: string | null | undefined): string {
  if (!identity) return "";
  return AI_IDENTITY_LABELS[identity] ?? identity;
}

export function aiStyleLabel(style: string | null | undefined): string {
  if (!style) return "";
  return AI_STYLE_LABELS[style] ?? style;
}

/** 「AI 身份·风格」标签；缺字段时退回中性的「AI 模拟参与者」。 */
export function aiLabel(identity?: string | null, style?: string | null): string {
  const id = aiIdentityLabel(identity);
  const st = aiStyleLabel(style);
  if (id && st) return `AI ${id}·${st}`;
  if (id) return `AI ${id}`;
  return "AI 模拟参与者";
}

export function ownerTypeLabel(ownerType: string): string {
  if (ownerType === "human" || ownerType === "user") return "真人";
  if (ownerType === "ai") return "AI 模拟参与者";
  return ownerType;
}

/** 公开参与者展示名：AI 统一带「模拟参与者」语义，真人显示昵称。 */
export function participantDisplayName(item: {
  owner_type: string;
  display_name: string;
  ai_identity?: string;
  ai_style?: string;
}): string {
  if (item.owner_type === "ai") {
    const label = aiLabel(item.ai_identity, item.ai_style);
    return item.display_name ? `${item.display_name}（${label} · 模拟参与者）` : `${label} · 模拟参与者`;
  }
  return item.display_name || "真人参与者";
}

export function formatSharpe(value: string | number | null | undefined): string {
  if (value === null || value === undefined || value === "") return EMPTY;
  const n = Number(value);
  return Number.isFinite(n) ? n.toFixed(2) : EMPTY;
}

export function splitLeaderboardRows(items: LeaderboardRow[]): {
  ranked: LeaderboardRow[];
  insufficient: LeaderboardRow[];
} {
  const ranked: LeaderboardRow[] = [];
  const insufficient: LeaderboardRow[] = [];
  for (const row of items) {
    (row.sample_sufficient ? ranked : insufficient).push(row);
  }
  return { ranked, insufficient };
}

export function summarizeSeasons(items: SeasonPerformanceView[]): {
  count: number;
  settledCount: number;
  avgAbsolute: number | null;
  avgNormalized: number | null;
} {
  let settledCount = 0;
  const abs: number[] = [];
  const norm: number[] = [];
  for (const item of items) {
    if (item.status === "settled" || item.status === "archived") settledCount++;
    const a = Number(item.absolute_return);
    if (Number.isFinite(a)) abs.push(a);
    if (item.sample_sufficient && item.normalized_return !== null) {
      const n = Number(item.normalized_return);
      if (Number.isFinite(n)) norm.push(n);
    }
  }
  const mean = (values: number[]): number | null =>
    values.length ? values.reduce((sum, v) => sum + v, 0) / values.length : null;
  return {
    count: items.length,
    settledCount,
    avgAbsolute: mean(abs),
    avgNormalized: mean(norm),
  };
}

export function strategyShortId(id: string | null | undefined): string {
  if (!id) return EMPTY;
  return id.length > 8 ? `${id.slice(0, 8)}…` : id;
}

export function bindingStatusLabel(status: string): string {
  if (status === "active") return "生效中";
  if (status === "revoked") return "已解绑";
  return status;
}

const PARTICIPANT_STATUS_LABELS: Record<string, string> = {
  active: "正常",
  paused: "已暂停",
  retired: "已退休",
  frozen: "已冻结",
  closed: "已关闭",
};

export function participantStatusLabel(status: string): string {
  return PARTICIPANT_STATUS_LABELS[status] ?? status;
}

export function runMatchesStrategy(
  run: { strategy_id?: string | null; strategy_version?: number | null },
  strategyId: string,
  version: number,
): boolean {
  return Boolean(strategyId) && run.strategy_id === strategyId && run.strategy_version === version;
}

export function parseBindingParamsInput(text: string): { ok: true; params: Record<string, unknown> } | { ok: false; error: string } {
  const trimmed = text.trim();
  if (!trimmed) return { ok: true, params: {} };
  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
      return { ok: false, error: "绑定参数必须是 JSON 对象（例如 {}）" };
    }
    return { ok: true, params: parsed as Record<string, unknown> };
  } catch {
    return { ok: false, error: "绑定参数不是合法 JSON" };
  }
}

export function barsFromMarketBars(items: MarketBarView[]): { time: string; open: number; high: number; low: number; close: number }[] {
  return items.map((bar) => ({
    time: bar.time,
    open: bar.open / 100,
    high: bar.high / 100,
    low: bar.low / 100,
    close: bar.close / 100,
  }));
}
