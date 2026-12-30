import { $, bars, planner, start } from "./lab.js";

const problem = `apiVersion: physis.kuberoot.dev/v1alpha1
kind: Problem
metadata:
  name: report
  namespace: lab
spec:
  class: maxcut
  instance:
    random: {"n": 800, p: 0.1, seed: 1}
  quality: 0.95
  policy: fastest
  deferrable: false
  deadlineSeconds: 3600
  physics: [cpu]
  zones: [DE]
`;

start("noon", (ask) => {
  $("#grid").replaceChildren(bars("DE", ask({ op: "grid" }).DE));
  const state = planner(ask, problem);
  return () => {
    const a = state.last;
    if (!a) return "Plan the Problem first.";
    if (!a.chosen) return "The last Problem was rejected.";
    if (a.chosen.zone !== "DE" || a.chosen.physics !== "cpu") return "The run has to stay on a CPU in DE.";
    if (a.spec.quality < 0.95) return "The quality has to stay at 0.95.";
    if (a.spec.instance.random?.n !== 800 || a.spec.instance.random?.p !== 0.1) return "The graph has to stay as it was.";
    if (Date.parse(a.deadline) > Date.parse("2026-06-16T17:00:00Z")) return "The result is needed within a day: 86400 seconds.";
    if (a.chosen.gco2 > 0.00017) return `The plan emits ${(a.chosen.gco2 * 1000).toPrecision(2)} mg of CO₂e, which is more than 0.17.`;
    return "";
  };
});
