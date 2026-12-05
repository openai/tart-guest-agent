//nolint:testpackage // Inspect clipboard announcements on the SPICE wire.
package vdagent

import (
	"bytes"
	"testing"

	"github.com/cirruslabs/tart-guest-agent/internal/spice/vd"
	"github.com/cirruslabs/tart-guest-agent/internal/spice/vdi"
	"github.com/stretchr/testify/require"
)

func requireClipboardGrab(t *testing.T, wire *bytes.Buffer) {
	t.Helper()
	message, err := vd.ReadVDAgentMessage(vdi.New(wire))
	require.NoError(t, err)
	require.Equal(t, uint32(vd.VD_AGENT_PROTOCOL), message.Protocol)
	require.Equal(t, uint32(vd.VD_AGENT_CLIPBOARD_GRAB), message.Type)
	grab, err := vd.DecodeVDAgentClipboardGrab(bytes.NewReader(message.Data))
	require.NoError(t, err)
	require.Equal(t, uint8(vd.VD_AGENT_CLIPBOARD_SELECTION_CLIPBOARD), grab.Selection)
	require.Equal(t, uint32(vd.VD_AGENT_CLIPBOARD_UTF8_TEXT), grab.Type)
	require.Zero(t, wire.Len(), "a new guest copy must send exactly one framed grab")
}

func TestClipboardAnnouncements(t *testing.T) {
	const plainText = "text"
	for _, testCase := range []struct {
		name, previous, current string
		wantGrab                bool
	}{
		{"same", plainText, plainText, false},
		{"host terminator", "text\x00", plainText, false},
		{"guest terminators", plainText, "text\x00\x00", false},
		{"empty", "\x00", "", false},
		{"changed", plainText, "new", true},
		{"leading NUL", "\x00text", plainText, true},
		{"embedded NUL", "te\x00xt", plainText, true},
		{"trailing space", plainText, "text ", true},
		{"cleared", plainText, "", true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var wire bytes.Buffer
			agent := VDAgent{vdi: vdi.New(&wire), lastClipboardState: []byte(testCase.previous)}
			require.NoError(t, agent.processClipboardState([]byte(testCase.current)))
			if testCase.wantGrab {
				requireClipboardGrab(t, &wire)
			}
			require.NoError(t, agent.processClipboardState([]byte(testCase.current)))
			require.Zero(t, wire.Len())
		})
	}
}
