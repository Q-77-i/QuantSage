"use client";

import { useCallback, useEffect, useState } from "react";

import { LeaderboardTable } from "@/components/market/leaderboard-table";
import { MarketApiError, marketApi } from "@/lib/market-api";
import {
  LEADERBOARD_GROUPS,
  LEADERBOARD_METRICS,
  splitLeaderboardRows,
  stampOf,
} from "@/lib/market";
import type { LeaderboardMetric, LeaderboardResponse } from "@/lib/market";

function messageOf(cause: unknown, fallback: string): string {
  return cause instanceof MarketApiError ? cause.message : fallback;
}

export function LeaderboardPanel({
  marketId,
  currentAccountId,
}: {
  marketId: string;
  currentAccountId?: string | null;
}) {
  const [metric, setMetric] = useState<LeaderboardMetric>("normalized_return");
  const [group, setGroup] = useState<"" | "human" | "ai">("");
  const [data, setData] = useState<LeaderboardResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(
    async (cursor: string, append: boolean, targetMetric: LeaderboardMetric, targetGroup: "" | "human" | "ai") => {
      try {
        const page = await marketApi.leaderboard(marketId, {
          metric: targetMetric,
          owner_type: targetGroup || undefined,
          cursor: cursor || undefined,
          limit: 50,
        });
        setData((prev) =>
          append && prev
            ? {
                ...page,
                items: [...prev.items, ...page.items],
              }
            : page,
        );
        setError(null);
      } catch (cause) {
        setError(messageOf(cause, "排行榜加载失败"));
      }
    },
    [marketId],
  );

  useEffect(() => {
    let alive = true;
    setLoading(true);
    void (async () => {
      try {
        const page = await marketApi.leaderboard(marketId, {
          metric,
          owner_type: group || undefined,
          limit: 50,
        });
        if (!alive) return;
        setData(page);
        setError(null);
      } catch (cause) {
        if (!alive) return;
        setError(messageOf(cause, "排行榜加载失败"));
      } finally {
        if (alive) setLoading(false);
      }
    })();
    return () => {
      alive = false;
    };
  }, [marketId, metric, group]);

  const loadMore = async () => {
    if (!data?.next_cursor || loadingMore) return;
    setLoadingMore(true);
    await load(data.next_cursor, true, metric, group);
    setLoadingMore(false);
  };

  const rows = data?.items ?? [];
  const split = splitLeaderboardRows(rows);

  return (
    <section aria-label="排行榜" className="mt-4">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <label className="flex items-center gap-2 text-xs text-ink-3">
          排序指标
          <select
            aria-label="排行榜排序指标"
            data-control="leaderboard-metric"
            value={metric}
            onChange={(event) => setMetric(event.target.value as LeaderboardMetric)}
            className="h-8 rounded-[var(--radius)] border border-border bg-card px-2 text-sm text-foreground"
          >
            {LEADERBOARD_METRICS.map((item) => (
              <option key={item.key} value={item.key}>
                {item.label}
              </option>
            ))}
          </select>
        </label>

        <div role="group" aria-label="参与者分组" className="flex items-center gap-1">
          {LEADERBOARD_GROUPS.map((item) => (
            <button
              key={item.key || "all"}
              type="button"
              aria-pressed={group === item.key}
              data-group={item.key || "all"}
              onClick={() => setGroup(item.key)}
              className={`rounded-[var(--radius)] px-2.5 py-1 text-xs ${
                group === item.key
                  ? "bg-brand/12 font-medium text-brand"
                  : "text-ink-3 hover:bg-muted hover:text-foreground"
              }`}
            >
              {item.label}
            </button>
          ))}
        </div>

        {data ? (
          <p className="ml-auto text-xs text-ink-3">
            样本充足 <span className="num">{data.sufficient_count}</span> · 样本不足{" "}
            <span className="num">{data.insufficient_count}</span> · 生成于{" "}
            <span className="num">{stampOf(data.generated_at)}</span>
          </p>
        ) : null}
      </div>

      {error ? (
        <p role="alert" className="mt-4 rounded-[var(--radius)] border border-destructive/40 bg-destructive/10 px-3 py-2 text-sm text-destructive">
          {error}
        </p>
      ) : null}

      {loading ? (
        <div className="mt-4 h-48 animate-pulse rounded-[var(--radius)] border border-border bg-muted/60" />
      ) : !data ? null : rows.length === 0 ? (
        <p className="mt-4 rounded-[var(--radius)] border border-dashed border-border px-4 py-8 text-center text-sm text-ink-2">
          本赛季还没有可排行的参与者。
        </p>
      ) : (
        <>
          <div className="mt-4 rounded-[var(--radius)] border border-border">
            <div className="flex items-baseline justify-between border-b border-border px-3 py-2">
              <h2 className="font-heading text-sm font-semibold">正式排行</h2>
              <span className="text-xs text-ink-3">默认按归一化收益排序 · 样本不足者不参与排名</span>
            </div>
            <LeaderboardTable
              items={split.ranked}
              showRank
              highlightAccountId={currentAccountId}
              emptyText="暂无样本充足的参与者"
            />
          </div>

          <div className="mt-4 rounded-[var(--radius)] border border-border">
            <div className="flex items-baseline justify-between border-b border-border px-3 py-2">
              <h2 className="font-heading text-sm font-semibold">样本不足（单列）</h2>
              <span className="text-xs text-ink-3">active_days 不足门槛 · 不参与正式排名</span>
            </div>
            <LeaderboardTable
              items={split.insufficient}
              showRank={false}
              highlightAccountId={currentAccountId}
              emptyText="没有样本不足的参与者"
            />
          </div>

          {data.next_cursor ? (
            <div className="mt-3 flex justify-center">
              <button
                type="button"
                disabled={loadingMore}
                onClick={() => void loadMore()}
                className="h-8 rounded-[var(--radius)] border border-border px-3 text-xs hover:bg-muted disabled:opacity-50"
              >
                {loadingMore ? "加载中…" : "加载更多"}
              </button>
            </div>
          ) : null}
        </>
      )}
    </section>
  );
}
