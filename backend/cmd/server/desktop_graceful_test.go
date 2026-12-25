package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/server/graceful"
	"github.com/stretchr/testify/require"
)

func TestDesktopShutdownUsesServiceStop(t *testing.T) {
	t.Setenv("SUB2API_DESKTOP", "1")
	t.Setenv("SUB2API_DESKTOP_CONTROL", "stdin-v1")
	desktop := desktopShutdownRequests(strings.NewReader("sub2api:desktop:shutdown:v1\n"))
	// Bound the test if the managed stop command is no longer accepted.
	timeout := make(chan error, 1)
	timer := time.AfterFunc(2*time.Second, func() { timeout <- errors.New("desktop shutdown timed out") })
	defer timer.Stop()

	sig, err := waitForServerExit(timeout, nil, desktop)
	require.NoError(t, err)
	require.NotNil(t, sig)
	require.Equal(t, graceful.ModeServiceStop, sig.Mode)
	require.Nil(t, sig.ForceAbortCh)
}

func TestServerExitRetainsSupervisorDrainAndListenerFailure(t *testing.T) {
	shutdown := make(chan graceful.ShutdownSignal, 1)
	want := graceful.ShutdownSignal{
		Mode:         graceful.ModeBlueGreenDrain,
		PreemptCh:    make(chan struct{}),
		ForceAbortCh: make(chan struct{}),
	}
	shutdown <- want
	sig, err := waitForServerExit(nil, shutdown, nil)
	require.NoError(t, err)
	require.Equal(t, &want, sig)

	serveErr := make(chan error, 1)
	failure := errors.New("listener failed")
	serveErr <- failure
	sig, err = waitForServerExit(serveErr, nil, nil)
	require.ErrorIs(t, err, failure)
	require.Nil(t, sig)

	close(serveErr)
	sig, err = waitForServerExit(serveErr, nil, nil)
	require.NoError(t, err)
	require.Nil(t, sig)
}
