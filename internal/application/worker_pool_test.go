package application

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AlexeyKurlevsky/voice_assistant/internal/domain"
)

func noopProcess(_ context.Context, _ uuid.UUID) error { return nil }

func TestWorkerPool_Enqueue_Success(t *testing.T) {
	pool := NewWorkerPool(1, 10, noopProcess, discardLogger())
	ctx := context.Background()
	pool.Start(ctx)

	if err := pool.Enqueue(ctx, uuid.New()); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := pool.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestWorkerPool_Enqueue_QueueFull(t *testing.T) {
	pool := NewWorkerPool(1, 0, noopProcess, discardLogger())
	ctx := context.Background()

	if err := pool.Enqueue(ctx, uuid.New()); !errors.Is(err, domain.ErrQueueFull) {
		t.Fatalf("err = %v, want ErrQueueFull", err)
	}
}

func TestWorkerPool_Enqueue_AfterStop(t *testing.T) {
	pool := NewWorkerPool(1, 1, noopProcess, discardLogger())
	ctx := context.Background()
	pool.Start(ctx)
	if err := pool.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if err := pool.Enqueue(ctx, uuid.New()); !errors.Is(err, domain.ErrQueueFull) {
		t.Fatalf("err = %v, want ErrQueueFull", err)
	}
}

func TestWorkerPool_ConcurrentEnqueueStop(t *testing.T) {
	ctx := context.Background()
	for i := 0; i < 1000; i++ {
		pool := NewWorkerPool(1, 1, noopProcess, discardLogger())
		pool.Start(ctx)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = pool.Enqueue(ctx, uuid.New())
			}
		}()
		go func() {
			defer wg.Done()
			_ = pool.Stop(ctx)
		}()
		wg.Wait()
	}
}

func TestWorkerPool_Stop_Idempotent(t *testing.T) {
	pool := NewWorkerPool(1, 1, noopProcess, discardLogger())
	ctx := context.Background()
	pool.Start(ctx)

	if err := pool.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := pool.Stop(ctx); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
}

func TestWorkerPool_LimitConcurrency(t *testing.T) {
	const limit = 3
	var inFlight, maxSeen atomic.Int32

	process := func(_ context.Context, _ uuid.UUID) error {
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			old := maxSeen.Load()
			if cur <= old || maxSeen.CompareAndSwap(old, cur) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		return nil
	}

	pool := NewWorkerPool(limit, 100, process, discardLogger())
	ctx := context.Background()
	pool.Start(ctx)

	for i := 0; i < 10; i++ {
		if err := pool.Enqueue(ctx, uuid.New()); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
	}
	if err := pool.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if maxSeen.Load() > limit {
		t.Errorf("max concurrency = %d, want <= %d", maxSeen.Load(), limit)
	}
	if maxSeen.Load() <= 1 {
		t.Errorf("expected parallel execution, max = %d", maxSeen.Load())
	}
}

// TestWorkerPool_ErrorDoesNotStopOthers — мини-нагрузочный тест: 2000 задач,
// каждая десятая возвращает ошибку. Пул обязан обработать все задачи — ошибка
// одной задачи не должна останавливать остальные.
func TestWorkerPool_ErrorDoesNotStopOthers(t *testing.T) {
	const (
		workers = 4
		total   = 2000
	)

	var processed atomic.Int64
	process := func(_ context.Context, _ uuid.UUID) error {
		n := processed.Add(1)
		if n%10 == 0 {
			return errors.New("simulated failure")
		}
		return nil
	}

	pool := NewWorkerPool(workers, total, process, discardLogger())
	ctx := context.Background()
	pool.Start(ctx)

	for i := 0; i < total; i++ {
		if err := pool.Enqueue(ctx, uuid.New()); err != nil {
			t.Fatalf("Enqueue %d: %v", i, err)
		}
	}
	if err := pool.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if got := processed.Load(); got != total {
		t.Fatalf("processed = %d, want %d: a failed task must not stop the pool", got, total)
	}
}
