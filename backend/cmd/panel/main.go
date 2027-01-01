package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"

	"github.com/SnimanOff/UTBPanel/backend/internal/api"
	"github.com/SnimanOff/UTBPanel/backend/internal/app"
	"github.com/SnimanOff/UTBPanel/backend/internal/config"
	"github.com/SnimanOff/UTBPanel/backend/internal/panel"
)

func main() {
	app.Main("panel", panelCommands(os.Stdout))
}

func panelCommands(out io.Writer) []app.Command {
	return []app.Command{
		{Name: "serve", Usage: "run the panel", Run: serve},
		{Name: "keys issue", Usage: "--owner|--child --name <name> [--os windows|linux|macos|macos-intel] > gate-<name>.exe", Run: keysIssue},
		{Name: "keys revoke", Usage: "<name|serial>", Run: keysRevoke},
		{Name: "keys list", Usage: "list access keys", Run: keysList},
		{Name: "web-owner status", Usage: "--name <web access>: inspect public key fingerprints and owner status", Run: webKeyCommand("web-owner status", out)},
		{Name: "web-owner grant", Usage: "--name <web access> --fingerprint <sha256>: grant after fresh sign-in", Run: webKeyCommand("web-owner grant", out)},
		{Name: "web-owner revoke", Usage: "--name <web access> --fingerprint <sha256>: remove owner access", Run: webKeyCommand("web-owner revoke", out)},
		{Name: "web-role manage", Usage: "--name <web access> --fingerprint <sha256>: change a single-key viewer to manager for the same bots", Run: webKeyCommand("web-role manage", out)},
		{Name: "web-role full", Usage: "--name <web access> --fingerprint <sha256>: grant full web access to a single-key manager of all bots, without ownership", Run: webKeyCommand("web-role full", out)},
		{Name: "devices list", Usage: "list devices waiting for approval", Run: devicesList},
		{Name: "devices approve", Usage: "<id>: approve after comparing the code", Run: devicesApprove},
	}
}

func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cf := app.AddConfigFlags(fs)
	dev := fs.Bool("dev", false, "also serve the API without mTLS on 127.0.0.1:8080 (needs TGPANEL_DEV=1)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg := config.DefaultPanel()
	if done, err := cf.Load(&cfg); done || err != nil {
		return err
	}
	if *dev {
		if !cfg.Dev {
			return errors.New("--dev needs TGPANEL_DEV=1")
		}
		if os.Getenv(api.InImageEnv) != "" {
			return api.ErrDevInImage
		}
	}
	cfg.Dev = *dev
	log := app.Logger(cfg.Common, "panel")
	for {
		p, err := panel.New(ctx, cfg, log)
		if err != nil {
			return err
		}
		err = p.Run(ctx)
		if errors.Is(err, app.ErrRestart) && ctx.Err() == nil {
			continue
		}
		return err
	}
}
