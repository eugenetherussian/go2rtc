package wyze

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/aac"
	"github.com/AlexxIT/go2rtc/pkg/core"
	"github.com/AlexxIT/go2rtc/pkg/h264"
	"github.com/AlexxIT/go2rtc/pkg/h264/annexb"
	"github.com/AlexxIT/go2rtc/pkg/h265"
	"github.com/AlexxIT/go2rtc/pkg/tutk"
	"github.com/pion/rtp"
)

type Producer struct {
	core.Connection
	client  *Client
	model   string
	quality byte
	held    []*tutk.Packet // read by probe: a full picture and what follows it

	// After a picture was lost, the ones that follow build on it and smear,
	// until the next full picture. So the camera is asked for one at once.
	broken int       // pictures lost so far
	asked  time.Time // when a full picture was last asked for

	bitrate  atomic.Int32               // what the camera was last asked for
	change   atomic.Pointer[url.Values] // a new quality, applied with the next picture
	floating atomic.Bool                // the bitrate follows what the link can carry
	small    atomic.Bool                // 360p was asked for, because the link can't carry more

	// OnSound is called when the first sound of the connection comes, if it
	// has no track: the camera wasn't heard before, or it changed its format.
	// It gets the format, read from that sound, and returns what to give the
	// sound to, or nil. Set it before Start.
	OnSound func(codec *core.Codec) func(packet *core.Packet)

	// OnFullSize is called once if the URL has full=find, with the code of the
	// camera's full size and the picture it gives. If no code gave more than 360p,
	// that is the size of the picture. It must not block. Set it before Start.
	OnFullSize func(code uint8, width, height int)

	sound   *core.Codec        // of the first sound, nil until it came
	soundID byte               // its TUTK codec
	hear    func(*core.Packet) // from OnSound, for sound without a track
}

// askAgain is the shortest time between two requests for a full picture.
const askAgain = time.Second

// recover asks for a full picture if one was lost since the last check. While
// the link loses many packets or the video comes late, it also asks for a lower
// bitrate or 360p, and for more again once neither happens.
func (p *Producer) recover(keyframe bool) {
	stats := p.client.conn.Stats()
	now := time.Now()
	if query := p.change.Swap(nil); query != nil {
		p.quality = parseQuality(*query)
		p.client.adapt = adapter{fixed: parseBitrate(*query), fallback: parseFallback(*query)}
		p.client.adapt.start(0)
		p.floating.Store(p.client.adapt.fixed == 0 && p.quality != FrameSize360P)
		p.small.Store(false)
		p.broken, p.asked = stats.Broken, now
		p.client.AskResolution(p.quality)
		_, bitrate := p.client.resolution(p.quality)
		p.bitrate.Store(int32(bitrate))
		p.restartFinder(now)
		return
	}
	lost := stats.Broken > p.broken
	p.broken = stats.Broken
	if p.quality != FrameSize360P && p.client.adapt.check(now, stats) {
		lastLevels.Store(p.client.uid+p.client.mac, p.client.adapt.level)
		p.small.Store(p.client.adapt.small())
		p.asked = now
		p.client.AskResolution(p.quality) // also starts over with a full picture
		_, bitrate := p.client.resolution(p.quality)
		p.bitrate.Store(int32(bitrate))
		p.restartFinder(now)
		return
	}
	if lost && !keyframe && now.Sub(p.asked) >= askAgain {
		p.asked = now
		p.client.AskResolution(p.quality)
	}
}

func (p *Producer) restartFinder(now time.Time) {
	if f := p.client.finder; f != nil {
		f.restart(now)
	}
}

// SetQuality changes the quality while the video is running. It takes the same
// parameters as the URL: subtype, bitrate and fallback.
func (p *Producer) SetQuality(query url.Values) {
	p.change.Store(&query)
}

// parseQuality reads the subtype: 0 = HD (default), 1 = SD/360P, 2 = 720P,
// 3 = 2K, 4 = Floodlight
func parseQuality(query url.Values) byte {
	switch s := query.Get("subtype"); s {
	case "", "hd":
		return 0
	case "sd":
		return FrameSize360P
	default:
		return core.ParseByte(s)
	}
}

// parseBitrate reads the bitrate to stay at in HD. Without one it's 0: the
// bitrate then follows what the link can carry.
func parseBitrate(query url.Values) uint16 {
	bitrate, _ := strconv.ParseUint(query.Get("bitrate"), 10, 16)
	return uint16(min(bitrate, uint64(BitrateMax)))
}

// parseFallback tells whether 360p may be used while the link can't carry HD at
// the lowest bitrate. Not every model has it, so it must be asked for.
func parseFallback(query url.Values) bool {
	return query.Get("fallback") == "sd"
}

// Small tells whether 360p was asked for because the link can't carry more.
func (p *Producer) Small() bool {
	return p.small.Load()
}

// Floating tells whether the bitrate follows what the link can carry.
func (p *Producer) Floating() bool {
	return p.floating.Load()
}

// Bitrate is what the camera was last asked for.
func (p *Producer) Bitrate() int {
	return int(p.bitrate.Load())
}

// CameraInfo is what the camera told about itself when it accepted the connection,
// such as its Wi-Fi signal. It may be nil, and must not be changed.
func (p *Producer) CameraInfo() map[string]any { return p.client.info }

// Resending tells whether the camera resends lost media packets.
func (p *Producer) Resending() bool {
	return p.client.Resending()
}

// Stats counts what arrived since the connection began.
func (p *Producer) Stats() tutk.Stats {
	return p.client.conn.Stats()
}

// next returns what probe read first. The next full picture can be many seconds
// away, or get lost.
func (p *Producer) next() (*tutk.Packet, error) {
	if len(p.held) > 0 {
		pkt := p.held[0]
		p.held = p.held[1:]
		return pkt, nil
	}
	_ = p.client.SetDeadline(time.Now().Add(core.ConnDeadline))
	return p.client.ReadPacket()
}

func NewProducer(rawURL string) (*Producer, error) {
	client, err := Dial(rawURL)
	if err != nil {
		return nil, err
	}

	u, _ := url.Parse(rawURL)
	query := u.Query()

	quality := parseQuality(query)
	client.adapt.fixed = parseBitrate(query)
	client.adapt.fallback = parseFallback(query)
	level, _ := lastLevels.Load(client.uid + client.mac)
	last, _ := level.(int)
	client.adapt.start(last)

	medias, held, err := probe(client, quality)
	if err != nil {
		// Pictures were lost, and no full one came: ask for less the next time.
		if a := &client.adapt; quality != FrameSize360P && a.fixed == 0 && client.conn.Stats().Broken > 0 {
			lastLevels.Store(client.uid+client.mac, min(a.level+1, a.lowest()))
		}
		_ = client.Close()
		return nil, err
	}

	prod := &Producer{
		Connection: core.Connection{
			ID:         core.NewID(),
			FormatName: "wyze",
			Protocol:   client.Protocol(),
			RemoteAddr: client.RemoteAddr().String(),
			Source:     rawURL,
			Medias:     medias,
			Transport:  client,
		},
		client:  client,
		model:   query.Get("model"),
		quality: quality,
		held:    held,
		broken:  client.conn.Stats().Broken, // lost while probing: already asked for
	}
	prod.restartFinder(time.Now())
	_, bitrate := client.resolution(quality)
	prod.bitrate.Store(int32(bitrate))
	prod.floating.Store(client.adapt.fixed == 0 && quality != FrameSize360P)
	prod.small.Store(client.adapt.small() && quality != FrameSize360P)

	return prod, nil
}

func (p *Producer) Start() error {
	for {
		if p.client.verbose {
			fmt.Fprintln(os.Stderr, "[Wyze] Reading packet...")
		}

		pkt, err := p.next()
		if err != nil {
			return err
		}
		if pkt == nil {
			continue
		}

		var name string
		var pkt2 *core.Packet

		switch codecID := pkt.Codec; codecID {
		case tutk.CodecH264:
			p.recover(pkt.IsKeyframe)
			p.findSize(pkt)
			name = core.CodecH264
			pkt2 = &core.Packet{
				Header:  rtp.Header{SequenceNumber: uint16(pkt.FrameNo), Timestamp: pkt.Timestamp},
				Payload: annexb.EncodeToAVCC(pkt.Payload),
			}

		case tutk.CodecH265:
			p.recover(pkt.IsKeyframe)
			p.findSize(pkt)
			name = core.CodecH265
			pkt2 = &core.Packet{
				Header:  rtp.Header{SequenceNumber: uint16(pkt.FrameNo), Timestamp: pkt.Timestamp},
				Payload: annexb.EncodeToAVCC(pkt.Payload),
			}

		case tutk.CodecPCMU, tutk.CodecPCMA, codecOutdoor, tutk.CodecOpus, tutk.CodecPCML, tutk.CodecMP3,
			tutk.CodecAACADTS, tutk.CodecAACAlt, tutk.CodecAACRaw, tutk.CodecAACLATM:
			if p.sound == nil {
				p.sound, p.soundID = soundCodec(codecID, pkt.SampleRate, pkt.Channels), codecID
				sounds.Store(p.client.uid+p.client.mac, sound{*p.sound, codecID})
				if !p.hasTrack(p.sound) && p.OnSound != nil {
					p.hear = p.OnSound(p.sound)
				}
			}
			if codecID != p.soundID {
				continue // a camera keeps its sound format
			}
			codec := p.sound
			name = codec.Name
			payload, version := pkt.Payload, uint8(2)
			if codec.Name == core.CodecAAC {
				if aac.IsADTS(payload) {
					payload = payload[aac.ADTSHeaderLen(payload):]
				}
				version = aac.RTPPacketVersionAAC
			}
			pkt2 = &core.Packet{
				Header:  rtp.Header{Version: version, Marker: true, SequenceNumber: uint16(pkt.FrameNo), Timestamp: pkt.Timestamp},
				Payload: payload,
			}
			if p.hear != nil {
				p.hear(pkt2)
				continue // the track has another format
			}

		case tutk.CodecMJPEG:
			name = core.CodecJPEG
			pkt2 = &core.Packet{
				Header:  rtp.Header{SequenceNumber: uint16(pkt.FrameNo), Timestamp: pkt.Timestamp},
				Payload: pkt.Payload,
			}

		default:
			continue
		}

		for _, recv := range p.Receivers {
			if recv.Codec.Name == name {
				recv.WriteRTP(pkt2)
				break
			}
		}
	}
}

// hasTrack tells whether the sound's track has its format.
func (p *Producer) hasTrack(codec *core.Codec) bool {
	for _, media := range p.Medias {
		if media.Kind == core.KindAudio && media.Direction == core.DirectionRecvonly && len(media.Codecs) > 0 {
			have := media.Codecs[0]
			return have.Name == codec.Name && have.ClockRate == codec.ClockRate &&
				have.Channels == codec.Channels && have.FmtpLine == codec.FmtpLine
		}
	}
	return false
}

// HasSound tells whether the camera has sound, which can still be on its way.
func (p *Producer) HasSound() bool {
	return p.client.SupportsAudio()
}

// codecOutdoor is what Wyze Cam Outdoor calls its sound. The ID stands for G.726
// in the TUTK SDK, but the sound is PCMA.
const codecOutdoor = tutk.CodecG726

// sound is how a camera sent its sound.
type sound struct {
	codec core.Codec
	id    byte // TUTK codec
}

// sounds has the sound of each camera's last connection, by UID and MAC.
var sounds sync.Map

func lastSound(client *Client) (sound, bool) {
	v, ok := sounds.Load(client.uid + client.mac)
	if !ok {
		return sound{}, false
	}
	return v.(sound), true
}

// soundCodec is the codec of a sound the camera calls id, or nil if it can't
// be played.
func soundCodec(id byte, rate uint32, channels uint8) *core.Codec {
	switch id {
	case tutk.CodecPCMU:
		return &core.Codec{Name: core.CodecPCMU, ClockRate: rate, Channels: channels}
	case tutk.CodecPCMA, codecOutdoor:
		return &core.Codec{Name: core.CodecPCMA, ClockRate: rate, Channels: channels}
	case tutk.CodecAACAlt, tutk.CodecAACADTS, tutk.CodecAACRaw, tutk.CodecAACLATM:
		return aac.ConfigToCodec(aac.EncodeConfig(aac.TypeAACLC, rate, channels, false))
	case tutk.CodecOpus:
		return &core.Codec{Name: core.CodecOpus, ClockRate: 48000, Channels: 2}
	case tutk.CodecPCML:
		return &core.Codec{Name: core.CodecPCML, ClockRate: rate, Channels: channels}
	case tutk.CodecMP3:
		return &core.Codec{Name: core.CodecMP3, ClockRate: rate, Channels: channels}
	}
	return nil
}

// codecList names codec IDs in order, for an error.
func codecList(codecs map[byte]bool) string {
	var list []string
	for id := 0; id < 256; id++ {
		if codecs[byte(id)] {
			list = append(list, fmt.Sprintf("0x%02x", id))
		}
	}
	return strings.Join(list, ", ")
}

// askUntilPicture asks the camera for a full picture every askAgain, until
// the returned stop is called. Stop waits for a request being sent, and can be
// called more than once.
func askUntilPicture(client *Client, quality byte) (stop func()) {
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(askAgain)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
				client.AskResolution(quality)
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(quit) })
		<-done
	}
}

func probe(client *Client, quality byte) ([]*core.Media, []*tutk.Packet, error) {
	client.SetResolution(quality)

	var vcodec, acodec *core.Codec
	var tutkAudioCodec byte
	var unsupportedAudio bool
	var held []*tutk.Packet
	var videoPackets int
	var others int               // packets that aren't video
	var codecs = map[byte]bool{} // what they were
	wait := core.ProbeTimeout
	if client.parentMac != "" {
		// A battery camera behind a base station wakes up first.
		wait = 6 * core.ProbeTimeout
	}
	deadline := time.Now().Add(wait)
	// A video can only start with a full picture. The camera sends one right
	// after it's told the quality, and then rarely: if that one is lost, or
	// the camera doesn't answer, ask again, which makes it send a new one.
	stop := askUntilPicture(client, quality)
	defer stop()
	_ = client.SetDeadline(deadline)

	for {
		if client.verbose {
			fmt.Fprintln(os.Stderr, "[Wyze] Probing for codecs...")
		}

		pkt, err := client.ReadPacket()
		if err != nil {
			if vcodec != nil && errors.Is(err, os.ErrDeadlineExceeded) {
				break // the sound didn't come in time: go on without it
			}
			if errors.Is(err, os.ErrDeadlineExceeded) {
				// Say what came, to tell a silent camera from damaged video.
				if videoPackets == 0 && others > 0 {
					return nil, nil, fmt.Errorf("wyze: probe: no video in %s, %d other packets came, codecs %s", wait, others, codecList(codecs))
				}
				if videoPackets == 0 {
					return nil, nil, fmt.Errorf("wyze: probe: no video in %s", wait)
				}
				stats := client.conn.Stats()
				return nil, nil, fmt.Errorf("wyze: probe: no full picture in %s, %d other pictures came, %d incomplete, packets: %d came, %d missing, %d sent again",
					wait, videoPackets, stats.Broken, stats.Packets, stats.Missing, stats.Resent)
			}
			return nil, nil, fmt.Errorf("wyze: probe: %w", err)
		}
		if pkt == nil || len(pkt.Payload) < 5 {
			continue
		}
		switch pkt.Codec {
		case tutk.CodecH264, tutk.CodecH265, tutk.CodecMJPEG:
			videoPackets++
		default:
			others++
			codecs[pkt.Codec] = true
		}
		hadVideo := vcodec != nil

		switch pkt.Codec {
		case tutk.CodecH264:
			if vcodec == nil {
				buf := annexb.EncodeToAVCC(pkt.Payload)
				if len(buf) >= 5 && h264.NALUType(buf) == h264.NALUTypeSPS {
					vcodec = h264.AVCCToCodec(buf)
				}
			}
		case tutk.CodecH265:
			if vcodec == nil {
				buf := annexb.EncodeToAVCC(pkt.Payload)
				if len(buf) >= 5 && h265.NALUType(buf) == h265.NALUTypeVPS {
					vcodec = h265.AVCCToCodec(buf)
				}
			}
		case tutk.CodecMJPEG:
			if vcodec == nil {
				vcodec = &core.Codec{Name: core.CodecJPEG, ClockRate: 90000, PayloadType: core.PayloadTypeRAW}
			}
		default:
			if acodec != nil {
				break
			}
			if codec := soundCodec(pkt.Codec, pkt.SampleRate, pkt.Channels); codec != nil {
				acodec, tutkAudioCodec = codec, pkt.Codec
			} else if tutk.IsAudioCodec(pkt.Codec) {
				unsupportedAudio = true // continue with video only
			}
		}

		if vcodec != nil {
			held = append(held, pkt)
			if !hadVideo {
				stop()
			}
		}

		// The video starts with its first full picture, without waiting for
		// the sound: its track has the format of the camera's last sound.
		if vcodec != nil {
			break
		}
	}

	_ = client.SetDeadline(time.Time{})

	if acodec != nil {
		sounds.Store(client.uid+client.mac, sound{*acodec, tutkAudioCodec})
	} else if !unsupportedAudio && client.SupportsAudio() {
		// The sound didn't come yet. Ask for it again, in case the camera
		// missed that, and expect it as the camera sent it the last time.
		client.AskAudio()
		if last, ok := lastSound(client); ok {
			acodec, tutkAudioCodec = &last.codec, last.id
		}
	}

	medias := []*core.Media{
		{
			Kind:      core.KindVideo,
			Direction: core.DirectionRecvonly,
			Codecs:    []*core.Codec{vcodec},
		},
	}

	if acodec != nil {
		medias = append(medias, &core.Media{
			Kind:      core.KindAudio,
			Direction: core.DirectionRecvonly,
			Codecs:    []*core.Codec{acodec},
		})

		if client.SupportsIntercom() {
			client.SetBackchannelCodec(tutkAudioCodec, acodec.ClockRate, uint8(acodec.Channels))
			medias = append(medias, &core.Media{
				Kind:      core.KindAudio,
				Direction: core.DirectionSendonly,
				Codecs:    []*core.Codec{acodec.Clone()},
			})
		}
	}

	if client.verbose {
		fmt.Fprintf(os.Stderr, "[Wyze] Probed codecs: video=%s audio=%s\n", vcodec.Name, acodec.Name)
		if client.SupportsIntercom() {
			fmt.Fprintf(os.Stderr, "[Wyze] Intercom supported, audio send codec=%s\n", acodec.Name)
		}
	}

	return medias, held, nil
}
