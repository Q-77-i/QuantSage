"use client";

export type MarketView =
  | "terminal"
  | "leaderboard"
  | "season-report"
  | "history"
  | "bindings"
  | "participants";

const TABS: { key: MarketView; label: string }[] = [
  { key: "terminal", label: "交易终端" },
  { key: "leaderboard", label: "排行榜" },
  { key: "season-report", label: "赛季报告" },
  { key: "history", label: "历史赛季" },
  { key: "bindings", label: "策略绑定" },
  { key: "participants", label: "参与者" },
];

export function parseMarketView(value: string | null | undefined): MarketView {
  return TABS.some((tab) => tab.key === value) ? (value as MarketView) : "terminal";
}

export function MarketTabs({
  view,
  onChange,
}: {
  view: MarketView;
  onChange: (view: MarketView) => void;
}) {
  return (
    <nav
      role="tablist"
      aria-label="共享市场视图"
      className="mt-4 flex gap-1 overflow-x-auto border-b border-border pb-1"
    >
      {TABS.map((tab) => {
        const active = tab.key === view;
        return (
          <button
            key={tab.key}
            type="button"
            role="tab"
            aria-selected={active}
            data-view={tab.key}
            onClick={() => onChange(tab.key)}
            className={`shrink-0 rounded-[var(--radius)] px-3 py-1.5 text-sm whitespace-nowrap ${
              active
                ? "bg-brand/12 font-medium text-brand"
                : "text-ink-3 hover:bg-muted hover:text-foreground"
            }`}
          >
            {tab.label}
          </button>
        );
      })}
    </nav>
  );
}
