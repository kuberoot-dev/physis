#!/usr/bin/env bash
# prep: hack/demos/live/net-relay.sh prep (starts relay-a and relay-b)
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
if [ "${1:-}" = prep ]; then
  gone relay-a-send
  pod relay-b relay-b "${NODES[2]}" FR EU 0 Always -relay -prekeys
  pod relay-a relay-a "${NODES[1]}" DE EU 6 Always -relay -prekeys
  ready relay-b relay-a; exit 0
fi
B=$(ident relay-b); TO=${B#physis:}
say "Два агента без открытых портов. Каждый публикует только api-relay и предключ, подписанный своим ключом."
show "kubectl get substrate relay-a relay-b -o custom-columns=NAME:.metadata.name,ZONE:.spec.zone,ENDPOINTS:.status.endpoints[*].transport,PREKEY:.status.prekeys[0].id"
say "Получатель B уходит: его под удалён, предключи остались на узле."
show "kubectl -n physis-system delete pod relay-b; kubectl -n physis-system get pods -l substrate=relay-b"
say "A отправляет B 6 МиБ. Письма запечатаны на предключ B и ждут его в API-сервере."
kubectl -n $NS get pod relay-a -o json | python3 -c '
import json,sys; p=json.load(sys.stdin)
p["metadata"]={"name":"relay-a-send","namespace":p["metadata"]["namespace"],"labels":{"app":"physis-stand","substrate":"relay-a"}}
p["spec"]["restartPolicy"]="Never"; p.pop("status",None)
c=p["spec"]["containers"][0]; c["command"]=[x for x in c["command"] if x not in ("-relay",)]+["-send",sys.argv[1]+"/dataset.bin","-send-ttl","30m"]
print(json.dumps(p))' "$B" | kubectl apply -f - >/dev/null
for i in $(seq 1 60); do [ "$(kubectl -n $NS get messages -l physis.kuberoot.dev/to=$TO --no-headers 2>/dev/null | wc -l)" -ge 20 ] && break; sleep 2; done; sleep 5
show "kubectl -n physis-system get messages -l physis.kuberoot.dev/to=$TO -o custom-columns=NAME:.metadata.name,KIND:.spec.kind,PREKEY:.spec.prekey,EXPIRES:.spec.expires --sort-by=.metadata.name | head -5; kubectl -n physis-system get messages -l physis.kuberoot.dev/to=$TO --no-headers | wc -l"
M=$(kubectl -n $NS get messages -l physis.kuberoot.dev/to=$TO -o jsonpath='{.items[0].metadata.name}')
show "kubectl -n physis-system get message $M -o jsonpath='{.spec.payload}' | head -c 96; echo"
say "B возвращается тем же агентом: тот же ключ и те же предключи на узле."
pod relay-b relay-b "${NODES[2]}" FR EU 0 Always -relay -prekeys
ready relay-b
for i in $(seq 1 90); do kubectl -n $NS logs relay-a-send -c agent 2>/dev/null | grep -q -i -E 'delivered|acknowledged' && break; sleep 2; done; sleep 3
show "kubectl -n physis-system logs relay-b -c agent | grep -E 'relay:|bundle' | cut -c21-118 | tail -3"
show "kubectl -n physis-system logs relay-a-send -c agent | grep -i -E 'deliver|acknowledg' | cut -c21-118 | tail -2"
say "B забрал и подтвердил посылку. Ящик для B пуст."
show "kubectl -n physis-system get messages -l physis.kuberoot.dev/to=$TO --no-headers | wc -l"
