// Command webtile-track is the standalone CLI, shared local daemon, and native MCP server for Webtile Track.
package main

import (
	"os"

	"github.com/webtile-oss/track/cmd/webtile-track/cli"
	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/engine"
	"github.com/webtile-oss/track/internal/eval"
	"github.com/webtile-oss/track/internal/model"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, defaultDeps()))
}

func defaultDeps() cli.Deps {
	return cli.Deps{
		NewLocalBackend: func(cfg config.Config) (model.Backend, error) {
			return engine.NewService(cfg), nil
		},
		NewReadOnlyLocalBackend: func(cfg config.Config) (model.Backend, error) {
			return engine.NewService(cfg, engine.WithReadOnly(true)), nil
		},
		RunEval: eval.Run,
	}
}
