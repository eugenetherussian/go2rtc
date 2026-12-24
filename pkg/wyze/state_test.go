package wyze

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestQuestion(t *testing.T) {
	b := buildQuestion(KCmdGetSettings, []byte{2, 1, 2})
	require.Equal(t, []byte{'H', 'L', 5, 0, 0x24, 0x27, 3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2, 1, 2}, b)
}

func TestAnswer(t *testing.T) {
	answer, err := parseAnswer(buildQuestion(KCmdGetSettings+1, []byte(`{"2":"3","5":20}`)))
	require.NoError(t, err)
	require.Equal(t, map[string]any{"2": "3", "5": 20.0}, answer)

	for _, bad := range [][]byte{nil, []byte("HL"), buildQuestion(KCmdGetSettings+1, []byte(`{"2":`)), buildQuestion(KCmdGetSettings+1, nil)} {
		_, err = parseAnswer(bad)
		require.Error(t, err)
	}
}
