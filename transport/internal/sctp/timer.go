package sctp

import (
	"math"
	"time"
)

const (
	ackInterval    uint64 = 200
	maxInitRetrans        = 8
	pathMaxRetrans        = 5
	noMaxRetrans          = math.MaxInt
	rtoInitial     uint64 = 1000
	rtoMin         uint64 = 1000
	rtoMax         uint64 = 60000
	rtoAlpha       uint64 = 1
	rtoBeta        uint64 = 2
	rtoBase        uint64 = 8
	timerCount            = 6
)

type timerID int

const (
	timerT1Init timerID = iota
	timerT1Cookie
	timerT2Shutdown
	timerT3RTX
	timerReconfig
	timerAck
)

type timerTable struct {
	data              [timerCount]time.Time
	armed             [timerCount]bool
	retrans           [timerCount]int
	maxRetrans        [timerCount]int
	shutdownInterval  uint64
	hasShutdown       bool
	reconfigInterval  uint64
	hasReconfigInterv bool
}

func newTimerTable() timerTable {
	return timerTable{maxRetrans: [timerCount]int{maxInitRetrans, maxInitRetrans, noMaxRetrans, pathMaxRetrans, pathMaxRetrans, pathMaxRetrans}}
}

func calculateNextTimeout(rto uint64, n int) uint64 {
	if n < 31 {
		v := rto << uint(n)
		if v>>uint(n) != rto || v > rtoMax {
			return rtoMax
		}
		return v
	}
	return rtoMax
}

func (t *timerTable) controlInterval(id timerID) (*uint64, *bool) {
	switch id {
	case timerT2Shutdown:
		return &t.shutdownInterval, &t.hasShutdown
	case timerReconfig:
		return &t.reconfigInterval, &t.hasReconfigInterv
	}
	return nil, nil
}

func (t *timerTable) set(id timerID, at time.Time, armed bool) {
	t.data[id] = at
	t.armed[id] = armed
}

func (t *timerTable) next() (time.Time, bool) {
	var best time.Time
	found := false
	for i := 0; i < timerCount; i++ {
		if t.armed[i] && (!found || t.data[i].Before(best)) {
			best = t.data[i]
			found = true
		}
	}
	return best, found
}

func (t *timerTable) start(id timerID, now time.Time, interval uint64) {
	if cur, has := t.controlInterval(id); cur != nil {
		if !*has {
			*cur = interval
			*has = true
		}
		interval = *cur
	} else if id != timerAck && id != timerT3RTX {
		interval = calculateNextTimeout(interval, t.retrans[id])
	}
	t.set(id, now.Add(time.Duration(interval)*time.Millisecond), true)
}

func (t *timerTable) startIfIdle(id timerID, now time.Time, interval uint64) {
	if !t.armed[id] {
		t.start(id, now, interval)
	}
}

func (t *timerTable) stop(id timerID) {
	t.set(id, time.Time{}, false)
	t.retrans[id] = 0
	if cur, has := t.controlInterval(id); cur != nil {
		*cur = 0
		*has = false
	}
}

func (t *timerTable) isExpired(id timerID, now time.Time) (bool, bool, int) {
	expired := t.armed[id] && !t.data[id].After(now)
	failure := false
	if expired {
		if cur, has := t.controlInterval(id); cur != nil && *has {
			*cur = calculateNextTimeout(*cur, 1)
		}
		t.retrans[id]++
		if t.retrans[id] > t.maxRetrans[id] {
			failure = true
		}
	}
	return expired, failure, t.retrans[id]
}

type rtoManager struct {
	srtt   uint64
	rttvar float64
	rto    uint64
}

func newRTOManager() rtoManager {
	return rtoManager{rto: rtoInitial}
}

func (r *rtoManager) setNewRTT(rtt uint64) uint64 {
	if r.srtt == 0 {
		r.srtt = rtt
		r.rttvar = float64(rtt) / 2
	} else {
		diff := int64(r.srtt) - int64(rtt)
		if diff < 0 {
			diff = -diff
		}
		r.rttvar = (float64(rtoBase-rtoBeta)*r.rttvar + float64(rtoBeta)*float64(diff)) / float64(rtoBase)
		r.srtt = ((rtoBase-rtoAlpha)*r.srtt + rtoAlpha*rtt) / rtoBase
	}
	r.rto = min(max(r.srtt+uint64(4*r.rttvar), rtoMin), rtoMax)
	return r.srtt
}

func (r *rtoManager) backoff() {
	if r.rto > rtoMax/2 {
		r.rto = rtoMax
		return
	}
	r.rto = min(r.rto*2, rtoMax)
}
