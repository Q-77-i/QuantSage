/**
 * 共享市场 API 客户端（P6-Sm）。
 *
 * 与既有 `lib/api.ts`（FastAPI）分开：后端是 Go `market-core api`，默认端口 8090，
 * 鉴权复用同一个 `qs_session` httpOnly cookie（cookie 不区分端口），错误体是
 * `{error:{code,message,detail,request_id}}`。基址默认跟随页面 host（避免 SameSite
 * 跨站丢 cookie），需要指向别处时用 `NEXT_PUBLIC_MARKET_API_BASE` 覆盖。
 */

import { bounceToLogin, DEFAULT_REQUEST_TIMEOUT_MS, requestSignal } from "./api";
import type {
  AccountSummary,
  EquityPoint,
  FillView,
  LeaderboardMetric,
  LeaderboardResponse,
  LedgerTxView,
  MarketBarsResponse,
  MarketDetail,
  MarketSummary,
  OrderDetail,
  OrderPublic,
  OrderbookView,
  ParticipantListResponse,
  PositionView,
  SeasonPerformanceView,
  SettlementReportEnvelope,
  StrategyBindingListResponse,
  StrategyBindingView,
  SymbolInfo,
  TradeTapeItem,
} from "./market";

const MARKET_API_PORT = process.env.NEXT_PUBLIC_MARKET_API_PORT ?? "8090";

export function marketApiBase(): string {
  const override = process.env.NEXT_PUBLIC_MARKET_API_BASE;
  if (override) return override.replace(/\/+$/, "");
  const { protocol, hostname } = window.location;
  return `${protocol}//${hostname}:${MARKET_API_PORT}`;
}

export function marketApiOrigin(): string {
  return marketApiBase();
}

export function marketWsUrl(marketId: string): string {
  const base = marketApiBase();
  const wsBase = base.replace(/^http/i, "ws");
  return `${wsBase}/api/v1/market/ws?market_id=${encodeURIComponent(marketId)}`;
}

export class MarketApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly detail: unknown = null,
    readonly requestId: string | null = null,
  ) {
    super(message);
    this.name = "MarketApiError";
  }
}

export function marketErrorMessage(body: unknown, status: number): { code: string; message: string } {
  const err = (body as { error?: unknown } | null)?.error;
  if (err && typeof err === "object") {
    const rec = err as Record<string, unknown>;
    const code = typeof rec.code === "string" ? rec.code : "ERROR";
    const message = typeof rec.message === "string" ? rec.message : `请求失败（HTTP ${status}）`;
    return { code, message };
  }
  return { code: "ERROR", message: `请求失败（HTTP ${status}）` };
}

function queryString(params: Record<string, string | number | undefined | null>): string {
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === "") continue;
    sp.set(k, String(v));
  }
  const s = sp.toString();
  return s ? `?${s}` : "";
}

async function marketRequest<T>(
  path: string,
  init?: RequestInit,
  timeoutMs: number = DEFAULT_REQUEST_TIMEOUT_MS,
): Promise<T> {
  const signal = requestSignal(init?.signal ?? undefined, timeoutMs);
  let response: Response;
  try {
    response = await fetch(`${marketApiBase()}${path}`, {
      credentials: "include",
      ...init,
      signal,
    });
  } catch (cause) {
    if (cause instanceof DOMException && cause.name === "TimeoutError") {
      throw new MarketApiError(0, "TIMEOUT", "请求超时，请稍后重试");
    }
    throw cause;
  }
  if (!response.ok) {
    let body: unknown = null;
    try {
      body = await response.json();
    } catch {
      // 非 JSON 响应走兜底文案
    }
    const { code, message } = marketErrorMessage(body, response.status);
    const errObj = (body as { error?: { detail?: unknown; request_id?: string } } | null)?.error;
    bounceToLogin(response.status, path);
    throw new MarketApiError(
      response.status,
      code,
      message,
      errObj?.detail ?? null,
      errObj?.request_id ?? null,
    );
  }
  return (await response.json()) as T;
}

function jsonInit(method: string, body?: unknown, idem?: string): RequestInit {
  return {
    method,
    headers: {
      ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
      ...(idem ? { "Idempotency-Key": idem } : {}),
    },
    ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
  };
}

export interface MarketListResponse {
  items: MarketSummary[];
}

export interface SymbolListResponse {
  market_id: string;
  items: SymbolInfo[];
}

export interface SnapshotResponse {
  market: MarketDetail;
  symbols: SymbolInfo[];
  account: AccountSummary | null;
  seq: number;
  server_time: string;
}

export interface Paged<T> {
  items: T[];
  next_cursor: string;
}

export interface SubmitOrderBody {
  client_order_id: string;
  symbol: string;
  side: "buy" | "sell";
  order_type: "limit" | "market";
  tif: "day" | "ioc";
  price?: number;
  qty: number;
}

export const marketApi = {
  markets: () => marketRequest<MarketListResponse>("/api/v1/market/markets"),
  market: (id: string) =>
    marketRequest<MarketDetail>(`/api/v1/market/markets/${encodeURIComponent(id)}`),
  symbols: (id: string) =>
    marketRequest<SymbolListResponse>(`/api/v1/market/${encodeURIComponent(id)}/symbols`),
  orderbook: (id: string, symbol: string, depth = 10) =>
    marketRequest<OrderbookView>(
      `/api/v1/market/${encodeURIComponent(id)}/symbols/${encodeURIComponent(symbol)}/orderbook?depth=${depth}`,
    ),
  symbolTrades: (id: string, symbol: string, limit = 50) =>
    marketRequest<Paged<TradeTapeItem>>(
      `/api/v1/market/${encodeURIComponent(id)}/symbols/${encodeURIComponent(symbol)}/trades?limit=${limit}`,
    ),
  snapshot: (id: string, symbols?: string[]) =>
    marketRequest<SnapshotResponse>(
      `/api/v1/market/${encodeURIComponent(id)}/snapshot${queryString({
        symbols: symbols && symbols.length ? symbols.join(",") : undefined,
      })}`,
    ),
  join: (id: string, key: string) =>
    marketRequest<AccountSummary>(
      `/api/v1/market/${encodeURIComponent(id)}/accounts`,
      jsonInit("POST", undefined, key),
    ),
  meAccount: (id: string) =>
    marketRequest<AccountSummary>(`/api/v1/market/${encodeURIComponent(id)}/me/account`),
  positions: (id: string, params: { cursor?: string; limit?: number } = {}) =>
    marketRequest<Paged<PositionView>>(
      `/api/v1/market/${encodeURIComponent(id)}/me/positions${queryString(params)}`,
    ),
  orders: (
    id: string,
    params: { status?: string; symbol?: string; cursor?: string; limit?: number } = {},
  ) =>
    marketRequest<Paged<OrderPublic>>(
      `/api/v1/market/${encodeURIComponent(id)}/me/orders${queryString(params)}`,
    ),
  order: (orderId: string) =>
    marketRequest<OrderDetail>(`/api/v1/market/orders/${encodeURIComponent(orderId)}`),
  submitOrder: (id: string, body: SubmitOrderBody) =>
    marketRequest<OrderPublic>(
      `/api/v1/market/${encodeURIComponent(id)}/orders`,
      jsonInit("POST", body),
    ),
  cancelOrder: (orderId: string, key: string) =>
    marketRequest<OrderPublic>(
      `/api/v1/market/orders/${encodeURIComponent(orderId)}/cancel`,
      jsonInit("POST", undefined, key),
    ),
  fills: (id: string, params: { cursor?: string; limit?: number; symbol?: string } = {}) =>
    marketRequest<Paged<FillView>>(
      `/api/v1/market/${encodeURIComponent(id)}/me/trades${queryString(params)}`,
    ),
  ledger: (id: string, params: { cursor?: string; limit?: number; type?: string } = {}) =>
    marketRequest<Paged<LedgerTxView>>(
      `/api/v1/market/${encodeURIComponent(id)}/me/ledger${queryString(params)}`,
    ),
  equity: (id: string, params: { from?: string; to?: string; limit?: number } = {}) =>
    marketRequest<{ items: EquityPoint[] }>(
      `/api/v1/market/${encodeURIComponent(id)}/me/equity${queryString(params)}`,
    ),
  leaderboard: (
    id: string,
    params: { metric?: LeaderboardMetric; owner_type?: "" | "human" | "ai"; cursor?: string; limit?: number } = {},
  ) =>
    marketRequest<LeaderboardResponse>(
      `/api/v1/market/${encodeURIComponent(id)}/leaderboard${queryString(params)}`,
    ),
  settlementReport: (id: string) =>
    marketRequest<SettlementReportEnvelope>(
      `/api/v1/market/${encodeURIComponent(id)}/settlement-report`,
    ),
  participants: (id: string, params: { cursor?: string; limit?: number } = {}) =>
    marketRequest<ParticipantListResponse>(
      `/api/v1/market/${encodeURIComponent(id)}/participants${queryString(params)}`,
    ),
  bars: (
    id: string,
    symbol: string,
    interval: "1d" | "1m" = "1d",
    params: { from?: string; to?: string } = {},
  ) =>
    marketRequest<MarketBarsResponse>(
      `/api/v1/market/${encodeURIComponent(id)}/symbols/${encodeURIComponent(symbol)}/bars${queryString({ interval, ...params })}`,
    ),
  seasons: () =>
    marketRequest<{ items: SeasonPerformanceView[] }>("/api/v1/market/me/seasons"),
  bindings: (id: string) =>
    marketRequest<StrategyBindingListResponse>(
      `/api/v1/market/${encodeURIComponent(id)}/me/strategy-bindings`,
    ),
  bindStrategy: (
    id: string,
    body: {
      strategy_id: string;
      strategy_version: number;
      backtest_run_id: string;
      decision_time?: string;
      params?: Record<string, unknown>;
    },
    key: string,
  ) =>
    marketRequest<StrategyBindingView>(
      `/api/v1/market/${encodeURIComponent(id)}/me/strategy-bindings`,
      jsonInit("POST", { decision_time: "pre_open", params: {}, ...body }, key),
    ),
  revokeBinding: (id: string, bindingId: string) =>
    marketRequest<StrategyBindingView>(
      `/api/v1/market/${encodeURIComponent(id)}/me/strategy-bindings/${encodeURIComponent(bindingId)}`,
      { method: "DELETE" },
    ),
};
