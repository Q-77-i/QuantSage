import { describe, expect, it } from "vitest";

import {
  centsToYuan,
  estimateFees,
  formatChangePct,
  formatQty,
  formatRatio,
  isCancelableStatus,
  mergeTrades,
  newClientOrderId,
  parseBookData,
  parseMarketStatus,
  parseTradeTrades,
  txTypeLabel,
  validateOrderForm,
  yuanToCents,
} from "./market";
import type { TradeTapeItem } from "./market";

describe("金额与价格换算", () => {
  it("元字符串严格转整数分（不经浮点乘法）", () => {
    expect(yuanToCents("1500")).toBe(150000);
    expect(yuanToCents("1500.5")).toBe(150050);
    expect(yuanToCents("0.01")).toBe(1);
    expect(yuanToCents("12.345")).toBeNull();
    expect(yuanToCents("-1")).toBeNull();
    expect(yuanToCents("1,500")).toBeNull();
    expect(yuanToCents("abc")).toBeNull();
  });

  it("分转元两位小数与千分位；缺失值显示占位符", () => {
    expect(centsToYuan(15_003_750)).toBe("150,037.50");
    expect(centsToYuan(0)).toBe("0.00");
    expect(centsToYuan(null)).toBe("—");
  });

  it("数量与收益 / 涨跌格式化", () => {
    expect(formatQty(1000)).toBe("1,000");
    expect(formatRatio("0.00006250")).toBe("+0.01%");
    expect(formatRatio("-0.0002")).toBe("-0.02%");
    expect(formatRatio(null)).toBe("—");
    expect(formatChangePct("1.2345")).toBe("+1.23%");
    expect(formatChangePct("-0.5")).toBe("-0.50%");
  });
});

describe("费用预估与 SPEC 示例一致", () => {
  it("买入 100 股 @1500 元冻结 15,003,750 分", () => {
    expect(estimateFees("buy", 100, 150000)).toEqual({
      grossCents: 15_000_000,
      commissionCents: 3750,
      stampTaxCents: 0,
      totalFeeCents: 3750,
      reserveCents: 15_003_750,
      netProceedsCents: 0,
    });
  });

  it("卖出 100 股 @1500 元：佣金 3,750 分、印花税 7,500 分", () => {
    expect(estimateFees("sell", 100, 150000)).toEqual({
      grossCents: 15_000_000,
      commissionCents: 3750,
      stampTaxCents: 7500,
      totalFeeCents: 11_250,
      reserveCents: 0,
      netProceedsCents: 14_988_750,
    });
  });

  it("最低佣金 500 分；印花税 half-up", () => {
    const fee = estimateFees("buy", 100, 100);
    expect(fee?.commissionCents).toBe(500);
    const sell = estimateFees("sell", 100, 100);
    expect(sell?.stampTaxCents).toBe(5);
    expect(estimateFees("buy", 0, 100)).toBeNull();
    expect(estimateFees("buy", 100, 0)).toBeNull();
  });
});

describe("下单表单校验", () => {
  const base = { side: "buy" as const, orderType: "limit" as const, tif: "day" as const, priceYuan: "1500.00", qty: "100" };
  it("合法限价单", () => {
    expect(validateOrderForm(base)).toEqual({
      ok: true,
      side: "buy",
      orderType: "limit",
      tif: "day",
      priceCents: 150000,
      qty: 100,
    });
  });

  it("整手 100 股与正整数数量", () => {
    expect(validateOrderForm({ ...base, qty: "150" }).ok).toBe(false);
    expect(validateOrderForm({ ...base, qty: "0" }).ok).toBe(false);
    expect(validateOrderForm({ ...base, qty: "1.5" }).ok).toBe(false);
    expect(validateOrderForm({ ...base, qty: "1000" }).ok).toBe(true);
  });

  it("限价必须为正且最多两位小数", () => {
    expect(validateOrderForm({ ...base, priceYuan: "0" }).ok).toBe(false);
    expect(validateOrderForm({ ...base, priceYuan: "12.345" }).ok).toBe(false);
    expect(validateOrderForm({ ...base, priceYuan: "0.01" }).ok).toBe(true);
  });

  it("市价单强制 IOC 且不带价格", () => {
    expect(validateOrderForm({ ...base, orderType: "market", tif: "ioc" })).toEqual({
      ok: true,
      side: "buy",
      orderType: "market",
      tif: "ioc",
      priceCents: null,
      qty: 100,
    });
    expect(validateOrderForm({ ...base, orderType: "market", tif: "day" }).ok).toBe(false);
  });
});

describe("client_order_id 与订单状态", () => {
  it("仅含允许字符且 ≤64 字符", () => {
    const id = newClientOrderId(1700000000000, "abc12345");
    expect(id).toMatch(/^[A-Za-z0-9_.:-]{1,64}$/);
    expect(id.startsWith("web-")).toBe(true);
  });

  it("可撤状态仅 queued / open / partially_filled", () => {
    expect(isCancelableStatus("queued")).toBe(true);
    expect(isCancelableStatus("open")).toBe(true);
    expect(isCancelableStatus("partially_filled")).toBe(true);
    expect(isCancelableStatus("pending_cancel")).toBe(false);
    expect(isCancelableStatus("filled")).toBe(false);
    expect(isCancelableStatus("cancelled")).toBe(false);
  });

  it("流水类型中文映射，未知类型原样显示", () => {
    expect(txTypeLabel("genesis_funding")).toBe("初始入金");
    expect(txTypeLabel("settle_trade")).toBe("成交结算");
    expect(txTypeLabel("future_type")).toBe("future_type");
  });
});

describe("WebSocket 数据解析", () => {
  it("订单簿档位解析与非法输入拒绝", () => {
    const parsed = parseBookData({
      bids: [{ price: 149000, qty: 100, order_count: 1 }],
      asks: [],
      last_price: 149000,
      prev_close: 150000,
      engine_seq: 4,
    });
    expect(parsed?.bids[0].price).toBe(149000);
    expect(parsed?.asks).toEqual([]);
    expect(parseBookData({ bids: "bad", asks: [] })).toBeNull();
    expect(parseBookData(null)).toBeNull();
  });

  it("成交流按 trade_id 去重、按 engine_seq 倒序并截断", () => {
    const trade = (id: string, seq: number): TradeTapeItem => ({
      trade_id: id,
      symbol: "600519",
      price: 150000,
      qty: 100,
      aggressor_side: "buy",
      engine_seq: seq,
      trade_date: "2026-12-24",
      created_at: "2026-12-24T02:00:00.000Z",
    });
    const existing = [trade("t2", 5), trade("t1", 3)];
    const incoming = [trade("t3", 7), trade("t2", 5)];
    const merged = mergeTrades(existing, incoming, 2);
    expect(merged.map((t) => t.trade_id)).toEqual(["t3", "t2"]);
    const parsed = parseTradeTrades({ symbol: "600519", trades: [trade("t1", 3)] });
    expect(parsed).toHaveLength(1);
    expect(parseTradeTrades({ trades: [{ bad: true }] })).toBeNull();
  });

  it("市场状态解析", () => {
    expect(parseMarketStatus({ status: "closed", phase: "closed", trade_date: "2026-12-24", phase_seq: 7 })).toEqual({
      status: "closed",
      phase: "closed",
      trade_date: "2026-12-24",
      phase_seq: 7,
    });
    expect(parseMarketStatus({})).toBeNull();
  });
});
