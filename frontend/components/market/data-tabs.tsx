"use client";

import { useState } from "react";

import {
  bucketLabel,
  centsToYuan,
  formatQty,
  isCancelableStatus,
  orderStatusTone,
  sideLabel,
  signedYuan,
  stampOf,
  txTypeLabel,
} from "@/lib/market";
import type {
  FillView,
  LedgerEntryView,
  LedgerTxView,
  OrderPublic,
  PositionView,
} from "@/lib/market";
import type { ActionKind } from "@/components/market/use-market-terminal";

type TabKey = "orders" | "positions" | "fills" | "ledger";
type OrderFilter = "all" | "active" | "filled" | "cancelled";

const TABS: { key: TabKey; label: string }[] = [
  { key: "orders", label: "我的订单" },
  { key: "positions", label: "持仓" },
  { key: "fills", label: "成交明细" },
  { key: "ledger", label: "资金流水" },
];

const FILTERS: { key: OrderFilter; label: string }[] = [
  { key: "all", label: "全部" },
  { key: "active", label: "未终态" },
  { key: "filled", label: "已成交" },
  { key: "cancelled", label: "已撤 / 过期 / 拒绝" },
];

function matchesFilter(order: OrderPublic, filter: OrderFilter): boolean {
  if (filter === "all") return true;
  if (filter === "active") {
    return isCancelableStatus(order.status) || order.status === "pending_cancel";
  }
  if (filter === "filled") return order.status === "filled";
  return ["cancelled", "expired", "rejected"].includes(order.status);
}

function pnlTone(value: number): string {
  return value > 0 ? "text-up" : value < 0 ? "text-down" : "text-foreground";
}

function entryText(entry: LedgerEntryView): string {
  const delta = entry.delta;
  const sign = delta > 0 ? "+" : delta < 0 ? "-" : "";
  if (entry.asset_type === "CNY") {
    return `${sign}¥${centsToYuan(Math.abs(delta))}`;
  }
  return `${sign}${formatQty(Math.abs(delta))} 股 ${entry.symbol ?? ""}`.trim();
}

export function DataTabs({
  positions,
  orders,
  fills,
  ledger,
  cursors,
  busy,
  onCancel,
  onLoadMore,
}: {
  positions: PositionView[];
  orders: OrderPublic[];
  fills: FillView[];
  ledger: LedgerTxView[];
  cursors: { orders: string; fills: string; ledger: string };
  busy: ActionKind | null;
  onCancel: (orderId: string) => void;
  onLoadMore: (kind: "orders" | "fills" | "ledger") => void;
}) {
  const [tab, setTab] = useState<TabKey>("orders");
  const [orderFilter, setOrderFilter] = useState<OrderFilter>("all");

  const filteredOrders = orders.filter((o) => matchesFilter(o, orderFilter));

  return (
    <section aria-label="个人交易数据" className="rounded-[var(--radius)] border border-border">
      <div className="flex flex-wrap items-center gap-1 border-b border-border px-2 py-1.5">
        {TABS.map((item) => {
          const active = tab === item.key;
          const count =
            item.key === "orders"
              ? orders.length
              : item.key === "positions"
                ? positions.length
                : item.key === "fills"
                  ? fills.length
                  : ledger.length;
          return (
            <button
              key={item.key}
              type="button"
              role="tab"
              aria-selected={active}
              data-tab={item.key}
              onClick={() => setTab(item.key)}
              className={`rounded-[var(--radius)] px-2.5 py-1 text-xs ${
                active
                  ? "bg-brand/12 font-medium text-brand"
                  : "text-muted-foreground hover:bg-muted hover:text-foreground"
              }`}
            >
              {item.label} <span className="num text-[11px] opacity-70">{count}</span>
            </button>
          );
        })}

        {tab === "orders" ? (
          <div className="ml-auto flex items-center gap-1 text-xs">
            {FILTERS.map((f) => (
              <button
                key={f.key}
                type="button"
                aria-pressed={orderFilter === f.key}
                onClick={() => setOrderFilter(f.key)}
                className={`rounded-[var(--radius)] px-2 py-0.5 ${
                  orderFilter === f.key
                    ? "bg-muted font-medium text-foreground"
                    : "text-ink-3 hover:bg-muted"
                }`}
              >
                {f.label}
              </button>
            ))}
          </div>
        ) : null}
      </div>

      <div className="overflow-x-auto">
        {tab === "orders" ? (
          filteredOrders.length === 0 ? (
            <Empty text={orders.length === 0 ? "还没有订单。提交委托后会出现在这里。" : "当前筛选条件下没有订单。"} />
          ) : (
            <table className="w-full text-xs">
              <thead>
                <tr className="border-b border-border text-ink-2">
                  {["时间", "标的", "方向", "类型", "价格（元）", "数量", "已成交", "状态", "冻结", "操作"].map(
                    (head) => (
                      <th key={head} scope="col" className="px-2.5 py-2 text-left font-normal whitespace-nowrap">
                        {head}
                      </th>
                    ),
                  )}
                </tr>
              </thead>
              <tbody>
                {filteredOrders.map((o) => (
                  <tr key={o.order_id} data-order-id={o.order_id} className="h-[38px] border-b border-border last:border-b-0">
                    <td className="num px-2.5 whitespace-nowrap text-ink-3">{stampOf(o.created_at)}</td>
                    <td className="num px-2.5">{o.symbol}</td>
                    <td className={`px-2.5 ${o.side === "buy" ? "text-up" : "text-down"}`}>
                      {sideLabel(o.side)}
                    </td>
                    <td className="px-2.5 whitespace-nowrap text-ink-2">
                      {o.order_type === "limit" ? "限价" : "市价"} · {o.tif.toUpperCase()}
                    </td>
                    <td className="num px-2.5 text-right">
                      {o.price !== null ? centsToYuan(o.price) : "市价"}
                    </td>
                    <td className="num px-2.5 text-right">{formatQty(o.qty)}</td>
                    <td className="num px-2.5 text-right">{formatQty(o.filled_qty)}</td>
                    <td className="px-2.5">
                      <span
                        data-status={o.status}
                        className={`inline-flex items-center rounded-[var(--radius)] border px-1.5 py-0.5 text-[11px] whitespace-nowrap ${orderStatusTone(o.status)}`}
                        title={o.reject_reason || undefined}
                      >
                        {o.status_label}
                      </span>
                      {o.reject_reason ? (
                        <span className="ml-1 text-[11px] text-destructive" title={o.reject_reason}>
                          {o.reject_reason}
                        </span>
                      ) : null}
                    </td>
                    <td className="num px-2.5 text-right text-ink-2">
                      {o.reservation.cash_cents > 0
                        ? `现金 ${centsToYuan(o.reservation.cash_cents)}`
                        : o.reservation.security_shares > 0
                          ? `${formatQty(o.reservation.security_shares)} 股`
                          : "—"}
                    </td>
                    <td className="px-2.5">
                      {isCancelableStatus(o.status) ? (
                        <button
                          type="button"
                          disabled={busy !== null}
                          onClick={() => onCancel(o.order_id)}
                          data-action="cancel-order"
                          className="rounded-[var(--radius)] border border-border px-2 py-0.5 text-[11px] hover:bg-muted disabled:opacity-50"
                        >
                          {busy === "cancel" ? "撤单中…" : "撤单"}
                        </button>
                      ) : o.status === "pending_cancel" ? (
                        <span className="text-[11px] text-warn">撤单中</span>
                      ) : (
                        <span className="text-ink-3">—</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )
        ) : null}

        {tab === "positions" ? (
          positions.length === 0 ? (
            <Empty text="当前空仓。成交后会按 T+1 批次出现在这里。" />
          ) : (
            <table className="w-full text-xs">
              <thead>
                <tr className="border-b border-border text-ink-2">
                  {["标的", "总量", "可用", "冻结", "锁定（T+1）", "成本价", "现价", "市值", "浮盈", "已实现盈亏"].map(
                    (head) => (
                      <th key={head} scope="col" className="px-2.5 py-2 text-left font-normal whitespace-nowrap">
                        {head}
                      </th>
                    ),
                  )}
                </tr>
              </thead>
              <tbody>
                {positions.map((p) => (
                  <tr key={p.symbol} className="h-[38px] border-b border-border last:border-b-0">
                    <td className="num px-2.5 whitespace-nowrap">
                      {p.symbol} <span className="text-ink-3">{p.display_name}</span>
                    </td>
                    <td className="num px-2.5 text-right">{formatQty(p.total_qty)}</td>
                    <td className="num px-2.5 text-right">{formatQty(p.available_qty)}</td>
                    <td className="num px-2.5 text-right">{formatQty(p.frozen_qty)}</td>
                    <td className="num px-2.5 text-right">{formatQty(p.locked_qty)}</td>
                    <td className="num px-2.5 text-right">{centsToYuan(p.avg_cost_cents)}</td>
                    <td className="num px-2.5 text-right">
                      {p.last_price !== null ? centsToYuan(p.last_price) : "—"}
                    </td>
                    <td className="num px-2.5 text-right">{centsToYuan(p.market_value_cents)}</td>
                    <td className={`num px-2.5 text-right ${pnlTone(p.unrealized_pnl_cents)}`}>
                      {signedYuan(p.unrealized_pnl_cents)}
                    </td>
                    <td className={`num px-2.5 text-right ${pnlTone(p.realized_pnl_cents)}`}>
                      {signedYuan(p.realized_pnl_cents)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )
        ) : null}

        {tab === "fills" ? (
          fills.length === 0 ? (
            <Empty text="暂无成交明细。" />
          ) : (
            <table className="w-full text-xs">
              <thead>
                <tr className="border-b border-border text-ink-2">
                  {["时间", "标的", "方向", "价格（元）", "数量", "佣金", "印花税", "成交金额", "结算"].map(
                    (head) => (
                      <th key={head} scope="col" className="px-2.5 py-2 text-left font-normal whitespace-nowrap">
                        {head}
                      </th>
                    ),
                  )}
                </tr>
              </thead>
              <tbody>
                {fills.map((f) => (
                  <tr key={f.fill_id} className="h-[38px] border-b border-border last:border-b-0">
                    <td className="num px-2.5 whitespace-nowrap text-ink-3">{stampOf(f.created_at)}</td>
                    <td className="num px-2.5">{f.symbol}</td>
                    <td className={`px-2.5 ${f.side === "buy" ? "text-up" : "text-down"}`}>
                      {sideLabel(f.side)}
                    </td>
                    <td className="num px-2.5 text-right">{centsToYuan(f.price)}</td>
                    <td className="num px-2.5 text-right">{formatQty(f.qty)}</td>
                    <td className="num px-2.5 text-right">{centsToYuan(f.commission_cents)}</td>
                    <td className="num px-2.5 text-right">{centsToYuan(f.stamp_tax_cents)}</td>
                    <td className="num px-2.5 text-right">{centsToYuan(f.cash_amount_cents)}</td>
                    <td className="px-2.5 text-ink-2">{f.settlement_status === "settled" ? "已清算" : f.settlement_status}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )
        ) : null}

        {tab === "ledger" ? (
          ledger.length === 0 ? (
            <Empty text="暂无资金流水。" />
          ) : (
            <table className="w-full text-xs">
              <thead>
                <tr className="border-b border-border text-ink-2">
                  {["时间", "类型", "分录（资产 · 桶 · 变动）", "关联"].map((head) => (
                    <th key={head} scope="col" className="px-2.5 py-2 text-left font-normal whitespace-nowrap">
                      {head}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {ledger.map((tx) => (
                  <tr key={tx.tx_id} className="border-b border-border align-top last:border-b-0">
                    <td className="num px-2.5 py-2 whitespace-nowrap text-ink-3">{stampOf(tx.created_at)}</td>
                    <td className="px-2.5 py-2 whitespace-nowrap">{txTypeLabel(tx.tx_type)}</td>
                    <td className="px-2.5 py-2">
                      <ul className="flex flex-col gap-0.5">
                        {tx.entries.map((entry, idx) => (
                          <li key={`${tx.tx_id}-${idx}`} className="num flex flex-wrap gap-2">
                            <span
                              className={
                                entry.delta > 0 ? "text-up" : entry.delta < 0 ? "text-down" : "text-ink-2"
                              }
                            >
                              {entryText(entry)}
                            </span>
                            <span className="text-ink-3">{bucketLabel(entry.bucket)}</span>
                          </li>
                        ))}
                      </ul>
                    </td>
                    <td className="px-2.5 py-2 text-ink-3">
                      {tx.ref_type ? `${tx.ref_type} ${tx.ref_id.slice(0, 8)}` : "—"}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )
        ) : null}
      </div>

      {tab !== "positions" && cursors[tab] ? (
        <div className="border-t border-border px-3 py-2 text-center">
          <button
            type="button"
            onClick={() => onLoadMore(tab)}
            className="rounded-[var(--radius)] border border-border px-3 py-1 text-xs hover:bg-muted"
          >
            加载更早的记录
          </button>
        </div>
      ) : null}
    </section>
  );
}

function Empty({ text }: { text: string }) {
  return (
    <p className="px-3 py-6 text-center text-sm text-ink-2" role="status">
      {text}
    </p>
  );
}
