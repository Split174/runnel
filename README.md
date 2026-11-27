# Runnel

Локальный workflow-движок: Go, встроенный Lua 5.1 и YAML. Для ядра не нужны отдельный Lua, Docker, аккаунт, демон или AI. Расширения запускаются с правами пользователя и **не изолированы**. Запускайте только проверенный код. Ни lock, ни vault, ни маскирование не заменяют проверку расширения.

## Быстрый старт

Установите подходящий бинарник или соберите его командой `CGO_ENABLED=0 go build -o ./bin/runnel ./cmd/runnel` (Go 1.25.10). В пустом проекте:

    runnel init --example http-check
    runnel check
    runnel run --json

Пример обращается к https://example.org только при `run`. В CI можно использовать `runnel run --json --set url=http://127.0.0.1:8080` с собственным test server. `check` и `doctor` не выполняют шаги, Lua, внешние команды и сетевые запросы. `check` и `run` проверяют обязательные для действий файлы с известными путями до первого шага, включая пути из `--set` и значений по умолчанию. `check` можно запустить без части входов; пути из результатов шагов проверяются во время выполнения. `run` может менять внешнее состояние. Ошибка не означает откат; проверяйте состояние перед повтором.

## Запуск клонированного проекта

Задайте `PROJECT_URL` для проекта, который содержит `runnel.yaml` и `runnel.lock`:

```bash
git clone "$PROJECT_URL" my-project
cd my-project
runnel extension restore
runnel check
runnel run
```

`extension restore` восстанавливает только пакеты, зафиксированные в lock, включая зависимости, по записанным источникам и хешам. Команда не читает индекс реестра, не запускает код пакетов и не меняет lock. Валидный кэш используется без скачивания. Для намеренного обновления используйте `extension add`; `check` и `run` ничего не скачивают.

## Пакеты первой версии

Пакеты исполняются из зафиксированного lock; у `extension add` нет install hooks. Для встроенных пакетов ниже используйте `runnel extension add @runnel/ИМЯ@1.0.0` (для HTTP это уже делает init). Dry-run для изменяющих операций не предусмотрен.

| Пакет | Пример | Внешние зависимости |
|---|---|---|
| [http](packages/http) | `uses: "@runnel/http.request"`; `with: {url: "https://example.org", expected_status: 200}` | нет |
| [ssh](packages/ssh) | `uses: "@runnel/ssh.exec"`; `with: {host: test-host, command: hostname, known_hosts: ./known_hosts}` | OpenSSH: ssh, scp и sftp в зависимости от действия |
| [kubernetes](packages/kubernetes) | `uses: "@runnel/kubernetes.deployment_get"`; `with: {name: demo, namespace: staging}` | kubectl; kubeconfig и auth plugins — доверенный код |
| [sops](packages/sops) | файл настройки `file: secrets.enc.yaml`; ключ `/api/token` | sops и ключ age через стандартную настройку SOPS |
| [keepassxc](packages/keepassxc) | `database: fixture.kdbx`, опционально `password_env: RUNNEL_DB_PASSWORD`, ключ `Group/Entry#Password` | keepassxc-cli; GUI не нужен и не поддерживается в P0 |
| [datastore-fs](packages/datastore-fs) | активен по умолчанию; `printf '%s' '{"status":"ok"}' | runnel data put health/latest --stdin` | нет |
| [datastore-s3](packages/datastore-s3) | config: `{bucket: demo-bucket, prefix: project-a, write_mode: single-writer}`; задайте endpoint/path_style для MinIO | AWS CLI v2; пользователь обеспечивает одного писателя |
| [pi-skills](packages/pi-skills) | `runnel skill install @runnel/pi-skills --project` | нет для установки; Pi нужен только для использования skills |

Host keys для SSH добавляйте отдельно: получите публичный ключ от администратора по независимому доверенному каналу, сравните его fingerprint (`ssh-keygen -lf host.pub`) и только затем разместите запись в `known_hosts`. Для нестандартного порта используйте `[host]:port`. Не подтверждайте неизвестный/изменившийся ключ автоматически. Для атомарной замены нужен существующий обычный файл на GNU/Linux и поддерживаемая ФС; сохраняются mode bits, но не гарантируется сохранение owner/ACL/xattrs. См. [ограничения SSH](packages/ssh/README.md).

Vault и datastore настраиваются явно; файл параметров не содержит plaintext credentials:

    runnel vault add main --provider @runnel/sops --config sops-settings.yaml --confirm
    runnel vault test main                  # локальная проверка, без расшифровки
    runnel vault test main --key /api/token # обращение к provider, значение скрыто
    runnel datastore setup --provider @runnel/datastore-s3 --config s3-settings.yaml --switch-without-migration --confirm
    runnel datastore test --confirm         # read-only list
    runnel runs list

В workflow используйте выражение `${{ vault.get('main', '/api/token') }}` в поле `secret`; `--set` для секретов не предназначен. Datastore не шифруется движком и не является vault. По умолчанию сохраняются только метаданные запуска; `--no-record` отключает их запись. Для Pi skills: после установки посмотрите project trust в Pi, при необходимости `/reload`, затем `/skill:runnel` или `/skill:runnel-extension`.

## Разработка

    runnel extension init @local/hello
    runnel extension test extensions/local/hello
    runnel extension add extensions/local/hello
    runnel extension info @local/hello --json

Если в расширении есть и `tests/cases.yaml`, и `tests/test.lua`, `extension test` запускает оба набора. В Lua-тесте action-пакета используйте `ctx.test_action("hello", {name = "Runnel"})`, чтобы проверить текущий код по тому же контракту, что и `run`, без установки расширения.

[Workflow](docs/workflow.md) · [Lua](docs/lua.md) · [Vault](docs/vault.md) · [Datastore](docs/datastore.md) · [Реестр и lock](docs/extensions.md) · [CLI](docs/cli.md) · [Модель доверия](docs/trust.md). Те же материалы входят в бинарник (`runnel help lua` и др.).

### Использование из CI

С `--json` stdout содержит ровно один JSON-объект; диагностика идёт в stderr. Для `run` интерфейс `runnel.run/v1`: status, id, started_at, duration_ms, steps (id, status, duration_ms, outputs, error); error содержит code, message, hint. Ошибка до запуска тоже возвращает эту схему, но без ID. Для остальных команд `runnel.cli/v1`: status, result при наличии, error при ошибке. Для машинной обработки опирайтесь на code, не на текст. Явно чувствительные выходы маскируются; содержимое произвольного ответа может содержать неизвестный секрет: ограничьте доступ к CI-логам. Код выхода: 0 успех, 1 ошибка выполнения, 2 CLI/схема/входы, 3 нужна настройка/локальная зависимость, 130 отмена. Без TTY, при CI, `--json` или `--non-interactive` запросов с клавиатуры нет.

### Проверки и сборка

    go vet ./...
    go test ./...
    go test -race ./...
    go test -coverprofile=coverage.out ./...
    go tool cover -func=coverage.out

Unit/extension suites без внешней сети используют локальный HTTP/TLS, fake CLI и fixtures. Реальные тесты запускаются отдельно: `RUNNEL_INTEGRATION=sops go test -run TestIntegrationSOPS -v`, аналогично `keepassxc/TestIntegrationKeePassXC`, `ssh/TestIntegrationOpenSSH` и `minio/TestIntegrationMinIO`. Для SSH нужны OpenSSH server/client и рабочий локальный тестовый аккаунт (в CI тест запускается в изолированном runner с loopback sshd); для MinIO задайте `RUNNEL_TEST_MINIO_ENDPOINT=http://127.0.0.1:9000`, тестовые учетные данные и AWS CLI v2. Никогда не направляйте тесты в production. Release CI собирает Linux/macOS amd64/arm64 с CGO_ENABLED=0. Windows не заявлен.
