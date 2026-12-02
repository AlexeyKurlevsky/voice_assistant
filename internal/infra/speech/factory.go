package speech

import (
	"fmt"
	"time"

	"github.com/AlexeyKurlevsky/voice_assistant/internal/application"
)

// Options — параметры фабрики SpeechClient.
type Options struct {
	// MockDelay — задержка mock-клиента (MS_MOCK_SPEECH_DELAY).
	MockDelay time.Duration

	// WhisperBinary, WhisperModel, WhisperModelsDir, WhisperLang —
	// параметры локального whisper.cpp (whisper-cli).
	WhisperBinary    string
	WhisperModel     string
	WhisperModelsDir string
	WhisperLang      string
}

// New выбирает реализацию application.SpeechClient по имени провайдера.
//
// Допустимые значения: "mock" (детерминированная заглушка), "whisper"
// (локальный whisper.cpp). Неизвестный провайдер — ошибка.
func New(provider string, opts Options) (application.SpeechClient, error) {
	switch provider {
	case "mock":
		return NewMock(opts.MockDelay), nil
	case "whisper":
		return NewWhisper(opts.WhisperBinary, opts.WhisperModel, opts.WhisperModelsDir, opts.WhisperLang)
	default:
		return nil, fmt.Errorf("speech factory: unknown provider %q", provider)
	}
}
