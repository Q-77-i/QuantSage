"use client";

import { useEffect, useMemo, useRef, useState } from "react";

import { Field, Input, Select } from "@/components/ui/form-controls";
import {
  centsToYuan,
  estimateFees,
  signedYuan,
  validateOrderForm,
  yuanToCents,
} from "@/lib/market";
import type { OrderFormInput, SymbolInfo } from "@/lib/market";
import type { ActionKind, ActionResult } from "@/components/market/use-market-terminal";

const ORDER_PHASES = ["opening_auction", "continuous", "closing_auction"];
const AUCTION_PHASES = ["opening_auction", "closing_auction"];

export function OrderTicket({
  symbolInfo,
  marketPhase,
  hasAccount,
  busy,
  actionError,
  onSubmit,
}: {
  symbolInfo: SymbolInfo | null;
  marketPhase: string | null;
  hasAccount: boolean;
  busy: ActionKind | null;
  actionError: string | null;
  onSubmit: (input: OrderFormInput, symbol: string) => Promise<ActionResult>;
}) {
  const [side, setSide] = useState<"buy" | "sell">("buy");
  const [orderType, setOrderType] = useState<"limit" | "market">("limit");
  const [tif, setTif] = useState<"day" | "ioc">("day");
  const [priceYuan, setPriceYuan] = useState("");
  const [qty, setQty] = useState("100");
  const [feedback, setFeedback] = useState<string | null>(null);
  const lastSymbolRef = useRef<string | null>(null);

  useEffect(() => {
    const symbol = symbolInfo?.symbol ?? null;
    if (!symbol || lastSymbolRef.current === symbol) return;
    lastSymbolRef.current = symbol;
    const px = symbolInfo?.last_price ?? symbolInfo?.prev_close ?? null;
    setPriceYuan(px !== null ? (px / 100).toFixed(2) : "");
    setQty("100");
    setOrderType("limit");
    setTif("day");
    setFeedback(null);
  }, [symbolInfo?.symbol, symbolInfo?.last_price, symbolInfo?.prev_close]);

  const effectiveTif: "day" | "ioc" = orderType === "market" ? "ioc" : tif;
  const formInput: OrderFormInput = { side, orderType, tif: effectiveTif, priceYuan, qty };
  const validated = validateOrderForm(formInput);
  const phaseAllows = marketPhase !== null && ORDER_PHASES.includes(marketPhase);
  const inAuction = marketPhase !== null && AUCTION_PHASES.includes(marketPhase);
  const blockReason =
    !hasAccount
      ? "加入赛季后可下单"
      : !phaseAllows
        ? "当前阶段不接受新订单"
        : !symbolInfo
          ? "请选择标的"
          : symbolInfo.status !== "active"
            ? "标的当前不可交易（停牌 / 停用）"
            : orderType === "market" && inAuction
              ? "集合竞价阶段不接受市价单"
              : null;

  const estimate = useMemo(() => {
    const qtyNum = /^\d+$/.test(qty.trim()) ? Number(qty.trim()) : NaN;
    let refPrice: number | null = null;
    if (orderType === "market") {
      refPrice = side === "buy" ? symbolInfo?.limit_up ?? null : symbolInfo?.limit_down ?? null;
    } else {
      refPrice = yuanToCents(priceYuan);
    }
    if (!Number.isFinite(qtyNum) || qtyNum <= 0 || refPrice === null || refPrice <= 0) return null;
    return estimateFees(side, qtyNum, refPrice);
  }, [side, orderType, priceYuan, qty, symbolInfo?.limit_up, symbolInfo?.limit_down]);

  async function handleSubmit() {
    if (blockReason || busy !== null || !symbolInfo) return;
    setFeedback(null);
    const result = await onSubmit(formInput, symbolInfo.symbol);
    if (result.order) {
      setFeedback(
        result.ok
          ? `已提交：${result.order.status_label} · ${result.order.client_order_id}`
          : `订单被拒：${result.order.reject_reason || result.order.status_label}`,
      );
    }
  }

  return (
    <section aria-label="交易委托" className="rounded-[var(--radius)] border border-border p-3">
      <div className="flex items-baseline justify-between">
        <h2 className="font-heading text-sm font-semibold">交易委托</h2>
        <span className="num text-xs text-ink-3">{symbolInfo ? `${symbolInfo.symbol} ${symbolInfo.display_name}` : "未选标的"}</span>
      </div>

      <div className="mt-3 grid grid-cols-2 gap-1" role="group" aria-label="买卖方向">
        <button
          type="button"
          data-side="buy"
          aria-pressed={side === "buy"}
          onClick={() => setSide("buy")}
          className={`h-8 rounded-[var(--radius)] border text-sm font-medium ${
            side === "buy"
              ? "border-up/50 bg-up/10 text-up"
              : "border-border text-ink-2 hover:bg-muted"
          }`}
        >
          买入
        </button>
        <button
          type="button"
          data-side="sell"
          aria-pressed={side === "sell"}
          onClick={() => setSide("sell")}
          className={`h-8 rounded-[var(--radius)] border text-sm font-medium ${
            side === "sell"
              ? "border-down/50 bg-down/10 text-down"
              : "border-border text-ink-2 hover:bg-muted"
          }`}
        >
          卖出
        </button>
      </div>

      <div className="mt-3 grid grid-cols-2 gap-2">
        <Field label="订单类型" htmlFor="market-order-type">
          <Select
            id="market-order-type"
            value={orderType}
            onChange={(event) => {
              const next = event.target.value as "limit" | "market";
              setOrderType(next);
              if (next === "market") setTif("ioc");
            }}
          >
            <option value="limit">限价单</option>
            <option value="market">市价单（IOC）</option>
          </Select>
        </Field>
        <Field label="有效期" htmlFor="market-order-tif">
          <Select
            id="market-order-tif"
            value={effectiveTif}
            disabled={orderType === "market"}
            onChange={(event) => setTif(event.target.value as "day" | "ioc")}
          >
            <option value="day">当日有效（DAY）</option>
            <option value="ioc">立即成交否则撤销（IOC）</option>
          </Select>
        </Field>
        <Field label="价格（元）" htmlFor="market-order-price">
          <Input
            id="market-order-price"
            inputMode="decimal"
            value={orderType === "market" ? "" : priceYuan}
            disabled={orderType === "market"}
            placeholder={orderType === "market" ? "市价" : "1500.00"}
            onChange={(event) => setPriceYuan(event.target.value)}
            className="num w-full text-right"
          />
        </Field>
        <Field label="数量（股，100 股整数倍）" htmlFor="market-order-qty">
          <Input
            id="market-order-qty"
            inputMode="numeric"
            value={qty}
            onChange={(event) => setQty(event.target.value)}
            className="num w-full text-right"
          />
        </Field>
      </div>

      {estimate ? (
        <dl className="mt-3 grid grid-cols-2 gap-x-3 gap-y-1 rounded-[var(--radius)] bg-muted/50 px-3 py-2 text-xs">
          <div className="flex justify-between gap-2">
            <dt className="text-ink-3">预估成交额</dt>
            <dd className="num">{centsToYuan(estimate.grossCents)}</dd>
          </div>
          <div className="flex justify-between gap-2">
            <dt className="text-ink-3">佣金</dt>
            <dd className="num">{centsToYuan(estimate.commissionCents)}</dd>
          </div>
          <div className="flex justify-between gap-2">
            <dt className="text-ink-3">印花税</dt>
            <dd className="num">{centsToYuan(estimate.stampTaxCents)}</dd>
          </div>
          {side === "buy" ? (
            <div className="flex justify-between gap-2">
              <dt className="text-ink-3">冻结上限</dt>
              <dd className="num">{centsToYuan(estimate.reserveCents)}</dd>
            </div>
          ) : (
            <div className="flex justify-between gap-2">
              <dt className="text-ink-3">预计净得</dt>
              <dd className="num">{signedYuan(estimate.netProceedsCents)}</dd>
            </div>
          )}
          <p className="col-span-2 text-[11px] text-ink-3">
            {orderType === "market"
              ? `按${side === "buy" ? "涨停价" : "跌停价"}估算上限；实际按逐笔撮合价与订单累计费用分摊。`
              : "预估按订单级费用口径；实际以清算结果为准。"}
          </p>
        </dl>
      ) : null}

      {!validated.ok && qty.trim() !== "" ? (
        <p className="mt-2 text-xs text-ink-3">{validated.error}</p>
      ) : null}

      {blockReason ? <p className="mt-3 text-xs text-warn">{blockReason}</p> : null}
      {orderType === "market" ? (
        <p className="mt-2 text-[11px] text-ink-3">
          市价单按对手方最优价成交，剩余立即撤销；集合竞价阶段不接受市价单。
        </p>
      ) : null}

      <button
        type="button"
        onClick={() => void handleSubmit()}
        disabled={blockReason !== null || busy !== null || !validated.ok}
        data-action="submit-order"
        className="mt-3 h-9 w-full rounded-[var(--radius)] bg-brand text-sm font-medium text-brand-ink disabled:opacity-50"
      >
        {busy === "submit" ? "提交中…" : `${side === "buy" ? "买入" : "卖出"} ${symbolInfo?.symbol ?? ""}`}
      </button>

      {actionError ? (
        <p role="alert" className="mt-2 rounded-[var(--radius)] border border-destructive/40 bg-destructive/10 px-2 py-1.5 text-xs text-destructive">
          {actionError}
        </p>
      ) : null}
      {feedback ? (
        <p role="status" className="mt-2 text-xs text-ink-2">
          {feedback}
        </p>
      ) : null}
    </section>
  );
}
