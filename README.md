# TripGo — лабораторные работы 1–5

 - Сервис создаёт, хранит и завершает поездки
 - Данные находятся в PostgreSQL
 - Реализованы:
    1. ЛР1 с обоими бонусами
    2. ЛР2
    3. ЛР3
    4. ЛР4
    5. ЛР5 — retry, rate limiter и transactional outbox (вариант A)
 - Сервис принимает координаты и запрашивает пропавшие через Push Service

## Запускаем сервис

Нужны:
 1. Go 1.27.1, make, работающий Docker, `tripgoctl` и golangci-lint 2.14.0
 2. Для проверки ручек нужен curl, для запуска сервиса в Docker — Python 3, для `make generate` — `protoc`
 3. Все команды выполняем из корня репозитория

### Скачиваем Go-зависимости

```bash
go version # Ожидаем Go 1.27.1
go mod download
```

### Поднимаем окружение и сервис

При первом запуске создаём кластер:

```bash
tripgoctl cluster start
```

В `environment.toml` выбрана ЛР5. Поднимаем PostgreSQL, Redpanda, Push Service
и стек телеметрии, проверяем адреса, применяем миграции и запускаем сервис:

```bash
tripgoctl environment start
tripgoctl connect
make migrate
make run
```

Makefile сам читает `.env.example` и `.env`, созданный `tripgoctl`.
Адрес БД можно посмотреть через `tripgoctl connect`.

## Проверяем ручки

Примеры используют порт 8080;

### Проверяем сервис

```bash
curl -i localhost:8080/health
curl -i localhost:8080/ready
```

Обе ручки должны вернуть `200` и `{"status":"ok"}`.

### Создаём поездку

```bash
curl -i -X POST localhost:8080/api/v1/trips \
  -H 'Content-Type: application/json' \
  -d '{"user_id":"5cb72c04-7650-45c9-a79b-bcdba0631e0c",
       "driver_id":"8860b315-ec86-42eb-a17c-7c163d721ff5",
       "start_point":{"latitude":59.9398,"longitude":30.3146},
       "end_point":{"latitude":59.9290,"longitude":30.3626},
       "price":1450}'
```

Ожидается `201`, поездка в статусе `active` и заголовок `Location`.
Цена — в целых рублях. Повторяем эту команду: пока поездка активна,
ожидается `409 driver_busy`.

Копируем `id` из успешного ответа:

```bash
TRIP_ID='<id созданной поездки>'
```

### Получаем поездку

```bash
curl -i localhost:8080/api/v1/trips/$TRIP_ID
```

Ожидается `200` и созданная поездка.

### Завершаем поездку

```bash
curl -i -X POST localhost:8080/api/v1/trips/$TRIP_ID/finish
```

Ожидается `200`, статус `completed` и время `finished_at`.
Повторяем команду: ожидается `409 trip_completed`, время завершения не меняется.

### Проверяем ошибки

```bash
# Некорректный UUID — 400 invalid_request
curl -i localhost:8080/api/v1/trips/not-a-uuid

# Нет обязательных полей — 400 invalid_request
curl -i -X POST localhost:8080/api/v1/trips \
  -H 'Content-Type: application/json' -d '{}'
```

Для корректного UUID отсутствующей поездки возвращается `404 trip_not_found`.
Ошибки поездок имеют формат `application/problem+json` с полем `code`.

### Проверяем доступность БД

Не останавливая сервис, выполняем:

```bash
tripgoctl environment stop
curl -i localhost:8080/health
curl -i localhost:8080/ready
```

`/health` должен остаться `200`, а `/ready` — вернуть `503`.
Восстанавливаем PostgreSQL:

```bash
tripgoctl environment start
curl -i localhost:8080/ready
```

Теперь `/ready` снова должен вернуть `200`.

## Idempotency-Key

После завершения поездки из примера создаём новую с ключом:

```bash
curl -i -X POST localhost:8080/api/v1/trips \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: 7f1c2a54-6d0e-4a3b-9f21-0c8e5b3a77d1' \
  -d '{"user_id":"5cb72c04-7650-45c9-a79b-bcdba0631e0c",
       "driver_id":"8860b315-ec86-42eb-a17c-7c163d721ff5",
       "start_point":{"latitude":59.9398,"longitude":30.3146},
       "end_point":{"latitude":59.9290,"longitude":30.3626},
       "price":1450}'
```

Первый запрос с новым ключом вернёт `201`. Повторяем команду без изменений —
получаем `200` и тот же id. Меняем цену, сохранив ключ, — получаем
`409 idempotency_conflict`. Для новой операции используем новый UUID ключа.
Без заголовка выполняется обычное создание

Ключ действует **24 часа** (`IDEMPOTENCY_TTL=24h`). Повторы срок не продлевают.
После истечения ключ можно использовать заново. Просроченные записи очищаются
при запросах с ключом. Повтор с ключом возвращает актуальное состояние поездки, в том числе после завершения. Его также получаем через `GET`. Для идемпотентности - таблица ключей, храним данные запроса и `trip_id`, её создаёт миграция `00003_create_trip_idempotency.sql`

Ключ, поездка и история сохраняются в одной транзакции. Блокировка записи ключа
защищает от одновременных повторов. При ошибке изменения откатываются

## Запуск в Docker

Сначала поднимаем окружение через `tripgoctl`, как описано выше.
Если сервис уже запущен через `make run`, останавливаем его, чтобы освободить порт.

```bash
make docker-build
make migrate && make docker-run
```

Проверяем `/health` и `/ready` теми же командами curl. Остановка — Ctrl+C.

[Dockerfile](Dockerfile) собирает приложение в образе с Go, затем копирует
бинарник в пустой `scratch`. В итоговом образе нет исходников и инструментов
сборки. Приложение работает без root, от пользователя `65532:65532`.
Размер образа после сборки:

```bash
docker image inspect trip-service:lab04 --format '{{.Size}} bytes'
```

[run-container.py](deploy/run-container.py) подключает контейнер к PostgreSQL
из `tripgoctl`: заменяет localhost в адресе БД на адрес внутри Docker-сети.
Файл `.env` не изменяется

## Настройки

Основные переменные обязательны; `SERVICE_VERSION` и `OTEL_TRACES_SAMPLER_ARG` имеют значения по умолчанию. Примеры находятся в [.env.example](.env.example),
реальный `DATABASE_URL` берётся из `.env`, созданного `tripgoctl`.

Конфиг читает `cleanenv`, ограничения проверяет `validator` по тегам структуры
`Config`.

| Переменная | Пример | Назначение |
|---|---|---|
| HTTP_ADDR | :8080 | Адрес сервера |
| LOG_LEVEL | info | Уровень логов |
| SHUTDOWN_TIMEOUT | 10s | Время на остановку сервиса |
| HTTP_READ_TIMEOUT | 5s | Чтение запроса |
| HTTP_READ_HEADER_TIMEOUT | 2s | Чтение заголовков |
| HTTP_WRITE_TIMEOUT | 10s | Запись ответа |
| HTTP_IDLE_TIMEOUT | 60s | Ожидание следующего запроса |
| DATABASE_URL | Из .env | Подключение к PostgreSQL |
| DATABASE_MAX_CONNS | 10 | Максимум соединений |
| DATABASE_MIN_CONNS | 2 | Минимум соединений |
| DATABASE_MAX_CONN_LIFETIME | 30m | Время жизни соединения |
| DATABASE_CONNECT_TIMEOUT | 5s | Таймаут подключения |
| DATABASE_QUERY_TIMEOUT | 3s | Таймаут запроса и транзакции |
| IDEMPOTENCY_TTL | 24h | Срок действия ключа |

## Основные решения

- HTTP-сервер — `net/http` и `chi`. Типы API генерируются из OpenAPI
- Работа с БД — `pgxpool`, SQL строится через `squirrel` с параметрами
- Менеджер `Do(ctx, fn)` передаёт транзакцию через контекст. При успехе делает
  commit, при ошибке или панике — rollback. Вложенный `Do` использует ту же транзакцию
- Уровень изоляции — **Read Committed**: бизнес-правила защищены индексом
  и блокировкой строки, поэтому более строгий уровень здесь не нужен
- Уникальный индекс запрещает две активные поездки одному водителю
- Завершение читает поездку через `SELECT FOR UPDATE`. Второй запрос ждёт
  первый и затем видит завершённый статус
- Поездка и история статусов меняются атомарно: ошибка истории откатывает операцию
- По SIGINT/SIGTERM сервер ждёт активные запросы и закрывает пул БД.
  Если `SHUTDOWN_TIMEOUT` истёк, завершение принудительное

## Команды и проверки

| Команда | Что делает |
|---|---|
| `make generate` | Генерирует Go-код по OpenAPI и protobuf, а также gomock-моки |
| `make build` | Собирает `bin/trip-service` |
| `make test` | Unit- и интеграционные тесты с PostgreSQL и Redpanda, `-race -count=2`, покрытие пакетов и итог |
| `make test-unit` | Только unit-тесты без PostgreSQL, с `-race -count=2` и покрытием |
| `make test-integration` | Тесты пакетов репозиториев с PostgreSQL и Redpanda, `-race -count=2`, build tag `integration` |
| `make lint` | Все обязательные линтеры, форматтеры и правила слоёв |
| `make vet` | Проверяет код через `go vet` |
| `make migrate` | Применяет миграции |
| `make migrate-status` | Показывает состояние миграций |
| `make migrate-down` | Откатывает последнюю миграцию с удалением её таблицы и данных |

Команды миграций тоже получают настройки из Makefile — отдельная загрузка env не нужна.

## Останавливаем сервис

Останавливаем сервис через Ctrl+C в терминале запуска. PostgreSQL останавливаем с сохранением данных:

```bash
tripgoctl environment stop
```

## Архитектура

### Схема слоёв

```mermaid
flowchart LR
    HTTP -->|Execute| Usecase
    Usecase -->|Validate, Finish| Domain
    Usecase -->|Интерфейсы| Repository
    Repository --> Infra["Infra: pgx, transaction"]
    Infra --> DB[(PostgreSQL)]
```

Стрелки показывают вызовы. Интерфейсы объявлены у потребителя в `contract.go`:
репозиториев — в usecase, usecase — в HTTP-пакетах. Это позволяет подменять
зависимости моками. HTTP не импортирует репозитории и infra, домен не зависит
от транспорта и БД; ограничения закреплены в depguard

`cmd/service/main.go` читает конфиг и запускает приложение. `internal/container`
вручную создаёт зависимости и управляет остановкой HTTP, телеметрии и пула БД

### Принятые решения ЛР2

- Пакет на действие (`create`, `get`, `finish`) — у каждого сценария свои контракты и тесты
- Правила и переходы статусов — в домене; единый перевод ошибок в Problem — в `http/domainerror`
- Вместо `internal/model` слои используют типы из `internal/domain/trip` напрямую: пакет с алиасами удалён, чтобы не добавлять промежуточный импорт
- OpenAPI-код оставлен в корневом `api/`, как в ЛР1: сохраняются пути импортов и генерация. Это отступление от примера `internal/generated` не меняет правил зависимостей

API и миграции в ЛР2 не менялись

## Тесты ЛР2

Моки gomock генерируются через `go:generate` (`make generate`).
Интеграционные тесты с тегом `integration` работают с PostgreSQL из `tripgoctl`:
каждый создаёт и удаляет свою схему. Нужны права `CREATE` на БД.
Адрес — `TEST_DATABASE_URL` или `DATABASE_URL`; перед тестами проверяется соединение.

`make test` запускает все тесты, `make test-unit` — только unit,
`make test-integration` — только интеграционные. Проверки идут с `-race -count=2`.
Покрытие домена и usecase — 100%; отчёт покрытия сохраняется в `coverage.out`.

## Телеметрия

Настройки находятся в [.env.example](.env.example):

| Переменная | Назначение |
|---|---|
| `OTEL_SERVICE_NAME` | Имя сервиса |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Адрес коллектора из `tripgoctl` |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/protobuf` или `grpc` |
| `OTEL_RESOURCE_ATTRIBUTES` | Namespace и окружение |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | Сэмплирование трейсов |
| `SERVICE_VERSION` | Версия сборки, по умолчанию `dev` |

Middleware: **Recover → Tracing → Logging → Metrics**. Логи — JSON в stdout,
с `trace_id` и `span_id`; HTTP- и SQL-спаны связаны через контекст.
В `http.route` хранится шаблон без UUID. Recover буферизует ответ, чтобы при
панике вернуть цельный Problem 500. Метрики и трейсы уходят по OTLP;
недоступность коллектора не останавливает сервис.

### Проверка телеметрии

Создали поездку, затем выполнили серию запросов её получения.
Трейс в Jaeger нашли по `trace_id` из лога: `e651d0c9daf2647cfdd569489bdf03b6`.

| Скриншот | Что сделали | Что видим |
|---|---|---|
| [Jaeger](assets/lab02-jaeger.png) | Создали поездку через `POST /api/v1/trips` | HTTP-спан со статусом `201` и вложенные `BEGIN`, два `INSERT`, `COMMIT`. Запрос занял 16,4 мс; у выбранного INSERT видны `db.collection.name=trips` и `db.operation.name=INSERT`. |
| [Созданные поездки](assets/lab02-grafana-created.png) | Проверили `tripgo_trips_created_total` в Grafana | Счётчик равен 1: создана одна поездка. |
| [Длительность запросов](assets/lab02-grafana-duration.png) | Выполнили серию GET-запросов и рассчитали p95 по гистограмме за последние 5 минут | На графике p95 около 9–9,6 мс; в легенде — шаблон `/api/v1/trips/{tripId}` без UUID. |

`NaN` для POST-маршрута на графике p95 допустим, если в выбранном пятиминутном окне не было POST-запросов.


## Координаты и маршрут — ЛР3

Окружение ЛР3 включает Push Service; для его сборки нужен Docker Buildx.
После перехода с ЛР2 обновляем `.env` и применяем миграции:

```sh
tripgoctl environment start
tripgoctl connect
make migrate
```

- `POST /api/v1/trips/{tripId}/positions` — сохранить координату активной поездки.
- `GET /api/v1/trips/{tripId}/positions` — маршрут по `recorded_at`, затем `id`.

Формат — в [OpenAPI](contracts/openapi/trip-service.openapi.yaml).
Точка и `last_position_at` сохраняются в одной транзакции; `GREATEST` в SQL
не даёт запоздавшей точке уменьшить время последней координаты.

## Опрос устаревших поездок

```mermaid
flowchart LR
    Scanner[Сканер] --> Queue[Очередь] --> Workers[Воркеры] --> Push[Push Service]
```

Сканер одним SQL выбирает активные поездки без свежих координат, начиная с самых старых.
Если точек нет, время отсчитывается от `started_at`. Под выборку создан частичный индекс `CONCURRENTLY`.
Воркеры отправляют водителю `REQUEST_POSITION` с `trip_id` поездки. Начиная с ЛР4
по умолчанию используется gRPC, для HTTP укажите `PUSH_TRANSPORT=http`.

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `POSITION_CHECK_INTERVAL` | `30s` | Период проверки и повторного опроса |
| `POSITION_STALE_AFTER` | `60s` | Порог отсутствия свежих координат |
| `POSITION_WORKERS` | `4` | Число воркеров |
| `POSITION_QUEUE_SIZE` | `100` | Ёмкость очереди |
| `PUSH_HTTP_URL` | Из `.env` | Адрес Push Service |
| `PUSH_REQUEST_TIMEOUT` | `1s` | Общий бюджет задачи, включая лимитер и повторы |
| `SHUTDOWN_TIMEOUT` | `10s` | Общий бюджет остановки |

Очередь — буферизованный канал, дедупликация — map под мьютексом.
Отмены во время SQL-выборки и её обработки запоминаются во временной map: устаревший результат не попадёт в очередь.
Сохранённая координата отменяет ожидающий запрос: `tripgo.position_requests{result="cancelled"}`.
Если вызов Push Service уже начался, координата прерывает его с `result="cancelled_in_flight"`: это штатная отмена, длительность вызова учитывается.
При переполнении задача отбрасывается без блокировки сканера: лог `Warn`,
`tripgo.stale_checks{result="dropped"}`. Сканер останавливает обход и на следующем тике
продолжает после закладки `(время координаты или старта, id)`. После конца списка переходит к началу
в том же тике, рассматривая каждую поездку не больше одного раза за тик.
Закладка хранится только в памяти; после рестарта обход начинается сначала.
С ЛР5 временные ошибки Push Service обрабатываются повторно в пределах бюджета задачи.

Остановка: HTTP и gRPC → publisher outbox и consumer → сканер → доработка очереди → клиенты и БД, в пределах `SHUTDOWN_TIMEOUT`.

`make test` проверяет атомарность, индекс (`EXPLAIN ANALYZE`), дедупликацию, отмену,
переполнение, ошибки и остановку с `-race` и `goleak`. Штатные `tripgoctl` и Docker-запуск проверены.
[Скриншот метрик пула](assets/lab03-pool-results.png): 200 поездок, 4 воркера, очередь 10,
штатный Push Service с задержкой 1 с, таймаут 2 с; сканирование и порог устаревания — 2 с.


## gRPC и события — ЛР4

Требуется также `protoc`; Go-плагины закреплены в `go.mod` и запускаются скриптами
`deploy/protoc-gen-go*`. В ЛР5 набор компонентов окружения такой же, как в ЛР4:

```sh
tripgoctl environment start
tripgoctl connect
make generate
make migrate
make run
```

HTTP остаётся на `HTTP_ADDR`, gRPC — на `GRPC_ADDR`. Оба транспорта используют
общие usecase. Конвертация protobuf и маппинг ошибок находятся в `internal/grpc`.
Включены health check, reflection, recover, JSON-логи, трейсы и метрики RPC.

| gRPC-метод `tripgo.trip.v1.TripService` | Действие |
|---|---|
| `CreateTrip` | Создать поездку |
| `GetTrip` | Получить поездку |
| `FinishTrip` | Завершить поездку и сохранить событие в outbox в той же транзакции |
| `AddPosition` | Сохранить координату и отменить устаревшее задание |
| `ListPositions` | Получить маршрут; необязательные `from`, `to`, `limit` |

| Ошибка | gRPC-код |
|---|---|
| Невалидный запрос | `INVALID_ARGUMENT` |
| Поездка не найдена | `NOT_FOUND` |
| Поездка уже завершена | `FAILED_PRECONDITION` |
| Водитель занят / конфликт идемпотентности | `ALREADY_EXISTS` |
| Прочее | `INTERNAL`, без внутренних подробностей |

Если установлен `grpcurl`, можно проверить reflection и получение поездки:

```sh
grpcurl -plaintext localhost:9091 list
grpcurl -plaintext -d '{"trip_id":"<UUID>"}' localhost:9091 tripgo.trip.v1.TripService/GetTrip
```

Push-гейтвей по умолчанию использует gRPC: соединение создаётся один раз,
таймаут каждого вызова — `PUSH_REQUEST_TIMEOUT`. HTTP-реализация сохранена для
совместимости (`PUSH_TRANSPORT=http`); интерфейс и пул ЛР3 не изменены.
Код ошибки gRPC виден в структурированном поле `error.grpc.code` лога воркера и
в метрике `rpc.client.duration` по `rpc.grpc.status_code`.

| Переменная | Значение по умолчанию |
|---|---|
| `GRPC_ADDR` | `:9091` |
| `PUSH_TRANSPORT` | `grpc` (`http` — старый гейтвей) |
| `PUSH_GRPC_ADDR`, `BROKER_BROKERS` | Адреса из `.env`, созданного `tripgoctl` |
| `BROKER_TIMEOUT` | `3s` (минимум `1s`), исходящие операции Kafka |
| `TRIP_EVENTS_TOPIC` | `trip.events.v1` |
| `TRIP_COMMANDS_TOPIC` | `trip.commands.v1` |
| `TRIP_COMMANDS_DLQ_TOPIC` | `trip.commands.v1.dlq` |
| `CONSUMER_GROUP` | `trip-service` |
| `CONSUMER_WORKERS` | `3`, максимум одновременно обрабатываемых партиций |
| `CONSUMER_BATCH_SIZE` | `100`, максимум сообщений за poll |
| `COMMAND_TIMEOUT` | `5s`, обработка команды; DLQ и commit имеют отдельные таймауты |

Kafka-сообщения — JSON по [контракту](contracts/events/README.md).

| Топик | Ключ | Заголовки |
|---|---|---|
| `trip.events.v1` | `trip_id` | `event_type=trip.completed`, `event_id`, `content-type=application/json` |
| `trip.commands.v1` | `driver_id` | `content-type=application/json` |
| `trip.commands.v1.dlq` | Исходный ключ | Исходные заголовки и `dlq.reason`, `dlq.error`, `dlq.original_topic`, `dlq.original_partition`, `dlq.original_offset`, `dlq.occurred_at` |

```text
Команда → проверка JSON и обязательных полей → транзакция создания поездки + inbox
        → commit оффсета
Ошибка проверки или обработки → DLQ → commit оффсета
Повтор command_id → без новой поездки → commit оффсета
```

Таблицу `processed_commands` создаёт миграция `00006`. Транзакционная advisory-блокировка
сериализует одновременные доставки одного `command_id`; уникальный ключ inbox
сохраняется атомарно с поездкой и историей. Команды одного водителя идут в одну
партицию, внутри неё выполняются последовательно; разные партиции — параллельно,
в пределах `CONSUMER_WORKERS`. Занятая партиция приостановлена до конца своей
порции; чтение остальных продолжается. В памяти — не более одной порции на
партицию. При ребалансировке consumer завершает текущие сообщения и возвращает
необработанные оффсеты перед передачей партиций. Автокоммит отключён.
При сбое DLQ или commit оффсет не
подтверждается, остаток этой партиции не обрабатывается, чтение возвращается к
неподтверждённому сообщению. Повторов бизнес-обработки перед DLQ нет.

В ЛР4 событие публиковалось после commit, и при сбое могло потеряться. В ЛР5
эта схема заменена на transactional outbox: поездка и событие сохраняются вместе.

При остановке HTTP и gRPC перестают принимать запросы и завершают текущие;
gRPC использует `GracefulStop` (принудительный `Stop` — только по истечении
общего бюджета). Затем останавливается publisher outbox, consumer завершает текущее сообщение каждой работающей
партиции, сканер и воркеры дорабатывают очередь, закрываются клиенты, телеметрия и БД.

`make test` проверяет все пять gRPC-методов и ошибки, конвертацию времён,
формат события, дубль команды, DLQ, порядок и параллелизм партиций, транзакционный
откат inbox, а также связку HTTP/gRPC + настоящие PostgreSQL/Redpanda.
Все тесты — с `-race -count=2`; проверяется отсутствие утечек горутин.
Бонусы не выполнялись.

Для Docker: `make docker-build`, затем `make docker-run`. В ЛР5 сохранился тег
`trip-service:lab04`, поэтому после смены ветки нужно пересобрать образ.
Локальный helper публикует HTTP- и gRPC-порты и настраивает `BROKER_DIAL_ADDRESS`,
чтобы адрес единственного брокера из Kafka metadata был доступен внутри Docker-сети.
При обычном запуске эта дополнительная переменная не нужна.

[Скриншот DLQ из Redpanda Console](assets/lab04-dlq.jpg): битое сообщение и все обязательные `dlq.*` заголовки. Приложить к описанию PR.

Проверены Docker-запуск, gRPC health/reflection и настоящий Push Service. После перезапуска Redpanda HTTP остался доступен, consumer обработал новую команду, lag группы вернулся к нулю.

Интеграционные тесты изолируют схемы БД и consumer-группы; их тестовые сообщения остаются в Kafka-топиках окружения.

## Устойчивость — ЛР5

### Повторы и ограничение нагрузки

Исходящие вызовы Push Service и публикации в Kafka повторяются с ограниченным
числом попыток, экспоненциальной задержкой и jitter. Повторяем таймауты,
ошибки 5xx, 429, gRPC `UNAVAILABLE`, `RESOURCE_EXHAUSTED` и
`DEADLINE_EXCEEDED`; для HTTP 429 учитываем `Retry-After`. Остальные ошибки 4xx и
`INVALID_ARGUMENT` не повторяем. Ожидание прерывается по контексту. Для Push
общий бюджет попыток и ожидания лимитера — `PUSH_REQUEST_TIMEOUT`. Для Kafka
сетевые и повторяемые ошибки брокера обрабатываются в пределах `BROKER_TIMEOUT`.

Общий для воркеров token bucket ограничивает каждую попытку Push. При отсутствии
токена ждём в пределах бюджета задачи: так временный всплеск можно сгладить,
не создавая неограниченного ожидания. Решения видны в
`tripgo.ratelimit.decisions`, повторы — в `tripgo.retry.attempts`.

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `PUSH_RETRY_MAX_ATTEMPTS` | `3` | Максимум попыток, включая первую |
| `PUSH_BACKOFF_INITIAL` / `PUSH_BACKOFF_MAX` | `100ms` / `2s` | Начальная и максимальная задержка |
| `PUSH_BACKOFF_MULTIPLIER` / `PUSH_BACKOFF_JITTER` | `2` / `0.2` | Рост и случайное отклонение задержки |
| `PUSH_RATE_LIMIT_RPS` / `PUSH_RATE_LIMIT_BURST` | `10` / `10` | Скорость пополнения и ёмкость корзины |
| `OUTBOX_POLL_INTERVAL` / `OUTBOX_BATCH_SIZE` | `1s` / `20` | Интервал и размер выборки publisher |

### Вариант A — Transactional Outbox

Выбран outbox, чтобы событие завершения поездки не терялось при временной
недоступности брокера. Миграция `00007` создаёт `outbox_events`. Завершение поездки и запись события
выполняются одной транзакцией. Publisher выбирает готовые события с
`FOR UPDATE SKIP LOCKED`, публикует их с исходным `event_id` и отмечает
`published_at`. При ошибке увеличивает `attempts`, записывает `last_error` и
назначает `next_attempt_at`. Задержка отсчитывается от момента ошибки, а не от
начала транзакции. Пока первое событие поездки не опубликовано, следующие ждут.
Запрос статистики ограничен `DATABASE_QUERY_TIMEOUT`. Метрики — `tripgo.outbox.pending`,
`tripgo.outbox.published` и `tripgo.outbox.age`.

Доставка — at-least-once: если публикация прошла, но процесс упал до отметки
в БД, событие может прийти повторно. Потребитель должен учитывать `event_id`.

### Проверка ЛР5

`make test` проверяет откат завершения поездки при ошибке записи в outbox,
таймаут статистики, порядок событий, работу двух экземпляров publisher и повторную отправку
после восстановления брокера. В тестах outbox циклы обработки запускаются явно,
а срок повтора меняется в изолированной тестовой схеме без ожидания реального времени.

Отдельный эксперимент с Push Service не входит в обычный прогон: он временно
меняет настройки локальной заглушки и при завершении сбрасывает оба поля в ноль.
Для запуска в своём окружении:

```sh
make test-push-fault
```

Прогон с `fail_rate=0.5`, `latency_ms=2000`: шесть задач, четыре воркера,
бюджет задачи 1 с, тестовый лимит 1 запрос/с и burst 1. В обоих случаях
использовалась одна и та же локальная gRPC-заглушка.

| Показатель | Без retry и лимитера | С retry и лимитером |
|---|---:|---:|
| `tripgo.stale_checks{result="queued"}` | 6 | 6 |
| `tripgo.position_requests{result="error"}` | 6 | 6 |
| `tripgo.ratelimit.decisions{result="allowed"}` | — | 3 |
| `tripgo.ratelimit.decisions{result="throttled"}` | — | 5 |
| Время обработки шести задач | 1,994 с | 2,004 с |

Задержка заглушки превышала бюджет задачи, поэтому успешных вызовов и повторов
не было. Лимитер пропустил три вызова. Одна попытка может сначала ждать токен
(`throttled`), а затем получить его (`allowed`), поэтому эти счётчики не складываются
в число задач. После прогона оба параметра заглушки сброшены в ноль.
