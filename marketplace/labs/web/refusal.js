import { planner, start } from "./lab.js";

const problem = `apiVersion: physis.kuberoot.dev/v1alpha1
kind: Problem
metadata:
  name: exact-routes
  namespace: lab
spec:
  class: maxcut
  instance:
    random: {"n": 800, p: 0.1, seed: 1}
  quality: 0.99
  policy: min-energy
  deadlineSeconds: 3600
  physics: [cpu]
  jurisdictions: [UK]
  budget:
    joules: 5
`;

start("refusal", (ask) => {
  const state = planner(ask, problem);
  return () => {
    const a = state.last;
    if (!a) return "Plan the Problem first.";
    if (!a.chosen) return "The last Problem was rejected.";
    if (!(a.spec.quality >= 0.99)) return "The quality has to be at least 0.99.";
    if (a.spec.instance.random?.n !== 800 || a.spec.instance.random?.p !== 0.1) return "The graph has to stay as it was.";
    if (a.spec.jurisdictions?.join() !== "UK") return "The jurisdiction of the UK is part of the goal.";
    if (!(a.spec.budget?.joules > 0 && a.spec.budget.joules <= 5)) return "The budget of 5 J is part of the goal.";
    return "";
  };
});
