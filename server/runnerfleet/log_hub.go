package runnerfleet

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"
)

// maxLogBufferBytes bounds the log bytes a shared stream retains in memory.
// When a long-running job exceeds it, the oldest bytes are dropped and
// baseOffset advances so caught-up viewers keep reading only new bytes while
// viewers that fell behind the retained window rewind to baseOffset.
const maxLogBufferBytes = 1 << 20

type logStreamKey struct {
	namespace   string
	pool        string
	workflowUID string
	node        string
	retry       int
}

// sharedLogStream maintains one upstream broker poller for a single remote job
// attempt and fans out appended bytes to all subscribed HTTP SSE viewers.
type sharedLogStream struct {
	hub *remoteLogHub
	key logStreamKey

	cancel context.CancelFunc

	mu         sync.Mutex
	viewers    int
	data       []byte
	baseOffset int64
	generation uint64
	finished   bool
	closed     bool
	notify     chan struct{}
}

type remoteLogHub struct {
	mu      sync.Mutex
	streams map[logStreamKey]*sharedLogStream
}

func newRemoteLogHub() *remoteLogHub {
	return &remoteLogHub{
		streams: make(map[logStreamKey]*sharedLogStream),
	}
}

func (h *remoteLogHub) subscribe(
	ep BrokerEndpoint,
	workflowUID, node string,
	retry int,
	nodeCompleted bool,
	pollInterval, maxPollInterval time.Duration,
) (*sharedLogStream, func()) {
	key := logStreamKey{
		namespace:   ep.Namespace,
		pool:        ep.Pool,
		workflowUID: workflowUID,
		node:        node,
		retry:       retry,
	}
	h.mu.Lock()
	s, ok := h.streams[key]
	if ok {
		s.mu.Lock()
		if s.closed {
			// Finished/failed stream being torn down; start a fresh one.
			ok = false
		} else {
			s.viewers++
		}
		s.mu.Unlock()
	}
	if !ok {
		ctx, cancel := context.WithCancel(context.Background())
		s = &sharedLogStream{
			hub:     h,
			key:     key,
			cancel:  cancel,
			viewers: 1,
			notify:  make(chan struct{}),
		}
		h.streams[key] = s
		go s.run(ctx, ep, workflowUID, node, retry, nodeCompleted, pollInterval, maxPollInterval)
	}
	h.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			h.mu.Lock()
			s.mu.Lock()
			s.viewers--
			shouldStop := s.viewers <= 0
			if shouldStop {
				s.closed = true
				if h.streams[key] == s {
					delete(h.streams, key)
				}
			}
			s.mu.Unlock()
			h.mu.Unlock()
			if shouldStop {
				s.cancel()
			}
		})
	}
	return s, unsub
}

func (s *sharedLogStream) wakeLocked() {
	close(s.notify)
	s.notify = make(chan struct{})
}

// appendDataLocked appends data to the shared log buffer while keeping it
// bounded. Dropping the oldest bytes advances baseOffset rather than
// generation so caught-up viewers only receive the newly appended bytes.
func (s *sharedLogStream) appendDataLocked(data []byte) {
	if len(data) == 0 {
		return
	}
	if len(data) >= maxLogBufferBytes {
		dropped := int64(len(s.data)) + int64(len(data)-maxLogBufferBytes)
		tail := data[len(data)-maxLogBufferBytes:]
		s.data = append(make([]byte, 0, len(tail)), tail...)
		s.baseOffset += dropped
		return
	}
	if overflow := len(s.data) + len(data) - maxLogBufferBytes; overflow > 0 {
		trimmed := make([]byte, 0, maxLogBufferBytes)
		trimmed = append(trimmed, s.data[overflow:]...)
		trimmed = append(trimmed, data...)
		s.data = trimmed
		s.baseOffset += int64(overflow)
		return
	}
	s.data = append(s.data, data...)
}

func (s *sharedLogStream) snapshot(gen uint64, pos int64) (chunk []byte, nextGen uint64, nextPos int64, rewound bool, done bool, waitCh <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != gen {
		rewound = true
		gen = s.generation
		pos = s.baseOffset
	} else if pos < s.baseOffset {
		rewound = true
		pos = s.baseOffset
	}
	rel := int(pos - s.baseOffset)
	if rel < len(s.data) {
		chunk = append([]byte(nil), s.data[rel:]...)
		pos = s.baseOffset + int64(len(s.data))
	}
	return chunk, gen, pos, rewound, s.finished || s.closed, s.notify
}

func (s *sharedLogStream) run(
	ctx context.Context,
	ep BrokerEndpoint,
	workflowUID, node string,
	retry int,
	nodeCompleted bool,
	pollInterval, maxPollInterval time.Duration,
) {
	var offset int64
	missingCount := 0
	delay := pollInterval

	finish := func() {
		s.hub.mu.Lock()
		s.mu.Lock()
		s.finished = true
		s.closed = true
		if s.hub.streams[s.key] == s {
			delete(s.hub.streams, s.key)
		}
		s.wakeLocked()
		s.mu.Unlock()
		s.hub.mu.Unlock()
	}
	defer finish()

	for {
		chunk, status, err := fetchLogChunk(ctx, ep, workflowUID, node, retry, offset)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return
			}
			if status == http.StatusNotFound && !nodeCompleted && missingCount < maxMissingJobRetries {
				missingCount++
				if !sleepContext(ctx, pollInterval) {
					return
				}
				continue
			}
			return
		}
		missingCount = 0

		rewound := chunk.NextOffset < offset
		offset = chunk.NextOffset
		data := chunkBytes(chunk)

		if rewound || len(data) > 0 || chunk.Finished {
			s.mu.Lock()
			if rewound {
				s.data = nil
				s.baseOffset = 0
				s.generation++
			}
			if len(data) > 0 {
				s.appendDataLocked(data)
			}
			if chunk.Finished {
				s.finished = true
			}
			s.wakeLocked()
			s.mu.Unlock()
		}

		if chunk.Finished {
			return
		}
		if len(data) > 0 {
			delay = pollInterval
		}
		if !sleepContext(ctx, delay) {
			return
		}
		if len(data) == 0 {
			delay = min(delay*2, maxPollInterval)
		}
	}
}
