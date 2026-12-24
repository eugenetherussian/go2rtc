package wyze

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/tutk"
)

// Questions that change nothing. The answers are JSON. The commands are known from
// docker-wyze-bridge.
const (
	KCmdGetSettings   = 10020
	KCmdGetBatteryUse = 10448
)

// settingsCount is how many settings are asked for, starting with number 1.
const settingsCount = 60

// Settings asks a connected camera for its settings, by number. For example 2 is
// night vision, and 5 is the frame rate. It works while the video runs.
func (p *Producer) Settings() (map[string]any, error) {
	numbers := []byte{settingsCount}
	for n := byte(1); n <= settingsCount; n++ {
		numbers = append(numbers, n)
	}
	return p.client.ask(KCmdGetSettings, numbers)
}

// BatteryUse asks a connected battery camera what it has used its battery for since
// it was last charged.
func (p *Producer) BatteryUse() (map[string]any, error) {
	return p.client.ask(KCmdGetBatteryUse, nil)
}

func (c *Client) ask(cmd uint16, payload []byte) (map[string]any, error) {
	data, err := c.conn.WriteAndWaitIOCtrl(buildQuestion(cmd, payload), c.matchHL(cmd+1), 3*time.Second)
	if err != nil {
		return nil, fmt.Errorf("wyze: K%d failed: %w", cmd, err)
	}
	return parseAnswer(c.extractHL(data))
}

// AskInfo connects only to hear what the camera tells about itself, see CameraInfo.
// It asks for no video, and leaves other connections to the camera alone.
func AskInfo(rawURL string) (map[string]any, error) {
	c, err := Dial(rawURL)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.info, nil
}

func buildQuestion(cmd uint16, payload []byte) []byte {
	b := make([]byte, 16, 16+len(payload))
	copy(b, "HL")                                              // magic
	b[2] = 5                                                   // version
	binary.LittleEndian.PutUint16(b[4:], cmd)                  // command
	binary.LittleEndian.PutUint16(b[6:], uint16(len(payload))) // payload len
	return append(b, payload...)
}

func parseAnswer(hl []byte) (answer map[string]any, err error) {
	cmd, payload, ok := tutk.ParseHL(hl)
	if !ok {
		return nil, fmt.Errorf("wyze: no answer in %d bytes", len(hl))
	}
	if err = json.Unmarshal(payload, &answer); err != nil {
		return nil, fmt.Errorf("wyze: K%d can't be read: %w", cmd, err)
	}
	return answer, nil
}
