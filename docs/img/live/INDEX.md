# Живые записи physis

Записи выполняются внутри builder тенанта `tenant-physis` workshop-кластера.
Исходные `.cast` сохранены в `out/live/` (не в Git). Формат первоначальной записи: 100×30;
девять переснятых сцен — 120×36,
DejaVu Sans Mono (16 px, partition 14 px), monokai. Все команды исполнялись при записи;
старые результаты не воспроизводятся. Энергия и углерод — модельные прогнозы;
экзотические физики эмулируются обычными процессорами.

## ov-problem — запрос результата, выполнение и альтернативы

- Файлы: [ov-problem.gif](ov-problem.gif), [ov-problem.png](ov-problem.png).
- Дата: 2026-12-02, 13:27:39 UTC. Стенд: kuberoot edge p1–p3,
  control plane `kuberoot-ce9e4f`, образ `live-20261202-ca`.
- Полностью живой сюжет: новый Problem, Planned → Running → Succeeded,
  выбранный план и фронт Парето. Команда воспроизведения сценария:
  `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh ov-problem 1.5`.
- GIF: 22,51 с, 535392 байта. PNG: финальный кадр. Кириллица и переходы
  проверены визуально; SHA-256 всех трёх файлов совпал с builder.
- Для цитирования: «G11 решён на adiabatic-fr с качеством 0,98936.
  План выбрал Францию: прогноз 0,002016 Дж и 3,4846·10⁻⁸ г CO₂;
  на фронте Парето также остались pbit-gb и cgra-pl».

Точные команды в кадре (`kubectl` — функция, добавляющая `--context=kuberoot`):

```sh
cat out/live/maxcut-g11-132739.yaml | tail -8
kubectl apply -f out/live/maxcut-g11-132739.yaml; timeout 25 kubectl --context=kuberoot -n demo get problem maxcut-g11-132739 -w -o custom-columns=NAME:.metadata.name,PHASE:.status.phase,SUBSTRATE:.status.claimedBy,QUALITY:.status.result.quality
kubectl -n demo get problem maxcut-g11-132739 -o json | jq '.status.plan | {substrate, physics, zone, start, seconds, joules, gco2, pQuality}'
kubectl -n demo get problem maxcut-g11-132739 -o json | jq -r '.status.pareto[] | [.substrate, .physics, .zone, (.seconds|tostring), (.joules|tostring), (.gco2|tostring)] | @tsv' | column -t | head -8
```

Применённый `spec`:

```yaml
class: maxcut
instance: {gset: G11}
quality: 0.97
confidence: 0.9
deadlineSeconds: 600
policy: min-carbon
zones: [DE, FR, PL, GB]
```

## ov-quality — три цели качества

- Файлы: [ov-quality.gif](ov-quality.gif), [ov-quality.png](ov-quality.png).
- Дата: 2026-12-02T13:34:20+00:00. Стенд: kuberoot edge p1–p3, образ `live-20261202-ca`.
- Полностью живой сюжет: три новых dry-run Problem и их планы. Вычисление не запускалось, как и в исходном demo.sh.
- GIF: 23.51 с, 128120 байт. PNG — финальный кадр.
- Для цитирования: «Для тех же 1797 цифр цели 0,95 / 0,99 / 1,0 выбрали hdc / pim-dram / cgra. Прогноз энергии: 1,96·10⁻⁷ / 6,35·10⁻⁵ / 0,005891 Дж.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh ov-quality 0.7`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/ov-quality.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
kubectl -n demo get problem classify-q095-133420 -o yaml | sed -n '/^spec:/,/^status:/p' | grep -v status:
kubectl -n demo get problems -o custom-columns=PROBLEM:.metadata.name,TARGET:.spec.quality,PHASE:.status.phase,PHYSICS:.status.plan.physics,ALGORITHM:.status.plan.algorithm,JOULES:.status.plan.joules | grep -E 'PROBLEM|classify-.*-133420'
```

## ov-receipt — квитанция и проверка подписи

- Файлы: [ov-receipt.gif](ov-receipt.gif), [ov-receipt.png](ov-receipt.png).
- Дата: 2026-12-02T13:36:45+00:00. Стенд: kuberoot edge p1–p3, образ `live-20261202-ca`.
- Полностью живой сюжет: чтение квитанции из API, offline verify с явным ключом, изменение копии и повторная проверка с отказом.
- GIF: 38.29 с, 356049 байт. PNG — финальный кадр.
- Для цитирования: «Подпись квитанции G11 проверяется опубликованным ключом adiabatic-fr. После изменения deviceJoules с 0,00168 на 0,001 проверяющий отвечает bad signature.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh ov-receipt 1`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/ov-receipt.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
kubectl -n demo get problem maxcut-g11-132739 -o custom-columns=PHASE:.status.phase,SUBSTRATE:.status.claimedBy,RECEIPT:.status.result.receipt
kubectl -n demo get receipt maxcut-g11-132739-adiabatic-fr-1 -o json | jq '.spec | {problem, substrate, seq, quality, deviceJoules, gco2, key: .key[0:16], signature: .signature[0:24]}'
kubectl -n demo get receipt maxcut-g11-132739-adiabatic-fr-1 -o json > out/live/receipt.json; KEY=$(kubectl get substrate adiabatic-fr -o jsonpath='{.status.publicKey}'); echo $KEY
physis-submit verify -receipt out/live/receipt.json -key $KEY
jq '.spec.deviceJoules = 0.001' out/live/receipt.json > out/live/receipt-tampered.json
physis-submit verify -receipt out/live/receipt-tampered.json -key $KEY
```

## ov-deferred — отложенный старт в чистое окно

- Файлы: [ov-deferred.gif](ov-deferred.gif), [ov-deferred.png](ov-deferred.png).
- Дата: 2026-12-02T13:38:21+00:00. Стенд: kuberoot edge p1–p3, образ `live-20261202-ca`.
- Полностью живой сюжет: две новые одинаковые задачи с дедлайнами 600 и 86400 секунд, текущие часы и выбранные времена старта/CI.
- GIF: 27.57 с, 116963 байт. PNG — финальный кадр.
- Для цитирования: «При времени записи 2 декабря 13:38 UTC суточный дедлайн позволил выбрать 3 декабря 11:00 UTC. Прогноз CI для Германии уменьшился с 341,89 до 339,61 г CO₂/кВт·ч; оба плана — dry-run.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh ov-deferred 0.8`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/ov-deferred.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
kubectl -n demo get problem later-133821 -o jsonpath='{.spec}' | jq -c '{deadlineSeconds, deferrable, policy, zones}'
date -u +%FT%TZ
kubectl -n demo get problems -o custom-columns=PROBLEM:.metadata.name,START:.status.plan.start,CI:.status.plan.ci,GCO2:.status.plan.gco2 | grep -E 'PROBLEM|133821' | grep -E 'PROBLEM|now-|later-'
```

## ov-refusal — пересъёмка

- Файлы: [ov-refusal.gif](ov-refusal.gif), [ov-refusal.png](ov-refusal.png).
- Дата: 2026-12-02T15:49:04+00:00. Живая запись внутри builder tenant-physis, edge p1–p3, образ `retake-20261202`.
- Живой отказ: phase=Rejected, claimedBy="none", QualityUnreachable, квитанций 0. Причины приведены целыми строками.
- PNG проверен визуально: кириллица читается, команды раскрыты, предупреждений нет.
- Терминал 120×36, DejaVu Sans Mono 16 px, monokai. GIF 21.57 с, 133712 байт.
- Сценарий: [код](../../../hack/demos/live/ov-refusal.sh).

Точные команды в кадре:

```sh
kubectl --context=kuberoot -n demo get problem impossible-154905 -o jsonpath='{.spec}' | jq -M -c .
kubectl --context=kuberoot -n demo get problem impossible-154905 -o json | jq -M \
  '{phase: .status.phase,
 claimedBy: (.status.claimedBy // "none"), reasonCodes: .status.reasonCodes}'
kubectl --context=kuberoot -n demo get problem impossible-154905 -o \
  jsonpath='{range .status.reasons[*]}{@}{"\n"}{end}' | head -4 | fold -s -w 98
kubectl --context=kuberoot -n demo get receipts -o custom-columns=RECEIPT:.metadata.name,PROBLEM:.spec.problem | \
  grep -c impossible-154905
```

## ov-mcp — MCP, пробный план и идемпотентность

- Файлы: [ov-mcp.gif](ov-mcp.gif), [ov-mcp.png](ov-mcp.png).
- Дата: 2026-12-02T13:41:43+00:00. Стенд: kuberoot edge p1–p3, образ `live-20261202-ca`.
- Полностью живой сюжет: tools/list, plan, submit, повтор с тем же requestID, проверка единственного Problem и отказ.
- GIF: 40.32 с, 1101368 байт. PNG — финальный кадр.
- Для цитирования: «MCP предложил pim-dram-fr для классификации 0,99. Повтор submit с requestID demo-134143 вернул тот же req-f763ca1784e4e32392e2 с existing=true и Succeeded; невозможный G22 получил QualityUnreachable.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh ov-mcp 1.5`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/ov-mcp.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
mcp tools/list '{}' | jq -r '.result.tools[].name'
call plan '{"class":"classify","instance":{"digits":{"size":1797,"offset":0}},"quality":0.99,"confidence":0.9,"deadlineSeconds":120,"policy":"min-energy"}' 12 '.result.structuredContent | {phase, plan: (.plan | {substrate, physics, algorithm, joules})}'
call submit '{"requestID":"demo-134143","class":"maxcut","instance":{"gset":"G11"},"quality":0.97,"confidence":0.9,"deadlineSeconds":300,"policy":"min-carbon"}' 3 '.result.structuredContent | {name, phase, existing}'
call submit '{"requestID":"demo-134143","class":"maxcut","instance":{"gset":"G11"},"quality":0.97,"confidence":0.9,"deadlineSeconds":300,"policy":"min-carbon"}' 3 '.result.structuredContent | {name, phase, existing}'
kubectl -n mcp-demo get problems -o custom-columns=NAME:.metadata.name,REQUEST:.spec.requestID,PHASE:.status.phase | grep -E 'NAME|demo-134143'
call plan '{"class":"maxcut","instance":{"gset":"G22"},"quality":1.0,"confidence":0.999,"deadlineSeconds":1,"policy":"fastest"}' 12 '.result.structuredContent | {phase, reasonCodes}'
```

## ov-conformance — пересъёмка

- Файлы: [ov-conformance.gif](ov-conformance.gif), [ov-conformance.png](ov-conformance.png).
- Дата: 2026-12-02T15:49:47+00:00. Живая запись внутри builder tenant-physis, edge p1–p3, образ `retake-20261202`.
- Все 17 проверок выполнены на живом edge: 17/17 passed, 0 Core failures. stderr сохранён отдельно; описания перенесены без обрезки.
- PNG проверен визуально: кириллица читается, команды раскрыты, предупреждений нет.
- Терминал 120×36, DejaVu Sans Mono 16 px, monokai. GIF 30.08 с, 117979 байт.
- Сценарий: [код](../../../hack/demos/live/ov-conformance.sh).

Точные команды в кадре:

```sh
physis-conformance -kubeconfig $KUBECONFIG -report out/live/conformance-edge.json \
  2>out/live/conformance-stderr.log | fold -s -w 98
```

## ov-hierarchy — пересъёмка

- Файлы: [ov-hierarchy.gif](ov-hierarchy.gif), [ov-hierarchy.png](ov-hierarchy.png).
- Дата: 2026-12-02T15:53:53+00:00. Живая запись внутри builder tenant-physis, edge p1–p3, образ `retake-20261202`.
- Живые global/site планировщики и Lease. Полная команда kubectl scale останавливает sched-global; затем de-1…de-4 планирует site:DE, все четыре Succeeded. Шесть смешанных задач до остановки также Succeeded.
- PNG проверен визуально: кириллица читается, команды раскрыты, предупреждений нет.
- Терминал 120×36, DejaVu Sans Mono 16 px, monokai. GIF 20.15 с, 346339 байт.
- Сценарий: [код](../../../hack/demos/live/ov-hierarchy.sh).

Точные команды в кадре:

```sh
kubectl --context=kuberoot -n physis-system get deploy sched-global sched-site-de sched-site-fr; kubectl \
  --context=kuberoot -n physis-system get leases -o custom-columns=LEVEL:.metadata.name,RENEWED:.spec.renewTime | \
  grep -E 'LEVEL|physis'
kubectl --context=kuberoot -n hier-155353 get problems -o \
  custom-columns=PROBLEM:.metadata.name,BY:.status.plannedBy,ZONE:.status.plan.zone,PHASE:.status.phase
kubectl --context=kuberoot -n physis-system scale deploy sched-global --replicas=0
kubectl --context=kuberoot -n hier-155353 get problems -o \
  custom-columns=PROBLEM:.metadata.name,BY:.status.plannedBy,ZONE:.status.plan.zone,PHASE:.status.phase | grep -E \
  'PROBLEM|de-'
```

## net-identity — пересъёмка

- Файлы: [net-identity.gif](net-identity.gif), [net-identity.png](net-identity.png).
- Дата: 2026-12-02T15:51:22+00:00. Живая запись внутри builder tenant-physis, edge p1–p3, образ `retake-20261202`.
- Живая передача 3145728 байт между разными узлами по HTTPS. Держатель B (DE/EU) отказал агенту C (GB/UK): identity: refused by policy, the data allows [EU]. Зоны и юрисдикции — свойства модели; физически VM в Helsinki.
- PNG проверен визуально: кириллица читается, команды раскрыты, предупреждений нет.
- Терминал 120×36, DejaVu Sans Mono 16 px, monokai. GIF 26.66 с, 273009 байт.
- Сценарий: [код](../../../hack/demos/live/net-identity.sh).

Точные команды в кадре:

```sh
kubectl --context=kuberoot get substrate id-b-de -o \
  custom-columns=NAME:.metadata.name,ZONE:.spec.zone,JURISDICTION:.spec.jurisdiction,KEY:.status.publicKey
physis-identity-addr $(kubectl --context=kuberoot get substrate id-b-de -o jsonpath='{.status.publicKey}')
kubectl --context=kuberoot get substrate id-b-de -o json | jq -M -c '.status.endpoints[]'
kubectl --context=kuberoot -n physis-system get pods id-b-de id-a-fr-fetch id-c-gb -o \
  custom-columns=POD:.metadata.name,NODE:.spec.nodeName,IP:.status.podIP
kubectl --context=kuberoot -n physis-system logs id-a-fr-fetch -c agent | grep -E 'fetched|fetch:' | sed \
  's/^....................//' | fold -s -w 98
kubectl --context=kuberoot -n physis-system logs id-c-gb-fetch -c agent | grep -E 'refused|fetch' | sed \
  's/^....................//' | fold -s -w 98
```

## net-relay — запечатанный ящик и возвращение получателя

- Файлы: [net-relay.gif](net-relay.gif), [net-relay.png](net-relay.png).
- Дата: 2026-12-02T14:07:13+00:00. Стенд: kuberoot edge p1–p3, образ `live-20261202-ca`.
- Полностью живой сюжет: оба endpoint только api-relay, реальные предключи, удаление B, отправка 6 МиБ, очередь и sealed payload, возврат B и подтверждение.
- GIF: 38.28 с, 1363830 байт. PNG — финальный кадр.
- Для цитирования: «При удалённом relay-b в API ожидали 24 bundle-сообщения, запечатанные на его предключ. После возвращения B получил 6291456 байт, A увидел acknowledged dataset.bin, а ящик B опустел до 0.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh net-relay 1.5`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/net-relay.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
kubectl get substrate relay-a relay-b -o custom-columns=NAME:.metadata.name,ZONE:.spec.zone,ENDPOINTS:.status.endpoints[*].transport,PREKEY:.status.prekeys[0].id
kubectl -n physis-system delete pod relay-b; kubectl -n physis-system get pods -l substrate=relay-b
kubectl -n physis-system get messages -l physis.kuberoot.dev/to=alxd4layawf57jwnyivtl6dzufjdbyp45qtpqsktc2euoygvwfz32wa -o custom-columns=NAME:.metadata.name,KIND:.spec.kind,PREKEY:.spec.prekey,EXPIRES:.spec.expires --sort-by=.metadata.name | head -5; kubectl -n physis-system get messages -l physis.kuberoot.dev/to=alxd4layawf57jwnyivtl6dzufjdbyp45qtpqsktc2euoygvwfz32wa --no-headers | wc -l
kubectl -n physis-system get message m-0b50c9f0120d89d7a6b87a2f4b8ee1ec -o jsonpath='{.spec.payload}' | head -c 96; echo
kubectl -n physis-system logs relay-b -c agent | grep -E 'relay:|bundle' | cut -c21-118 | tail -3
kubectl -n physis-system logs relay-a-send -c agent | grep -i -E 'deliver|acknowledg' | cut -c21-118 | tail -2
kubectl -n physis-system get messages -l physis.kuberoot.dev/to=alxd4layawf57jwnyivtl6dzufjdbyp45qtpqsktc2euoygvwfz32wa --no-headers | wc -l
```

## net-move — перенос по идентичности после удаления держателя

- Файлы: [net-move.gif](net-move.gif), [net-move.png](net-move.png).
- Дата: 2026-12-02T14:11:46+00:00. Стенд: kuberoot edge p1–p3, образ `live-20261202-ca`.
- Полностью живой сюжет: новый spec.data, шаг move, удаление holder во время переноса, возврат с тем же ключом, завершение и квитанция. Исходная модель Link предсказала 0,225 с и существенно недооценила реальный перенос с отказом; прогноз и измеренное время показаны без исправления. Длинное ожидание watch сокращено рендером.
- GIF: 33.23 с, 1038722 байт. PNG — финальный кадр.
- Для цитирования: «256 МиБ перевезены mv-h → cpu-fr по de-fr. Endpoint держателя сменился с 10.200.0.21:7443 на 10.200.0.22:7443; квитанция фиксирует retries=1, via=https и 119,61 с.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh net-move 1.5`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/net-move.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
kubectl apply -f out/live/big-141146.yaml; kubectl -n net-move get problem big-141146 -o json | jq '.spec.data | {digest: .digest[0:23], bytes, holder: .holder[0:26]}'
kubectl -n net-move get problem big-141146 -o json | jq '.status.plan | {substrate, zone, move: (.move | {fromSubstrate, toSubstrate, link, seconds, joules})}'
kubectl get substrate mv-h -o jsonpath='{.status.endpoints[0].address}{"\n"}'; kubectl -n physis-system delete pod mv-h --wait=true
kubectl get substrate mv-h -o jsonpath='{.status.endpoints[0].address}{"\n"}'
timeout 300 kubectl --context=kuberoot -n net-move get problem big-141146 -w -o custom-columns=NAME:.metadata.name,PHASE:.status.phase,SUBSTRATE:.status.claimedBy | awk '{print} /Succeeded|Failed/ {exit}'
kubectl -n net-move get receipt big-141146-cpu-fr-92 -o json | jq '.spec | {substrate, dataDigest: .dataDigest[0:23], move}'
```

## ov-partition — пересъёмка

- Файлы: [ov-partition.gif](ov-partition.gif), [ov-partition.png](ov-partition.png).
- Дата: 2026-12-02T16:01:19+00:00. Живая запись внутри builder tenant-physis, edge p1–p3, образ `retake-20261202`.
- Живой link down/up worker kuberoot-f01457: 16:02:20–16:03:21 UTC. Полные kubectl/jq считают claimedBy по подложкам узлов: в итоге cut_node=32, other_nodes=29, всего 61 Succeeded. Невзятые p26…p31 перепланированы на cpu-de. slow-batch завершилась внутри разрыва (16:02:53.085515027), квитанция опубликована после возврата сети (16:03:21).
- PNG проверен визуально: кириллица читается, команды раскрыты, предупреждений нет.
- Терминал 120×36, DejaVu Sans Mono 14 px, 32 цвета, 5 fps, monokai. GIF 40.86 с, 1185652 байт.
- Сценарий: [код](../../../hack/demos/live/ov-partition.sh).

Точные команды в кадре:

```sh
kubectl --context=kuberoot -n physis-system get pods -l app=physis-scheduler -o \
  custom-columns=POD:.metadata.name,NODE:.spec.nodeName
kubectl --context=kuberoot -n partition-160119 get problems -o json | jq -M --arg re \
  '^(analog-imc-fr|cgra-pl|cpu-fr|dataflow-pl|ising-digital-pl|organoid-fr|pbit-gb)$' \
  '
  [.items[].status.claimedBy // empty] |
  {cut_node: map(select(test($re))) |
  length,
   other_nodes: map(select(test($re) |
  not)) |
  length}'
kubectl --context=kuberoot -n partition-160119 get problem slow-batch -o \
  custom-columns=PHASE:.status.phase,CLAIMED:.status.claimedBy,AT:.status.claimedAt,SECONDS:.status.plan.seconds
kubectl --context=kuberoot get node kuberoot-f01457 --no-headers | awk '{print $1, $2}'
kubectl --context=kuberoot -n partition-160119 get problems -o json | jq -M --arg re \
  '^(analog-imc-fr|cgra-pl|cpu-fr|dataflow-pl|ising-digital-pl|organoid-fr|pbit-gb)$' \
  '
  [.items[].status.claimedBy // empty] |
  {cut_node: map(select(test($re))) |
  length,
   other_nodes: map(select(test($re) |
  not)) |
  length}'
kubectl --context=kuberoot -n partition-160119 get problems -o json | jq -M --arg re \
  '^(analog-imc-fr|cgra-pl|cpu-fr|dataflow-pl|ising-digital-pl|organoid-fr|pbit-gb)$' \
  '
  [.items[].status.claimedBy // empty] |
  {cut_node: map(select(test($re))) | length,
   other_nodes: map(select(test($re) | not)) | length}'
kubectl --context=kuberoot -n partition-160119 get problems -o json | jq -M --arg re \
  '^(analog-imc-fr|cgra-pl|cpu-fr|dataflow-pl|ising-digital-pl|organoid-fr|pbit-gb)$' \
  '
  [.items[].status.claimedBy // empty] |
  {cut_node: map(select(test($re))) | length,
   other_nodes: map(select(test($re) | not)) | length}'
kubectl --context=kuberoot -n partition-160119 get problems --no-headers | awk '{print $2}' | sort | uniq -c
kubectl --context=kuberoot -n partition-160119 get problems -o json | jq -M -r \
  '.items[] |
  select((.status.replans // 0)>0) |
  [.metadata.name,.status.claimedBy,.status.replans,.status.phase] |
  @tsv' \
  | head -6
kubectl --context=kuberoot -n kube-system logs cut-1796227279
kubectl --context=kuberoot -n partition-160119 get receipt slow-batch-organoid-fr-3 -o json | jq -M \
  '{problem: .spec.problem, finished: .spec.finished, reported: .metadata.creationTimestamp}'
```

## net-transports — QUIC, TCP и отказ UDP

- Файлы: [net-transports.gif](net-transports.gif), [net-transports.png](net-transports.png).
- Дата: 2026-12-02T14:33:16+00:00. Стенд: kuberoot edge p1–p3, образ `live-20261202-ca`.
- Живая передача и реальный сетевой отказ. Частично: Homa и MPTCP недоступны в ядре этого стенда, что показано сообщениями запуска; эти транспорты не выдаются за работающие.
- GIF: 31.68 с, 255355 байт. PNG — финальный кадр.
- Для цитирования: «FR получил 33554432 байта через QUIC, DE — через HTTPS/TCP. После DROP UDP новый FR-получатель дождался таймаута QUIC и получил тот же объект через HTTPS; счётчик DROP — 12 пакетов.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh net-transports 1.5`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/net-transports.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
kubectl -n physis-system logs tr-h -c agent | grep -E 'transport|homa|multipath|mptcp' | cut -c21-118 | head -4
kubectl get substrate tr-h -o json | jq -c '.status.endpoints[] | {transport, address}'
kubectl -n physis-system logs tr-fr-143316 -c agent | grep fetched | cut -c21-260 | fold -w 98
kubectl -n physis-system logs tr-de-143316 -c agent | grep fetched | cut -c21-260 | fold -w 98
kubectl -n physis-system exec tr-h -c blocker -- iptables -I INPUT -p udp --dport 7443 -j DROP
kubectl -n physis-system logs tr-fr2-143316 -c agent | grep -E 'fetch' | cut -c21-260 | fold -w 98
kubectl -n physis-system exec tr-h -c blocker -- iptables -L INPUT -n -v | head -3 | cut -c1-98
```

## net-signed — мандат, подпись и проверка квитанции

- Файлы: [net-signed.gif](net-signed.gif), [net-signed.png](net-signed.png).
- Дата: 2026-12-02T14:58:54+00:00. Стенд: kuberoot edge p1–p3, образ `live-20261202-ca`.
- Полностью живая сцена. На время включён require-signed, затем восстановлена исходная команда scheduler. JurisdictionNotAllowed у успешной задачи относится к отсеянным альтернативам; Warning unknown field status сохранён в кадре. Проверка без -key подтверждает подпись вложенным ключом, но сама по себе не устанавливает доверие к нему.
- GIF: 40.14 с, 699567 байт. PNG — финальный кадр.
- Для цитирования: «Подписанная ботом задача завершилась; остальные получили SignerNotDelegated, SignatureInvalid и SignatureMissing. Квитанция содержит workload, submitter и mandateID; офлайн-проверка сообщает signature verifies.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh net-signed 1.3`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/net-signed.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
physis-submit mandate -key out/live/edge/signed/person.key -principal stand-person -namespace net-signed -name stand-person -delegate physis:ehmld2vjx6la4c3xlwcm4oz3hnfijrvbrtgdepuujenon5ot3656wdi=planner-bot -kubeconfig $KUBECONFIG | cut -c1-98
physis-submit sign -key out/live/edge/signed/bot.key -f out/live/edge/signed/signed-145854.json -kubeconfig $KUBECONFIG | cut -c1-98
kubectl apply -f out/live/edge/signed/unsigned-145854.json
physis-submit sign -key out/live/edge/signed/stranger.key -f out/live/edge/signed/stranger-145854.json -kubeconfig $KUBECONFIG | cut -c1-98
jq '.spec.quality = 0.5' out/live/edge/signed/tampered-145854.signed.json | kubectl apply -f -
kubectl -n net-signed get problems -o custom-columns=NAME:.metadata.name,PHASE:.status.phase,CODES:.status.reasonCodes | grep -E 'NAME|-145854'
kubectl -n net-signed get receipt signed-145854-cpu-fr-125 -o json > out/live/edge/signed/receipt-145854.json; jq -r '.spec | .workload, .submitter, .mandateID' out/live/edge/signed/receipt-145854.json | cut -c1-98
physis-submit verify -receipt out/live/edge/signed/receipt-145854.json | fold -w 98
```

## net-mailbox-policy — пересъёмка

- Файлы: [net-mailbox-policy.gif](net-mailbox-policy.gif), [net-mailbox-policy.png](net-mailbox-policy.png).
- Дата: 2026-12-02T15:55:04+00:00. Живая запись внутри builder tenant-physis, edge p1–p3, образ `retake-20261202`.
- В кадре cat полного Message manifest и полные kubectl --as=system:serviceaccount:physis-system:… команды. Свой sender принят; forged sender и чужое удаление отклонены admission policy; чужой substrate/status отклонён RBAC; получатель удалил письмо. Синтетические payload/signature проверяют допуск API, не криптографическую доставку. GIF оптимизирован до 64 цветов.
- PNG проверен визуально: кириллица читается, команды раскрыты, предупреждений нет.
- Терминал 120×36, DejaVu Sans Mono 16 px, monokai. GIF 27.98 с, 1056419 байт.
- Сценарий: [код](../../../hack/demos/live/net-mailbox-policy.sh).

Точные команды в кадре:

```sh
kubectl --context=kuberoot get validatingadmissionpolicies
cat out/live/mailbox-message.yaml
kubectl --context=kuberoot --as=system:serviceaccount:physis-system:physis-agent-cpu-fr create -f \
  out/live/mailbox-message.yaml
sed 's/m-fr-to-de-155504/m-forged-155504/' out/live/mailbox-message.yaml | kubectl --context=kuberoot \
  --as=system:serviceaccount:physis-system:physis-agent-cpu-pl create -f - 2>&1 | fold -s -w 98
kubectl --context=kuberoot --as=system:serviceaccount:physis-system:physis-agent-cpu-pl -n physis-system delete \
  message m-fr-to-de-155504 2>&1 | fold -s -w 98
kubectl --context=kuberoot --as=system:serviceaccount:physis-system:physis-agent-cpu-pl patch substrate cpu-fr \
  --subresource=status --type merge -p '{"status":{"boxKey":"00"}}' 2>&1 | fold -s -w 98
kubectl --context=kuberoot --as=system:serviceaccount:physis-system:physis-agent-cpu-de -n physis-system delete \
  message m-fr-to-de-155504
```

## net-attest — живые задержки и географические ограничения

- Файлы: [net-attest.gif](net-attest.gif), [net-attest.png](net-attest.png).
- Дата: 2026-12-02T15:09:46+00:00. Стенд: kuberoot edge p1–p3, образ `live-20261202-ca`.
- Полностью живые RTT, Attestation и пересчёт вердиктов. Оба якоря в одном дата-центре; координаты являются подписанным заявлением оператора, не GPS. Физики/зоны агентов моделируются, измерения сети реальные.
- GIF: 27.78 с, 225048 байт. PNG — финальный кадр.
- Для цитирования: «loc-live-de получил Refuted, loc-live-fi — Inconclusive. Радиусы ограничивающих дисков: DE 91/55 км, FI 40/76 км; заявленные координаты якорей 60.29,24.99 с погрешностью 20 км.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh net-attest 1.3`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/net-attest.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
kubectl -n physis-system get pods -l app=physis-locate-stand -o custom-columns=POD:.metadata.name,NODE:.spec.nodeName,IP:.status.podIP
kubectl -n physis-system get configmap anchors -o json | jq -r '.data[] | fromjson | [.name,.lat,.lon,.uncertaintyKm] | @tsv'
kubectl -n physis-system logs loc-live-ws2 -c agent --since=2m | grep 'answered in' | tail -4 | cut -c21-118
kubectl get attestations loc-live-fi loc-live-de
physis-locate check -kubeconfig $KUBECONFIG -zones hack/attestation-zones-fi-ee.geojson | sed -n '/^loc-live-/,+3p'
```

## ov-dra — пересъёмка

- Файлы: [ov-dra.gif](ov-dra.gif), [ov-dra.png](ov-dra.png).
- Дата: 2026-12-02T15:54:42+00:00. Живая запись внутри builder tenant-physis, edge p1–p3, образ `retake-20261202`.
- Живой ResourceSlice → bridge → агент с -adopt. В кадре INFO adopted substrate dra-rack-7-cpu0 published by dra:cpu.example.com/rack-7/cpu0; keeping its spec. Задача via-dra-155442 завершена именно dra-rack-7-cpu0, quality=0.9858156028368794. ResourceSlice — стендовый fixture, не аппаратный DRA-драйвер; activePowerW=9 имеет ref:dra, opsPerSecond — assumption.
- PNG проверен визуально: кириллица читается, команды раскрыты, предупреждений нет.
- Терминал 120×36, DejaVu Sans Mono 16 px, monokai. GIF 25.25 с, 435332 байт.
- Сценарий: [код](../../../hack/demos/live/ov-dra.sh).

Точные команды в кадре:

```sh
kubectl --context=kuberoot apply -f out/live/rack-cpu.yaml; kubectl --context=kuberoot get resourceslice rack-cpu \
  -o json | jq -M \
  '.spec.devices[0].attributes |
 with_entries(.key |= sub("physis.kuberoot.dev/";"")) | map_values(.string)'
physis-dra-bridge -kubeconfig $KUBECONFIG -once 2>&1 | sed 's/^....................//' | fold -s -w 98
kubectl --context=kuberoot get substrate dra-rack-7-cpu0 -o \
  jsonpath='{range .spec.model[*]}{.name}={.value}  {.source}{"\n"}{end}'
kubectl --context=kuberoot -n physis-system logs dra-rack-7-cpu0 -c agent | grep 'INFO adopted substrate' | sed \
  's/^....................//' | fold -s -w 98
kubectl --context=kuberoot -n dra-demo get problem via-dra-155442 -o \
  custom-columns=PHASE:.status.phase,SUBSTRATE:.status.claimedBy,QUALITY:.status.result.quality
```

## ov-wasi — пересъёмка

- Файлы: [ov-wasi.gif](ov-wasi.gif), [ov-wasi.png](ov-wasi.png).
- Дата: 2026-12-02T15:53:28+00:00. Живая запись внутри builder tenant-physis, edge p1–p3, образ `retake-20261202`.
- Живой wasmtime 51.0.0, GOOS=wasip1. Новый ключ создан device core в свежем каталоге /work/physis-wasi-retake/device-state; INFO generated substrate key inside WASI sandbox содержит SHA256 публичного ключа. Три задачи Succeeded; квитанция sandboxed-1-155328 проверена: signature verifies. Доступны только /state и /data; CH — модельная юрисдикция. Старый каталог состояния сохранён.
- PNG проверен визуально: кириллица читается, команды раскрыты, предупреждений нет.
- Терминал 120×36, DejaVu Sans Mono 16 px, monokai. GIF 23.97 с, 175569 байт.
- Сценарий: [код](../../../hack/demos/live/ov-wasi.sh).

Точные команды в кадре:

```sh
ps -eo args | grep '^/work/bin/wasmtime' | sed 's#/work/physis-wasi-retake/##g' | fold -s -w 98
grep -m1 'generated substrate key' /work/physis-wasi-retake/agent.log | fold -s -w 98
kubectl --context=kuberoot get substrate wasi-cpu-ch -o \
  custom-columns=NAME:.metadata.name,JURISDICTION:.spec.jurisdiction,KEY:.status.publicKey
kubectl --context=kuberoot -n demo get problems -o \
  custom-columns=NAME:.metadata.name,PHASE:.status.phase,Q:.status.result.quality | grep -E \
  'PROBLEM|sandboxed-.*-155328'
kubectl --context=kuberoot -n demo get receipt sandboxed-1-155328-wasi-cpu-ch-2 -o json > \
  out/live/receipt-wasi.json; physis-submit verify -receipt out/live/receipt-wasi.json -key $(kubectl \
  --context=kuberoot get substrate wasi-cpu-ch -o jsonpath='{.status.publicKey}')
```

## net-spiffe — SVID, go-spiffe и проверка имени

- Файлы: [net-spiffe.gif](net-spiffe.gif), [net-spiffe.png](net-spiffe.png).
- Дата: 2026-12-02T15:14:47+00:00. Стенд: kuberoot edge p1–p3, образ `live-20261202-ca`.
- Полностью живые CA, Workload API и mTLS-передача. Сокет 0600 принадлежит UID 0 текущего образа, клиент запущен тем же UID; это показано stat. Первоначальный отказ not entitled перед выпуском сертификата сохранён в выводе CA.
- GIF: 33.97 с, 176892 байт. PNG — финальный кадр.
- Для цитирования: «go-spiffe прочитал SVID с notAfter 2026-12-02T16:06:11Z. Mesh-клиент получил 200 OK и 4194304 байта; при другом ожидаемом SPIFFE ID — unexpected ID.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh net-spiffe 1.3`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/net-spiffe.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
kubectl -n physis-system get cm physis-trust-bundle -o jsonpath='trust domain {.data.trust-domain}, issuer {.data.issuer-identity}{"\n"}' | cut -c1-98
kubectl -n physis-system logs deploy/physis-ca | grep -E 'bfw23ibxtmsxfcepcrp3vg5gwv5ni7flwpxgdz3yezwdl3y42naieza' | cut -c21-118 | tail -2
kubectl -n physis-system exec svid-a -c agent -- stat -c 'socket owner=%u mode=%a' /state/workload.sock
kubectl -n physis-system logs svid-probe-1-151448 | grep -o -E '^svid [^ ]+|notAfter [^ ]+' | cut -c1-98
kubectl -n physis-system logs svid-probe-3-151448 | grep -E '200 OK|sha256' | fold -w 98
kubectl -n physis-system logs svid-probe-4-151448 | grep -o 'unexpected ID.*' | cut -c1-98
```

## net-windows — два окна связи и NoContact

- Файлы: [net-windows.gif](net-windows.gif), [net-windows.png](net-windows.png).
- Дата: 2026-12-02T15:14:25+00:00. Стенд: kuberoot edge p1–p3, образ `live-20261202-ca`.
- Полностью живая передача с остановкой по окну. Скорость Link 5 МиБ/с — явно показанное допущение модели; фактически активная передача заняла 34.7586 с. Окна 10 и 30 с, разрыв задаётся spec.disrupted, физический кабель не отключался. Исходный fr-pl восстановлен после записи.
- GIF: 34.97 с, 842460 байт. PNG — финальный кадр.
- Для цитирования: «План использовал окна 15:15:05–15:15:15 и 15:15:45–15:16:15 UTC. Агент сообщил window closed … continuing in the next, перенёс 67108864 байта и завершил задачу; после disruption новый запрос получил NoContact.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh net-windows 1.5`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/net-windows.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
kubectl get link live-fr-pl -o json | jq '{bytesPerSecond:.spec.bytesPerSecond, source:.spec.source}'
kubectl patch link live-fr-pl --type merge -p '{"spec":{"windows":[{"start":"2026-12-02T15:15:05Z","end":"2026-12-02T15:15:15Z"},{"start":"2026-12-02T15:15:45Z","end":"2026-12-02T15:16:15Z"}]}}'; kubectl get link live-fr-pl -o json | jq -c '.spec.windows'
kubectl -n net-move get problem win-151425 -o jsonpath='{.status.plan.move.note}{"\n"}' | fold -w 98
kubectl -n physis-system logs deploy/agent-cpu-fr -c agent --since-time=2026-12-02T15:15:05Z | grep -E 'win-151425.*moved|move:.*window' | cut -c21-160 | fold -w 98 | head -8
kubectl -n net-move get problem win-151425 -o custom-columns=PHASE:.status.phase,SUBSTRATE:.status.claimedBy,MOVED:.status.result.moveBytes,SECONDS:.status.result.moveSeconds
kubectl patch link live-fr-pl --type merge -p '{"spec":{"windows":null,"disrupted":{"since":"2026-12-02T15:16:16Z","reason":"stand: fibre cut"}}}'
kubectl -n net-move get problem cut-151425 -o json | jq -r '.status.phase, (.status.reasonCodes|join(" ")), (.status.reasons[] | select(test("live-fr-pl")))' | fold -w 98
```

## ov-substrates — двадцать подложек без Node и pods

- Файлы: [ov-substrates.gif](ov-substrates.gif), [ov-substrates.png](ov-substrates.png).
- Дата: 2026-12-02T15:19:57+00:00. Стенд: containerless kuberoot px1, `media-physis.img`, API 10.244.21.61:6443, бинарники текущей live-сборки.
- Полностью живой API containerless-дистрибутива; экзотические физики эмулируются CPU, географические зоны — свойства модели.
- GIF: 22.43 с, 68946 байт. PNG — финальный кадр.
- Для цитирования: «kubectl get nodes и get pods -A возвращают No resources found. При этом доступны 20 подложек с физиками, зонами DE/FR/PL/GB, юрисдикциями EU/UK и операторами.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh ov-substrates 0.8`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/ov-substrates.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
kubectl get nodes
kubectl get pods -A
kubectl get substrates -o custom-columns=NAME:.metadata.name,PHYSICS:.spec.physics,ZONE:.spec.zone,JURISDICTION:.spec.jurisdiction,OPERATOR:.spec.operator
```

## ov-containerless — службы ОС и вычисление без контейнеров

- Файлы: [ov-containerless.gif](ov-containerless.gif), [ov-containerless.png](ov-containerless.png).
- Дата: 2026-12-02T15:20:16+00:00. Стенд: containerless kuberoot px1, `media-physis.img`, node API 10.244.21.61:50000.
- Полностью живой containerless-дистрибутив: собственный node API, Kubernetes API без kubelet/runtime, исполнение Problem службами ОС. Экзотические физики эмулируются.
- GIF: 24.82 с, 470725 байт. PNG — финальный кадр.
- Для цитирования: «Node и pods отсутствуют, 20 агентов работают как NodeService. G11 no-containers-1520 решён adiabatic-fr с quality=0.9858156028368794, создана квитанция.».
- Сценарий: `LIVE_BIN=/work/live-built/usr/local/bin hack/demos/live/rec.sh ov-containerless 1.3`.
  Полный код, включая подготовительные команды: [сценарий](../../../hack/demos/live/ov-containerless.sh).

Точные команды в кадре (`kubectl` добавляет `--context=kuberoot`):

```sh
nodeapi get nodeservices | cut -c1-80
kubectl get nodes; kubectl get pods -A
kubectl get substrates --no-headers | wc -l; kubectl get substrates -o custom-columns=NAME:.metadata.name,PHYSICS:.spec.physics,ZONE:.spec.zone | head -6
kubectl -n demo get problem no-containers-1520 -o custom-columns=PHASE:.status.phase,SUBSTRATE:.status.claimedBy,ZONE:.status.plan.zone,QUALITY:.status.result.quality,RECEIPT:.status.result.receipt
```

Параметр записи: `PX_NODE_API=https://10.244.21.61:50000`.

## Замеченные ограничения и ошибка времени планировщика

Все физики исполнялись живыми агентами; квантовые, оптические, органоидные
и другие экзотические устройства здесь эмулируются CPU. Зоны и юрисдикции
задаются моделью, а не соответствуют физическому размещению VM. Прогнозы
энергии/углерода и скорости Link не являются показаниями аппаратных датчиков.

В отвергнутом черновом дубле partition планировщик оказался на отключаемом
worker. После возвращения API он записал план со старым временем:
`partition-140344/p30` создана `2026-12-02T14:04:48Z`, но `plan.start` равен
`14:04:37Z`, а `plannedAt` — `14:04:37.330773322Z`. Повторный live GET
подтвердил эти значения; JSON сохранён в `out/live/scheduler-stale-now.json`
(SHA-256 `1377b74b2fd0700d1ee06a76807e724dd56e91c088006c3fb3a8ab2c043dde00`).
В [reconcile](../../../cmd/physis-scheduler/main.go) `now` берётся до
блокирующих ListSubstrates/ListProblems. Это наблюдаемая ошибка времени
планирования после сетевого зависания; код physis в этой ветке не исправлялся.
Принятый `ov-partition` снят заново с scheduler на доступном control plane.

Исправления стенда и сценариев включают размещение scheduler, UID владельца
Workload API, ожидание завершения, параметры окон и читаемый вывод команд.
При пересъёмке также добавлены проверенные тестами диагностические сообщения
агента об успешном adoption и device core о генерации ключа. Ошибка stale now
планировщика, описанная выше, не исправлялась.

## net-podnet — пересъёмка

- Файлы: [net-podnet.gif](net-podnet.gif), [net-podnet.png](net-podnet.png).
- Дата: 2026-12-02T16:02:52+00:00. Живая запись внутри builder tenant-physis, physis-net pn2 (control plane kuberoot-13b041, 10.244.21.71) + pn1 (worker kuberoot-a9ad7f, 10.244.21.72), сохранённый образ `media-net.img`.
- Живая сеть двух узлов physis-net: e2e 0 failure(s). Ядро не поддерживает WireGuard, показан честный fallback wireguard-go. Pod IP, ClusterIP и DNS вернули web-2; после переноса на другой узел identity ClusterIP 10.201.102.78 вернул web-1603. selector="none" виден. EU допущен, UK получает таймаут по политике.
- PNG проверен визуально: кириллица читается, команды раскрыты, предупреждений нет.
- Терминал 120×36, DejaVu Sans Mono 16 px, monokai. GIF 43.72 с, 1311697 байт.
- Сценарий: [код](../../../hack/demos/live/net-podnet.sh).

Точные команды в кадре:

```sh
kubectl --context=kuberoot get nodes -o \
  custom-columns=NAME:.metadata.name,STATUS:.status.conditions[-1].type,PODS:.spec.podCIDR
kubectl --context=kuberoot --kubeconfig out/live/net/trust/admin.kubeconfig --server https://10.244.21.71:50000 \
  get nodeservices | grep -E 'NAME|netd|kube-proxy|flannel|cilium'
kubectl --context=kuberoot --kubeconfig out/live/net/trust/admin.kubeconfig --server https://10.244.21.72:50000 \
  get --raw /apis/node.kuberoot.dev/v1alpha1/nodeservices/physis-netd/log | grep -E 'tunnel|WireGuard' | tail -3 | \
  fold -s -w 98
kubectl --context=kuberoot -n physis-net-demo get pods -o \
  custom-columns=POD:.metadata.name,NODE:.spec.nodeName,IP:.status.podIP
kubectl --context=kuberoot -n physis-net-demo exec client-eu -- wget -T3 -qO- http://10.200.0.4:8080/who
kubectl --context=kuberoot -n physis-net-demo exec client-eu -- wget -T3 -qO- http://10.201.146.34/who
kubectl --context=kuberoot -n physis-net-demo exec client-eu -- wget -T3 -qO- \
  http://web.physis-net-demo.svc.cluster.local/who
kubectl --context=kuberoot -n physis-net-demo get svc web-id -o json | jq -M \
  '{name:.metadata.name, clusterIP:.spec.clusterIP,
 identity:.metadata.annotations["physis.kuberoot.dev/identity"],
 selector:(.spec.selector // "none")}'
kubectl --context=kuberoot -n physis-net-demo get pods -l app=web -o \
  custom-columns=POD:.metadata.name,NODE:.spec.nodeName,IP:.status.podIP
kubectl --context=kuberoot -n physis-net-demo exec client-eu -- wget -T3 -qO- http://10.201.102.78/who
kubectl --context=kuberoot -n physis-net-demo exec client-uk -- wget -T3 -qO- http://10.201.102.78/who 2>&1 || \
  echo refused
```

## Проверка комплектности и сохранённый стенд

При первоначальной проверке все 23 сцены имели GIF, PNG и исходный cast. GIF: 22,43–47,73 с,
максимум 1 363 830 байт. Проверены размеры и тайминги всех файлов,
прочитаны транскрипты; PNG и реальные кадры нескольких GIF открыты визуально,
включая финальный net-podnet. Кириллица отображается корректно.

После записи deployment physis-system сведены к 0, WASI-агент остановлен.
VMInstance и VM p1, p2, p3, px1, pn1, pn2 переведены в `Halted`,
соответствующие HelmRelease приостановлены. Все 12 дисков и builder сохранены.
В builder остались `/work/captures`, `/work/live`, `/work/physis-wasi`,
образы `media.img`, `media-physis.img`, `media-net.img` и исходники для пересъёмки.

Локальные дополнительные доказательства: `out/live/capture-validation.json`,
`out/live/final-stand-state.txt`, `out/live/cleanup.log`,
`out/live/recording-journal.txt`, `out/live/netd-e2e-prep.txt`.
Полный журнал действий и состояние записаны в `SESSION_LOG.md`.

## Проверка пересъёмки 2026-12-02

Пересняты все восемь заказанных сцен и дополнительно `net-podnet`.
Каждая записана внутри builder, каждый PNG открыт перед отдельным коммитом.
Дополнительно проверены кадры самих GIF (полный mailbox manifest и DRA).
Все 27 SHA256 (GIF, PNG, cast) совпадают с builder. Девять GIF: 20,15–43,72 с,
максимум 1 311 697 байт. В транскриптах нет команд-помощников, PodSecurity/klog
и строк шире 120 колонок. Полные команды и наблюдённые результаты приведены выше.

Диагностические изменения закоммичены отдельно: `8433e13` (agent adoption),
`91564f0` (device key generation). `nice GOFLAGS=-p=2 go test ./...` внутри
builder завершился успешно, включая оба новых теста. Живой conformance —
17/17; сетевой e2e — 0 failure(s). Fingerprint из WASI-журнала совпал с SHA256
публичного ключа, опубликованного в API.

Все обязательные сцены показаны живьём. Ограничения стенда сохраняются:
ResourceSlice DRA — fixture, вычислительные физики эмулируются CPU,
юрисдикции задаются моделью. В `net-podnet` нет kernel WireGuard — показан
работающий userspace fallback. Статьи `overview.ru.md` и `article-network.ru.md`
при пересъёмке не менялись.

После проверки все шесть VMInstance/VM переведены в `Halted`, шесть
HelmRelease приостановлены; VMI отсутствуют. Все 25 deployment physis-system
сведены к нулю, WASI остановлен. Сохранены 12 VMDisk и builder 4/4 Running,
включая исходники, сборки, cast и оба каталога состояния WASI.
Доказательства: `out/live/retake-validation.json`, `retake-builder.sha256`,
`retake-evidence.tgz`, `retake-workloads-stopped.txt`, `retake-cleanup.log`,
`retake-final-state.json`; подробный журнал — `SESSION_LOG.md`.
