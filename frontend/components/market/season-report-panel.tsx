"use client";

import { useEffect, useState } from "react";

import { LeaderboardTable } from "@/components/market/leaderboard-table";
import { MarketApiError, marketApi } from "@/lib/market-api";
import {
  aiLabel,
  centsToYuan,
  formatQty,
  formatRatio,
  formatSharpe,
  marketStatusLabel,
  ownerTypeLabel,
  stampOf,
  strategyShortId,
} from "@/lib/market";
import type { MarketDetail, SettlementReportEnvelope } from "@/lib/market";

function messageOf(cause: unknown, fallback: string): string {
  return cause instanceof MarketApiError ? cause.message : fallback;
}

const BOARD_TABS: { key: "total" | "human" | "ai"; label: string }[] = [
  { key: "total", label: "总榜" },
  { key: "human", label: "真人榜" },
  { key: "ai", label: "AI 榜" },
];

export function SeasonReportPanel({
  marketId,
  market,
  onGoTerminal,
}: {
  marketId: string;
  market: MarketDetail | null;
  onGoTerminal: () => void;
}) {
  const [envelope, setEnvelope] = useState<SettlementReportEnvelope | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notSettled, setNotSettled] = useState(false);
  const [board, setBoard] = useState<"total" | "human" | "ai">("total");
  const [copyState, setCopyState] = useState<string | null>(null);
  const [expandedAccounts, setExpandedAccounts] = useState(false);

  useEffect(() => {
    let alive = true;
    setLoading(true);
    setEnvelope(null);
    setError(null);
    setNotSettled(false);
    if (!marketId) {
      setLoading(false);
      return;
    }
    void (async () => {
      try {
        const res = await marketApi.settlementReport(marketId);
        if (!alive) return;
        setEnvelope(res);
      } catch (cause) {
        if (!alive) return;
        if (cause instanceof MarketApiError && (cause.status === 409 || cause.code === "SEASON_NOT_SETTLED")) {
          setNotSettled(true);
        } else if (cause instanceof MarketApiError && cause.status === 404) {
          setNotSettled(true);
        } else {
          setError(messageOf(cause, "赛季报告加载失败"));
        }
      } finally {
        if (alive) setLoading(false);
      }
    })();
    return () => {
      alive = false;
    };
  }, [marketId]);

  if (loading) {
    return <div className="mt-4 h-64 animate-pulse rounded-[var(--radius)] border border-border bg-muted/60" />;
  }
  if (error) {
    return (
      <p role="alert" className="mt-4 rounded-[var(--radius)] border border-destructive/40 bg-destructive/10 px-3 py-2 text-sm text-destructive">
        {error}
      </p>
    );
  }
  if (notSettled || !envelope) {
    return (
      <section aria-label="赛季报告" className="mt-4 rounded-[var(--radius)] border border-dashed border-border px-4 py-8 text-center">
        <p className="text-sm text-ink-2">
          赛季结算后才会生成不可变报告；当前市场状态：{market ? marketStatusLabel(market.status) : "未知"}。
        </p>
        <p className="mt-1 text-xs text-ink-3">结算报告包含报告哈希、全量对账结果、排行榜快照与市场统计。</p>
        <button
          type="button"
          onClick={onGoTerminal}
          className="mt-4 h-8 rounded-[var(--radius)] border border-border px-3 text-xs hover:bg-muted"
        >
          去交易终端
        </button>
      </section>
    );
  }

  const report = envelope.report;
  const accounts = report.accounts ?? [];
  const symbols = report.market?.symbols ?? [];
  const boards = report.leaderboards ?? {};
  const boardRows = boards[board] ?? [];
  const alertsByType = report.surveillance?.alerts_by_type ?? {};
  const recon = report.reconciliation ?? {};
  const checks = recon.checks ?? {};

  const copyHash = async () => {
    try {
      await navigator.clipboard.writeText(envelope.report_hash);
      setCopyState("已复制");
    } catch {
      setCopyState("复制失败，请手动选择");
    }
  };

  return (
    <section aria-label="赛季报告" className="mt-4 flex flex-col gap-6">
      <header className="border-b border-border pb-4">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <h2 className="font-heading text-lg font-semibold">
            {report.name} · 赛季结算报告
          </h2>
          <span className="rounded-[var(--radius)] border border-border px-2 py-0.5 text-xs text-ink-2">
            {market?.status === "archived" ? "已归档 · 历史只读" : "已结算 · 不可变报告"}
          </span>
        </div>
        <dl className="mt-3 grid grid-cols-2 gap-x-6 gap-y-2 text-xs sm:grid-cols-4">
          <div>
            <dt className="text-ink-3">赛季编号</dt>
            <dd className="num">{report.season_no}（{report.season_label || `S${report.season_no}`}）</dd>
          </div>
          <div>
            <dt className="text-ink-3">起止日期</dt>
            <dd className="num">{report.start_date} ~ {report.end_date}</dd>
          </div>
          <div>
            <dt className="text-ink-3">交易日数</dt>
            <dd className="num">{report.trading_days}</dd>
          </div>
          <div>
            <dt className="text-ink-3">结算时间</dt>
            <dd className="num">{stampOf(envelope.settled_at)}</dd>
          </div>
          <div>
            <dt className="text-ink-3">生成人</dt>
            <dd className="num">{envelope.generated_by}</dd>
          </div>
          <div>
            <dt className="text-ink-3">排序口径</dt>
            <dd>{report.ranking_metric}</dd>
          </div>
          <div className="col-span-2">
            <dt className="text-ink-3">报告哈希（SHA-256）</dt>
            <dd className="flex flex-wrap items-start gap-2">
              <code data-report-hash className="num text-[11px] break-all">{envelope.report_hash}</code>
              <button
                type="button"
                onClick={() => void copyHash()}
                className="h-6 shrink-0 rounded-[var(--radius)] border border-border px-2 text-[11px] hover:bg-muted"
              >
                复制哈希
              </button>
              {copyState ? <span className="text-[11px] text-ink-3">{copyState}</span> : null}
            </dd>
          </div>
        </dl>
      </header>

      <div className="grid gap-4 md:grid-cols-2">
        <section aria-label="对账摘要" className="border-t border-border pt-3">
          <h3 className="font-heading text-sm font-semibold">结算对账</h3>
          <p className="mt-2 text-sm">
            结果：
            <span
              data-reconciliation={recon.passed ? "passed" : "failed"}
              className={`ml-1 inline-flex rounded-[var(--radius)] border px-1.5 py-0.5 text-xs ${
                recon.passed ? "border-border text-foreground" : "border-destructive/40 text-destructive"
              }`}
            >
              {recon.passed ? "通过（0 差异）" : "未通过"}
            </span>
          </p>
          <p className="num mt-1 text-xs text-ink-3">
            对账 run：{recon.run_id || "—"} · 交易日：{recon.trade_date || "—"}
          </p>
          {Object.keys(checks).length > 0 ? (
            <p className="num mt-2 text-xs text-ink-2">
              {Object.entries(checks)
                .map(([key, value]) => `${key}: ${value}`)
                .join(" · ")}
            </p>
          ) : null}
        </section>

        <section aria-label="市场统计" className="border-t border-border pt-3">
          <h3 className="font-heading text-sm font-semibold">市场统计</h3>
          <p className="num mt-2 text-sm">
            成交 <span>{formatQty(report.market?.trade_count ?? 0)}</span> 笔 ·{" "}
            <span>{formatQty(report.market?.volume ?? 0)}</span> 股 ·{" "}
            <span>{centsToYuan(report.market?.amount_cents ?? 0)}</span> 元
          </p>
          <div className="mt-2 overflow-x-auto rounded-[var(--radius)] border border-border">
            <table className="w-full text-xs">
              <thead>
                <tr className="border-b border-border text-ink-2">
                  {["标的", "首日前收（元）", "最后收盘（元）", "成交量（股）", "成交额（元）", "笔数"].map((h) => (
                    <th key={h} scope="col" className="px-2.5 py-2 text-left font-normal whitespace-nowrap">{h}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {symbols.map((sym) => (
                  <tr key={sym.symbol} className="h-[34px] border-b border-border last:border-b-0">
                    <td className="num px-2.5">{sym.symbol}</td>
                    <td className="num px-2.5 text-right">{centsToYuan(sym.first_prev_close)}</td>
                    <td className="num px-2.5 text-right">{centsToYuan(sym.last_close)}</td>
                    <td className="num px-2.5 text-right">{formatQty(sym.volume)}</td>
                    <td className="num px-2.5 text-right">{centsToYuan(sym.amount_cents)}</td>
                    <td className="num px-2.5 text-right">{formatQty(sym.trade_count)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      </div>

      <section aria-label="排行榜快照">
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border pt-3">
          <h3 className="font-heading text-sm font-semibold">排行榜快照</h3>
          <div role="group" aria-label="报告榜单分组" className="flex gap-1">
            {BOARD_TABS.map((tab) => (
              <button
                key={tab.key}
                type="button"
                aria-pressed={board === tab.key}
                data-report-board={tab.key}
                onClick={() => setBoard(tab.key)}
                className={`rounded-[var(--radius)] px-2.5 py-1 text-xs ${
                  board === tab.key
                    ? "bg-brand/12 font-medium text-brand"
                    : "text-ink-3 hover:bg-muted hover:text-foreground"
                }`}
              >
                {tab.label}
              </button>
            ))}
          </div>
        </div>
        <div className="mt-3 overflow-x-auto rounded-[var(--radius)] border border-border">
          <LeaderboardTable items={boardRows} showRank emptyText="该榜暂无参与者" />
        </div>
      </section>

      <div className="grid gap-4 md:grid-cols-2">
        <section aria-label="异常行为摘要" className="border-t border-border pt-3">
          <h3 className="font-heading text-sm font-semibold">异常行为摘要</h3>
          <p className="num mt-2 text-sm">总告警数：{report.surveillance?.total_alerts ?? 0}</p>
          {Object.keys(alertsByType).length === 0 ? (
            <p className="mt-1 text-xs text-ink-3">无告警</p>
          ) : (
            <ul className="mt-2 space-y-1 text-xs">
              {Object.entries(alertsByType).map(([type, count]) => (
                <li key={type} className="flex justify-between gap-4 border-b border-border pb-1 last:border-b-0">
                  <span>{type}</span>
                  <span className="num">{count}</span>
                </li>
              ))}
            </ul>
          )}
        </section>
        <section aria-label="报告说明" className="border-t border-border pt-3">
          <h3 className="font-heading text-sm font-semibold">说明</h3>
          <p className="mt-2 text-xs leading-relaxed text-ink-2">{report.disclaimer}</p>
          <p className="mt-2 text-xs text-ink-3">
            公告快照 ID：<span className="num">{envelope.leaderboard_snapshot_id || "—"}</span> · 对账 run：
            <span className="num"> {envelope.reconciliation_run_id || "—"}</span>
          </p>
        </section>
      </div>

      <section aria-label="账户明细" className="border-t border-border pt-3">
        <div className="flex items-center justify-between gap-2">
          <h3 className="font-heading text-sm font-semibold">账户明细（{accounts.length}）</h3>
          <button
            type="button"
            onClick={() => setExpandedAccounts((v) => !v)}
            className="h-7 rounded-[var(--radius)] border border-border px-2 text-xs hover:bg-muted"
          >
            {expandedAccounts ? "收起明细" : "展开全部明细"}
          </button>
        </div>
        <div className="mt-3 overflow-x-auto rounded-[var(--radius)] border border-border">
          <table className="w-full text-xs">
            <thead>
              <tr className="border-b border-border text-ink-2">
                {["参与者", "类型", "初始资金", "期末权益", "绝对收益", "归一化收益", "回撤", "夏普", "胜率", "换手", "费用", "活跃日", "成交笔数", "策略"].map((h) => (
                  <th key={h} scope="col" className="px-2.5 py-2 text-left font-normal whitespace-nowrap">{h}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {(expandedAccounts ? accounts : accounts.slice(0, 10)).map((acc) => (
                <tr key={acc.account_id} data-report-account={acc.account_id} className="h-[36px] border-b border-border last:border-b-0">
                  <td className="px-2.5">
                    {acc.display_name}
                    {acc.owner_type === "ai" ? (
                      <span className="ml-1 text-[11px] text-ink-3">{aiLabel(acc.ai_identity, acc.ai_style)} · 模拟参与者</span>
                    ) : null}
                  </td>
                  <td className="px-2.5">{ownerTypeLabel(acc.owner_type)}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(acc.initial_capital_cents)}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(acc.equity_cents)}</td>
                  <td className="num px-2.5 text-right">{formatRatio(acc.absolute_return, 2, true)}</td>
                  <td className="num px-2.5 text-right">
                    {formatRatio(acc.normalized_return, 2, true)}
                    {!acc.sample_sufficient ? <span className="ml-1 text-[10px] text-warn">样本不足</span> : null}
                  </td>
                  <td className="num px-2.5 text-right">{formatRatio(acc.drawdown, 2, false)}</td>
                  <td className="num px-2.5 text-right">{formatSharpe(acc.sharpe)}</td>
                  <td className="num px-2.5 text-right">{formatRatio(acc.win_rate, 2, false)}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(acc.turnover_cents)}</td>
                  <td className="num px-2.5 text-right">{centsToYuan(acc.fees_paid_cents)}</td>
                  <td className="num px-2.5 text-right">{acc.active_days}/{acc.season_days}</td>
                  <td className="num px-2.5 text-right whitespace-nowrap">{acc.trade_count}（{acc.buy_count}/{acc.sell_count}）</td>
                  <td className="px-2.5 whitespace-nowrap">
                    {acc.strategy_id ? `${strategyShortId(acc.strategy_id)} v${acc.strategy_version ?? "—"}` : "—"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
    </section>
  );
}
