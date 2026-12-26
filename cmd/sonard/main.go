package main

import (
	"context"
	"flag"
	"hash/fnv"
	"log"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/kellegous/glue/build"
	"github.com/kellegous/glue/devmode"
	"github.com/kellegous/glue/fn"
	slogging "github.com/kellegous/glue/logging/slog"
	"github.com/kellegous/glue/logging/slog/yarder"
	"github.com/kellegous/poop"

	"github.com/kellegous/sonar/internal/config"
	"github.com/kellegous/sonar/internal/ping"
	"github.com/kellegous/sonar/internal/store"
	"github.com/kellegous/sonar/internal/ui"
	"github.com/kellegous/sonar/internal/web"
)

func idFor(ip net.IP) int {
	h := fnv.New32()
	h.Write(ip)
	return int(h.Sum32() & 0xffff)
}

func monitor(cfg *config.Config, s *store.Store) {
	for {
		now := time.Now()

		for _, host := range cfg.Hosts {

			p, err := ping.NewPinger(idFor(host.IP))
			if err != nil {
				log.Panic(err)
			}

			res := make([]time.Duration, cfg.SamplesPerPeriod)
			for i := 0; i < cfg.SamplesPerPeriod; i++ {
				res[i], _ = p.Ping(host.IP, i)
			}

			if err := p.Close(); err != nil {
				log.Panic(err)
			}

			if err := s.Write(host.IP, now, res); err != nil {
				log.Panic(err)
			}
		}

		time.Sleep(cfg.SamplePeriod)
	}
}

type Flags struct {
	ConfigFile string
	DevMode    devmode.Flag
	Logging    *slogging.Sinks
}

func (f *Flags) Register(fs *flag.FlagSet) {
	fs.StringVar(
		&f.ConfigFile,
		"conf",
		"sonar.toml",
		"the config file for the service")

	fs.Var(
		&f.DevMode,
		"dev-mode",
		"Enable dev mode")

	fs.Var(f.Logging, "log.to", "logging: add a logging sink.")
}

func main() {
	os.Exit(run())
}

func run() int {
	flags := Flags{Logging: slogging.NewSinks()}
	flags.Register(flag.CommandLine)
	flag.Parse()

	sr := slogging.NewSinkRegistry()
	if err := yarder.Register(sr, yarder.WithApp("sonar")); err != nil {
		poop.HitFan(err)
		return 1
	}

	lg, syncLogs, err := slogging.Setup(flags.Logging.Get(), slogging.WithSinkRegistry(sr))
	if err != nil {
		poop.HitFan(err)
		return 1
	}
	defer fn.WithAbandon(syncLogs)

	ctx := slogging.With(context.Background(), lg)

	var cfg config.Config
	if err := cfg.ReadFile(flags.ConfigFile); err != nil {
		lg.ErrorContext(ctx, "unable to read config",
			slog.Any("error", err),
			slog.String("config", flags.ConfigFile))
		return 1
	}

	{ // log the build summary
		bs := build.ReadSummary()
		lg.InfoContext(ctx, "sonar started",
			slog.String("sha", bs.SHA),
			slog.String("name", bs.Name))
	}

	s, err := store.Open(cfg.DataPath)
	if err != nil {
		lg.ErrorContext(ctx, "unable to open store",
			slog.Any("error", err))
		return 1
	}

	assets, err := flags.DevMode.GetAssets(
		ctx,
		cfg.Addr,
		devmode.WithViteOptions(
			devmode.WithBuildSummary(build.ReadSummary()),
			devmode.UseBun(),
		),
	).OrElse(ui.Assets).Build()
	if err != nil {
		lg.ErrorContext(ctx, "unable to load assets",
			slog.Any("error", err))
		return 1
	}

	go monitor(&cfg, s)

	if err := web.ListenAndServe(ctx, &cfg, s, assets); err != nil {
		lg.ErrorContext(ctx, "unable to serve web traffic",
			slog.Any("error", err))
		return 1
	}
	return 0
}
