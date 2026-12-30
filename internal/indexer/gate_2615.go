package indexer

import "time"

// Capture the actual ticket admission timestamp under the existing watcher lock.
func (mw *MultiWatcher) GateSaveTimes(path string, ack func(time.Time)) {
	w := mw.watchers["repo"]
	w.mutationTimerArmed = func(_ time.Duration) {
		waiter := w.mutationWaiters[path][w.pendingGeneration[path]]
		if waiter.ticket != nil && waiter.native {
			ack(waiter.ticket.TierState().AckAt)
		}
	}
}

func (mw *MultiWatcher) GateEventStats() any {
	mw.mu.Lock()
	w := mw.watchers["repo"]
	mw.mu.Unlock()
	w.backendMu.Lock()
	defer w.backendMu.Unlock()
	return w.fsw.Stats()
}
