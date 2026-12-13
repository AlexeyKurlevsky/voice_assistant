package application

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func writeBenchFile(b *testing.B, size int64) string {
	b.Helper()
	path := filepath.Join(b.TempDir(), "meeting.txt")
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		b.Fatal(err)
	}
	return path
}

func BenchmarkMeetingService_Load(b *testing.B) {
	svc := NewMeetingService(
		&fakeMeetingRepo{}, &fakeTaskRepo{},
		b.TempDir(), 100<<20, discardLogger(),
	)
	path := writeBenchFile(b, 1<<20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := svc.Load(context.Background(), uuid.New(), path); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWorkerPool_EnqueueProcess(b *testing.B) {
	pool := NewWorkerPool(4, 4096, noopProcess, discardLogger())
	ctx := context.Background()
	pool.Start(ctx)
	defer pool.Stop(ctx)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := pool.Enqueue(ctx, uuid.New()); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkWorkerPool_Throughput измеряет пропускную способность пула под
// нагрузкой: batch задач прогоняется через workers воркеров, включая постановку
// в очередь и полную обработку. Одна итерация — весь batch, поэтому ns/op
// нужно делить на batch, чтобы получить цену одной задачи при фиксированном
// параллелизме.
func BenchmarkWorkerPool_Throughput(b *testing.B) {
	const (
		workers = 8
		batch   = 10_000
	)

	var wg sync.WaitGroup
	process := func(_ context.Context, _ uuid.UUID) error {
		wg.Done()
		return nil
	}

	pool := NewWorkerPool(workers, batch, process, discardLogger())
	ctx := context.Background()
	pool.Start(ctx)
	defer pool.Stop(ctx)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		wg.Add(batch)
		for j := 0; j < batch; j++ {
			if err := pool.Enqueue(ctx, uuid.New()); err != nil {
				wg.Done()
				b.Fatalf("Enqueue: %v", err)
			}
		}
		wg.Wait()
	}
}
