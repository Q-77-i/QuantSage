"use client";

import { LineChart } from "echarts/charts";
import { GridComponent, TooltipComponent } from "echarts/components";
import * as echarts from "echarts/core";
import type { EChartsCoreOption } from "echarts/core";
import { CanvasRenderer } from "echarts/renderers";
import { useTheme } from "next-themes";
import { useEffect, useMemo, useState } from "react";

import { CandlestickChart } from "@/components/backtest/candlestick-chart";
import { useEChart } from "@/components/ui/use-echart";
import { MarketApiError, marketApi } from "@/lib/market-api";
import {
  barsFromMarketBars,
  centsToYuan,
  formatQty,
  formatRatio,
  formatSharpe,
} from "@/lib/market";
import type { EquityPoint, MarketBarView } from "@/lib/market";
import { CHART_FONT, chartTokens } from "@/lib/chart-theme";
import type { ChartTokens } from "@/lib/chart-theme";
import type { Bar } from "@/lib/types";

echarts.use([LineChart, GridComponent, TooltipComponent, CanvasRenderer]);

const EMPTY_TRADES: never[] = [];

function messageOf(cause: unknown, fallback: string): string {
  return cause instanceof MarketApiError ? cause.message : fallback;
}

function PanelShell({
  title,
  hint,
  asTable,
  onToggleTable,
  canToggle,
  loading,
  error,
  empty,
  children,
}: {
  title: string;
  hint: string;
  asTable: boolean;
  onToggleTable: () => void;
  canToggle: boolean;
  loading: boolean;
  error: string | null;
  empty: string | null;
  children?: React.ReactNode;
}) {
  return (
    <section aria-label={title} className="border-t border-border pt-4">
      <header className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
        <h2 className="font-heading text-base font-semibold">{title}</h2>
        <div className="flex items-center gap-2">
          <p className="text-xs text-ink-3">{hint}</p>
          {canToggle ? (
            <button
              type="button"
              onClick={onToggleTable}
              className="h-7 rounded-[var(--radius)] border border-border px-2 text-xs hover:bg-muted"
            >
              {asTable ? "看图" : "看表格"}
            </button>
          ) : null}
        </div>
      </header>
      <div className="relative mt-3 h-[300px] overflow-hidden rounded-[var(--radius)] border border-border bg-chart-surface">
        {loading ? (
          <div className="absolute inset-0 animate-pulse bg-muted/60" />
        ) : error ? (
          <p role="alert" className="absolute inset-0 flex items-center justify-center px-6 text-center text-sm text-destructive">
            {error}
          </p>
        ) : empty ? (
          <p className="absolute inset-0 flex items-center justify-center px-6 text-center text-sm text-ink-2">
            {empty}
          </p>
        ) : (
          children
        )}
      </div>
    </section>
  );
}

export function MarketKlinePanel({
  marketId,
  symbol,
  displayName,
}: {
  marketId: string | null;
  symbol: string | null;
  displayName?: string;
}) {
  const [items, setItems] = useState<MarketBarView[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [asTable, setAsTable] = useState(false);

  useEffect(() => {
    if (!marketId || !symbol) {
      setItems([]);
      setLoading(false);
      return;
    }
    let alive = true;
    setLoading(true);
    void (async () => {
      try {
        const res = await marketApi.bars(marketId, symbol, "1d");
        if (!alive) return;
        setItems(res.items);
        setError(null);
      } catch (cause) {
        if (!alive) return;
        setError(messageOf(cause, "日 K 线加载失败"));
      } finally {
        if (alive) setLoading(false);
      }
    })();
    return () => {
      alive = false;
    };
  }, [marketId, symbol]);

  const chartBars: Bar[] = useMemo(
    () =>
      barsFromMarketBars(items).map((bar, index) => ({
        ...bar,
        volume: items[index]?.volume ?? null,
        is_suspended: false,
      })),
    [items],
  );

  const hasData = items.length > 0;
  const empty = !symbol
    ? "请选择标的"
    : hasData
      ? null
      : "尚无成交形成的日线";

  return (
    <PanelShell
      title={`日 K 线${symbol ? ` · ${symbol}${displayName ? ` ${displayName}` : ""}` : ""}`}
      hint="模拟日线 · 单位：元 · 阳线空心 / 阴线实心"
      asTable={asTable}
      onToggleTable={() => setAsTable((v) => !v)}
      canToggle={!loading && !error && hasData}
      loading={loading}
      error={error}
      empty={!asTable ? empty : null}
    >
      {asTable ? (
        <div key="kline-table" className="absolute inset-0 overflow-auto">
          <table className="w-full text-xs">
            <thead>
              <tr className="sticky top-0 z-10 border-b border-border bg-background text-ink-2">
                {["交易日", "开", "高", "低", "收", "成交量（股）"].map((head) => (
                  <th key={head} scope="col" className="px-2.5 py-2 text-left font-normal whitespace-nowrap">
                    {head}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {[...items].reverse().map((bar) => (
                <tr key={bar.time} className="h-[32px] border-b border-border last:border-b-0">
                  <td className="num px-2.5">{bar.time}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(bar.open)}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(bar.high)}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(bar.low)}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(bar.close)}</td>
                  <td className="num px-2.5 text-right">{formatQty(bar.volume)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <CandlestickChart bars={chartBars} trades={EMPTY_TRADES} openPosition={null} />
      )}
    </PanelShell>
  );
}

function buildEquityOption(points: EquityPoint[], t: ChartTokens): EChartsCoreOption {
  const dates = points.map((p) => p.trade_date);
  const equities = points.map((p) => p.equity_cents / 100);
  return {
    animation: false,
    textStyle: { fontFamily: CHART_FONT },
    grid: { left: 76, right: 18, top: 18, bottom: 28 },
    tooltip: {
      trigger: "axis",
      backgroundColor: t.surface,
      borderColor: t.grid,
      textStyle: { color: t.ink, fontFamily: CHART_FONT, fontSize: 12 },
      axisPointer: { type: "line", lineStyle: { color: t.axis } },
      formatter: (params: unknown) => {
        const list = Array.isArray(params) ? params : [params];
        const first = list[0] as { dataIndex?: number } | undefined;
        const index = first?.dataIndex ?? -1;
        const point = index >= 0 ? points[index] : undefined;
        if (!point) return "";
        const lines = [
          `<div>${point.trade_date}</div>`,
          `<div>权益：${centsToYuan(point.equity_cents)} 元</div>`,
          `<div>绝对收益：${formatRatio(point.absolute_return, 2, true)}</div>`,
          `<div>归一化收益：${formatRatio(point.normalized_return, 2, true)}</div>`,
          `<div>回撤：${formatRatio(point.drawdown, 2, false)}</div>`,
        ];
        return lines.join("");
      },
    },
    xAxis: {
      type: "category",
      data: dates,
      axisLine: { lineStyle: { color: t.grid } },
      axisLabel: { color: t.axis, fontSize: 11 },
      axisTick: { show: false },
    },
    yAxis: {
      type: "value",
      scale: true,
      splitLine: { lineStyle: { color: t.grid } },
      axisLine: { show: false },
      axisLabel: { color: t.axis, fontSize: 11 },
    },
    series: [
      {
        type: "line",
        name: "账户权益",
        data: equities,
        showSymbol: false,
        lineStyle: { width: 2, color: t.series1 },
        itemStyle: { color: t.series1 },
      },
    ],
  };
}

export function MarketEquityPanel({
  marketId,
  hasAccount,
}: {
  marketId: string | null;
  hasAccount: boolean;
}) {
  const isDark = useTheme().resolvedTheme === "dark";
  const [points, setPoints] = useState<EquityPoint[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [asTable, setAsTable] = useState(false);

  useEffect(() => {
    if (!marketId || !hasAccount) {
      setPoints([]);
      setLoading(false);
      return;
    }
    let alive = true;
    setLoading(true);
    void (async () => {
      try {
        const res = await marketApi.equity(marketId, { limit: 500 });
        if (!alive) return;
        setPoints(res.items);
        setError(null);
      } catch (cause) {
        if (!alive) return;
        setError(messageOf(cause, "净值曲线加载失败"));
      } finally {
        if (alive) setLoading(false);
      }
    })();
    return () => {
      alive = false;
    };
  }, [marketId, hasAccount]);

  const drawable = points.length >= 2;
  const option = useMemo(
    () => (drawable ? buildEquityOption(points, chartTokens(isDark)) : null),
    [points, drawable, isDark],
  );
  const { hostRef } = useEChart(option);

  const empty = !hasAccount
    ? "加入赛季后显示每日权益曲线"
    : points.length === 0
      ? "收盘后生成每日权益快照"
      : points.length === 1
        ? "只有一个日终权益点，推进到下一交易日后可查看曲线"
        : null;

  return (
    <PanelShell
      title="我的净值曲线"
      hint="每日日终权益 · 单序列 · 单位：元"
      asTable={asTable}
      onToggleTable={() => setAsTable((v) => !v)}
      canToggle={!loading && !error && points.length > 0}
      loading={loading}
      error={error}
      empty={!asTable ? empty : null}
    >
      {asTable ? (
        <div key="equity-table" className="absolute inset-0 overflow-auto">
          <table className="w-full text-xs">
            <thead>
              <tr className="sticky top-0 z-10 border-b border-border bg-background text-ink-2">
                {["交易日", "权益（元）", "绝对收益", "归一化收益", "回撤", "夏普"].map((head) => (
                  <th key={head} scope="col" className="px-2.5 py-2 text-left font-normal whitespace-nowrap">
                    {head}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {[...points].reverse().map((point) => (
                <tr key={point.trade_date} className="h-[32px] border-b border-border last:border-b-0">
                  <td className="num px-2.5">{point.trade_date}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(point.equity_cents)}</td>
                  <td className="num px-2.5 text-right">{formatRatio(point.absolute_return, 2, true)}</td>
                  <td className="num px-2.5 text-right">{formatRatio(point.normalized_return, 2, true)}</td>
                  <td className="num px-2.5 text-right">{formatRatio(point.drawdown, 2, false)}</td>
                  <td className="num px-2.5 text-right">{formatSharpe(point.sharpe)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : drawable ? (
        <div
          key="equity-chart"
          ref={hostRef}
          className="absolute inset-0"
          role="img"
          aria-label={`账户每日权益曲线，共 ${points.length} 个交易日`}
        />
      ) : null}
    </PanelShell>
  );
}
