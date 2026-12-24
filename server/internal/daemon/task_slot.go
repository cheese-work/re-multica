package daemon

import (
	"context"
	"fmt"
	"sync"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

// maxDaemonConcurrentTasks bounds a live resize of the daemon slot limiter.
const maxDaemonConcurrentTasks = protocol.MaxDaemonConcurrentTasks

// taskSlotLimiter hands out stable slot indices. Receive from ch to acquire a
// slot and return it through put. resize changes the limit live: raising adds
// unused indices, lowering retires free indices at once and the rest as their
// tasks finish, so running tasks are never interrupted.
type taskSlotLimiter struct {
	ch      chan int
	mu      sync.Mutex
	limit   int
	retired []int // indices out of circulation
	debt    int   // held indices to retire on release after a lowered limit
}

// newTaskSlotSemaphore returns a limiter with slot indices [0, n) free.
func newTaskSlotSemaphore(n int) *taskSlotLimiter {
	size := max(n, maxDaemonConcurrentTasks)
	l := &taskSlotLimiter{ch: make(chan int, size), limit: n}
	for i := 0; i < n; i++ {
		l.ch <- i
	}
	for i := size - 1; i >= n; i-- {
		l.retired = append(l.retired, i) // lowest index is reused first
	}
	return l
}

func (l *taskSlotLimiter) put(index int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.debt > 0 {
		l.debt--
		l.retired = append(l.retired, index)
		return
	}
	l.ch <- index
}

func (l *taskSlotLimiter) currentLimit() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.limit
}

func (l *taskSlotLimiter) resize(n int) error {
	if n < 1 || n > cap(l.ch) {
		return fmt.Errorf("max concurrent tasks must be between 1 and %d", cap(l.ch))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for ; l.limit < n; l.limit++ {
		if l.debt > 0 {
			l.debt--
			continue
		}
		last := len(l.retired) - 1
		l.ch <- l.retired[last]
		l.retired = l.retired[:last]
	}
	for ; l.limit > n; l.limit-- {
		select {
		case index := <-l.ch:
			l.retired = append(l.retired, index)
		default:
			l.debt++
		}
	}
	return nil
}

// taskSlotLease belongs to one task goroutine. A parked task keeps its task
// ownership but returns execution capacity, then may resume on a different index.
type taskSlotLease struct {
	slots  *taskSlotLimiter
	wakeup chan struct{}
	index  int
	held   bool
}

func newTaskSlotLease(slots *taskSlotLimiter, index int, wakeup chan struct{}) *taskSlotLease {
	return &taskSlotLease{slots: slots, wakeup: wakeup, index: index, held: true}
}

func (s *taskSlotLease) release() {
	if !s.held {
		return
	}
	s.held = false
	s.slots.put(s.index)
	signalPollerWakeup(s.wakeup)
}

func (s *taskSlotLease) acquire(ctx context.Context) error {
	if acquired, err := s.tryAcquire(ctx); acquired || err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case index := <-s.slots.ch:
		return s.adopt(ctx, index)
	}
}

func (s *taskSlotLease) tryAcquire(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.held {
		return true, nil
	}
	select {
	case index := <-s.slots.ch:
		err := s.adopt(ctx, index)
		return err == nil, err
	default:
		return false, nil
	}
}

type taskSlotLeaseContextKey struct{}

func withTaskSlotLease(ctx context.Context, slot *taskSlotLease) context.Context {
	if slot == nil {
		return ctx
	}
	return context.WithValue(ctx, taskSlotLeaseContextKey{}, slot)
}

func taskSlotLeaseFromContext(ctx context.Context) *taskSlotLease {
	if ctx == nil {
		return nil
	}
	slot, _ := ctx.Value(taskSlotLeaseContextKey{}).(*taskSlotLease)
	return slot
}

func (s *taskSlotLease) adopt(ctx context.Context, index int) error {
	s.index = index
	s.held = true
	// A ready token can win a select at the same time as cancellation.
	if err := ctx.Err(); err != nil {
		s.release()
		return err
	}
	return nil
}
