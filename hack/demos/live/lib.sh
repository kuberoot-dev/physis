# Helpers for the live screencasts (docs/img/live): every command shown is
# typed and then run against the stand at recording time, nothing replays
# saved output. Comments are Russian, for the Russian articles.
# Record: hack/demos/live/rec.sh <scene>
say() { printf '\n\033[1;36m# %s\033[0m\n' "$(printf '%s' "$*" | fold -s -w 96)"; sleep "${SAY_PAUSE:-2}"; }
type_out() { local s="$1" i; for ((i=0; i<${#s}; i++)); do printf '%s' "${s:i:1}"; sleep 0.012; done; }
show() {
  local cmd="$*"
  cmd=${cmd//kubectl /kubectl --context=kuberoot }
  cmd=$(python3 hack/demos/live/wrap-command.py "$cmd")
  printf '\033[1;33m$ '; type_out "$cmd"; printf '\033[0m\n'; sleep 0.4; eval "$cmd"; sleep "${SHOW_PAUSE:-3}"; }
quiet() { eval "$@" >/dev/null 2>&1; }
D=${D:-out/workshop}
export KUBECONFIG=$PWD/$D/cluster.kubeconfig

# Pin every scene command to the selected stand, including helper calls.
kubectl() {
  command kubectl --context=kuberoot "$@"
  local rc=$?
  case " $* " in
    *" apply "*|*" create "*|*" delete "*|*" patch "*|*" scale "*|*" label "*)
      printf '\n- %s: сцена %s, kubectl mutation (rc=%s): %s\n' "$(date -u +%FT%TZ)" "${SCENE:-setup}" "$rc" "$*" >> SESSION_LOG.md ;;
  esac
  return "$rc"
}
export GOFLAGS=-p=2
