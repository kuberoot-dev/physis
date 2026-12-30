import { $, element, number, start, table } from "./lab.js";

const mandate = `apiVersion: physis.kuberoot.dev/v1alpha1
kind: Mandate
metadata:
  name: agent
  namespace: lab
spec:
  principal: anna
  namespace: lab
  autonomy: directed
`;

const phases = { Succeeded: "Ran", AwaitingApproval: "Waits for Anna", Rejected: "Refused" };

start("mandate", (ask) => {
  let last;
  const named = (name) => last.jobs.find((j) => j.name === name);
  const show = () => {
    try {
      last = ask({ op: "day", mandate: $("#mandate").value });
    } catch (e) {
      last = undefined;
      $("#day").replaceChildren(element("p", { class: "bad" }, `The Mandate was not accepted: ${e.message}`));
      return;
    }
    const row = (j) => [element("span", {}, element("code", {}, j.name), element("br"), element("span", { class: "dim" }, j.text)),
      phases[j.phase], j.zone || "none", j.substrate ? number(j.joules, "J") : { n: "" }, j.message];
    const loop = last.jobs.filter((j) => j.name.startsWith("loop-"));
    const ran = loop.filter((j) => j.phase === "Succeeded").length;
    const stopped = loop.find((j) => j.phase !== "Succeeded");
    $("#day").replaceChildren(
      element("p", {}, `The agent used ${last.joules.toFixed(1)} J.`),
      table(["Problem", "Result", "Zone", { n: "Energy" }, "The scheduler says"], last.jobs.filter((j) => !loop.includes(j)).map(row)),
      element("p", {}, `The loop ran ${ran} of ${loop.length} times.${stopped ? ` Then the scheduler said: ${stopped.message}.` : ""}`));
  };
  const reset = () => {
    last = undefined;
    $("#mandate").value = mandate;
    $("#day").replaceChildren();
  };
  $("#run").addEventListener("click", show);
  $("#reset").addEventListener("click", reset);
  reset();

  return () => {
    if (!last) return "Run the day first.";
    for (const name of ["routes", "check"]) {
      if (named(name).phase !== "Succeeded") return `${name} did not run.`;
    }
    const outside = last.jobs.find((j) => j.phase !== "Rejected" && !["FR", "DE"].includes(j.zone));
    if (outside) return `${outside.name} was admitted in ${outside.zone}.`;
    if (named("thorough").phase !== "AwaitingApproval") return `thorough has to wait for Anna; it ${named("thorough").phase === "Succeeded" ? "ran" : "was refused"}.`;
    if (last.joules > 60) return `The agent used ${last.joules.toFixed(1)} J, which is more than 60.`;
    return "";
  };
});
