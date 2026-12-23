"use client";

import { centsToYuan, formatRatio } from "@/lib/market";
import type { AccountSummary } from "@/lib/market";
import type { ActionKind } from "@/components/market/use-market-terminal";

export function AccountStrip({
  account,
  onJoin,
  busy,
  canJoin,
}: {
  account: AccountSummary | null;
  onJoin: () => void;
  busy: ActionKind | null;
  canJoin: boolean;
}) {
  if (!account) {
    return (
      <section
        aria-label="账户"
        className="flex flex-wrap items-center justify-between gap-3 rounded-[var(--radius)] border border-dashed border-border px-4 py-3 text-sm"
      >
        <p className="text-ink-2">
          尚未加入本赛季。加入后获得 1,000,000 元模拟资金（100,000,000 分）与独立账本；
          未入市时可看行情与订单簿，不能交易。
        </p>
        <button
          type="button"
          onClick={onJoin}
          disabled={!canJoin || busy !== null}
          className="h-8 shrink-0 rounded-[var(--radius)] bg-brand px-3 text-xs text-brand-ink disabled:opacity-50"
        >
          {busy === "join" ? "加入中…" : "加入本赛季（100 万模拟资金）"}
        </button>
      </section>
    );
  }

  const absReturn = Number(account.absolute_return);
  const returnTone =
    absReturn > 0 ? "text-up" : absReturn < 0 ? "text-down" : "text-foreground";

  return (
    <section aria-label="账户摘要" className="rounded-[var(--radius)] border border-border px-4 py-3">
      <div className="flex flex-wrap items-end gap-x-8 gap-y-3">
        <div>
          <p className="text-xs text-ink-3">总资产（元）</p>
          <p className="num font-heading text-2xl font-semibold">
            {centsToYuan(account.equity_cents)}
          </p>
          <p className="mt-1 text-xs text-ink-3">
            初始 {centsToYuan(account.initial_capital_cents)} · 入市日{" "}
            <span className="num">{account.entry_trade_date}</span>
          </p>
        </div>

        <dl className="grid grid-cols-2 gap-x-8 gap-y-2 text-sm sm:grid-cols-3 lg:grid-cols-6">
          <Stat label="可用现金" value={centsToYuan(account.cash_available_cents)} />
          <Stat label="冻结现金" value={centsToYuan(account.cash_frozen_cents)} />
          <Stat label="持仓市值" value={centsToYuan(account.market_value_cents)} />
          <Stat label="买力" value={centsToYuan(account.buying_power_cents)} />
          <Stat
            label="绝对收益"
            value={formatRatio(account.absolute_return, 2, true)}
            className={returnTone}
          />
          <Stat
            label="归一化收益"
            value={formatRatio(account.normalized_return, 2, true)}
            hint={
              account.sample_sufficient
                ? "样本充足"
                : `样本不足（${account.active_days}/${account.season_days} 交易日）`
            }
          />
        </dl>
      </div>

      <p className="mt-3 text-xs text-ink-3">
        已交易 <span className="num">{account.active_days}</span> /{" "}
        <span className="num">{account.season_days}</span> 个交易日 · 绝对收益按实际入市时间计算，不外推；归一化收益按赛季剩余交易日折算，仅供同赛季可比展示，不改变真实权益。
      </p>
    </section>
  );
}

function Stat({
  label,
  value,
  hint,
  className,
}: {
  label: string;
  value: string;
  hint?: string;
  className?: string;
}) {
  return (
    <div>
      <dt className="text-xs text-ink-3">{label}</dt>
      <dd className={`num ${className ?? ""}`}>{value}</dd>
      {hint ? <dd className="mt-0.5 text-[11px] text-ink-3">{hint}</dd> : null}
    </div>
  );
}
