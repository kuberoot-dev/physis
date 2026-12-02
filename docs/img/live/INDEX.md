# Живые записи physis

Записи выполняются внутри builder тенанта `tenant-physis` workshop-кластера.
Исходные `.cast` сохранены в `out/live/` (не в Git). Формат: 100×30,
DejaVu Sans Mono 16 px, monokai. Все команды исполнялись при записи;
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
