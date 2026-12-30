// What the lab pages share: the engine, tables, and the check.
export const $ = (selector) => document.querySelector(selector);

// element("td", { class: "n" }, 5) makes an element; text is never read as HTML.
export function element(tag, attributes = {}, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attributes)) {
    if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else if (v !== false && v !== undefined) e.setAttribute(k, v === true ? "" : v);
  }
  e.append(...children);
  return e;
}

// table takes numbers as { n: text }, to align them.
export function table(head, rows) {
  const cell = (tag, attributes) => (c) => (c?.n !== undefined ? element(tag, { class: "n", ...attributes }, c.n) : element(tag, attributes, c));
  return element("div", { class: "wide" }, element("table", {},
    element("thead", {}, element("tr", {}, ...head.map(cell("th", { scope: "col" })))),
    element("tbody", {}, ...rows.map((r) => element("tr", {}, ...r.map(cell("td", {})))))));
}

export const number = (x, unit) => ({ n: x === null || x === undefined ? "no price" : `${Number(x.toPrecision(3))} ${unit}` });
export const clock = (t) => `${t.slice(11, 16)}${t.startsWith("2026-06-15") ? "" : " tomorrow"}`;

const text = async (file) => {
  const response = await fetch(file);
  if (!response.ok) throw new Error(`${file}: ${response.status}`);
  return response.text();
};

// load starts the engine with the project's substrates and learned qualities.
async function load() {
  await import("./wasm_exec.js");
  const go = new globalThis.Go();
  const ready = new Promise((resolve) => globalThis.addEventListener("physis-lab-ready", resolve, { once: true }));
  const response = await fetch("lab.wasm");
  if (!response.ok) throw new Error(`lab.wasm: ${response.status}`);
  const { instance } = await WebAssembly.instantiate(await response.arrayBuffer(), go.importObject);
  go.run(instance);
  await ready;
  const ask = (request) => {
    const answer = globalThis.physisLab(JSON.stringify(request));
    if (answer instanceof Error) throw answer;
    return JSON.parse(answer);
  };
  ask({ op: "load", fleet: await text("fleet.tsv"), learn: await text("learn.json") });
  return ask;
}

const passed = () => new Set(JSON.parse(localStorage.getItem("physis-labs") ?? "[]"));
export const isPassed = (lab) => passed().has(lab);

// start opens a lab: it hands the engine to setup and connects the Check
// button to the function setup returns, which says what is still missing, or
// nothing when the lab is done.
export async function start(lab, setup) {
  const verdict = $("#verdict");
  try {
    const check = setup(await load());
    $("#check").addEventListener("click", () => {
      const missing = check();
      verdict.className = missing ? "bad" : "good";
      verdict.textContent = missing || "Done.";
      if (!missing) localStorage.setItem("physis-labs", JSON.stringify([...passed().add(lab)]));
    });
    for (const control of document.querySelectorAll("[data-wait]")) control.disabled = false;
    verdict.textContent = "";
    document.body.dataset.ready = "true";
  } catch (e) {
    verdict.className = "bad";
    verdict.textContent = `The lab did not start: ${e.message}`;
    throw e;
  }
}

// planner connects the Problem on the page to the Plan button. shown(answer)
// is called after every plan that could be read.
export function planner(ask, initial, shown = () => {}) {
  const editor = $("#problem");
  const state = { last: undefined };
  const plan = () => {
    let a;
    try {
      a = ask({ op: "plan", problem: editor.value });
    } catch (e) {
      state.last = undefined;
      $("#plan").replaceChildren(element("p", { class: "bad" }, `The Problem was not accepted: ${e.message}`));
      return;
    }
    state.last = a;
    const out = [];
    if (a.chosen) {
      const c = a.chosen;
      out.push(element("p", {}, `Planned: ${c.algorithm} on ${c.substrate}, start at ${clock(c.start)}.`));
      out.push(table(["Zone", "Physics", { n: "Energy" }, { n: "Emissions" }, { n: "Cost" }, { n: "Runs for" }],
        [[c.zone, c.physics === "cpu" ? "cpu" : `${c.physics}, emulated`, number(c.joules, "J"), number(c.gco2 * 1000, "mg CO₂e"), number(c.eur === null ? null : c.eur * 1e6, "millionths of €"), number(c.seconds, "s")]]));
    } else {
      out.push(element("p", { class: "bad" }, "Rejected: no way to run it meets every condition."));
      out.push(element("p", {}, `Reason codes: ${(a.reasonCodes ?? []).join(", ")}`));
      out.push(element("ul", {}, ...(a.reasons ?? []).map((r) => element("li", {}, r))));
    }
    $("#plan").replaceChildren(...out);
    shown(a);
  };
  const reset = () => {
    editor.value = initial;
    state.last = undefined;
    $("#plan").replaceChildren();
  };
  $("#run").addEventListener("click", plan);
  $("#reset").addEventListener("click", reset);
  reset();
  return state;
}

// bars draws the forecast of a zone's carbon intensity, hour by hour.
export function bars(zone, hours) {
  const most = Math.max(...hours.map((h) => h.ci));
  const least = hours.reduce((a, b) => (b.ci < a.ci ? b : a));
  const caption = `Forecast for ${zone}: ${Math.round(hours[0].ci)} gCO₂e/kWh now, at ${clock(hours[0].time)}, and ${Math.round(least.ci)} at ${clock(least.time)}.`;
  return element("figure", {},
    element("figcaption", {}, caption),
    element("div", { class: "bars", "aria-hidden": "true" }, ...hours.map((h) => element("span", { style: `height:${(100 * h.ci) / most}%`, title: `${clock(h.time)}: ${Math.round(h.ci)} gCO₂e/kWh` }))),
    element("div", { class: "hours", "aria-hidden": "true" }, ...[0, 6, 12, 18, 24].map((i) => element("span", {}, hours[i].time.slice(11, 16)))));
}
