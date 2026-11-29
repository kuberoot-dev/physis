# Shared helpers for the screencasts: comment lines in cyan, commands in yellow.
# Record: asciinema rec --headless --window-size 80x24 -c "bash hack/demos/X.sh" out/demo-X.cast
#         agg --font-size 15 out/demo-X.cast docs/img/demo-X.gif
say() { printf '\n\033[1;36m# %s\033[0m\n' "$*"; sleep 1.5; }
show() { printf '\033[1;33m$ %s\033[0m\n' "$*"; sleep 0.6; eval "$@"; sleep 2.5; }
D=${D:-out/workshop}
k() { kubectl --kubeconfig $D/cluster.kubeconfig "$@"; }
