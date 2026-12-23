"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { api, describeError } from "@/lib/api";
import { MarketApiError, marketApi } from "@/lib/market-api";
import {
  bindingStatusLabel,
  formatRatio,
  formatSharpe,
  parseBindingParamsInput,
  runMatchesStrategy,
  stampOf,
  strategyShortId,
} from "@/lib/market";
import type {
  AccountSummary,
  EquityPoint,
  StrategyBindingView,
} from "@/lib/market";
import type {
  BacktestRunDetail,
  BacktestRunSummary,
  StrategySummary,
  StrategyVersionSummary,
} from "@/lib/types";

function errText(cause: unknown, fallback: string): string {
  if (cause instanceof MarketApiError) return cause.message;
  return describeError(cause, fallback);
}

function newBindingKey(): string {
  return `bind-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

export function StrategyBindingPanel({
  marketId,
  account,
  onGoTerminal,
}: {
  marketId: string;
  account: AccountSummary | null;
  onGoTerminal: () => void;
}) {
  const [bindings, setBindings] = useState<StrategyBindingView[]>([]);
  const [bindingsLoading, setBindingsLoading] = useState(true);
  const [bindingsError, setBindingsError] = useState<string | null>(null);
  const [strategies, setStrategies] = useState<StrategySummary[]>([]);
  const [runs, setRuns] = useState<BacktestRunSummary[]>([]);
  const [catalogError, setCatalogError] = useState<string | null>(null);
  const [versionsByStrategy, setVersionsByStrategy] = useState<Record<string, StrategyVersionSummary[]>>({});
  const versionsRef = useRef<Record<string, StrategyVersionSummary[]>>({});
  const [selectedStrategyId, setSelectedStrategyId] = useState("");
  const [selectedVersion, setSelectedVersion] = useState<number | null>(null);
  const [selectedRunId, setSelectedRunId] = useState("");
  const [paramsText, setParamsText] = useState("{}");
  const [busy, setBusy] = useState<"bind" | "revoke" | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [success, setSuccess] = useState<string | null>(null);
  const [compareDetail, setCompareDetail] = useState<BacktestRunDetail | null>(null);
  const [equityPoints, setEquityPoints] = useState<EquityPoint[]>([]);

  const refreshBindings = useCallback(async () => {
    try {
      const res = await marketApi.bindings(marketId);
      setBindings(res.items);
      setBindingsError(null);
    } catch (cause) {
      setBindingsError(errText(cause, "策略绑定加载失败"));
    }
  }, [marketId]);

  useEffect(() => {
    let alive = true;
    setBindingsLoading(true);
    void (async () => {
      try {
        const res = await marketApi.bindings(marketId);
        if (!alive) return;
        setBindings(res.items);
        setBindingsError(null);
      } catch (cause) {
        if (!alive) return;
        setBindingsError(errText(cause, "策略绑定加载失败"));
      } finally {
        if (alive) setBindingsLoading(false);
      }
    })();
    return () => {
      alive = false;
    };
  }, [marketId]);

  useEffect(() => {
    if (!account) return;
    let alive = true;
    setCatalogError(null);
    void (async () => {
      try {
        const [strategyList, runList] = await Promise.all([api.strategies(), api.runs(50)]);
        if (!alive) return;
        setStrategies(strategyList);
        setRuns(runList);
        setSelectedStrategyId((prev) => prev || strategyList[0]?.id || "");
      } catch (cause) {
        if (!alive) return;
        setCatalogError(describeError(cause, "策略 / 回测记录加载失败"));
      }
    })();
    return () => {
      alive = false;
    };
  }, [account]);

  const loadVersions = useCallback(async (strategyId: string): Promise<StrategyVersionSummary[]> => {
    if (!strategyId) return [];
    const cached = versionsRef.current[strategyId];
    if (cached) return cached;
    try {
      const list = await api.strategyVersions(strategyId);
      versionsRef.current = { ...versionsRef.current, [strategyId]: list };
      setVersionsByStrategy((prev) => ({ ...prev, [strategyId]: list }));
      return list;
    } catch {
      return [];
    }
  }, []);

  useEffect(() => {
    if (!selectedStrategyId) {
      setSelectedVersion(null);
      return;
    }
    let alive = true;
    void (async () => {
      const list = await loadVersions(selectedStrategyId);
      if (!alive) return;
      setSelectedVersion((prev) => {
        if (prev !== null && list.some((v) => v.version_no === prev)) return prev;
        return list.find((v) => v.current)?.version_no ?? list[0]?.version_no ?? null;
      });
    })();
    return () => {
      alive = false;
    };
  }, [selectedStrategyId, loadVersions]);

  useEffect(() => {
    for (const binding of bindings) {
      if (!versionsByStrategy[binding.strategy_id]) void loadVersions(binding.strategy_id);
    }
  }, [bindings, versionsByStrategy, loadVersions]);

  const filteredRuns = useMemo(() => {
    if (!selectedStrategyId || selectedVersion === null) return [];
    return runs.filter((run) => runMatchesStrategy(run, selectedStrategyId, selectedVersion));
  }, [runs, selectedStrategyId, selectedVersion]);

  useEffect(() => {
    setSelectedRunId((prev) =>
      prev && filteredRuns.some((run) => run.id === prev) ? prev : (filteredRuns[0]?.id ?? ""),
    );
  }, [filteredRuns]);

  const currentBinding = bindings.find((b) => b.status === "active") ?? null;
  const historyBindings = bindings.filter((b) => b.status !== "active");

  const compareRunId = currentBinding?.backtest_run_id ?? selectedRunId ?? "";

  useEffect(() => {
    if (!account || !compareRunId) {
      setCompareDetail(null);
      return;
    }
    let alive = true;
    void (async () => {
      try {
        const detail = await api.run(compareRunId);
        if (alive) setCompareDetail(detail);
      } catch {
        if (alive) setCompareDetail(null);
      }
    })();
    return () => {
      alive = false;
    };
  }, [account, compareRunId]);

  useEffect(() => {
    if (!account) {
      setEquityPoints([]);
      return;
    }
    let alive = true;
    void (async () => {
      try {
        const res = await marketApi.equity(marketId, { limit: 500 });
        if (alive) setEquityPoints(res.items);
      } catch {
        if (alive) setEquityPoints([]);
      }
    })();
    return () => {
      alive = false;
    };
  }, [account, marketId]);

  const strategyName = (id: string): string => {
    const found = strategies.find((s) => s.id === id);
    return found ? found.name : `策略 ${strategyShortId(id)}`;
  };

  const versionName = (strategyId: string, versionNo: number): string => {
    const versions = versionsByStrategy[strategyId] ?? [];
    const found = versions.find((v) => v.version_no === versionNo);
    return found ? `v${versionNo} · ${found.name}` : `v${versionNo}`;
  };

  const versions = versionsByStrategy[selectedStrategyId] ?? [];

  const submitBind = async () => {
    if (!selectedStrategyId || selectedVersion === null || !selectedRunId) return;
    const parsed = parseBindingParamsInput(paramsText);
    if (!parsed.ok) {
      setActionError(parsed.error);
      return;
    }
    setBusy("bind");
    setActionError(null);
    setSuccess(null);
    try {
      await marketApi.bindStrategy(
        marketId,
        {
          strategy_id: selectedStrategyId,
          strategy_version: selectedVersion,
          backtest_run_id: selectedRunId,
          decision_time: "pre_open",
          params: parsed.params,
        },
        newBindingKey(),
      );
      await refreshBindings();
      setSuccess("策略已绑定；将在下一个可交易日按 pre_open 生成信号（统一订单与风控流程）。");
    } catch (cause) {
      setActionError(errText(cause, "策略绑定失败"));
    } finally {
      setBusy(null);
    }
  };

  const submitRevoke = async (bindingId: string) => {
    setBusy("revoke");
    setActionError(null);
    setSuccess(null);
    try {
      await marketApi.revokeBinding(marketId, bindingId);
      await refreshBindings();
      setSuccess("策略已解绑；已提交订单不受影响。");
    } catch (cause) {
      setActionError(errText(cause, "解绑失败"));
    } finally {
      setBusy(null);
    }
  };

  if (!account) {
    return (
      <section aria-label="策略绑定" className="mt-4 rounded-[var(--radius)] border border-dashed border-border px-4 py-8 text-center">
        <p className="text-sm text-ink-2">尚未加入本赛季。请先在交易终端加入赛季后再绑定策略。</p>
        <button
          type="button"
          onClick={onGoTerminal}
          className="mt-3 h-8 rounded-[var(--radius)] border border-border px-3 text-xs hover:bg-muted"
        >
          去交易终端
        </button>
      </section>
    );
  }

  const latestEquity = equityPoints.length ? equityPoints[equityPoints.length - 1] : null;
  const compareMetrics = compareDetail?.report?.metrics;

  return (
    <section aria-label="策略绑定" className="mt-4 flex flex-col gap-6">
      <p className="text-xs text-ink-3">
        仅支持绑定已回测验证的日线策略：决策时点为盘前 pre_open，使用截至前一交易日的 PIT 日线；信号经统一订单与风控流程执行，策略运行失败不阻塞手工交易与其他参与者。
      </p>

      {actionError ? (
        <p role="alert" className="rounded-[var(--radius)] border border-destructive/40 bg-destructive/10 px-3 py-2 text-sm text-destructive">
          {actionError}
        </p>
      ) : null}
      {success ? (
        <p role="status" className="rounded-[var(--radius)] border border-border bg-muted/50 px-3 py-2 text-sm text-foreground">
          {success}
        </p>
      ) : null}

      <section aria-label="当前策略绑定" className="border-t border-border pt-3">
        <h2 className="font-heading text-sm font-semibold">当前绑定</h2>
        {bindingsLoading ? (
          <div className="mt-3 h-20 animate-pulse rounded-[var(--radius)] border border-border bg-muted/60" />
        ) : bindingsError ? (
          <p role="alert" className="mt-3 text-sm text-destructive">{bindingsError}</p>
        ) : currentBinding ? (
          <div className="mt-3 rounded-[var(--radius)] border border-border px-3 py-3" data-active-binding={currentBinding.binding_id}>
            <div className="flex flex-wrap items-start justify-between gap-3">
              <div>
                <p className="text-sm font-medium">
                  {strategyName(currentBinding.strategy_id)}{" "}
                  <span className="num text-ink-2">{versionName(currentBinding.strategy_id, currentBinding.strategy_version)}</span>
                </p>
                <p className="mt-1 text-xs text-ink-3">
                  绑定时间 <span className="num">{stampOf(currentBinding.created_at)}</span> · 决策时点{" "}
                  <span className="num">{currentBinding.decision_time}</span> · 回测{" "}
                  <span className="num">{strategyShortId(currentBinding.backtest_run_id)}</span>
                </p>
                <p className="num mt-1 text-xs text-ink-3">参数：{JSON.stringify(currentBinding.params ?? {})}</p>
              </div>
              <button
                type="button"
                disabled={busy !== null}
                onClick={() => void submitRevoke(currentBinding.binding_id)}
                data-action="revoke-binding"
                className="h-8 shrink-0 rounded-[var(--radius)] border border-border px-3 text-xs hover:bg-muted disabled:opacity-50"
              >
                {busy === "revoke" ? "解绑中…" : "解绑策略"}
              </button>
            </div>
          </div>
        ) : (
          <p className="mt-2 text-sm text-ink-2">当前没有生效中的策略绑定。</p>
        )}
      </section>

      {account && compareMetrics ? (
        <section aria-label="回测与当前赛季对比" className="border-t border-border pt-3">
          <div className="flex flex-wrap items-baseline justify-between gap-2">
            <h2 className="font-heading text-sm font-semibold">回测 vs 当前赛季（并排参考）</h2>
            <span className="text-xs text-ink-3">
              回测 run <span className="num">{strategyShortId(compareRunId)}</span>
            </span>
          </div>
          <div className="mt-3 overflow-x-auto rounded-[var(--radius)] border border-border">
            <table className="w-full text-xs">
              <thead>
                <tr className="border-b border-border text-ink-2">
                  <th scope="col" className="px-2.5 py-2 text-left font-normal">指标</th>
                  <th scope="col" className="px-2.5 py-2 text-left font-normal">回测（历史验证区间）</th>
                  <th scope="col" className="px-2.5 py-2 text-left font-normal">当前赛季账户（模拟实时）</th>
                </tr>
              </thead>
              <tbody>
                <tr className="h-[34px] border-b border-border">
                  <td className="px-2.5">总收益</td>
                  <td className="num px-2.5">{formatRatio(compareMetrics.total_return, 2, true)}</td>
                  <td className="num px-2.5">{formatRatio(account.absolute_return, 2, true)}</td>
                </tr>
                <tr className="h-[34px] border-b border-border">
                  <td className="px-2.5">归一化收益 / 最大回撤</td>
                  <td className="num px-2.5">回撤 {formatRatio(compareMetrics.max_drawdown, 2, false)}</td>
                  <td className="num px-2.5">
                    {formatRatio(account.normalized_return, 2, true)} /{" "}
                    {formatRatio(latestEquity?.drawdown, 2, false)}
                  </td>
                </tr>
                <tr className="h-[34px] border-b border-border">
                  <td className="px-2.5">夏普 / 胜率</td>
                  <td className="num px-2.5">
                    {formatSharpe(compareMetrics.sharpe)} / {formatRatio(compareMetrics.win_rate, 2, false)}
                  </td>
                  <td className="num px-2.5">
                    {formatSharpe(latestEquity?.sharpe)} / {formatRatio(latestEquity?.win_rate, 2, false)}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <p className="mt-2 text-xs text-ink-3">
            口径差异：回测为历史验证区间、赛季为模拟实时区间，不可直接等同；账户收益受入市时间、仓位与其他参与者成交影响。
          </p>
        </section>
      ) : null}

      <section aria-label="绑定策略" className="border-t border-border pt-3">
        <h2 className="font-heading text-sm font-semibold">绑定已回测策略</h2>
        {catalogError ? (
          <p role="alert" className="mt-2 text-sm text-destructive">{catalogError}</p>
        ) : null}
        {currentBinding ? (
          <p className="mt-2 text-sm text-ink-2">已有生效中的策略绑定；解绑后可重新绑定。</p>
        ) : (
          <div className="mt-3 grid max-w-3xl gap-3">
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="flex flex-col gap-1">
                <label htmlFor="bind-strategy" className="text-xs text-ink-3">策略</label>
                <select
                  id="bind-strategy"
                  value={selectedStrategyId}
                  onChange={(event) => {
                    setSelectedStrategyId(event.target.value);
                    setSelectedVersion(null);
                    setSelectedRunId("");
                  }}
                  className="h-8 rounded-[var(--radius)] border border-border bg-card px-2 text-sm text-foreground"
                >
                  {strategies.length === 0 ? <option value="">暂无策略</option> : null}
                  {strategies.map((strategy) => (
                    <option key={strategy.id} value={strategy.id}>
                      {strategy.name}（当前 v{strategy.version}）
                    </option>
                  ))}
                </select>
              </div>
              <div className="flex flex-col gap-1">
                <label htmlFor="bind-version" className="text-xs text-ink-3">策略版本</label>
                <select
                  id="bind-version"
                  value={selectedVersion ?? ""}
                  onChange={(event) => {
                    const value = event.target.value;
                    setSelectedVersion(value ? Number(value) : null);
                    setSelectedRunId("");
                  }}
                  className="h-8 rounded-[var(--radius)] border border-border bg-card px-2 text-sm text-foreground"
                >
                  {versions.length === 0 ? <option value="">暂无版本</option> : null}
                  {versions.map((version) => (
                    <option key={version.version_no} value={version.version_no}>
                      v{version.version_no}{version.current ? "（当前）" : ""} · {version.name}
                    </option>
                  ))}
                </select>
              </div>
            </div>

            <div className="flex flex-col gap-1">
              <label htmlFor="bind-run" className="text-xs text-ink-3">已验证回测记录</label>
              <select
                id="bind-run"
                value={selectedRunId}
                onChange={(event) => setSelectedRunId(event.target.value)}
                className="h-8 rounded-[var(--radius)] border border-border bg-card px-2 text-sm text-foreground"
              >
                {filteredRuns.length === 0 ? (
                  <option value="">所选策略版本没有匹配的回测记录</option>
                ) : null}
                {filteredRuns.map((run) => (
                  <option key={run.id} value={run.id}>
                    {run.symbol} · {run.strategy_name ?? "用户策略"} · {run.start ?? "?"} ~ {run.end ?? "?"} · {stampOf(run.created_at)} · {strategyShortId(run.id)}
                  </option>
                ))}
              </select>
              {filteredRuns.length === 0 && selectedStrategyId && selectedVersion !== null ? (
                <p className="text-xs text-warn">请先在「回测」页用该策略版本完成一次回测（策略与版本需一致），再回来绑定。</p>
              ) : null}
            </div>

            <div className="flex flex-col gap-1">
              <label htmlFor="bind-params" className="text-xs text-ink-3">绑定参数（JSON 对象，可选；覆盖策略版本默认参数）</label>
              <textarea
                id="bind-params"
                value={paramsText}
                onChange={(event) => setParamsText(event.target.value)}
                rows={3}
                spellCheck={false}
                className="num rounded-[var(--radius)] border border-border bg-card px-2 py-1.5 text-xs text-foreground"
              />
            </div>

            <div className="flex items-center gap-3">
              <button
                type="button"
                disabled={busy !== null || !selectedStrategyId || selectedVersion === null || !selectedRunId}
                onClick={() => void submitBind()}
                data-action="submit-binding"
                className="h-8 rounded-[var(--radius)] bg-brand px-3 text-xs text-brand-ink disabled:opacity-50"
              >
                {busy === "bind" ? "绑定中…" : "绑定策略"}
              </button>
              <span className="text-xs text-ink-3">一账户同时仅允许一个活跃策略绑定。</span>
            </div>
          </div>
        )}
      </section>

      <section aria-label="绑定历史" className="border-t border-border pt-3">
        <h2 className="font-heading text-sm font-semibold">历史绑定</h2>
        {historyBindings.length === 0 ? (
          <p className="mt-2 text-sm text-ink-2">暂无解绑历史。</p>
        ) : (
          <div className="mt-3 overflow-x-auto rounded-[var(--radius)] border border-border">
            <table className="w-full text-xs">
              <thead>
                <tr className="border-b border-border text-ink-2">
                  {["策略", "版本", "回测记录", "状态", "绑定时间", "解绑时间"].map((head) => (
                    <th key={head} scope="col" className="px-2.5 py-2 text-left font-normal whitespace-nowrap">{head}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {historyBindings.map((binding) => (
                  <tr key={binding.binding_id} className="h-[36px] border-b border-border last:border-b-0">
                    <td className="px-2.5">{strategyName(binding.strategy_id)}</td>
                    <td className="num px-2.5">{versionName(binding.strategy_id, binding.strategy_version)}</td>
                    <td className="num px-2.5">{strategyShortId(binding.backtest_run_id)}</td>
                    <td className="px-2.5">{bindingStatusLabel(binding.status)}</td>
                    <td className="num px-2.5">{stampOf(binding.created_at)}</td>
                    <td className="num px-2.5">{binding.revoked_at ? stampOf(binding.revoked_at) : "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </section>
  );
}
