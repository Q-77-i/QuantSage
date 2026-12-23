"use client";

import {
  aiLabel,
  centsToYuan,
  formatRatio,
  formatSharpe,
} from "@/lib/market";
import type { LeaderboardRow } from "@/lib/market";

function participantCell(row: LeaderboardRow, highlight: boolean) {
  if (row.owner_type === "ai") {
    return (
      <span className="flex flex-wrap items-center gap-1.5">
        <span>{row.display_name || aiLabel(row.ai_identity, row.ai_style)}</span>
        <span className="rounded-[var(--radius)] border border-border px-1.5 py-0.5 text-[11px] text-ink-3">
          {aiLabel(row.ai_identity, row.ai_style)} · 模拟参与者
        </span>
      </span>
    );
  }
  return (
    <span className="flex items-center gap-1.5">
      <span>{row.display_name || "真人参与者"}</span>
      {highlight ? (
        <span className="rounded-[var(--radius)] bg-brand/12 px-1.5 py-0.5 text-[11px] text-brand">我</span>
      ) : null}
    </span>
  );
}

export function LeaderboardTable({
  items,
  showRank,
  highlightAccountId,
  emptyText = "暂无参与者",
}: {
  items: LeaderboardRow[];
  showRank: boolean;
  highlightAccountId?: string | null;
  emptyText?: string;
}) {
  if (items.length === 0) {
    return <p className="px-3 py-6 text-center text-sm text-ink-2">{emptyText}</p>;
  }
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-xs">
        <thead>
          <tr className="border-b border-border text-ink-2">
            {[
              ...(showRank ? ["名次"] : []),
              "参与者",
              "绝对收益",
              "归一化收益",
              "最大回撤",
              "夏普",
              "胜率",
              "换手（元）",
              "费用（元）",
              "活跃 / 赛季日",
            ].map((head) => (
              <th
                key={head}
                scope="col"
                className={`px-2.5 py-2 font-normal whitespace-nowrap ${head === "参与者" || head === "名次" ? "text-left" : "text-right"}`}
              >
                {head}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {items.map((row) => {
            const highlight = Boolean(highlightAccountId && row.account_id === highlightAccountId);
            return (
              <tr
                key={row.account_id}
                data-leaderboard-row={row.account_id}
                data-owner-type={row.owner_type}
                className={`h-[38px] border-b border-border last:border-b-0 hover:bg-muted/40 ${
                  highlight ? "border-l-2 border-l-brand bg-brand/5" : ""
                }`}
              >
                {showRank ? (
                  <td className="num px-2.5 text-left text-ink-2">{row.rank ?? "—"}</td>
                ) : null}
                <td className="px-2.5">{participantCell(row, highlight)}</td>
                <td className="num px-2.5 text-right">{formatRatio(row.absolute_return, 2, true)}</td>
                <td className="num px-2.5 text-right">
                  {formatRatio(row.normalized_return, 2, true)}
                  {!row.sample_sufficient ? (
                    <span
                      className="ml-1 rounded-[var(--radius)] border border-warn/40 px-1 py-0.5 text-[10px] text-warn"
                      title="样本不足：不参与正式排名"
                    >
                      样本不足
                    </span>
                  ) : null}
                </td>
                <td className="num px-2.5 text-right">{formatRatio(row.drawdown, 2, false)}</td>
                <td className="num px-2.5 text-right">{formatSharpe(row.sharpe)}</td>
                <td className="num px-2.5 text-right">{formatRatio(row.win_rate, 2, false)}</td>
                <td className="num px-2.5 text-right">{centsToYuan(row.turnover_cents)}</td>
                <td className="num px-2.5 text-right">{centsToYuan(row.fees_paid_cents)}</td>
                <td className="num px-2.5 text-right whitespace-nowrap">
                  {row.active_days} / {row.season_days}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
