import { describe, expect, it } from "vitest";

import {
  aiLabel,
  barsFromMarketBars,
  bindingStatusLabel,
  formatSharpe,
  participantDisplayName,
  participantStatusLabel,
  parseBindingParamsInput,
  runMatchesStrategy,
  splitLeaderboardRows,
  summarizeSeasons,
  strategyShortId,
} from "./market";
import type { LeaderboardRow, SeasonPerformanceView } from "./market";

function row(overrides: Partial<LeaderboardRow>): LeaderboardRow {
  return {
    rank: null,
    account_id: "acc-1",
    owner_type: "human",
    display_name: "用户 #1",
    absolute_return: "0.02",
    normalized_return: "0.03",
    drawdown: "0.01",
    sharpe: "1.25",
    win_rate: "0.5",
    turnover_cents: 100,
    fees_paid_cents: 10,
    active_days: 10,
    season_days: 10,
    sample_sufficient: true,
    equity_cents: 1_000_000,
    ...overrides,
  };
}

describe("S2e AI 标签与参与者展示", () => {
  it("身份 × 风格中文标签；缺字段退回中性称谓", () => {
    expect(aiLabel("retail", "conservative")).toBe("AI 散户·保守型");
    expect(aiLabel("market_maker", "steady")).toBe("AI 做市商·稳健型");
    expect(aiLabel("capital_player", "aggressive")).toBe("AI 资本玩家·激进型");
    expect(aiLabel("", "")).toBe("AI 模拟参与者");
    expect(aiLabel("unknown", "steady")).toBe("AI unknown·稳健型");
  });

  it("参与者展示名明确 AI 模拟参与者身份", () => {
    expect(
      participantDisplayName({
        owner_type: "ai",
        display_name: "AI 基金·稳健型",
        ai_identity: "fund",
        ai_style: "steady",
      }),
    ).toContain("模拟参与者");
    expect(participantDisplayName({ owner_type: "human", display_name: "用户 #9" })).toBe("用户 #9");
  });

  it("状态映射与未知值原样", () => {
    expect(participantStatusLabel("active")).toBe("正常");
    expect(participantStatusLabel("paused")).toBe("已暂停");
    expect(participantStatusLabel("frozen")).toBe("已冻结");
    expect(participantStatusLabel("future")).toBe("future");
    expect(bindingStatusLabel("active")).toBe("生效中");
    expect(bindingStatusLabel("revoked")).toBe("已解绑");
  });
});

describe("S2e 排行榜与历史赛季纯函数", () => {
  it("样本充足 / 不足分组，保持后端顺序", () => {
    const items = [
      row({ account_id: "a", sample_sufficient: true, rank: 1 }),
      row({ account_id: "b", sample_sufficient: false, normalized_return: null }),
      row({ account_id: "c", sample_sufficient: true, rank: 2 }),
    ];
    const split = splitLeaderboardRows(items);
    expect(split.ranked.map((r) => r.account_id)).toEqual(["a", "c"]);
    expect(split.insufficient.map((r) => r.account_id)).toEqual(["b"]);
  });

  it("夏普格式化与缺失值", () => {
    expect(formatSharpe("1.2345")).toBe("1.23");
    expect(formatSharpe("-0.5")).toBe("-0.50");
    expect(formatSharpe(null)).toBe("—");
    expect(formatSharpe("")).toBe("—");
  });

  it("跨赛季摘要：简单平均、归一化仅统计样本充足赛季", () => {
    const make = (overrides: Partial<SeasonPerformanceView>): SeasonPerformanceView => ({
      market_id: "m1",
      name: "S1",
      season_no: 1,
      season_label: "S1",
      status: "settled",
      start_date: "2026-01-01",
      end_date: "2026-02-01",
      entry_trade_date: "2026-01-01",
      initial_capital_cents: 100_000_000,
      equity_cents: 110_000_000,
      absolute_return: "0.10",
      normalized_return: "0.12",
      active_days: 10,
      season_days: 20,
      sample_sufficient: true,
      drawdown: "0.01",
      sharpe: "1.0",
      win_rate: "0.5",
      turnover_cents: 0,
      fees_paid_cents: 0,
      strategy_id: null,
      strategy_version: null,
      settlement_id: "s1",
      ...overrides,
    });
    const summary = summarizeSeasons([
      make({}),
      make({ market_id: "m2", status: "trading", absolute_return: "-0.02", normalized_return: "9.9", sample_sufficient: false }),
      make({ market_id: "m3", status: "archived", absolute_return: "0.04", normalized_return: "0.06", sample_sufficient: true }),
    ]);
    expect(summary.count).toBe(3);
    expect(summary.settledCount).toBe(2);
    expect(summary.avgAbsolute).toBeCloseTo(0.04, 8);
    expect(summary.avgNormalized).toBeCloseTo(0.09, 8);
    expect(summarizeSeasons([]).avgAbsolute).toBeNull();
  });

  it("策略 / 回测匹配与 ID 截断", () => {
    expect(runMatchesStrategy({ strategy_id: "s1", strategy_version: 2 }, "s1", 2)).toBe(true);
    expect(runMatchesStrategy({ strategy_id: "s1", strategy_version: 1 }, "s1", 2)).toBe(false);
    expect(runMatchesStrategy({ strategy_id: null, strategy_version: null }, "s1", 2)).toBe(false);
    expect(strategyShortId("11111111-2222-3333-4444-555555555555")).toBe("11111111…");
    expect(strategyShortId(null)).toBe("—");
  });

  it("绑定参数 JSON 校验", () => {
    expect(parseBindingParamsInput("{}")).toEqual({ ok: true, params: {} });
    expect(parseBindingParamsInput("  ")).toEqual({ ok: true, params: {} });
    expect(parseBindingParamsInput('{"fast": 5}')).toEqual({ ok: true, params: { fast: 5 } });
    expect(parseBindingParamsInput("[1,2]").ok).toBe(false);
    expect(parseBindingParamsInput("null").ok).toBe(false);
    expect(parseBindingParamsInput("{bad").ok).toBe(false);
  });

  it("K 线分→元转换", () => {
    expect(
      barsFromMarketBars([
        { time: "2026-12-24", open: 1000, high: 1100, low: 990, close: 1050, volume: 100, amount: 105000, trade_count: 3 },
      ]),
    ).toEqual([{ time: "2026-12-24", open: 10, high: 11, low: 9.9, close: 10.5 }]);
  });
});
