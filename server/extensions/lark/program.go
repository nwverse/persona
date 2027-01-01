// Package larkext is the Lark extension that will take over from the built-in Lark module
// (docs/extensions/lark-migration.md "Moving to a standalone extension"). It is a candidate that no host registers: it
// reports that it is not enabled, trades the app's tokens when the host asks (tokens.go), reads the accounts the host
// hands it (syncjob), of which there are none, and collects the Inbox as the host says (inboxjob), which it does not say
// yet. The packages below it are the rules it shares with the module.
//
//persona:layer application
package larkext

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/bot"
	"github.com/nwverse/persona/server/extensions/lark/inboxjob"
	"github.com/nwverse/persona/server/extensions/lark/syncjob"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
)

const statusPage = "status"

//go:embed manifest.json
var Manifest []byte

//go:embed locales/messages
var messages embed.FS

func Program() ext.Program { return program(newTokenSource()) }

func program(tokens *tokenSource) ext.Program {
	var service *bot.Service
	var work workers
	work.gate.Enable(true)
	sync, inbox := syncjob.New(tokens, tokens.now), inboxjob.New(tokens.now)
	return ext.Program{ID: "lark", Version: "0.1.0", Manifest: Manifest, Init: func(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
		if err := tokens.start(ctx, init, hub); err != nil {
			return nil, err
		}
		// A hub predating explicit activation cannot assign the bot.
		if init.Active != nil && init.On(ext.ChannelNamespace, "feishu") {
			var cfg struct {
				Domain string `json:"domain"`
			}
			if err := init.Config(&cfg); err != nil {
				return nil, err
			}
			domain := strings.TrimRight(cfg.Domain, "/")
			if domain == "" {
				domain = "https://open.feishu.cn"
			}
			api, err := tokens.client(wire.LarkAppID(tokens.appID), domain)
			if err != nil {
				return nil, err
			}
			service, err = bot.New(ctx, tokens.appID, "feishu", api, hub, bot.WithDomain(domain))
			if err != nil {
				return nil, err
			}
		}
		sync.Use(hub)
		sync.ConfigureSites(*siteConfig(init))
		inbox.Use(hub)
		go inbox.Loop(ctx)
		work.start(ctx, func(run context.Context) {
			if service == nil {
				sync.Loop(run)
				return
			}
			done := make(chan struct{})
			go func() { defer close(done); service.Run(run) }()
			sync.Loop(run)
			<-done
		})
		return nil, nil
	}, Drain: work.drain, Namespaces: map[string]ext.Handler{
		tokensNamespace: work.guard(tokens.handler()),
		ext.ConnectorNamespace: work.guard(connectors(map[string]ext.Handler{
			syncread.ConnectorID: sync.Handler(),
			inboxjob.ConnectorID: inbox.Handler(),
		})),
		ext.ChannelNamespace: work.guard(func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if service == nil {
				return nil, ext.NoContribution("feishu")
			}
			return service.ChannelHandler()(ctx, method, params)
		}),
	}, UI: map[string]ext.Page{
		statusPage: {Render: func(_ context.Context, request *ext.UIRequest) (*wire.View, error) {
			return &wire.View{Title: "Lark", Sections: []wire.Section{{Items: []wire.Component{
				{Type: wire.ComponentText, Text: status(request.Locale)},
			}}}}, nil
		}},
	}}
}

// connectors answers each contribution with its own handler, and a call that names none with neither.
func connectors(handlers map[string]ext.Handler) ext.Handler {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		contribution := ext.Contribution(params)
		handler, ok := handlers[contribution]
		if !ok {
			return nil, ext.NoContribution(contribution)
		}
		return handler(ctx, method, params)
	}
}

// A clean extension environment has no access to the built-in reader's site variables.
func siteConfig(init *ext.Init) *syncread.SiteConfig {
	var cfg syncread.SiteConfig
	if err := init.Config(&cfg); err != nil {
		// Discard partially decoded fields, including a missing deny list.
		return &syncread.SiteConfig{}
	}
	return &cfg
}

// Run serves the program as a subcommand of the binaries that bundle it.
func Run(ctx context.Context, _ string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := ext.Serve(ctx, os.Stdin, os.Stdout, Program()); !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func status(locale string) string {
	lang := "en"
	switch {
	case strings.HasPrefix(locale, "zh"):
		lang = "zh-Hans"
	case strings.HasPrefix(locale, "ja"):
		lang = "ja"
	}
	var text struct {
		NotEnabled string `json:"not_enabled"`
	}
	raw, err := messages.ReadFile("locales/messages/" + lang + ".json")
	if err == nil {
		err = json.Unmarshal(raw, &text)
	}
	if err != nil {
		panic(err) // embedded at build time
	}
	return text.NotEnabled
}
