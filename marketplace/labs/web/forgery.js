import { $, clock, element, number, start, table } from "./lab.js";

start("forgery", (ask) => {
  const histories = [0, 1, 2].map((kind) => ask({ op: "chain", kind }));
  let at;
  const says = (where, prefix, { error }) => {
    $(where).className = error ? "bad" : "good";
    $(where).textContent = error ? `${prefix} does not verify: ${error}.` : `${prefix} verifies.`;
  };
  const choose = (receipt) => {
    $("#receipt").value = JSON.stringify(receipt, null, 2);
    $("#says").textContent = "";
  };
  const open = (i) => {
    at = histories[i];
    $("#name").textContent = `History ${"ABC"[i]}`;
    for (const b of document.querySelectorAll("[data-kind]")) b.setAttribute("aria-pressed", String(b.dataset.kind === String(i)));
    $("#chain").replaceChildren(
      element("p", {}, "Published key: ", element("code", {}, at.key)),
      table([{ n: "No." }, "Problem", "Started", { n: "Energy" }, ""], at.receipts.map((r) => [
        { n: r.seq }, r.problem, clock(r.started), number(r.deviceJoules, "J"),
        element("button", { type: "button", onclick: () => choose(r) }, `Open receipt ${r.seq}`),
      ])));
    $("#chain-says").textContent = "";
    choose(at.receipts[0]);
  };
  const verify = (key) => {
    try {
      says("#says", key ? "With the published key it" : "With the key it carries it", ask({ op: "verify", receipt: $("#receipt").value, key }));
    } catch (e) {
      $("#says").className = "bad";
      $("#says").textContent = `This is not a receipt: ${e.message}`;
    }
  };
  $("#verify-chain").addEventListener("click", () => says("#chain-says", "The chain", ask({ op: "verify", chain: at.receipts.map((r) => JSON.stringify(r)), key: at.key })));
  $("#verify").addEventListener("click", () => verify(at.key));
  $("#verify-any").addEventListener("click", () => verify(""));
  for (const b of document.querySelectorAll("[data-kind]")) b.addEventListener("click", () => open(Number(b.dataset.kind)));
  open(0);

  return () => {
    const answers = [0, 1, 2].map((i) => $(`#a${i}`).value);
    if (answers.includes("")) return "Answer for all three histories.";
    const wrong = [0, 1, 2].filter((i) => answers[i] !== histories[i].kind).map((i) => "ABC"[i]);
    return wrong.length ? `Look again at ${wrong.join(" and ")}.` : "";
  };
});
