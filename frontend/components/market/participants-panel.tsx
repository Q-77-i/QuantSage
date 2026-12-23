"use client";

import { useCallback, useEffect, useState } from "react";

import { MarketApiError, marketApi } from "@/lib/market-api";
import {
  aiLabel,
  ownerTypeLabel,
  participantStatusLabel,
  stampOf,
} from "@/lib/market";
import type { ParticipantView } from "@/lib/market";

function messageOf(cause: unknown, fallback: string): string {
  return cause instanceof MarketApiError ? cause.message : fallback;
}

export function ParticipantsPanel({ marketId }: { marketId: string }) {
  const [items, setItems] = useState<ParticipantView[]>([]);
  const [nextCursor, setNextCursor] = useState("");
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(
    async (cursor: string, append: boolean) => {
      try {
        const page = await marketApi.participants(marketId, { cursor: cursor || undefined, limit: 50 });
        setItems((prev) => (append ? [...prev, ...page.items] : page.items));
        setNextCursor(page.next_cursor);
        setError(null);
      } catch (cause) {
        setError(messageOf(cause, "参与者加载失败"));
      }
    },
    [marketId],
  );

  useEffect(() => {
    let alive = true;
    setLoading(true);
    void (async () => {
      try {
        const page = await marketApi.participants(marketId, { limit: 50 });
        if (!alive) return;
        setItems(page.items);
        setNextCursor(page.next_cursor);
        setError(null);
      } catch (cause) {
        if (!alive) return;
        setError(messageOf(cause, "参与者加载失败"));
      } finally {
        if (alive) setLoading(false);
      }
    })();
    return () => {
      alive = false;
    };
  }, [marketId]);

  const loadMore = async () => {
    if (!nextCursor || loadingMore) return;
    setLoadingMore(true);
    await load(nextCursor, true);
    setLoadingMore(false);
  };

  return (
    <section aria-label="参与者" className="mt-4">
      <p className="text-xs text-ink-3">
        AI 参与者为零 LLM 规则模拟参与者，展示身份与风格标签；仅展示公开摘要，不展示其配置、种子或真人隐私信息。
      </p>
      {error ? (
        <p role="alert" className="mt-3 rounded-[var(--radius)] border border-destructive/40 bg-destructive/10 px-3 py-2 text-sm text-destructive">
          {error}
        </p>
      ) : null}
      {loading ? (
        <div className="mt-3 h-40 animate-pulse rounded-[var(--radius)] border border-border bg-muted/60" />
      ) : items.length === 0 ? (
        <p className="mt-3 rounded-[var(--radius)] border border-dashed border-border px-4 py-8 text-center text-sm text-ink-2">
          暂无参与者。
        </p>
      ) : (
        <>
          <div className="mt-3 overflow-x-auto rounded-[var(--radius)] border border-border">
            <table className="w-full text-xs">
              <thead>
                <tr className="border-b border-border text-ink-2">
                  {["参与者", "类型", "AI 身份 · 风格", "状态", "进入时间"].map((head) => (
                    <th key={head} scope="col" className="px-2.5 py-2 text-left font-normal whitespace-nowrap">
                      {head}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {items.map((item) => {
                  const ai = item.owner_type === "ai";
                  return (
                    <tr key={item.account_id} data-participant={item.account_id} data-owner-type={item.owner_type} className="h-[38px] border-b border-border last:border-b-0 hover:bg-muted/40">
                      <td className="px-2.5">{item.display_name || (ai ? aiLabel(item.ai_identity, item.ai_style) : "真人参与者")}</td>
                      <td className="px-2.5 whitespace-nowrap">{ownerTypeLabel(item.owner_type)}</td>
                      <td className="px-2.5 text-ink-2">
                        {ai ? `${aiLabel(item.ai_identity, item.ai_style)} · 模拟参与者` : "—"}
                      </td>
                      <td className="px-2.5">
                        <span
                          data-status={item.status}
                          className="inline-flex rounded-[var(--radius)] border border-border px-1.5 py-0.5 text-[11px]"
                        >
                          {participantStatusLabel(item.status)}
                        </span>
                      </td>
                      <td className="num px-2.5 text-ink-3">{stampOf(item.entered_at)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          {nextCursor ? (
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
