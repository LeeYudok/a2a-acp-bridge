package acp

import "time"

const (
	closeGrace      = 5 * time.Second
	minReapInterval = 10 * time.Millisecond
	maxReapInterval = time.Minute
)

// releaseWorker records when a prompt, reconnect or configuration request finished.
func (p *SessionPool) releaseWorker(w *worker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w.users--
	w.lastUsed = time.Now()
}

// ReleaseSession removes an unused worker after job completion. When keepSession
// is true, stop the process without sending session/close so it can be reloaded.
func (p *SessionPool) ReleaseSession(sessionID string, keepSession bool) {
	p.mu.Lock()
	w := p.workers[sessionID]
	if w == nil || w.users > 0 {
		p.mu.Unlock()
		return
	}
	delete(p.workers, sessionID)
	p.mu.Unlock()
	if keepSession {
		w.killProcess()
	} else {
		w.gracefulClose()
	}
}

// SetIdleTTL starts idle eviction. A nonpositive TTL disables eviction.
func (p *SessionPool) SetIdleTTL(ttl time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.setIdleTTLLocked(ttl)
}

func (p *SessionPool) setIdleTTLLocked(ttl time.Duration) {
	ttl = max(ttl, 0)
	if ttl == p.idleTTL {
		return
	}
	if p.stopReaper != nil {
		close(p.stopReaper)
		p.stopReaper = nil
	}
	p.idleTTL = ttl
	if ttl > 0 {
		p.stopReaper = make(chan struct{})
		go p.reap(ttl, p.stopReaper)
	}
}

func (p *SessionPool) reap(ttl time.Duration, stop chan struct{}) {
	interval := min(max(ttl/4, minReapInterval), maxReapInterval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			p.reapIdle(stop)
		}
	}
}

func (p *SessionPool) reapIdle(reaper chan struct{}) {
	p.mu.Lock()
	if reaper != p.stopReaper {
		p.mu.Unlock()
		return
	}
	cutoff := time.Now().Add(-p.idleTTL)
	for id, w := range p.workers {
		if w.users == 0 && (!w.isAlive() || !w.lastUsed.After(cutoff)) {
			delete(p.workers, id)
			w.killProcess()
		}
	}
	p.mu.Unlock()
}
