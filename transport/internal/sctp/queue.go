package sctp

import (
	"errors"
	"sort"
	"time"
)

type PPI uint32

const (
	PPIDcep        PPI = 50
	PPIString      PPI = 51
	PPIBinary      PPI = 53
	PPIStringEmpty PPI = 56
	PPIBinaryEmpty PPI = 57
)

type ReliabilityType uint8

const (
	ReliabilityReliable ReliabilityType = iota
	ReliabilityRexmit
	ReliabilityTimed
)

func (r ReliabilityType) String() string {
	switch r {
	case ReliabilityRexmit:
		return "Rexmit"
	case ReliabilityTimed:
		return "Timed"
	default:
		return "Reliable"
	}
}

type reliability struct {
	kind           ReliabilityType
	maxRetransmits uint32
	deadline       time.Time
}

type dataChunk struct {
	unordered     bool
	beginning     bool
	ending        bool
	immediateSack bool

	tsn      uint32
	streamID uint16
	ssn      uint16
	ppi      PPI
	userData []byte

	acknowledged  bool
	missIndicator uint32
	since         time.Time
	createdAt     time.Time
	messageID     uint64
	reliability   reliability
	generation    uint64
	nsent         uint32
	abandoned     bool
	retransmit    bool
}

func (c *dataChunk) isOutstanding() bool {
	return !c.acknowledged && !c.abandoned
}

func (c *dataChunk) isFastRetransmitCandidate() bool {
	return c.isOutstanding() && c.nsent == 1 && c.missIndicator >= 3
}

func (c *dataChunk) acknowledge() bool {
	newly := !c.acknowledged
	c.acknowledged = true
	c.retransmit = false
	return newly
}

func (c *dataChunk) markAbandoned() {
	c.abandoned = true
	c.retransmit = false
}

func (c *dataChunk) clone() *dataChunk {
	d := *c
	return &d
}

func sna32LT(a, b uint32) bool {
	return (a < b && b-a < 1<<31) || (a > b && a-b > 1<<31)
}

func sna32LTE(a, b uint32) bool { return a == b || sna32LT(a, b) }
func sna32GT(a, b uint32) bool  { return sna32LT(b, a) }
func sna32GTE(a, b uint32) bool { return a == b || sna32GT(a, b) }

func sna16LT(a, b uint16) bool {
	return (a < b && b-a < 1<<15) || (a > b && a-b > 1<<15)
}

func sna16LTE(a, b uint16) bool { return a == b || sna16LT(a, b) }
func sna16GT(a, b uint16) bool  { return sna16LT(b, a) }

type payloadQueue struct {
	chunks   map[uint32]*dataChunk
	sorted   []uint32
	dupTSN   []uint32
	nBytes   int
	messages map[uint64][]uint32
}

func newPayloadQueue() payloadQueue {
	return payloadQueue{chunks: map[uint32]*dataChunk{}, messages: map[uint64][]uint32{}}
}

func (q *payloadQueue) insertSorted(tsn uint32) {
	i := sort.Search(len(q.sorted), func(i int) bool { return !sna32LT(q.sorted[i], tsn) })
	q.sorted = append(q.sorted, 0)
	copy(q.sorted[i+1:], q.sorted[i:])
	q.sorted[i] = tsn
}

func (q *payloadQueue) canPush(c *dataChunk, cumulative uint32) bool {
	_, ok := q.chunks[c.tsn]
	return !(ok || sna32LTE(c.tsn, cumulative))
}

func abandonmentID(c *dataChunk) (uint64, bool) {
	if c.beginning && c.ending {
		return 0, false
	}
	if c.reliability.kind == ReliabilityReliable || c.messageID == 0 {
		return 0, false
	}
	return c.messageID, true
}

func (q *payloadQueue) pushNoCheck(c *dataChunk) {
	if id, ok := abandonmentID(c); ok {
		tsns := q.messages[id]
		i := sort.Search(len(tsns), func(i int) bool { return !sna32LT(tsns[i], c.tsn) })
		tsns = append(tsns, 0)
		copy(tsns[i+1:], tsns[i:])
		tsns[i] = c.tsn
		q.messages[id] = tsns
	}
	q.nBytes += len(c.userData)
	q.insertSorted(c.tsn)
	q.chunks[c.tsn] = c
}

func (q *payloadQueue) push(c *dataChunk, cumulative uint32) bool {
	if _, ok := q.chunks[c.tsn]; ok || sna32LTE(c.tsn, cumulative) {
		q.dupTSN = append(q.dupTSN, c.tsn)
		return false
	}
	q.pushNoCheck(c)
	return true
}

func (q *payloadQueue) pop(tsn uint32) (*dataChunk, bool) {
	if len(q.sorted) == 0 || q.sorted[0] != tsn {
		return nil, false
	}
	c, ok := q.chunks[tsn]
	if !ok {
		return nil, false
	}
	if id, ok := abandonmentID(c); ok {
		tsns := q.messages[id]
		if len(tsns) == 0 || tsns[0] != tsn {
			return nil, false
		}
		tsns = tsns[1:]
		if len(tsns) == 0 {
			delete(q.messages, id)
		} else {
			q.messages[id] = tsns
		}
	}
	delete(q.chunks, tsn)
	q.sorted = q.sorted[1:]
	q.nBytes -= len(c.userData)
	return c, true
}

func (q *payloadQueue) messageTSNs(id uint64) []uint32 {
	return append([]uint32(nil), q.messages[id]...)
}

func (q *payloadQueue) get(tsn uint32) (*dataChunk, bool) {
	c, ok := q.chunks[tsn]
	return c, ok
}

func (q *payloadQueue) popDuplicates() []uint32 {
	d := q.dupTSN
	q.dupTSN = nil
	return d
}

func (q *payloadQueue) gapAckBlocks(cumulative uint32) []gapAckBlock {
	if len(q.chunks) == 0 {
		return nil
	}
	var blocks []gapAckBlock
	var b gapAckBlock
	for i, tsn := range q.sorted {
		var diff uint16
		if tsn >= cumulative {
			diff = uint16(tsn - cumulative)
		}
		if i == 0 {
			b.start = diff
			b.end = diff
		} else if b.end+1 == diff {
			b.end++
		} else {
			blocks = append(blocks, b)
			b.start = diff
			b.end = diff
		}
	}
	return append(blocks, b)
}

func (q *payloadQueue) acknowledge(tsn uint32) bool {
	c, ok := q.chunks[tsn]
	return ok && c.acknowledge()
}

func (q *payloadQueue) releasePayload(tsn uint32) int {
	c, ok := q.chunks[tsn]
	if !ok {
		return 0
	}
	n := len(c.userData)
	q.nBytes -= n
	c.userData = nil
	return n
}

func (q *payloadQueue) lastTSNReceived() (uint32, bool) {
	if len(q.sorted) == 0 {
		return 0, false
	}
	return q.sorted[len(q.sorted)-1], true
}

func (q *payloadQueue) markAllToRetransmit() {
	for _, c := range q.chunks {
		if c.isOutstanding() {
			c.retransmit = true
		}
	}
}

func (q *payloadQueue) len() int { return len(q.chunks) }

type Chunks struct {
	SSN     uint16
	PPI     PPI
	chunks  []*dataChunk
	arrival uint64
}

func (c *Chunks) Len() int {
	n := 0
	for _, d := range c.chunks {
		n += len(d.userData)
	}
	return n
}

var ErrShortBuffer = errors.New("buffer is too short")

func (c *Chunks) Payload(maxLen int) ([]byte, error) {
	total := c.Len()
	if total > maxLen {
		return nil, ErrShortBuffer
	}
	out := make([]byte, 0, total)
	for _, d := range c.chunks {
		out = append(out, d.userData...)
	}
	return out, nil
}

func (c *Chunks) push(d *dataChunk) bool {
	i := sort.Search(len(c.chunks), func(i int) bool { return !sna32LT(c.chunks[i].tsn, d.tsn) })
	if i < len(c.chunks) && c.chunks[i].tsn == d.tsn {
		return false
	}
	c.chunks = append(c.chunks, nil)
	copy(c.chunks[i+1:], c.chunks[i:])
	c.chunks[i] = d
	return c.isComplete()
}

func (c *Chunks) isComplete() bool {
	n := len(c.chunks)
	if n == 0 || !c.chunks[0].beginning || !c.chunks[n-1].ending {
		return false
	}
	for i := 1; i < n; i++ {
		if c.chunks[i].tsn != c.chunks[i-1].tsn+1 {
			return false
		}
	}
	return true
}

type reassemblyQueue struct {
	si              uint16
	nextSSN         uint16
	ordered         []*Chunks
	unordered       []*Chunks
	unorderedChunks []*dataChunk
	nBytes          int
	nextArrival     uint64
}

func (r *reassemblyQueue) push(d *dataChunk) bool {
	if d.streamID != r.si {
		return false
	}
	if d.unordered {
		r.nBytes += len(d.userData)
		i := sort.Search(len(r.unorderedChunks), func(i int) bool { return !sna32LT(r.unorderedChunks[i].tsn, d.tsn) })
		r.unorderedChunks = append(r.unorderedChunks, nil)
		copy(r.unorderedChunks[i+1:], r.unorderedChunks[i:])
		r.unorderedChunks[i] = d
		if set := r.findCompleteUnorderedChunkSet(); set != nil {
			r.unordered = append(r.unordered, set)
			return true
		}
		return false
	}
	if sna16LT(d.ssn, r.nextSSN) {
		return false
	}
	r.nBytes += len(d.userData)
	i := sort.Search(len(r.ordered), func(i int) bool { return !sna16LT(r.ordered[i].ssn(), d.ssn) })
	if i < len(r.ordered) && r.ordered[i].SSN == d.ssn {
		return r.ordered[i].push(d)
	}
	set := &Chunks{SSN: d.ssn, PPI: d.ppi, arrival: r.nextArrival}
	r.nextArrival++
	ok := set.push(d)
	r.ordered = append(r.ordered, nil)
	copy(r.ordered[i+1:], r.ordered[i:])
	r.ordered[i] = set
	return ok
}

func (c *Chunks) ssn() uint16 { return c.SSN }

func (r *reassemblyQueue) findCompleteUnorderedChunkSet() *Chunks {
	start := -1
	n := 0
	var last uint32
	found := false
	for i, c := range r.unorderedChunks {
		if c.beginning {
			start = i
			n = 1
			last = c.tsn
			if c.ending {
				found = true
				break
			}
			continue
		}
		if start < 0 {
			continue
		}
		if c.tsn != last+1 {
			start = -1
			continue
		}
		last = c.tsn
		n++
		if c.ending {
			found = true
			break
		}
	}
	if !found {
		return nil
	}
	chunks := append([]*dataChunk(nil), r.unorderedChunks[start:start+n]...)
	r.unorderedChunks = append(r.unorderedChunks[:start], r.unorderedChunks[start+n:]...)
	set := &Chunks{PPI: chunks[0].ppi, chunks: chunks, arrival: r.nextArrival}
	r.nextArrival++
	return set
}

func (r *reassemblyQueue) isReadable() bool {
	if len(r.unordered) > 0 {
		return true
	}
	if len(r.ordered) > 0 {
		c := r.ordered[0]
		if c.isComplete() && sna16LTE(c.SSN, r.nextSSN) {
			return true
		}
	}
	return false
}

func (r *reassemblyQueue) readableOrdered() *Chunks {
	if len(r.ordered) == 0 {
		return nil
	}
	c := r.ordered[0]
	if !c.isComplete() || sna16GT(c.SSN, r.nextSSN) {
		return nil
	}
	return c
}

func (r *reassemblyQueue) read() *Chunks {
	var out *Chunks
	ordered := r.readableOrdered()
	switch {
	case len(r.unordered) > 0 && ordered != nil:
		if r.unordered[0].arrival < ordered.arrival {
			out = r.unordered[0]
			r.unordered = r.unordered[1:]
		} else {
			if ordered.SSN == r.nextSSN {
				r.nextSSN++
			}
			out = ordered
			r.ordered = r.ordered[1:]
		}
	case len(r.unordered) > 0:
		out = r.unordered[0]
		r.unordered = r.unordered[1:]
	case ordered != nil:
		if ordered.SSN == r.nextSSN {
			r.nextSSN++
		}
		out = ordered
		r.ordered = r.ordered[1:]
	default:
		return nil
	}
	r.subtract(out.Len())
	return out
}

func (r *reassemblyQueue) forwardTSNForOrdered(lastSSN uint16) {
	kept := r.ordered[:0]
	for _, s := range r.ordered {
		if sna16LTE(s.SSN, lastSSN) && !s.isComplete() {
			r.subtract(s.Len())
			continue
		}
		kept = append(kept, s)
	}
	r.ordered = kept
	if sna16LTE(r.nextSSN, lastSSN) {
		r.nextSSN = lastSSN + 1
	}
}

func (r *reassemblyQueue) forwardTSNForUnordered(newCumulative uint32) {
	last := -1
	for i, c := range r.unorderedChunks {
		if sna32GT(c.tsn, newCumulative) {
			break
		}
		last = i
	}
	if last >= 0 {
		for i := 0; i <= last; i++ {
			r.subtract(len(r.unorderedChunks[i].userData))
		}
		r.unorderedChunks = r.unorderedChunks[last+1:]
	}
}

func (r *reassemblyQueue) subtract(n int) {
	if r.nBytes >= n {
		r.nBytes -= n
	} else {
		r.nBytes = 0
	}
}

type pendingEntry struct {
	fragments []*dataChunk
	reset     bool
	streamID  uint16
}

type pendingQueue struct {
	unordered           []*pendingEntry
	ordered             []*pendingEntry
	queueLen            int
	nBytes              int
	selected            bool
	unorderedIsSelected bool
}

func (q *pendingQueue) pushMessage(chunks []*dataChunk) {
	if len(chunks) == 0 {
		return
	}
	for _, c := range chunks {
		q.nBytes += len(c.userData)
	}
	q.queueLen += len(chunks)
	e := &pendingEntry{fragments: chunks}
	if chunks[0].unordered {
		q.unordered = append(q.unordered, e)
	} else {
		q.ordered = append(q.ordered, e)
	}
}

func (q *pendingQueue) pushReset(streamID uint16) {
	q.ordered = append(q.ordered, &pendingEntry{reset: true, streamID: streamID})
	q.queueLen++
}

func (q *pendingQueue) front() *[]*pendingEntry {
	if q.selected {
		if q.unorderedIsSelected {
			return &q.unordered
		}
		return &q.ordered
	}
	if len(q.unordered) > 0 {
		return &q.unordered
	}
	return &q.ordered
}

func (q *pendingQueue) peek() *dataChunk {
	f := *q.front()
	if len(f) == 0 || f[0].reset || len(f[0].fragments) == 0 {
		return nil
	}
	return f[0].fragments[0]
}

func (q *pendingQueue) popReadyReset() (uint16, bool) {
	if q.selected || len(q.unordered) > 0 || len(q.ordered) == 0 || !q.ordered[0].reset {
		return 0, false
	}
	e := q.ordered[0]
	q.ordered = q.ordered[1:]
	q.queueLen--
	return e.streamID, true
}

func (q *pendingQueue) drainMessage(id uint64) []*dataChunk {
	fp := q.front()
	f := *fp
	if len(f) == 0 || f[0].reset || len(f[0].fragments) == 0 || f[0].fragments[0].messageID != id {
		return nil
	}
	frags := f[0].fragments
	*fp = f[1:]
	for _, c := range frags {
		q.nBytes -= len(c.userData)
	}
	q.queueLen -= len(frags)
	q.selected = false
	return frags
}

func (q *pendingQueue) pop(beginning, unordered bool) *dataChunk {
	if q.selected {
		unordered = q.unorderedIsSelected
	} else if !beginning {
		return nil
	}
	qp := &q.ordered
	if unordered {
		qp = &q.unordered
	}
	if len(*qp) == 0 || (*qp)[0].reset || len((*qp)[0].fragments) == 0 {
		return nil
	}
	e := (*qp)[0]
	c := e.fragments[0]
	e.fragments = e.fragments[1:]
	if c.ending || len(e.fragments) == 0 {
		*qp = (*qp)[1:]
	}
	q.selected = !c.ending
	q.unorderedIsSelected = unordered
	q.nBytes -= len(c.userData)
	q.queueLen--
	return c
}

func (q *pendingQueue) len() int { return q.queueLen }
