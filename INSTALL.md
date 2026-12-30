# Installing physis

*Русская версия: [INSTALL.ru.md](INSTALL.ru.md)*

[What physis is](README.md)

## What you will get

| Application | What it gives you | Cozystack | Any Kubernetes | Your own computer |
|---|---|---|---|---|
| physis | A Kubernetes API without nodes that takes outcomes, a scheduler, and twenty substrates, sixteen of them emulated | yes | yes | with kind |
| physis Handbook | This documentation as a site | yes | yes | [online](https://kuberoot-dev.github.io/physis/handbook/) |
| physis Lab | Five exercises with the planner, receipts and mandates, in the browser | yes | yes | [online](https://kuberoot-dev.github.io/physis/labs/) |
| physis Workbench | The three above, ordered as one | yes | no: it needs Flux and the catalog of Cozystack; install the three | no |

## In Cozystack

### What you need

- Cozystack 1.7.1 or later, the first release whose `cozypkg` checks the signature of a repository.
- For connecting it, administrator access to the Cozystack cluster, and the command `flux`, which `cozypkg` calls. The [Flux documentation](https://fluxcd.io/flux/installation/#install-the-flux-cli) says how to install it. For ordering, the kubeconfig of a tenant or the role `super-admin` in it. The role `admin` covers only the applications that come with Cozystack.
- In the tenant's quota, limits of 1.35 CPU and 2.3 GiB of memory for physis, and 0.1 CPU for each of the handbook and the labs. physis requests 0.16 CPU and 712 MiB. It takes no disk, unless you choose a storage class; then it takes 1 GiB.
- Access to the internet from the tenant for live grid data. Without it, order physis with `gridData: example`.

### Get cozypkg

Linux, amd64 (for arm64 replace `amd64` in all names):

```bash
curl -fsSLO https://github.com/cozystack/cozystack/releases/download/v1.8.1/cozypkg-linux-amd64.tar.gz
curl -fsSLO https://github.com/cozystack/cozystack/releases/download/v1.8.1/cozypkg-checksums.txt
sha256sum --check --ignore-missing cozypkg-checksums.txt
tar -xzf cozypkg-linux-amd64.tar.gz cozypkg
sudo install cozypkg /usr/local/bin/
```

macOS, Apple silicon (for Intel replace `arm64` with `amd64`):

```bash
curl -fsSLO https://github.com/cozystack/cozystack/releases/download/v1.8.1/cozypkg-darwin-arm64.tar.gz
curl -fsSLO https://github.com/cozystack/cozystack/releases/download/v1.8.1/cozypkg-checksums.txt
shasum -a 256 --check --ignore-missing cozypkg-checksums.txt
tar -xzf cozypkg-darwin-arm64.tar.gz cozypkg
sudo install cozypkg /usr/local/bin/
```

### Administrator: connect the repository

```bash
cozypkg tap oci://ghcr.io/kuberoot-dev/physis/catalog:v0.1.0
```

This registers the repository and installs nothing. To put its applications into the catalog, create a `Package`:

```bash
kubectl apply -f - <<'EOF'
apiVersion: cozystack.io/v1alpha1
kind: Package
metadata:
  name: physis.apps
spec:
  variant: default
EOF
```

`cozypkg add physis.apps` creates the same `Package` and asks for the variant in the terminal. physis has one, so press Enter:

```
PackageSource: physis.apps
Available variants:
  1. default
Select variant [1]:
```

`cozypkg` 1.8.1 can also ask about packages of the platform itself that this catalog does not need, such as `cozystack.keycloak`, and Enter installs them. If you see such a question, press Ctrl-C: nothing is created before the last answer. The manifest of the `Package` asks nothing.

The applications are there when this lists four:

```bash
kubectl get applicationdefinitions | grep physis
```

The API server of Cozystack then restarts to learn the new kinds, which takes up to three minutes. Until it is done, an order can fail with `no matches for kind`. Wait for it:

```bash
until kubectl api-resources --api-group=apps.cozystack.io 2>/dev/null | grep physis; do sleep 5; done
kubectl -n cozy-system rollout status deployment/cozystack-api
```

### Tenant: order it

In the dashboard, open **Infrastructure Research** in the catalog, choose **physis**, give it a name and press the button that creates it. All settings have defaults.

The same as a manifest, for a tenant called `example`:

```yaml
apiVersion: apps.cozystack.io/v1alpha1
kind: Physis
metadata:
  name: demo
  namespace: tenant-example
spec:
  gridData: live
```

It is ready when its pod is, one or two minutes later:

```bash
kubectl -n tenant-example wait deployment/physis-demo --for=condition=Available --timeout=10m
```

### Open its API

From your computer, through the Cozystack cluster:

```bash
kubectl -n tenant-example get tenantsecret physis-demo-admin-kubeconfig -o jsonpath='{.data.admin\.svc}' \
  | base64 -d | sed 's#server: .*#server: https://127.0.0.1:6443#' >physis.conf
kubectl -n tenant-example port-forward service/physis-demo 6443:6443
```

Forwarding a port, here and below, takes the rights of a platform administrator: the roles of a tenant do not include it.

In another terminal:

```bash
kubectl --kubeconfig physis.conf get substrates
```

Pods of the same tenant use the key `admin.svc` of that Secret as it is.

For an address of its own, set `external: true`, read the address, and set it as `host`. The certificate is made again for it, and the key `admin.conf` then holds a kubeconfig that works from anywhere:

```bash
kubectl -n tenant-example get service physis-demo -o jsonpath='{.status.loadBalancer.ingress[0].ip}'
```

[physis in Cozystack](marketplace/repos/physis/packages/apps/physis/README.md) continues from here, with a first outcome.

The handbook and the labs get an address when you set their `host`. Without one, `kubectl -n tenant-example port-forward service/physis-lab-demo 8080:80` opens the labs at http://127.0.0.1:8080.

### Update and remove

To update, the administrator runs `cozypkg tap` with the new version. Running applications follow. An update replaces the pod of physis, so without a `storageClass` its problems and receipts are lost.

A tenant removes an order in the dashboard, or with

```bash
kubectl -n tenant-example delete physis.apps.cozystack.io demo
```

This removes everything the order made, the volume included. The administrator takes the applications out of the catalog with

```bash
cozypkg del physis.apps
cozypkg untap physis.apps
```

Remove the orders first: afterwards nothing manages them any more.

## On any Kubernetes

physis needs Kubernetes 1.29 or later, Helm 3.8 or later, and no rights beyond one namespace. It installs no custom resources into your cluster, because it brings its own API server.

```bash
helm install physis oci://ghcr.io/kuberoot-dev/physis/charts/physis --version 0.1.0 \
  --namespace physis --create-namespace --wait --timeout 10m
```

Its API:

```bash
kubectl -n physis get secret physis-admin-kubeconfig -o jsonpath='{.data.admin\.svc}' \
  | base64 -d | sed 's#server: .*#server: https://127.0.0.1:6443#' >physis.conf
kubectl -n physis port-forward service/physis 6443:6443
```

In another terminal:

```bash
kubectl --kubeconfig physis.conf get substrates
```

[Ask for an outcome](marketplace/repos/physis/packages/apps/physis/README.md#ask-for-an-outcome) next. The settings listed there are the values of the chart, for example `--set gridData=example` for a cluster without internet access.

The handbook and the labs:

```bash
helm install physis-handbook oci://ghcr.io/kuberoot-dev/physis/charts/physis-handbook --version 0.1.0 --namespace physis --wait
helm install physis-lab oci://ghcr.io/kuberoot-dev/physis/charts/physis-lab --version 0.1.0 --namespace physis --wait
kubectl -n physis port-forward service/physis-lab 8080:80
```

The labs are then at http://127.0.0.1:8080.

`helm uninstall physis --namespace physis` removes physis with its volume, if it had one.

## On your own computer

With [kind](https://kind.sigs.k8s.io) or any other local cluster, the commands of the last section work as they are:

```bash
kind create cluster --name physis
```

`physis-submit` makes keys, signs mandates and work, and checks receipts. `physis-conformance` tests an installation whose zones all have grid data, and `physis-mcp` offers the API to AI agents as tools. They are single files:

```bash
curl -fsSLO https://github.com/kuberoot-dev/physis/releases/download/v0.1.0/physis-linux-amd64.tar.gz
curl -fsSLO https://github.com/kuberoot-dev/physis/releases/download/v0.1.0/checksums.txt
sha256sum --check --ignore-missing checksums.txt
tar -xzf physis-linux-amd64.tar.gz
./physis-conformance -kubeconfig physis.conf
```

On macOS take `physis-darwin-arm64.tar.gz`, or `physis-darwin-amd64.tar.gz` for Intel, and check it with `shasum -a 256 --check --ignore-missing checksums.txt`.

## When it does not work

`physis-demo` and `tenant-example` stand for your release and its namespace.

**The Deployment has no pod.** The quota of the namespace is too small. The reason is in the events:

```console
$ kubectl -n tenant-example get events --field-selector reason=FailedCreate
... is forbidden: exceeded quota: tenant-quota, requested: limits.cpu=1350m, used: limits.cpu=15810m, limited: limits.cpu=16
```

Free some of the quota or ask the administrator for more.

**The pod stays at `5/6`.** The agents are not ready until all of them have registered. Look at what they and the grid data do:

```bash
kubectl -n tenant-example logs deployment/physis-demo -c agents --tail 50
kubectl -n tenant-example logs deployment/physis-demo -c grid
```

**A Problem is rejected with `GridUnavailable`.** The service with the grid data of that zone did not answer. The container `grid` says which, and tries again every minute:

```console
$ kubectl -n tenant-example logs deployment/physis-demo -c grid
zone GB: data up to 2027-01-02T00:00:00Z
https://api.energy-charts.info/public_power?country=fr&...: net/http: TLS handshake timeout; retrying in 1m0s
```

Wait, allow another zone, or set `gridData: example`.

**A Problem is rejected with `QualityUnreachable`, "from 0 runs".** physis has no measurements for graphs of this size. Take 8 to 31 or 512 to 2047 vertices.

**`unknown field "spec.instance.random.false"`.** The key `n` needs quotes in YAML: `{"n": 20, p: 0.5, seed: 7}`.

**`x509: certificate is valid for ..., not ...`.** You reach the API at an address that its certificate does not name. Set the address as `host`, or go through `kubectl port-forward` to `127.0.0.1`.
