package speech

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// defaultWhisperModelsDir — каталог моделей по умолчанию.
// Относительные пути разрешаются от рабочей директории процесса,
// так же как MS_UPLOAD_DIR (./data/uploads).
const defaultWhisperModelsDir = "./data/models"

// Whisper — локальное распознавание речи через whisper.cpp (whisper-cli).
//
// Внешние API не используются: аудио передаётся локальному бинарнику
// whisper-cli, а результат читается из сгенерированного .txt-файла.
// Модель задаётся именем (tiny/base/small/...) или путём к .bin-файлу.
type Whisper struct {
	binary string
	model  string // разрешённый путь к файлу модели
	lang   string
}

// NewWhisper собирает клиент локального whisper.cpp.
//
// model — имя модели без разделителей пути (tiny, base, small, medium,
// large-v3, ...), которое резолвится в <modelsDir>/ggml-<model>.bin,
// либо путь к .bin (относительный или абсолютный) — используется как есть.
// Пустая lang заменяется на "ru".
func NewWhisper(binary, model, modelsDir, lang string) (*Whisper, error) {
	binary = strings.TrimSpace(binary)
	model = strings.TrimSpace(model)
	lang = strings.TrimSpace(lang)

	if binary == "" {
		return nil, fmt.Errorf("whisper: binary path is required (MS_WHISPER_BINARY)")
	}
	if model == "" {
		return nil, fmt.Errorf("whisper: model is required (MS_WHISPER_MODEL)")
	}
	if lang == "" {
		lang = "ru"
	}
	if modelsDir == "" {
		modelsDir = defaultWhisperModelsDir
	}

	return &Whisper{
		binary: binary,
		model:  resolveModelPath(model, modelsDir),
		lang:   lang,
	}, nil
}

// resolveModelPath превращает имя модели в путь к файлу. Если в значении
// есть разделитель пути — считаем его путём и возвращаем без изменений.
func resolveModelPath(model, modelsDir string) string {
	if strings.ContainsAny(model, `/\`) {
		return model
	}
	return filepath.Join(modelsDir, "ggml-"+model+".bin")
}

// Transcribe сохраняет аудио во временный файл, запускает whisper-cli
// и возвращает текст без таймкодов. Отмена ctx прерывает процесс.
func (w *Whisper) Transcribe(ctx context.Context, filename string, r io.Reader) (string, error) {
	if _, err := os.Stat(w.model); err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf(
				"whisper: model file not found: %s (скачайте модель whisper.cpp, например models/download-ggml-model.sh)",
				w.model)
		}
		return "", fmt.Errorf("whisper: model: %w", err)
	}

	dir, err := os.MkdirTemp("", "voice-assistant-whisper-*")
	if err != nil {
		return "", fmt.Errorf("whisper: temp dir: %w", err)
	}
	defer os.RemoveAll(dir)

	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		ext = ".wav"
	}
	input, err := os.CreateTemp(dir, "input-*"+ext)
	if err != nil {
		return "", fmt.Errorf("whisper: temp input: %w", err)
	}
	if _, err := io.Copy(input, r); err != nil {
		_ = input.Close()
		return "", fmt.Errorf("whisper: write input: %w", err)
	}
	if err := input.Close(); err != nil {
		return "", fmt.Errorf("whisper: close input: %w", err)
	}

	outBase := filepath.Join(dir, "out")
	cmd := exec.CommandContext(ctx, w.binary,
		"-m", w.model,
		"-f", input.Name(),
		"-l", w.lang,
		"-nt",
		"-otxt",
		"-of", outBase,
	)

	var stderr bytes.Buffer
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 2048 {
			msg = msg[len(msg)-2048:]
		}
		return "", fmt.Errorf("whisper: run %s: %w: %s", w.binary, err, msg)
	}

	text, err := os.ReadFile(outBase + ".txt")
	if err != nil {
		return "", fmt.Errorf("whisper: read output: %w", err)
	}
	out := strings.TrimSpace(string(text))
	if out == "" {
		return "", fmt.Errorf("whisper: empty transcription output")
	}
	return out, nil
}
