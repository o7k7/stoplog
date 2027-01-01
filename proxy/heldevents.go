package proxy

import (
	"bytes"
	"compress/flate"
	"io"
	"sync"
)

// packBlock is how many bytes of events are packed at a time. Fewer are
// kept as they are, which is all that most tool calls ever need. A var so
// tests can lower it.
var packBlock = 64 << 10

// eventQueue is a first-in, first-out buffer for the events of a stream.
// A provider wraps every few characters of a tool call in an event of some
// hundred bytes, nearly the same each time, so the events of a 50 KB file
// take 4 MB. Packed, they take a twentieth of that.
type eventQueue struct {
	blocks []eventBlock // oldest first
	packed int          // bytes that blocks take
	tail   bytes.Buffer // newer than blocks
	front  bytes.Buffer // older than blocks: one of them, being read
	total  int          // bytes written since the last reset, unpacked
}

type eventBlock struct {
	data   []byte
	packed bool
}

var packers = sync.Pool{New: func() any {
	w, _ := flate.NewWriter(nil, flate.BestSpeed) // errs on a bad level only
	return w
}}

func (q *eventQueue) Write(b []byte) (int, error) {
	q.total += len(b)
	return q.tail.Write(b)
}

// pack packs what has been written, but for the last incomplete block.
func (q *eventQueue) pack() {
	for q.tail.Len() >= packBlock {
		var out bytes.Buffer
		w := packers.Get().(*flate.Writer)
		w.Reset(&out)
		w.Write(q.tail.Next(packBlock)) // a bytes.Buffer takes every write
		w.Close()
		packers.Put(w)
		q.add(eventBlock{bytes.Clone(out.Bytes()), true})
	}
}

func (q *eventQueue) add(b eventBlock) {
	q.blocks = append(q.blocks, b)
	q.packed += len(b.data)
}

// size is the memory the queued events take.
func (q *eventQueue) size() int { return q.packed + q.tail.Len() + q.front.Len() }

func (q *eventQueue) empty() bool { return q.size() == 0 }

// take moves everything in from to the end of q.
func (q *eventQueue) take(from *eventQueue) {
	if len(from.blocks) > 0 && q.tail.Len() > 0 {
		q.add(eventBlock{bytes.Clone(q.tail.Bytes()), false})
		q.tail.Reset()
	}
	for _, b := range from.blocks {
		q.add(b)
	}
	q.tail.Write(from.tail.Bytes())
	q.total += from.total
	from.reset()
}

func (q *eventQueue) reset() {
	*q = eventQueue{}
}

// Read hands out the events in order, unpacking one block at a time.
func (q *eventQueue) Read(p []byte) (int, error) {
	if q.front.Len() == 0 && len(q.blocks) > 0 {
		b := q.blocks[0]
		q.blocks = q.blocks[1:]
		q.packed -= len(b.data)
		if !b.packed {
			q.front.Write(b.data)
		} else if _, err := io.Copy(&q.front, flate.NewReader(bytes.NewReader(b.data))); err != nil {
			return 0, err
		}
	}
	if q.front.Len() > 0 {
		return q.front.Read(p)
	}
	return q.tail.Read(p)
}

// events empties q and calls f for each event in it, and for an incomplete
// last one. f must not keep the slice.
func (q *eventQueue) events(f func(ev []byte)) {
	var buf bytes.Buffer
	from := 0
	for {
		n, resume := sseEventLen(buf.Bytes(), from)
		if n > 0 {
			from = 0
			f(buf.Next(n))
			continue
		}
		from = resume
		if q.empty() {
			break
		}
		if _, err := io.CopyN(&buf, q, int64(packBlock)); err != nil && err != io.EOF {
			break
		}
	}
	if buf.Len() > 0 {
		f(buf.Bytes())
	}
}
