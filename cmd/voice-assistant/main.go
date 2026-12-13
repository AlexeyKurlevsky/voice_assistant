package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/AlexeyKurlevsky/voice_assistant/internal/application"
	"github.com/AlexeyKurlevsky/voice_assistant/internal/cli"
	"github.com/AlexeyKurlevsky/voice_assistant/internal/config"
	"github.com/AlexeyKurlevsky/voice_assistant/internal/domain"
	"github.com/AlexeyKurlevsky/voice_assistant/internal/infra/llm"
	"github.com/AlexeyKurlevsky/voice_assistant/internal/infra/postgres"
	"github.com/AlexeyKurlevsky/voice_assistant/internal/infra/postgres/repo"
	"github.com/AlexeyKurlevsky/voice_assistant/internal/infra/speech"
	"github.com/AlexeyKurlevsky/voice_assistant/internal/logger"
	"github.com/AlexeyKurlevsky/voice_assistant/internal/worker"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}

	log := logger.New(cfg)
	slog.SetDefault(log)

	os.Exit(run(cfg, log))
}

func run(cfg *config.Config, log *slog.Logger) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Пул соединений
	pool, err := postgres.NewPool(ctx, cfg.DBDSN, cfg.DBMaxConns)
	if err != nil {
		log.Error("postgres pool", "err", err)
		return 3
	}
	defer pool.Close()

	// Миграции
	if cfg.MigrateOnStart {
		if err := postgres.Migrate(ctx, cfg.DBDSN); err != nil {
			log.Error("migrate", "err", err)
			return 3
		}
	}

	// Внешние клиенты (пока mock)
	speechClient, err := speech.New(cfg.SpeechProvider, speech.Options{
		MockDelay:        cfg.MockSpeechDelay,
		WhisperBinary:    cfg.WhisperBinary,
		WhisperModel:     cfg.WhisperModel,
		WhisperModelsDir: cfg.WhisperModelsDir,
		WhisperLang:      cfg.WhisperLang,
		ChunkDuration:    cfg.WhisperChunkDuration,
		ChunkConcurrency: cfg.WhisperChunkConcurrency,
		Logger:           log,
	})
	if err != nil {
		log.Error("speech factory", "err", err)
		return 3
	}
	llmClient, err := llm.New(cfg.LLMProvider, llm.Options{
		MockDelay: cfg.MockLLMDelay,
		BaseURL:   cfg.LLMBaseURL,
		APIKey:    cfg.LLMAPIKey,
		Model:     cfg.LLMModel,
	})
	if err != nil {
		log.Error("llm factory", "err", err)
		return 3
	}

	// Репозитории
	userRepo := repo.NewUserRepo(pool)
	meetingRepo := repo.NewMeetingRepo(pool)
	taskRepo := repo.NewTaskRepo(pool)
	chatRepo := repo.NewChatRepo(pool)

	// Фоновый воркер с реальным процессором. Запускается только командой
	// `voice-assistant worker`; load создаёт задачу и возвращает её ID.
	processor := worker.NewProcessor(
		taskRepo, meetingRepo, speechClient, llmClient,
		worker.Config{
			UploadDir:     cfg.UploadDir,
			SpeechTimeout: cfg.SpeechTimeout,
			LLMTimeout:    cfg.LLMTimeout,
		},
		log,
	)
	bgWorker := application.NewWorker(
		taskRepo,
		processor,
		cfg.WorkerConcurrency,
		cfg.JobQueueCapacity,
		cfg.WorkerPollInterval,
		cfg.TaskLease,
		cfg.ShutdownTimeout,
		log,
	)

	userService := application.NewUserService(userRepo)
	meetingService := application.NewMeetingService(
		meetingRepo, taskRepo, cfg.UploadDir, cfg.MaxUploadBytes, log,
	)
	chatService := application.NewChatService(
		meetingRepo, taskRepo, chatRepo, llmClient, cfg.LLMTimeout, log,
	)

	deps := &cli.Deps{
		UserService:    userService,
		MeetingService: meetingService,
		ChatService:    chatService,
		Worker:         bgWorker,
	}
	root := cli.NewRoot(deps, cfg.Token)

	cliErr := root.ExecuteContext(ctx)

	if cliErr != nil && !errors.Is(cliErr, context.Canceled) {
		log.Error("cli", "err", cliErr)
		return exitCodeFor(cliErr)
	}
	return 0
}

// exitCodeFor мапит доменные ошибки в коды возврата (docs/COMMANDS.md §2).
func exitCodeFor(err error) int {
	switch {
	case errors.Is(err, domain.ErrInvalidArgument):
		return 2
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrForbidden):
		return 1
	default:
		return 3
	}
}
