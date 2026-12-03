# Конфигурация

Документ описывает переменные окружения, их дефолты, валидацию и порядок
загрузки.

---

## 1. Порядок загрузки

1. Значения по умолчанию (в коде `config.Load`).
2. Файл `.env` (или путь из `--config`), если существует.
3. Переменные окружения процесса — **перекрывают** `.env`.

Это стандартный приоритет: удобно держать дефолты в `.env` для разработки,
а в CI/проде передавать значения через env без изменения файла.

Для загрузки `.env` используется `github.com/joho/godotenv` (не перезаписывает
уже установленные переменные). Логика загрузки инкапсулирована в `config`:
`config.Load()` читает `.env` из текущей директории; тесты используют
`config.LoadWithOptions(LoadOptions{EnvFile: ""})` — только `os.Getenv`,
без файловой системы.
---

## 2. Переменные

### 2.1. База данных

| Переменная | Обязательно | По умолчанию | Описание |
|---|---|---|---|
| `MS_DB_DSN` | **да** | — | DSN PostgreSQL, например `postgres://ms:ms@localhost:5432/ms?sslmode=disable`. |
| `MS_DB_MAX_CONNS` | нет | `10` | Максимум соединений в `pgxpool`. |
| `MS_MIGRATE_ON_START` | нет | `true` | Применять миграции при старте `main.go`. В проде — `false`. |

Если `MS_DB_DSN` пуст — `config.Load` возвращает ошибку, приложение
не стартует.

### 2.2. Файлы

| Переменная | Обязательно | По умолчанию | Описание |
|---|---|---|---|
| `MS_UPLOAD_DIR` | нет | `./data/uploads` | Каталог для временных копий загруженных файлов. Создаётся при загрузке; копия удаляется после сохранения транскрипции в БД. |
| `MS_MAX_UPLOAD_BYTES` | нет | `104857600` (100 MiB) | Максимальный размер загружаемого файла. |

### 2.3. Обработка

| Переменная | Обязательно | По умолчанию | Описание |
|---|---|---|---|
| `MS_WORKER_CONCURRENCY` | нет | `3` | Число воркеров-горутин. Должно быть > 0. |
| `MS_JOB_QUEUE_CAPACITY` | нет | `100` | Ёмкость канала `jobs`. Должно быть > 0. |
| `MS_WORKER_POLL_INTERVAL` | нет | `1s` | Интервал опроса БД на новые задачи. Должен быть > 0. |
| `MS_TASK_LEASE` | нет | `5m` | Срок владения `processing`-задачей; после истечения её можно восстановить. Должен быть > 0. |
| `MS_SHUTDOWN_TIMEOUT` | нет | `10s` | Максимальное время на graceful shutdown. |

**Связь `WorkerConcurrency` и `JobQueueCapacity`.** Общее число «в полёте»
задач в памяти воркера — `WorkerConcurrency + JobQueueCapacity`. При дефолтах —
103. Задачи сверх этого остаются в БД и подхватываются следующим опросом,
поэтому `load` не получает ошибку переполнения.

### 2.4. Таймауты

| Переменная | По умолчанию | Описание |
|---|---|---|
| `MS_SPEECH_TIMEOUT` | `120s` | Таймаут на один вызов `SpeechClient.Transcribe`. |
| `MS_LLM_TIMEOUT` | `60s` | Таймаут на один вызов `LLMClient.Summarize` / `Answer`. |

Для локального `whisper` на больших аудио `MS_SPEECH_TIMEOUT` обычно
поднимают (например, до `30m`) — это таймаут на весь вызов транскрипции,
включая параллельную обработку кусков (см. ниже).

HTTP-клиент `OpenAICompat` не навешивает собственный deadline — он управляется
переданным `context.Context` (воркер уже оборачивает вызов в
`context.WithTimeout` с `MS_LLM_TIMEOUT`).

### 2.5. Провайдеры

| Переменная | Обязательно | По умолчанию | Допустимые значения |
|---|---|---|---|
| `MS_SPEECH_PROVIDER` | нет | `mock` | `mock`, `whisper` |
| `MS_LLM_PROVIDER` | нет | `mock` | `mock`, `openrouter` |

#### `MS_SPEECH_PROVIDER=mock`

Не требует ключей. Возвращает заранее подготовленную транскрипцию:
- для `.txt` — содержимое файла как есть;
- для `.json` — поле `"transcription"` из JSON;
- для аудио — фиксированная заглушка с именем файла.

Дополнительная задержка эмулирует реальный вызов:
`MS_MOCK_SPEECH_DELAY` (по умолчанию `2s`). Нужна, чтобы `status` успевал
показать промежуточные состояния.

#### `MS_SPEECH_PROVIDER=whisper`

Локальное распознавание речи через whisper.cpp — внешние API не
используются. `SpeechClient.Transcribe` сохраняет аудио во временный файл,
запускает `whisper-cli` и читает текстовый результат.

| Переменная | Обязательно | По умолчанию | Описание |
|---|---|---|---|
| `MS_WHISPER_BINARY` | нет | `whisper-cli` | Путь к бинарнику whisper.cpp (или имя из `PATH`). |
| `MS_WHISPER_MODEL` | нет | `tiny` | Имя модели (`tiny`, `base`, `small`, `medium`, `large-v3`, …) либо путь к `.bin`. |
| `MS_WHISPER_MODELS_DIR` | нет | `./data/models` | Каталог с файлами `ggml-<model>.bin` (для значения-имени). |
| `MS_WHISPER_LANG` | нет | `ru` | Язык (`ru`, `en`, `auto`, …). |
| `MS_WHISPER_CHUNK_DURATION` | нет | `0` (выключено) | Длина одного куска при нарезке большого несжатого PCM WAV. |
| `MS_WHISPER_CHUNK_CONCURRENCY` | нет | `2` | Сколько кусков распознавать одновременно. |

`MS_WHISPER_MODEL=tiny` — самая лёгкая модель; потяжелее и точнее —
`base`, `small`, `medium`, `large-v3`. Если передать путь с разделителем
(например `models/ggml-base.bin` или абсолютный путь), он используется
напрямую. Модель скачивается отдельно скриптом whisper.cpp
(`models/download-ggml-model.sh tiny`). Без ffmpeg-сборки whisper.cpp
принимает 16-битный WAV (16 кГц, mono) — аудио других форматов нужно
предварительно конвертировать, например:
`ffmpeg -i in.mp3 -ar 16000 -ac 1 -c:a pcm_s16le out.wav`.

#### Нарезка больших WAV

Если `MS_WHISPER_CHUNK_DURATION > 0`, `Whisper.Transcribe` для несжатого
PCM WAV длиннее одного куска режет файл на части прямо в воркере (без
ffmpeg и без изменений в БД), распознаёт их параллельно с ограничением
`MS_WHISPER_CHUNK_CONCURRENCY` и склеивает тексты в порядке исходного аудио.
Форматы, которые нельзя нарезать без перекодирования (mp3, m4a, ogg,
flac, не-PCM WAV и т. п.),
обрабатываются целиком одним вызовом whisper-cli.

#### `MS_LLM_PROVIDER=mock`

Не требует ключей. Для `Summarize` возвращает фиксированную выжимку
на основе первых 200 символов транскрипции. Для `Answer` — фиксированный
ответ с эхом вопроса. Задержка — `MS_MOCK_LLM_DELAY` (по умолчанию `1s`).

#### `MS_LLM_PROVIDER=openrouter`

Реальная реализация — универсальная OpenAI-совместимая обёртка
(`infra/llm/openai_compat.go`): один и тот же код работает с OpenRouter
и любым другим OpenAI-совместимым API. Модель задаётся конфигом, поэтому
смена модели — это только env, без изменения кода.

| Переменная | Обязательно при `openrouter` | Описание |
|---|---|---|
| `MS_LLM_BASE_URL` | нет | Базовый URL OpenAI-совместимого API. По умолчанию `https://openrouter.ai/api/v1`; для DeepSeek — `https://api.deepseek.com`. |
| `MS_LLM_API_KEY` | да | Bearer-ключ. |
| `MS_LLM_MODEL` | да | Модель, например `deepseek-chat` (DeepSeek) или `deepseek/deepseek-chat` (OpenRouter). |

Если ключ или модель пусты — `config.Load` возвращает ошибку.

### 2.6. Логирование

| Переменная | По умолчанию | Допустимые значения |
|---|---|---|
| `MS_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `MS_LOG_FORMAT` | `json` | `json`, `text` |

`text` удобен для локальной разработки, `json` — для сбора логов.

**Что не логируется никогда:** `MS_WHISPER_API_KEY`, `MS_LLM_API_KEY`,
содержимое транскрипций, тела ответов внешних API.

---

### 2.7. Аутентификация

| Переменная | Обязательно | По умолчанию | Описание |
|---|---|---|---|
| `MS_TOKEN` | нет | — | Session-токен. Если не задан, CLI читает `~/.voice-assistant-token` |
| `--token` (флаг) | — | из `MS_TOKEN` / файла | Переопределяет все источники |

Порядок источников: `--token` → `MS_TOKEN` → `~/.voice-assistant-token` → пусто.

`start --user alice` не требует токена. `rotate` требует (для подтверждения).
Все остальные команды — обязателен.

## 3. Валидация

`config.Load` проверяет:

| Условие | Результат |
|---|---|
| `MS_DB_DSN` пуст | ошибка |
| `MS_WORKER_CONCURRENCY <= 0` | ошибка |
| `MS_JOB_QUEUE_CAPACITY <= 0` | ошибка |
| `MS_SHUTDOWN_TIMEOUT <= 0` | ошибка |
| `MS_MAX_UPLOAD_BYTES <= 0` | ошибка |
| `MS_SPEECH_TIMEOUT <= 0` или `MS_LLM_TIMEOUT <= 0` | ошибка |
| `MS_WHISPER_CHUNK_DURATION < 0` | ошибка |
| `MS_WHISPER_CHUNK_CONCURRENCY <= 0` | ошибка |
| `MS_SPEECH_PROVIDER` ∉ {mock, whisper} | ошибка |
| `MS_LLM_PROVIDER` ∉ {mock, openrouter} | ошибка |
| `llm=openrouter`, но ключ/модель пусты | ошибка |

При любой ошибке — сообщение `config: <detail>` и выход с кодом 3.

`MS_LOG_LEVEL`/`MS_LOG_FORMAT` не валидируются жёстко — невалидные значения
деградируют к дефолтам в логгере.

---

## 4. `.env.example`

```dotenv
# --- База данных ---
MS_DB_DSN=postgres://ms:ms@localhost:5432/ms?sslmode=disable
MS_DB_MAX_CONNS=10
MS_MIGRATE_ON_START=true

# --- Файлы ---
MS_UPLOAD_DIR=./data/uploads
MS_MAX_UPLOAD_BYTES=104857600

# --- Обработка ---
MS_WORKER_CONCURRENCY=3
MS_JOB_QUEUE_CAPACITY=100
MS_SHUTDOWN_TIMEOUT=10s

# --- Таймауты внешних шагов ---
MS_SPEECH_TIMEOUT=30m
MS_LLM_TIMEOUT=180s

# --- Провайдеры ---
MS_SPEECH_PROVIDER=mock
MS_LLM_PROVIDER=mock

# --- Speech: mock ---
MS_MOCK_SPEECH_DELAY=2s

# --- Speech: локальный whisper.cpp ---
MS_WHISPER_BINARY=whisper-cli
MS_WHISPER_MODEL=tiny
MS_WHISPER_MODELS_DIR=./data/models
MS_WHISPER_LANG=ru
MS_WHISPER_CHUNK_DURATION=10m
MS_WHISPER_CHUNK_CONCURRENCY=2

# --- LLM: OpenRouter ---
MS_LLM_BASE_URL=https://openrouter.ai/api/v1
MS_LLM_API_KEY=
MS_LLM_MODEL=
MS_MOCK_LLM_DELAY=1s

# --- Аутентификация ---
# MS_TOKEN=<session-токен>

# --- Логи ---
MS_LOG_LEVEL=info
MS_LOG_FORMAT=text
```

Для переключения LLM на реальный провайдер нужно задать
`MS_LLM_API_KEY`/`MS_LLM_MODEL` и поставить
`MS_LLM_PROVIDER=openrouter`.

---

## 5. Конфигурация в тестах

Unit-тесты не читают env: `config` передаётся в сервисы как структура,
тесты создают её вручную.

Интеграционные тесты читают только `TEST_DATABASE_URL`:

```bash
export TEST_DATABASE_URL="postgres://ms:ms@localhost:5432/ms_test?sslmode=disable"
make test-integration
```

Если переменная не установлена — интеграционные тесты делают `t.Skip`.
Это позволяет гонять `go test ./...` без подготовки БД.

---

## 6. Что заменить для перехода на реальные провайдеры

1. LLM: установить `MS_LLM_PROVIDER=openrouter`, `MS_LLM_API_KEY`
   и `MS_LLM_MODEL` (OpenAI-совместимая обёртка уже реализована).
2. Speech: установить `MS_SPEECH_PROVIDER=whisper` и указать
   `MS_WHISPER_BINARY`/`MS_WHISPER_MODEL` (локальный whisper.cpp).
3. Перезапустить приложение.

Бизнес-логика, миграции, CLI и тесты не меняются — это прямое следствие
инверсии зависимостей (`application/ports.go`).
