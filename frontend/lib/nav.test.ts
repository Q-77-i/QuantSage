/**
 * 页头「当前项」判据的用例（`lib/nav.ts`）。
 *
 * 两条容易写错、且错了不报错的：根路径的前缀匹配会让全站点亮「首页」；
 * 深链（`?run=<id>`）与子路径（`/research/<id>`）要各自落到正确的项。
 */

import { describe, expect, it } from "vitest";

import { activeHref, ADMIN_NAV_ITEM, isActive, NAV_ITEMS, navItemsFor, QUICK_ENTRIES } from "./nav";

describe("activeHref", () => {
  it("根路径只有精确相等才算（前缀匹配会让全站点亮「首页」）", () => {
    expect(activeHref("/")).toBe("/");
    expect(activeHref("/backtest")).toBe("/backtest");
    expect(activeHref("/factor")).toBe("/factor");
  });

  it("对话页在 /chat 上点亮「对话」，而根治路径点亮「首页」（M10a 的搬迁判据）", () => {
    expect(activeHref("/chat")).toBe("/chat");
    expect(activeHref("/chat/")).toBe("/chat");
    // 反过来钉住搬迁：研究首页不该点亮「对话」，对话页也不该点亮「首页」
    expect(isActive("/", "/chat")).toBe(false);
    expect(isActive("/chat", "/")).toBe(false);
    // 前缀相同但不是同一项
    expect(activeHref("/chats")).toBeNull();
  });

  it("子路径与末尾斜杠都算同一项", () => {
    expect(activeHref("/backtest/")).toBe("/backtest");
    expect(activeHref("/strategies/abc")).toBe("/strategies");
    expect(activeHref("/space/")).toBe("/space");
    expect(activeHref("/market")).toBe("/market");
    expect(activeHref("/market/")).toBe("/market");
  });

  it("前缀相同但不是同一项的不点亮（/backtestX 不是回测）", () => {
    expect(activeHref("/backtesting")).toBeNull();
    expect(activeHref("/papers")).toBeNull();
  });

  it("研报页与深度研究都归「深度研究」（M8 起它是一级入口，不再是模拟盘的附属）", () => {
    expect(activeHref("/research")).toBe("/research");
    expect(activeHref("/research/225eb8a3-9f56")).toBe("/research");
    expect(activeHref("/research/runs/abc")).toBe("/research");
    // 反过来钉住那次错高亮：深度研究的页面**不该**点亮模拟盘
    expect(isActive("/research", "/paper")).toBe(false);
  });

  it("不在导航里的页面（公开分享页 / 打印页）不点亮任何一项", () => {
    expect(activeHref("/r/some-token")).toBeNull();
    expect(activeHref("/print/abc")).toBeNull();
    expect(activeHref(null)).toBeNull();
  });

  it("清单自身没有重复 href 或 key（新增项时别撞）", () => {
    const hrefs = NAV_ITEMS.map((item) => item.href);
    const keys = NAV_ITEMS.map((item) => item.key);
    expect(new Set(hrefs).size).toBe(hrefs.length);
    expect(new Set(keys).size).toBe(keys.length);
  });

  it("每一项都能被自己的 href 点亮（清单与判据不漂移）", () => {
    for (const item of NAV_ITEMS) {
      expect(activeHref(item.href)).toBe(item.href);
    }
  });
});

describe("首页快捷入口与页头", () => {
  it("**顺序与页头完全对应**（去掉「首页」自己——你就站在这儿）", () => {
    const expected = NAV_ITEMS.filter((item) => item.key !== "home").map((item) => item.href);
    expect(QUICK_ENTRIES.map((entry) => entry.href)).toEqual(expected);
  });

  it("标签也与页头一致（文案可以更长，名字不该两个样）", () => {
    const labels = new Map(NAV_ITEMS.map((item) => [item.href, item.label]));
    for (const entry of QUICK_ENTRIES) {
      expect(entry.label).toBe(labels.get(entry.href));
    }
  });

  it("每张卡都有「去哪儿能干什么」，不是复述功能名", () => {
    for (const entry of QUICK_ENTRIES) {
      expect(entry.hint.length).toBeGreaterThan(8);
      expect(entry.hint).not.toBe(entry.label);
    }
  });
});

describe("navItemsFor（E2b：admin 才看得见的第 11 项）", () => {
  it("普通人拿到的就是 NAV_ITEMS 本身（没多也没少）", () => {
    expect(navItemsFor("user")).toBe(NAV_ITEMS);
    expect(navItemsFor(undefined)).toBe(NAV_ITEMS);
    expect(navItemsFor(null)).toBe(NAV_ITEMS);
  });

  it("admin 多且只多一项：运维，挂在末尾", () => {
    const items = navItemsFor("admin");

    expect(items).toHaveLength(NAV_ITEMS.length + 1);
    expect(items.slice(0, NAV_ITEMS.length)).toEqual([...NAV_ITEMS]);
    expect(items[items.length - 1]).toEqual(ADMIN_NAV_ITEM);
  });

  it("admin 站在 /admin 上点得亮（高亮的判据要比「显示哪些」宽一档）", () => {
    expect(activeHref("/admin")).toBe("/admin");
    expect(isActive("/admin", ADMIN_NAV_ITEM.href)).toBe(true);
  });

  it("隐藏入口不是门：普通人在 /admin 上不点亮任何一项（页面自己说明权限不足）", () => {
    // 页头不显示这一项，但 URL 敲得进来——高亮判据不区分角色，故这里只钉住「不炸」
    expect(navItemsFor("user").some((item) => item.href === "/admin")).toBe(false);
  });
});
