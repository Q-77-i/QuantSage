"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { MarketApiError, marketApi, marketWsUrl } from "@/lib/market-api";
import {
  mergeTrades,
  newClientOrderId,
  parseBookData,
  parseMarketStatus,
  parseTradeTrades,
  validateOrderForm,
} from "@/lib/market";
import type {
  AccountSummary,
  FillView,
  LedgerTxView,
  MarketDetail,
  MarketSummary,
  MarketWsMessage,
  OrderFormInput,
  OrderPublic,
  OrderbookView,
  PositionView,
  SymbolInfo,
  TradeTapeItem,
} from "@/lib/market";

export type WsState = "connecting" | "live" | "reconnecting" | "offline";
export type ActionKind = "join" | "submit" | "cancel";

export interface ActionResult {
  ok: boolean;
  error?: string;
  order?: OrderPublic;
}

interface Cursors {
  orders: string;
  fills: string;
  ledger: string;
  positions: string;
}

interface TerminalData {
  markets: MarketSummary[];
  marketId: string | null;
  market: MarketDetail | null;
  symbols: SymbolInfo[];
  selectedSymbol: string | null;
  book: OrderbookView | null;
  trades: TradeTapeItem[];
  account: AccountSummary | null;
  positions: PositionView[];
  orders: OrderPublic[];
  fills: FillView[];
  ledger: LedgerTxView[];
  cursors: Cursors;
}

const EMPTY_CURSORS: Cursors = { orders: "", fills: "", ledger: "", positions: "" };

const INITIAL: TerminalData = {
  markets: [],
  marketId: null,
  market: null,
  symbols: [],
  selectedSymbol: null,
  book: null,
  trades: [],
  account: null,
  positions: [],
  orders: [],
  fills: [],
  ledger: [],
  cursors: EMPTY_CURSORS,
};

function messageOf(cause: unknown, fallback: string): string {
  if (cause instanceof MarketApiError) return cause.message;
  return fallback;
}

export interface MarketTerminal {
  data: TerminalData;
  loading: boolean;
  refreshing: boolean;
  error: string | null;
  actionError: string | null;
  busy: ActionKind | null;
  wsState: WsState;
  selectMarket: (id: string) => void;
  selectSymbol: (symbol: string) => void;
  refresh: () => Promise<void>;
  join: () => Promise<ActionResult>;
  submitOrder: (input: OrderFormInput, symbol: string) => Promise<ActionResult>;
  cancelOrder: (orderId: string) => Promise<ActionResult>;
  loadMore: (kind: "orders" | "fills" | "ledger") => Promise<void>;
  clearActionError: () => void;
}

export function useMarketTerminal(initialMarketId?: string | null): MarketTerminal {
  const [data, setData] = useState<TerminalData>(INITIAL);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [busy, setBusy] = useState<ActionKind | null>(null);
  const [wsState, setWsState] = useState<WsState>("connecting");

  const marketIdRef = useRef<string | null>(null);
  const selectedSymbolRef = useRef<string | null>(null);
  const hasAccountRef = useRef(false);
  const refreshTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

  const loadPersonal = useCallback(async (marketId: string, hasAccount: boolean) => {
    if (!hasAccount) {
      return {
        account: null,
        positions: [],
        orders: [],
        fills: [],
        ledger: [],
        cursors: EMPTY_CURSORS,
      };
    }
    const [account, positions, orders, fills, ledger] = await Promise.all([
      marketApi.meAccount(marketId),
      marketApi.positions(marketId, { limit: 100 }),
      marketApi.orders(marketId, { limit: 100 }),
      marketApi.fills(marketId, { limit: 100 }),
      marketApi.ledger(marketId, { limit: 100 }),
    ]);
    return {
      account,
      positions: positions.items,
      orders: orders.items,
      fills: fills.items,
      ledger: ledger.items,
      cursors: {
        positions: positions.next_cursor,
        orders: orders.next_cursor,
        fills: fills.next_cursor,
        ledger: ledger.next_cursor,
      },
    };
  }, []);

  const refreshMarketData = useCallback(
    async (
      marketId: string,
      requestedSymbol: string | null,
      quiet: boolean,
      ensureAccount = false,
    ) => {
      if (!quiet) setRefreshing(true);
      try {
        const hasAccount = ensureAccount || hasAccountRef.current;
        const [snapshot, personal] = await Promise.all([
          marketApi.snapshot(marketId),
          loadPersonal(marketId, hasAccount),
        ]);
        const activeSymbol =
          requestedSymbol && snapshot.symbols.some((s) => s.symbol === requestedSymbol)
            ? requestedSymbol
            : snapshot.symbols[0]?.symbol ?? null;
        let book: OrderbookView | null = null;
        let trades: TradeTapeItem[] = [];
        if (activeSymbol) {
          const [bookRes, tradeRes] = await Promise.all([
            marketApi.orderbook(marketId, activeSymbol, 10),
            marketApi.symbolTrades(marketId, activeSymbol, 50),
          ]);
          book = bookRes;
          trades = mergeTrades([], tradeRes.items, 50);
        }
        marketIdRef.current = marketId;
        selectedSymbolRef.current = activeSymbol;
        hasAccountRef.current = personal.account !== null;
        setData((prev) =>
          prev.marketId === marketId
            ? {
                ...prev,
                market: snapshot.market,
                symbols: snapshot.symbols,
                selectedSymbol: activeSymbol,
                book,
                trades,
                ...personal,
              }
            : prev,
        );
        setError(null);
      } catch (cause) {
        if (!quiet) setError(messageOf(cause, "共享市场数据加载失败：请确认市场 API 已启动。"));
      } finally {
        if (!quiet) setRefreshing(false);
      }
    },
    [loadPersonal],
  );

  // 赛季列表：首屏决定默认市场（深链 ?market= 优先）。
  useEffect(() => {
    let alive = true;
    void (async () => {
      try {
        const res = await marketApi.markets();
        if (!alive) return;
        const preferred =
          (initialMarketId && res.items.find((m) => m.id === initialMarketId)?.id) ||
          res.items.find((m) => ["preopen", "trading", "closing_freezing"].includes(m.status))
            ?.id ||
          res.items[0]?.id ||
          null;
        setData((prev) => ({ ...prev, markets: res.items, marketId: preferred }));
        if (!preferred) setLoading(false);
      } catch (cause) {
        if (!alive) return;
        setError(messageOf(cause, "无法加载赛季列表：请确认市场 API 已启动。"));
        setLoading(false);
      }
    })();
    return () => {
      alive = false;
    };
  }, [initialMarketId]);

  // 切换市场（或首次拿到市场 id）时拉快照、个人数据、行情。
  const loadedMarketRef = useRef<string | null>(null);
  useEffect(() => {
    const marketId = data.marketId;
    if (!marketId || loadedMarketRef.current === marketId) return;
    loadedMarketRef.current = marketId;
    let alive = true;
    setLoading(true);
    selectedSymbolRef.current = null;
    hasAccountRef.current = false;
    void (async () => {
      try {
        const snap = await marketApi.snapshot(marketId);
        if (!alive) return;
        const hasAccount = snap.account !== null;
        const personal = await loadPersonal(marketId, hasAccount);
        const activeSymbol = snap.symbols[0]?.symbol ?? null;
        let book: OrderbookView | null = null;
        let trades: TradeTapeItem[] = [];
        if (activeSymbol) {
          const [bookRes, tradeRes] = await Promise.all([
            marketApi.orderbook(marketId, activeSymbol, 10),
            marketApi.symbolTrades(marketId, activeSymbol, 50),
          ]);
          book = bookRes;
          trades = mergeTrades([], tradeRes.items, 50);
        }
        if (!alive) return;
        marketIdRef.current = marketId;
        selectedSymbolRef.current = activeSymbol;
        hasAccountRef.current = personal.account !== null;
        setData((prev) => ({
          ...prev,
          marketId,
          market: snap.market,
          symbols: snap.symbols,
          selectedSymbol: activeSymbol,
          book,
          trades,
          ...personal,
        }));
        setError(null);
      } catch (cause) {
        if (alive) {
          loadedMarketRef.current = null;
          setError(messageOf(cause, "共享市场数据加载失败：请确认市场 API 已启动。"));
        }
      } finally {
        if (alive) setLoading(false);
      }
    })();
    return () => {
      alive = false;
    };
  }, [data.marketId, loadPersonal]);

  const selectMarket = useCallback((id: string) => {
    setActionError(null);
    if (marketIdRef.current === id) return;
    loadedMarketRef.current = null;
    setData((prev) => ({
      ...prev,
      marketId: id,
      selectedSymbol: null,
      book: null,
      trades: [],
      account: null,
      positions: [],
      orders: [],
      fills: [],
      ledger: [],
      cursors: EMPTY_CURSORS,
    }));
  }, []);

  const selectSymbol = useCallback((symbol: string) => {
    selectedSymbolRef.current = symbol;
    setData((prev) =>
      prev.selectedSymbol === symbol ? prev : { ...prev, selectedSymbol: symbol, book: null, trades: [] },
    );
  }, []);

  // 切换标的时拉订单簿与成交（WS 断开时的兜底；WS 正常会推快照）。
  useEffect(() => {
    const marketId = data.marketId;
    const symbol = data.selectedSymbol;
    if (!marketId || !symbol) return;
    if (data.book && data.book.market_id === marketId && data.book.symbol === symbol) return;
    let alive = true;
    void (async () => {
      try {
        const [bookRes, tradeRes] = await Promise.all([
          marketApi.orderbook(marketId, symbol, 10),
          marketApi.symbolTrades(marketId, symbol, 50),
        ]);
        if (!alive || selectedSymbolRef.current !== symbol) return;
        setData((prev) =>
          prev.selectedSymbol === symbol
            ? { ...prev, book: bookRes, trades: mergeTrades([], tradeRes.items, 50) }
            : prev,
        );
      } catch {
        // 单个标的行情失败不覆盖整页错误
      }
    })();
    return () => {
      alive = false;
    };
  }, [data.marketId, data.selectedSymbol, data.book]);

  const refresh = useCallback(async () => {
    const marketId = marketIdRef.current;
    if (!marketId) return;
    await refreshMarketData(marketId, selectedSymbolRef.current, false);
  }, [refreshMarketData]);

  const refreshPersonalSoon = useCallback(() => {
    if (refreshTimer.current) clearTimeout(refreshTimer.current);
    refreshTimer.current = setTimeout(() => {
      const marketId = marketIdRef.current;
      if (!marketId || !hasAccountRef.current) return;
      void (async () => {
        try {
          const personal = await loadPersonal(marketId, true);
          setData((prev) =>
            prev.marketId === marketId
              ? {
                  ...prev,
                  account: personal.account ?? prev.account,
                  positions: personal.positions,
                  orders: personal.orders,
                  fills: personal.fills,
                  ledger: personal.ledger,
                  cursors: { ...prev.cursors, ...personal.cursors },
                }
              : prev,
          );
        } catch {
          // 让轮询兜底，不打断 WS
        }
      })();
    }, 150);
  }, [loadPersonal]);

  useEffect(
    () => () => {
      if (refreshTimer.current) clearTimeout(refreshTimer.current);
    },
    [],
  );

  // 轮询兜底：WS 正常 5s，离线 2s（静默）。
  useEffect(() => {
    if (!data.marketId) return;
    const interval = wsState === "live" ? 5000 : 2000;
    const timer = setInterval(() => {
      const marketId = marketIdRef.current;
      if (marketId) void refreshMarketData(marketId, selectedSymbolRef.current, true);
    }, interval);
    return () => clearInterval(timer);
  }, [data.marketId, wsState, refreshMarketData]);

  // WebSocket：订阅市场状态、当前标的订单簿 / 成交、私有频道；断开退避重连。
  const accountId = data.account?.account_id ?? null;
  const symbolForWs = data.selectedSymbol;
  useEffect(() => {
    const marketId = data.marketId;
    if (!marketId) return;
    let closed = false;
    let socket: WebSocket | null = null;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;
    let attempt = 0;

    const connect = () => {
      if (closed) return;
      setWsState(attempt === 0 ? "connecting" : "reconnecting");
      try {
        socket = new WebSocket(marketWsUrl(marketId));
      } catch {
        setWsState("offline");
        return;
      }
      socket.onopen = () => {
        if (closed) return;
        attempt = 0;
        setWsState("live");
        const channels = ["market.status"];
        if (symbolForWs) channels.push(`book.${symbolForWs}`, `trades.${symbolForWs}`);
        if (accountId) channels.push("private.orders", "private.account");
        socket?.send(JSON.stringify({ type: "subscribe", channels }));
      };
      socket.onmessage = (event) => {
        if (closed) return;
        let msg: MarketWsMessage;
        try {
          msg = JSON.parse(String(event.data)) as MarketWsMessage;
        } catch {
          return;
        }
        if (!msg || typeof msg.channel !== "string") return;
        if (msg.channel === "market.status") {
          const status = parseMarketStatus(msg.data);
          if (!status) return;
          setData((prev) => {
            if (!prev.market || prev.marketId !== marketId) return prev;
            return {
              ...prev,
              market: {
                ...prev.market,
                status: status.status,
                phase: status.phase,
                trade_date: status.trade_date || prev.market.trade_date,
                phase_seq: status.phase_seq || prev.market.phase_seq,
              },
              markets: prev.markets.map((m) =>
                m.id === marketId
                  ? {
                      ...m,
                      status: status.status,
                      phase: status.phase,
                      trade_date: status.trade_date || m.trade_date,
                    }
                  : m,
              ),
            };
          });
          return;
        }
        if (symbolForWs && msg.channel === `book.${symbolForWs}`) {
          const bookData = parseBookData(msg.data);
          if (!bookData) return;
          setData((prev) => {
            if (prev.selectedSymbol !== symbolForWs) return prev;
            return {
              ...prev,
              book: {
                market_id: marketId,
                symbol: symbolForWs,
                seq: msg.seq,
                ts: msg.ts,
                prev_close:
                  bookData.prev_close ??
                  prev.book?.prev_close ??
                  prev.symbols.find((s) => s.symbol === symbolForWs)?.prev_close ??
                  0,
                last_price: bookData.last_price,
                bids: bookData.bids,
                asks: bookData.asks,
              },
            };
          });
          return;
        }
        if (symbolForWs && msg.channel === `trades.${symbolForWs}`) {
          const incoming = parseTradeTrades(msg.data);
          if (!incoming) return;
          setData((prev) =>
            prev.selectedSymbol !== symbolForWs
              ? prev
              : {
                  ...prev,
                  trades:
                    msg.type === "snapshot"
                      ? mergeTrades([], incoming, 50)
                      : mergeTrades(prev.trades, incoming, 50),
                },
          );
          return;
        }
        if (msg.channel === "private.orders" || msg.channel === "private.account") {
          refreshPersonalSoon();
        }
      };
      socket.onclose = () => {
        if (closed) return;
        socket = null;
        setWsState("reconnecting");
        attempt += 1;
        const delay = Math.min(8000, 500 * 2 ** Math.min(attempt, 4));
        retryTimer = setTimeout(connect, delay);
      };
    };

    connect();
    return () => {
      closed = true;
      if (retryTimer) clearTimeout(retryTimer);
      if (socket) {
        socket.onclose = null;
        socket.close();
      }
    };
  }, [data.marketId, accountId, symbolForWs, refreshPersonalSoon]);

  const join = useCallback(async (): Promise<ActionResult> => {
    const marketId = marketIdRef.current;
    if (!marketId) return { ok: false, error: "未选择赛季" };
    setBusy("join");
    setActionError(null);
    try {
      const key = `join-${marketId}-${Date.now().toString(36)}`;
      await marketApi.join(marketId, key);
      hasAccountRef.current = true;
      await refreshMarketData(marketId, selectedSymbolRef.current, true, true);
      return { ok: true };
    } catch (cause) {
      const msg = messageOf(cause, "加入赛季失败：请稍后重试。");
      setActionError(msg);
      return { ok: false, error: msg };
    } finally {
      setBusy(null);
    }
  }, [refreshMarketData]);

  const submitOrder = useCallback(
    async (input: OrderFormInput, symbol: string): Promise<ActionResult> => {
      const marketId = marketIdRef.current;
      if (!marketId) return { ok: false, error: "未选择赛季" };
      const checked = validateOrderForm(input);
      if (!checked.ok) {
        setActionError(checked.error);
        return { ok: false, error: checked.error };
      }
      setBusy("submit");
      setActionError(null);
      try {
        const order = await marketApi.submitOrder(marketId, {
          client_order_id: newClientOrderId(),
          symbol,
          side: checked.side,
          order_type: checked.orderType,
          tif: checked.tif,
          ...(checked.priceCents !== null ? { price: checked.priceCents } : {}),
          qty: checked.qty,
        });
        await refreshMarketData(marketId, selectedSymbolRef.current, true, true);
        if (order.status === "rejected") {
          const reason = order.reject_reason || order.status_label || "订单被拒绝";
          setActionError(reason);
          return { ok: false, error: reason, order };
        }
        return { ok: true, order };
      } catch (cause) {
        const msg = messageOf(cause, "下单失败：请稍后重试。");
        setActionError(msg);
        return { ok: false, error: msg };
      } finally {
        setBusy(null);
      }
    },
    [refreshMarketData],
  );

  const cancelOrder = useCallback(
    async (orderId: string): Promise<ActionResult> => {
      const marketId = marketIdRef.current;
      setBusy("cancel");
      setActionError(null);
      try {
        const key = `cancel-${orderId}-${Date.now().toString(36)}`;
        const order = await marketApi.cancelOrder(orderId, key);
        if (marketId) await refreshMarketData(marketId, selectedSymbolRef.current, true, true);
        return { ok: true, order };
      } catch (cause) {
        const msg = messageOf(cause, "撤单失败：请稍后重试。");
        setActionError(msg);
        if (marketId) await refreshMarketData(marketId, selectedSymbolRef.current, true, true);
        return { ok: false, error: msg };
      } finally {
        setBusy(null);
      }
    },
    [refreshMarketData],
  );

  const loadMore = useCallback(
    async (kind: "orders" | "fills" | "ledger") => {
      const marketId = marketIdRef.current;
      if (!marketId) return;
      const cursor = data.cursors[kind];
      if (!cursor) return;
      try {
        if (kind === "orders") {
          const res = await marketApi.orders(marketId, { cursor, limit: 100 });
          setData((prev) => ({
            ...prev,
            orders: [...prev.orders, ...res.items],
            cursors: { ...prev.cursors, orders: res.next_cursor },
          }));
        } else if (kind === "fills") {
          const res = await marketApi.fills(marketId, { cursor, limit: 100 });
          setData((prev) => ({
            ...prev,
            fills: [...prev.fills, ...res.items],
            cursors: { ...prev.cursors, fills: res.next_cursor },
          }));
        } else {
          const res = await marketApi.ledger(marketId, { cursor, limit: 100 });
          setData((prev) => ({
            ...prev,
            ledger: [...prev.ledger, ...res.items],
            cursors: { ...prev.cursors, ledger: res.next_cursor },
          }));
        }
      } catch (cause) {
        setActionError(messageOf(cause, "加载更多失败。"));
      }
    },
    [data.cursors],
  );

  const clearActionError = useCallback(() => setActionError(null), []);

  const memo = useMemo(
    () => ({ data, loading, refreshing, error, actionError, busy, wsState }),
    [data, loading, refreshing, error, actionError, busy, wsState],
  );

  return {
    ...memo,
    selectMarket,
    selectSymbol,
    refresh,
    join,
    submitOrder,
    cancelOrder,
    loadMore,
    clearActionError,
  };
}
