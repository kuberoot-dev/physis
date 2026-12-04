# physis on the generic control plane

physis keeps its whole state in the Kubernetes API: substrates, problems,
receipts, links and mandates are custom resources, and the scheduler and the
agents talk to each other through them. It never asks the API for a pod, a
node or a service; the conformance suite even checks that work completes with
no Node objects at all. The full `kube-apiserver` still serves the whole
container domain to such a system and runs the controllers that keep it in
step. The generic control plane of
[KEP-4080](https://github.com/kubernetes/enhancements/issues/4080) is the API
server of Kubernetes without that domain, and physis runs on it unchanged.

## How to run it

The generic control plane is `kuberoot-apiserver` from
[kuberoot-dev/kuberoot](https://github.com/kuberoot-dev/kuberoot): the
upstream sample with a static Service resolver and a check that marks remote
APIServices Available, described in its `docs/generic-control-plane.md`. It is
built inside the source tree of the Kubernetes release named in kuberoot's
`build/components.env`:

```sh
WORK=/mnt/work kuberoot/scripts/build-generic-apiserver.sh amd64
PHYSIS_APISERVER=/mnt/work/out/amd64/kuberoot-apiserver hack/run-local.sh up
```

With `PHYSIS_APISERVER` set, `hack/run-local.sh` starts the stand with that
binary in the place of envtest's `kube-apiserver`. The stand drops the two
flags of envtest's defaults that only `kube-apiserver` accepts,
`--service-cluster-ip-range` and `--allow-privileged`; everything else, the
store, the CRDs, the scheduler and the 21 agents of `hack/fleet.tsv`, is the
same.

The physis distribution of kuberoot (`deploy/kuberoot-distro/profile.yaml`)
starts `/usr/bin/kuberoot-apiserver` in the same way as kuberoot's router and
iot distributions. It passes `--service-endpoint` for the node API instead of
`--service-cluster-ip-range` and no longer passes
`--enable-aggregator-routing`. It needs a kuberoot tree that builds
`kuberoot-apiserver`, which is the case from kuberoot-dev/kuberoot#126 on.

## What physis uses, and what the generic plane serves

| Used by | Resources | Generic plane |
|---|---|---|
| scheduler, agents, conformance | CRDs `physis.kuberoot.dev`: Substrate, Problem, Receipt, Link, Mandate, Message, Attestation, with status and watch | served |
| scheduler hierarchy | Leases in `coordination.k8s.io` | served |
| agents, CA, scheduler | Secrets, ConfigMaps, ServiceAccounts and their tokens | served |
| deploy | Namespaces, Roles, ClusterRoles and their bindings | served |
| mailbox policy | ValidatingAdmissionPolicies and their bindings with a ConfigMap parameter | served |
| conformance TC-02 | Nodes, to show that there are none | not served; the API answering 404 for Nodes is the stronger form of the same result |
| physis-dra-bridge | ResourceSlices in `resource.k8s.io` | not served; the bridge runs where DRA does, see below |
| physis-netd | Pods, Services, EndpointSlices, Nodes | not served; netd runs in a container cluster, see below |

## Gaps

These are the places where something in physis expects the container domain.
None of them is on the path the stand and the conformance suite run.

- The conformance suite's TC-02 listed Nodes and required the list to be
  empty. On the generic plane the list is a NotFound, which the test now
  records as "the API serves no Node resource" and passes.
- `physis-dra-bridge` turns devices that Dynamic Resource Allocation publishes
  as ResourceSlices into Substrates. ResourceSlices exist only where a kubelet
  and a DRA driver run, and the bridge reads them and writes Substrates
  through one kubeconfig, so it belongs to a physis that runs inside such a
  cluster (`deploy/physis.yaml`). Against the generic plane its list of
  ResourceSlices is a NotFound, which it logs every ten seconds and bridges
  nothing. It is not started on the stand or in the kuberoot distribution.
- `physis-netd` derives network identities from Pods, Services and
  EndpointSlices and announces them on Node annotations. It serves workloads
  that run in containers and stays with them in the container cluster; it
  does not change here.
- The deployment of physis into an existing Kubernetes cluster
  (`deploy/physis.yaml`, a Deployment of the scheduler) is untouched: there
  the cluster's own API server is used.

## Before and after

`.github/workflows/generic-plane.yml` builds `kuberoot-apiserver` from
kuberoot, takes `kube-apiserver` of the same release (v1.37.2) for the
comparison, and runs `hack/generic-plane-bench.sh` with each. The script
brings up the stand, waits 30 seconds, records the API server at rest, runs
the conformance suite as a fixed load and records the API server again. The
table gives run 47235144322 on a GitHub runner.

| | kube-apiserver | kuberoot-apiserver | change |
|---|---:|---:|---:|
| binary size | 95.9 MB | 88.9 MB | −7% |
| resources served (`kubectl api-resources`) | 78 | 37 | −41 |
| stand ready (store, API server, CRDs) | 3.22 s | 2.34 s | −27% |
| resident memory at rest | 292.8 MB | 210.3 MB | −28% |
| resident memory after the suite | 323.3 MB | 236.2 MB | −27% |
| peak resident memory | 329.1 MB | 239.2 MB | −27% |
| goroutines at rest | 2393 | 1237 | −48% |
| goroutines after the suite | 2439 | 1292 | −47% |
| keys in the store at rest | 254 | 232 | −22 |
| keys in the store after the suite | 292 | 270 | −22 |
| conformance | 16 of 17 passed, 0 Core failures | 16 of 17 passed, 0 Core failures | none |
| time the suite took | 103 s | 102 s | none |

The one test that did not pass on either plane is the Extended TC-14, which
the suite skipped on both because the fleet of the stand has no organoid
substrate slow enough to be cut off between claim and report. The keys that
disappear from the store are the objects `kube-apiserver` creates at start for
the APIs the generic plane does not serve, such as the `kubernetes` Service
and the default priority classes.

## The physis distribution on a machine

`hack/e2e/kuberoot-distro.sh` and `.github/workflows/kuberoot-distro.yml`
build the physis distribution of kuberoot with kuberoot's builder, install
it on a QEMU/KVM machine with four vCPUs and 6 GiB of memory and boot it from
its disk. The node runs kine, `kuberoot-apiserver`, the controller manager,
the physis scheduler and the 20 agents of the profile as node services, with
no kubelet and no container runtime. The script checks that the API answers
404 for Nodes and that the node API is Available through the cluster API,
waits until every agent has registered its substrate, and then runs the
conformance suite from the runner against the node's cluster API.

In run 47251912956, built from kuberoot after kuberoot-dev/kuberoot#129,
all 17 tests passed, with no Core failures, in 133 seconds. TC-14, which the
stand skips, ran here because the profile's fleet has a substrate slow
enough to be cut off between claim and report. The first run, 47239866612,
built before that change, also passed all 17.

| | at rest | after the suite |
|---|---:|---:|
| resources served | 50 | 50 |
| API server memory | 239.9 MB | 265.6 MB |
| goroutines | 1514 | 1503 |

Since kuberoot-dev/kuberoot#129 a distribution that starts no kubelet and no
container runtime gets no container stack in its root filesystem, and the
physis distribution is one of them: its `rootfs.squashfs` went from
325.3 MB, with the kubelet, kube-proxy, kube-scheduler, containerd, runc and
the CNI plugins, to 242.3 MB without them.

The node serves 13 resources more than the stand: the node API
(`node.kuberoot.dev`, 11 resources) and the two intents CRDs of kuberoot are
registered there as well. The memory is the API server's cgroup as the node
API reports it, which counts the page cache of its files and is therefore
higher than the resident memory measured on the stand.

