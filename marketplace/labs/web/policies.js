import { $, clock, element, number, planner, start, table } from "./lab.js";

const problem = `apiVersion: physis.kuberoot.dev/v1alpha1
kind: Problem
metadata:
  name: routes
  namespace: lab
spec:
  class: maxcut
  instance:
    random: {"n": 800, p: 0.1, seed: 1}
  quality: 0.95
  policy: min-energy
  deferrable: true
  deadlineSeconds: 86400
  physics: [cpu]
`;

const policies = ["min-energy", "min-carbon", "min-cost", "fastest"];

start("policies", (ask) => {
  const plans = {};
  // Only plans of the same Problem can be compared.
  const same = ({ policy, ...rest }) => JSON.stringify(rest);
  const original = same(ask({ op: "plan", problem }).spec);
  planner(ask, problem, (a) => {
    if (!a.chosen || same(a.spec) !== original) return;
    plans[a.spec.policy] = a.chosen;
    $("#plans").replaceChildren(table(["Policy", "Zone", "Start", { n: "Energy" }, { n: "Emissions" }, { n: "Cost" }],
      policies.filter((p) => plans[p]).map((p) => {
        const c = plans[p];
        return [element("code", {}, p), c.zone, clock(c.start), number(c.joules, "J"), number(c.gco2 * 1000, "mg CO₂e"), number(c.eur * 1e6, "millionths of €")];
      })));
  });
  return () => {
    const missing = policies.filter((p) => !plans[p]);
    if (missing.length) return `Plan the Problem with ${missing.join(" and ")}, and leave the rest of it as it was.`;
    const least = (field) => Object.values(plans).reduce((a, b) => (b[field] < a[field] ? b : a)).zone;
    if ($("#clean").value !== least("gco2")) return "Another zone emits less. Compare the emissions of the rows.";
    if ($("#cheap").value !== least("eur")) return "Another zone costs less. Compare the costs of the rows.";
    if ($("#energy").value !== "none") return "Compare the energy of the rows again.";
    return "";
  };
});
