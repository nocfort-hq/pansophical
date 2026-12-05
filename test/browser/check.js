// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0
//
// Browser check for the HTML report (decision note 0009). Usage:
//   node check.js FOLDER
// where FOLDER holds full.html, redacted.html, summary.html and large.html
// written by: PANSOPHICAL_BROWSER_FIXTURES=FOLDER go test ./report -run TestWriteBrowserFixtures
// and index.html (the recordings index, decision note 0013) written by:
// PANSOPHICAL_BROWSER_FIXTURES=FOLDER go test ./cmd/pansophical -run TestWriteIndexBrowserFixture
"use strict";
const path = require("path");
const { chromium } = require("playwright");

const dir = path.resolve(process.argv[2] || ".");
const loadBudgetMs = Number(process.env.LOAD_BUDGET_MS || 2000);
let failed = 0;
function fail(msg) { failed++; console.error("FAIL " + msg); }

async function open(ctx, name) {
  const page = await ctx.newPage();
  const problems = [];
  page.on("console", (m) => { if (m.type() === "error" || m.type() === "warning") problems.push(m.text()); });
  page.on("pageerror", (e) => problems.push("page error: " + e.message));
  // Any request other than the file itself fails the check.
  await page.route("**/*", (r) => {
    const u = r.request().url();
    if (u === "file://" + path.join(dir, name + ".html")) { return r.continue(); }
    problems.push("request: " + u);
    return r.abort();
  });
  await page.addInitScript(() => {
    document.addEventListener("securitypolicyviolation", (e) => console.error("CSP violation: " + e.violatedDirective));
  });
  await page.goto("file://" + path.join(dir, name + ".html"), { waitUntil: "load" });
  // Navigation timing measures the page itself, not the test's request hook.
  const ms = await page.evaluate(() => Math.round(performance.getEntriesByType("navigation")[0].loadEventEnd));
  return { page, problems, ms };
}

(async () => {
  const browser = await chromium.launch();
  for (const scheme of ["light", "dark"]) {
    const ctx = await browser.newContext({ colorScheme: scheme, viewport: { width: 1200, height: 900 } });
    for (const name of ["full", "redacted", "summary"]) {
      const { page, problems } = await open(ctx, name);
      const label = name + " (" + scheme + ")";
      if (!(await page.isVisible("#controls"))) { fail(label + ": filters not shown"); }
      if (!(await page.evaluate(() => document.fonts.check('15px "Open Sans"')))) { fail(label + ": Open Sans not loaded"); }
      const rows = await page.locator("#rows > details.row").count();
      if (rows === 0) { fail(label + ": no rows"); }
      // Expanding a row shows its detail.
      const first = page.locator("#rows > details.row").first();
      await first.locator("summary").click();
      if (!(await first.locator(".detail").isVisible())) { fail(label + ": expanding a row shows nothing"); }
      // Unticking a kind hides its rows; search narrows the list.
      const kind = await page.locator("input.kind").first().getAttribute("value");
      await page.locator("input.kind").first().uncheck();
      const hidden = await page.locator('#rows > details.row[data-kind="' + kind + '"]:not(.hide)').count();
      if (hidden !== 0) { fail(label + ": unticking " + kind + " left " + hidden + " rows"); }
      await page.locator("input.kind").first().check();
      await page.fill("#q", "no-such-text-in-any-row");
      if (await page.locator("#rows > details.row:not(.hide)").count() !== 0) { fail(label + ": search did not filter"); }
      await page.fill("#q", "");
      if (await page.locator("#rows > details.row:not(.hide)").count() !== rows) { fail(label + ": clearing search did not restore rows"); }
      await page.click("#expand");
      if (await page.locator("#rows > details.row[open]").count() !== rows) { fail(label + ": expand all"); }
      for (const p of problems) { fail(label + ": " + p); }
      console.log("ok " + label + " (" + rows + " rows)");
      await page.close();
    }
    await ctx.close();
  }

  // Without JavaScript the rows are still there and open on click.
  const noJS = await browser.newContext({ javaScriptEnabled: false });
  {
    const { page, problems } = await open(noJS, "full");
    if (await page.isVisible("#controls")) { fail("no JS: filters shown without the script"); }
    const first = page.locator("#rows > details.row").first();
    await first.locator("summary").click();
    if (!(await first.locator(".detail").isVisible())) { fail("no JS: rows do not open"); }
    for (const p of problems) { fail("no JS: " + p); }
    console.log("ok full without JavaScript");
  }
  await noJS.close();

  // 10,000 events load within the budget.
  const big = await browser.newContext();
  {
    const { page, problems, ms } = await open(big, "large");
    const rows = await page.locator("#rows > details.row").count();
    if (rows < 10000) { fail("large: only " + rows + " rows"); }
    if (ms > loadBudgetMs) { fail("large: loaded in " + ms + " ms, budget " + loadBudgetMs + " ms"); }
    for (const p of problems) { fail("large: " + p); }
    console.log("ok large: " + rows + " rows in " + ms + " ms");
  }
  await big.close();

  // The recordings index: rows shown, injected names stay text, no
  // request and no CSP violation, in light and dark.
  for (const scheme of ["light", "dark"]) {
    const ctx = await browser.newContext({ colorScheme: scheme, viewport: { width: 390, height: 800 } });
    const { page, problems } = await open(ctx, "index");
    const label = "index (" + scheme + ")";
    const rows = await page.locator("tbody tr").count();
    if (rows < 2) { fail(label + ": only " + rows + " rows"); }
    if (!(await page.evaluate(() => document.fonts.check('15px "Open Sans"')))) { fail(label + ": Open Sans not loaded"); }
    if (await page.locator("tbody img, tbody script").count() !== 0) { fail(label + ": injected markup became elements"); }
    if (await page.evaluate(() => window.__injected === true)) { fail(label + ": injected script ran"); }
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
    if (overflow) { fail(label + ": page scrolls sideways at phone width"); }
    for (const p of problems) { fail(label + ": " + p); }
    console.log("ok " + label + " (" + rows + " rows)");
    await ctx.close();
  }
  await browser.close();
  if (failed) { console.error(failed + " check(s) failed"); process.exit(1); }
})().catch((e) => { console.error(e); process.exit(1); });
