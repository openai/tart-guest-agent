//nolint:testpackage // Exercise the same host-write and notification handlers as Run.
package vdagent

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/cirruslabs/tart-guest-agent/internal/spice/vdi"
	"github.com/stretchr/testify/require"
	"golang.design/x/clipboard"
)

func TestQueuedClipboardChanges(t *testing.T) {
	// Writes the system clipboard. CI enables this only on a private Xvfb display.
	if os.Getenv("TART_TEST_X11_CLIPBOARD") != "1" {
		t.Skip("run under xvfb-run with TART_TEST_X11_CLIPBOARD=1")
	}
	t.Setenv("WAYLAND_DISPLAY", "") // Use the private X11 display even in a Wayland session.
	require.NoError(t, clipboard.Init())
	ctx := t.Context()
	var wire bytes.Buffer
	agent := VDAgent{vdi: vdi.New(&wire)}
	pending := make(chan clipboard.Data, 2)

	// An old guest notification is waiting when the host writes new text.
	guest := []byte("guest")
	_, err := clipboard.Write(ctx, clipboard.FmtText, guest)
	require.NoError(t, err)
	pending <- clipboard.Data{Format: clipboard.FmtText, Bytes: guest}

	host := []byte("host")
	require.NoError(t, agent.processHostClipboard(ctx, host))
	current, err := clipboard.Read(ctx, clipboard.FmtText)
	require.NoError(t, err)
	require.Equal(t, host, current)
	pending <- clipboard.Data{Format: clipboard.FmtText, Bytes: current}

	for range 2 {
		require.NoError(t, agent.pollClipboard(ctx, pending))
		require.Zero(t, wire.Len(), "neither notification should reclaim the host clipboard")
	}

	// Recopying the earlier guest text is a new change and should announce it once.
	_, err = clipboard.Write(ctx, clipboard.FmtText, guest)
	require.NoError(t, err)
	pending <- clipboard.Data{Format: clipboard.FmtText, Bytes: guest}
	pending <- clipboard.Data{Format: clipboard.FmtText, Bytes: guest}
	require.NoError(t, agent.pollClipboard(ctx, pending))
	requireClipboardGrab(t, &wire)
	require.NoError(t, agent.pollClipboard(ctx, pending))
	require.Zero(t, wire.Len())

	// A failed host write must not change the remembered value.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, agent.processHostClipboard(cancelled, []byte("failed write")), context.Canceled)
	pending <- clipboard.Data{Format: clipboard.FmtText, Bytes: guest}
	require.NoError(t, agent.pollClipboard(ctx, pending))
	require.Zero(t, wire.Len())
}
