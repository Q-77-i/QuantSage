"use client";

import { Select } from "@/components/ui/form-controls";
import {
  marketStatusLabel,
  phaseLabel,
} from "@/lib/market";
import type { MarketDetail, MarketSummary } from "@/lib/market";
import type { WsState } from "@/components/market/use-market-terminal";

const WS_LABELS: Record<WsState, string> = {
  connecting: "连接中",
  live: "实时",
  reconnecting: "重连中",
  offline: "离线（轮询）",
};

export function MarketHeader({
  markets,
  marketId,
  market,
  onSelectMarket,
  onRefresh,
  refreshing,
  wsState,
}: {
  markets: MarketSummary[];
  marketId: string | null;
  market: MarketDetail | null;
  onSelectMarket: (id: string) => void;
  onRefresh: () => void;
  refreshing: boolean;
  wsState: WsState;
}) {
  return (
    <header className="flex flex-wrap items-end justify-between gap-x-6 gap-y-3 border-b border-border pb-4">
      <div className="min-w-0">
        <h1 className="font-heading text-xl font-semibold">共享市场</h1>
        <p className="mt-1 text-sm text-ink-3">
          多人机共享模拟订单簿：真人与 AI 同场模拟交易，非实盘。涨跌停、整手 100 股、T+1
          与费用按统一规则执行。
        </p>
      </div>

      <div className="flex flex-wrap items-center gap-3 text-sm">
        <label className="flex items-center gap-2 text-xs text-ink-3">
          赛季
          <Select
            aria-label="选择赛季"
            value={marketId ?? ""}
            onChange={(event) => onSelectMarket(event.target.value)}
            className="w-[15rem]"
            disabled={!markets.length}
          >
            {markets.length === 0 ? <option value="">暂无赛季</option> : null}
            {markets.map((m) => (
              <option key={m.id} value={m.id}>
                {m.name}（{m.season_label || `S${m.season_no}`} · {marketStatusLabel(m.status)}）
              </option>
            ))}
          </Select>
        </label>

        {market ? (
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <span
              data-market-status={market.status}
              className="rounded-[var(--radius)] border border-border px-2 py-1 text-foreground"
            >
              {marketStatusLabel(market.status)} · {phaseLabel(market.phase)}
            </span>
            <span className="num text-ink-3">
              交易日 {market.trade_date} · 剩余 {market.trading_days_remaining} 个交易日
            </span>
          </div>
        ) : null}

        <button
          type="button"
          onClick={onRefresh}
          disabled={refreshing || !marketId}
          className="h-8 rounded-[var(--radius)] border border-border px-3 text-xs hover:bg-muted disabled:opacity-50"
        >
          {refreshing ? "刷新中…" : "刷新"}
        </button>
        <span
          data-ws-state={wsState}
          className={`text-xs ${wsState === "live" ? "text-brand" : "text-ink-3"}`}
          title="订单簿与成交走 WebSocket；断开时自动退避重连并轮询兜底"
        >
          {WS_LABELS[wsState]}
        </span>
      </div>
    </header>
  );
}
