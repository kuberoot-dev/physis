# physis in Cozystack

An order of physis gives a tenant a Kubernetes API of its own, without nodes, and a scheduler that takes outcomes instead of pods. You say how good the result has to be, by when, and within which budget of energy, money and emissions. physis chooses the algorithm, the physics, the place and the time, runs the work, and hands you a signed receipt.

[INSTALL.md](../../../../../../INSTALL.md) says how to order it and how to reach its API.

## What runs

One pod holds all of it: a store, the API server, the scheduler, a process that keeps the grid data, and twenty agents. Each agent offers one substrate:

```console
$ kubectl get substrates
NAME               PHYSICS         ZONE   JURISDICTION   EMULATED   HEARTBEAT
adiabatic-fr       adiabatic       FR     EU             true       2s
analog-imc-fr      analog-imc      FR     EU             true       3s
cgra-pl            cgra            PL     EU             true       0s
cpu-de             cpu             DE     EU             false      1s
...
```

The four substrates with the physics `cpu` compute on the processor of the pod. The other sixteen are emulated: their algorithms run on the same processor, and a model of the device says how much time and energy it would have taken. Every receipt says whether its substrate was emulated. The zones, operators and jurisdictions are declared, so `cpu-fr` runs wherever your Cozystack does.

## Ask for an outcome

This asks for a cut of a random graph of 20 vertices, at least 95 % as good as the best cut there is, with the least emissions:

```yaml
apiVersion: physis.kuberoot.dev/v1alpha1
kind: Problem
metadata:
  name: first
  namespace: demo
spec:
  class: maxcut
  instance:
    random: {"n": 20, p: 0.5, seed: 7}
  quality: 0.95
  policy: min-carbon
  deadlineSeconds: 3600
  budget:
    joules: 10
    gco2: 0.01
```

```console
$ kubectl create namespace demo
namespace/demo created
$ kubectl apply -f outcome.yaml
problem.physis.kuberoot.dev/first created
$ kubectl -n demo wait problem/first --for=jsonpath='{.status.phase}'=Succeeded --timeout=60s
problem.physis.kuberoot.dev/first condition met
$ kubectl -n demo get problems,receipts
NAME                                PHASE       SUBSTRATE   ALGORITHM   START                  QUALITY              GCO2
problem.physis.kuberoot.dev/first   Succeeded   cpu-fr      local       2026-12-30T07:46:12Z   0.9701492537313433   1.4082077777777776e-08

NAME                                         SUBSTRATE   SEQ   QUALITY              JOULES
receipt.physis.kuberoot.dev/first-cpu-fr-1   cpu-fr      1     0.9701492537313433   0.0005981250000004306
```

Three things are easy to get wrong:

- Write `"n"` with its quotes. In the YAML that `kubectl` reads, a bare `n` means `false`.
- The scheduler promises a quality only for sizes that physis has measured. For random graphs these are 8 to 31 and 512 to 2047 vertices. Other sizes are rejected with the code `QualityUnreachable`.
- Work waits for a cleaner or a cheaper hour only with `deferrable: true`.

`spec.dryRun: true` returns the plan and its alternatives and runs nothing. `zones`, `jurisdictions` and `physics` narrow the choice, and `status.reasonCodes` says what ruled the others out.

## Check a receipt

A receipt is checked with the key that its substrate publishes. `physis-submit` needs the two and no connection:

```console
$ kubectl -n demo get receipt first-cpu-fr-1 -o json >receipt.json
$ kubectl get substrate cpu-fr -o jsonpath='{.status.publicKey}'
ab562eccf1307585325398b35f6c286d0b60decbec3c684e660e9c639ea3b757
$ physis-submit verify -receipt receipt.json -key ab562eccf1307585325398b35f6c286d0b60decbec3c684e660e9c639ea3b757
demo/first: receipt 1 of substrate cpu-fr: signed by its key ab562eccf130..., signature verifies
```

With another number of joules in the file, the same command fails:

```console
$ physis-submit verify -receipt forged.json -key ab562eccf1307585325398b35f6c286d0b60decbec3c684e660e9c639ea3b757
physis-submit: demo/first: receipt 1: bad signature
```

## Let an agent work within limits

The order makes two kubeconfigs. The one in `<name>-admin-kubeconfig` is for people. The one in `<name>-caller-kubeconfig` is for programs that act for someone: with it, a Problem is accepted only when it names a mandate and carries a signature. It cannot write mandates, approve its own work or read Secrets.

1. Make a key for yourself and one for the agent. The command writes the private key to the file and prints the public key and its address.

   ```bash
   physis-submit keygen -out anna.key
   physis-submit keygen -out bot.key
   ```

2. Add yourself to the application's `principals`, with your name and your public key. The pod restarts to read them.

3. Create the namespace `agents`, and sign a mandate with the administrator's kubeconfig. This one lets the bot use 100 J a day, in GB only:

   ```bash
   physis-submit mandate -kubeconfig admin.conf -key anna.key -principal anna \
     -namespace agents -name daily -delegate physis:<address of the bot>=bot \
     -joules-per-day 100 -zones GB
   ```

4. The bot signs its work with its own key and the caller's kubeconfig. The Problem names the mandate, and has a `requestID` of its own and a `policy`:

   ```json
   {
     "apiVersion": "physis.kuberoot.dev/v1alpha1",
     "kind": "Problem",
     "metadata": {"name": "route", "namespace": "agents"},
     "spec": {
       "class": "maxcut",
       "instance": {"random": {"n": 20, "p": 0.5, "seed": 7}},
       "quality": 0.95,
       "policy": "min-carbon",
       "deadlineSeconds": 3600,
       "mandate": "daily",
       "requestID": "route-1"
     }
   }
   ```

   ```bash
   physis-submit sign -kubeconfig caller.conf -key bot.key -f problem.json
   ```

Work outside of the mandate is rejected with a code: `ZoneNotAllowed` for another zone, `SignerNotDelegated` for a key that you did not name, `MandateDenied` when the day's budget is spent, `Duplicate` for a `requestID` that was used before. With `-autonomy manual` every plan waits in the phase `AwaitingApproval` until a person sets the annotation `physis.kuberoot.dev/approved=true`.

The day's budget counts finished work. Several Problems that are submitted at once can therefore exceed it together.

## Grid data

With `gridData: live` the pod asks two public services every 30 minutes: [Energy-Charts](https://api.energy-charts.info) for DE, FR and PL, and the [Carbon Intensity API](https://carbonintensity.org.uk) for GB. The pod needs access to the internet for this, and no key. GB publishes no price there, so nothing in GB can be paid from a budget in money. [Limitations](../../../../../../docs/limitations.md#grid-data) says how the numbers are computed.

A zone whose service does not answer drops out of planning with the code `GridUnavailable`, and the other zones go on. When no zone has data, Problems wait, and `status.message` says `waiting for grid data`.

With `gridData: example` the numbers are invented and nothing is asked from the internet. Every receipt says which of the two it was, in `gridSource`.

At its start the pod also fetches eight benchmark inputs from their authors' sites and compares their checksums. Random graphs need none of them.

## Settings

| Setting | Default | What it does |
|---|---|---|
| `gridData` | `live` | Where the carbon intensity and the prices come from |
| `substrates` | the twenty above | Substrates to run instead: `name`, `physics`, `zone`, `operator`, `jurisdiction`, `slots` |
| `principals` | none | People whose mandates count |
| `external` | `false` | Gives the API an address outside of the cluster |
| `host` | none | That address, for the certificate and the kubeconfigs |
| `storageClass` | none | Keeps problems, receipts and the agents' keys on a volume of this class |
| `storageSize` | `1Gi` | Size of the volume |

Without `storageClass` all state lasts as long as the pod: when it is replaced, problems and receipts are gone and the substrates get new keys. Receipts that you saved can still be checked with the keys that you saved.
