#!/usr/bin/env bash
# Installs the applications into a tenant of a real Cozystack and checks that
# physis does its job there. It creates nothing outside of the tenant's
# namespace.
#
#   sandbox-e2e.sh up      publish the charts to the tenant, install the
#                          workbench, remove it, install the three applications
#   sandbox-e2e.sh check   outcomes, budgets, constraints, receipts, mandates,
#                          the conformance suite and the pages
#   sandbox-e2e.sh down    remove everything that up made
#
# There is no tap in a tenant: a pod serves the charts of the staged tree, and
# ExternalArtifacts in the tenant's namespace announce them. See
# sandbox-stage.py for what differs from the published tree.
#
#   TENANT         namespace of the tenant
#   TENANT_KUBECTL kubectl for the Cozystack cluster, with --context
#   PLANE          directory with bin/ and share/, the content of the image
#                  physis-plane under /usr/local/bin and /usr/share/physis
#   SITE           directory that make site wrote (_site)
#   KEYS           directory for the keys of the test's people (made by up)
#   GRID           gridData of the installed application (live)
set -euo pipefail

: "${TENANT:?}" "${TENANT_KUBECTL:?}" "${PLANE:?}" "${SITE:?}" "${KEYS:?}"
GRID=${GRID:-live}
cd "$(dirname "$0")/.."

MARK=physis.sandbox/made-by=sandbox-e2e
ARTIFACTS=physis-artifacts
SERVER_IMAGE=nginxinc/nginx-unprivileged:1.29-alpine
APPS=(physis physis-handbook physis-lab)
submit=$PLANE/bin/physis-submit
work=$(mktemp -d)
forwards=()
fails=0

finish() {
	[ ${#forwards[@]} -eq 0 ] || kill "${forwards[@]}" 2>/dev/null || true
	rm -rf "$work"
}
trap finish EXIT

read -ra tenant_kubectl <<<"$TENANT_KUBECTL"
tenant() { "${tenant_kubectl[@]}" -n "$TENANT" "$@"; }
helm_tenant() { helm --kubeconfig "$work/tenant" -n "$TENANT" "$@"; }
admin() { kubectl --kubeconfig "$work/admin" "$@"; }
caller() { kubectl --kubeconfig "$work/caller" "$@"; }

step() { printf '\n== %s\n' "$*"; }
ok() { echo "  ok   $*"; }
fail() {
	echo "  FAIL $*"
	fails=$((fails + 1))
}

# refused <description> <pattern> <command...>
refused() {
	local what=$1 pattern=$2 out
	shift 2
	if out=$("$@" 2>&1); then
		fail "$what: went through: $out"
	elif grep -Eq "$pattern" <<<"$out"; then
		ok "$what: refused"
	else
		fail "$what: failed for another reason: $out"
	fi
}

# passes <description> <pattern> <command...>
passes() {
	local what=$1 pattern=$2 out
	shift 2
	if out=$("$@" 2>&1) && grep -Eq "$pattern" <<<"$out"; then
		ok "$what"
	else
		fail "$what: $out"
	fi
}

tenant_config() { "${tenant_kubectl[@]}" config view --raw --minify --flatten >"$work/tenant"; }

serve_artifacts() {
	local component chart digest now
	tools/stage.sh "$work/staged" dev >/dev/null
	tools/sandbox-stage.py "$work/staged/physis/packages" "$TENANT" "http://$ARTIFACTS.$TENANT.svc"
	mkdir -p "$work/files"
	tar -czf "$work/files/site.tgz" -C "$SITE" .
	tar -czf "$work/files/plane.tgz" -C "$PLANE" bin share
	for chart in "$work"/staged/physis/packages/apps/*/; do
		component=$(basename "$chart")
		tar -czf "$work/files/$component.tgz" -C "$(dirname "$chart")" "$component"
	done

	tenant apply -f - >/dev/null <<-YAML
		apiVersion: v1
		kind: Pod
		metadata:
		  name: $ARTIFACTS
		  labels: {app.kubernetes.io/name: $ARTIFACTS, app.kubernetes.io/part-of: physis-catalog, physis.sandbox/made-by: sandbox-e2e}
		spec:
		  automountServiceAccountToken: false
		  terminationGracePeriodSeconds: 1
		  securityContext: {runAsNonRoot: true, runAsUser: 101, fsGroup: 101, seccompProfile: {type: RuntimeDefault}}
		  containers:
		    - name: files
		      image: $SERVER_IMAGE
		      ports: [{containerPort: 8080}]
		      resources: {requests: {cpu: 5m, memory: 16Mi}, limits: {cpu: 50m, memory: 64Mi}}
		      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
		      volumeMounts: [{name: files, mountPath: /usr/share/nginx/html}]
		  volumes: [{name: files, emptyDir: {}}]
		---
		apiVersion: v1
		kind: Service
		metadata:
		  name: $ARTIFACTS
		  labels: {app.kubernetes.io/part-of: physis-catalog, physis.sandbox/made-by: sandbox-e2e}
		spec:
		  selector: {app.kubernetes.io/name: $ARTIFACTS}
		  ports: [{port: 80, targetPort: 8080}]
	YAML
	tenant wait --for=condition=Ready "pod/$ARTIFACTS" --timeout=2m >/dev/null
	tar -cf - -C "$work/files" . | tenant exec -i "$ARTIFACTS" -- tar -xf - -C /usr/share/nginx/html

	for chart in "$work"/files/physis*.tgz; do
		component=$(basename "$chart" .tgz)
		digest=sha256:$(sha256sum "$chart" | cut -d' ' -f1)
		tenant apply -f - >/dev/null <<-YAML
			apiVersion: source.toolkit.fluxcd.io/v1
			kind: ExternalArtifact
			metadata:
			  name: physis-apps-default-$component
			  labels: {app.kubernetes.io/part-of: physis-catalog, physis.sandbox/made-by: sandbox-e2e}
			spec: {}
		YAML
		now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
		tenant patch externalartifact "physis-apps-default-$component" --subresource=status --type=merge -p "$(
			cat <<-JSON
				{"status": {
				  "artifact": {"url": "http://$ARTIFACTS.$TENANT.svc/$component.tgz", "path": "$component.tgz", "digest": "$digest",
				    "revision": "sandbox@$digest", "lastUpdateTime": "$now", "size": $(stat -c %s "$chart")},
				  "conditions": [{"type": "Ready", "status": "True", "reason": "Sandbox", "message": "sandbox-e2e.sh", "lastTransitionTime": "$now"}]}}
			JSON
		)" >/dev/null
	done
}

releases_ready() { # <name...>
	local name
	for name in "$@"; do
		if tenant wait --for=condition=Ready "helmrelease/$name" --timeout=6m >/dev/null; then
			ok "HelmRelease $name is ready"
		else
			fail "HelmRelease $name: $(tenant get helmrelease "$name" -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}')"
		fi
	done
}

install_app() { # <application> [helm arguments]
	local app=$1 started=$SECONDS
	shift
	tenant get secret cozystack-values -o jsonpath='{.data.values\.yaml}' | base64 -d >"$work/platform.yaml"
	helm_tenant upgrade --install "$app-demo" "$work/staged/physis/packages/apps/$app" -f "$work/platform.yaml" "$@" --wait --timeout 6m >/dev/null
	ok "$app-demo is installed and ready after $((SECONDS - started)) s"
}

make_keys() {
	local who
	mkdir -p "$KEYS"
	for who in anna bot stranger; do
		[ -s "$KEYS/$who.pub" ] || "$submit" keygen -out "$KEYS/$who.key" >"$KEYS/$who.pub"
	done
}

forward() { # <service> <port>, answers with the local port in $port
	local log=$work/forward-$1
	"${tenant_kubectl[@]}" -n "$TENANT" port-forward "service/$1" ":$2" >"$log" 2>&1 &
	forwards+=($!)
	for _ in $(seq 100); do
		port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$log")
		[ -z "$port" ] || return 0
		sleep 0.2
	done
	echo "no way to $1: $(cat "$log")" >&2
	return 1
}

connect() { # <release>: kubeconfigs of its two users, for this machine
	local user
	forward "$1" 6443
	for user in admin caller; do
		tenant get secret "$1-$user-kubeconfig" -o jsonpath="{.data.$user\.svc}" | base64 -d |
			sed "s#server: .*#server: https://127.0.0.1:$port#" >"$work/$user"
	done
}

problem() { # <namespace> <name> <further fields of the spec, JSON>
	jq -n --arg ns "$1" --arg name "$2" --argjson more "$3" '{
	  apiVersion: "physis.kuberoot.dev/v1alpha1", kind: "Problem", metadata: {namespace: $ns, name: $name},
	  spec: ({class: "maxcut", instance: {random: {n: 20, p: 0.5, seed: 7}}, quality: 0.95, deadlineSeconds: 3600, policy: "min-energy"} + $more)}'
}

# settle <namespace> <name>: waits until the problem has come to an end, a dry
# run until it is planned, and prints it.
settle() {
	local p
	for _ in $(seq 180); do
		p=$(admin -n "$1" get problem "$2" -o json)
		if jq -e '.status.phase as $p | ["Succeeded","Rejected","Failed","AwaitingApproval"] | index($p) != null' <<<"$p" >/dev/null ||
			jq -e '.spec.dryRun and .status.phase == "Planned"' <<<"$p" >/dev/null; then
			break
		fi
		sleep 1
	done
	echo "$p"
}

# solve <namespace> <name> <fields>: submits as the administrator and settles.
solve() {
	problem "$1" "$2" "$3" | admin create -f - >/dev/null
	settle "$1" "$2"
}

# holds <description> <problem> <jq condition>
holds() {
	if jq -e "$3" <<<"$2" >/dev/null; then
		ok "$1"
	else
		fail "$1: $(jq -c '{phase: .status.phase, message: .status.message, codes: .status.reasonCodes, plan: .status.plan}' <<<"$2")"
	fi
}

brief() {
	jq -r '"       \(.metadata.name): \(.status.phase)\(if .status.plan then ", \(.status.plan.algorithm) on \(.status.plan.substrate) at \(.status.plan.start), \(.status.plan.joules) J, \(.status.plan.gco2) gCO2e, \(.status.plan.eur) EUR" else "" end)\(if .status.message then ", " + .status.message else "" end)"' <<<"$1"
}

first_outcome() { # <release>
	local p
	connect "$1"
	admin create namespace first --dry-run=client -o yaml | admin apply -f - >/dev/null
	p=$(solve first outcome '{}')
	brief "$p"
	holds "an outcome submitted right after the installation is solved, with a receipt" "$p" '.status.phase == "Succeeded" and .status.result.receipt != ""'
}

up() {
	tenant_config
	make_keys
	step "The charts"
	serve_artifacts
	ok "artifacts: $(tenant get externalartifacts -l "$MARK" -o name | wc -l)"

	step "The workbench: one application orders the others"
	install_app physis-workbench --set gridData="$GRID"
	releases_ready physis-workbench-demo-{physis,handbook,lab}
	first_outcome physis-workbench-demo-physis
	helm_tenant uninstall physis-workbench-demo --wait --timeout 6m >/dev/null
	tenant wait --for=delete helmrelease/physis-workbench-demo-{physis,handbook,lab} --timeout=3m >/dev/null 2>&1 || true
	tenant wait --for=delete pod -l app.kubernetes.io/instance=physis-workbench-demo-physis --timeout=2m >/dev/null 2>&1 || true
	passes "removing the workbench removes them" "^0$" sh -c "${TENANT_KUBECTL} -n $TENANT get deploy,svc,secret,cm -o name | grep -c physis-workbench || true"

	step "The applications one by one"
	install_app physis --set gridData="$GRID" --set "principals[0].name=anna" --set-string "principals[0].publicKey=$(cut -d' ' -f1 "$KEYS/anna.pub")"
	first_outcome physis-demo
	install_app physis-handbook
	install_app physis-lab
}

fresh_namespace() {
	admin delete namespace "$1" --ignore-not-found --timeout=2m >/dev/null
	admin create namespace "$1" >/dev/null
}

check_fleet() {
	step "The API without nodes and its substrates"
	refused "nodes" "doesn't have a resource type" admin get nodes
	passes "twenty substrates, sixteen of them emulated" "^20 16$" sh -c "kubectl --kubeconfig $work/admin get substrates -o json | jq -r '[(.items | length), ([.items[] | select(.spec.emulated)] | length)] | join(\" \")'"
}

check_outcomes() {
	local p q need other cap
	fresh_namespace outcomes
	step "An outcome is planned, solved and paid from its budget"
	p=$(solve outcomes budgeted '{"budget": {"joules": 100, "gco2": 0.05}}')
	brief "$p"
	holds "it is solved" "$p" '.status.phase == "Succeeded" and .status.result.quality >= .spec.quality'
	holds "within its budget of energy and of emissions" "$p" '.status.plan.joules <= 100 and .status.result.gco2 <= 0.05'
	need=$(jq '[.status.pareto[].joules] | min / 1000' <<<"$p")
	q=$(solve outcomes starved "{\"budget\": {\"joules\": $need}}")
	holds "a thousandth of the energy is refused as BudgetExceeded" "$q" '.status.phase == "Rejected" and (.status.reasonCodes | index("BudgetExceeded") != null)'

	step "Constraints change the plan"
	local large='"dryRun": true, "deferrable": true, "deadlineSeconds": 86400, "instance": {"random": {"n": 800, "p": 0.1, "seed": 1}}'
	p=$(solve outcomes anywhere "{$large, \"policy\": \"min-carbon\"}")
	brief "$p"
	other=EU
	[ "$(jq -r .status.plan.zone <<<"$p")" = GB ] || other=UK
	q=$(solve outcomes elsewhere "{$large, \"policy\": \"min-carbon\", \"jurisdictions\": [\"$other\"]}")
	brief "$q"
	holds "the jurisdiction $other moves it to another zone" "$q" ".status.plan.zone != null and .status.plan.zone != \"$(jq -r .status.plan.zone <<<"$p")\""
	p=$(solve outcomes soon "{$large, \"policy\": \"fastest\", \"physics\": [\"cpu\"]}")
	brief "$p"
	cap=$(jq '.status.plan.gco2 * 0.8' <<<"$p")
	q=$(solve outcomes clean "{$large, \"policy\": \"fastest\", \"physics\": [\"cpu\"], \"budget\": {\"gco2\": $cap}}")
	brief "$q"
	holds "a cap of four fifths of its CO2e makes another plan, within the cap" "$q" ".status.plan.gco2 <= $cap"
}

check_receipts() {
	local receipt key forged=$work/forged.json file=$work/receipt.json
	step "Receipts are verified without the API"
	receipt=$(admin -n outcomes get problem budgeted -o jsonpath='{.status.result.receipt}')
	admin -n outcomes get receipt "$receipt" -o json >"$file"
	key=$(admin get substrate "$(jq -r .spec.substrate "$file")" -o jsonpath='{.status.publicKey}')
	passes "the receipt says where its grid data is from" "^$GRID$" jq -r .spec.gridSource "$file"
	passes "it verifies with the substrate's key" "signature verifies" env -i "$submit" verify -receipt "$file" -key "$key"
	jq '.spec.deviceJoules = 0.000001' "$file" >"$forged"
	refused "a copy with other joules" "bad signature" env -i "$submit" verify -receipt "$forged" -key "$key"
	refused "another substrate's key" "signed by" env -i "$submit" verify -receipt "$file" -key "$(cut -d' ' -f1 "$KEYS/stranger.pub")"
	refused "changing it in the API" "immutable" admin -n outcomes patch receipt "$receipt" --type=merge -p '{"spec": {"deviceJoules": 0}}'
}

mandate() { # <name> <flags...>: anna delegates to the bot
	local name=$1
	shift
	"$submit" mandate -kubeconfig "$work/admin" -key "$KEYS/anna.key" -principal anna -namespace agents -name "$name" \
		-delegate "$(cut -d' ' -f2 "$KEYS/bot.pub")=bot" "$@" >/dev/null
}

signed() { # <key> <name> <fields>: signs as the caller and settles
	problem agents "$2" "$3" >"$work/problem.json"
	"$submit" sign -kubeconfig "$work/caller" -key "$KEYS/$1.key" -f "$work/problem.json" >/dev/null || return
	settle agents "$2"
}

check_mandates() {
	local p
	fresh_namespace agents
	step "A mandate limits an agent"
	problem agents alone '{}' >"$work/alone.json"
	refused "the caller's own word" "must name a mandate" caller create -f "$work/alone.json"
	refused "the caller writing a mandate" "forbidden" caller -n agents create -f - <<<'{"apiVersion": "physis.kuberoot.dev/v1alpha1", "kind": "Mandate", "metadata": {"name": "mine"}, "spec": {"principal": "anna", "namespace": "agents", "autonomy": "directed", "key": "", "signature": ""}}'
	refused "the caller reading Secrets" "forbidden" caller -n physis-system get secrets

	mandate daily -joules-per-day 100 -zones GB
	p=$(signed bot within '{"mandate": "daily", "requestID": "one"}')
	brief "$p"
	holds "the bot's signed work runs under anna's mandate" "$p" '.status.phase == "Succeeded" and .status.workload.id != null'
	holds "in the zone she named" "$p" '.status.plan.zone == "GB"'
	admin -n agents get receipt "$(jq -r .status.result.receipt <<<"$p")" -o json >"$work/signed.json"
	passes "the receipt names who asked" "was asked for by $(cut -d' ' -f2 "$KEYS/bot.pub") " env -i "$submit" verify -receipt "$work/signed.json"
	p=$(signed stranger foreign '{"mandate": "daily", "requestID": "two"}')
	holds "a key she did not name is refused" "$p" '.status.reasonCodes == ["SignerNotDelegated"]'
	p=$(signed bot outside '{"mandate": "daily", "requestID": "three", "zones": ["FR"]}')
	holds "so is a zone she did not name" "$p" '.status.reasonCodes == ["ZoneNotAllowed"]'
	p=$(signed bot replay '{"mandate": "daily", "requestID": "one"}')
	holds "and the same request again" "$p" '.status.reasonCodes == ["Duplicate"]'

	mandate tight -joules-per-day 0.000000001
	p=$(signed bot above '{"mandate": "tight", "requestID": "four"}')
	brief "$p"
	holds "a plan above the daily budget is refused" "$p" '.status.reasonCodes == ["MandateDenied"]'
	mandate watched -autonomy manual
	p=$(signed bot waits '{"mandate": "watched", "requestID": "five"}')
	holds "a manual mandate waits for a person" "$p" '.status.phase == "AwaitingApproval"'
	refused "the caller approving it" "forbidden" caller -n agents annotate problem waits physis.kuberoot.dev/approved=true
	admin -n agents annotate problem waits physis.kuberoot.dev/approved=true >/dev/null
	for _ in $(seq 60); do
		[ "$(admin -n agents get problem waits -o jsonpath='{.status.phase}')" != Succeeded ] || break
		sleep 1
	done
	passes "it runs once a person approves" Succeeded admin -n agents get problem waits -o jsonpath='{.status.phase}'
}

check_conformance() {
	step "The project's conformance suite"
	"$PLANE/bin/physis-conformance" -kubeconfig "$work/admin" >"$work/conformance" 2>&1 || true
	sed 's/^/       /' "$work/conformance"
	passes "no Core test fails" " 0 Core failures" cat "$work/conformance"
}

check_pages() {
	step "The handbook and the labs"
	forward physis-handbook-demo 80
	passes "the handbook opens on its first page" "<title>physis" curl -sL "http://127.0.0.1:$port/"
	passes "it has the chapter about Cozystack" "Cozystack" curl -s "http://127.0.0.1:$port/handbook/cozystack.html"
	forward physis-lab-demo 80
	passes "the labs open on their page" "physis labs" curl -sL "http://127.0.0.1:$port/"
	passes "the labs' program has its type" "application/wasm" curl -sI "http://127.0.0.1:$port/labs/lab.wasm"
}

down() {
	tenant_config
	local app
	for app in "${APPS[@]}" physis-workbench; do
		helm_tenant uninstall "$app-demo" --ignore-not-found --wait --timeout 12m
	done
	tenant delete externalartifact,pod,service -l "$MARK"
}

case ${1:-} in
up) up ;;
check)
	connect physis-demo
	check_fleet
	check_outcomes
	check_receipts
	check_mandates
	check_conformance
	check_pages
	;;
down) down ;;
*) echo "usage: sandbox-e2e.sh up|check|down" >&2 && exit 64 ;;
esac
echo
echo "$fails failed"
[ "$fails" -eq 0 ]
