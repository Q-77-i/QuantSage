"use client";

import { useMemo } from "react";

import { AccountStrip } from "@/components/market/account-strip";
import { DataTabs } from "@/components/market/data-tabs";
import { MarketHeader } from "@/components/market/market-header";
import { OrderTicket } from "@/components/market/order-ticket";
import { OrderbookPanel } from "@/components/market/orderbook-panel";
import { SymbolList } from "@/components/market/symbol-list";
import { useMarketTerminal } from "@/components/market/use-market-terminal";
import type { OrderFormInput } from "@/lib/market";

export function MarketTerminal({ initialMarketId }: { initialMarketId?: string | null }) {
  const terminal = useMarketTerminal(initialMarketId);
  const { data } = terminal;
  const symbolInfo = useMemo(
    () => data.symbols.find((s) => s.symbol === data.selectedSymbol) ?? null,
    [data.symbols, data.selectedSymbol],
  );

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
    </main>
  );
}
