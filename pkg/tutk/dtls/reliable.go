package dtls

import (
	"encoding/binary"
	"sync"
	"time"
)

const (
	// Keep selective ACKs within one DTLS record and bound retained media.
	mediaWindow = 512
	// A packet that wasn't resent by then is given up. Everything after it
	// waits for it, so the video stands still meanwhile.
	mediaTimeout = time.Second
)

// reliableMedia orders the shared audio/video packet counter before handing
// fragments to FrameHandler. Retransmissions have new DTLS record numbers but
// retain their inner packet counter, with channels 4/6/8 replacing 3/5/7.
type reliableMedia struct {
	mu                                      sync.Mutex
	enabled                                 bool
	pending                                 map[uint16][]byte
	next, highest, ackBase, ioSeq, ackCount uint16
	started                                 bool
	missing                                 map[uint16]time.Time // since when, for each packet that hasn't come
	moved                                   time.Time            // when next last went on
	statsSeq, statsCount                    uint16
	resent                                  int      // packets on the resend channels
	skipped                                 int      // packets given up
	twice                                   int      // packets that came again, when they weren't needed
	ready                                   [][]byte // freed by ack, for the next handle
}

func (r *reliableMedia) enable() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.enabled = true
	r.pending = make(map[uint16][]byte)
	r.missing = make(map[uint16]time.Time)
	r.highest, r.ackBase, r.ioSeq = 0xffff, 0xffff, 0xffff
}

// disable goes back to plain ACKs, for a camera that sends media without the
// resend envelope: it didn't take the resend flag. Once resent media came,
// the camera has taken it, and this does nothing.
func (r *reliableMedia) disable() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.enabled && !r.started {
		r.enabled = false
	}
}

func (r *reliableMedia) counts() (resent, givenUp, twice int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.resent, r.skipped, r.twice
}

// active tells whether media came with the resend envelope.
func (r *reliableMedia) active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.enabled && r.started
}

func (r *reliableMedia) handle(data []byte, now time.Time) (packets [][]byte, stats []byte, handled bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.enabled || len(data) < 8 {
		return
	}
	packets, r.ready = r.ready, nil // older than anything that comes now
	r.statsCount++
	// Extended media packets carry the same statistics request as 0x080a.
	// Echo it promptly: the sender uses this response to estimate retransmit RTT.
	if (data[0] == 0x0c || data[0] == 0x0a) && data[1]&8 != 0 && len(data) >= 16 {
		stats = r.statistics(data)
	}
	if data[0] == 0x0a {
		handled = true
		return
	}
	if data[0] != 0x0c {
		return
	}
	offset := 16 // outer header plus FEC header
	if data[1]&8 != 0 {
		offset += 8
	}
	if len(data) < offset+20 {
		handled = true
		return
	}
	inner := data[offset:]
	switch inner[0] {
	case 0:
		seq := binary.LittleEndian.Uint16(inner[2:])
		if r.ioSeq == 0xffff || int16(seq-r.ioSeq) > 0 {
			r.ioSeq = seq
		}
		return
	case 0x0c:
		// FEC parity is optional when selective retransmission repairs losses.
		handled = true
		return
	case 3, 4, 5, 6, 7, 8:
	default:
		return
	}
	handled = true
	if int(binary.LittleEndian.Uint16(inner[8:])) != len(inner)-20 {
		return
	}
	seq := binary.LittleEndian.Uint16(inner[2:])
	if int16(seq-r.next) < 0 {
		r.twice++ // already passed on, or given up
		return
	}
	if uint16(seq-r.next) >= mediaWindow {
		// Too far ahead to wait for the missing packets: give them up. Their
		// frames come out incomplete, and FrameHandler drops those.
		packets = r.skipTo(seq - mediaWindow + 1)
	}
	if _, exists := r.pending[seq]; exists {
		r.twice++
		return
	}
	packet := make([]byte, 8+len(inner))
	copy(packet, data[:8])
	copy(packet[8:], inner)
	packet[0], packet[1] = inner[0], inner[1]
	if packet[0]&1 == 0 {
		r.resent++
		packet[0]--
		packet[8]--
	}
	r.pending[seq] = packet
	delete(r.missing, seq)
	if !r.started || int16(seq-r.highest) > 0 {
		for lost := r.highest + 1; lost != seq; lost++ {
			if int16(lost-r.next) >= 0 {
				r.missing[lost] = now
			}
		}
		r.highest = seq
		r.started = true
	}
	if ordered := r.drain(); len(ordered) > 0 || r.moved.IsZero() {
		packets, r.moved = append(packets, ordered...), now
	}
	packets = append(packets, r.giveUp(now)...)
	return
}

// giveUp skips the packets that the camera didn't resend in time, on a bad link
// or because its buffer moved on, and returns the packets after them. Ending the
// connection instead would lose much more. It must also be done when no packets
// come: the camera keeps what isn't ACKed, and stops sending when its buffer is
// full.
//
// While missing packets still come, the rest is waited for: on a slow link they
// come late. Once none came in time, all that are as old are given up together.
// If each waited its own time after the one before, a burst of losses would stop
// the video for longer than the connection waits.
func (r *reliableMedia) giveUp(now time.Time) (packets [][]byte) {
	if now.Sub(r.moved) < mediaTimeout {
		return
	}
	for {
		since, lost := r.missing[r.next]
		if !lost || now.Sub(since) < mediaTimeout {
			return
		}
		packets = append(packets, r.skipTo(r.next+1)...)
		packets = append(packets, r.drain()...)
	}
}

// drain returns the packets that are next in order.
func (r *reliableMedia) drain() (packets [][]byte) {
	for {
		packet, exists := r.pending[r.next]
		if !exists {
			return
		}
		packets = append(packets, packet)
		delete(r.pending, r.next)
		r.next++
	}
}

// skipTo gives up the missing packets before seq, and returns the ones that
// came, in order.
func (r *reliableMedia) skipTo(seq uint16) (packets [][]byte) {
	for int16(seq-r.next) > 0 {
		if packet, exists := r.pending[r.next]; exists {
			packets = append(packets, packet)
			delete(r.pending, r.next)
		} else {
			delete(r.missing, r.next)
			r.skipped++
		}
		r.next++
	}
	return
}

// ack lists missing packet counters as offsets from ackBase. Advancing the
// base past an unresolved gap would let the sender discard the missing data.
func (r *reliableMedia) ack(now time.Time) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.enabled {
		return nil, nil
	}
	r.ready = append(r.ready, r.giveUp(now)...)
	var missing []uint16
	if r.started {
		for seq := r.next; seq != r.highest+1; seq++ {
			if _, exists := r.pending[seq]; !exists {
				missing = append(missing, seq-r.ackBase)
			}
		}
	}
	b := make([]byte, max(24, 22+2*len(missing)))
	b[0] = 9
	binary.LittleEndian.PutUint16(b[2:], protoVersion)
	binary.LittleEndian.PutUint16(b[8:], r.ackBase)
	binary.LittleEndian.PutUint16(b[10:], r.highest)
	binary.LittleEndian.PutUint16(b[12:], r.ioSeq)
	binary.LittleEndian.PutUint16(b[14:], uint16(len(missing)))
	binary.LittleEndian.PutUint16(b[18:], r.ackCount)
	binary.LittleEndian.PutUint16(b[20:], uint16(now.UnixMilli()))
	for i, seq := range missing {
		binary.LittleEndian.PutUint16(b[22+2*i:], seq)
	}
	r.ackCount++
	r.ackBase = r.next - 1
	return b, nil
}

func (r *reliableMedia) statistics(data []byte) []byte {
	seq := binary.LittleEndian.Uint16(data[4:])
	expected := seq - r.statsSeq
	b := make([]byte, 20)
	b[0] = 11
	binary.LittleEndian.PutUint16(b[2:], protoVersion)
	copy(b[8:10], data[8:10])
	binary.LittleEndian.PutUint16(b[10:], expected)
	binary.LittleEndian.PutUint16(b[12:], r.statsCount)
	if expected > r.statsCount {
		binary.LittleEndian.PutUint16(b[14:], uint16(uint32(expected-r.statsCount)*100/uint32(expected)))
	}
	r.statsSeq = seq
	r.statsCount = 0
	return b
}
