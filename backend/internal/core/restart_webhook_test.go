package core

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/SnimanOff/UTBPanel/backend/internal/runner"
)

func TestWebhookAcrossRestarts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the runner expects a Unix executable")
	}
	c := newCore(t)
	c.Cfg.PublicAddr = "203.0.113.10"
	// Readiness is a TCP dial. Keep an unused port reserved while building
	// the fixture so a different bot cannot satisfy the first readiness check.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	c.Cfg.BotPortFirst = listener.Addr().(*net.TCPAddr).Port
	c.Cfg.BotPortLast = c.Cfg.BotPortFirst
	tg := withTelegram(t, c)
	ctx := t.Context()
	b, err := c.CreateBot(ctx, CreateBot{Name: "Echo", Token: "111:good"})
	if err != nil {
		t.Fatal(err)
	}
	// Run a real process without the production privilege drop or SDK socket.
	c.Runner = runner.New(runner.Config{
		DataDir: c.Cfg.DataDir, DB: c.DB, Secrets: c.Sec,
		Hooks: runner.Hooks{Started: c.botStarted, Stopping: c.botStopping},
	})
	t.Cleanup(func() { _ = c.Runner.Stop(context.Background(), b.ID) })
	storeRelease(t, c, b.ID, "v1", "")
	bin := c.Runner.Binary(b.ID, "v1")
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	// The package is fixed and bin is a fixture path under t.TempDir().
	cmd := exec.Command("go", "build", "-o", bin, "../runner/testdata/testbot") // #nosec G204
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build test bot: %v\n%s", err, output)
	}
	if _, err := c.DB.W.Exec(`UPDATE bots SET current_version='v1' WHERE id=?`, b.ID); err != nil {
		t.Fatal(err)
	}

	setURL := func(url string) {
		tg.mu.Lock()
		tg.hookURL = url
		tg.calls = nil
		tg.mu.Unlock()
	}
	check := func(action func(context.Context, int64) error, running bool, want ...string) {
		t.Helper()
		wasRunning := c.Runner.IsRunning(b.ID)
		tg.mu.Lock()
		matched := tg.hookURL == c.WebhookURL(b.ID)
		tg.mu.Unlock()
		if err := action(ctx, b.ID); err != nil {
			t.Fatal(err)
		}
		if c.Runner.IsRunning(b.ID) != running {
			t.Fatalf("want running=%t", running)
		}
		tg.mu.Lock()
		defer tg.mu.Unlock()
		var got, methods []string
		for _, call := range tg.calls {
			method, _, _ := strings.Cut(call, " ")
			methods = append(methods, method)
			if method == "setWebhook" || method == "deleteWebhook" {
				got = append(got, method)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("webhook changes %v, want %v (before: running=%t matched=%t, methods=%v)", got, want, wasRunning, matched, methods)
		}
		tg.calls = nil
	}

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	check(c.StartBot, true, "setWebhook")
	setURL(c.WebhookURL(b.ID))
	db := filepath.Join(c.Runner.BotDir(b.ID), "bot.db")
	if err := os.WriteFile(db, []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(c.RestartBot, true)
	if _, err := os.Stat(db); err != nil {
		t.Fatal(err)
	}
	check(c.ClearBot, true)
	if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("database after clear: %v", err)
	}

	for _, url := range []string{"", "https://example.invalid/another"} {
		setURL(url)
		check(c.RestartBot, true, "setWebhook")
	}
	check(c.StopBot, false, "deleteWebhook")
	check(c.ClearBot, false)
	check(c.RestartBot, true, "setWebhook")

	setURL(c.WebhookURL(b.ID))
	if _, err := c.DB.W.Exec(`UPDATE bots SET settings='{"stop":{"drop_pending":true}}' WHERE id=?`, b.ID); err != nil {
		t.Fatal(err)
	}
	check(c.RestartBot, true, "deleteWebhook", "setWebhook")
	if _, err := c.DB.W.Exec(`UPDATE bots SET settings='{}' WHERE id=?`, b.ID); err != nil {
		t.Fatal(err)
	}

	// When the bot cannot come back, the webhook must be removed after all.
	setURL(c.WebhookURL(b.ID))
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	check(c.ClearBot, false, "deleteWebhook")
}
