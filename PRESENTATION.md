---
marp: true
theme: default
paginate: true
---

# Умный помощник для конспектирования встреч

Backend-сервис: загрузка аудио → транскрипция → краткая выжимка →
полнотекстовый поиск → уточняющие вопросы по материалам встречи.

**Автор:** <Фамилия Имя>

**Уровень:** Middle Go-разработчик

<!--
Вступление на 20–30 секунд: одна фраза о задаче, одна фраза о том, что
покажем дальше. Не читать слайд целиком.
-->

---

# План защиты

1. Соответствие ТЗ и уровень реализации
2. Архитектура и схема приложения
3. Технологические решения
4. Инженерная зрелость
5. Асинхронная обработка и конкурентность
6. Демонстрация: 3 ключевых use-case
7. Потенциал проекта
8. Что дал курс
9. Вопросы и ответы

<!--
Суммарный тайминг ~7–8 минут: демонстрация — самое короткое, архитектура
и конкурентность — самое важное для уровня Middle.
-->

---

# 1. Соответствие ТЗ: обязательный минимум

| Требование ТЗ | Статус |
|---|---|
| CLI как тонкий адаптер без бизнес-логики | ✓ |
| `start / load / list / status / get / find / chat` | ✓ |
| Автоматическое создание пользователя | ✓ |
| Асинхронная обработка файла | ✓ |
| Speech-клиент через интерфейс + рабочая реализация | ✓ |
| LLM-клиент через интерфейс + рабочая реализация | ✓ |
| PostgreSQL + миграции | ✓ |
| Разграничение данных пользователей | ✓ |
| Обработка ошибок внешних клиентов | ✓ |
| Ограничение параллельной обработки | ✓ |
| `context`: таймауты и отмена | ✓ |
| Graceful shutdown без утечек | ✓ |
| Структурированное логирование | ✓ |
| Unit-тесты ключевой логики | ✓ |
| Интеграционные тесты с PostgreSQL | ◐ спроектированы |

<!--
Честно: всё обязательное реализовано, кроме интеграционных тестов — они
детально спроектированы в docs/TESTING.md (16 сценариев, TEST_DATABASE_URL,
skip при отсутствии БД), но код ещё не написан. Если спросят — отвечать прямо.
-->

---

# 1. Соответствие ТЗ: Middle-уровень

Подтверждающие пункты уровня Middle:

| Практика | Где |
|---|---|
| Разделение слоёв | `domain` / `application` / `infra` / `cli` |
| Порты и адаптеры | `internal/application/ports.go` |
| Транзакции в ключевых сценариях | 6 переходов статуса — атомарно |
| Индексы PostgreSQL | GIN FTS, `(user_id, created_at)`, `status` |
| Ограничение параллелизма | `WorkerPool` + `chan` с ёмкостью |
| Graceful shutdown | `signal.NotifyContext` + `pool.Stop` |
| Повторная обработка неуспешных задач | `ResetStaleProcessing` + `ListPending` |
| Race-проверки | `go test -race ./...` — зелёный |

<!--
Акцент: «зрелость» — это не список технологий, а то, что система переживает
сбои и ведёт себя предсказуемо. Каждый пункт таблицы можно показать кодом.
-->

---

# 1. Особенности реализации

- **Session-токены:** `start` один раз показывает 64-hex токен, в БД — только
  SHA-256; `rotate` перевыпускает по действующему токену.
- **Дедупликация по содержимому:** SHA-256 транскрипции + уникальный индекс
  `(user_id, transcript_hash)` — два разных файла с одним текстом не дублируются.
- **Восстановление после сбоя:** «зависшие» `processing`-задачи возвращаются
  в `created`, `summarized` доделываются без повторного вызова LLM.
- **Локальный Whisper:** `MS_SPEECH_PROVIDER=whisper` — распознавание через
  whisper.cpp, большие WAV режутся на куски и обрабатываются параллельно.
- **Полная история статусов:** каждый переход пишется в `status_history`.

<!--
Это ответы на типичные вопросы «а что если дважды загрузить одно и то же?»,
«а что если упасть между summarized и completed?», «а как без ключей к API?».
-->

---

# 2. Архитектура: слои

```
presentation   internal/cli (cobra) — принимает команды, бизнес-логики нет
      │  вызывает use cases
      ▼
application    use cases + порты (интерфейсы)
               не знает pgx, HTTP, io.Reader в публичных сигнатурах
      │                              │
      ▼                              ▼
domain         ports               (инверсия зависимостей)
сущности,      SpeechClient, LLMClient,
статусы,       UserRepo, MeetingRepo,
ошибки         TaskRepo, ChatRepo
      ▲                              │ реализуют
      └────────────── infra ─────────┘
```

```
infra:  postgres (sqlcgen + repo-обёртки), speech (mock | whisper),
        llm (mock | openrouter), worker (pipeline)
```

<!--
Правило зависимостей: только внутрь. domain не импортирует ничего из проекта;
application импортирует domain; infra и cli импортируют application и domain.
Обратных импортов нет.
-->

---

# 2. Архитектура: поток обработки

```
load <file>
  validate → копия в uploads → TX(meetings + processing_tasks + status_history)
  → status = created                              (команда НЕ ждёт обработки)

worker (отдельный процесс, N горутин)
  ListPending / ResetStaleProcessing → MarkProcessing(tx)
  → SpeechClient.Transcribe(таймаут) → SaveTranscription(tx)
  → LLMClient.Summarize(таймаут)      → SaveSummary(tx)
  → MarkCompleted(tx)

статусы: created → processing → transcribed → summarized → completed
                                  └──────────────┴──► failed (error_message)
```

<!--
Ключевое: load только создаёт задачу в БД и сразу отвечает. Обработку
выполняет отдельный процесс worker — пользователь не блокируется.
-->

---

# 2. Почему такая архитектура

- **Инверсия зависимостей:** `application` объявляет интерфейсы, `infra` их
  реализует, `main.go` связывает. Замена `mock → whisper / openrouter` — только
  env-переменные, бизнес-логика не меняется.
- **Тестируемость:** unit-тесты работают с фейками интерфейсов, без БД и сети.
- **Заменяемость внешних API:** Speech и LLM — контракты, а не конкретные
  вендоры; `sqlcgen` не «протекает» в домен.
- **Защита данных на уровне SQL:** read-методы всегда добавляют
  `WHERE user_id = $1`, даже если сервис забудет проверить права.

```
cli ──► application ──► domain
main ──► application, infra, config
infra ──► application, domain      (инверсия: application объявляет порты)
```

<!--
Если спросят про альтернативы: плоская структура быстрее стартует, но бизнес-
логика протекает в транспорт и тестировать сложно. См. docs/DECISIONS.md ADR-1.
-->

---

# 3. Технологические решения

| Слой | Технология |
|---|---|
| Язык | Go 1.26 |
| CLI | `spf13/cobra` |
| База данных | PostgreSQL 14+ |
| Драйвер БД | `jackc/pgx/v5` + `pgxpool` |
| Генерация кода БД | `sqlc` (поверх pgx) |
| Миграции | `golang-migrate/migrate` + `embed.FS` |
| Логирование | `log/slog` (stdlib, JSON/text) |
| Тесты | `stretchr/testify`, ручные фейки |
| Speech | `mock` (default), `whisper` (локальный whisper.cpp) |
| LLM | `mock` (default), `openrouter` (OpenAI-совместимый) |

<!--
Никакого ORM и тяжёлых фреймворков — стек минимальный и предсказуемый.
-->

---

# 3. Почему именно так

- **`sqlc` вместо GORM/ent:** SQL пишется явно, компилируется в типобезопасный
  код; нужен точный контроль над `tsvector`, `ts_headline` и индексами.
- **`pgx/v5` вместо `database/sql`:** пул соединений, транзакции через
  `queries.WithTx(tx)`, нативный маппинг ошибок.
- **`whisper` локально:** распознавание без внешних API и ключей, воспроизводимо
  на защите и в CI.
- **`mock` по умолчанию:** разработка и демо без ключей/квот; переключение на
  реальный провайдер — env.
- **`slog`:** структурированные JSON-логи без секретов (ключи и тела ответов
  никогда не логируются).

<!--
Акцент для Middle: выбор сделан осознанно и зафиксирован в docs/DECISIONS.md
(ADR-1…ADR-13), а не «потому что так модно».
-->

---

# 4. Инженерная зрелость: production-ready

- **Модель статусов:** 6 статусов + `CHECK`, терминальные `completed` / `failed`;
  каждый переход — в транзакции с записью в `status_history`.
- **Транзакции:** создание «встреча + задача + история» и все переходы статусов
  атомарны (`pgxpool.Begin` + `queries.WithTx`).
- **Индексы под запросы:** GIN FTS для `find`, `(user_id, created_at DESC)` для
  `list`, `status` для выборки pending, `(task_id, created_at)` для истории.
- **Ошибки:** доменные `ErrNotFound / ErrForbidden / ErrInvalidArgument /
  ErrQueueFull`, `errors.Is/As`, `pgx.ErrNoRows → ErrNotFound`, коды выхода 1/2/3.
- **Таймауты и отмена:** `context.WithTimeout` на каждый внешний шаг, отмена по
  сигналу, отдельный контекст для финального `MarkFailed("shutdown")`.
- **Graceful shutdown:** стоп приёма новых задач → дочитывание очереди →
  `wg.Wait()` с дедлайном → `pgxpool.Close()`.

<!--
Всё это — не «на будущее», а в коде. Показать repo/task.go и cmd/main.go.
-->

---

# 4. Нагрузка и производительность

Измерено бенчмарками в этом репозитории (`make bench`):

| Бенчмарк | Результат |
|---|---|
| `WorkerPool_Throughput` — 10 000 задач, 8 воркеров | ~5.5 мс на батч ≈ 1.8 млн задач/с |
| `WorkerPool_EnqueueProcess` — постановка в очередь | ~0.49 мкс/задача, 1 alloc |
| `MeetingService_Load` — загрузка файла 1 МБ | ~2.4 мс, 20 allocs |
| `OpenAICompat_MarshalRequest` — запрос к LLM | ~0.14 мс |
| `OpenAICompat_ParseResponse` — разбор ответа LLM | ~0.97 мкс, 0 allocs |

- **Пул — не бутылочное горлышко:** очередь и воркеры прогоняют миллионы задач в
  секунду; реальный потолок — внешние Speech/LLM, и именно они ограничены
  таймаутами и параллелизмом.
- **Ошибки не валят сервис:** `TestWorkerPool_ErrorDoesNotStopOthers` — 2000 задач,
  каждая 10-я падает, обрабатываются все 2000.

<!--
Запустить live: make bench. Цифры сняты на этом ноутбуке и пересчитываются за
секунды. Акцент — производительность измерена и воспроизводима, а не абсолютные
числа.
-->

---

# 4. Данные и консистентность

```
users ──< meetings ──1:1── processing_tasks ──< status_history
                │  1:1
                ├── transcriptions   (GIN FTS)
                └── summaries        (GIN FTS)
users ──< chat_messages ──< meetings
```

- Связь встречи с пользователем, задачи с встречей, транскрипции и выжимки с
  встречей — через FK с `ON DELETE CASCADE`.
- Уникальность: `users.external_id`, `users.token_hash`,
  `processing_tasks.meeting_id`, `transcriptions.meeting_id`,
  `summaries.meeting_id`, `(user_id, transcript_hash)`.
- `status_history` хранит последовательность статусов — полный аудит жизненного
  цикла, восстанавливаемый в `status --verbose`.

<!--
Полная ER-диаграмма и планы запросов — docs/DATA_MODEL.md. На слайде — только
суть.
-->

---

# 5. Асинхронная обработка и конкурентность

Как это работает, по шагам:

1. `load <file>` только сохраняет встречу и задачу в БД со статусом `created`
   и сразу отвечает. Распознавание не ждёт.
2. Отдельный процесс `worker` раз в секунду спрашивает БД: «есть незавершённые
   задачи?» и забирает их ID.
3. Задачи разбирает фиксированное число воркеров — по умолчанию **3 штуки**.
   Больше трёх одновременно не запускается.
4. Каждая задача проходит цепочку: транскрипция → выжимка → `completed`.
   На каждый внешний шаг (Speech и LLM) навешан свой таймаут.

```
load:    файл → БД (created) → ответ          ← мгновенно
worker:  каждую секунду SELECT → 3 воркера → транскрипция → выжимка → completed
```

Если все 3 воркера заняты, новые задачи просто остаются в БД и будут взяты
на следующем круге — пользователь этого не замечает.

<!--
Подробный разбор — docs/ASYNC.md. На слайде держать простую историю: load не
ждёт, обработку делает отдельный worker, параллелизм ограничен тремя воркерами.
-->

---

# 5. Проверка конкурентного кода

Как закрыты пункты требования ТЗ:

| Пункт ТЗ | Чем проверяем | Где |
|---|---|---|
| Data race | `go test -race ./...` — зелёный | весь проект |
| Лимит параллелизма | `TestWorkerPool_LimitConcurrency` — атомарный счётчик ≤ N | `worker_pool_test.go` |
| Timeout / cancellation | `TestMock_RespectsContext`, `TestOpenAICompat_ContextCanceled(_MidFlight)` | `speech`, `llm` |
| Гонки на закрытии канала | `TestWorkerPool_ConcurrentEnqueueStop`, `_Stop_Idempotent`, `_Enqueue_AfterStop` | `worker_pool_test.go` |

Фактический прогон в этой репозитории:

```text
$ go test -race ./...
ok  .../internal/application   (cached)
ok  .../internal/cli            1.020s
ok  .../internal/config         1.017s
ok  .../internal/domain         1.019s
ok  .../internal/infra/llm      (cached)
ok  .../internal/infra/speech   6.069s
ok  .../internal/worker         1.022s
```

Timeout отдельным тестом по имени не выделен: таймауты задаются
`context.WithTimeout` на каждый шаг, а проверяются теми же тестами отмены —
отмена контекста обязана прервать `Transcribe`/`Summarize`.

<!--
Показать вывод live, а не только слайд. go test ./... и go vet ./... тоже зелёные.
-->

---

# 6. Демонстрация: use-case 1 — загрузка и обработка

```bash
./bin/voice-assistant --user alice start            # токен один раз
TOKEN=...

./bin/voice-assistant worker                        # фоновый обработчик
./bin/voice-assistant --token "$TOKEN" load ./testdata/sample.txt
# meeting_id: 3a2b5c7d-...
# status: created                                   # вернулся сразу

./bin/voice-assistant --token "$TOKEN" status 3a2b5c7d-... --watch
# created → processing → transcribed → summarized → completed

./bin/voice-assistant --token "$TOKEN" get 3a2b5c7d-...
# полный текст транскрипции
```

Показать: `load` не ждёт обработки, статусы сменяются в фоне, `get` отдаёт
только свою встречу.

<!--
MS_MOCK_SPEECH_DELAY=2s и MS_MOCK_LLM_DELAY=1s дают видимые промежуточные
статусы. При желании — провайдер whisper на реальном аудио.
-->

---

# 6. Демонстрация: use-case 2 — поиск и чат

```bash
./bin/voice-assistant --token "$TOKEN" list --limit 10
# ID  CREATED  STATUS  SUMMARY

./bin/voice-assistant --token "$TOKEN" find "Полет"
# tsvector('simple') + GIN, ts_headline → сниппет

./bin/voice-assistant --token "$TOKEN" chat 3a2b5c7d-... "о чем встреча?"
# Q: о чем встреча?
# A: <выжимка + ответ по контексту встречи>
```

Показать: полнотекстовый поиск с учётом прав доступа, вопрос к LLM строго по
материалам одной встречи, пара вопрос-ответ сохраняется в `chat_messages`.

<!--
find поддерживает websearch_to_tsquery: OR, -слово, "точная фраза".
chat требует статус completed — это осознанный гейт.
-->

---

# 6. Демонстрация: use-case 3 — разграничение и ошибки

```bash
./bin/voice-assistant --user bob start            # второй пользователь
BOB_TOKEN=...

./bin/voice-assistant --token "$BOB_TOKEN" status 3a2b5c7d-...
# meeting 3a2b5c7d-... not found                  # exit 1 (не forbidden)

printf '{"fail":true,"fail_message":"mock failure"}' > testdata/fail.json
./bin/voice-assistant --token "$TOKEN" load ./testdata/fail.json
./bin/voice-assistant --token "$TOKEN" status <id>
# status: failed
# error: speech: mock failure
```

Показать: чужая встреча не видна (`ErrNotFound`, не раскрываем существование),
ошибка внешнего клиента сохраняется в `error_message`, приложение не падает.

<!--
Опционально — graceful shutdown: load → Ctrl+C, новые задачи не принимаются,
текущие завершаются или переводятся в failed("shutdown").
-->

---

# 7. Потенциал проекта

**Ближайший горизонт**
- Интеграционные тесты с PostgreSQL (`TEST_DATABASE_URL`, 16 сценариев уже
  описаны в `TESTING.md`).
- Retry-политика с backoff для `failed`-задач (поле `attempts` уже есть).
- Полный web-UI / Telegram-бот поверх того же `application`-слоя.

**Дальнейшее развитие**
- Очередь сообщений (RabbitMQ/Kafka) и горизонтальное масштабирование воркеров.
- Семантический поиск / embeddings вместо чистого FTS.
- Стриминг транскрипции и инкрементальная обработка длинных встреч.
- Метрики Prometheus, трейсинг, S3 для загруженных файлов.

<!--
Акцент: рост не ломает архитектуру — transport, storage и внешние клиенты уже
за интерфейсами, добавляются новые адаптеры.
-->

---

# 8. Что дал курс

**Прокачанные навыки**
- Проектирование многослойного Go-сервиса: domain / application / infra / CLI,
  инверсия зависимостей, порты и адаптеры.
- Конкурентность: worker pool, каналы, `context`, лимиты параллелизма,
  graceful shutdown, `go test -race`.
- Работа с PostgreSQL: схема, миграции, транзакции, индексы, полнотекстовый
  поиск, `sqlc`.
- Инженерная зрелость: обработка ошибок, структурированные логи, тестирование,
  восстанавливаемость после сбоев.

**Что стало понятнее на практике**
- Как менять внешние интеграции (Speech/LLM) без изменения бизнес-логики.
- Как готовить проект к защите: ADR, демо-сценарий, воспроизводимые проверки.

<!--
ЗАПОЛНИТЬ ЛИЧНО: добавь 2–3 своих пункта — модули, воркшопы, коммуникация с
ментором, что было самым ценным. Слайд должен звучать от первого лица.
-->

---

# 9. Вопросы и ответы

Спасибо за внимание!

Буду рад ответить на вопросы:
- по архитектуре и заменяемости клиентов;
- по конкурентности, таймаутам и graceful shutdown;
- по данным, транзакциям и поиску;
- по тестам и плану интеграционных проверок.

Репозиторий и документация: `docs/*.md`

<!--
Держать под рукой FAQ из docs/DEMO.md: почему sqlc, почему mock по умолчанию,
почему ErrNotFound вместо ErrForbidden, как восстановиться после summarized.
-->

---

# Резерв: частые вопросы

- **Почему `sqlc`, а не GORM?** Нужен явный SQL для `ts_headline`,
  `websearch_to_tsquery` и контроля индексов; `sqlc` компилирует SQL в
  типобезопасный код поверх pgx.
- **Почему `mock` по умолчанию?** Разработка и тесты без ключей; реальные
  провайдеры включаются env без изменения бизнес-логики.
- **Почему `ErrNotFound`, а не `ErrForbidden`?** Не подтверждаем существование
  чужих объектов по ID.
- **Что при падении между `summarized` и `completed`?** На рестарте воркер
  увидит `summarized` и выполнит только `MarkCompleted`, без повторного вызова LLM.
- **Сколько задач обрабатывается одновременно?** `MS_WORKER_CONCURRENCY`
  (default 3); сверх очереди задачи остаются в БД.

<!--
Резервный слайд — открывать только если задают эти вопросы.
-->

---

# Приложение: полнотекстовый поиск — SQL и индексы

Цепочка: `cli/find` → `MeetingService.Search` → `MeetingRepo.Search` →
`sqlcgen.SearchMeetings` → PostgreSQL. Это один SQL-запрос, а не поход по
строкам в Go.

Ищутся `transcriptions.text` и `summaries.text`, обе с функциональным
GIN-индексом:

```sql
CREATE INDEX idx_transcriptions_fts
    ON transcriptions USING GIN (to_tsvector('simple', text));
CREATE INDEX idx_summaries_fts
    ON summaries USING GIN (to_tsvector('simple', text));
```

Запрос (`queries/meetings.sql`):

```sql
SELECT m.id, m.title, m.created_at, t.status,
       ts_headline('simple', COALESCE(s.text, tr.text),
                   websearch_to_tsquery('simple', $2::text),
                   'MaxFragments=1,MinWords=5,MaxWords=15')::text AS snippet
FROM meetings m
JOIN processing_tasks t ON t.meeting_id = m.id
LEFT JOIN summaries s   ON s.meeting_id = m.id
LEFT JOIN transcriptions tr ON tr.meeting_id = m.id
WHERE m.user_id = $1
  AND (to_tsvector('simple', COALESCE(s.text, '')) @@ websearch_to_tsquery('simple', $2::text)
    OR to_tsvector('simple', COALESCE(tr.text, '')) @@ websearch_to_tsquery('simple', $2::text))
ORDER BY m.created_at DESC
LIMIT 50;
```

<!--
`to_tsvector` раскладывает текст на лексемы заранее — `@@` работает по GIN,
без полного скана. `user_id = $1` зашивает разграничение прав прямо в запрос.
-->

---

# Приложение: полнотекстовый поиск — детали

- **Синтаксис запроса** — `websearch_to_tsquery`: поддерживает `OR`,
  минус-слова (`-слово`) и `"точную фразу"`. В CLI слова склеиваются пробелом.
- **Совпадение** — оператор `@@` по `OR` между выжимкой и транскрипцией:
  встреча найдётся, если слово есть хотя бы в одном тексте.
- **Сниппет** — `ts_headline` по `COALESCE(s.text, tr.text)`: выжимка
  приоритетнее, один фрагмент 5–15 слов, найденные слова подсвечиваются.
- **Права** — `WHERE m.user_id = $1`; чужие встречи не попадают в выборку
  ни при каких условиях.
- **`sqlc`-нюансы** — `$2::text` и `ts_headline(...)::text`, чтобы параметр
  пришёл строкой, а `Snippet` сгенерировался как `string`, а не `interface{}`.
- **`simple`, а не `russian`** — нет стемминга и зависимости от локали;
  цена — точные словоформы («бюджет» ≠ «бюджета»). Переход на `russian` —
  одна миграция + пересоздание индекса (ADR-6).

Пользовательский контракт: `find "Полет"` → `ID / CREATED / STATUS / SNIPPET`;
пустой запрос — exit 2, нет результатов — пустая таблица с exit 0.

<!--
Открывать, когда на защите просят «расскажи подробнее, как устроен поиск».
-->
