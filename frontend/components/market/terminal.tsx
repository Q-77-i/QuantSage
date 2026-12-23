"use client";

import { useEffect, useMemo, useState } from "react";

import { AccountStrip } from "@/components/market/account-strip";
import { DataTabs } from "@/components/market/data-tabs";
import { HistoryPanel } from "@/components/market/history-panel";
import { LeaderboardPanel } from "@/components/market/leaderboard-panel";
import { MarketHeader } from "@/components/market/market-header";
import { MarketEquityPanel, MarketKlinePanel } from "@/components/market/market-charts";
import { MarketTabs, parseMarketView } from "@/components/market/market-tabs";
import type { MarketView } from "@/components/market/market-tabs";
import { OrderTicket } from "@/components/market/order-ticket";
import { OrderbookPanel } from "@/components/market/orderbook-panel";
import { ParticipantsPanel } from "@/components/market/participants-panel";
import { SeasonReportPanel } from "@/components/market/season-report-panel";
import { StrategyBindingPanel } from "@/components/market/strategy-binding-panel";
import { SymbolList } from "@/components/market/symbol-list";
import { useMarketTerminal } from "@/components/market/use-market-terminal";
import type { OrderFormInput } from "@/lib/market";

export function MarketTerminal({
  initialMarketId,
  initialView,
}: {
  initialMarketId?: string | null;
  initialView?: string | null;
}) {
  const terminal = useMarketTerminal(initialMarketId);
  const { data } = terminal;
  const [view, setView] = useState<MarketView>(() => parseMarketView(initialView));
  const symbolInfo = useMemo(
    () => data.symbols.find((s) => s.symbol === data.selectedSymbol) ?? null,
    [data.symbols, data.selectedSymbol],
  );

  // 视图 / 赛季写入 URL，便于深链分享（replaceState 不触发路由重载）。
  useEffect(() => {
    if (typeof window === "undefined") return;
    const params = new URLSearchParams(window.location.search);
    // Do not erase a deep-linked `market` before the markets list resolves:
    // deleting it would feed null back through useSearchParams and let the
    // terminal fall back to the first active season.
    if (data.marketId) params.set("market", data.marketId);
    if (view === "terminal") params.delete("view");
    else params.set("view", view);
    const query = params.toString();
    window.history.replaceState(null, "", `${window.location.pathname}${query ? `?${query}` : ""}`);
  }, [view, data.marketId]);

  const openMarketView = (marketId: string, nextView: "season-report" | "terminal") => {
    terminal.selectMarket(marketId);
    setView(nextView);
  };

  const terminalBody = (
    <>
      <div className="mt-4 flex flex-col gap-4">
        <AccountStrip
          account={data.account}
          onJoin={() => void terminal.join()}
          busy={terminal.busy}
          canJoin={Boolean(data.marketId)}
        />

        {data.market ? (
          <>
            <div className="grid gap-4 lg:grid-cols-[300px_minmax(0,1fr)_360px]">
              <SymbolList
                symbols={data.symbols}
                selectedSymbol={data.selectedSymbol}
                onSelect={terminal.selectSymbol}
              />
              <OrderbookPanel
                symbolInfo={symbolInfo}
                book={data.book}
                trades={data.trades}
              />
              <OrderTicket
                symbolInfo={symbolInfo}
                marketPhase={data.market.phase}
                hasAccount={data.account !== null}
                busy={terminal.busy}
                actionError={terminal.actionError}
                onSubmit={(input: OrderFormInput, symbol: string) => terminal.submitOrder(input, symbol)}
              />
            </div>

            <div className="grid gap-4 lg:grid-cols-2">
              <MarketKlinePanel
                marketId={data.marketId}
                symbol={data.selectedSymbol}
                displayName={symbolInfo?.display_name}
              />
              <MarketEquityPanel marketId={data.marketId} hasAccount={data.account !== null} />
            </div>

            <DataTabs
              positions={data.positions}
              orders={data.orders}
              fills={data.fills}
              ledger={data.ledger}
              cursors={{
                orders: data.cursors.orders,
                fills: data.cursors.fills,
                ledger: data.cursors.ledger,
              }}
              busy={terminal.busy}
              onCancel={(orderId) => void terminal.cancelOrder(orderId)}
              onLoadMore={(kind) => void terminal.loadMore(kind)}
            />
          </>
        ) : terminal.loading ? (
          <div className="h-64 animate-pulse rounded-[var(--radius)] border border-border bg-muted/60" />
        ) : (
          <p className="rounded-[var(--radius)] border border-dashed border-border px-4 py-8 text-center text-sm text-ink-2">
            暂无可用的共享市场赛季。赛季创建后会出现在这里。
          </p>
        )}
      </div>
    </>
  );

  const renderView = () => {
    if (view === "terminal") return terminalBody;
    if (view === "history") {
      return <HistoryPanel currentMarketId={data.marketId} onOpenMarket={openMarketView} />;
    }
    if (!data.marketId) {
      return terminal.loading ? (
        <div className="mt-4 h-48 animate-pulse rounded-[var(--radius)] border border-border bg-muted/60" />
      ) : (
        <p className="mt-4 rounded-[var(--radius)] border border-dashed border-border px-4 py-8 text-center text-sm text-ink-2">
          暂无可用的共享市场赛季。赛季创建后会出现在这里。
        </p>
      );
    }
    switch (view) {
      case "leaderboard":
        return (
          <LeaderboardPanel
            marketId={data.marketId}
            currentAccountId={data.account?.account_id ?? null}
          />
        );
      case "season-report":
        return (
          <SeasonReportPanel
            marketId={data.marketId}
            market={data.market}
            onGoTerminal={() => setView("terminal")}
          />
        );
      case "bindings":
        return (
          <StrategyBindingPanel
            marketId={data.marketId}
            account={data.account}
            onGoTerminal={() => setView("terminal")}
          />
        );
      case "participants":
        return <ParticipantsPanel marketId={data.marketId} />;
      default:
        return null;
    }
  };

  return (
    <main className="mx-auto max-w-[1400px] px-4 py-6">
      <MarketHeader
        markets={data.markets}
        marketId={data.marketId}
        market={data.market}
        onSelectMarket={terminal.selectMarket}
        onRefresh={() => void terminal.refresh()}
        refreshing={terminal.refreshing}
        wsState={terminal.wsState}
      />

      <MarketTabs view={view} onChange={setView} />

      {terminal.error ? (
        <p
          role="alert"
          className="mt-4 flex flex-wrap items-center gap-2 rounded-[var(--radius)] border border-destructive/40 bg-destructive/10 px-3 py-2 text-sm text-destructive"
        >
          {terminal.error}
          <button
            type="button"
            onClick={() => {
              if (data.marketId) void terminal.refresh();
              else window.location.reload();
            }}
            className="underline"
          >
            重试
          </button>
        </p>
      ) : null}

      {renderView()}
    </main>
  );
}
