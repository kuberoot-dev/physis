// Every lab is first answered wrongly and then solved as a learner would: a
// check has to refuse a wrong answer and accept a right one.
import { expect, test } from "@playwright/test";

const LABS = ["policies", "noon", "refusal", "forgery", "mandate"];

test.beforeEach(async ({ page, baseURL }) => {
  page.on("pageerror", (e) => { throw e; });
  // Nothing may come from another host.
  await page.route((url) => url.origin !== new URL(baseURL).origin, (route) => { throw new Error(`the page asks ${route.request().url()}`); });
});

async function open(page, lab) {
  await page.goto(`/labs/${lab}.html`);
  await expect(page.locator("body")).toHaveAttribute("data-ready", "true");
}

const press = (page, name) => page.getByRole("button", { name, exact: true }).click();

async function check(page, verdict) {
  await press(page, "Check my work");
  await expect(page.locator("#verdict")).toHaveText(verdict);
}

async function change(page, field, ...changes) {
  const editor = page.locator(field);
  let text = await editor.inputValue();
  for (const [from, to] of changes) {
    expect(text).toContain(from);
    text = text.replace(from, to);
  }
  await editor.fill(text);
}

const plan = async (page, ...changes) => {
  await change(page, "#problem", ...changes);
  await press(page, "Plan");
};

test("what to save", async ({ page }) => {
  await open(page, "policies");
  await check(page, /Plan the Problem with min-energy and min-carbon/);
  await press(page, "Plan");
  await expect(page.locator("#plans tbody tr")).toHaveCount(1);
  // A plan of another Problem does not count.
  await plan(page, ["quality: 0.95", "quality: 0.99"], ["min-energy", "min-carbon"]);
  await expect(page.locator("#plans tbody tr")).toHaveCount(1);
  await plan(page, ["quality: 0.99", "quality: 0.95"]);
  await plan(page, ["min-carbon", "min-cost"]);
  await plan(page, ["min-cost", "fastest"]);
  await expect(page.locator("#plans tbody tr")).toHaveCount(4);
  await check(page, /Another zone emits less/);
  await page.locator("#clean").selectOption("DE");
  await check(page, /Another zone emits less/);
  await page.locator("#clean").selectOption("FR");
  await page.locator("#cheap").selectOption("FR");
  await check(page, /Another zone costs less/);
  await page.locator("#cheap").selectOption("DE");
  await page.locator("#energy").selectOption("half");
  await check(page, /Compare the energy/);
  await page.locator("#energy").selectOption("none");
  await check(page, "Done.");
  await page.goto("/labs/");
  await expect(page.locator("li", { hasText: "What to save" })).toContainText("Done.");
});

test("wait for noon", async ({ page }) => {
  await open(page, "noon");
  await check(page, "Plan the Problem first.");
  await press(page, "Plan");
  await check(page, /emits 0\.34 mg/);
  // Allowed to wait, the fastest plan still starts at once.
  await plan(page, ["deferrable: false", "deferrable: true"], ["3600", "86400"]);
  await check(page, /emits 0\.34 mg/);
  await plan(page, ["fastest", "min-carbon"], ["86400", "172800"]);
  await check(page, /within a day/);
  await plan(page, ["172800", "86400"], ["[DE]", "[FR]"]);
  await check(page, /has to stay on a CPU in DE/);
  await plan(page, ["[FR]", "[DE]"]);
  await expect(page.locator("#plan")).toContainText("start at 12:00 tomorrow");
  await check(page, "Done.");
});

test("a budget is another way to wait for noon", async ({ page }) => {
  await open(page, "noon");
  await plan(page, ["deferrable: false", "deferrable: true"], ["3600", "86400"], ["  zones: [DE]", "  zones: [DE]\n  budget: {gco2: 0.00017}"]);
  await check(page, "Done.");
});

test("read a refusal", async ({ page }) => {
  await open(page, "refusal");
  await press(page, "Plan");
  await expect(page.locator("#plan")).toContainText("BudgetExceeded");
  await check(page, "The last Problem was rejected.");
  await plan(page, ["joules: 5", "joules: 500"]);
  await check(page, /budget of 5 J/);
  await plan(page, ["joules: 500", "joules: 5"], ["quality: 0.99", "quality: 0.95"]);
  await check(page, /quality has to be/);
  await plan(page, ["quality: 0.95", "quality: 0.99"], ["  physics: [cpu]\n", ""], ["[UK]", "[EU]"]);
  await check(page, /jurisdiction of the UK/);
  await plan(page, ["[EU]", "[UK]"]);
  await expect(page.locator("#plan")).toContainText("emulated");
  await check(page, "Done.");
  await plan(page, ["spec:", "spec: ["]);
  await expect(page.locator("#plan")).toContainText("The Problem was not accepted");
  await check(page, "Plan the Problem first.");
});

test("find the forgery", async ({ page }) => {
  await open(page, "forgery");
  await check(page, "Answer for all three histories.");
  await press(page, "Verify the chain");
  await expect(page.locator("#chain-says")).toContainText("receipt 3: bad signature");
  await press(page, "Verify with the published key");
  await expect(page.locator("#says")).toContainText("it verifies");
  await change(page, "#receipt", ['"quality": 1', '"quality": 2']);
  await press(page, "Verify with the published key");
  await expect(page.locator("#says")).toContainText("bad signature");
  await press(page, "History B");
  await press(page, "Open receipt 4");
  await press(page, "Verify with the published key");
  await expect(page.locator("#says")).toContainText("signed by");
  await press(page, "Verify with the key it carries");
  await expect(page.locator("#says")).toContainText("it verifies");
  await press(page, "History C");
  await press(page, "Verify the chain");
  await expect(page.locator("#chain-says")).toContainText("a receipt is missing");
  await page.locator("#a0").selectOption("foreign");
  await page.locator("#a1").selectOption("edited");
  await page.locator("#a2").selectOption("removed");
  await check(page, "Look again at A and B.");
  await page.locator("#a0").selectOption("edited");
  await page.locator("#a1").selectOption("foreign");
  await check(page, "Done.");
});

test("a mandate for an agent", async ({ page }) => {
  await open(page, "mandate");
  const run = async (...changes) => {
    await change(page, "#mandate", ...changes);
    await press(page, "Sign it and run the day");
  };
  await check(page, "Run the day first.");
  await run();
  await check(page, /abroad was admitted in PL/);
  await run(["autonomy: directed", "autonomy: directed\n  zones: [FR, DE]"]);
  await check(page, /thorough has to wait for Anna; it ran/);
  await run(["directed", "manual"]);
  await check(page, "routes did not run.");
  await run(["manual", "augmented\n  approveAboveJoules: 10"]);
  await check(page, /used 171\.\d J/);
  await run(["approveAboveJoules: 10", "approveAboveJoules: 10\n  joulesPerDay: 20"]);
  await check(page, /it was refused/);
  await run(["joulesPerDay: 20", "joulesPerDay: 60"]);
  await expect(page.locator("#day")).toContainText("daily energy budget");
  await check(page, "Done.");
});

for (const lab of ["", ...LABS.map((l) => `${l}.html`)]) {
  test(`the page /labs/${lab} fits its width`, async ({ page }) => {
    await page.goto(`/labs/${lab}`);
    if (lab) await expect(page.locator("body")).toHaveAttribute("data-ready", "true");
    // The answers are the widest part of the labs that have one.
    if (await page.locator("#run").count()) await page.locator("#run").click();
    const wide = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(wide).toBeLessThanOrEqual(0);
  });
}
