# The containerless kuberoot node (physis distribution): cluster API
# forwarded to :16453, node API to :50031 (hack/demos/live/README in INDEX).
D=out/live/px
. hack/demos/live/lib.sh
export PATH=$PWD/out/live/mac:$PATH
nodeapi() { kubectl --kubeconfig $D/trust/admin.kubeconfig --server https://127.0.0.1:50031 "$@"; }
problem() { # name yaml-spec (flow mapping), namespace demo
  printf 'apiVersion: physis.kuberoot.dev/v1alpha1\nkind: Problem\nmetadata: {name: %s, namespace: demo}\nspec: %s\n' "$1" "$2" | kubectl apply -f - >/dev/null
}
quiet "kubectl create namespace demo"
STAMP=$(date +%H%M)
