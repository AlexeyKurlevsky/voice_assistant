package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFakeWhisper создаёт исполняемый shell-скрипт, который парсит
// -m/-l/-f/-of и пишет в <out>.txt служебную строку для проверки флагов.
func writeFakeWhisper(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fake-whisper-cli")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake whisper: %v", err)
	}
	return path
}

// touchModel создаёт пустой .bin по пути модели, чтобы пройти проверку
// существования перед запуском бинарника.
func touchModel(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir model dir: %v", err)
	}
	if err := os.WriteFile(path, []byte("stub"), 0o644); err != nil {
		t.Fatalf("write model stub: %v", err)
	}
}

const fakeTranscribe = `#!/bin/sh
m=""; l=""; f=""; o=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -m) m="$2"; shift 2;;
    -l) l="$2"; shift 2;;
    -f) f="$2"; shift 2;;
    -of) o="$2"; shift 2;;
    *) shift;;
  esac
done
if [ -s "$f" ]; then ne=yes; else ne=no; fi
printf 'model=%s lang=%s input_nonempty=%s\n' "$m" "$l" "$ne" > "$o.txt"
`

func TestWhisper_Transcribe(t *testing.T) {
	modelsDir := t.TempDir()
	touchModel(t, filepath.Join(modelsDir, "ggml-tiny.bin"))

	w, err := NewWhisper(writeFakeWhisper(t, fakeTranscribe), "tiny", modelsDir, "ru")
	if err != nil {
		t.Fatalf("NewWhisper: %v", err)
	}

	got, err := w.Transcribe(context.Background(), "call.mp3", strings.NewReader("audio-bytes"))
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if !strings.Contains(got, "model="+filepath.Join(modelsDir, "ggml-tiny.bin")) {
		t.Errorf("model flag missing, got %q", got)
	}
	if !strings.Contains(got, "lang=ru") {
		t.Errorf("lang flag missing, got %q", got)
	}
	if !strings.Contains(got, "input_nonempty=yes") {
		t.Errorf("input file should be non-empty, got %q", got)
	}
}

func TestWhisper_ModelPathPassthrough(t *testing.T) {
	modelPath := filepath.Join(t.TempDir(), "ggml-base.bin")
	touchModel(t, modelPath)

	w, err := NewWhisper(writeFakeWhisper(t, fakeTranscribe), modelPath, "./data/models", "en")
	if err != nil {
		t.Fatalf("NewWhisper: %v", err)
	}
	if w.model != modelPath {
		t.Errorf("model = %q, want passthrough %q", w.model, modelPath)
	}

	got, err := w.Transcribe(context.Background(), "call.wav", strings.NewReader("audio"))
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if !strings.Contains(got, "model="+modelPath) || !strings.Contains(got, "lang=en") {
		t.Errorf("unexpected output %q", got)
	}
}

func TestWhisper_MissingModel(t *testing.T) {
	w, err := NewWhisper("whisper-cli", "tiny", t.TempDir(), "ru")
	if err != nil {
		t.Fatalf("NewWhisper: %v", err)
	}

	_, err = w.Transcribe(context.Background(), "call.wav", strings.NewReader("audio"))
	if err == nil || !strings.Contains(err.Error(), "model file not found") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestWhisper_BinaryError(t *testing.T) {
	modelsDir := t.TempDir()
	touchModel(t, filepath.Join(modelsDir, "ggml-tiny.bin"))
	fake := writeFakeWhisper(t, "#!/bin/sh\necho 'boom: bad model' >&2\nexit 3\n")

	w, err := NewWhisper(fake, "tiny", modelsDir, "ru")
	if err != nil {
		t.Fatalf("NewWhisper: %v", err)
	}

	_, err = w.Transcribe(context.Background(), "call.wav", strings.NewReader("audio"))
	if err == nil || !strings.Contains(err.Error(), "boom: bad model") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestWhisper_ContextCanceled(t *testing.T) {
	modelsDir := t.TempDir()
	touchModel(t, filepath.Join(modelsDir, "ggml-tiny.bin"))
	fake := writeFakeWhisper(t, "#!/bin/sh\nsleep 5\n")

	w, err := NewWhisper(fake, "tiny", modelsDir, "ru")
	if err != nil {
		t.Fatalf("NewWhisper: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	_, err = w.Transcribe(ctx, "call.wav", strings.NewReader("audio"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestNewWhisper_Validation(t *testing.T) {
	if _, err := NewWhisper("", "tiny", "", "ru"); err == nil {
		t.Error("expected error for empty binary")
	}
	if _, err := NewWhisper("whisper-cli", "", "", "ru"); err == nil {
		t.Error("expected error for empty model")
	}

	w, err := NewWhisper("whisper-cli", "base", "", "")
	if err != nil {
		t.Fatalf("NewWhisper: %v", err)
	}
	if w.model != filepath.Join(defaultWhisperModelsDir, "ggml-base.bin") {
		t.Errorf("model = %q", w.model)
	}
	if w.lang != "ru" {
		t.Errorf("lang = %q, want ru", w.lang)
	}
}

func TestNew_SpeechFactory(t *testing.T) {
	if _, err := New("mock", Options{}); err != nil {
		t.Fatalf("mock provider: %v", err)
	}
	if _, err := New("whisper", Options{
		WhisperBinary: "whisper-cli",
		WhisperModel:  "tiny",
	}); err != nil {
		t.Fatalf("whisper provider: %v", err)
	}
	if _, err := New("unknown", Options{}); err == nil {
		t.Fatal("expected error for unknown provider")
	}
}

// writeTestWAV создаёт валидный 16-битный mono WAV 16 кГц заданной длины.
func writeTestWAV(t *testing.T, path string, seconds int) {
	t.Helper()

	const (
		sampleRate = 16000
		channels   = 1
		bits       = 16
	)
	bytesPerSample := bits / 8
	dataSize := seconds * sampleRate * channels * bytesPerSample

	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(channels))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*channels*bytesPerSample))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(channels*bytesPerSample))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(bits))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(dataSize))
	buf.Write(make([]byte, dataSize))

	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write test wav: %v", err)
	}
}

func TestSplitWAV(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "input.wav")
	writeTestWAV(t, src, 5)

	chunks, err := splitWAV(src, filepath.Join(dir, "out"), time.Second)
	if err != nil {
		t.Fatalf("splitWAV: %v", err)
	}
	if len(chunks) != 5 {
		t.Fatalf("chunks = %d, want 5", len(chunks))
	}
	for i, c := range chunks {
		h, err := readWAVHeader(c)
		if err != nil {
			t.Fatalf("chunk %d header: %v", i, err)
		}
		if h.sampleRate != 16000 || h.channels != 1 || h.blockAlign != 2 {
			t.Errorf("chunk %d fmt = rate:%d ch:%d align:%d", i, h.sampleRate, h.channels, h.blockAlign)
		}
		if h.dataSize != 16000*2 {
			t.Errorf("chunk %d dataSize = %d, want 32000", i, h.dataSize)
		}
	}

	if _, err := splitWAV(src, filepath.Join(dir, "none"), 10*time.Second); !errors.Is(err, errNotChunkable) {
		t.Fatalf("short wav err = %v, want errNotChunkable", err)
	}
}

func TestWhisper_TranscribeChunks(t *testing.T) {
	modelsDir := t.TempDir()
	touchModel(t, filepath.Join(modelsDir, "ggml-tiny.bin"))

	const chunkFake = `#!/bin/sh
f=""; o=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -f) f="$2"; shift 2;;
    -of) o="$2"; shift 2;;
    *) shift;;
  esac
done
printf 'chunk=%s\n' "$(basename "$f")" > "$o.txt"
`
	w, err := NewWhisper(writeFakeWhisper(t, chunkFake), "tiny", modelsDir, "ru")
	if err != nil {
		t.Fatalf("NewWhisper: %v", err)
	}
	w.SetChunking(time.Second, 2)

	src := filepath.Join(t.TempDir(), "call.wav")
	writeTestWAV(t, src, 3)
	f, err := os.Open(src)
	if err != nil {
		t.Fatalf("open wav: %v", err)
	}
	defer f.Close()

	got, err := w.Transcribe(context.Background(), "call.wav", f)
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %d, want 3: %q", len(lines), got)
	}
	for i, want := range []string{"chunk-0000.wav", "chunk-0001.wav", "chunk-0002.wav"} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d = %q, want chunk %s", i, lines[i], want)
		}
	}
}
