package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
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
//
// Большие несжатые PCM WAV режутся на куски (chunkDuration), куски
// распознаются параллельно (chunkConcurrency), результат склеивается
// в порядке исходного аудио.
type Whisper struct {
	binary string
	model  string // разрешённый путь к файлу модели
	lang   string

	chunkDuration    time.Duration
	chunkConcurrency int
	log              *slog.Logger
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
		binary:           binary,
		model:            resolveModelPath(model, modelsDir),
		lang:             lang,
		chunkConcurrency: 1,
	}, nil
}

// SetChunking включает нарезку больших WAV: duration — длина одного куска,
// concurrency — сколько кусков распознавать одновременно. duration <= 0
// отключает нарезку; concurrency <= 0 заменяется на 1.
func (w *Whisper) SetChunking(duration time.Duration, concurrency int) {
	if duration < 0 {
		duration = 0
	}
	if concurrency <= 0 {
		concurrency = 1
	}
	w.chunkDuration = duration
	w.chunkConcurrency = concurrency
}

// SetLogger подключает структурированный логгер для прогресса нарезки.
// nil отключает логирование.
func (w *Whisper) SetLogger(log *slog.Logger) {
	w.log = log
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

	chunks, err := w.chunkIfNeeded(input.Name(), dir)
	if err != nil {
		return "", err
	}

	if len(chunks) == 0 {
		if w.log != nil {
			w.log.Info("whisper: transcribe single file begin", "file", filename)
		}
		text, err := w.run(ctx, input.Name(), filepath.Join(dir, "out"))
		if err != nil {
			return "", err
		}
		if w.log != nil {
			w.log.Info("whisper: transcribe single file done", "file", filename)
		}
		return text, nil
	}

	if w.log != nil {
		w.log.Info("whisper: transcribe chunks begin",
			"file", filename,
			"chunks", len(chunks),
			"concurrency", w.chunkConcurrency,
			"chunk_duration", w.chunkDuration.String(),
		)
	}
	text, err := w.runChunks(ctx, chunks, filepath.Join(dir, "out"))
	if err != nil {
		return "", err
	}
	if w.log != nil {
		w.log.Info("whisper: transcribe chunks done", "file", filename, "chunks", len(chunks))
	}
	return text, nil
}

// chunkIfNeeded нарезает большой несжатый PCM WAV на куски. Возвращает
// nil, если нарезка не требуется или формат не поддерживается — тогда
// файл обрабатывается целиком.
func (w *Whisper) chunkIfNeeded(inputPath, outDir string) ([]string, error) {
	if w.chunkDuration <= 0 {
		return nil, nil
	}
	if strings.ToLower(filepath.Ext(inputPath)) != ".wav" {
		return nil, nil
	}
	chunks, err := splitWAV(inputPath, outDir, w.chunkDuration)
	if err != nil {
		if errors.Is(err, errNotChunkable) {
			return nil, nil
		}
		return nil, fmt.Errorf("whisper: split wav: %w", err)
	}
	return chunks, nil
}

// runChunks параллельно распознаёт куски и склеивает тексты по порядку.
func (w *Whisper) runChunks(ctx context.Context, chunks []string, outBase string) (string, error) {
	n := len(chunks)
	limit := w.chunkConcurrency
	if limit > n {
		limit = n
	}

	jobs := make(chan int)
	results := make(chan chunkResult, n)

	var wg sync.WaitGroup
	for i := 0; i < limit; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if w.log != nil {
					w.log.Info("whisper: transcribe chunk begin", "chunk", idx+1, "total", n)
				}
				start := time.Now()
				text, err := w.run(ctx, chunks[idx], fmt.Sprintf("%s-%04d", outBase, idx))
				if w.log != nil {
					w.log.Info("whisper: transcribe chunk done",
						"chunk", idx+1,
						"total", n,
						"duration_ms", time.Since(start).Milliseconds(),
						"err", err,
					)
				}
				results <- chunkResult{index: idx, text: text, err: err}
			}
		}()
	}

	go func() {
		for i := 0; i < n; i++ {
			jobs <- i
		}
		close(jobs)
	}()
	go func() {
		wg.Wait()
		close(results)
	}()

	texts := make([]string, n)
	var firstErr error
	for res := range results {
		if res.err != nil {
			if firstErr == nil {
				firstErr = res.err
			}
			continue
		}
		texts[res.index] = res.text
	}
	if firstErr != nil {
		return "", firstErr
	}
	return strings.Join(texts, "\n"), nil
}

type chunkResult struct {
	index int
	text  string
	err   error
}

// run запускает whisper-cli для одного аудиофайла и читает результат.
func (w *Whisper) run(ctx context.Context, inputPath, outBase string) (string, error) {
	cmd := exec.CommandContext(ctx, w.binary,
		"-m", w.model,
		"-f", inputPath,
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

// errNotChunkable означает, что WAV нельзя нарезать (не PCM, нет данных
// или слишком короткий) — его следует обработать целиком.
var errNotChunkable = errors.New("wav: not chunkable")

// wavHeader — минимальные метаданные PCM WAV, нужные для нарезки.
type wavHeader struct {
	channels   uint16
	sampleRate uint32
	blockAlign uint16
	fmtSize    uint32
	fmtBytes   []byte
	dataOffset int64
	dataSize   uint32
}

// splitWAV режет PCM WAV на куски заданной длительности по границам
// сэмплов, без перекодирования.
// Возвращает пути к кускам в порядке возрастания времени.
func splitWAV(src, outDir string, chunkDur time.Duration) ([]string, error) {
	h, err := readWAVHeader(src)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir out dir: %w", err)
	}

	frameBytes := int64(h.blockAlign)
	if frameBytes <= 0 {
		return nil, errNotChunkable
	}
	totalFrames := int64(h.dataSize) / frameBytes
	framesPerChunk := int64(h.sampleRate) * int64(chunkDur/time.Second)
	if framesPerChunk <= 0 {
		return nil, errNotChunkable
	}
	if totalFrames <= framesPerChunk {
		return nil, errNotChunkable
	}

	n := int((totalFrames + framesPerChunk - 1) / framesPerChunk)
	if n <= 1 {
		return nil, errNotChunkable
	}

	in, err := os.Open(src)
	if err != nil {
		return nil, fmt.Errorf("open source: %w", err)
	}
	defer in.Close()

	chunks := make([]string, 0, n)
	for i := 0; i < n; i++ {
		startFrame := int64(i) * framesPerChunk
		endFrame := startFrame + framesPerChunk
		if endFrame > totalFrames {
			endFrame = totalFrames
		}
		size := (endFrame - startFrame) * frameBytes

		path := filepath.Join(outDir, fmt.Sprintf("chunk-%04d.wav", i))
		if err := writeWAVChunk(in, h, startFrame*frameBytes, size, path); err != nil {
			return nil, err
		}
		chunks = append(chunks, path)
	}
	return chunks, nil
}

// readWAVHeader разбирает RIFF/WAVE, возвращая fmt-чанк и границы data.
func readWAVHeader(path string) (*wavHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open wav: %w", err)
	}
	defer f.Close()

	var riff [4]byte
	var riffSize uint32
	var wave [4]byte
	if err := binary.Read(f, binary.LittleEndian, &riff); err != nil {
		return nil, errNotChunkable
	}
	if err := binary.Read(f, binary.LittleEndian, &riffSize); err != nil {
		return nil, errNotChunkable
	}
	if err := binary.Read(f, binary.LittleEndian, &wave); err != nil {
		return nil, errNotChunkable
	}
	if string(riff[:]) != "RIFF" || string(wave[:]) != "WAVE" {
		return nil, errNotChunkable
	}
	_ = riffSize

	h := &wavHeader{}
scanLoop:
	for {
		var id [4]byte
		var size uint32
		if err := binary.Read(f, binary.LittleEndian, &id); err != nil {
			return nil, errNotChunkable
		}
		if err := binary.Read(f, binary.LittleEndian, &size); err != nil {
			return nil, errNotChunkable
		}

		start, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, errNotChunkable
		}

		switch string(id[:]) {
		case "fmt ":
			if size < 16 {
				return nil, errNotChunkable
			}
			h.fmtSize = size
			h.fmtBytes = make([]byte, size)
			if _, err := io.ReadFull(f, h.fmtBytes); err != nil {
				return nil, errNotChunkable
			}
			h.channels = binary.LittleEndian.Uint16(h.fmtBytes[2:4])
			h.sampleRate = binary.LittleEndian.Uint32(h.fmtBytes[4:8])
			h.blockAlign = binary.LittleEndian.Uint16(h.fmtBytes[12:14])
			if binary.LittleEndian.Uint16(h.fmtBytes[0:2]) != 1 {
				return nil, errNotChunkable
			}
			// payload уже прочитан — следующая итерация начнётся со
			// следующего чанка.
			continue
		case "data":
			h.dataOffset = start
			h.dataSize = size
			if h.fmtBytes != nil {
				break scanLoop
			}
		default:
			if _, err := f.Seek(int64(size+(size&1)), io.SeekCurrent); err != nil {
				return nil, errNotChunkable
			}
		}

		// data встречается до fmt: пропускаем содержимое data и ищем fmt.
		if string(id[:]) == "data" && h.fmtBytes == nil {
			if _, err := f.Seek(int64(size+(size&1)), io.SeekCurrent); err != nil {
				return nil, errNotChunkable
			}
		}
	}

	// Выход из цикла означает, что найдены и fmt, и data.
	if h.channels == 0 || h.sampleRate == 0 || h.blockAlign == 0 || h.dataSize == 0 {
		return nil, errNotChunkable
	}
	return h, nil
}

// writeWAVChunk записывает кусок data-чанка в новый корректный WAV.
func writeWAVChunk(src *os.File, h *wavHeader, dataStart, dataSize int64, dst string) error {
	if _, err := src.Seek(h.dataOffset+dataStart, io.SeekStart); err != nil {
		return fmt.Errorf("seek source: %w", err)
	}

	out, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("create chunk: %w", err)
	}
	defer out.Close()

	fmtPadded := h.fmtSize + (h.fmtSize & 1)
	dataPadded := dataSize + (dataSize & 1)
	riffSize := uint32(20) + fmtPadded + uint32(dataPadded)

	if _, err := out.WriteString("RIFF"); err != nil {
		return err
	}
	if err := binary.Write(out, binary.LittleEndian, riffSize); err != nil {
		return err
	}
	if _, err := out.WriteString("WAVE"); err != nil {
		return err
	}
	if _, err := out.WriteString("fmt "); err != nil {
		return err
	}
	if err := binary.Write(out, binary.LittleEndian, h.fmtSize); err != nil {
		return err
	}
	if _, err := out.Write(h.fmtBytes); err != nil {
		return err
	}
	if h.fmtSize&1 == 1 {
		if _, err := out.Write([]byte{0}); err != nil {
			return err
		}
	}

	if _, err := out.WriteString("data"); err != nil {
		return err
	}
	if err := binary.Write(out, binary.LittleEndian, uint32(dataSize)); err != nil {
		return err
	}
	if _, err := io.CopyN(out, src, dataSize); err != nil {
		return err
	}
	if dataSize&1 == 1 {
		if _, err := out.Write([]byte{0}); err != nil {
			return err
		}
	}
	return nil
}
