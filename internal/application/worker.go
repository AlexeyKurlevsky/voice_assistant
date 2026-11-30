package application

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/AlexeyKurlevsky/voice_assistant/internal/domain"
)

// Worker — DB-backed фоновый воркер. Он периодически забирает из БД
// незавершённые задачи и прогоняет их через ограниченный WorkerPool.
// В отличие от прежней схемы, load только создаёт задачу, а обработку
// выполняет отдельный процесс `voice-assistant worker`.
type Worker struct {
	taskRepo TaskRepo
	pool     *WorkerPool
	log      *slog.Logger

	pollInterval time.Duration
	lease        time.Duration
	stopTimeout  time.Duration

	inflight sync.Map
}

// NewWorker создаёт воркер с ограниченным пулом.
func NewWorker(
	taskRepo TaskRepo,
	process TaskProcessor,
	concurrency, capacity int,
	pollInterval, lease, stopTimeout time.Duration,
	log *slog.Logger,
) *Worker {
	w := &Worker{
		taskRepo:     taskRepo,
		log:          log,
		pollInterval: pollInterval,
		lease:        lease,
		stopTimeout:  stopTimeout,
	}
	w.pool = NewWorkerPool(concurrency, capacity, w.track(process), log)
	return w
}

// Run запускает пул, восстанавливает задачи с истёкшим сроком владения
// и в цикле разбирает очередь из БД. Блокируется до отмены ctx.
func (w *Worker) Run(ctx context.Context) error {
	w.pool.Start(ctx)
	w.recover(ctx)

	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return w.shutdown(ctx.Err())
		case <-ticker.C:
			if err := w.dispatch(ctx); err != nil {
				w.log.Warn("worker: dispatch", "err", err)
			}
		}
	}
}

func (w *Worker) shutdown(cause error) error {
	stopCtx, cancel := context.WithTimeout(context.Background(), w.stopTimeout)
	defer cancel()
	if err := w.pool.Stop(stopCtx); err != nil {
		w.log.Warn("worker: stop pool", "err", err)
	}
	return cause
}

// recover сбрасывает только те processing-задачи, у которых истёк срок
// владения. Свежие задачи другого/этого воркера не трогаются.
func (w *Worker) recover(ctx context.Context) {
	cutoff := time.Now().Add(-w.lease)
	ids, err := w.taskRepo.ResetStaleProcessing(ctx, cutoff)
	if err != nil {
		w.log.Warn("worker: recover stale", "err", err)
		return
	}
	for _, id := range ids {
		w.enqueue(ctx, id)
	}
}

func (w *Worker) dispatch(ctx context.Context) error {
	ids, err := w.taskRepo.ListPending(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := w.enqueue(ctx, id); err != nil {
			if errors.Is(err, domain.ErrQueueFull) {
				return nil
			}
			return err
		}
	}
	return nil
}

func (w *Worker) enqueue(ctx context.Context, id uuid.UUID) error {
	if _, loaded := w.inflight.LoadOrStore(id, struct{}{}); loaded {
		return nil
	}
	if err := w.pool.Enqueue(ctx, id); err != nil {
		w.inflight.Delete(id)
		return err
	}
	return nil
}

// track убирает задачу из inflight после завершения, чтобы её можно было
// снова поднять, если она осталась в незавершённом статусе.
func (w *Worker) track(process TaskProcessor) TaskProcessor {
	return func(ctx context.Context, taskID uuid.UUID) error {
		defer w.inflight.Delete(taskID)
		return process(ctx, taskID)
	}
}
