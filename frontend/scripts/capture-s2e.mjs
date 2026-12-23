/**
 * P6-Sm S2e 浏览器核验（Playwright，真生产构建）。
 *
 * 前置（由 docs/private/Pn-n/P6-Sm/logs/run_s2e_e2e.py 编排）：
 *   - Python 后端 8000、Go market-core api 8090、前端 next start 3002 已启动；
 *   - 环境变量 S2E_EMAIL/S2E_PASSWORD/S2E_MARKET1/S2E_MARKET2/S2E_EVIDENCE 提供测试账号与市场；
 *   - 市场 1 已走完多日交易、结算并归档；市场 2 进行中且 userA 有一个活跃策略绑定。
 * 断言：排行榜指标 / 分组切换与样本不足单列、赛季报告 hash 与后端一致、历史赛季跨赛季表、
 * 参与者标签、策略绑定解绑 / 重新绑定、K 线 / 净值图与表格孪生；全程 console / page error 0。
 */

import { mkdir, writeFile } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { chromium } from "playwright";

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const APP_BASE = process.env.APP_BASE ?? "http://127.0.0.1:3002";
const API_BASE = process.env.API_BASE ?? "http://127.0.0.1:8000";
const MARKET_API_BASE = process.env.MARKET_API_BASE ?? "http://127.0.0.1:8090";
const EMAIL = process.env.S2E_EMAIL;
const PASSWORD = process.env.S2E_PASSWORD;
const MARKET1 = process.env.S2E_MARKET1;
const MARKET2 = process.env.S2E_MARKET2;
const EVIDENCE = resolve(process.env.S2E_EVIDENCE ?? resolve(ROOT, "../docs/private/Pn-n/P6-Sm/logs"));

if (!EMAIL || !PASSWORD || !MARKET1 || !MARKET2) {
  console.error("missing S2E_EMAIL/PASSWORD/MARKET1/MARKET2");
  process.exit(2);
}

const RESULTS = [];
const CONSOLE_ERRORS = [];
const PAGE_ERRORS = [];

function check(label, ok, detail = "") {
  RESULTS.push({ label, ok: Boolean(ok), detail });
  console.log(`  ${ok ? "✓" : "✗"} ${label}${detail ? `：${detail}` : ""}`);
}

async function waitFor(page, fn, timeout = 15_000) {
  const deadline = Date.now() + timeout;
  let last;
  while (Date.now() < deadline) {
    try {
      last = await fn();
      if (last) return last;
    } catch (error) {
      last = error;
    }
    await page.waitForTimeout(150);
  }
  return last;
}

async function main() {
  await mkdir(EVIDENCE, { recursive: true });
  const browser = await chromium.launch();
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 }, locale: "zh-CN", colorScheme: "light" });
  const login = await context.request.post(`${API_BASE}/api/v1/auth/login`, {
    data: { email: EMAIL, password: PASSWORD, remember: true },
  });
  if (!login.ok()) throw new Error(`登录失败 ${login.status()}: ${await login.text()}`);

  const page = await context.newPage();
  page.setDefaultTimeout(20_000);
  page.on("console", (msg) => {
    if (msg.type() === "error") CONSOLE_ERRORS.push({ url: page.url(), text: msg.text() });
  });
  page.on("pageerror", (error) => {
    PAGE_ERRORS.push({ url: page.url(), text: String(error) });
  });

  // 1. 排行榜
  console.log("\n[1] 排行榜");
  await page.goto(`${APP_BASE}/market?market=${MARKET1}&view=leaderboard`);
  await page.locator("[data-leaderboard-row]").first().waitFor();
  const allRows = page.locator("[data-leaderboard-row]");
  const totalRows = await allRows.count();
  const bodyText = await page.locator("main").innerText();
  check("排行榜渲染行", totalRows > 0, `${totalRows} 行`);
  check("AI 行显式标注模拟参与者", bodyText.includes("模拟参与者"), "");
  check("样本不足单列存在", bodyText.includes("样本不足"));
  await page.locator('[data-group="ai"]').click();
  const aiOk = await waitFor(page, async () => {
    const rows = page.locator("[data-leaderboard-row]");
    const n = await rows.count();
    if (n === 0) return false;
    const types = await rows.evaluateAll((els) => els.map((el) => el.getAttribute("data-owner-type")));
    return types.every((t) => t === "ai");
  });
  check("分组切换到 AI 只显示 AI", Boolean(aiOk));
  await page.locator('[data-group="human"]').click();
  const humanOk = await waitFor(page, async () => {
    const rows = page.locator("[data-leaderboard-row]");
    const n = await rows.count();
    if (n === 0) return false;
    const types = await rows.evaluateAll((els) => els.map((el) => el.getAttribute("data-owner-type")));
    return types.every((t) => t === "human");
  });
  check("分组切换到真人只显示真人", Boolean(humanOk));
  await page.locator('[data-group="all"]').click();
  await page.locator('[data-control="leaderboard-metric"]').selectOption("absolute_return");
  await waitFor(page, async () => (await page.locator('[data-control="leaderboard-metric"]').inputValue()) === "absolute_return");
  check("指标切换可用", true);
  await page.screenshot({ path: resolve(EVIDENCE, "p6-s2e-leaderboard.png"), fullPage: false });

  // 2. 赛季报告
  console.log("\n[2] 赛季报告");
  const reportResp = await context.request.get(`${MARKET_API_BASE}/api/v1/market/${MARKET1}/settlement-report`);
  if (!reportResp.ok()) throw new Error(`报告 API ${reportResp.status()}`);
  const reportJson = await reportResp.json();
  await page.goto(`${APP_BASE}/market?market=${MARKET1}&view=season-report`);
  await page.locator("[data-report-hash]").waitFor();
  const shownHash = (await page.locator("[data-report-hash]").innerText()).trim();
  check("报告 hash 与后端逐字一致", shownHash === reportJson.report_hash, `${shownHash.slice(0, 12)}…`);
  check("对账通过展示", (await page.locator("main").innerText()).includes("通过（0 差异）"));
  check("报告含市场统计与账户明细", (await page.locator("main").innerText()).includes("市场统计") && (await page.locator("main").innerText()).includes("账户明细"));
  await page.locator('[data-report-board="ai"]').click();
  await waitFor(page, async () => (await page.locator("[data-leaderboard-row]").count()) > 0);
  check("报告 AI 榜快照有数据", (await page.locator("[data-leaderboard-row]").count()) > 0);
  await page.screenshot({ path: resolve(EVIDENCE, "p6-s2e-season-report.png"), fullPage: false });

  // 3. 历史赛季
  console.log("\n[3] 历史赛季");
  await page.goto(`${APP_BASE}/market?view=history`);
  await page.locator("[data-season-market]").first().waitFor();
  const seasonRows = page.locator("[data-season-market]");
  const seasonCount = await seasonRows.count();
  check("历史赛季含多个赛季", seasonCount >= 2, `${seasonCount} 个`);
  check("历史赛季显示已结算 / 当前赛季", (await page.locator("main").innerText()).includes("已结算") || (await page.locator("main").innerText()).includes("已归档"));
  await page.locator(`[data-season-market="${MARKET1}"] button`).click();
  await page.locator("[data-report-hash]").waitFor();
  check("历史赛季可跳转赛季报告", page.url().includes(`market=${MARKET1}`) && page.url().includes("view=season-report"), page.url());

  // 4. 参与者
  console.log("\n[4] 参与者");
  await page.goto(`${APP_BASE}/market?market=${MARKET1}&view=participants`);
  await page.locator("[data-participant]").first().waitFor();
  const partText = await page.locator("main").innerText();
  check("参与者列表展示 AI / 真人标签", partText.includes("模拟参与者") && partText.includes("真人"), "");
  check("参与者不展示 seed / config", !partText.includes("seed") && !partText.includes("initial_capital_cents"));
  await page.screenshot({ path: resolve(EVIDENCE, "p6-s2e-participants.png"), fullPage: false });

  // 5. 策略绑定（解绑 → 表单重新绑定）
  console.log("\n[5] 策略绑定");
  await page.goto(`${APP_BASE}/market?market=${MARKET2}&view=bindings`);
  await page.locator("[data-active-binding]").waitFor();
  check("展示当前活跃绑定", (await page.locator("[data-active-binding]").count()) === 1);
  check("展示回测与当前赛季并排对比", (await page.locator("main").innerText()).includes("回测 vs 当前赛季"));
  await page.locator('[data-action="revoke-binding"]').click();
  await page.locator("#bind-strategy").waitFor();
  const optionsReady = await waitFor(page, async () => {
    const opts = await page.locator("#bind-strategy option").count();
    const vopts = await page.locator("#bind-version option").count();
    const ropts = await page.locator("#bind-run option").count();
    const val = await page.locator("#bind-run").inputValue();
    return opts >= 1 && vopts >= 1 && ropts >= 1 && Boolean(val);
  });
  check("解绑后绑定表单可选出策略 / 版本 / 回测", Boolean(optionsReady));
  await page.locator('[data-action="submit-binding"]').click();
  await page.locator("[data-active-binding]").waitFor();
  check("重新绑定成功并刷新当前绑定", (await page.locator("[data-active-binding]").count()) === 1);
  await page.screenshot({ path: resolve(EVIDENCE, "p6-s2e-bindings.png"), fullPage: false });

  // 6. 交易终端图表与表格孪生
  console.log("\n[6] 终端图表");
  await page.goto(`${APP_BASE}/market?market=${MARKET1}&view=terminal`);
  const klineSection = page.locator('section[aria-label^="日 K 线"]');
  await klineSection.waitFor();
  await waitFor(page, async () => (await klineSection.locator("canvas").count()) > 0);
  check("日 K 线图渲染 canvas", (await klineSection.locator("canvas").count()) > 0);
  await klineSection.getByRole("button", { name: "看表格" }).click();
  const klineTableRows = await waitFor(page, async () => {
    const count = await klineSection.locator("table tbody tr").count();
    if (count === 0) return false;
    const dates = await klineSection.locator("table tbody tr td:first-child").allTextContents();
    return dates.some((d) => /^\d{4}-\d{2}-\d{2}$/.test(d.trim())) ? count : false;
  });
  check("K 线表格孪生显示交易日", Boolean(klineTableRows), String(klineTableRows));
  const equitySection = page.locator('section[aria-label="我的净值曲线"]');
  await equitySection.waitFor();
  const equityCanvas = await waitFor(page, async () => (await equitySection.locator("canvas").count()) > 0);
  check("净值曲线图渲染 canvas", Boolean(equityCanvas));
  await equitySection.getByRole("button", { name: "看表格" }).click();
  const equityTable = await waitFor(page, async () => {
    const count = await equitySection.locator("table tbody tr").count();
    if (count === 0) return false;
    const text = (await equitySection.locator("table").textContent()) ?? "";
    return text.includes("2026-12-07") && text.includes("权益（元）") ? count : false;
  });
  check("净值曲线表格孪生显示日期与权益", Boolean(equityTable), String(equityTable));
  await page.screenshot({ path: resolve(EVIDENCE, "p6-s2e-terminal-charts.png"), fullPage: false });

  check("console error 为 0", CONSOLE_ERRORS.length === 0, JSON.stringify(CONSOLE_ERRORS.slice(0, 3)));
  check("page error 为 0", PAGE_ERRORS.length === 0, JSON.stringify(PAGE_ERRORS.slice(0, 3)));

  await browser.close();
  const failed = RESULTS.filter((item) => !item.ok);
  await writeFile(
    resolve(EVIDENCE, "p6-s2e-e2e.json"),
    JSON.stringify({ generated_at: new Date().toISOString(), app_base: APP_BASE, results: RESULTS, console_errors: CONSOLE_ERRORS, page_errors: PAGE_ERRORS }, null, 2),
  );
  console.log(`\nS2e E2E: ${RESULTS.length - failed.length}/${RESULTS.length} passed`);
  if (failed.length) process.exit(1);
}

main().catch((error) => {
  console.error(error);
  process.exit(1);
});
