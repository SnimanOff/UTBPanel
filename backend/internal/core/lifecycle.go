package core

import (
	"context"
	"errors"
	"net"
	"os"
	"runtime"
	"strconv"
	"time"

	"github.com/SnimanOff/UTBPanel/backend/internal/journal"
	"github.com/SnimanOff/UTBPanel/backend/internal/metrics"
	"github.com/SnimanOff/UTBPanel/backend/internal/runner"
	"github.com/SnimanOff/UTBPanel/backend/internal/tgproxy"
	"github.com/SnimanOff/UTBPanel/backend/internal/wire"
)

// BotRef names a bot in life cycle requests.
type BotRef struct {
	BotID int64         `cbor:"1,keyasint"`
	Actor journal.Actor `cbor:"9,keyasint"`
}

// Rename changes the panel name of a bot.
type Rename struct {
	BotID int64         `cbor:"1,keyasint"`
	Name  string        `cbor:"2,keyasint"`
	Actor journal.Actor `cbor:"9,keyasint"`
}

// WebhookURL is the public webhook address of a bot.
func (c *Core) WebhookURL(id int64) string {
	host := net.JoinHostPort(c.Cfg.PublicAddr, strconv.Itoa(c.Cfg.WebhookPort))
	return "https://" + host + "/hook/" + strconv.FormatInt(id, 10)
}

func (c *Core) newRunner() *runner.Runner {
	self, _ := os.Executable()
	l := c.Cfg.Limits
	return runner.New(runner.Config{
		DataDir:         c.Cfg.DataDir,
		WebhookURL:      c.WebhookURL,
		Secrets:         c.Sec,
		DB:              c.DB,
		Log:             c.Log,
		DropPrivileges:  runtime.GOOS == "linux" && os.Geteuid() == 0,
		ExecSelf:        self,
		SDKReadyTimeout: c.Cfg.SDKReadyTimeout,
		DefaultLimits: runner.Limits{
			Memory: int64(l.Memory), File: int64(l.File), FilesTotal: int64(l.FilesTotal),
			OpenFiles: int64(l.OpenFiles), Threads: int64(l.Threads),
		},
		Hooks: runner.Hooks{
			Readiness: func(b runner.Bot) (bool, bool) { return c.SDK.Readiness(b.ID, b.Instance) },
			Polled:    func(b runner.Bot) bool { return c.polled(b.ID, b.Instance) },
			Prepare:   func(_ context.Context, b runner.Bot) error { return c.prepareSDK(b) },
			Output: func(l runner.Line) {
				l.Text = c.Sec.Redact.Redact(l.Text)
				if l.Stream != "core" {
					c.panicParser(l.BotID, l.Instance).Line(l.BotID, l.Text, l.Time)
					if c.patterns != nil {
						c.patterns.Line(l.BotID, l.Text)
					}
				}
				if l.Instance == "canary" {
					l.Text = "[canary] " + l.Text
				}
				c.Logs.Add(l.BotID, l.Stream, l.Text, l.Time)
			},
			Event: func(id int64, typ, sev string, data map[string]any) {
				if typ == "bot_crashed" {
					c.Count.Add(id, metrics.Crashes, 1)
					c.panicParser(id, "").Flush()
				}
				if typ == "canary_crashed" {
					go c.StopCanary(context.Background(), id, "канарейка упала")
				}
				c.Ev.Emit(typ, id, sev, data)
			},
			Usage: c.usage,
			// Every bot gets its own proxy port: the bot is known from the
			// port, no guessing by token.
			Env: func(b runner.Bot, env map[string]string) {
				c.startPolling(b.ID, b.Instance, b.Settings.Updates == UpdatesPolling)
				env["TGPANEL_SDK"] = "unix://" + c.SDK.Path(b.ID, b.Instance)
				// A value in the bot's env wins over the panel's address.
				if env[EnvMiniAppURL] == "" {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					if u := c.MiniAppURL(ctx, b.ID); u != "" {
						env[EnvMiniAppURL] = u
					}
					cancel()
				}
				port, inst := ProxyPort(b.Port), "main"
				if b.Instance == "canary" {
					inst = "canary"
				}
				if err := c.Proxy.Start(b.ID, inst, port); err != nil {
					c.Log.Error("bot proxy did not start", "bot", b.ID, "err", err)
					return
				}
				for k, v := range tgproxy.Env(port, c.bundle) {
					env[k] = v
				}
			},
			Started:  c.botStarted,
			Stopping: c.botStopping,
		},
	})
}

// prepareSDK opens the SDK socket of a bot instance before it starts.
func (c *Core) prepareSDK(b runner.Bot) error {
	uid := -1
	if runtime.GOOS == "linux" {
		uid = os.Geteuid()
		if uid == 0 {
			uid = runner.UID(b.ID)
		}
	}
	return c.SDK.Start(b.ID, b.Instance, uid)
}

// botStarted runs once a bot is ready.
func (c *Core) botStarted(ctx context.Context, b runner.Bot) {
	for _, fn := range c.onStarted {
		fn(ctx, b)
	}
	go c.FlushDeferred(context.Background(), b.ID)
}

func (c *Core) botStopping(ctx context.Context, b runner.Bot) {
	for _, fn := range c.onStopping {
		fn(ctx, b)
	}
}

func runnerError(err error) error {
	switch {
	case errors.Is(err, runner.ErrNoVersion):
		return wire.Errorf("no_version", "upload a version first")
	case errors.Is(err, runner.ErrRunning):
		return wire.Errorf("conflict", "the bot is already running")
	case err != nil:
		return wire.Errorf("start_failed", "%v", err)
	}
	return nil
}

// StartBot starts a bot by id.
func (c *Core) StartBot(ctx context.Context, id int64) error {
	b, err := runner.LoadBot(ctx, c.DB, id)
	if err != nil {
		return errNoBot
	}
	return runnerError(c.Runner.Start(ctx, b))
}

// StopBot stops a bot.
func (c *Core) StopBot(ctx context.Context, id int64) error {
	if err := c.botExists(ctx, id); err != nil {
		return err
	}
	return c.Runner.Stop(ctx, id)
}

// RestartBot replaces the process while the edge keeps accepting updates.
func (c *Core) RestartBot(ctx context.Context, id int64) error {
	ctx, unlock, err := c.lockDeploy(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	ctx, finish := c.restartWebhook(ctx, id)
	defer finish()
	if err := c.StopBot(ctx, id); err != nil {
		return err
	}
	return c.StartBot(ctx, id)
}

// RenameBot changes the panel name; the Telegram name is in the profile.
func (c *Core) RenameBot(ctx context.Context, in Rename) error {
	if err := validBotName(in.Name); err != nil {
		return err
	}
	res, err := c.DB.W.ExecContext(ctx, `UPDATE bots SET name = ? WHERE id = ?`, in.Name, in.BotID)
	if err != nil {
		return wire.Errorf("exists", "a bot named %q already exists", in.Name)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNoBot
	}
	return nil
}

func (c *Core) registerLifecycle() {
	op := func(name string, fn func(context.Context, int64) error) {
		c.Mux.Handle(name, wire.Func(func(ctx context.Context, _ *wire.Conn, in BotRef) (struct{}, error) {
			return struct{}{}, c.Journal.Do(ctx, in.Actor, name, in.BotID, nil, func() error { return fn(ctx, in.BotID) })
		}))
	}
	op("bots.start", c.StartBot)
	op("bots.stop", c.StopBot)
	op("bots.restart", c.RestartBot)
	c.Mux.Handle("bots.rename", wire.Func(func(ctx context.Context, _ *wire.Conn, in Rename) (struct{}, error) {
		return struct{}{}, c.Journal.Do(ctx, in.Actor, "bots.rename", in.BotID, map[string]string{"name": in.Name}, func() error {
			return c.RenameBot(ctx, in)
		})
	}))
}

func nowUTC() time.Time { return time.Now().UTC() }

// usage turns the limits watcher's measurements into gauges; CPU comes from
// the difference of CPU ticks between two measurements.
func (c *Core) usage(id int64, u runner.Usage) {
	now := time.Now()
	c.cpuMu.Lock()
	prev, ok := c.cpuPrev[id]
	c.cpuPrev[id] = cpuSample{u.CPUTicks, now}
	c.cpuMu.Unlock()
	if ok && now.After(prev.at) && u.CPUTicks >= prev.ticks {
		pct := float64(u.CPUTicks-prev.ticks) / 100 / now.Sub(prev.at).Seconds() * 100
		c.Count.Gauge(id, metrics.CPU, pct)
		c.cpuMu.Lock()
		c.cpuLast[id] = pct
		c.cpuMu.Unlock()
	}
	c.Count.Gauge(id, metrics.RSS, float64(u.RSS))
	c.Count.Gauge(id, metrics.OpenFiles, float64(u.OpenFiles))
	c.Count.Gauge(id, metrics.Threads, float64(u.Threads))
}

type cpuSample struct {
	ticks int64
	at    time.Time
}

// ProxyOffset separates proxy ports from bot ports (20000+ → 40000+).
const ProxyOffset = 20000

// ProxyPort is the tgproxy port of a bot instance listening on botPort.
func ProxyPort(botPort int) int { return botPort + ProxyOffset }
