package detection

import (
	"context"
	"io"
	"net/http"
	"sync"
)

// Acquire budgets one physical probe. The returned release is idempotent.
// Never acquire around parent orchestration that launches other probes.
func (c *Coordinator) Acquire(ctx context.Context) (_ func(), acquireErr error) {
	defer func() {
		if acquireErr != nil {
			markProbeDeferred(ctx, acquireErr)
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var once sync.Once
	release := func() { once.Do(func() { <-c.permits }) }
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrCoordinatorClosed
	}
	select {
	case c.permits <- struct{}{}:
		c.mu.Unlock()
		return release, nil
	default:
	}
	if c.waiting >= c.queueCapacity {
		c.mu.Unlock()
		return nil, ErrProbeQueueFull
	}
	c.waiting++
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.waiting--; c.mu.Unlock() }()
	select {
	case c.permits <- struct{}{}:
		c.mu.Lock()
		closed := c.closed
		c.mu.Unlock()
		if closed {
			release()
			return nil, ErrCoordinatorClosed
		}
		return release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.closedSignal:
		return nil, ErrCoordinatorClosed
	}
}

type probeTransport struct {
	next        http.RoundTripper
	coordinator *Coordinator
}

func (t *probeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	release, err := t.coordinator.Acquire(request.Context())
	if err != nil {
		return nil, err
	}
	response, err := t.next.RoundTrip(request)
	if err != nil {
		release()
		return nil, err
	}
	if response.Body == nil {
		release()
	} else {
		response.Body = &probeBody{ReadCloser: response.Body, release: release}
	}
	return response, nil
}

type probeBody struct {
	io.ReadCloser
	release func()
}

func (b *probeBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.release()
	}
	return n, err
}
func (b *probeBody) Close() error { err := b.ReadCloser.Close(); b.release(); return err }

func (d *Detector) probeTransport(next http.RoundTripper) http.RoundTripper {
	return &probeTransport{next: next, coordinator: d.probeCoordinator()}
}

func (d *Detector) probeCoordinator() *Coordinator {
	if d.coordinator != nil {
		return d.coordinator
	}
	return DefaultCoordinator()
}

// SetCoordinator must be called before serving requests, like other providers.
func (d *Detector) SetCoordinator(coordinator *Coordinator) { d.coordinator = coordinator }

func (d *Detector) Coordinator() *Coordinator { return d.probeCoordinator() }

// BudgetTransport lets non-Detector probes use the same global budget.
func (c *Coordinator) BudgetTransport(next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	return &probeTransport{next: next, coordinator: c}
}
