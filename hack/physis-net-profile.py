#!/usr/bin/env python3
"""Derives a kuberoot distribution profile in which physis-netd replaces
kube-proxy and the pod network, from kuberoot's edge profile.

  hack/physis-net-profile.py < distros/edge/profile.yaml > distros/physis-net/profile.yaml

Every kube-proxy service of a role becomes a physis-netd service that keeps
its place in the boot order (after:) and its credentials (kube-proxy's
kubeconfig: the node's own identity on workers). Nothing else changes; the
node is booted with kuberoot.pod-network=none so that kuberoot-node routes
no pod traffic and containerd reads /etc/cni/net.d, where physis-netd writes
the network list. A line-based edit, so the comments of the source survive.
"""
import re
import sys

lines = sys.stdin.read().splitlines()
out, i, replaced = [], 0, 0
start = re.compile(r"^(\s*)- name: kube-proxy\s*$")
while i < len(lines):
    m = start.match(lines[i])
    if not m:
        if lines[i].startswith("  name: edge"):
            out.append("  name: physis-net")
        else:
            out.append(lines[i])
        i += 1
        continue
    indent = m.group(1)
    block = [lines[i]]
    i += 1
    while i < len(lines) and (lines[i].startswith(indent + "  ") or lines[i].strip() == ""):
        block.append(lines[i])
        i += 1
    text = "\n".join(block)
    after = re.search(r"after: (\S+)", text)
    kubeconfig = re.search(r"- (--kubeconfig=.*)$", text, re.M)
    cidr = re.search(r"- (--cluster-cidr=.*)$", text, re.M)
    node = re.search(r"--hostname-override=(.*)$", text, re.M)
    if not (kubeconfig and cidr and node):
        sys.exit("kube-proxy service without --kubeconfig, --cluster-cidr or --hostname-override:\n" + text)
    p = indent + "  "
    out.append(f"{indent}# physis-netd in place of kube-proxy and the pod network (physis docs/network.md).")
    out.append(f"{indent}- name: physis-netd")
    if after:
        out.append(f"{p}after: {after.group(1)}")
    out.append(f"{p}args:")
    for a in ["/usr/bin/physis-netd", "run", f"--node={node.group(1)}", "--node-ip={{.Node.IP}}",
              kubeconfig.group(1), cidr.group(1), "--cni-conf-dir=/etc/cni/net.d",
              "--state=/var/lib/physis-netd", "--data=/var/lib/physis-net"]:
        out.append(f"{p}- {a}")
    replaced += 1
if replaced == 0:
    sys.exit("no kube-proxy service found")
print("\n".join(out))
print(f"derived: {replaced} kube-proxy service(s) replaced", file=sys.stderr)
