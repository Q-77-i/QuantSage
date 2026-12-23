"use client";

import { useSearchParams } from "next/navigation";
import { Suspense } from "react";

import { MarketTerminal } from "@/components/market/terminal";

export default function MarketPage() {
  return (
    <Suspense fallback={<Bootstrap />}>
      <MarketPageInner />
    </Suspense>
  );
}

function MarketPageInner() {
  const params = useSearchParams();
  return (
    <MarketTerminal
      initialMarketId={params.get("market")}
      initialView={params.get("view")}
    />
  );
}

function Bootstrap() {
  return (
    <main className="mx-auto max-w-[1400px] px-4 py-6">
      <div className="h-8 w-40 animate-pulse rounded-[var(--radius)] bg-muted" />
      <div className="mt-4 h-24 animate-pulse rounded-[var(--radius)] border border-border bg-muted/60" />
      <div className="mt-4 h-64 animate-pulse rounded-[var(--radius)] border border-border bg-muted/60" />
    </main>
  );
}
