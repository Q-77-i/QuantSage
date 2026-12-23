"use client";

import { centsToYuan, formatChangePct, formatQty } from "@/lib/market";
import type { SymbolInfo } from "@/lib/market";

function statusText(status: string): string {
  if (status === "active") return "正常";
  if (status === "halted") return "停牌";
  if (status === "delisted") return "已退市";
  return status;
}

export function SymbolList({
  symbols,
  selectedSymbol,
  onSelect,
}: {
  symbols: SymbolInfo[];
  selectedSymbol: string | null;
  onSelect: (symbol: string) => void;
}) {
  const selected = symbols.find((s) => s.symbol === selectedSymbol) ?? null;

  if (!symbols.length) {
    return (
      <section className="rounded-[var(--radius)] border border-dashed border-border px-4 py-6 text-center text-sm text-ink-2">
        本赛季暂无可交易标的。
      </section>
    );
  }

  return (
    <section aria-label="标的选择" className="flex flex-col gap-3">
      <div className="overflow-hidden rounded-[var(--radius)] border border-border">
        <table className="w-full text-sm">
          <thead>
            <tr className="border-b border-border text-xs text-ink-2">
              <th scope="col" className="px-3 py-2 text-left font-normal">
                标的
              </th>
              <th scope="col" className="px-3 py-2 text-right font-normal">
                最新价
              </th>
              <th scope="col" className="px-3 py-2 text-right font-normal">
                涨跌
              </th>
            </tr>
          </thead>
          <tbody>
            {symbols.map((s) => {
              const active = s.symbol === selectedSymbol;
              const change = s.change_cents ?? 0;
              const tone = change > 0 ? "text-up" : change < 0 ? "text-down" : "text-ink-2";
              const arrow = change > 0 ? "▲" : change < 0 ? "▼" : "";
              return (
                <tr
                  key={s.symbol}
                  className={`h-[38px] border-b border-border last:border-b-0 ${active ? "bg-brand/10" : "hover:bg-muted/60"}`}
                >
                  <td className="px-3">
                    <button
                      type="button"
                      onClick={() => onSelect(s.symbol)}
                      aria-pressed={active}
                      data-symbol={s.symbol}
                      className="flex w-full items-baseline gap-2 text-left"
                    >
                      <span className="num">{s.symbol}</span>
                      <span className="truncate text-xs text-ink-3">{s.display_name}</span>
                      {s.status !== "active" ? (
                        <span className="ml-auto text-[11px] text-warn">{statusText(s.status)}</span>
                      ) : null}
                    </button>
                  </td>
                  <td className="num px-3 text-right">
                    {s.last_price !== null ? centsToYuan(s.last_price) : centsToYuan(s.prev_close)}
                  </td>
                  <td className={`num px-3 text-right ${tone}`}>
                    {s.change_pct !== null ? `${arrow} ${formatChangePct(s.change_pct)}` : "—"}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>

      {selected ? (
        <div className="rounded-[var(--radius)] border border-border px-3 py-3 text-xs">
          <p className="font-heading text-sm font-semibold">
            <span className="num">{selected.symbol}</span>{" "}
            <span className="text-ink-3">{selected.display_name}</span>
          </p>
          <dl className="mt-2 grid grid-cols-2 gap-x-3 gap-y-1.5 text-[11px]">
            <Row label="前收" value={centsToYuan(selected.prev_close)} />
            <Row
              label="最新价"
              value={selected.last_price !== null ? centsToYuan(selected.last_price) : "尚无成交"}
            />
            <Row label="涨停" value={selected.limit_up !== null ? centsToYuan(selected.limit_up) : "—"} />
            <Row label="跌停" value={selected.limit_down !== null ? centsToYuan(selected.limit_down) : "—"} />
            <Row
              label="发行股本"
              value={selected.issued_shares !== null ? `${formatQty(selected.issued_shares)} 股` : "—"}
            />
            <Row
              label="流通股本"
              value={selected.float_shares !== null ? `${formatQty(selected.float_shares)} 股` : "—"}
            />
            <Row label="成交量" value={`${formatQty(selected.volume)} 股`} />
            <Row label="成交额" value={centsToYuan(selected.amount)} />
          </dl>
          {selected.status === "halted" && selected.halt_reason ? (
            <p className="mt-2 text-warn">停牌原因：{selected.halt_reason}</p>
          ) : null}
          {selected.is_st ? <p className="mt-1 text-warn">ST 标的（涨跌停幅度按统一规则）</p> : null}
        </div>
      ) : null}
    </section>
  );
}

function Row({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex items-baseline justify-between gap-2">
      <dt className="shrink-0 whitespace-nowrap text-ink-3">{label}</dt>
      <dd className="num text-right whitespace-nowrap text-foreground">{value}</dd>
    </div>
  );
}
