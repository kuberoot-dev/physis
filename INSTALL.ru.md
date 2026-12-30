# Установка physis

*English version: [INSTALL.md](INSTALL.md)*

[Что такое physis](README.ru.md)

## Что вы получите

| Приложение | Что оно даёт | Cozystack | Любой Kubernetes | Ваш компьютер |
|---|---|---|---|---|
| physis | API Kubernetes без нод, которому заказывают результат, скедулер и двадцать вычислительных сред (подложек), шестнадцать из которых эмулируются | да | да | через kind |
| physis Handbook | Эта документация в виде сайта | да | да | [на сайте](https://kuberoot-dev.github.io/physis/handbook/) |
| physis Lab | Пять упражнений о планировании, квитанциях и мандатах в браузере | да | да | [на сайте](https://kuberoot-dev.github.io/physis/labs/) |
| physis Workbench | Все три приложения одним заказом | да | нет: ему нужны Flux и каталог Cozystack; установите три приложения по отдельности | нет |

## В Cozystack

### Что понадобится

- Cozystack 1.7.1 или новее. Это первый релиз, в котором `cozypkg` проверяет подпись репозитория.
- Чтобы подключить репозиторий, нужны права администратора кластера Cozystack и программа `flux`, которую вызывает `cozypkg`. Как её установить, рассказывает [документация Flux](https://fluxcd.io/flux/installation/#install-the-flux-cli). Чтобы заказать приложение, нужен kubeconfig тенанта или роль `super-admin` в нём. Роли `admin` доступны только приложения из состава Cozystack.
- В квоте тенанта нужны лимиты 1,35 CPU и 2,3 ГиБ памяти для physis и по 0,1 CPU для справочника и упражнений. Запрашивает physis 0,16 CPU и 712 МиБ. Диск ему не нужен, если вы не выбрали класс хранения; с классом хранения он занимает 1 ГиБ.
- Для текущих данных об энергосетях тенанту нужен доступ в интернет. Если его нет, закажите physis с параметром `gridData: example`.

### Где взять cozypkg

Linux, amd64 (для arm64 замените `amd64` во всех именах):

```bash
curl -fsSLO https://github.com/cozystack/cozystack/releases/download/v1.8.1/cozypkg-linux-amd64.tar.gz
curl -fsSLO https://github.com/cozystack/cozystack/releases/download/v1.8.1/cozypkg-checksums.txt
sha256sum --check --ignore-missing cozypkg-checksums.txt
tar -xzf cozypkg-linux-amd64.tar.gz cozypkg
sudo install cozypkg /usr/local/bin/
```

macOS с процессором Apple (для Intel замените `arm64` на `amd64`):

```bash
curl -fsSLO https://github.com/cozystack/cozystack/releases/download/v1.8.1/cozypkg-darwin-arm64.tar.gz
curl -fsSLO https://github.com/cozystack/cozystack/releases/download/v1.8.1/cozypkg-checksums.txt
shasum -a 256 --check --ignore-missing cozypkg-checksums.txt
tar -xzf cozypkg-darwin-arm64.tar.gz cozypkg
sudo install cozypkg /usr/local/bin/
```

### Администратору: подключить репозиторий

```bash
cozypkg tap oci://ghcr.io/kuberoot-dev/physis/catalog:v0.1.1
```

Эта команда подключает репозиторий, но ничего не устанавливает. Чтобы его приложения появились в каталоге, создайте объект `Package`:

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

Команда `cozypkg add physis.apps` создаёт такой же `Package`, но спрашивает вариант в терминале. У physis вариант один, поэтому нажмите Enter:

```
PackageSource: physis.apps
Available variants:
  1. default
Select variant [1]:
```

`cozypkg` 1.8.1 может спросить и о пакетах самой платформы, которые этому каталогу не нужны, например о `cozystack.keycloak`, и по нажатию Enter установит их. Если вы увидели такой вопрос, нажмите Ctrl-C: до последнего ответа ничего не создаётся. С манифестом `Package` вопросов не будет.

Приложения готовы к заказу, когда эта команда выводит четыре строки:

```bash
kubectl get applicationdefinitions | grep physis
```

После этого API-сервер Cozystack перезапускается, чтобы узнать о новых видах объектов; это занимает до трёх минут. Пока он не закончил, заказ может получить ответ `no matches for kind`. Дождитесь окончания:

```bash
until kubectl api-resources --api-group=apps.cozystack.io 2>/dev/null | grep physis; do sleep 5; done
kubectl -n cozy-system rollout status deployment/cozystack-api
```

### Тенанту: заказать приложение

Откройте в каталоге панели категорию **Infrastructure Research**, выберите **physis**, дайте ему имя и нажмите кнопку создания. У всех параметров есть значения по умолчанию.

То же самое манифестом, для тенанта с именем `example`:

```yaml
apiVersion: apps.cozystack.io/v1alpha1
kind: Physis
metadata:
  name: demo
  namespace: tenant-example
spec:
  gridData: live
```

Приложение готово, когда готов его под. Это занимает одну-две минуты:

```bash
kubectl -n tenant-example wait deployment/physis-demo --for=condition=Available --timeout=10m
```

### Открыть его API

С вашего компьютера, через кластер Cozystack:

```bash
kubectl -n tenant-example get tenantsecret physis-demo-admin-kubeconfig -o jsonpath='{.data.admin\.svc}' \
  | base64 -d | sed 's#server: .*#server: https://127.0.0.1:6443#' >physis.conf
kubectl -n tenant-example port-forward service/physis-demo 6443:6443
```

Чтобы перенаправить порт, здесь и дальше нужны права администратора платформы: ролям тенанта это не разрешено.

В другом терминале:

```bash
kubectl --kubeconfig physis.conf get substrates
```

Подам того же тенанта ключ `admin.svc` из этого секрета подходит без изменений.

Чтобы у API был собственный адрес, укажите `external: true`, прочитайте выданный адрес и впишите его в `host`. Сертификат будет выпущен заново для этого адреса, а в ключе `admin.conf` появится kubeconfig, который работает откуда угодно:

```bash
kubectl -n tenant-example get service physis-demo -o jsonpath='{.status.loadBalancer.ingress[0].ip}'
```

Дальше рассказывает страница [physis в Cozystack](marketplace/repos/physis/packages/apps/physis/README.md): она начинается с первого заказанного результата.

Справочник и упражнения получают адрес, когда вы указываете их `host`. Без него упражнения открываются командой `kubectl -n tenant-example port-forward service/physis-lab-demo 8080:80` по адресу http://127.0.0.1:8080.

### Обновить и удалить

Чтобы обновить каталог, администратор выполняет `cozypkg tap` с новой версией. Работающие приложения обновятся следом. При обновлении под physis заменяется новым, поэтому без `storageClass` его задачи и квитанции пропадут.

Тенант удаляет заказ в панели или командой

```bash
kubectl -n tenant-example delete physis.apps.cozystack.io demo
```

Она удаляет всё, что создал заказ, вместе с томом. Администратор убирает приложения из каталога командами

```bash
cozypkg del physis.apps
cozypkg untap physis.apps
```

Сначала удалите заказы: после этих команд ими уже ничто не управляет.

## В любом Kubernetes

Нужны Kubernetes 1.29 или новее, Helm 3.8 или новее и права в одном неймспейсе. Своих видов ресурсов physis в ваш кластер не добавляет, потому что приносит собственный API-сервер.

```bash
helm install physis oci://ghcr.io/kuberoot-dev/physis/charts/physis --version 0.1.1 \
  --namespace physis --create-namespace --wait --timeout 10m
```

Его API:

```bash
kubectl -n physis get secret physis-admin-kubeconfig -o jsonpath='{.data.admin\.svc}' \
  | base64 -d | sed 's#server: .*#server: https://127.0.0.1:6443#' >physis.conf
kubectl -n physis port-forward service/physis 6443:6443
```

В другом терминале:

```bash
kubectl --kubeconfig physis.conf get substrates
```

Теперь [закажите результат](marketplace/repos/physis/packages/apps/physis/README.md#ask-for-an-outcome). Перечисленные на той странице параметры — это значения (values) чарта. Например, в кластере без доступа в интернет добавьте `--set gridData=example`.

Справочник и упражнения:

```bash
helm install physis-handbook oci://ghcr.io/kuberoot-dev/physis/charts/physis-handbook --version 0.1.1 --namespace physis --wait
helm install physis-lab oci://ghcr.io/kuberoot-dev/physis/charts/physis-lab --version 0.1.1 --namespace physis --wait
kubectl -n physis port-forward service/physis-lab 8080:80
```

После этого упражнения открываются по адресу http://127.0.0.1:8080.

Команда `helm uninstall physis --namespace physis` удаляет physis вместе с его томом, если он был.

## На вашем компьютере

В [kind](https://kind.sigs.k8s.io) или любом другом локальном кластере команды из предыдущего раздела работают без изменений:

```bash
kind create cluster --name physis
```

`physis-submit` создаёт ключи, подписывает мандаты и заказы и проверяет квитанции. `physis-conformance` проверяет установку, у которой есть данные об энергосетях всех зон, а `physis-mcp` открывает API агентам ИИ в виде инструментов. Каждая программа — один файл:

```bash
curl -fsSLO https://github.com/kuberoot-dev/physis/releases/download/v0.1.1/physis-linux-amd64.tar.gz
curl -fsSLO https://github.com/kuberoot-dev/physis/releases/download/v0.1.1/checksums.txt
sha256sum --check --ignore-missing checksums.txt
tar -xzf physis-linux-amd64.tar.gz
./physis-conformance -kubeconfig physis.conf
```

Для macOS возьмите `physis-darwin-arm64.tar.gz` или, если процессор Intel, `physis-darwin-amd64.tar.gz` и проверьте файл командой `shasum -a 256 --check --ignore-missing checksums.txt`.

## Если что-то не работает

Вместо `physis-demo` и `tenant-example` подставьте имя вашего релиза и его неймспейс.

**У деплоймента нет пода.** Не хватает квоты неймспейса. Причина видна в событиях:

```console
$ kubectl -n tenant-example get events --field-selector reason=FailedCreate
... is forbidden: exceeded quota: tenant-quota, requested: limits.cpu=1350m, used: limits.cpu=15810m, limited: limits.cpu=16
```

Освободите часть квоты или попросите администратора её увеличить.

**Под остаётся в состоянии `5/6`.** Агенты считаются готовыми, только когда зарегистрировались все. Посмотрите, что делают они и загрузчик данных об энергосетях:

```bash
kubectl -n tenant-example logs deployment/physis-demo -c agents --tail 50
kubectl -n tenant-example logs deployment/physis-demo -c grid
```

**Задача (Problem) отклонена с причиной `GridUnavailable`.** Не ответил сервис с данными об энергосети этой зоны. Какой это сервис, пишет контейнер `grid`. Он повторяет попытку раз в минуту:

```console
$ kubectl -n tenant-example logs deployment/physis-demo -c grid
zone GB: data up to 2027-01-02T00:00:00Z
https://api.energy-charts.info/public_power?country=fr&...: net/http: TLS handshake timeout; retrying in 1m0s
```

Подождите, разрешите другую зону или укажите `gridData: example`.

**Задача отклонена с причиной `QualityUnreachable`, «from 0 runs».** Для графов такого размера у physis нет измерений. Возьмите от 8 до 31 или от 512 до 2047 вершин.

**`unknown field "spec.instance.random.false"`.** Ключ `n` в YAML надо взять в кавычки: `{"n": 20, p: 0.5, seed: 7}`.

**`x509: certificate is valid for ..., not ...`.** Вы обращаетесь к API по адресу, которого нет в сертификате. Укажите этот адрес в `host` или подключайтесь через `kubectl port-forward` к `127.0.0.1`.
