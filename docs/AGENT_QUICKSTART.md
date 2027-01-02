# Инструкция для агента

Agent-side TypeScript batching: [Code mode](CODE_MODE.md); discover it with MCP `get_code_api`.

Service installation maintenance: [updates, daily checks, backups and rollback](UPDATES.md).

Docker startup, workspace mount and recovery: [DOCKER_LOCAL.md](DOCKER_LOCAL.md).

Local startup needs only the Go binary: with `DATABASE_URL` unset, it uses embedded storage (`RCP_DATA_PATH`). PostgreSQL remains optional. Configure `RCP_WORKSPACE_ROOT` for checkout/AGENTS scanning; see [local workspace and portable project context](LOCAL_WORKSPACE.md).

Цель: запустить Control Plane, получить контекст работы через MCP и подключить GitHub → Actions → GHCR → DEV GitOps. Все действия доступны без UI.

Для выделенного сервиса на продукт в Kubernetes используй [KUBERNETES.md](KUBERNETES.md). MCP/API и команды настройки те же.

Назначение репозитория и компонента выбирай по [REPOSITORY_PURPOSES.md](REPOSITORY_PURPOSES.md): приложение развёртывается, библиотека публикует пакет во внешний реестр, GitOps описывает желаемый runtime.

## 1. Запуск

Из корня репозитория. Нужен только Docker с Compose:

```sh
docker compose --profile app up --build -d
curl --fail http://127.0.0.1:8090/healthz
```

Адреса: UI `http://127.0.0.1:8090`, API `/api/*`, MCP `/mcp`.

```sh
docker compose logs --tail=100 app   # диагностика
# После изменения кода:
docker compose --profile app up --build -d
# Остановка с сохранением БД:
docker compose --profile app down
```

Данные находятся в PostgreSQL named volume. Не используй `down -v`: это удалит состояние.

## Подключить MCP и workflow-скиллы одной командой

После запуска сервера:

```sh
./bin/release-control connect --url http://127.0.0.1:8090 --workspace /PATH/TO/PROJECT --product-id PRODUCT_ID
```

Команда по умолчанию подключает Codex и Claude Code (`--harness codex|claude|both`), устанавливает встроенные скиллы `rcp-handoff`, `rcp-delivery`, `rcp-execution`, `rcp-orchestrator`, `rcp-worker` и `rcp-owner-questions` в `.agents/skills/` и `.claude/skills/`, добавляет Claude MCP/Stop hook, hook config и скрипт, binding `.release-control.json` и managed-блок в `AGENTS.md`. Конфиги существующих серверов и hooks сохраняются. Hook config имеет mode 600 и ссылается на профиль без значения токена. Codex всегда печатает готовую строку `notify = [...]`; `--codex-notify` дополнительно добавляет её в `.codex/config.toml`. Для защищённого сервера сначала выполни `release-control login --url https://CONTROL_HOST --profile default`, открой выданную ссылку и явно одобри код агента через человеческий вход. Затем выполни `connect` с тем же URL и `--profile default`. Независимый токен агента хранится зашифрованным вне проекта; MCP и turn-end hook загружают его при запуске. `--token-env RC_TOKEN` остаётся явной альтернативой для окружения с готовым токеном. Скиллы доступны через MCP `get_agent_skill`; provenance snapshots закреплён в `internal/agentguide/skills/provenance.json`. Подробности: [AGENT_CONNECT.md](AGENT_CONNECT.md).

В защищённом режиме автор действия определяется проверенной сервером identity: переданный клиентом `actor` не позволяет выдать себя за другого пользователя. В локальном режиме без OIDC UI использует `human/local`, API/MCP — `agent`; там actor остаётся только атрибуцией. UI входит через браузерную сессию; токен агента в форму браузера вводить не нужно.

### Ролевые скиллы продукта

`connect` показывает, какой скилл загружает оркестратор, а какой — исполнитель.
Если роли не настроены, их названия можно проверить в `get_project_context` или
`get_agent_kit(product_id="PRODUCT")`. Для своей роли вызови
`get_agent_skill(name="SKILL", product_id="PRODUCT")`, прочитай Markdown и запиши
включённые файлы по путям, указанным в тексте скилла. Оркестратор управляет
claims и будит исполнителей; исполнитель записывает только `record_progress`.

Скиллы не публикуются автоматически. Владелец может загрузить их из исходного репозитория:

```sh
release-control skill push --product PRODUCT --dir .workspace/skills/deadnodes-orchestrator-role --url https://CONTROL_HOST
release-control skill push --product PRODUCT --dir .workspace/skills/deadnodes-worker-role --url https://CONTROL_HOST
```

Добавь `--dry-run` для локальной проверки и используй профиль или токен с правами
владельца/администратора для публикации. Затем владелец задаёт обе роли через
`set_product_agent_roles`.

## 2. Подключение агента

После подключения начни с MCP `get_tool_guide {}` для компактного каталога
инструментов или `get_tool_guide {"name":"execute"}` / нужного имени для
полного описания. Полная справка по инструментам, действиям `execute` и HTTP
маршрутам: [AGENT_TOOLS.md](AGENT_TOOLS.md). Текущая JSON-схема команды доступна
через `GET /api/schema`; справка не предоставляет дополнительных полномочий.

Для защищённого сервиса используй `login` и `connect` выше. Для локального сервера без OIDC можно добавить прямое HTTP-подключение:

```text
name: release-control
transport: Streamable HTTP
url: http://127.0.0.1:8090/mcp
```

URL должен быть доступен из процесса агента: его `127.0.0.1` может относиться к другой машине/контейнеру. Для удалённого агента используй SSH-туннель к машине Control Plane. Если сервер настроен с `RC_TOKEN`, передавай `Authorization: Bearer <token>`. Стандартный Compose запускает локальный сервер без токена; переменная из shell автоматически в контейнер не передаётся.

Первый вызов — `get_state {}`: компактный список Products. Затем `get_state {"product_id":"…"}` показывает Features выбранного Product, а `get_state {"feature_id":"…"}` — Integrations выбранной Feature с идентификаторами родителей. Если переданы оба ID, они должны соответствовать друг другу. Не предполагай фиксированные ID. На чистой БД сначала создай Product, Feature и Integrations.

По умолчанию возвращается до 25 карточек; `limit` принимает целое число от 1 до 100. Для продолжения передай `pagination.next_cursor` как `cursor`, сохранив тот же Product/Feature scope. Ответ может содержать меньше `limit` из-за ограничения размера: JSON проекции ≤32 КиБ, полный MCP-результат ≤128 КиБ. Названия ограничены 256 байтами UTF-8; `truncated: true` отмечает сокращение. ID не сокращаются. Cursor задаёт живой порядок по ID, а не фиксирует снимок; это не токен авторизации.

`get_state` не возвращает историю, контекст, логи, результаты проверок, операции или credentials и не подтверждает готовность/деплой. Для деталей используй `get_project_context`, `resume` выбранной Feature и специализированные queries, например `get_operation`; `resume` содержит историю и также может быть большим. Полный экспорт выполняется через operator backup. Автоматический выбор Product использует только MCP `get_state {"limit":2}` и принимает ровно один Product при явно указанном `has_more:false`, корректном scope и pagination. Весь discovery HTTP body (JSON, SSE или ошибка) ограничен 128 КиБ, отдельное SSE-событие также ограничено 128 КиБ; redirects и standalone SSE выключены. При неоднозначности или недоступности bounded metadata укажи `--product-id` явно: fallback к `/api/state` отсутствует. Явный Product сразу проверяется через scoped context (предел 2 МиБ), без запроса списка.

Основные MCP-вызовы:

| Задача | Tool и аргументы |
| --- | --- |
| Восстановить контекст | `resume {"feature_id":"…"}` |
| Контекст интеграции и внешние зависимости | `get_integration_context {"integration_id":"…"}` |
| Последнее наблюдение Git | `get_git_state {"integration_id":"…"}` |
| Состояние стенда | `get_environment_state {"environment_id":"…"}` |
| Записать действие | `execute {"action":"…","actor":"agent/<name>","data":{…}}` |
| Запросить DEV deployment | `deploy_integration {"actor":"agent/<name>","integration_id":"…","environment_id":"…"}` |
| Проверить операцию | `get_operation {"operation_id":"…"}` |
| Узнать, что требует внимания | `get_attention_required {"product_id":"…"}` |

Ключевые знания продукта хранятся отдельно от истории Feature/Integration.
Для поиска используй `search_product_knowledge {"product_id":"…","query":"слова"}`.
Результат содержит активные узлы и связанные рёбра. Если обнаружил новую
устойчивую договорённость, ограничение, решение или discovery, запиши её через
`upsert_product_knowledge`:

```json
{
  "product_id": "PRODUCT_ID",
  "actor": "agent/backend",
  "node": {
    "id": "payments-api-v1-contract",
    "kind": "contract",
    "title": "Payments API v1 remains operational",
    "content": "Existing clients cannot migrate atomically; preserve v1 callbacks.",
    "keywords": ["payments", "api", "v1", "callback"],
    "status": "active"
  }
}
```

Используй тот же `id`, чтобы исправить знание; старый снимок и автор сохраняются
в истории. Для устаревшего факта укажи `status: "archived"`. Узлы не являются
задачами, разрешениями или командами на выполнение и не должны содержать
секреты.

Git state — сохранённое наблюдение. Для обновления сначала `execute` с `action: refresh_integration_git`, верхнеуровневым `integration_id` и `data: {}`; затем опрашивай возвращённую операцию.

Control Plane также сам сканирует подключённые к Product кодовые репозитории (SOURCE/APPLICATION/LIBRARY/MIXED). GitOps-репозитории в эту очередь не попадают: они остаются историей желаемого состояния доставки. По умолчанию worker запускает такой refresh примерно раз в 2 минуты и читает все ветки, кроме настроенной base. Ошибка на одной ветке не останавливает скан: остальные ветки сохраняются, а ошибка видна в результате операции. После последовательных неудач пауза растёт: 10, 20, 40, 80, 160, 320 минут, затем 6 часов (но не меньше пяти интервалов); успешное сканирование сбрасывает счётчик. Для BLOCKED остаётся пауза в пять интервалов, без изменения счётчика. Интервал меняется через `RCP_GIT_SYNC_INTERVAL` (минимум 30 секунд, `0` отключает scheduler). Наблюдения сохраняются даже без Feature/Integration: это позволяет пережить работу агента, который не успел сообщить о коммитах. Получить очередь таких кандидатов можно через `get_unlinked_git_commits {"product_id":"…"}` или `get_attention_required`; она также включена в `resume` как `unlinked_git_commits`, чтобы агент увидел её при обычном восстановлении контекста. Каждый элемент содержит репозиторий, ветки, SHA, сообщение, автора и ссылку. После проверки агент прикрепляет коммит к подходящей Integration обычным `update_integration`/записью commit provenance; наблюдение и история refresh при этом не удаляются. Отставшая или разошедшаяся ветка не попадает в Operations & attention: это состояние Git-контекста, доступное через `get_git_state` и граф фичи. Конкретная операция доставки всё равно перепроверяет свежесть и блокирует именно этот deploy, если выбранная ветка устарела или разошлась. Старые ветки можно удалять отдельной guarded Git-операцией после проверки PR/владельца.

Merge requests подключённых GitLab-репозиториев записываются сами, даже если их нет ни в одной Integration. Список за период: `list_merge_requests {"product_id":"…","updated_from":"2026-01-01"}`. Коммиты базовой ветки показывает `list_commits`, а с `"merge_request":"without"` только те, что попали туда без MR. Работу без Feature показывает `"link":"unlinked"`; привязать MR или коммит вручную можно действием `link_repository_history`. Поле `sync` показывает, до какого времени прочитан каждый репозиторий и была ли ошибка: пока `backfill_done` равно `false`, список неполный. Интервал задаёт `RCP_GIT_HISTORY_INTERVAL` (по умолчанию 2 минуты, `0` отключает), начало истории задаёт `RCP_GIT_HISTORY_SINCE` (по умолчанию 90 дней).

Если нужно запустить сканирование сразу, вызови `execute` с `action: refresh_repository_git`, `product_id` и `data: {"repository_id":"…"}`. Команда возвращает operation ID и не блокирует запрос.

Если агент выполнил production rollout через внешние GitHub Actions/Flux/operator ручки, не оставляй результат только в handoff. Сразу запиши его через `execute` с `action: record_release`: `product_id`, `data.name`, `data.environment_id`, `data.integration_ids`, а также известные `source_commits`, `artifact_digests`, `gitops_commits`, `evidence` и `notes`. Это сохраняет immutable release history с пометкой `recorded_externally=true`; Control Plane не будет приписывать себе внешнюю операцию.

Перед остановкой запиши handoff:

```json
{"action":"handoff","actor":"agent/backend","feature_id":"FEATURE_ID","integration_id":"INTEGRATION_ID","data":{"completed":["Что завершено"],"current":"Где остановился","remaining":["Что осталось"],"next":["Следующий конкретный шаг"],"warnings":["Что нельзя потерять"]}}
```

## 3. API вместо MCP

Схема команд: `GET /api/schema`. Состояние: `GET /api/state`. Контекст: `GET /api/features/{id}/context`.

Тот же JSON, что принимает MCP `execute`, отправляется в `POST /api/commands`:

```sh
curl --fail-with-body http://127.0.0.1:8090/api/commands \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{"action":"create_product","actor":"agent/setup","data":{"name":"Example","description":"Managed product"}}
JSON
```

Сохраняй возвращённый `id`. Сначала читай состояние: повторная настройка не должна создавать дубликаты. Полный набор полей — [CONTRACT.md](CONTRACT.md) и `/api/schema`.

## 4. Подключение реального GitHub

Нужны: GitHub App ID, Installation ID, путь к RSA PEM; SOURCE repo + существующая feature branch; GITOPS repo + DEV файл; GHCR image name. Не угадывай эти значения.

App устанавливается на SOURCE и GITOPS репозитории с Metadata read, Contents read/write, Actions read/write. Используй отдельный App. Авторизованная `gh`-сессия помогает исследовать репозитории, но сервер её не использует.

PEM положи вне Git в `.secrets/github-app.pem` или каталог `RCP_SECRET_DIR_HOST`. Compose монтирует его в `/run/secrets`. Обеспечь чтение файла контейнерным UID 10001, не открывая ключ всем пользователям. В API передавай только `file:/run/secrets/github-app.pem`, никогда содержимое ключа.

Выполни команды ниже через `execute` или `/api/commands`. Подставь реальные значения вместо заглавных маркеров; `APP_ID` и `INSTALLATION_ID` — числа. Каждая строка — отдельная команда; сохраняй её ответ.

1. `create_product` → `PRODUCT_ID` (или выбери существующий).
2. Создай instance connection → `CONNECTION_ID`:

```json
{"action":"create_github_connection","actor":"agent/setup","data":{"name":"GitHub","app_id":APP_ID,"installation_id":INSTALLATION_ID,"owner":"ORG","private_key_ref":"file:/run/secrets/github-app.pem","api_url":"https://api.github.com"}}
```

3. Проверь connection и обнаружь репозитории через HTTP:

```sh
curl --fail-with-body -X POST http://127.0.0.1:8090/api/connections/CONNECTION_ID/test
curl --fail-with-body http://127.0.0.1:8090/api/connections/CONNECTION_ID/repositories
```

Discovery заполняет общий Registry числовыми GitHub ID. Затем привяжи connection и выбранные repos к Product:

```json
{"action":"grant_connection","actor":"agent/setup","product_id":"PRODUCT_ID","data":{"connection_id":"CONNECTION_ID"}}
{"action":"import_repository","actor":"agent/setup","product_id":"PRODUCT_ID","data":{"connection_id":"CONNECTION_ID","full_name":"ORG/SOURCE","role":"APPLICATION","default_branch":"main","base_branch":"main"}}
{"action":"import_repository","actor":"agent/setup","product_id":"PRODUCT_ID","data":{"connection_id":"CONNECTION_ID","full_name":"ORG/GITOPS","role":"GITOPS","default_branch":"main","base_branch":"main"}}
```

Последние два ответа дают `SOURCE_ID` и `GITOPS_ID` — ID привязок Product. Именно их используй дальше, не числовые GitHub ID. Имена веток возьми из discovery. Один зарегистрированный repo может быть выбран несколькими Products.

4. Создай Component, Feature, Integration и Environment:

```json
{"action":"create_application","actor":"agent/setup","product_id":"PRODUCT_ID","data":{"name":"backend","repository_id":"SOURCE_ID"}}
{"action":"create_feature","actor":"agent/setup","product_id":"PRODUCT_ID","data":{"title":"First DEV integration","problem":"Describe the problem","goal":"Describe the intended outcome","repositories":["SOURCE_ID"]}}
{"action":"create_integration","actor":"agent/setup","feature_id":"FEATURE_ID","data":{"title":"First change","objective":"Describe the change","repositories":["SOURCE_ID"],"branches":[{"repository_id":"SOURCE_ID","name":"FEATURE_BRANCH"}]}}
{"action":"create_environment","actor":"agent/setup","product_id":"PRODUCT_ID","data":{"name":"dev"}}
```

Сохрани `APPLICATION_ID`, `FEATURE_ID`, `INTEGRATION_ID`, `ENVIRONMENT_ID`. Component в текущем API называется Application. Для существующей интеграции используй `update_integration`. Feature выбирает подмножество repos Product, Integration — подмножество Feature.

5. В SOURCE repo установи build-only workflow: скопируй `examples/github-actions/build-image.yml` и `registry_contract.py` в `.github/workflows/`. Проверь Dockerfile/build context. Workflow должен быть зарегистрирован на default branch. Задай repository variable `RCP_IMAGE_REPOSITORY=ghcr.io/org/image`; дай workflow доступ к GHCR package. Подробности контракта — [GITHUB_DEV.md](GITHUB_DEV.md).

```json
{"action":"configure_component","actor":"agent/setup","product_id":"PRODUCT_ID","data":{"application_id":"APPLICATION_ID","connection_id":"CONNECTION_ID","workflow":"build-image.yml","workflow_ref":"main","image_repository":"ghcr.io/org/image","rebuild_missing":true}}
```

6. Укажи существующий DEV файл в GITOPS. Простой поддерживаемый формат:

```yaml
image:
  repository: ghcr.io/org/image
  digest: sha256:ACTUAL_DIGEST
```

```json
{"action":"configure_environment","actor":"agent/setup","product_id":"PRODUCT_ID","data":{"environment_id":"ENVIRONMENT_ID","application_id":"APPLICATION_ID","connection_id":"CONNECTION_ID","repository_id":"GITOPS_ID","purpose":"DEV","ref":"main","path":"environments/dev/backend.yaml","image_field":"image.repository","digest_field":"image.digest","allow_deploy":true}}
```

Этот файл должен реально использоваться вашим GitOps/Flux pipeline. Для HelmRelease с chart, использующим image tag, используются `image_field: spec.values.image.repository` и `digest_field: spec.values.image.tag`; подробности поддерживаемого формата — в [GITHUB_DEV.md](GITHUB_DEV.md). Не добавляй неиспользуемый digest в chart.

## 5. Первый DEV-прогон

Вызови `deploy_integration` и сохрани ID возвращённой операции. Опрашивай `get_operation` примерно раз в 5–10 секунд до `SUCCEEDED`, `FAILED` или `CANCELLED`. Не отправляй повторный deploy вместо ожидания.

Проверь evidence: source SHA → Actions run → GHCR digest → GitOps commit. `SUCCEEDED` с `GITOPS_APPLIED` означает, что desired state записан. Это **не** подтверждение работающих pods: для независимого read-only наблюдения Kubernetes доступен `refresh_environment_runtime` (см. [KUBERNETES_RUNTIME.md](KUBERNETES_RUNTIME.md)). Для parent/child composition flow доступен `record_runtime_observation` — явное свидетельство человека/агента с точным commit/digest, а не серверная проверка кластера.

При ошибке читай шаг/error и `get_attention_required`. Исправь конкретную причину. BEHIND/DIVERGED блокируют deploy; реальный SOURCE branch надо обновить отдельно. Missing artifact запускает CI только при `rebuild_missing: true`. GitOps изменяется только при `allow_deploy: true`.

В UI `Operations & attention` важные deploy/build/conflict/error операции показываются отдельно. `REFRESH_GIT`, `REFRESH_REPOSITORY_GIT` и `REFRESH_RUNTIME` — внутренние фоновые read-only наблюдения: они только читают GitHub, Flux/Kubernetes или инвентарь репозитория и не являются задачами пользователя. `PENDING` означает очередь worker’а, а не ошибку доставки. Полная append-only история сохраняется в БД и доступна через API/MCP, но в пользовательском Operations UI эти refresh-записи скрыты.

Верхняя кнопка **Refresh all** запускает тот же read-only цикл вручную для
текущего Product: ставит в очередь Git всех подключённых code-repository,
наблюдение связанных активных Integration и runtime-синхронизацию всех его
Environment. Запросы выполняются параллельно и возвращают управление сразу;
кнопка не ждёт GitHub/Kubernetes, не меняет код и не выполняет deploy. Результат
появляется в общем состоянии и в истории операций после работы worker.

Удалённая feature-ветка после merge — нормальное состояние. Если GitHub возвращает `404` именно для такой исходной ветки, Control Plane сохраняет наблюдение для истории, пропускает ветку и не создаёт actionable attention. Ошибки доступа, сети, отсутствия репозитория или base-ветки остаются ошибками.

## 6. Работа над самим Control Plane

Контекст и handoff хранятся в приложении; `IMPLEMENTATION_STATE.md` — только recovery locator. Архитектура: [ARCHITECTURE.md](ARCHITECTURE.md). Перед сдачей изменений кода:

```sh
TEST_DATABASE_URL='postgres://releasecontrol:releasecontrol@localhost:55432/releasecontrol?sslmode=disable' make check
```

Для этой команды нужны Go 1.25+, Node.js и Python 3, а также запущенный Compose db. UI-изменения дополнительно проверь в браузере. Реальные GitHub тесты opt-in; не объявляй живой DEV-прогон успешным по результатам fake-provider тестов.

Конфигурацию проекта изменяй через API/MCP: БД — источник истины. Для Git-зеркала: `get_product_configuration {"product_id":"…"}` или `node scripts/export-configuration.mjs PRODUCT_ID OUTPUT.json`. Правила и границы экспорта: [CONFIGURATION_AUTHORITY.md](CONFIGURATION_AUTHORITY.md).

Полный перенос истории: MCP `create_backup` / `restore_backup` или `scripts/backup.mjs`. Архив сжимает и распаковывает сервер. Целевой экземпляр должен быть пустым. [Инструкция по backup](BACKUP.md).

Граница ответственности: Control Plane — metastore и control plane. Изменяй исходники во внешней рабочей среде, а в сервис записывай контекст, коммиты и evidence. Не используй его для доступа к бизнес-данным или произвольного выполнения кода. [Подробности](RESPONSIBILITY_BOUNDARY.md).

Codex P1/P2 review comments can become persistent findings through MCP `sync_pull_request_review`. Shared PRs use preview and explicit comment selection. See [PR review workflow](PR_REVIEWS.md).

## 7. Совместное тестирование и независимый релиз

Полный контракт: [TEST_AND_RELEASE_FLOW.md](TEST_AND_RELEASE_FLOW.md). В UI доступны reconcile composition, выбранный release candidate, сценарии/результаты и hotfix. Эти операции также доступны отдельными MCP tools и через `execute`.

1. Для общей DEV-сборки вызови `assemble_environment` с `product_id` и `environment_id` (при необходимости передай `integration_ids`; пустой список означает все активные захваченные интеграции). Сервис сам создаст immutable composition из последних Git revisions и сразу вернёт Operation ID. Для заранее зафиксированного состава создай composition вручную и вызови `reconcile_composition` с actor и composition_id. Цель должна иметь enabled DEV/TEST mapping. Полли parent через `get_operation`, проверяй child_ids и evidence. При конфликте get_operation возвращает agent_action RESOLVE_CONFLICT с исходными ветками/SHA и дальнейшими шагами. Сам запросивший агент разрешает его снаружи через claim_composition_conflict → record_conflict_resolution → проверки → verify_conflict_resolution. RCP не запускает другого агента. Затем явно вызови reconcile_composition для исходного composition_id с resolution_conflict_ids в уже разрешённом build/GitOps scope. Изменение входных revisions требует новой композиции; UNAVAILABLE запрещает угадывать недостающий контекст.
2. После реального наблюдения окружения вызови `record_runtime_observation` для каждого child: operation_id, environment_id, gitops_commit, artifact_digest, healthy, details. GitOps commit сам по себе не доказывает здоровье runtime.
3. Опиши `create_test_scenario`: product_id, title, objective, mechanism, steps, expected_outcomes, integration_ids, blocking, optional preconditions. `revise_test_scenario` создаёт новую полную версию с scenario_id.
4. `record_scenario_run` фиксирует реальное выполнение: product_id, scenario_version_id, composition_id **либо** candidate_operation_id, полный components с child operation_id/source_sha/artifact_digest, result и observations/artifacts. Для composition также обязательна deployment_evidence каждого component.
5. Для релиза выбери ready/released integrations и вызови `prepare_release_candidate`: product_id, name, PROD environment_id, components и **approve_main_update: true**. Это реальное изменение main до проверки кандидата; не подставляй approval автоматически. При конфликте/base drift исправляй исходники снаружи.
6. Дождись `SUCCEEDED / READY_FOR_VERIFICATION`. Проверь этот exact main-derived candidate свежими blocking scenarios. Затем `promote_release_candidate` с candidate_operation_id и **approve: true** переносит те же digests в configured PROD target. Для parent DEPLOYED требуется exact runtime evidence всех children.
7. `create_hotfix` с feature_id, title, objective и optional finding_id сохраняет связь исправления с исходной проблемой; оно проходит обычные проверки и выбранный релиз.

Все примеры выше — flat arguments named tools. Через `execute` используй `action`, `actor`, соответствующий `product_id`/`feature_id` или `id`, а остальные поля помести в `data`. Не объявляй live-прогон успешным по unit/fixture тестам: нужны реальные refs, Actions/report, digest, GitOps и runtime evidence.

Статусы конечны: перед изменением состояния используй MCP `get_status_schema {}` или `GET /api/statuses`. Значения и переходы задаёт domain, произвольные строки запрещены; `ready` не означает `released`, а released нельзя назначить через обычное редактирование. [Контракт статусов](STATUSES.md).

Delivery controls and ready-image selection: [DELIVERY_CONTROLS.md](DELIVERY_CONTROLS.md).

For an existing Product with local clones, start with `match_local_repositories`,
then `get_project_context` and `get_local_git_state`. Use `plan_local_git_sync` to
prepare FETCH/FAST_FORWARD, execute Git in the agent's trusted host workspace,
and report with `record_local_git_sync`. See [LOCAL_GIT.md](LOCAL_GIT.md).
The server can remain mounted read-only; it never needs your host SSH credentials.

## Automatic scoped Git synchronization

The server polls active Git work by default every **2 minutes**, independently of browser sessions and agent reports. Set `RCP_GIT_SYNC_INTERVAL=0` to disable, or a Go duration of at least `30s` to change it (restart required).

The agent must first bind the real repository/branch to its Integration and set an owner and active status (`working`, `implemented`, `verifying`). Only those branches plus their configured base are read. Existing open/draft PRs are also followed while their Feature remains active, including review-ready integrations. Merely registering a repository/local checkout does not subscribe its entire history. Completed/archived Features and released Integrations are excluded. Captured historical revision branches are not automatically polled.

Pushes update observed HEAD/divergence and capture new revisions. The latest ten PRs from each explicitly bound branch are discovered; linked open PRs are read directly until merged/closed. Discovery is bounded, not a complete historical import. GitHub queries are read-only. The server does not scan all organization repositories/branches or infer an unregistered agent's working branch. Local unpushed changes remain local and are not visible to the GitHub poller.

Requests become persistent `REFRESH_GIT` operations attributed to `system/git-sync`, visible in Operations & attention. Pending/running requests suppress duplicates. At most five integrations are queued per scheduler pass. Queue/network latency can add to the interval. Existing page polling updates the graph after observations are persisted. GitHub webhooks are not required; this is server-side polling, not instant event delivery. Git observations do not themselves mark an Integration released or prove Kubernetes deployment.

After successive failed refreshes, the default pause is 10, 20, 40, 80, 160, then 320 minutes, followed by 6 hours for later failures. The pause never gets shorter than five intervals, so an interval above 72 minutes makes it longer than 6 hours. A successful refresh resets the count. BLOCKED keeps the fixed five-interval pause and does not affect the count. Once the cause is fixed, a target may still wait for the rest of the current pause; `refresh_integration_git` or `refresh_repository_git` starts a refresh immediately. Retention of refresh operations (`RCP_REFRESH_OPERATION_RETENTION`, 168h by default) deletes old failures. At the 24h minimum, only about four failures remain, so the pause falls back to about 80 minutes and grows again.

## Возврат исходного shared Dev

После candidate Dev используй [DEV_RESTORATION.md](DEV_RESTORATION.md):
`request_candidate_dev_restoration` → дождись полного `dev_restoration_plan.hash`
и проверь все PR/head/image → отдельно `confirm_candidate_dev_restoration` →
внешний reviewed Flux merge человеком → `verify_candidate_dev_restoration` для
всех исходных компонентов и API/worker ролей → явно
`release_candidate_dev_after_restoration`. Для всех четырёх команд обязательны
Actor, Product, новый request key и точный текущий selection. После request
прочитай новый token: recovery меняет epoch/generation. Actor/shared token даёт
только ATTRIBUTED_CONTROL_CONFIRMATION, не проверенную личность человека или
text/voice approval. Истёкший candidate не получает новых прав. Не обещай live
установку, автоматический rollback, TTL unlock, functional acceptance или Prod.
