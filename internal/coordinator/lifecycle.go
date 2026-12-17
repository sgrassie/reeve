package coordinator

import "context"

// Shutdown cancels every live run and waits for them to finish, bounded by ctx.
// Returns ctx.Err() if runs are still live at the deadline. Safe to call twice.
//
// Once Shutdown has begun, new runs are still recorded but start with an
// already-cancelled context, so they finish as cancelled without invoking
// their agent.
func (c *Coordinator) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	c.shuttingDown = true
	c.mu.Unlock()
	c.baseCancel()

	done := make(chan struct{})
	go func() {
		c.runs.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
