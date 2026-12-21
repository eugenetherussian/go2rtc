package tutk

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/aac"
)

const (
	FrameTypeStart     uint8 = 0x08 // Extended start (36-byte header)
	FrameTypeStartAlt  uint8 = 0x09 // Extended end, also of multi-packet frames (36-byte header)
	FrameTypeCont      uint8 = 0x00 // Continuation (28-byte header)
	FrameTypeContAlt   uint8 = 0x04 // Continuation alt
	FrameTypeEndSingle uint8 = 0x01 // Single-packet frame (28-byte)
	FrameTypeEndMulti  uint8 = 0x05 // Multi-packet end (28-byte)
	FrameTypeEndExt    uint8 = 0x0d // Extended end (36-byte)
)

const (
	ChannelIVideo uint8 = 0x05
	ChannelAudio  uint8 = 0x03
	ChannelPVideo uint8 = 0x07
)

const frameInfoSize = 40

// FrameInfo - Wyze extended FRAMEINFO (40 bytes at end of packet)
// Video: 40 bytes, Audio: 16 bytes (uses same struct, fields 16+ are zero)
//
// Offset  Size  Field
// 0-1     2     CodecID     - 0x4E=H264, 0x7B=H265, 0x90=AAC_WYZE
// 2       1     Flags       - Video: 1=Keyframe, 0=P-frame | Audio: sample rate/bits/channels
// 3       1     CamIndex    - Camera index
// 4       1     OnlineNum   - Online number
// 5       1     FPS         - Framerate (e.g. 20)
// 6       1     ResTier     - Video: 1=Low(360P), 4=High(HD/2K) | Audio: 0
// 7       1     Bitrate     - Video: 30=360P, 100=HD, 200=2K | Audio: 1
// 8-11    4     Timestamp   - Microseconds of the capture time (increases ~50000/frame for 20fps video)
// 12-15   4     Seconds     - Seconds of the capture time, Unix time by the camera's clock
// 16-19   4     PayloadSize - Frame payload size in bytes
// 20-23   4     FrameNo     - Global frame number
// 24-35   12    DeviceID    - MAC address (ASCII) - video only
// 36-39   4     Padding     - Always 0 - video only
type FrameInfo struct {
	CodecID     byte   // 0 (only low byte used)
	Flags       uint8  // 2
	CamIndex    uint8  // 3
	OnlineNum   uint8  // 4
	FPS         uint8  // 5: Framerate
	ResTier     uint8  // 6: Resolution tier (1=Low, 4=High)
	Bitrate     uint8  // 7: Bitrate index (30=360P, 100=HD, 200=2K)
	Timestamp   uint32 // 8-11: Capture time, microseconds
	Seconds     uint32 // 12-15: Capture time, seconds
	PayloadSize uint32 // 16-19: Payload size
	FrameNo     uint32 // 20-23: Frame number
}

func (fi *FrameInfo) IsKeyframe() bool {
	return fi.Flags == 0x01
}

func (fi *FrameInfo) SampleRate() uint32 {
	idx := (fi.Flags >> 2) & 0x0F
	if idx < uint8(len(sampleRates)) {
		return sampleRates[idx]
	}
	return 16000
}

func (fi *FrameInfo) Channels() uint8 {
	if fi.Flags&0x01 == 1 {
		return 2
	}
	return 1
}

func ParseFrameInfo(data []byte) *FrameInfo {
	if len(data) < frameInfoSize {
		return nil
	}

	offset := len(data) - frameInfoSize
	fi := data[offset:]

	return &FrameInfo{
		CodecID:     fi[0],
		Flags:       fi[2],
		CamIndex:    fi[3],
		OnlineNum:   fi[4],
		FPS:         fi[5],
		ResTier:     fi[6],
		Bitrate:     fi[7],
		Timestamp:   binary.LittleEndian.Uint32(fi[8:]),
		Seconds:     binary.LittleEndian.Uint32(fi[12:]),
		PayloadSize: binary.LittleEndian.Uint32(fi[16:]),
		FrameNo:     binary.LittleEndian.Uint32(fi[20:]),
	}
}

type Packet struct {
	Channel    uint8
	Codec      byte
	Timestamp  uint32
	Payload    []byte
	IsKeyframe bool
	FrameNo    uint32
	SampleRate uint32
	Channels   uint8
}

type PacketHeader struct {
	Channel      byte
	FrameType    byte
	HeaderSize   int
	FrameNo      uint32
	PktIdx       uint16
	PktTotal     uint16
	PayloadSize  uint16
	HasFrameInfo bool
}

func ParsePacketHeader(data []byte) *PacketHeader {
	if len(data) < 28 {
		return nil
	}

	frameType := data[1]
	hdr := &PacketHeader{
		Channel:   data[0],
		FrameType: frameType,
	}

	switch frameType {
	case FrameTypeStart, FrameTypeStartAlt, FrameTypeEndExt:
		hdr.HeaderSize = 36
	default:
		hdr.HeaderSize = 28
	}

	if len(data) < hdr.HeaderSize {
		return nil
	}

	if hdr.HeaderSize == 28 {
		hdr.PktTotal = binary.LittleEndian.Uint16(data[12:])
		pktIdxOrMarker := binary.LittleEndian.Uint16(data[14:])
		hdr.PayloadSize = binary.LittleEndian.Uint16(data[16:])
		hdr.FrameNo = binary.LittleEndian.Uint32(data[24:])

		if pktIdxOrMarker == 0x0028 && (IsEndFrame(frameType) || hdr.PktTotal == 1) {
			hdr.HasFrameInfo = true
			if hdr.PktTotal > 0 {
				hdr.PktIdx = hdr.PktTotal - 1
			}
		} else {
			hdr.PktIdx = pktIdxOrMarker
		}
	} else {
		hdr.PktTotal = binary.LittleEndian.Uint16(data[20:])
		pktIdxOrMarker := binary.LittleEndian.Uint16(data[22:])
		hdr.PayloadSize = binary.LittleEndian.Uint16(data[24:])
		hdr.FrameNo = binary.LittleEndian.Uint32(data[32:])

		if pktIdxOrMarker == 0x0028 && (IsEndFrame(frameType) || hdr.PktTotal == 1) {
			hdr.HasFrameInfo = true
			if hdr.PktTotal > 0 {
				hdr.PktIdx = hdr.PktTotal - 1
			}
		} else {
			hdr.PktIdx = pktIdxOrMarker
		}
	}

	return hdr
}

func IsStartFrame(frameType uint8) bool {
	return frameType == FrameTypeStart || frameType == FrameTypeStartAlt
}

func IsEndFrame(frameType uint8) bool {
	return frameType == FrameTypeEndSingle ||
		frameType == FrameTypeEndMulti ||
		frameType == FrameTypeStartAlt ||
		frameType == FrameTypeEndExt
}

func IsContinuationFrame(frameType uint8) bool {
	return frameType == FrameTypeCont || frameType == FrameTypeContAlt
}

// maxNewer is how many newer frames may begin before an incomplete one is given
// up. Until then its missing packets can still arrive late.
const maxNewer = 5

const maxPackets = 4096 // in one frame

// videoFrame is a frame that is being put together. Packets may come in any
// order.
type videoFrame struct {
	channel byte
	no      uint32
	parts   [][]byte
	have    int
	info    *FrameInfo // from the end packet
}

// Stats counts what arrived since the connection began.
type Stats struct {
	Frames   int // complete video frames
	Broken   int // video frames given up, because packets were missing
	Packets  int // video packets
	Missing  int // video packets that never came, in broken frames
	Late     int // video packets that came out of order, but were used
	Overflow int // packets dropped here, because they came faster than they were read
	Resent   int // media packets the camera sent again, because they were lost
	GivenUp  int // media packets that were lost, and not sent again in time
	Twice    int // media packets that came again, when they weren't needed

	// How much older the last video frame was on arrival than the freshest one
	// so far. It grows while the camera can't send as fast as it records. Zero
	// if the camera doesn't tell the time.
	Behind time.Duration
}

// clockSet is the oldest time that a camera with a set clock can tell.
const clockSet = 1577836800 // 2020

// delay follows how far the video is behind. The camera's clock can be wrong, so
// only changes count.
type delay struct {
	started  bool
	ticking  bool // the seconds have moved
	unusable bool // they don't
	seconds  uint32
	us       uint32
	freshest time.Duration
}

func (d *delay) update(now time.Time, seconds, us uint32) time.Duration {
	if d.started && seconds != d.seconds {
		d.ticking = true
	}
	// The microseconds began again without a new second. This also happens once
	// when the resolution changes, but by then the seconds have moved.
	if d.started && !d.ticking && us+tsWrapPeriod/2 < d.us {
		d.unusable = true
	}
	if d.unusable || seconds < clockSet {
		return 0
	}
	age := now.Sub(time.Unix(int64(seconds), int64(us)*1000))
	if !d.started || age < d.freshest || seconds+1 < d.seconds { // or the clock was set back
		d.freshest = age
	}
	d.started, d.seconds, d.us = true, seconds, us
	return age - d.freshest
}

const tsWrapPeriod uint32 = 1000000

type tsTracker struct {
	lastRawTS uint32
	accumUS   uint64
	firstTS   bool
	base      uint64    // where it started on the other's timeline
	at        time.Time // when the last one came
}

// join starts t where other is now, if other started first. Sound often comes
// later than the video, and their clocks in the camera can't be compared, so
// it starts on the video's timeline, at the time it arrives.
func (t *tsTracker) join(other *tsTracker, now time.Time) {
	if t.firstTS || !other.firstTS {
		return
	}
	t.base = other.base + other.accumUS
	if gone := now.Sub(other.at); gone > 0 {
		t.base += uint64(gone.Microseconds())
	}
}

func (t *tsTracker) update(rawTS uint32) uint64 {
	t.at = time.Now()
	if !t.firstTS {
		t.firstTS = true
		t.lastRawTS = rawTS
		return t.base
	}

	var delta uint32
	if rawTS >= t.lastRawTS {
		delta = rawTS - t.lastRawTS
	} else {
		// Wrapped: delta = (wrap - last) + new
		delta = (tsWrapPeriod - t.lastRawTS) + rawTS
	}

	t.accumUS += uint64(delta)
	t.lastRawTS = rawTS

	return t.base + t.accumUS
}

type FrameHandler struct {
	pending []*videoFrame   // oldest first
	last    map[byte]uint32 // newest finished frame of each channel
	statsMu sync.Mutex
	stats   Stats
	delay   delay
	videoTS tsTracker
	audioTS tsTracker
	output  chan *Packet
	verbose bool
	closed  bool
	closeMu sync.Mutex
}

func NewFrameHandler(verbose bool) *FrameHandler {
	return &FrameHandler{
		last:    make(map[byte]uint32),
		output:  make(chan *Packet, 128),
		verbose: verbose,
	}
}

func (h *FrameHandler) Recv() <-chan *Packet {
	return h.output
}

func (h *FrameHandler) Close() {
	h.closeMu.Lock()
	defer h.closeMu.Unlock()

	if h.closed {
		return
	}
	h.closed = true
	close(h.output)
}

func (h *FrameHandler) Handle(data []byte) {
	hdr := ParsePacketHeader(data)
	if hdr == nil {
		return
	}

	payload, fi := h.extractPayload(data, hdr.Channel)
	if payload == nil {
		return
	}

	if h.verbose {
		fiStr := ""
		if hdr.HasFrameInfo {
			fiStr = " +FI"
		}
		fmt.Fprintf(os.Stderr, "[RX] ch=0x%02x type=0x%02x #%d pkt=%d/%d data=%dB%s\n",
			hdr.Channel, hdr.FrameType,
			hdr.FrameNo, hdr.PktIdx, hdr.PktTotal, len(payload), fiStr)
	}

	switch hdr.Channel {
	case ChannelAudio:
		h.handleAudio(payload, fi)
	case ChannelIVideo, ChannelPVideo:
		h.handleVideo(hdr.Channel, hdr, payload, fi)
	}
}

func (h *FrameHandler) extractPayload(data []byte, channel byte) ([]byte, *FrameInfo) {
	if len(data) < 2 {
		return nil, nil
	}

	frameType := data[1]

	headerSize := 28
	fiSize := 0

	switch frameType {
	case FrameTypeStart:
		headerSize = 36
	case FrameTypeStartAlt:
		headerSize = 36
		fiSize = frameInfoSize
	case FrameTypeCont, FrameTypeContAlt:
		headerSize = 28
	case FrameTypeEndSingle, FrameTypeEndMulti:
		headerSize = 28
		fiSize = frameInfoSize
	case FrameTypeEndExt:
		headerSize = 36
		fiSize = frameInfoSize
	default:
		headerSize = 28
	}

	if len(data) < headerSize {
		return nil, nil
	}

	if fiSize == 0 {
		return data[headerSize:], nil
	}

	if len(data) < headerSize+fiSize {
		return data[headerSize:], nil
	}

	fi := ParseFrameInfo(data)

	validCodec := false
	switch channel {
	case ChannelIVideo, ChannelPVideo:
		validCodec = IsVideoCodec(fi.CodecID)
	case ChannelAudio:
		validCodec = IsAudioCodec(fi.CodecID)
	}

	if validCodec {
		payload := data[headerSize : len(data)-fiSize]
		return payload, fi
	}

	return data[headerSize:], nil
}

func (h *FrameHandler) Stats() Stats {
	h.statsMu.Lock()
	defer h.statsMu.Unlock()
	return h.stats
}

func (h *FrameHandler) handleVideo(channel byte, hdr *PacketHeader, payload []byte, fi *FrameInfo) {
	if hdr.PktTotal > maxPackets || hdr.PktIdx >= hdr.PktTotal {
		return
	}
	h.statsMu.Lock()
	defer h.statsMu.Unlock()
	h.stats.Packets++

	if last, ok := h.last[channel]; ok {
		switch age := int32(last - hdr.FrameNo); {
		case age > 1000: // the camera started counting again
			delete(h.last, channel)
			h.pending = nil
		case age >= 0: // already finished or given up
			return
		}
	}

	f := h.frame(channel, hdr)
	if int(hdr.PktTotal) != len(f.parts) || f.parts[hdr.PktIdx] != nil {
		return // doesn't fit, or a duplicate
	}
	if int(hdr.PktIdx) < f.have {
		h.stats.Late++ // packets after this one came first
	}
	f.parts[hdr.PktIdx] = append([]byte{}, payload...) // the buffer is reused
	f.have++
	if fi != nil {
		f.info = fi
	}

	for len(h.pending) > 0 {
		f = h.pending[0]
		if f.have < len(f.parts) && len(h.pending) <= maxNewer {
			return
		}
		h.pending = h.pending[1:]
		h.last[f.channel] = f.no
		if f.have == len(f.parts) && h.finish(f) {
			h.stats.Frames++
		} else {
			h.stats.Broken++
			h.stats.Missing += len(f.parts) - f.have
		}
	}
}

// frame returns the frame that a packet belongs to.
func (h *FrameHandler) frame(channel byte, hdr *PacketHeader) *videoFrame {
	at := len(h.pending)
	for i, f := range h.pending {
		if f.channel != channel {
			continue
		}
		if f.no == hdr.FrameNo {
			return f
		}
		if int32(f.no-hdr.FrameNo) > 0 && i < at {
			at = i
		}
	}
	f := &videoFrame{channel: channel, no: hdr.FrameNo, parts: make([][]byte, hdr.PktTotal)}
	h.pending = append(h.pending, nil)
	copy(h.pending[at+1:], h.pending[at:])
	h.pending[at] = f
	return f
}

func (h *FrameHandler) finish(f *videoFrame) bool {
	fi := f.info
	if fi == nil {
		return false
	}
	var data []byte
	for _, part := range f.parts {
		data = append(data, part...)
	}
	if fi.PayloadSize > 0 && uint32(len(data)) != fi.PayloadSize {
		fmt.Fprintf(os.Stderr, "[SIZE] ch=0x%02x #%d mismatch: expected %d, got %d\n",
			f.channel, f.no, fi.PayloadSize, len(data))
		return false
	}
	if len(data) == 0 {
		return false
	}

	h.stats.Behind = h.delay.update(time.Now(), fi.Seconds, fi.Timestamp)
	h.videoTS.join(&h.audioTS, time.Now())
	accumUS := h.videoTS.update(fi.Timestamp)
	h.queue(&Packet{
		Channel:    f.channel,
		Payload:    data,
		Codec:      fi.CodecID,
		Timestamp:  uint32(accumUS * 90000 / 1000000),
		IsKeyframe: fi.IsKeyframe(),
		FrameNo:    fi.FrameNo,
	})
	return true
}

func (h *FrameHandler) handleAudio(payload []byte, fi *FrameInfo) {
	if len(payload) == 0 || fi == nil {
		return
	}

	var sampleRate uint32
	var channels uint8

	switch fi.CodecID {
	case CodecAACRaw, CodecAACADTS, CodecAACLATM, CodecAACAlt:
		sampleRate, channels = parseAudioParams(payload, fi)
	default:
		sampleRate = fi.SampleRate()
		channels = fi.Channels()
	}

	h.audioTS.join(&h.videoTS, time.Now())
	accumUS := h.audioTS.update(fi.Timestamp)
	rtpTS := uint32(accumUS * uint64(sampleRate) / 1000000)

	payloadCopy := make([]byte, len(payload))
	copy(payloadCopy, payload)

	pkt := &Packet{
		Channel:    ChannelAudio,
		Payload:    payloadCopy,
		Codec:      fi.CodecID,
		Timestamp:  rtpTS,
		SampleRate: sampleRate,
		Channels:   channels,
		FrameNo:    fi.FrameNo,
	}

	if h.verbose {
		bits := 8
		if fi.Flags&0x02 != 0 {
			bits = 16
		}
		fmt.Fprintf(os.Stderr, "[OK] Audio #%d codec=0x%02x size=%d\n",
			fi.FrameNo, fi.CodecID, len(payload))
		fmt.Fprintf(os.Stderr, "  [0-1]codec=0x%02x [2]flags=0x%x(%dHz/%dbit/%dch)\n",
			fi.CodecID, fi.Flags, sampleRate, bits, channels)
		fmt.Fprintf(os.Stderr, "  [8-11]ts=%d [12-15]=0x%x rtp_ts=%d\n",
			fi.Timestamp, fi.Seconds, rtpTS)
		fmt.Fprintf(os.Stderr, "  hex: %s\n", dumpHex(fi))
	}

	h.queue(pkt)
}

func (h *FrameHandler) queue(pkt *Packet) {
	h.closeMu.Lock()
	defer h.closeMu.Unlock()

	if h.closed {
		return
	}

	select {
	case h.output <- pkt:
	default:
		// Queue full - drop oldest
		select {
		case <-h.output:
		default:
		}
		select {
		case h.output <- pkt:
		default:
			// Queue still full, drop this packet
		}
	}
}

func parseAudioParams(payload []byte, fi *FrameInfo) (sampleRate uint32, channels uint8) {
	if aac.IsADTS(payload) {
		codec := aac.ADTSToCodec(payload)
		if codec != nil {
			return codec.ClockRate, codec.Channels
		}
	}

	if fi != nil {
		return fi.SampleRate(), fi.Channels()
	}

	return 16000, 1
}

func dumpHex(fi *FrameInfo) string {
	b := make([]byte, frameInfoSize)
	b[0] = fi.CodecID
	b[1] = 0 // High byte (unused)
	b[2] = fi.Flags
	b[3] = fi.CamIndex
	b[4] = fi.OnlineNum
	b[5] = fi.FPS
	b[6] = fi.ResTier
	b[7] = fi.Bitrate
	binary.LittleEndian.PutUint32(b[8:], fi.Timestamp)
	binary.LittleEndian.PutUint32(b[12:], fi.Seconds)
	binary.LittleEndian.PutUint32(b[16:], fi.PayloadSize)
	binary.LittleEndian.PutUint32(b[20:], fi.FrameNo)
	// Bytes 24-39 are DeviceID and Padding (not stored in struct)

	hexStr := hex.EncodeToString(b)
	formatted := ""
	for i := 0; i < len(hexStr); i += 2 {
		if i > 0 {
			formatted += " "
		}
		formatted += hexStr[i : i+2]
	}
	return formatted
}
