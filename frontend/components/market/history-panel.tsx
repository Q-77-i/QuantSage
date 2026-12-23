"use client";

import { useEffect, useState } from "react";

import { MarketApiError, marketApi } from "@/lib/market-api";
import {
  centsToYuan,
  formatRatio,
  formatSharpe,
  marketStatusLabel,
  strategyShortId,
  summarizeSeasons,
} from "@/lib/market";
import type { SeasonPerformanceView } from "@/lib/market";

function messageOf(cause: unknown, fallback: string): string {
  return cause instanceof MarketApiError ? cause.message : fallback;
}

export function HistoryPanel({
  currentMarketId,
  onOpenMarket,
}: {
  currentMarketId?: string | null;
  onOpenMarket: (marketId: string, view: "season-report" | "terminal") => void;
}) {
  const [items, setItems] = useState<SeasonPerformanceView[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let alive = true;
    setLoading(true);
    void (async () => {
      try {
        const res = await marketApi.seasons();
        if (!alive) return;
        setItems(res.items);
        setError(null);
      } catch (cause) {
        if (!alive) return;
        setError(messageOf(cause, "历史赛季加载失败"));
      } finally {
        if (alive) setLoading(false);
      }
    })();
    return () => {
      alive = false;
    };
  }, []);

  if (loading) {
    return <div className="mt-4 h-48 animate-pulse rounded-[var(--radius)] border border-border bg-muted/60" />;
  }
  if (error) {
    return (
      <p role="alert" className="mt-4 rounded-[var(--radius)] border border-destructive/40 bg-destructive/10 px-3 py-2 text-sm text-destructive">
        {error}
      </p>
    );
  }
  if (items.length === 0) {
    return (
      <p className="mt-4 rounded-[var(--radius)] border border-dashed border-border px-4 py-8 text-center text-sm text-ink-2">
        还没有参与任何赛季。
      </p>
    );
  }

  const summary = summarizeSeasons(items);
  return (
    <section aria-label="历史赛季" className="mt-4">
      <dl className="grid grid-cols-2 gap-4 border-b border-border pb-4 sm:grid-cols-4">
        <div>
          <dt className="text-xs text-ink-3">参与赛季</dt>
          <dd className="num mt-1 font-heading text-xl font-semibold">{summary.count}</dd>
        </div>
        <div>
          <dt className="text-xs text-ink-3">已结算 / 归档</dt>
          <dd className="num mt-1 font-heading text-xl font-semibold">{summary.settledCount}</dd>
        </div>
        <div>
          <dt className="text-xs text-ink-3">平均绝对收益</dt>
          <dd className="num mt-1 font-heading text-xl font-semibold">
            {formatRatio(summary.avgAbsolute, 2, true)}
          </dd>
        </div>
        <div>
          <dt className="text-xs text-ink-3">平均归一化收益（样本充足赛季）</dt>
          <dd className="num mt-1 font-heading text-xl font-semibold">
            {formatRatio(summary.avgNormalized, 2, true)}
          </dd>
        </div>
      </dl>
      <p className="mt-2 text-xs text-ink-3">
        平均值为简单算术平均，受实际入市时间影响；归一化收益仅统计样本充足的赛季。
      </p>

      <div className="mt-4 overflow-x-auto rounded-[var(--radius)] border border-border">
        <table className="w-full text-xs">
          <thead>
            <tr className="border-b border-border text-ink-2">
              {["赛季", "入市日", "初始资金", "期末权益", "绝对收益", "归一化收益", "活跃 / 赛季日", "最大回撤", "夏普", "胜率", "换手", "费用", "策略", "操作"].map((head) => (
                <th key={head} scope="col" className="px-2.5 py-2 text-left font-normal whitespace-nowrap">
                  {head}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {items.map((item) => {
              const current = item.market_id === currentMarketId;
              return (
                <tr
                  key={item.market_id}
                  data-season-market={item.market_id}
                  className={`h-[38px] border-b border-border last:border-b-0 hover:bg-muted/40 ${
                    current ? "border-l-2 border-l-brand bg-brand/5" : ""
                  }`}
                >
                  <td className="px-2.5">
                    <span className="flex flex-wrap items-center gap-1.5">
                      <span>{item.name}</span>
                      <span className="rounded-[var(--radius)] border border-border px-1 py-0.5 text-[10px] text-ink-3">
                        {marketStatusLabel(item.status)}
                      </span>
                      {current ? <span className="text-[10px] text-brand">当前</span> : null}
                    </span>
                  </td>
                  <td className="num px-2.5 whitespace-nowrap">{item.entry_trade_date}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(item.initial_capital_cents)}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(item.equity_cents)}</td>
                  <td className="num px-2.5 text-right">{formatRatio(item.absolute_return, 2, true)}</td>
                  <td className="num px-2.5 text-right">
                    {formatRatio(item.normalized_return, 2, true)}
                    {!item.sample_sufficient ? (
                      <span className="ml-1 rounded-[var(--radius)] border border-warn/40 px-1 py-0.5 text-[10px] text-warn">
                        样本不足
                      </span>
                    ) : null}
                  </td>
                  <td className="num px-2.5 text-right whitespace-nowrap">{item.active_days}/{item.season_days}</td>
                  <td className="num px-2.5 text-right">{formatRatio(item.drawdown, 2, false)}</td>
                  <td className="num px-2.5 text-right">{formatSharpe(item.sharpe)}</td>
                  <td className="num px-2.5 text-right">{formatRatio(item.win_rate, 2, false)}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(item.turnover_cents)}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(item.fees_paid_cents)}</td>
                  <td className="px-2.5 whitespace-nowrap">
                    {item.strategy_id
                      ? `${strategyShortId(item.strategy_id)} v${item.strategy_version ?? "—"}`
                      : "—"}
                  </td>
                  <td className="px-2.5 whitespace-nowrap">
                    {item.settlement_id ? (
                      <button
                        type="button"
                        onClick={() => onOpenMarket(item.market_id, "season-report")}
                        className="rounded-[var(--radius)] border border-border px-2 py-0.5 text-[11px] hover:bg-muted"
                      >
                        查看报告
                      </button>
                    ) : (
                      <button
                        type="button"
                        onClick={() => onOpenMarket(item.market_id, "terminal")}
                        className="rounded-[var(--radius)] border border-border px-2 py-0.5 text-[11px] hover:bg-muted"
                      >
                        进入终端
                      </button>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </section>
  );
}
