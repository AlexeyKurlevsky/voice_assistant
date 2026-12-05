# Meeting Assistant

Backend-сервис для загрузки, асинхронной обработки и поиска материалов встреч.
Принимает аудио-/тестовый файл, получает транскрипцию через speech-клиент,
краткую выжимку через LLM-клиент, сохраняет результаты в PostgreSQL и позволяет
искать по ним и задавать уточняющие вопросы.

Демонстрирует инженерные практики уровня Middle Go-разработчика:
чистое разделение слоёв, заменяемость внешних интеграций, конкурентную
обработку с ограничением, транзакции, context-aware таймауты, graceful
shutdown, структурированное логирование, unit- и интеграционные тесты.

---

## Возможности

| Команда | Назначение |
|---|---|
| `start` | Регистрация пользователя по `--user` |
| `load <path>` | Загрузка файла встречи и создание задачи (дедупликация по SHA-256 транскрипции) |
| `worker` | Отдельный фоновый процесс, который забирает задачи из БД |
| `list` | Список встреч пользователя со статусом и выжимкой |
| `status <id>` | Детальный статус обработки (даты, ошибка) |
| `get <id>` | Полная транскрипция встречи |
| `find <keyword>` | Полнотекстовый поиск по встречам пользователя |
| `chat <id> <text>` | Вопрос к LLM по материалам одной встречи |

Дополнительно:
- отдельный фоновый воркер с ограниченной конкурентностью (`N` задач);
- таймауты на каждый шаг обработки;
- graceful shutdown с корректной остановкой фоновых задач;
- разграничение данных: пользователь видит только свои встречи;
- смена провайдера speech/LLM через env без изменения бизнес-логики.

---

## Аутентификация

Аутентификация — по session-токену:

```bash
# первый раз: получить токен (показывается один раз)
$ voice-assistant start --user alice
user_id: ...
token: 7c3aed...

# сохранить в файл (рекомендуется chmod 600)
$ echo "7c3aed..." > ~/.voice-assistant-token
$ chmod 600 ~/.voice-assistant-token

# дальше — без флагов, токен подхватится автоматически
$ voice-assistant list

# или явно
$ voice-assistant --token 7c3aed... list
```

## Статусы обработки

```
created ──► processing ──► transcribed ──► summarized ──► completed
                │
                └──► failed
```

| Статус | Что означает | Кто переводит |
|---|---|---|
| `created` | Встреча и задача созданы в одной транзакции | `MeetingService.Load` |
| `processing` | Воркер взял задачу | `WorkerPool` |
| `transcribed` | Транскрипция сохранена в БД | `WorkerPool` после `SpeechClient.Transcribe` |
| `summarized` | Краткая выжимка сохранена в БД | `WorkerPool` после `LLMClient.Summarize` |
| `completed` | Все материалы консистентны, встреча доступна для `get`/`find`/`chat` | `WorkerPool` финальным `UPDATE` |
| `failed` | Ошибка на любом шаге; текст в `error_message` | `WorkerPool` при `err` |

Полное описание модели — в [`docs/STATUS_MODEL.md`](docs/STATUS_MODEL.md).

---

## Быстрый старт

Требования: Go 1.26+ (см. `go.mod`), PostgreSQL 14+.

```bash
git clone <repo> && cd voice-assistant
cp .env.example .env                       # отредактировать MS_DB_DSN
make build

createdb voice_assistant
make migrate-up

# регистрация: токен показывается один раз
./bin/voice-assistant --user alice start
# сохраните token из вывода
./bin/voice-assistant worker &     # фоновый обработчик задач из БД
./bin/voice-assistant --token "$TOKEN" load ./testdata/sample.txt
./bin/voice-assistant --token "$TOKEN" list
./bin/voice-assistant --token "$TOKEN" status <meeting_id>
./bin/voice-assistant --token "$TOKEN" get <meeting_id>
./bin/voice-assistant --token "$TOKEN" find "бюджет"
./bin/voice-assistant --token "$TOKEN" chat <meeting_id> "какие сроки обсудили?"
```

### Пример вывода

```bash
$ voice-assistant --token "$TOKEN" list
ID          CREATED              STATUS      SUMMARY
3a2b5c7d   2026-11-25 10:12:03  completed   Обсудили бюджет Q1, сроки релиза...
5f8d9e1a   2026-11-25 10:14:41  processing  —
```

```bash
$ voice-assistant --token "$TOKEN" status 5f8d9e1a
meeting_id:       5f8d9e1a
status:           failed
created_at:       2026-11-25 10:15:02
updated_at:       2026-11-25 10:15:09
error:            speech: mock failure (as requested)
```

```bash
$ voice-assistant --token "$TOKEN" find "бюджет"
ID          CREATED              STATUS      SNIPPET
3a2b5c7d   2026-11-25 10:12:03  completed   ...обсудили <бюджет> Q1 и сроки...
```

---

## Локальное распознавание речи (Whisper)

Провайдер `whisper` использует локальный whisper.cpp — внешние API и ключи
не нужны. Включение через env:

```bash
MS_SPEECH_PROVIDER=whisper
MS_WHISPER_BINARY=whisper-cli        # путь к бинарнику или имя из PATH
MS_WHISPER_MODEL=tiny                # модель (см. ниже)
MS_WHISPER_MODELS_DIR=./data/models  # каталог с ggml-<model>.bin
MS_WHISPER_LANG=ru                   # ru | en | auto
MS_WHISPER_CHUNK_DURATION=10m        # нарезать большой WAV на куски (0 — выключено)
MS_WHISPER_CHUNK_CONCURRENCY=2       # сколько кусков распознавать параллельно
```

Модели, от лёгкой к тяжёлой: `tiny` (по умолчанию), `base`, `small`,
`medium`, `large-v3`. Легче — быстрее и меньше памяти, тяжелее — точнее.

### Скачивание и запуск

```bash
# 1. Собрать whisper.cpp (требуются cmake и C++ компилятор)
git clone https://github.com/ggerganov/whisper.cpp
cd whisper.cpp
cmake -B build
cmake --build build --config Release

# 2. Скачать модель (tiny ~75 МБ; base ~142 МБ; small ~466 МБ;
#    medium ~1.5 ГБ; large-v3 ~2.9 ГБ)
./models/download-ggml-model.sh tiny

# 3. Положить модель туда, куда смотрит сервис (из whisper.cpp:
#    .. = корень проекта voice_assistant)
mkdir -p ../data/models
cp models/ggml-tiny.bin ../data/models/

# 4. Сделать бинарник доступным (или указать полный путь в MS_WHISPER_BINARY)
sudo ln -s "$(pwd)/build/bin/whisper-cli" /usr/local/bin/whisper-cli
```

После этого обычный поток: `load <audio>` создаёт задачу, `worker` распознаёт
её локально через whisper.cpp.

### Ограничения

- Базовая сборка whisper.cpp принимает только 16-битный WAV (16 кГц, mono).
  Для mp3/m4a/ogg/flac либо соберите whisper.cpp с ffmpeg
  (`cmake -B build -DWHISPER_FFMPEG=ON`), либо сконвертируйте заранее:
  `ffmpeg -i in.mp3 -ar 16000 -ac 1 -c:a pcm_s16le out.wav`.
- Распознавание идёт локально на CPU: чем тяжелее модель, тем больше RAM
  и дольше обработка одного файла. `tiny` — самая быстрая, но наименее
  точная; для русского лучше `base`/`small` с `MS_WHISPER_LANG=ru`.
- Большой несжатый PCM WAV (длиннее `MS_WHISPER_CHUNK_DURATION`)
  автоматически режется на куски, которые распознаются параллельно, а
  затем склеиваются по порядку. Для длинных вебинаров поднимите
  `MS_SPEECH_TIMEOUT` (например, до `30m`).
- Файл модели скачивается вручную и в репозиторий не входит. Если его нет,
  задача уходит в `failed` с ошибкой `model file not found`.

---

## Документация

| Документ | Содержание |
|---|---|
| [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) | Слои, зависимости, потоки, ошибки, конкурентность, sqlc |
| [`docs/STATUS_MODEL.md`](docs/STATUS_MODEL.md) | Модель статусов, гарантии переходов |
| [`docs/DATA_MODEL.md`](docs/DATA_MODEL.md) | ER-схема, индексы, транзакции, связь с sqlc |
| [`docs/COMMANDS.md`](docs/COMMANDS.md) | Контракт CLI, коды возврата |
| [`docs/CONFIGURATION.md`](docs/CONFIGURATION.md) | Переменные окружения |
| [`docs/TESTING.md`](docs/TESTING.md) | Unit / integration / race |
| [`docs/DECISIONS.md`](docs/DECISIONS.md) | ADR по ключевым решениям |
| [`docs/DEMO.md`](docs/DEMO.md) | Сценарий демонстрации |

---

## Технологический стек

| Слой | Технология |
|---|---|
| Язык | Go 1.23+ |
| CLI | `spf13/cobra` |
| База | PostgreSQL 14+ |
| Драйвер | `jackc/pgx/v5` + `pgxpool` |
| Генерация кода БД | `sqlc` (dev-time, поверх `pgx/v5`) |
| Миграции | `golang-migrate/migrate` + `embed.FS` |
| Логи | `log/slog` (stdlib) |
| Тесты | `stretchr/testify` |
| Speech | `mock` (по умолчанию), `whisper` (локальный whisper.cpp) |
| LLM | `mock` (по умолчанию), `openrouter` (OpenAI-совместимый) |

---

## Makefile

```
make build              # сборка ./bin/voice-assistant
make run                # go run ./cmd/voice-assistant
make test               # unit-тесты
make test-race          # go test -race ./...
make profile-cpu        # бенчмарки + CPU-профиль (go tool pprof)
make profile-mem        # бенчмарки + memory-профиль (go tool pprof)
make migrate-up         # golang-migrate up
make migrate-down       # golang-migrate down
make sqlc               # sqlc generate
make sqlc-check         # sqlc diff (падает, если sqlcgen устарел)
make lint               # go vet
```

---

# Пример работы

<video controls width="720">
  <source src="https://cdn.jsdelivr.net/gh/AlexeyKurlevsky/voice_assistant@deve/voice_assistant" type="video/webm">
</video>
