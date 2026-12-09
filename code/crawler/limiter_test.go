package crawler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeClock — виртуальные часы: Now возвращает текущее «виртуальное» время,
// а Sleep мгновенно продвигает его вперёд на заданную величину. Благодаря этому
// интервалы между «запросами» проверяются детерминированно, без реальных пауз.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return nil
}

// recordSpacing прогоняет n «виртуальных» запросов через ограничитель и
// возвращает интервалы между соседними запросами.
func recordSpacing(t *testing.T, l *limiter, clock *fakeClock, n int) []time.Duration {
	t.Helper()
	ctx := context.Background()
	times := make([]time.Time, 0, n)
	for i := 0; i < n; i++ {
		if err := l.acquire(ctx); err != nil {
			t.Fatalf("acquire() error: %v", err)
		}
		times = append(times, clock.Now())
	}
	gaps := make([]time.Duration, 0, n-1)
	for i := 1; i < len(times); i++ {
		gaps = append(gaps, times[i].Sub(times[i-1]))
	}
	return gaps
}

// Фиксированная задержка: соседние запросы разделены интервалом не меньше delay.
func TestLimiterDelaySpacing(t *testing.T) {
	clock := &fakeClock{}
	l := newLimiterWithClock(50*time.Millisecond, 0, clock.Now, clock.Sleep)

	for i, gap := range recordSpacing(t, l, clock, 5) {
		if gap < 50*time.Millisecond {
			t.Errorf("gap[%d] = %v, want >= 50ms", i, gap)
		}
	}
}

// Целевой RPS: 5 запросов в секунду соответствует интервалу 200ms.
func TestLimiterRPSSpacing(t *testing.T) {
	clock := &fakeClock{}
	l := newLimiterWithClock(0, 5, clock.Now, clock.Sleep)

	for i, gap := range recordSpacing(t, l, clock, 4) {
		if gap < 200*time.Millisecond {
			t.Errorf("gap[%d] = %v, want >= 200ms", i, gap)
		}
	}
}

// При заданных обоих параметрах приоритет у RPS: delay игнорируется.
func TestLimiterRPSTakesPriorityOverDelay(t *testing.T) {
	clock := &fakeClock{}
	l := newLimiterWithClock(1*time.Second, 10, clock.Now, clock.Sleep) // RPS → 100ms

	for i, gap := range recordSpacing(t, l, clock, 3) {
		if gap < 100*time.Millisecond {
			t.Errorf("gap[%d] = %v, want >= 100ms (rps wins)", i, gap)
		}
		if gap >= 1*time.Second {
			t.Errorf("gap[%d] = %v, delay must be ignored when rps is set", i, gap)
		}
	}
}

// Без ограничения интервалы нулевые: процесс не замедляется искусственно.
func TestLimiterNoLimit(t *testing.T) {
	clock := &fakeClock{}
	l := newLimiterWithClock(0, 0, clock.Now, clock.Sleep)

	for i, gap := range recordSpacing(t, l, clock, 5) {
		if gap != 0 {
			t.Errorf("gap[%d] = %v, want 0 without limit", i, gap)
		}
	}
}

// Отмена контекста немедленно прерывает ожидание в ограничителе.
func TestLimiterAcquireRespectsCancellation(t *testing.T) {
	l := newLimiter(time.Hour, 0) // реальные часы, интервал 1 час
	ctx, cancel := context.WithCancel(context.Background())

	if err := l.acquire(ctx); err != nil { // первый запрос проходит без ожидания
		t.Fatalf("first acquire() error: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- l.acquire(ctx) }() // второй обязан ждать почти час
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("acquire() error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("acquire() did not return promptly after cancellation")
	}
}
