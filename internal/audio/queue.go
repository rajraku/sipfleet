package audio

import "sync"

// Queue is a small FIFO of frames shared by one producer and one consumer
// that run on different clocks. When the producer runs ahead, the oldest
// frames are dropped, so the delay stays bounded instead of growing.
type Queue struct {
	mu     sync.Mutex
	frames []Frame
	max    int
	// Dropped counts frames thrown away because the queue was full.
	Dropped int
}

// NewQueue makes a queue that holds at most max frames.
func NewQueue(max int) *Queue {
	if max < 1 {
		max = 1
	}
	return &Queue{max: max, frames: make([]Frame, 0, max)}
}

// Push adds a copy of f, dropping the oldest frame when full.
func (q *Queue) Push(f *Frame) {
	q.mu.Lock()
	if len(q.frames) == q.max {
		copy(q.frames, q.frames[1:])
		q.frames = q.frames[:q.max-1]
		q.Dropped++
	}
	q.frames = append(q.frames, *f)
	q.mu.Unlock()
}

// Pop moves the oldest frame into f and reports whether there was one.
func (q *Queue) Pop(f *Frame) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.frames) == 0 {
		return false
	}
	*f = q.frames[0]
	copy(q.frames, q.frames[1:])
	q.frames = q.frames[:len(q.frames)-1]
	return true
}

// Len returns how many frames are waiting.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.frames)
}
