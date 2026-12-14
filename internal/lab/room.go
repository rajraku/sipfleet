package lab

import (
	"context"
	"sync"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/rajraku/sipfleet/internal/audio"
)

// room is Lab line 800: everyone hears everyone else, never themselves.
type room struct {
	mu      sync.Mutex
	members map[*member]struct{}
}

type member struct {
	q      *audio.Queue
	primed bool
	pt     uint8
	w      interface{ Write([]byte) (int, error) }
	cur    audio.Frame
	has    bool
}

func newRoom() *room { return &room{members: map[*member]struct{}{}} }

func (r *room) size() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.members)
}

// join adds a call to the room until it ends.
func (r *room) join(ctx context.Context, med *diago.DialogMedia) {
	rd, err := med.AudioReader()
	if err != nil {
		return
	}
	w, err := med.AudioWriter()
	if err != nil {
		return
	}
	pt := media.CodecAudioFromSession(med.MediaSession()).PayloadType
	m := &member{q: audio.NewQueue(10), pt: pt, w: w}
	r.mu.Lock()
	r.members[m] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.members, m)
		r.mu.Unlock()
	}()
	buf := make([]byte, media.RTPBufSize)
	var f audio.Frame
	for ctx.Err() == nil {
		n, err := rd.Read(buf)
		if err != nil {
			return
		}
		if med.RTPPacketReader.PacketHeader.PayloadType != pt {
			continue
		}
		audio.Decode(pt, buf[:n], &f)
		m.q.Push(&f)
	}
}

// run mixes every 20 ms.
func (r *room) run(ctx context.Context) {
	tk := time.NewTicker(20 * time.Millisecond)
	defer tk.Stop()
	out := make([]byte, 0, audio.FrameLen)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
		r.mu.Lock()
		ms := make([]*member, 0, len(r.members))
		for m := range r.members {
			ms = append(ms, m)
			m.has = false
			if !m.primed && m.q.Len() >= 2 {
				m.primed = true
			}
			if m.primed {
				if m.q.Pop(&m.cur) {
					m.has = true
				} else {
					m.primed = false
				}
			}
		}
		r.mu.Unlock()
		for _, m := range ms {
			srcs := make([]*audio.Frame, 0, len(ms))
			for _, o := range ms {
				if o != m && o.has {
					srcs = append(srcs, &o.cur)
				}
			}
			var mix audio.Frame
			audio.Mix(&mix, srcs, nil)
			_, _ = m.w.Write(audio.Encode(m.pt, &mix, out[:0]))
		}
	}
}
