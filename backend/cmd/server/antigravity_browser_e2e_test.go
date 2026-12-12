//go:build antigravity_native_e2e && antigravity_browser_e2e

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Run separately from the HTTP suite: each application owns the process-wide
// error recorder and stops it before shutting down its temporary database.
func TestAntigravityNativeBrowserE2E(t *testing.T) {
	app := newNativeAntigravityApp(t)
	login := app.api("POST", "/auth/login", map[string]string{"email": nativeAdminEmail, "password": nativeAdminPassword}, 200)
	app.session = login.Get("access_token").String()
	compliance := app.api("GET", "/admin/compliance", nil, 200)
	app.api("POST", "/admin/compliance/accept", map[string]string{"phrase": compliance.Get("ack_phrase_en").String(), "language": "en"}, 200)
	groupID, _, _ := app.group("Native browser verification")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	script := filepath.Join("..", "..", "..", "frontend", "scripts", "antigravity-native-e2e.py")
	cmd := exec.CommandContext(ctx, "python", script)
	input, err := cmd.StdinPipe()
	require.NoError(t, err)
	output, err := cmd.StdoutPipe()
	require.NoError(t, err)
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	require.NoError(t, cmd.Start())
	// The test supplies synthetic credentials over the pipe only. An account ID
	// is learned from the committed row before allowing the browser to verify.
	err = json.NewEncoder(input).Encode(map[string]any{
		"backend": app.base, "email": nativeAdminEmail, "password": nativeAdminPassword,
		"source": nativeSourceEmail, "initial": app.upstream.initial, "group": groupID,
	})
	require.NoError(t, err)
	scanner := bufio.NewScanner(output)
	for scanner.Scan() {
		if scanner.Text() != "imported" {
			continue
		}
		var id int64
		err = app.db.QueryRowContext(ctx, `SELECT id FROM accounts
			WHERE platform='antigravity' AND type='oauth' AND status='inactive'
			  AND NOT schedulable AND credentials->>'refresh_token'=$1`, app.upstream.initial).Scan(&id)
		if err != nil {
			_ = input.Close()
			break
		}
		app.upstream.accountID.Store(id)
		_, err = fmt.Fprintln(input, "ready")
		if err != nil {
			break
		}
	}
	_ = input.Close()
	waitErr := cmd.Wait()
	require.NoError(t, err)
	require.NoError(t, scanner.Err())
	require.NoError(t, waitErr, "%s", diagnostic.String())
	require.Positive(t, app.upstream.accountID.Load())
	require.EqualValues(t, 4, app.upstream.verificationCalls.Load())
	require.Zero(t, app.upstream.inferences.Load())
	var activated bool
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT a.status='active' AND a.schedulable AND l.state='active_verified'
		FROM accounts a JOIN antigravity_manager_account_lifecycle l ON l.account_id=a.id WHERE a.id=$1`,
		app.upstream.accountID.Load()).Scan(&activated))
	require.True(t, activated)
}
