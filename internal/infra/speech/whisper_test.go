package speech

import (
	"context"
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
