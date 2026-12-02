# Overview scenes on the live edge cluster.
D=out/live/edge
. hack/demos/live/lib.sh
export PATH=${LIVE_BIN:-$PWD/out/live/mac}:$PATH
problem() {
  printf 'apiVersion: physis.kuberoot.dev/v1alpha1\nkind: Problem\nmetadata: {name: %s, namespace: demo}\nspec: %s\n' "$1" "$2" | kubectl apply -f -
}
quiet "kubectl create namespace demo --dry-run=client -o yaml | kubectl apply -f -"
STAMP=$(date -u +%H%M%S)
