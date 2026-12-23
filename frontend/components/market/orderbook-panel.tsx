"use client";

import {
  aggressorLabel,
  centsToYuan,
  formatChangePct,
  formatQty,
  timeOf,
} from "@/lib/market";
import type { OrderbookView, SymbolInfo, TradeTapeItem } from "@/lib/market";

export function OrderbookPanel({
  symbolInfo,
  book,
  trades,
}: {
  symbolInfo: SymbolInfo | null;
  book: OrderbookView | null;
  trades: TradeTapeItem[];
}) {
  const asks = book ? [...book.asks].reverse() : [];
  const bids = book?.bids ?? [];
  const lastPrice = book?.last_price ?? symbolInfo?.last_price ?? null;
  const change = lastPrice !== null && symbolInfo ? lastPrice - symbolInfo.prev_close : null;

  return (
    <section aria-label="订单簿与成交" className="flex flex-col gap-4">
      <div className="rounded-[var(--radius)] border border-border">
        <div className="flex flex-wrap items-baseline justify-between gap-2 border-b border-border px-3 py-2">
          <div className="flex items-baseline gap-2">
            <h2 className="font-heading text-sm font-semibold">订单簿</h2>
            {symbolInfo ? (
              <span className="num text-xs text-ink-3">
                {symbolInfo.symbol} · {symbolInfo.display_name}
              </span>
            ) : null}
          </div>
          <div className="num flex items-baseline gap-2 text-sm">
            {lastPrice !== null ? (
              <>
                <span
                  className={
                    change === null || change === 0
                      ? "text-foreground"
                      : change > 0
                        ? "text-up"
                        : "text-down"
                  }
                >
                  {centsToYuan(lastPrice)}
                </span>
                {symbolInfo ? (
                  <span
                    className={
                      change === null || change === 0
                        ? "text-xs text-ink-3"
                        : change && change > 0
                          ? "text-xs text-up"
                          : "text-xs text-down"
                    }
                  >
                    {change !== null && change !== 0
                      ? `${change > 0 ? "▲" : "▼"} ${formatChangePct(symbolInfo.change_pct)}`
                      : "0.00%"}
                  </span>
                ) : null}
              </>
            ) : (
              <span className="text-xs text-ink-3">尚无成交</span>
            )}
          </div>
        </div>

        {!book ? (
          <div className="h-40 animate-pulse bg-muted/50" />
        ) : (
          <div className="grid grid-cols-[1fr_1fr] gap-0 text-xs">
            <div className="border-r border-border">
              <div className="grid grid-cols-3 px-3 py-1.5 text-[11px] text-ink-3">
                <span>卖档</span>
                <span className="text-right">价格（元）</span>
                <span className="text-right">数量（股）</span>
              </div>
              {asks.length === 0 ? (
                <p className="px-3 py-4 text-center text-ink-3">暂无卖单</p>
              ) : (
                asks.map((level) => (
                  <div
                    key={`ask-${level.price}`}
                    data-side="ask"
                    className="num grid grid-cols-3 px-3 py-[3px] text-right odd:bg-muted/40"
                  >
                    <span className="text-left text-ink-3">卖</span>
                    <span className="text-down">{centsToYuan(level.price)}</span>
                    <span>{formatQty(level.qty)}</span>
                  </div>
                ))
              )}
            </div>

            <div>
              <div className="grid grid-cols-3 px-3 py-1.5 text-[11px] text-ink-3">
                <span>买档</span>
                <span className="text-right">价格（元）</span>
                <span className="text-right">数量（股）</span>
              </div>
              {bids.length === 0 ? (
                <p className="px-3 py-4 text-center text-ink-3">暂无买单</p>
              ) : (
                bids.map((level) => (
                  <div
                    key={`bid-${level.price}`}
                    data-side="bid"
                    className="num grid grid-cols-3 px-3 py-[3px] text-right odd:bg-muted/40"
                  >
                    <span className="text-left text-ink-3">买</span>
                    <span className="text-up">{centsToYuan(level.price)}</span>
                    <span>{formatQty(level.qty)}</span>
                  </div>
                ))
              )}
            </div>
          </div>
        )}

        <div className="flex flex-wrap justify-between gap-2 border-t border-border px-3 py-1.5 text-[11px] text-ink-3">
          <span className="num">前收 {book ? centsToYuan(book.prev_close) : "—"}</span>
          <span className="num">
            订单簿序号 {book?.seq ?? "—"} · 已去重按价格聚合，非实时逐笔档位
          </span>
        </div>
      </div>

      <div className="rounded-[var(--radius)] border border-border">
        <div className="flex items-baseline justify-between border-b border-border px-3 py-2">
          <h2 className="font-heading text-sm font-semibold">最新成交</h2>
          <span className="text-[11px] text-ink-3">最多显示最近 50 笔</span>
        </div>
        {trades.length === 0 ? (
          <p className="px-3 py-5 text-center text-sm text-ink-2">暂无成交。</p>
        ) : (
          <div className="max-h-[260px] overflow-y-auto">
            <table className="w-full text-xs">
              <thead className="sticky top-0 bg-card">
                <tr className="border-b border-border text-ink-2">
                  <th scope="col" className="px-3 py-1.5 text-left font-normal">
                    时间
                  </th>
                  <th scope="col" className="px-3 py-1.5 text-right font-normal">
                    价格（元）
                  </th>
                  <th scope="col" className="px-3 py-1.5 text-right font-normal">
                    数量（股）
                  </th>
                  <th scope="col" className="px-3 py-1.5 text-right font-normal">
                    方向
                  </th>
                </tr>
              </thead>
              <tbody>
                {trades.slice(0, 30).map((t) => (
                  <tr key={t.trade_id} className="num h-[30px] border-b border-border last:border-b-0">
                    <td className="px-3 text-ink-3">{timeOf(t.created_at)}</td>
                    <td className="px-3 text-right">{centsToYuan(t.price)}</td>
                    <td className="px-3 text-right">{formatQty(t.qty)}</td>
                    <td
                      className={`px-3 text-right ${
                        t.aggressor_side === "buy"
                          ? "text-up"
                          : t.aggressor_side === "sell"
                            ? "text-down"
                            : "text-ink-2"
                      }`}
                    >
                      {aggressorLabel(t.aggressor_side)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </section>
  );
}
