#!/usr/bin/env python3
"""Writes the cluster state physis-netd reads with -state-file, for the
two-machine test without Kubernetes (hack/physis-net-lnx-e2e.sh).

Reads a JSON spec on stdin:
  {"cluster": "10.200.0.0/16",
   "nodes": [{"name", "podCIDR", "ip", "announcement"}],
   "pods": [{"name", "node", "ip", "sa", "claim": {"identity", "proof"} | null,
             "policy": str | null, "ready": bool}],
   "substrates": [{"name", "zone", "jurisdiction", "physics", "publicKeyHex"}],
   "links": [{"name", "from", "to", "pathJurisdictions"}],
   "services": [{"name", "clusterIP", "port", "targetPort", "nodePort",
                 "endpoints": [ip] | null, "identity": str | null, "substrates": str | null}]}
and prints JSON documents separated by '---' (JSON is YAML)."""
import json
import sys

spec = json.load(sys.stdin)
ns = spec.get("namespace", "demo")
docs = [{"kind": "NodeNetwork", "node": spec["nodes"][0]["name"], "clusterCIDR": spec["cluster"]}]
for n in spec["nodes"]:
    ann = {"net.physis.kuberoot.dev/announcement": n["announcement"]} if n.get("announcement") else {}
    docs.append({"apiVersion": "v1", "kind": "Node", "metadata": {"name": n["name"], "annotations": ann},
                 "spec": {"podCIDR": n["podCIDR"]},
                 "status": {"addresses": [{"type": "InternalIP", "address": n["ip"]}]}})
for p in spec["pods"]:
    ann = {}
    if p.get("claim"):
        ann["physis.kuberoot.dev/identity"] = p["claim"]["identity"]
        ann["physis.kuberoot.dev/identity-proof"] = p["claim"]["proof"]
    if p.get("policy"):
        ann["physis.kuberoot.dev/network-policy"] = p["policy"]
    docs.append({"apiVersion": "v1", "kind": "Pod",
                 "metadata": {"namespace": ns, "name": p["name"], "uid": "uid-" + p["name"], "annotations": ann},
                 "spec": {"nodeName": p["node"], "serviceAccountName": p.get("sa", "default"),
                          "containers": [{"name": "main", "image": "none",
                                          "ports": [{"name": "http", "containerPort": 8080, "protocol": "TCP"}]}]},
                 "status": {"phase": "Running", "podIP": p["ip"], "podIPs": [{"ip": p["ip"]}],
                            "conditions": [{"type": "Ready", "status": "True" if p.get("ready", True) else "False"}]}})
for s in spec["substrates"]:
    docs.append({"apiVersion": "physis.kuberoot.dev/v1alpha1", "kind": "Substrate", "metadata": {"name": s["name"]},
                 "spec": {"physics": s.get("physics", "cpu"), "zone": s["zone"], "operator": "op-" + s["name"],
                          "jurisdiction": s["jurisdiction"], "slots": 1},
                 "status": {"publicKey": s["publicKeyHex"]}})
for l in spec.get("links", []):
    docs.append({"apiVersion": "physis.kuberoot.dev/v1alpha1", "kind": "Link", "metadata": {"name": l["name"]},
                 "spec": {"from": l["from"], "to": l["to"], "jPerByte": 4.77e-06,
                          "pathJurisdictions": l["pathJurisdictions"], "source": "test"}})
for s in spec["services"]:
    ann = {}
    if s.get("identity"):
        ann["physis.kuberoot.dev/identity"] = s["identity"]
    if s.get("substrates"):
        ann["physis.kuberoot.dev/substrates"] = s["substrates"]
    port = {"name": "http", "port": s["port"], "targetPort": s["targetPort"], "protocol": "TCP"}
    typ = "ClusterIP"
    if s.get("nodePort"):
        port["nodePort"], typ = s["nodePort"], "NodePort"
    docs.append({"apiVersion": "v1", "kind": "Service", "metadata": {"namespace": ns, "name": s["name"], "annotations": ann},
                 "spec": {"type": typ, "clusterIP": s["clusterIP"], "clusterIPs": [s["clusterIP"]], "ports": [port]}})
    if s.get("endpoints") is not None:
        docs.append({"apiVersion": "discovery.k8s.io/v1", "kind": "EndpointSlice", "addressType": "IPv4",
                     "metadata": {"namespace": ns, "name": s["name"] + "-x",
                                  "labels": {"kubernetes.io/service-name": s["name"]}},
                     "ports": [{"name": "http", "port": s["targetPort"], "protocol": "TCP"}],
                     "endpoints": [{"addresses": [ip], "conditions": {"ready": True}} for ip in s["endpoints"]]})
print("\n---\n".join(json.dumps(d) for d in docs))
